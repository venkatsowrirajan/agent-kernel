package claude

import (
	"path/filepath"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
)

// The transcript sits where Claude Code writes it: under the config dir the
// run uses, in a project dir named for the worktree.
func TestTranscriptPath(t *testing.T) {
	user := t.TempDir()
	t.Setenv(ConfigEnv, user)
	s := adapter.LaunchSpec{Worktree: "/home/u/.agent-kernel/worktrees/l1_x", HarnessSessionID: "abc", AKHome: "/ak"}
	a := &Adapter{}
	if got, want := a.TranscriptPath(s), filepath.Join(user, "projects", "-home-u--agent-kernel-worktrees-l1-x", "abc.jsonl"); got != want {
		t.Errorf("unpinned: got %s, want %s", got, want)
	}
	s.Skills = "/pack"
	if got, want := a.TranscriptPath(s), "/ak/worker-home/claude/projects/-home-u--agent-kernel-worktrees-l1-x/abc.jsonl"; got != want {
		t.Errorf("pinned: got %s, want %s", got, want)
	}
	if got := (&Adapter{HarnessName: "muse", Bridge: true}).TranscriptPath(s); got != "" {
		t.Errorf("bridge: got %s", got)
	}
}
