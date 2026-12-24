package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/lock"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// spacey is a variable whose value word splitting would break; a restart
// must carry it over exactly.
const spacey = "AK_TEST_SPACEY=two  spaces and\ta tab"

// isolatedHome fails the test unless home is a kernel home private to it:
// inside this test's own t.TempDir tree, and not the user's ~/.agent-kernel.
// t.TempDir removes it when the test ends, after the cleanups registered
// later, such as the one that stops its supervisor.
func isolatedHome(t *testing.T, home string) {
	t.Helper()
	// Every t.TempDir of a test shares one parent, which is the test's own.
	// (os.TempDir can differ: the checks may point TMPDIR elsewhere.)
	tmp, err := filepath.EvalSymlinks(filepath.Dir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	h, err := filepath.EvalSymlinks(filepath.Dir(home))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h+string(filepath.Separator), tmp+string(filepath.Separator)) {
		t.Fatalf("kernel home %s is not in this test's temp dir %s", home, tmp)
	}
	if u, err := os.UserHomeDir(); err == nil && strings.HasPrefix(home, filepath.Join(u, ".agent-kernel")) {
		t.Fatalf("kernel home %s is the user's own", home)
	}
}

// startSupervisor runs bin as the supervisor of home, logging to
// supervise.log there as the captain's autostart does, and waits until it
// holds the leader lock. home must be the test's own, and env must point
// AK_HOME at it; a cleanup stops the supervisor when the test ends.
func startSupervisor(t *testing.T, bin, home string, env []string) *exec.Cmd {
	t.Helper()
	isolatedHome(t, home)
	if !hasEnv(env, "AK_HOME="+home) {
		t.Fatalf("the supervisor's environment doesn't set AK_HOME=%s", home)
	}
	logf, err := os.OpenFile(filepath.Join(home, "supervise.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer logf.Close()
	sv := exec.Command(bin, "supervise", "-interval", "200ms")
	sv.Env, sv.Dir, sv.Stdout, sv.Stderr = env, home, logf, logf
	if err := sv.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { sv.Wait(); close(exited) }()
	t.Cleanup(func() {
		sv.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			sv.Process.Kill()
		}
		if t.Failed() {
			b, _ := os.ReadFile(filepath.Join(home, "supervise.log"))
			t.Logf("supervise.log:\n%s", b)
		}
	})
	waitFor(t, 30*time.Second, "the supervisor to take the leader lock and record its epoch", func() bool {
		o := captain.Leader(home)
		if o == nil || o.PID != sv.Process.Pid {
			return false
		}
		s, err := store.OpenPeek(supervisor.DBPath(home))
		if err != nil {
			return false
		}
		defer s.Close()
		r, _ := readyRecord(s.DB, sv.Process.Pid)
		return r != nil
	})
	// It runs on the test's own store: the record above was read from it,
	// and its environment names no other home.
	if got := envValue(environOf(t, sv.Process.Pid), "AK_HOME"); got != home {
		t.Fatalf("the supervisor runs with AK_HOME=%q, want %s", got, home)
	}
	return sv
}

// envValue is the value of the last k=... in env, as a process sees it.
func envValue(env []string, k string) string {
	v := ""
	for _, e := range env {
		if rest, ok := strings.CutPrefix(e, k+"="); ok {
			v = rest
		}
	}
	return v
}

func waitFor(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func exeOf(t *testing.T, pid int) string {
	t.Helper()
	p, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func environOf(t *testing.T, pid int) []string {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
}

func hasEnv(env []string, kv string) bool {
	for _, e := range env {
		if e == kv {
			return true
		}
	}
	return false
}

func leaderEpoch(t *testing.T, home string) int64 {
	t.Helper()
	s, err := store.OpenPeek(supervisor.DBPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	l, err := store.CurrentLeader(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	return l.Epoch
}

// install copies bin into home/bin under a build name and points ak at it,
// as ak-mcp's build does.
func install(t *testing.T, home, from, name string) string {
	t.Helper()
	dir := filepath.Join(home, "bin")
	os.MkdirAll(dir, 0o755)
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(dir, name)
	if err := os.WriteFile(to, b, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "ak.link")
	os.Remove(link)
	if err := os.Symlink(name, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(link, filepath.Join(dir, "ak")); err != nil {
		t.Fatal(err)
	}
	to, _ = filepath.EvalSymlinks(to)
	return to
}

func TestRestartInPlace(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary and runs a supervisor")
	}
	if _, err := os.Stat("/proc/self/exe"); err != nil {
		t.Skip("reads /proc")
	}
	bin := filepath.Join(t.TempDir(), "ak")
	buildAK(t, bin)
	e := newLaunchEnv(t, bin)
	home := e.akHome
	os.MkdirAll(home, 0o700)
	env := append(append([]string{}, e.env...), spacey)
	old := install(t, home, bin, "ak.1.1")
	sv := startSupervisor(t, old, home, env)
	pid := sv.Process.Pid
	epoch := leaderEpoch(t, home)

	restart := func() (string, error) {
		cmd := exec.Command(bin, "supervise", "-restart", "-restart-wait", "60s")
		cmd.Env = e.env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	t.Run("new build", func(t *testing.T) {
		next := install(t, home, bin, "ak.2.2")
		out, err := restart()
		if err != nil {
			t.Fatalf("restart: %v\n%s", err, out)
		}
		must(t, out, fmt.Sprintf("pid %d", pid), next)
		if got := exeOf(t, pid); got != next {
			t.Fatalf("pid %d runs %s, want %s", pid, got, next)
		}
		if env := environOf(t, pid); !hasEnv(env, spacey) {
			t.Fatalf("restart lost %q: %q", spacey, env)
		}
		if o := captain.Leader(home); o == nil || o.PID != pid {
			t.Fatalf("leader after restart: %+v, want pid %d", o, pid)
		}
		if got := leaderEpoch(t, home); got <= epoch {
			t.Fatalf("leader epoch %d after restart, want above %d: the store wasn't reopened", got, epoch)
		}
		epoch = leaderEpoch(t, home)
		// The restarted supervisor still serves: status reads the store it upgraded.
		cmd := exec.Command(next, "status")
		cmd.Env = e.env
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), fmt.Sprintf("running (pid %d)", pid)) {
			t.Fatalf("status after restart: %v\n%s", err, out)
		}
	})

	t.Run("broken build", func(t *testing.T) {
		running := exeOf(t, pid)
		broken := filepath.Join(t.TempDir(), "broken")
		os.WriteFile(broken, []byte("#!/bin/sh\necho 'broken build' >&2\nexit 1\n"), 0o755)
		install(t, home, broken, "ak.3.3")
		out, err := restart()
		if err == nil {
			t.Fatalf("restart onto a broken build succeeded:\n%s", out)
		}
		must(t, out, "restart refused", "broken build")
		time.Sleep(time.Second)
		if got := exeOf(t, pid); got != running {
			t.Fatalf("pid %d runs %s after a refused restart, want %s", pid, got, running)
		}
		if o := captain.Leader(home); o == nil || o.PID != pid {
			t.Fatalf("leader after a refused restart: %+v, want pid %d", o, pid)
		}
		if got := leaderEpoch(t, home); got != epoch {
			t.Fatalf("leader epoch %d after a refused restart, want %d", got, epoch)
		}
	})

	// A build that runs `version` but can't start: the restarted image goes
	// back to the build it came from, which records why.
	t.Run("new build fails to start", func(t *testing.T) {
		e2 := newLaunchEnv(t, bin)
		home2 := e2.akHome
		os.MkdirAll(home2, 0o700)
		old2 := install(t, home2, bin, "ak.1.1")
		sv2 := startSupervisor(t, old2, home2, append(append([]string{}, e2.env...), spacey, testFailRestarted+"=1"))
		pid2 := sv2.Process.Pid
		epoch2 := leaderEpoch(t, home2)
		install(t, home2, bin, "ak.2.2")
		cmd := exec.Command(bin, "supervise", "-restart", "-restart-wait", "60s")
		cmd.Env = e2.env
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("restart onto a build that can't start succeeded:\n%s", out)
		}
		must(t, string(out), "could not start", "failing a restarted supervisor for a test", old2)
		if got := exeOf(t, pid2); got != old2 {
			t.Fatalf("pid %d runs %s after a failed start, want %s", pid2, got, old2)
		}
		if o := captain.Leader(home2); o == nil || o.PID != pid2 {
			t.Fatalf("leader after a failed start: %+v, want pid %d", o, pid2)
		}
		if got := leaderEpoch(t, home2); got <= epoch2 {
			t.Fatalf("leader epoch %d, want above %d: the old build didn't reopen", got, epoch2)
		}
		// The same environment: no word of the restart in it. (It's not
		// printed: it may hold the runner's credentials.)
		want := append(append([]string{}, e2.env...), spacey, testFailRestarted+"=1")
		if got := environOf(t, pid2); !slices.Equal(got, want) {
			t.Fatalf("environment changed across the restart and back: %d variables, want %d", len(got), len(want))
		}
		if _, err := os.Stat(restartNotePath(home2)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("restart note left behind: %v", err)
		}
	})

	// The old build's fingerprint is gone before the new image runs, so a
	// build that records none (an older ak), or fails to open, can't leave
	// it to speak for the new one.
	t.Run("fingerprint cleared", func(t *testing.T) {
		e4 := newLaunchEnv(t, bin)
		home4 := e4.akHome
		os.MkdirAll(home4, 0o700)
		old4 := install(t, home4, bin, "ak.1.1")
		startSupervisor(t, old4, home4, e4.env)
		if _, err := os.Stat(supervisor.FingerprintPath(home4)); err != nil {
			t.Fatalf("no fingerprint at start: %v", err)
		}
		// A new build that notes whether the fingerprint is there as it
		// starts, then runs the old one.
		mark := filepath.Join(t.TempDir(), "mark")
		wrap := filepath.Join(t.TempDir(), "wrap")
		os.WriteFile(wrap, []byte(fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = supervise ]; then\n"+
			"  if [ -e %q ]; then echo present; else echo absent; fi > %q\nfi\nexec %q \"$@\"\n",
			supervisor.FingerprintPath(home4), mark, old4)), 0o755)
		install(t, home4, wrap, "ak.2.2")
		cmd := exec.Command(bin, "supervise", "-restart", "-restart-wait", "60s")
		cmd.Env = e4.env
		cmd.CombinedOutput() // the wrapper runs the old build, which a restart may report
		waitFor(t, 30*time.Second, "the new build to start", func() bool { _, err := os.Stat(mark); return err == nil })
		if b, _ := os.ReadFile(mark); strings.TrimSpace(string(b)) != "absent" {
			t.Fatalf("fingerprint as the new build started: %s", b)
		}
	})

	// A new build that fails as it opens, after it recorded its fingerprint,
	// removes that before going back, so it never speaks for the old build,
	// which may be one that records none. The old build notes whether a
	// fingerprint is there as it starts.
	t.Run("fingerprint of a build that failed to open", func(t *testing.T) {
		e5 := newLaunchEnv(t, bin)
		home5 := e5.akHome
		os.MkdirAll(home5, 0o700)
		old5 := install(t, home5, bin, "ak.1.1")
		pid5 := startSupervisor(t, old5, home5, append(append([]string{}, e5.env...), testFailRestarted+"="+testFailOpened)).Process.Pid
		install(t, home5, bin, "ak.2.2")
		cmd := exec.Command(bin, "supervise", "-restart", "-restart-wait", "60s")
		cmd.Env = e5.env
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("restart onto a build that fails to open succeeded:\n%s", out)
		}
		must(t, string(out), "could not start", "as it opens")
		if got := exeOf(t, pid5); got != old5 {
			t.Fatalf("pid %d runs %s after a failed open, want %s", pid5, got, old5)
		}
		if b, _ := os.ReadFile(filepath.Join(home5, testFingerprintSeen)); string(b) != "absent\nabsent\n" {
			t.Fatalf("fingerprint as the old build started, then as it came back: %q", b)
		}
		if fp, err := supervisor.ReadFingerprint(home5); err != nil || fp.Bin != old5 || fp.PID != pid5 {
			t.Fatalf("fingerprint after going back: %+v %v", fp, err)
		}
	})

	// A restart request that comes while a supervisor is still starting
	// waits for it instead of killing it.
	t.Run("request while starting", func(t *testing.T) {
		e3 := newLaunchEnv(t, bin)
		home3 := e3.akHome
		os.MkdirAll(home3, 0o700)
		isolatedHome(t, home3)
		b3 := install(t, home3, bin, "ak.1.1")
		// Hold the store's write lock, so the supervisor blocks opening it
		// once it holds the leader lock.
		s, err := store.Open(supervisor.DBPath(home3))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		conn, err := s.DB.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		logf, _ := os.OpenFile(filepath.Join(home3, "supervise.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		defer logf.Close()
		sv3 := exec.Command(b3, "supervise", "-interval", "200ms")
		sv3.Env, sv3.Dir, sv3.Stdout, sv3.Stderr = e3.env, home3, logf, logf
		if err := sv3.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() { sv3.Wait(); close(exited) }()
		t.Cleanup(func() {
			sv3.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(30 * time.Second):
				sv3.Process.Kill()
			}
		})
		waitFor(t, 30*time.Second, "the supervisor to take the leader lock", func() bool {
			o := captain.Leader(home3)
			return o != nil && o.PID == sv3.Process.Pid
		})
		if err := sv3.Process.Signal(syscall.SIGUSR1); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		conn.ExecContext(t.Context(), "ROLLBACK")
		// It opens, then takes the request: a restart on the same build.
		waitFor(t, 60*time.Second, "the supervisor to open and restart", func() bool {
			select {
			case <-exited:
				b, _ := os.ReadFile(filepath.Join(home3, "supervise.log"))
				t.Fatalf("SIGUSR1 while starting stopped the supervisor:\n%s", b)
			default:
			}
			b, _ := os.ReadFile(filepath.Join(home3, "supervise.log"))
			return strings.Count(string(b), "leader epoch") >= 2
		})
		if o := captain.Leader(home3); o == nil || o.PID != sv3.Process.Pid {
			t.Fatalf("leader after a request while starting: %+v, want pid %d", o, sv3.Process.Pid)
		}
	})

	// SIGHUP keeps its meaning: a supervisor whose terminal closes stops,
	// rather than restarting. A process started with SIGHUP ignored (under
	// nohup, as some test runners are) passes that on, and Go keeps it
	// ignored, so there the supervisor must just carry on unrestarted.
	t.Run("hangup is not a restart", func(t *testing.T) {
		start := proc.StartTime(pid)
		running := exeOf(t, pid)
		if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		if signal.Ignored(syscall.SIGHUP) {
			time.Sleep(2 * time.Second)
			if !proc.Alive(pid, start) || exeOf(t, pid) != running || leaderEpoch(t, home) != epoch {
				t.Fatalf("a supervisor that ignores SIGHUP stopped or restarted on it")
			}
			return
		}
		waitFor(t, 30*time.Second, "the supervisor to stop on SIGHUP", func() bool {
			return !proc.Alive(pid, start) && captain.Leader(home) == nil
		})
	})
}

// TestRestartNoSupervisor: with nothing running, or a supervisor from before
// in-place restarts, -restart says so with its own exit code and signals
// nothing.
func TestRestartNoSupervisor(t *testing.T) {
	home := filepath.Join(t.TempDir(), "akhome")
	isolatedHome(t, home)
	env := []string{"AK_HOME=" + home}
	_, stderr, code := ak(t, env, "", "supervise", "-restart")
	if code != exitNoSupervisor || !strings.Contains(stderr, "no supervisor is running") {
		t.Fatalf("no supervisor: exit %d, %q", code, stderr)
	}

	// A worker can't restart the user's supervisor or copy their store.
	for _, args := range [][]string{{"supervise", "-restart"}, {"backup", "-o", filepath.Join(home, "copy.db")}} {
		_, stderr, code := ak(t, append(env, "AK_TOKEN=x"), "", args...)
		if code == 0 || !strings.Contains(stderr, "AK_TOKEN is set") {
			t.Fatalf("ak %v in a worker: exit %d, %q", args, code, stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "copy.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("ak backup in a worker wrote a copy")
	}

	// A process that holds the lock record but never wrote a restart record.
	old := oldSupervisor(t, home)
	_, stderr, code = ak(t, env, "", "supervise", "-restart")
	if code != exitTooOld || !strings.Contains(stderr, "can't restart in place") {
		t.Fatalf("old supervisor: exit %d, %q", code, stderr)
	}
	// The kill it gives checks the start time, so it can't hit a reused pid.
	if want := captain.KillCmd(old.Process.Pid, proc.StartTime(old.Process.Pid)); !strings.Contains(stderr, want) ||
		!strings.Contains(stderr, "ensure_setup") {
		t.Fatalf("old supervisor: %q, want %q and ensure_setup", stderr, want)
	}
	time.Sleep(200 * time.Millisecond)
	if old.ProcessState != nil {
		t.Fatal("ak supervise -restart signalled a supervisor that can't restart")
	}
}

// oldSupervisor fakes a supervisor from before in-place restarts: it owns the
// leader record of home, and SIGTERM ends it.
func oldSupervisor(t *testing.T, home string) *exec.Cmd {
	t.Helper()
	isolatedHome(t, home)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(supervisor.DBPath(home))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	cmd := exec.Command("sleep", "300")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go cmd.Wait()
	t.Cleanup(func() { cmd.Process.Kill() })
	o := lock.Owner{PID: cmd.Process.Pid, PIDStart: proc.StartTime(cmd.Process.Pid), AcquiredAt: time.Now().Unix()}
	b := fmt.Sprintf(`{"pid":%d,"pid_start":%q,"acquired_at":%d}`, o.PID, o.PIDStart, o.AcquiredAt)
	if err := os.WriteFile(supervisor.LockPath(home), []byte(b), 0o600); err != nil {
		t.Fatal(err)
	}
	return cmd
}
