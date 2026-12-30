package supervisor

import (
	"database/sql"
	"fmt"
	"strconv"

	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A review-only lane follows a PR, often someone else's and often from a
// fork, only to review it. It has no worktree and runs no worker, so the
// kernel never pushes to the PR. What it acts on in a read of the PR is
// small: the PR ending ends the lane, a new base becomes the lane's base,
// and a new head gets one review.

// followReview acts on read st of review-only lane l's PR, in the read's
// transaction. It starts no fix round and raises no thread, CI failure or
// conflict: someone else owns the PR.
func (sv *Supervisor) followReview(tx *sql.Tx, l *store.Lane, st *devlane.PRStatus) error {
	if st.State == "MERGED" || st.State == "CLOSED" {
		step, ch := sv.prEnded(l, st.State, "")
		if err := ch(tx); err != nil {
			return err
		}
		return sv.step(tx, l, 0, 0, step)
	}
	if l.State != string(lane.Following) {
		return nil
	}
	if st.Base != "" && st.Base != l.BaseBranch && devlane.ValidBranch(st.Base) {
		was := l.BaseBranch
		l.BaseBranch = st.Base
		if err := store.SetLaneBase(tx, l.ID, l.BaseBranch, sv.now()); err != nil {
			return err
		}
		if err := sv.audit(tx, l, 0, 0, "follow_base", fmt.Sprintf("%s now merges into %s, not %s", l.PRURL,
			l.BaseBranch, was)); err != nil {
			return err
		}
	}
	if st.Head != "" {
		if err := sv.settleDrafts(tx, l, st); err != nil {
			return err
		}
	}
	head, err := DeliveredHead(tx, l.ID)
	if err != nil || st.Head == "" || st.Head == head {
		return err
	}
	// The kernel never pushes here, so a head it didn't see is new: no read
	// can race its own push. The key holds the time, so a head the PR comes
	// back to is the latest again.
	e, err := store.EnsureEffect(tx, sv.now(), l.ID, "review_head",
		"review-head:"+l.ID+":"+st.Head+":"+strconv.FormatInt(sv.now(), 10))
	if err != nil {
		return err
	}
	if err := store.FinishEffect(tx, sv.now(), e.ID, "done", st.Head, l.PRURL); err != nil {
		return err
	}
	if err := sv.audit(tx, l, 0, 0, "review_head", fmt.Sprintf("%s moved to %s; the kernel reviews it",
		l.PRURL, short(st.Head))); err != nil {
		return err
	}
	return sv.queuePRReview(tx, l)
}

// reviewOnlyEnded is prEnded for review-only lane l, which has nothing to
// clean up or keep: its PR merged or closed, so the lane ends.
func (sv *Supervisor) reviewOnlyEnded(l *store.Lane, state string) (app.Step, app.Change) {
	step, end, how := app.Step{Kind: app.Withdrawn, Detail: l.PRURL + " closed without merging"}, "closed", " was closed without merging"
	if state == "MERGED" {
		step, end, how = app.Step{Kind: app.Landed, Detail: l.PRURL + " merged"}, "merged", " merged"
	}
	return step, func(tx *sql.Tx) error {
		l.FollowRound, l.FollowBrief, l.VerifyStep = "", "", ""
		l.FollowEnd, l.OutcomeReason = end, l.PRURL+how+"; the kernel stopped reviewing it"
		return sv.retirePRReplies(tx, l)
	}
}
