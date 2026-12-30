package supervisor

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The kernel reviews each head a followed lane delivers, so no PR waits for
// the captain to ask. The review is a report lane on the PR at that head, the
// same lane a captain's submit_task with kind report and pr starts, so its
// findings reach the captain the same way. Each head gets one review: the
// event's dedup key and the existing report lanes on the PR keep a second
// one out, and a newer head closes an older head's review still under way.

type prReviewPayload struct {
	Head string `json:"head"`
}

// queuePRReview queues a review of the head l delivered as it starts
// following its PR. Its key holds the head, so a head is queued once however
// often l comes back to following on it. A review-only lane's key holds when
// it saw the head too, so a head its PR goes back to is queued again.
func (sv *Supervisor) queuePRReview(q store.Q, l *store.Lane) error {
	if l.Pack != lane.KindDev || l.PRURL == "" {
		return nil
	}
	head, at, err := Delivery(q, l.ID)
	if err != nil || head == "" {
		return err
	}
	key := "pr-review:" + l.ID + ":" + head
	if devlane.ReviewOnly(l) {
		key += ":" + strconv.FormatInt(at, 10)
	}
	_, _, err = store.InsertEvent(q, sv.now(), store.NewEvent{Source: "kernel", Type: "kernel.pr_review", LaneID: l.ID,
		DedupKey: key, Payload: prReviewPayload{Head: head}})
	return err
}

// prReview starts the review a kernel.pr_review event queued, unless the
// head is no longer the PR's, the PR is no longer followed or open, the repo
// turned PR review off, or a report lane on the PR reviews that head already.
func (sv *Supervisor) prReview(ev *store.Event) (outcome, error) {
	var p prReviewPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil || p.Head == "" {
		return outcome{}, reject("bad payload")
	}
	l, err := store.GetLane(sv.S.DB, ev.LaneID)
	if errors.Is(err, store.ErrNotFound) {
		return outcome{result: "no PR review: the lane is gone"}, nil
	}
	if err != nil {
		return outcome{}, err
	}
	skip := func(why string) (outcome, error) {
		return outcome{"no PR review of " + short(p.Head) + ": " + why, func(tx *sql.Tx) error {
			return sv.audit(tx, l, 0, ev.ID, "pr_review_skipped", short(p.Head)+": "+why)
		}}, nil
	}
	rc, err := devlane.LoadRepoConfig(sv.S.DB, l.Repo)
	if err != nil {
		return outcome{}, err
	}
	// Enrolling a PR in review-only mode asks for its reviews, whatever the
	// repo says.
	if !rc.PRReviewOn() && !devlane.ReviewOnly(l) {
		return skip("PR review is off for the repo")
	}
	if !followed(l) && (l.FollowRound == "" || lane.Terminal(lane.State(l.State))) {
		return skip("the kernel no longer follows " + firstOf(l.PRURL, "its PR"))
	}
	if f, err := store.GetForgePR(sv.S.DB, l.ID); err == nil && f.PRURL == l.PRURL {
		if st := DecodePRStatus(f.Status); st != nil && st.State != "" && st.State != "OPEN" {
			return skip("the PR is " + strings.ToLower(st.State))
		}
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return outcome{}, err
	}
	head, err := DeliveredHead(sv.S.DB, l.ID)
	if err != nil {
		return outcome{}, err
	}
	if head != p.Head {
		return skip("the PR's head is " + short(head) + " now")
	}
	n := prNumber(l.PRURL)
	if n <= 0 {
		return skip(fmt.Sprintf("no PR number in %q", l.PRURL))
	}
	lanes, err := store.PRReportLanes(sv.S.DB)
	if err != nil {
		return outcome{}, err
	}
	var older []*store.Lane // the kernel's reviews of older heads still under way
	ours, first := 0, true
	for i := range lanes {
		c := &lanes[i]
		if c.PR != n || !sameRepo(c, l) {
			continue
		}
		// A captain's report not yet at a head fetches the PR's head when
		// it starts, which is this one or newer. A review of this head that
		// a newer head closed before it reported doesn't count, so a PR
		// that goes back to the head gets it reviewed.
		superseded := c.State == string(lane.Closed) && c.Report == ""
		if c.StartAt == head && !superseded || c.StartAt == "" && !lane.Terminal(lane.State(c.State)) {
			return skip("lane " + c.ID + " reviews it")
		}
		// Only a review that reported counts: a superseded one closed with
		// nothing to show.
		if c.Report != "" && (c.State == string(lane.Done) || c.State == string(lane.Closed)) {
			first = false
		}
		if c.PRReviewOf == l.ID {
			ours++
			if !lane.Terminal(lane.State(c.State)) {
				older = append(older, c)
			}
		}
	}
	c := Command{Repo: l.Repo, Kind: lane.KindReport, PR: n, WorkspaceID: l.WorkspaceID}
	if _, err := sv.defaults.resolveCommand(sv.S.DB, &c); err != nil {
		return outcome{}, reject("PR review: %v", err)
	}
	a, ok := sv.adapterNamed(c.Harness)
	if !ok {
		return outcome{}, reject("PR review: harness %s is not configured on this supervisor", c.Harness)
	}
	// The review runs factory-reviewer's skills, never a bare review.
	if !a.Caps().LoadSkills {
		return skip("harness " + c.Harness + " can't load a skills pack")
	}
	if cur, pinned, err := skills.Current(sv.S.DB); err != nil {
		return outcome{}, err
	} else if !pinned || cur.Reviewer == skills.ReviewerAbsent {
		return skip("no skills pack with " + skills.ReviewerPlugin + " is pinned")
	}
	id := ""
	for k := ours + 1; id == ""; k++ {
		id = fmt.Sprintf("%s-p%d", l.ID, k)
		if _, err := store.GetLane(sv.S.DB, id); err == nil {
			id = ""
		} else if !errors.Is(err, store.ErrNotFound) {
			return outcome{}, err
		}
	}
	var drops func(*sql.Tx) error
	for _, o := range older {
		drop, err := sv.dropReview(ev.ID, o, "superseded: the PR's head is "+short(head)+" now")
		if err != nil {
			return outcome{}, err
		}
		drops = then(drops, drop)
	}
	r := &store.Lane{ID: id, Pack: lane.KindReport, Title: clipLine(fmt.Sprintf("review PR #%d at %s", n, short(head)), 72),
		Task: prReviewTask(l.PRURL, n, head, first), Repo: l.Repo, BaseBranch: l.BaseBranch, Branch: "ak/" + id,
		Worktree: filepath.Join(sv.cfg.Home, "worktrees", id), WorktreeState: "none", Delivery: devlane.DeliverNone,
		CreatedAt: sv.now(), OriginURL: l.OriginURL, PushURL: l.PushURL, Harness: c.Harness, Model: c.Model,
		ReasoningEffort: c.ReasoningEffort, ModelSource: c.ModelSource, EffortSource: c.EffortSource, PR: n,
		StartAt: head, PRReviewOf: l.ID, WorkspaceID: l.WorkspaceID}
	result := fmt.Sprintf("PR review of %s started in lane %s", short(head), id)
	if len(older) > 0 {
		result += fmt.Sprintf("; %d review(s) of older heads closed", len(older))
	}
	return outcome{result, then(drops, func(tx *sql.Tx) error {
		if err := store.InsertLane(tx, r); err != nil {
			return err
		}
		if err := store.BindLaneMemory(tx, r); err != nil {
			return err
		}
		if err := sv.move(tx, r, lane.Submit, lane.Kernel, ev.ID, 0,
			fmt.Sprintf("review of PR #%d at %s, for lane %s", n, head, l.ID)); err != nil {
			return err
		}
		return sv.audit(tx, l, 0, ev.ID, "pr_review_started", fmt.Sprintf("lane %s reviews %s", id, head))
	})}, nil
}

// queuePRReviewEnd queues the close of the kernel's reviews of l's PR still
// under way as l ends, since the PR they review merged or closed, or the
// kernel stopped following it.
func (sv *Supervisor) queuePRReviewEnd(q store.Q, l *store.Lane) error {
	if l.Pack != lane.KindDev || l.PRURL == "" {
		return nil
	}
	lanes, err := store.PRReportLanes(q)
	if err != nil {
		return err
	}
	for _, c := range lanes {
		if c.PRReviewOf == l.ID && !lane.Terminal(lane.State(c.State)) {
			_, _, err := store.InsertEvent(q, sv.now(), store.NewEvent{Source: "kernel", Type: "kernel.pr_review_end",
				LaneID: l.ID, DedupKey: fmt.Sprintf("pr-review-end:%s:%d", l.ID, sv.now())})
			return err
		}
	}
	return nil
}

// prReviewEnd closes the kernel's reviews of an ended lane's PR that haven't
// finished. A finished one stays.
func (sv *Supervisor) prReviewEnd(ev *store.Event) (outcome, error) {
	l, err := store.GetLane(sv.S.DB, ev.LaneID)
	if errors.Is(err, store.ErrNotFound) {
		return outcome{result: "the lane is gone"}, nil
	}
	if err != nil {
		return outcome{}, err
	}
	if !lane.Terminal(lane.State(l.State)) {
		return outcome{result: "lane " + l.ID + " is " + l.State + " again"}, nil
	}
	lanes, err := store.PRReportLanes(sv.S.DB)
	if err != nil {
		return outcome{}, err
	}
	var drops func(*sql.Tx) error
	closed := 0
	for i := range lanes {
		c := &lanes[i]
		if c.PRReviewOf != l.ID || lane.Terminal(lane.State(c.State)) {
			continue
		}
		drop, err := sv.dropReview(ev.ID, c, "lane "+l.ID+" is "+l.State+": the kernel no longer follows the PR")
		if err != nil {
			return outcome{}, err
		}
		drops, closed = then(drops, drop), closed+1
	}
	return outcome{fmt.Sprintf("%d PR review(s) closed", closed), drops}, nil
}

// prNumber is the N of a PR URL ending /pull/N, or 0.
func prNumber(url string) int {
	i := strings.LastIndex(url, "/pull/")
	if i < 0 {
		return 0
	}
	n, err := strconv.Atoi(url[i+len("/pull/"):])
	if err != nil {
		return 0
	}
	return n
}

// prReviewTask is the task of a kernel-started PR review: what a captain
// names when it asks for one, the head, and whether an earlier head of the
// PR was reviewed, which sets how deep the skill goes.
func prReviewTask(url string, n int, head string, first bool) string {
	seen := "An earlier head of this PR was reviewed already."
	if first {
		seen = "This is the first head of this PR to be reviewed."
	}
	return fmt.Sprintf("Review PR #%d (%s) at head %s with the factory-reviewer review-pr skill. "+
		"The kernel started this review because the PR got a new head. %s "+
		"Name the head you reviewed, %s, in your verdict.", n, url, head, seen, head)
}
