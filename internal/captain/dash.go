package captain

import (
	"errors"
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
// inside the supervisor or the caller's session: the dashboard outlives
// supervisor and captain restarts and works with no supervisor. It also
// stops that dash and asks it for fresh login addresses.
type DashStarter struct {
	Home string
	Bin  string // the ak binary
	Args []string
	// Wait is how long a new dash has to print its login address; default 10s.
	Wait time.Duration
}

func (d DashStarter) LogPath() string { return filepath.Join(d.Home, "dash.log") }
func (d DashStarter) pidPath() string { return filepath.Join(d.Home, "dash.pid") }

// Serving returns the pid of a dash this starter started for the home that
// is still alive, or 0.
func (d DashStarter) Serving() int {
	pid, _ := d.recorded()
	return pid
}

// recorded is the pid and start time dash.pid names, when that process
// still runs. A stale record, or one whose pid another process now has,
// gives 0.
func (d DashStarter) recorded() (int, string) {
	b, err := os.ReadFile(d.pidPath())
	if err != nil {
		return 0, ""
	}
	pid, start, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	n, err := strconv.Atoi(pid)
	if err != nil || !proc.Alive(n, start) {
		return 0, ""
	}
	return n, start
}

// Dash is the dash a home runs, as Running finds it.
type Dash struct {
	PID   int
	Start string
	// Addr is where it listens. "" when it hasn't said, as for a dash
	// from before ak dash login, which can't mint a login either.
	Addr string
}

// Running returns the dash dash.pid records, or PID 0 when none serves.
// It waits out a start in progress, so it never sees a dash that isn't
// listening yet.
func (d DashStarter) Running() (Dash, error) {
	unlock, err := d.lock(syscall.LOCK_SH)
	if err != nil {
		return Dash{}, err
	}
	defer unlock()
	pid, start := d.recorded()
	if pid == 0 {
		return Dash{}, nil
	}
	return Dash{PID: pid, Start: start, Addr: servingAddr(d.Home, pid, start)}, nil
}

// lock takes dash-start.lock, which Ensure and Stop hold while they change
// what runs, and returns its release.
func (d DashStarter) lock(how int) (func(), error) {
	if err := os.MkdirAll(d.Home, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(d.Home, "dash-start.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// Stop stops the dash dash.pid records: SIGTERM, then SIGKILL if it is
// still up after grace. It removes the record, and a stale one too. It
// returns the pid it stopped, or 0 when none served.
func (d DashStarter) Stop(grace time.Duration) (int, error) {
	unlock, err := d.lock(syscall.LOCK_EX)
	if err != nil {
		return 0, err
	}
	defer unlock()
	pid, start := d.recorded()
	if pid != 0 {
		if err := proc.Signal(pid, start, syscall.SIGTERM); err != nil {
			return 0, err
		}
		if !proc.WaitGone(pid, start, grace) {
			proc.Signal(pid, start, syscall.SIGKILL)
			if !proc.WaitGone(pid, start, 5*time.Second) {
				return 0, fmt.Errorf("dash pid %d didn't exit after SIGKILL", pid)
			}
		}
	}
	if err := os.Remove(d.pidPath()); err != nil && !os.IsNotExist(err) {
		return pid, err
	}
	return pid, nil
}

// Login asks the running dash for a fresh one-time login address, without
// restarting it: it drops a request file under home/dash and sends
// SIGUSR1, and the dash answers in a file beside it (AnswerLogins).
func (d DashStarter) Login(wait time.Duration) (string, error) {
	r, err := d.Running()
	if err != nil {
		return "", err
	}
	if r.PID == 0 {
		return "", errors.New("no dash serves this home; start one with `ak dash`")
	}
	if r.Addr == "" {
		// An older dash dies of SIGUSR1, so don't send it.
		return "", fmt.Errorf("the dash serving (pid %d) predates ak dash login; `ak dash restart` gives one that has it", r.PID)
	}
	dir := filepath.Join(d.Home, "dash")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, fmt.Sprintf("login-%d-*.req", r.PID))
	if err != nil {
		return "", err
	}
	f.Close()
	reply := strings.TrimSuffix(f.Name(), ".req") + ".url"
	defer os.Remove(f.Name())
	defer os.Remove(reply)
	if err := proc.Signal(r.PID, r.Start, syscall.SIGUSR1); err != nil {
		return "", err
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(reply); err == nil {
			u := strings.TrimSpace(string(b))
			if !strings.HasPrefix(u, "http://") {
				return "", fmt.Errorf("the dash answered %q", u)
			}
			return u, nil
		}
		if !proc.Alive(r.PID, r.Start) {
			return "", fmt.Errorf("the dash (pid %d) exited before it answered", r.PID)
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("the dash (pid %d) didn't answer in %s", r.PID, wait)
		}
	}
}

// serveFile is where a serving dash records its start time and address,
// one file per pid, so a debug dash in the foreground never overwrites the
// detached one's.
func serveFile(home string, pid int) string {
	return filepath.Join(home, "dash", fmt.Sprintf("serve-%d", pid))
}

// servingAddr is the address the dash pid with start time start recorded,
// or "".
func servingAddr(home string, pid int, start string) string {
	b, err := os.ReadFile(serveFile(home, pid))
	if err != nil {
		return ""
	}
	st, addr, _ := strings.Cut(string(b), "\n")
	if st != start {
		return "" // left by an earlier process with this pid
	}
	return strings.TrimSpace(addr)
}

// RecordServing records that this process serves the home's dash on addr
// and answers ak dash login, and sweeps records dead dashes left. Call it
// once SIGUSR1 is caught, and the returned func when it stops serving.
func RecordServing(home, addr string) (func(), error) {
	dir := filepath.Join(home, "dash")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		var pid int
		if _, err := fmt.Sscanf(e.Name(), "serve-%d", &pid); err == nil && servingAddr(home, pid, proc.StartTime(pid)) == "" {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	p := serveFile(home, os.Getpid())
	if err := writeAtomic(p, proc.StartTime(os.Getpid())+"\n"+addr+"\n"); err != nil {
		return nil, err
	}
	return func() { os.Remove(p) }, nil
}

// AnswerLogins answers this process's pending ak dash login requests under
// home, each with a fresh address from mint.
func AnswerLogins(home string, mint func() (string, error)) error {
	dir := filepath.Join(home, "dash")
	prefix := fmt.Sprintf("login-%d-", os.Getpid())
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		n := e.Name()
		if !strings.HasPrefix(n, prefix) || !strings.HasSuffix(n, ".req") {
			continue
		}
		u, err := mint()
		if err == nil {
			err = writeAtomic(filepath.Join(dir, strings.TrimSuffix(n, ".req")+".url"), u+"\n")
		}
		os.Remove(filepath.Join(dir, n))
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// writeAtomic writes a 0600 file whole, so a reader never sees half of it.
func writeAtomic(path, s string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(s)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// Ensure leaves a serving dash alone, or starts one. It never touches the
// supervisor.
func (d DashStarter) Ensure() Step {
	s := Step{Name: "dash"}
	login := "`ak dash login` prints a fresh one-time login address (the first is in " + d.LogPath() + ")"
	if pid := d.Serving(); pid != 0 {
		s.Status, s.Detail = StepOK, fmt.Sprintf("serving (pid %d); %s", pid, login)
		return s
	}
	fail := func(err error) Step {
		s.Status, s.Detail, s.Fix = StepYou, "not serving, and starting it failed: "+err.Error(), "read "+d.LogPath()+", then run it again"
		return s
	}
	unlock, err := d.lock(syscall.LOCK_EX)
	if err != nil {
		return fail(err)
	}
	defer unlock()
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
	cmd := exec.Command("/bin/sh", append([]string{"-c", `"$0" dash -foreground "$@" </dev/null 3>&- & echo $! >&3`, d.Bin}, d.Args...)...)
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
	// Started means alive and serving: it prints its login address
	// ("ak dash: open http://...") once it listens.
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
