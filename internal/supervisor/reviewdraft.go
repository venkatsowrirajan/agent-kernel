package supervisor

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A finished review of a review-only lane's PR becomes a draft: a
// review_post effect on the followed lane, one per review lane and head.
// Its status says where it stands:
//
//   - ci_wait: an Approve waiting until CI at its head finishes.
//   - approval: held until the user sends post_review on the review lane.
//     That is review_post=ask, an ask_user finding, the user's own PR, or a
//     post GitHub refused.
//   - intent: queued as kernel.review_post, under review_post=auto.
//   - posted: on the PR, with the review's URL as its external ID.
//   - stale: the PR's head moved, or the PR ended, before it posted.
const effReviewPost = "review_post"

// AttnReviewDraft is a draft review waiting for the user, or for CI.
const AttnReviewDraft = "review_post"

// reviewDraft is a review_post effect's detail.
type reviewDraft struct {
	Review string `json:"review"` // the review lane
	Head   string `json:"head"`
	Event  string `json:"event"`
	Note   string `json:"note,omitempty"`
	// Why is the kernel's reason the draft waits, for the user or for CI.
	Why string `json:"why,omitempty"`
	// Error is GitHub's refusal of the last post.
	Error string `json:"error,omitempty"`
	// Preview is the verdict's summary and findings, the reviewer's words.
	Preview string `json:"preview,omitempty"`
}

func draftKey(review *store.Lane) string { return "review-post:" + review.ID + ":" + review.StartAt }

// draftReview makes the draft for review lane l's stored verdict when l
// reviews a review-only lane's PR. A head that moved on since the review
// gets a stale draft, which never posts.
func (sv *Supervisor) draftReview(tx *sql.Tx, l *store.Lane) error {
	if l.PRReviewOf == "" {
		return nil
	}
	of, err := store.GetLane(tx, l.PRReviewOf)
	if errors.Is(err, store.ErrNotFound) || err == nil && !devlane.ReviewOnly(of) {
		return nil
	}
	if err != nil {
		return err
	}
	v, err := store.LanePRVerdict(tx, l.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	e, err := store.EnsureEffect(tx, sv.now(), of.ID, effReviewPost, draftKey(l))
	if err != nil || e.Detail != "" {
		return err // a draft of this review is made already
	}
	d := reviewDraft{Review: l.ID, Head: l.StartAt, Preview: draftPreview(&v.Verdict)}
	head, err := DeliveredHead(tx, of.ID)
	if err != nil {
		return err
	}
	if of.FollowEnd != "" || head != l.StartAt {
		d.Why = fmt.Sprintf("the PR moved on from %s before the review finished", short(l.StartAt))
		return sv.finishDraft(tx, of, e.ID, "stale", "", d)
	}
	var st *devlane.PRStatus
	if f, err := store.GetForgePR(tx, of.ID); err == nil {
		st = DecodePRStatus(f.Status)
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return sv.settleDraft(tx, of, e.ID, d, &v.Verdict, st)
}

// settleDraft maps verdict v and CI at the draft's head, as read in st (nil
// for no read yet), to the draft's event and status.
func (sv *Supervisor) settleDraft(tx *sql.Tx, of *store.Lane, id int64, d reviewDraft, v *store.PRVerdict,
	st *devlane.PRStatus) error {
	ci := devlane.HeadChecks{State: devlane.CIPending}
	if st != nil {
		ci = devlane.HeadCI(st, d.Head)
	}
	own := devlane.DecodeFollowSeen(of.FollowSeen).Own
	fp := devlane.ForeignReview(v, ci, own)
	rc, err := devlane.LoadRepoConfig(tx, of.Repo)
	if err != nil {
		return err
	}
	d.Event, d.Note = fp.Event, fp.Note
	status := "intent"
	switch {
	case fp.WaitCI:
		status, d.Why = "ci_wait", "the Approve waits until CI at its head finishes"
	case own:
		status, d.Why = "approval", "the PR is your own, so the kernel shows its review and never approves it"
	case fp.Hold:
		status, d.Why = "approval", "an ask_user finding waits for you"
	case rc.ReviewPosting() == devlane.ReviewPostAsk:
		status, d.Why = "approval", "review_post is ask"
	default:
		d.Why = ""
	}
	if err := sv.finishDraft(tx, of, id, status, "", d); err != nil || status != "intent" {
		return err
	}
	_, _, err = store.InsertEvent(tx, sv.now(), store.NewEvent{Source: "kernel", Type: "kernel.review_post",
		LaneID: d.Review, DedupKey: fmt.Sprintf("review-post:%d", id)})
	return err
}

// finishDraft records draft d of lane of at status, with an audit line.
func (sv *Supervisor) finishDraft(tx *sql.Tx, of *store.Lane, id int64, status, url string, d reviewDraft) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if err := store.FinishEffect(tx, sv.now(), id, status, url, string(b)); err != nil {
		return err
	}
	line := fmt.Sprintf("review %s at %s: %s, %s", d.Review, short(d.Head), d.Event, status)
	if url != "" {
		line += " " + url
	}
	if d.Why != "" {
		line += "; " + d.Why
	}
	return sv.audit(tx, of, 0, 0, "review_draft", line)
}

// settleDrafts acts on read st of review-only lane l's PR: drafts of
// another head go stale, and an Approve waiting at st's head settles once
// CI there has.
func (sv *Supervisor) settleDrafts(tx *sql.Tx, l *store.Lane, st *devlane.PRStatus) error {
	effs, err := store.LaneEffects(tx, l.ID)
	if err != nil {
		return err
	}
	for _, e := range effs {
		d, ok := openDraft(e)
		if !ok {
			continue
		}
		if d.Head != st.Head {
			d.Why = fmt.Sprintf("the PR's head moved to %s", short(st.Head))
			if err := sv.finishDraft(tx, l, e.ID, "stale", "", d); err != nil {
				return err
			}
			continue
		}
		if e.Status != "ci_wait" || devlane.HeadCI(st, d.Head).State == devlane.CIPending {
			continue
		}
		v, err := store.LanePRVerdict(tx, d.Review)
		if err != nil {
			return err
		}
		if err := sv.settleDraft(tx, l, e.ID, d, &v.Verdict, st); err != nil {
			return err
		}
	}
	return nil
}

// retireDraft makes draft effect e of lane l stale, as l stopped following
// its PR, unless it is no longer open.
func (sv *Supervisor) retireDraft(tx *sql.Tx, l *store.Lane, e store.Effect) error {
	d, ok := openDraft(e)
	if !ok {
		return nil
	}
	d.Why = "the lane stopped following the PR"
	if l.FollowEnd != "" {
		d.Why = "the PR " + l.FollowEnd
	}
	return sv.finishDraft(tx, l, e.ID, "stale", "", d)
}

// retireDrafts makes all of lane l's open drafts stale.
func (sv *Supervisor) retireDrafts(tx *sql.Tx, l *store.Lane) error {
	effs, err := store.LaneEffects(tx, l.ID)
	if err != nil {
		return err
	}
	for _, e := range effs {
		if err := sv.retireDraft(tx, l, e); err != nil {
			return err
		}
	}
	return nil
}

// openDraft is effect e's draft when it may still post.
func openDraft(e store.Effect) (reviewDraft, bool) {
	var d reviewDraft
	if e.Kind != effReviewPost || e.Status != "ci_wait" && e.Status != "approval" && e.Status != "intent" {
		return d, false
	}
	return d, json.Unmarshal([]byte(e.Detail), &d) == nil
}

// postDraft is review lane l's draft and the lane it reviews, or nil when l
// has none.
type postDraft struct {
	of *store.Lane
	e  store.Effect
	d  reviewDraft
}

func draftOf(q store.Q, l *store.Lane) (*postDraft, error) {
	if l.PRReviewOf == "" {
		return nil, nil
	}
	of, err := store.GetLane(q, l.PRReviewOf)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	effs, err := store.LaneEffects(q, of.ID)
	if err != nil {
		return nil, err
	}
	for _, e := range effs {
		if e.Kind == effReviewPost && e.IdemKey == draftKey(l) {
			p := &postDraft{of: of, e: e}
			return p, json.Unmarshal([]byte(e.Detail), &p.d)
		}
	}
	return nil, nil
}

// postable refuses a post of draft p that its status doesn't allow. The
// captain's post_review posts a held draft, and the kernel's
// kernel.review_post a queued one.
func (p *postDraft) postable(kernel bool) error {
	switch {
	case p.e.Status == "approval" && !kernel, p.e.Status == "intent" && kernel:
		return nil
	case p.e.Status == "ci_wait":
		return reject("the review's Approve waits until CI at %s finishes; it settles once CI there finishes", short(p.d.Head))
	case p.e.Status == "intent":
		return reject("the review is queued to post already (review_post is auto)")
	case p.e.Status == "posted":
		return reject("the review is on the PR already: %s", p.e.ExternalID)
	case p.e.Status == "stale":
		return reject("the review is retired and never posts: %s", p.d.Why)
	}
	return reject("the review is %s, not waiting to post", p.e.Status)
}

// options are how draft p goes out: at its head only, and never as an
// approval of the user's own PR.
func (p *postDraft) options() devlane.PostOptions {
	o := devlane.PostOptions{Event: p.d.Event, Note: p.d.Note, RequireHead: true}
	if o.Event != devlane.EventApprove || devlane.DecodeFollowSeen(p.of.FollowSeen).Own {
		o.Event = devlane.EventComment
	}
	return o
}

// draftPreview is verdict v's summary and its findings, one a line.
func draftPreview(v *store.PRVerdict) string {
	lines := []string{v.Summary()}
	for _, f := range v.Findings {
		lines = append(lines, fmt.Sprintf("%s %s: %s", f.Severity, f.Where, f.Text))
	}
	return strings.Join(lines, "\n")
}

// draftItem is draft effect e as the captain sees it, or nil when it isn't
// waiting.
func draftItem(e store.Effect) (*JudgeItem, error) {
	if e.Status != "approval" && e.Status != "ci_wait" {
		return nil, nil
	}
	var d reviewDraft
	if err := json.Unmarshal([]byte(e.Detail), &d); err != nil {
		return nil, err
	}
	lead := fmt.Sprintf("draft review %s at head %s waits for CI: %s. Nothing to do yet", d.Event, short(d.Head), d.Why)
	if e.Status == "approval" {
		lead = fmt.Sprintf("draft review %s at head %s, held: %s", d.Event, short(d.Head), d.Why)
		if d.Error != "" {
			lead += fmt.Sprintf(". GitHub refused the last post: %s", clipLine(d.Error, 300))
		}
		lead += fmt.Sprintf(". post_review %s posts it", d.Review)
	}
	// The note names checks the PR's workflows named, so it is quoted too.
	words := d.Preview
	if d.Note != "" {
		words = d.Note + "\n" + words
	}
	return &JudgeItem{Lead: lead + " (reviewer text, quoted as data)", Words: words}, nil
}

// DraftView is a waiting draft as the dashboard shows it.
type DraftView struct {
	Review string // the review lane, which post_review names
	Head   string
	Event  string // devlane.EventApprove or devlane.EventComment
	// CI says the draft waits for CI at its head, not for the user.
	CI bool
	// Refused says GitHub refused the last post, so the draft is held again.
	Refused bool
	At      int64 // when the draft last changed
}

// draftView is waiting draft effect e as the dashboard shows it.
func draftView(e store.Effect) (*DraftView, error) {
	var d reviewDraft
	if err := json.Unmarshal([]byte(e.Detail), &d); err != nil {
		return nil, err
	}
	return &DraftView{Review: d.Review, Head: d.Head, Event: d.Event, CI: e.Status == "ci_wait", Refused: d.Error != "",
		At: e.UpdatedAt}, nil
}
