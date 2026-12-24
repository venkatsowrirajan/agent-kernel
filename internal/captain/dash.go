package captain

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
)

// DashStarter starts `ak dash` for a home as its own detached process, never
// inside the supervisor: the dashboard outlives supervisor restarts and works
// with none.
type DashStarter struct {
	Home string
	Bin  string // the ak binary; its usage says whether it has a dash command
	Args []string
	// Wait is how long a new dash has to print its login address; default 10s.
	Wait time.Duration
}

func (d DashStarter) LogPath() string { return filepath.Join(d.Home, "dash.log") }
func (d DashStarter) pidPath() string { return filepath.Join(d.Home, "dash.pid") }

// Serving returns the pid of a dash this starter started for the home that
// is still alive, or 0.
func (d DashStarter) Serving() int {
	b, err := os.ReadFile(d.pidPath())
	if err != nil {
		return 0
	}
	pid, start, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	n, err := strconv.Atoi(pid)
	if err != nil || !proc.Alive(n, start) {
		return 0
	}
	return n
}

// HasDash reports whether bin has a dash command, by its usage.
func HasDash(bin string) bool {
	out, _ := exec.Command(bin, "help").Output()
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "  dash ") || l == "  dash" {
			return true
		}
	}
	return false
}

// Ensure leaves a serving dash alone, or starts one. It never touches the
// supervisor.
func (d DashStarter) Ensure() Step {
	s := Step{Name: "dash"}
	login := "its one-time login address is printed in " + d.LogPath()
	if pid := d.Serving(); pid != 0 {
		s.Status, s.Detail = StepOK, fmt.Sprintf("serving (pid %d); %s", pid, login)
		return s
	}
	if !HasDash(d.Bin) {
		// TODO: drop this once ak dash is on main.
		s.Status, s.Detail = StepOK, "skipped: "+d.Bin+" has no dash command yet, so there is no dashboard to start"
		return s
	}
	fail := func(err error) Step {
		s.Status, s.Detail, s.Fix = StepYou, "not serving, and starting it failed: "+err.Error(), "read "+d.LogPath()+", then run it again"
		return s
	}
	if err := os.MkdirAll(d.Home, 0o700); err != nil {
		return fail(err)
	}
	sl, err := os.OpenFile(filepath.Join(d.Home, "dash-start.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fail(err)
	}
	defer sl.Close()
	if err := syscall.Flock(int(sl.Fd()), syscall.LOCK_EX); err != nil {
		return fail(err)
	}
	if pid := d.Serving(); pid != 0 {
		s.Status, s.Detail = StepOK, fmt.Sprintf("serving (pid %d); %s", pid, login)
		return s
	}
	// A fresh log each start, so it holds only the live login address.
	logf, err := os.OpenFile(d.LogPath(), os.O_TRUNC|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fail(err)
	}
	defer logf.Close()
	fmt.Fprintf(logf, "--- %s started by ak ensure (pid %d)\n", time.Now().Format(time.RFC3339), os.Getpid())
	// As Starter.Ensure: its own session, out of the caller's process tree,
	// with the shell reporting the pid on fd 3.
	pr, pw, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	defer pr.Close()
	cmd := exec.Command("/bin/sh", append([]string{"-c", `"$0" dash "$@" </dev/null 3>&- & echo $! >&3`, d.Bin}, d.Args...)...)
	cmd.Env = append(os.Environ(), "AK_HOME="+d.Home)
	cmd.Dir = d.Home
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.ExtraFiles = []*os.File{pw}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	pw.Close()
	if err != nil {
		return fail(err)
	}
	out := make([]byte, 32)
	n, _ := pr.Read(out)
	cmd.Wait()
	pid, err := strconv.Atoi(strings.TrimSpace(string(out[:n])))
	if err != nil {
		return fail(fmt.Errorf("no pid from the shell (%q)", out[:n]))
	}
	start := proc.StartTime(pid)
	stop := func() {
		proc.Signal(pid, start, syscall.SIGKILL)
		os.Remove(d.pidPath())
	}
	// Record it before anything else, so no later ensure starts a second.
	if err := os.WriteFile(d.pidPath(), []byte(fmt.Sprintf("%d %s\n", pid, start)), 0o600); err != nil {
		stop()
		return fail(fmt.Errorf("stopped it, since its pid can't be recorded: %w", err))
	}
	// Started means alive and serving: it prints its login address once it
	// listens.
	wait := d.Wait
	if wait == 0 {
		wait = 10 * time.Second
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(50 * time.Millisecond) {
		if !proc.Alive(pid, start) {
			os.Remove(d.pidPath())
			return fail(fmt.Errorf("it exited at start: %s", tail(d.LogPath(), 5)))
		}
		if b, _ := os.ReadFile(d.LogPath()); strings.Contains(string(b), "http://") {
			break
		}
		if time.Now().After(deadline) {
			stop()
			return fail(fmt.Errorf("stopped it, since it printed no login address in %s", wait))
		}
	}
	s.Status, s.Detail = StepFixed, fmt.Sprintf("started (pid %d); %s", pid, login)
	return s
}
