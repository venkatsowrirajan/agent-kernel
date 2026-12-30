package claude

import (
	"os"
	"path/filepath"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
)

// TranscriptPath is <config dir>/projects/<project>/<session id>.jsonl,
// where Claude Code names the project for the worktree's absolute path with
// every character but a letter or digit turned into "-". A pinned run's
// config dir is WorkerHome, any other the one the supervisor's environment
// names. A bridge harness keeps none the kernel knows.
func (a *Adapter) TranscriptPath(s adapter.LaunchSpec) string {
	if a.Bridge || s.HarnessSessionID == "" {
		return ""
	}
	dir := WorkerHome(s.AKHome)
	if s.Skills == "" {
		p, err := a.Profile(os.Environ())
		if err != nil {
			return ""
		}
		dir = p.ConfigPaths[0]
	}
	wt, err := filepath.Abs(s.Worktree)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "projects", projectDir(wt), s.HarnessSessionID+".jsonl")
}

// TranscriptFormat is transcript.Claude.
func (a *Adapter) TranscriptFormat() string { return "claude" }

func projectDir(path string) string {
	b := []byte(path)
	for i, c := range b {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9') {
			b[i] = '-'
		}
	}
	return string(b)
}
