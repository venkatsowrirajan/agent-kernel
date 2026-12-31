package copilot

import (
	"os"
	"path/filepath"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
)

// TranscriptPath is <COPILOT_HOME>/session-state/<session id>/events.jsonl.
// A pinned run's COPILOT_HOME is WorkerHome, any other the one the
// supervisor's environment names, else ~/.copilot.
func (a *Adapter) TranscriptPath(s adapter.LaunchSpec) string {
	if s.HarnessSessionID == "" {
		return ""
	}
	home := WorkerHome(s.AKHome)
	if s.Skills == "" {
		p, err := a.Profile(os.Environ())
		if err != nil {
			return ""
		}
		home = p.ConfigPaths[0]
	}
	return filepath.Join(home, "session-state", s.HarnessSessionID, "events.jsonl")
}

// TranscriptFormat is transcript.Copilot.
func (a *Adapter) TranscriptFormat() string { return "copilot" }
