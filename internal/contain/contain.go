// Package contain runs a lane's processes in a user namespace of their own,
// with RLIMIT_NPROC as the run's process cap.
//
// The kernel host is a cgroup v2 container whose cgroup fs is read-only and
// can't be delegated, so a cgroup with pids.max and cgroup.kill isn't
// available. Since Linux 5.14, RLIMIT_NPROC is counted per user namespace:
// everything started in the run's namespace counts against the run's own
// limit, orphaned and setsid'd processes included, and nothing can leave
// the namespace or raise its hard limit. The kernel finds the run's
// processes by namespace to count them and to kill them all when the run
// ends.
//
// What this can't catch: work a run hands to a daemon outside its namespace
// (an hc core, a tmux server, docker, systemd --user) starts outside it, so
// it isn't counted or killed. Only the number of tasks is capped, not CPU or
// memory. And setuid programs such as sudo don't work inside a run.
//
// Containment needs Linux. On other systems Available says so, and lanes
// run with no process cap.
package contain

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// CapVar sets how many tasks (processes and threads) one run may have at
// once. 0 turns containment off.
const CapVar = "AK_PROC_CAP"

// DefaultCap is the cap when CapVar is unset. A runaway stops within
// seconds at well under 1% of the host container's pids.max (464276), so
// ssh, the captain and other lanes stay usable, and even 30 live lanes all
// running away stay far below the 216,000 processes of the fork chain that
// prompted this. The kernel's own go test ./... check peaks well below it.
const DefaultCap = 4096

// CapFromEnv reads CapVar with getenv: DefaultCap when unset, and an error
// unless it is a whole number, 0 or more.
func CapFromEnv(getenv func(string) string) (int, error) {
	v := strings.TrimSpace(getenv(CapVar))
	if v == "" {
		return DefaultCap, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return DefaultCap, fmt.Errorf("%s: want a whole number, 0 or more, got %q", CapVar, v)
	}
	return n, nil
}

// Hard is the RLIMIT_NPROC a run with cap limit gets: twice the cap, and at
// least hardRoom above it. The watch kills the run at its cap, and the limit
// only backs it up. A chain of shells that exit when a fork fails unwinds
// within milliseconds of reaching the limit, too fast for a poll to see, so
// the watch has to see the run between the cap and the limit. A measured
// shim chain grew 2.5 tasks a millisecond, and on a loaded host the watch
// can run tens of milliseconds late, so a small cap needs more room than
// itself.
func Hard(limit int) int { return limit + max(limit, hardRoom) }

// hardRoom is the least room between a run's cap and its hard limit: about
// 400ms of a shim chain's growth.
const hardRoom = 1024

// ErrNeedsLinux is why containment is unavailable on a system other than
// Linux, which has no user namespaces.
var ErrNeedsLinux = fmt.Errorf("process containment needs Linux user namespaces, which %s doesn't have", osName())

func osName() string {
	if runtime.GOOS == "darwin" {
		return "macOS"
	}
	return runtime.GOOS
}

var (
	availOnce sync.Once
	availErr  error
)

// Available is Probe's answer, asked once per process.
func Available() error {
	availOnce.Do(func() { availErr = Probe() })
	return availErr
}

// CapMessage is what a run that hit its cap is told and records.
func CapMessage(limit int) string {
	return fmt.Sprintf("the run hit its process cap of %d (%s), so the kernel killed all of its processes", limit, CapVar)
}
