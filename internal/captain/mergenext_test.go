package captain

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// A merge_ready item's next step suggests merging only when no review hold
// stands, and its text leads with the hold when one does.
func TestMergeReadyNext(t *testing.T) {
	for _, c := range []struct {
		hold, want string
		merge      bool
	}{
		{"", "merge the PR yourself if you agree", true},
		{supervisor.GreenNoReview, "only after a clean PR review of this exact head", false},
		{supervisor.GreenUnclean, "isn't clean, so the kernel doesn't recommend merging it", false},
	} {
		j := &supervisor.JudgeItem{Lead: "CI is green on the delivered head abc", Hold: c.hold}
		got := judgeNext(supervisor.AttnMergeReady, j)
		if !strings.Contains(got, c.want) || strings.Contains(got, "merge the PR yourself") != c.merge {
			t.Errorf("hold %q: next %q", c.hold, got)
		}
		if text := j.Text(); c.hold != "" && text != c.hold+": "+j.Lead || c.hold == "" && text != j.Lead {
			t.Errorf("hold %q: text %q", c.hold, text)
		}
	}
}
