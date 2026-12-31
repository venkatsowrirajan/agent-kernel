package supervisor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// CmdPostReview posts a finished PR review lane's typed verdict on its PR
// as one GitHub review (docs/checks-and-review.md, "Posting a review").
// The captain sends it, on the user's say-so. The kernel posts on its own
// only a review-only lane's draft under the repo's review_post=auto,
// through kernel.review_post (reviewdraft.go).
const CmdPostReview = "post_review"

// AuditReviewPosted records a posted review. Its detail starts with the
// review's URL.
const AuditReviewPosted = "pr_review_posted"

// postReview posts lane l's verdict off the tick, in the forge's slots.
func (sv *Supervisor) postReview(ev *store.Event, l *store.Lane) (outcome, error) {
	job := sv.deliveries[ev.ID]
	if job == nil {
		v, err := reviewToPost(sv.S.DB, l)
		if err != nil {
			return outcome{}, err
		}
		f, ok := sv.cfg.Forge.(devlane.PRReviewPoster)
		if !ok {
			return outcome{}, reject("this kernel's forge cannot post PR reviews")
		}
		url, err := ReviewPRURL(l)
		if err != nil {
			return outcome{}, reject("%v", err)
		}
		opts, err := postOptions(sv.S.DB, l)
		if err != nil {
			return outcome{}, err
		}
		draft, err := draftOf(sv.S.DB, l)
		if err != nil {
			return outcome{}, err
		}
		if draft != nil {
			if err := draft.postable(ev.Source == "kernel"); err != nil {
				return outcome{}, err
			}
			opts = draft.options()
		}
		// A second post of the lane waits until the first is acked, then
		// finds its marker on the PR. Run side by side, both would miss it.
		if sv.now() < sv.forgeHold || sv.forgeBusy() >= forgeParallel || sv.postingReview(l.ID) {
			if err := store.Defer(sv.S.DB, ev.ID, sv.owner, max(sv.now()+1, sv.forgeHold)); err != nil {
				return outcome{}, err
			}
			return outcome{}, errDelivering
		}
		ctx, cancel := context.WithTimeout(sv.runCtx(), forgeTimeout)
		job = &deliverJob{lane: l.ID, forgeWrite: true, postReview: true, cancel: cancel, done: make(chan struct{})}
		job.phase.Store(jobPushing)
		sv.deliveries[ev.ID] = job
		go func() {
			defer close(job.done)
			defer cancel()
			job.res.posted, job.res.err = devlane.PostVerdict(ctx, f, l.Repo, url, l.ID, &v.Verdict, os.Environ(), opts)
		}()
		return outcome{}, errDelivering
	}
	if !job.ended() {
		return outcome{}, errDelivering
	}
	delete(sv.deliveries, ev.ID)
	sv.forgeResult(job.res.err)
	draft, err := draftOf(sv.S.DB, l)
	if err != nil {
		return outcome{}, err
	}
	if draft != nil {
		return sv.draftPosted(ev, l, draft, job.res)
	}
	var refused *devlane.ReviewRefused
	if errors.As(job.res.err, &refused) {
		if refused.Already == "" {
			return outcome{}, reject("%s", refused.Msg)
		}
		logged, err := PostedReview(sv.S.DB, l.ID)
		if err != nil {
			return outcome{}, err
		}
		if logged != "" {
			return outcome{}, reject("%s", refused.Msg)
		}
		// A post cut short by a restart is on the PR but not in the log.
		return outcome{"review already on the PR: " + refused.Already, func(tx *sql.Tx) error {
			return sv.audit(tx, l, 0, ev.ID, AuditReviewPosted, fmt.Sprintf("%s (head %s, found on the PR after a restart)",
				refused.Already, l.StartAt))
		}}, nil
	}
	if job.res.err != nil {
		return outcome{}, job.res.err
	}
	p := job.res.posted
	detail := fmt.Sprintf("%s (head %s, %s, %d on changed lines, %d in the body)", p.URL, l.StartAt, p.Event, p.Comments, p.Body)
	result := "review posted: " + detail
	if p.Note != "" {
		result += ". " + p.Note
		detail += "; " + p.Note
	}
	return outcome{result, func(tx *sql.Tx) error {
		return sv.audit(tx, l, 0, ev.ID, AuditReviewPosted, detail)
	}}, nil
}

// draftPosted records how the post of review lane l's draft went. Each
// approval gets one attempt: a refusal holds the draft for the user again
// with GitHub's error, and a moved head retires it.
func (sv *Supervisor) draftPosted(ev *store.Event, l *store.Lane, p *postDraft, res deliverResult) (outcome, error) {
	var refused *devlane.ReviewRefused
	switch {
	case res.err == nil:
		posted := res.posted
		detail := fmt.Sprintf("%s (head %s, %s, %d on changed lines, %d in the body)", posted.URL, l.StartAt, posted.Event,
			posted.Comments, posted.Body)
		p.d.Error = ""
		return outcome{"review posted: " + detail, func(tx *sql.Tx) error {
			if err := sv.finishDraft(tx, p.of, p.e.ID, "posted", posted.URL, p.d); err != nil {
				return err
			}
			return sv.audit(tx, l, 0, ev.ID, AuditReviewPosted, detail)
		}}, nil
	case errors.As(res.err, &refused) && refused.Already != "":
		p.d.Error = ""
		return outcome{"review already on the PR: " + refused.Already, func(tx *sql.Tx) error {
			if err := sv.finishDraft(tx, p.of, p.e.ID, "posted", refused.Already, p.d); err != nil {
				return err
			}
			if logged, err := PostedReview(tx, l.ID); err != nil || logged != "" {
				return err
			}
			return sv.audit(tx, l, 0, ev.ID, AuditReviewPosted, fmt.Sprintf("%s (head %s, found on the PR)",
				refused.Already, l.StartAt))
		}}, nil
	}
	// A follow read may have retired the draft while the post ran: a head
	// move, or the PR ending. A failed post leaves it retired.
	if _, open := openDraft(p.e); !open {
		return outcome{result: "review not posted: " + res.err.Error() + "; the draft was retired meanwhile"}, nil
	}
	status, result := "approval", "review not posted: "+res.err.Error()+"; the draft is held for you again"
	p.d.Error, p.d.Why = res.err.Error(), "the post failed"
	if errors.As(res.err, &refused) && refused.Stale {
		status, result = "stale", "review not posted: "+refused.Msg+"; the draft is retired"
		p.d.Error, p.d.Why = "", refused.Msg
	}
	return outcome{result, func(tx *sql.Tx) error {
		e, err := store.GetEffect(tx, p.e.ID)
		if err != nil {
			return err
		}
		if _, open := openDraft(*e); !open {
			return nil
		}
		return sv.finishDraft(tx, p.of, p.e.ID, status, "", p.d)
	}}, nil
}

// postOptions are how review lane l's verdict goes out. A review of a
// review-only lane's PR, often someone else's, goes as a comment at the
// head it reviewed: it never requests changes or approves there.
func postOptions(q store.Q, l *store.Lane) (devlane.PostOptions, error) {
	if l.PRReviewOf == "" {
		return devlane.PostOptions{}, nil
	}
	of, err := store.GetLane(q, l.PRReviewOf)
	if errors.Is(err, store.ErrNotFound) {
		return devlane.PostOptions{}, nil
	}
	if err != nil || !devlane.ReviewOnly(of) {
		return devlane.PostOptions{}, err
	}
	return devlane.PostOptions{Event: devlane.EventComment, RequireHead: true}, nil
}

// postingReview reports whether lane laneID has a post_review job that
// hasn't been acked, ended or not.
func (sv *Supervisor) postingReview(laneID string) bool {
	for _, j := range sv.deliveries {
		if j.postReview && j.lane == laneID {
			return true
		}
	}
	return false
}

// reviewToPost is lane l's stored verdict, or why the kernel refuses to post
// it: l must be a finished PR review lane with a typed verdict.
func reviewToPost(q store.Q, l *store.Lane) (*store.StoredPRVerdict, error) {
	if l.Pack != lane.KindReport || l.PR <= 0 {
		return nil, reject("lane %s isn't a PR review; post_review posts a report lane's typed verdict on its PR", l.ID)
	}
	if l.State != string(lane.Done) {
		return nil, reject("lane %s is %s; post_review posts only a finished review", l.ID, l.State)
	}
	v, err := store.LanePRVerdict(q, l.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, reject("lane %s has no typed verdict to post (the audit's pr_verdict_rejected or pr_verdict_missing says why)", l.ID)
	}
	if err != nil {
		return nil, err
	}
	if v.Head != l.StartAt || v.Verdict.HeadSHA != l.StartAt {
		return nil, reject("lane %s's verdict is for %s, not the head it reviewed, %s", l.ID, short(v.Head), short(l.StartAt))
	}
	return v, nil
}

// ReviewPRURL is the URL of the PR report lane l reviews, on its repo's
// origin. It refuses an origin that changed after submit: a worker can
// repoint it in the shared repo config, and the review must not go to
// another repo's PR.
func ReviewPRURL(l *store.Lane) (string, error) {
	if why := devlane.OriginMoved(l); why != "" {
		return "", fmt.Errorf("%s, then post the review again", why)
	}
	top, u, err := devlane.Origin(l.Repo)
	if err != nil {
		return "", fmt.Errorf("read the repo's origin: %w", err)
	}
	return fmt.Sprintf("https://%s/pull/%d", devlane.GHRepo(u, memory.OriginKey(u, top)), l.PR), nil
}

// PostedReview is the URL of the review the kernel posted for lane laneID,
// or "". A review lane reviews one head, so it posts at most one.
func PostedReview(q store.Q, laneID string) (string, error) {
	var detail string
	err := q.QueryRow(`SELECT detail FROM audit WHERE lane_id = ? AND action = ? ORDER BY id DESC LIMIT 1`,
		laneID, AuditReviewPosted).Scan(&detail)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	url, _, _ := strings.Cut(detail, " ")
	return url, err
}
