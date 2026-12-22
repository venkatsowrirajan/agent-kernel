package captain

import (
	"regexp"
	"strings"

	"github.com/venkata91/agent-kernel/internal/store"
)

// sessionIDPattern bounds the ids the kernel accepts, so a recorded id is
// safe to print in a resume command.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// DetectCaptain works out which assistant session started this captain MCP
// server from the server's own environment, never from tool input. Copilot
// CLI sets COPILOT_AGENT_SESSION_ID and Claude Code sets
// CLAUDE_CODE_SESSION_ID on the MCP servers they start; both resume by that
// id. When both are set, one was inherited from an outer session, so neither
// can be trusted and the harness is unknown. agy and other harnesses give no
// verified marker, so they are unknown with no id. wd is the server's working
// directory, used when the harness doesn't name the session's own.
func DetectCaptain(getenv func(string) string, wd string) store.CaptainSession {
	copilot := getenv("COPILOT_AGENT_SESSION_ID") != "" || getenv("COPILOT_CLI") == "1"
	claude := getenv("CLAUDE_CODE_SESSION_ID") != "" || getenv("CLAUDECODE") == "1"
	cs := store.CaptainSession{Harness: "unknown", Cwd: wd}
	var dir string
	switch {
	case copilot && claude:
		return cs
	case copilot:
		cs.Harness, cs.SessionID, dir = "copilot", getenv("COPILOT_AGENT_SESSION_ID"), getenv("COPILOT_SESSION_CWD")
	case claude:
		cs.Harness, cs.SessionID, dir = "claude-code", getenv("CLAUDE_CODE_SESSION_ID"), getenv("CLAUDE_PROJECT_DIR")
	default:
		return cs
	}
	if !sessionIDPattern.MatchString(cs.SessionID) {
		cs.SessionID = ""
	}
	if dir != "" && !strings.ContainsAny(dir, "\x00\r\n") {
		cs.Cwd = dir
	}
	return cs
}

// touchCaptain records that the captain session was seen now. It is
// bookkeeping only, so a failure never fails the tool call.
func (c *Service) touchCaptain() {
	if c.Captain == nil {
		return
	}
	_ = store.TouchCaptainSession(c.S.DB, *c.Captain, c.now())
}
