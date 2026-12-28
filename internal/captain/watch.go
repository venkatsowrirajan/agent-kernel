package captain

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// WatchTimeout is the -timeout of the watch command a captain runs in the
// background. When it passes with nothing new, the watch exits with
// ExitWaitTimeout and the captain starts it again while lanes are busy.
const WatchTimeout = 2 * time.Hour

// ExitWaitTimeout is the status `ak attention -wait` exits with when its
// timeout passes with nothing new: the same as GNU timeout's, and distinct
// from an error's 1.
const ExitWaitTimeout = 124

// WatchCommand is the shell command that waits for attention items newer
// than cursor. It names ak by its path unless the ak on PATH is this one, so
// a captain's shell runs it even when the plugin's build isn't on PATH. With
// captain set it passes -captain, which keeps the captain tool names in the
// output rather than the ak commands a person at a terminal types. A home
// other than ~/.agent-kernel goes in as an AK_HOME= prefix: the MCP server
// may be the only process that has it set, and the captain's shell would
// watch the default kernel instead. A workspace other than "" goes in as
// -workspace, so the watch wakes only for that workspace's items. A session
// other than 0 is the captain session's row, which the watch records itself
// against while it waits so the dashboard can tell a captain is listening.
func WatchCommand(home string, cursor int64, captain bool, workspace string, session int64) string {
	flag := ""
	if captain {
		flag = " -captain"
	}
	if session > 0 {
		flag += fmt.Sprintf(" -session %d", session)
	}
	if workspace != "" {
		flag += " -workspace " + shellWord(workspace)
	}
	prefix := ""
	if home != "" && !isDefaultHome(home) {
		prefix = "AK_HOME=" + shellWord(home) + " "
	}
	return fmt.Sprintf("%s%s attention -wait%s -since %d -timeout %s", prefix, akCommand(), flag, cursor, shortDuration(WatchTimeout))
}

func isDefaultHome(home string) bool {
	u, err := os.UserHomeDir()
	return err == nil && filepath.Clean(home) == filepath.Join(u, ".agent-kernel")
}

// noWatch is the watch line when no supervisor runs: a watch would only
// exit 1 again, so the captain fixes setup first.
const noWatch = "watch: none. No supervisor is running, so nothing new will be recorded and a watch would only fail: " +
	"don't start one until check_setup's problems are fixed; then needs_attention starts a supervisor and gives the command.\n"

// watchLine says where a captain's background watch starts, from cursor,
// and how to run it; detail adds why each exit means what it does. A captain without a background shell uses
// wait_attention instead. The watch covers workspace, "" for every one.
func (c *Service) watchLine(cursor int64, detail bool, workspace string) string {
	if Leader(c.Home) == nil {
		return noWatch
	}
	if !detail {
		return fmt.Sprintf("watch: cursor %d. Unless one runs already (one covers all lanes), run `%s` as a background "+
			"shell command (Claude Code: Bash with run_in_background; Copilot CLI: bash with mode async). When it exits, "+
			"relay what it printed and start the command it ends with. Exit %d: nothing new, start it again while lanes "+
			"are busy. Exit 1: call needs_attention. Without a background shell, call wait_attention.\n",
			cursor, WatchCommand(c.Home, cursor, true, workspace, c.sessionRow()), ExitWaitTimeout)
	}
	return fmt.Sprintf("watch: cursor %d. Unless a watch is already running (one watch covers all lanes), run `%s` "+
		"as a background shell command (Claude Code: Bash with run_in_background; Copilot CLI: bash with mode async). "+
		"It exits when something new needs the user, and that wakes your session: relay what it printed "+
		"(while away, post nothing but your own tool failures), then start the command it ends with. "+
		"Exit %d means nothing new yet: start it again while lanes are busy. Exit 1 is an error "+
		"(no supervisor, say): call needs_attention, which starts one, and run the command it gives. "+
		"Without a background shell, call wait_attention.\n", cursor, WatchCommand(c.Home, cursor, true, workspace, c.sessionRow()), ExitWaitTimeout)
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./+:@%=-]+$`)

func akCommand() string {
	self, err := os.Executable()
	if err != nil {
		return "ak"
	}
	if onPath, err := exec.LookPath("ak"); err == nil && sameFile(onPath, self) {
		return "ak"
	}
	return shellWord(self)
}

// shellWord quotes s for a POSIX shell when it needs it.
func shellWord(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func sameFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi) || filepath.Clean(a) == filepath.Clean(b)
}

// shortDuration writes 1h rather than 1h0m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// sessionRow is the captain session's row for its watch to record itself
// against, or 0 when there is none. It is bookkeeping only, so a failed
// read gives 0.
func (c *Service) sessionRow() int64 {
	if c.Captain == nil {
		return 0
	}
	id, _ := store.CaptainSessionRow(c.S.DB, *c.Captain)
	return id
}

// recordWatch records a wait_attention call as the captain session's watch
// for the dashboard. See RecordWatch.
func (c *Service) recordWatch(timeout time.Duration) func() {
	return c.RecordWatch(c.sessionRow(), timeout)
}

// RecordWatch records this process as a watch of captain session row
// session for the dashboard, with a deadline timeout from now, and returns
// what removes it. Each watch has its own record, so when a shell watch and
// wait_attention overlap, in either order, the one that ends first leaves
// the other's alone. Like the wait itself, it is bookkeeping only: a failed
// write leaves the wait as it was.
func (c *Service) RecordWatch(session int64, timeout time.Duration) func() {
	if session == 0 {
		return func() {}
	}
	now := c.now()
	w := store.CaptainWatch{Session: session, PID: os.Getpid(), PIDStart: proc.StartTime(os.Getpid()), Started: now,
		Deadline: now + int64(timeout.Seconds())}
	if store.StartWatch(c.S.DB, w) != nil {
		return func() {}
	}
	return func() { store.EndWatch(c.S.DB, w) }
}

// AttentionWatch is needs_attention: what is open now, then where a
// background watch for anything newer starts. Both cover workspace, as
// scope reads it.
func (c *Service) AttentionWatch(detail bool, workspace string) (string, error) {
	sc, err := c.scope(workspace)
	if err != nil {
		return "", err
	}
	cursor, err := store.MaxAttention(c.S.DB)
	if err != nil {
		return "", err
	}
	out, err := c.attention(c.ensureNote(), detail, sc)
	if err != nil {
		return "", err
	}
	return out + "\n" + c.watchLine(cursor, detail, sc.name), nil
}
