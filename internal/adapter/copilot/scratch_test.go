package copilot

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
)

// The launch script points TMPDIR and GOTMPDIR at the lane's scratch dir,
// after the env pipe so the supervisor's own TMPDIR can't win.
func TestLaunchScriptScratch(t *testing.T) {
	a := &Adapter{}
	s := a.launchScript(adapter.LaunchSpec{LaneID: "l1", RunDir: "/r", Worktree: "/w", Scratch: "/h/tmp/l1"})
	line := "export TMPDIR='/h/tmp/l1' GOTMPDIR='/h/tmp/l1'\n"
	i, pipe := strings.Index(s, line), strings.Index(s, ". '/r/")
	if i < 0 || pipe < 0 || i < pipe {
		t.Fatalf("script:\n%s", s)
	}
	if s := a.launchScript(adapter.LaunchSpec{LaneID: "l1", RunDir: "/r", Worktree: "/w"}); strings.Contains(s, "TMPDIR") {
		t.Fatalf("a run with no scratch dir sets TMPDIR:\n%s", s)
	}
}
