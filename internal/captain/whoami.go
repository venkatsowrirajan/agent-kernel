package captain

import (
	"database/sql"
	"regexp"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// sessionIDPattern bounds the ids the kernel accepts, so a recorded id is
// safe to print in a resume command.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// DetectCaptain works out which assistant session started this captain MCP
// server from the server's own environment, never from tool input. Copilot
// CLI sets COPILOT_AGENT_SESSION_ID and COPILOT_SESSION_CWD on the MCP servers
// it starts. A shell from its bash tool also exports COPILOT_CLI=1 and an id,
// but no COPILOT_SESSION_CWD, so without that the Copilot id is inherited and
// not trusted. Claude Code sets CLAUDE_CODE_SESSION_ID. Both resume by that
// id. When both harnesses' markers are set, one was inherited from an outer
// session, so neither can be trusted and the harness is unknown. agy and
// other harnesses give no verified marker, so they are unknown with no id. wd
// is the server's working directory, used when the harness doesn't name the
// session's own.
func DetectCaptain(getenv func(string) string, wd string) store.CaptainSession {
	copilotDir := getenv("COPILOT_SESSION_CWD")
	copilotShell := getenv("COPILOT_AGENT_SESSION_ID") != "" || getenv("COPILOT_CLI") == "1"
	claude := getenv("CLAUDE_CODE_SESSION_ID") != "" || getenv("CLAUDECODE") == "1"
	cs := store.CaptainSession{Harness: "unknown", Cwd: wd}
	var dir string
	switch {
	case copilotDir == "" && copilotShell, copilotDir != "" && claude:
		return cs
	case copilotDir != "":
		cs.Harness, cs.SessionID, dir = "copilot", getenv("COPILOT_AGENT_SESSION_ID"), copilotDir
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

// touchEvery is how long a captain session's seen_at may lag its tool calls.
const touchEvery = 30

// touchCaptain records that the captain session was seen now, at most once
// every touchEvery seconds. It is bookkeeping only, so a failure never fails
// the tool call.
func (c *Service) touchCaptain() {
	if c.Captain == nil {
		return
	}
	now := c.now()
	c.touchMu.Lock()
	defer c.touchMu.Unlock()
	if c.touched != 0 && now-c.touched < touchEvery {
		return
	}
	if err := c.S.Tx(func(tx *sql.Tx) error { return store.TouchCaptainSession(tx, *c.Captain, now) }); err == nil {
		c.touched = now
	}
}
