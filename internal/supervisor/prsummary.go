package supervisor

import (
	"slices"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// CachedPRSummary applies the poller's CI rules to a stored read. A configured
// review must approve this exact head; a judge override is never approval.
// With review off there is no review to wait for. This is not merge authority.
func CachedPRSummary(l *store.Lane, st *devlane.PRStatus, deliveredHead string, reviewEnabled bool) (ci, review string, ready bool) {
	f := factsOf(st, l, deliveredHead)
	ci, review = "pending", "pending"
	switch {
	case f.failing():
		ci = "red"
	case f.green:
		ci = "green"
	case !st.RequiredKnown || !f.matches:
		ci = "unknown"
	}
	switch {
	case f.changesAsked:
		review = "changes_requested"
	case l.ProceedVerdict != 0:
		review = "judge_override"
	case st.Head != "" && l.ReviewedHead == st.Head:
		review = "approved"
	case !reviewEnabled:
		review = "none"
	}
	return ci, review, f.green && (review == "approved" || review == "none")
}

// MergeAdvisable reports whether a PR read may advise merging lane l. This is
// policy, not a test of how fresh the read is. Only a done lane or a lane the
// kernel follows gets merge advice. A failed, cancelled or parked lane has
// something else to settle first, and a closed lane is past merging. The
// attention feed differs for following lanes: it gives them no merge_ready,
// and dash's owes view leaves them out too (internal/dash/owes.go:37).
func MergeAdvisable(l *store.Lane) bool {
	s := lane.State(l.State)
	return s == lane.Done || s == lane.Following
}

// RoundHold says why lane l's PR is not ready to merge while a fix round on
// it has work the PR doesn't have yet, or "" when no round is under way. A
// merge then would leave the round's commits behind, for cleanup to find.
// MergeGates' lane gate holds the kernel's own merge in the same state.
func RoundHold(l *store.Lane) string {
	if l.PRURL == "" || l.FollowRound == "" || l.FollowEnd != "" {
		return ""
	}
	switch lane.State(l.State) {
	case lane.Verifying:
		return "the lane is verifying new commits for its PR, so the PR is not ready to merge until the kernel pushes them"
	case lane.Queued, lane.Running, lane.Parked:
		return "a " + l.FollowRound + " fix round is under way on the lane, so the PR is not ready to merge until " +
			"the kernel pushes its commits"
	}
	return ""
}

// What a green PR's merge item leads with when the kernel doesn't recommend
// merging it. The dashboard's merge card reads the same words (dash's
// KindName), so chat and the dashboard never disagree.
const (
	GreenNoReview  = "PR green, no PR review on this head"
	GreenUnclean   = "PR green, review not clean"
	GreenNoVerdict = "PR green, " + NoVerdictWords
)

// ReviewHold says why the kernel doesn't recommend merging lane l's green
// PR, from the review gate of MergeGates on the PR's current head. It is ""
// when a clean typed review verdict on that exact head holds the gate,
// GreenNoVerdict when a review ran on it and recorded no verdict,
// GreenNoReview when no verdict is stored on it, and GreenUnclean otherwise.
func ReviewHold(q store.Q, l *store.Lane, now int64) (string, error) {
	gs, err := MergeGates(q, MergeInput{Lane: l, Now: now})
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(gs, func(g MergeGate) bool { return g.Name == GateReview })
	switch {
	case i < 0:
		return GreenNoReview, nil
	case gs[i].Holds:
		return "", nil
	case gs[i].NoVerdict:
		return GreenNoVerdict, nil
	case gs[i].Missing:
		return GreenNoReview, nil
	}
	return GreenUnclean, nil
}
