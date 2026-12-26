package copilot

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/goenv"
)

// The launch script points TMPDIR and GOTMPDIR at the run's tmp dir,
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
		t.Fatalf("a run with no tmp dir sets TMPDIR:\n%s", s)
	}
}

// The launch script caps the worker's Go builds after the env pipe, and
// before the cd, so go env reads no worktree's go.mod.
func TestLaunchScriptGo(t *testing.T) {
	a := &Adapter{}
	g := goenv.Settings{P: 4, Procs: 15}
	s := a.launchScript(adapter.LaunchSpec{LaneID: "l1", RunDir: "/r", Worktree: "/w", Go: g})
	i, pipe, cd := strings.Index(s, g.Script()), strings.Index(s, ". '/r/"), strings.Index(s, "cd '/w'")
	if g.Script() == "" || i < 0 || pipe < 0 || i < pipe || cd < i {
		t.Fatalf("script:\n%s", s)
	}
	if s := a.launchScript(adapter.LaunchSpec{LaneID: "l1", RunDir: "/r", Worktree: "/w"}); strings.Contains(s, "GOFLAGS") {
		t.Fatalf("zero settings set GOFLAGS:\n%s", s)
	}
}
