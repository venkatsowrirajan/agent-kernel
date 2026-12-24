package captain

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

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
// output rather than the ak commands a person at a terminal types.
func WatchCommand(cursor int64, captain bool) string {
	flag := ""
	if captain {
		flag = " -captain"
	}
	return fmt.Sprintf("%s attention -wait%s -since %d -timeout %s", akCommand(), flag, cursor, shortDuration(WatchTimeout))
}

// watchLine says where a captain's background watch starts, from cursor,
// and how to run it. A captain without a background shell uses
// wait_attention instead.
func watchLine(cursor int64) string {
	return fmt.Sprintf("watch: cursor %d. Unless a watch is already running (one watch covers all lanes), run `%s` "+
		"as a background shell command (Claude Code: Bash with run_in_background; Copilot CLI: bash with mode async). "+
		"It exits when something new needs the user, and that wakes your session: relay what it printed, then start the "+
		"command it ends with. Exit %d means nothing new yet: start it again while lanes are busy. Exit 1 is an error "+
		"(no supervisor, say): call needs_attention, which starts one, and run the command it gives. "+
		"Without a background shell, call wait_attention.\n", cursor, WatchCommand(cursor, true), ExitWaitTimeout)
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
	if plainWord.MatchString(self) {
		return self
	}
	return "'" + strings.ReplaceAll(self, "'", `'\''`) + "'"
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

// AttentionWatch is needs_attention: what is open now, then where a
// background watch for anything newer starts.
func (c *Service) AttentionWatch() (string, error) {
	cursor, err := store.MaxAttention(c.S.DB)
	if err != nil {
		return "", err
	}
	out, err := c.Attention()
	if err != nil {
		return "", err
	}
	return out + "\n" + watchLine(cursor), nil
}
