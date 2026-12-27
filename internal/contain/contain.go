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
package contain

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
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

// rlimitNproc is RLIMIT_NPROC on Linux, which package syscall doesn't name.
const rlimitNproc = 6

// barrier holds the wrapped command until Box.Release has set its limit, so
// nothing it starts runs uncapped. fd is the read end of the release pipe.
const barrier = `read -r _ <&%[1]d || exit 125; exec %[1]d<&-; exec "$@"`

// Box is a command contained in a user namespace of its own.
type Box struct {
	Cap int
	// NS is the inode of the run's user namespace, set by Release.
	NS  uint64
	cmd *exec.Cmd
	w   *os.File
	// pin holds the namespace open from Release until Wait's last sweep.
	// The kernel reuses a dead namespace's inode, so without it a sweep
	// still running could kill another run's processes.
	pin *os.File
}

// Wrap makes cmd start in a user namespace of its own, mapped to the same
// uid and gid, held at a barrier until Release. Call it before cmd.Start,
// after setting cmd's other fields.
func Wrap(cmd *exec.Cmd, limit int) (*Box, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	fd := 3 + len(cmd.ExtraFiles)
	cmd.ExtraFiles = append(cmd.ExtraFiles, r)
	cmd.Args = append([]string{"/bin/sh", "-c", fmt.Sprintf(barrier, fd), "ak-contain", cmd.Path}, cmd.Args[1:]...)
	cmd.Path = "/bin/sh"
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	a := cmd.SysProcAttr
	a.Cloneflags |= syscall.CLONE_NEWUSER
	a.UidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}}
	a.GidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}}
	a.GidMappingsEnableSetgroups = false
	return &Box{Cap: limit, cmd: cmd, w: w}, nil
}

// Release sets the cap on the started command and lets it run. On an error
// the command is killed and Close should still be called. Cap can drop, as
// limits says.
func (b *Box) Release() error {
	pid := b.cmd.Process.Pid
	var own syscall.Rlimit
	if syscall.Getrlimit(rlimitNproc, &own) != nil {
		own.Max = ^uint64(0)
	}
	var hard uint64
	b.Cap, hard = limits(b.Cap, own.Max)
	lim := syscall.Rlimit{Cur: hard, Max: hard}
	_, _, errno := syscall.RawSyscall6(syscall.SYS_PRLIMIT64, uintptr(pid), rlimitNproc,
		uintptr(unsafe.Pointer(&lim)), 0, 0, 0)
	err := error(nil)
	if errno != 0 {
		err = fmt.Errorf("setting the process cap: %w", errno)
	} else if b.NS, err = b.pinNS(pid); err == nil && b.NS == proc.UserNS(0) {
		err = errors.New("the command did not get a user namespace of its own")
	}
	if err != nil {
		b.cmd.Process.Kill()
		b.Close()
		b.unpin()
		return err
	}
	_, err = b.w.Write([]byte("go\n"))
	b.Close()
	return err
}

// pinNS opens pid's user namespace into b.pin and returns its inode.
func (b *Box) pinNS(pid int) (uint64, error) {
	f, err := os.Open(fmt.Sprintf("/proc/%d/ns/user", pid))
	if err != nil {
		return 0, fmt.Errorf("opening the command's user namespace: %w", err)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		f.Close()
		return 0, err
	}
	b.pin = f
	return st.Ino, nil
}

func (b *Box) unpin() {
	if b.pin != nil {
		b.pin.Close()
		b.pin = nil
	}
}

// Close drops both ends of the barrier. A command still held exits 125.
func (b *Box) Close() {
	b.w.Close()
	b.cmd.ExtraFiles[len(b.cmd.ExtraFiles)-1].Close()
}

// Wait waits for the released command while watching its cap. At the cap
// it calls onCap, which should end the command, then sweeps. Once the
// command exits it sweeps again, so nothing it started outlives it, and
// reports whether it hit the cap along with Wait's error.
func (b *Box) Wait(onCap func()) (capHit bool, err error) {
	done, hit := make(chan struct{}), make(chan bool, 1)
	go func() {
		h := b.Watch(done)
		if h {
			onCap()
			b.Sweep(sweepTimeout)
		}
		hit <- h
	}()
	err = b.cmd.Wait()
	close(done)
	capHit = <-hit
	b.Sweep(sweepTimeout)
	b.unpin()
	return capHit, err
}

// sweepTimeout bounds how long a sweep of a run's namespace keeps killing.
const sweepTimeout = 10 * time.Second

// Tasks counts the run's tasks now.
func (b *Box) Tasks() int { return proc.Tasks(b.NS) }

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

// limits is the cap and hard limit a run with cap limit gets when this
// process's own hard limit is own. Only a privileged process can raise a
// hard limit, so when own is below Hard(limit), the run keeps own, and its
// cap drops to fit under it, never rising above limit.
func limits(limit int, own uint64) (int, uint64) {
	hard := uint64(Hard(limit))
	if own >= hard {
		return limit, hard
	}
	return min(limit, fitCap(int(own))), own
}

// fitCap is the cap for a hard limit too low for the cap asked for: half
// the limit, the largest whose Hard fits under it once the limit is
// 2*hardRoom or more. Below that the room is less than hardRoom, but the
// cap never drops as the limit rises.
func fitCap(limit int) int { return max(limit/2, 1) }

// Watch watches the run's task count until done closes, and reports true as
// soon as the count reaches the cap. Scanning /proc for the run's tasks is
// too dear to do often, so it reads the pid namespace's last pid every
// 10ms instead: every fork and every thread takes a pid, so the count at
// the last scan plus the pids taken since bounds the count now, and it
// scans only when that bound reaches the cap. A runaway is then seen within
// about 10ms of reaching its cap, well before it reaches Hard.
func (b *Box) Watch(done <-chan struct{}) bool {
	last, n := lastPID(), b.Tasks()
	tick := 10 * time.Millisecond
	if last == 0 {
		tick = 250 * time.Millisecond // no pid counter: scan every tick
	}
	for n < b.Cap {
		select {
		case <-done:
			return false
		case <-time.After(tick):
		}
		cur := lastPID()
		if grown := cur - last; cur == 0 || grown < 0 || n+grown >= b.Cap {
			last, n = cur, b.Tasks()
		}
	}
	return true
}

// lastPID is the pid namespace's last allocated pid, or 0 if unreadable.
// It wraps at pid_max, and Watch scans when it goes down.
func lastPID() int {
	b, err := os.ReadFile("/proc/sys/kernel/ns_last_pid")
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

// Sweep kills every process in the run's namespace, again and again until
// none is left or the timeout passes, and returns how many were still
// there. Killed processes can't fork, and the cap bounds how many there
// are, so it converges. Once Wait has let go of the namespace, its inode
// may name another run's, so Sweep does nothing.
func (b *Box) Sweep(timeout time.Duration) int {
	if b.pin == nil {
		return 0
	}
	return sweep(b.NS, timeout)
}

// sweep kills every process in user namespace ns. See Box.Sweep.
func sweep(ns uint64, timeout time.Duration) int {
	deadline := time.Now().Add(timeout)
	for {
		ps := proc.InUserNS(ns)
		if len(ps) == 0 {
			return 0
		}
		if time.Now().After(deadline) {
			return len(ps)
		}
		for _, p := range ps {
			proc.Signal(p.PID, p.Start, syscall.SIGKILL)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Probe runs true contained, and says why containment isn't available
// here if it fails.
func Probe() error {
	cmd := exec.Command("/bin/true")
	b, err := Wrap(cmd, 16)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		b.Close()
		return fmt.Errorf("can't start a process in a user namespace of its own: %w", err)
	}
	err = b.Release()
	if werr := cmd.Wait(); err == nil && werr != nil {
		err = fmt.Errorf("a contained /bin/true failed: %w", werr)
	}
	return err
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
