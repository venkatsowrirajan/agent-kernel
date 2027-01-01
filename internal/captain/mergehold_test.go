package captain

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// A lane on a fix round for its PR, verifying or still working, says the PR
// is not ready to merge. Following with no round, it doesn't.
func TestGuidanceRoundNotMergeReady(t *testing.T) {
	c := &Service{}
	for _, st := range []string{"verifying", "running", "queued"} {
		v := supervisor.LaneView{Lane: store.Lane{ID: "l1", State: st, Delivery: devlane.DeliverPR,
			PRURL: "https://example.invalid/pull/1", FollowRound: "review"}}
		if got := c.guidance(v, false); !strings.Contains(got, "not ready to merge") {
			t.Fatalf("%s: %q", st, got)
		}
	}
	v := supervisor.LaneView{Lane: store.Lane{ID: "l1", State: "following", Delivery: devlane.DeliverPR,
		PRURL: "https://example.invalid/pull/1"}}
	if got := c.guidance(v, false); strings.Contains(got, "not ready to merge") {
		t.Fatalf("following: %q", got)
	}
}

// A PR merged without commits the lane still has: the next step says to land
// them in a follow-up, not that nothing is lost.
func TestNextStepMergedWithoutCommits(t *testing.T) {
	c := &Service{}
	v := supervisor.LaneView{Lane: store.Lane{ID: "l1", State: "done", Delivery: devlane.DeliverPR,
		FollowEnd: "merged", PRURL: "https://example.invalid/pull/1",
		OutcomeReason: "https://example.invalid/pull/1 merged; cleanup refused: not landed: 1 " +
			devlane.MissingCommits + " origin/main: abc1234 (1 file differs); land it first, or discard the lane"}}
	got := c.nextStep(v, false)
	if !strings.Contains(got, "abc1234") || !strings.Contains(got, "follow-up") || strings.Contains(got, "nothing is lost") {
		t.Fatalf("merged without commits: %q", got)
	}
}
