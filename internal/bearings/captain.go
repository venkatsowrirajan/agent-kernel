package bearings

import (
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Captain is the most recent assistant session that ran the captain MCP
// server, with the command that resumes it when its harness and id are known.
type Captain struct {
	store.CaptainSession
	Resume string `json:"resume,omitempty"`
}

// resumeFlags are the harnesses whose resume-by-id command was verified.
var resumeFlags = map[string]string{
	"copilot":     "copilot --resume ",
	"claude-code": "claude --resume ",
}

// LatestCaptain reads the most recent captain session, or nil.
func LatestCaptain(q store.Q) (*Captain, error) {
	cs, err := store.LatestCaptainSession(q)
	if err != nil || cs == nil {
		return nil, err
	}
	c := &Captain{CaptainSession: *cs}
	if cmd, ok := resumeFlags[cs.Harness]; ok && cs.SessionID != "" {
		c.Resume = cmd + cs.SessionID
		if cs.Cwd != "" {
			c.Resume = "cd " + shellQuote(cs.Cwd) + " && " + c.Resume
		}
	}
	return c, nil
}

// CaptainLine describes c in one line ending in a newline, or "" for nil.
func CaptainLine(c *Captain, now int64) string {
	if c == nil {
		return ""
	}
	harness := c.Harness
	if harness == "" || harness == "unknown" {
		harness = "unknown harness"
	}
	s := fmt.Sprintf("Captain session: %s", harness)
	if c.SessionID != "" {
		s += " " + c.SessionID
	}
	if c.Cwd != "" {
		s += " in " + c.Cwd
	}
	s += fmt.Sprintf(", last seen %s ago.", age(max(now-c.SeenAt, 0)))
	switch {
	case c.Resume != "":
		s += " Resume it with: " + c.Resume
	case c.SessionID == "":
		s += " Its session id is unknown, so it can't be resumed by id."
	default:
		s += " The kernel doesn't know how to resume this harness by id."
	}
	return s + "\n"
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
