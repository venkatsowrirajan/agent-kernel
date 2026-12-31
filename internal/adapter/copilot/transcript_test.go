package copilot

import (
	"path/filepath"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
)

// The transcript is the session's events.jsonl under the COPILOT_HOME the
// run uses.
func TestTranscriptPath(t *testing.T) {
	user := t.TempDir()
	t.Setenv("COPILOT_HOME", user)
	s := adapter.LaunchSpec{Worktree: "/w", HarnessSessionID: "abc", AKHome: "/ak"}
	a := &Adapter{}
	if got, want := a.TranscriptPath(s), filepath.Join(user, "session-state", "abc", "events.jsonl"); got != want {
		t.Errorf("unpinned: got %s, want %s", got, want)
	}
	s.Skills = "/pack"
	if got, want := a.TranscriptPath(s), "/ak/worker-home/copilot/session-state/abc/events.jsonl"; got != want {
		t.Errorf("pinned: got %s, want %s", got, want)
	}
}
