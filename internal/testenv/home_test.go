package testenv

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The test binary doubles as a stub `ak supervise` when AK_TESTENV_STUB
// names a mode.
func TestMain(m *testing.M) {
	if mode := os.Getenv("AK_TESTENV_STUB"); mode != "" {
		os.Exit(stubSupervisor(mode))
	}
	os.Exit(m.Run())
}

// stubSupervisor acts out `ak supervise` far enough for Home.Supervise: it
// records itself as leader in $AK_HOME/ak.db, prints the supervising line and
// waits for SIGTERM. Mode "exit" fails at once, and mode "stray" first starts
// a child that holds the output pipe and outlives it.
func stubSupervisor(mode string) int {
	if mode == "exit" {
		fmt.Fprintln(os.Stderr, "ak: stub refuses to start")
		return 1
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	if mode == "stray" {
		c := exec.Command("sleep", "60")
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "stray %d\n", c.Process.Pid)
	}
	home := os.Getenv("AK_HOME")
	err := os.MkdirAll(home, 0o700)
	var s *store.Store
	if err == nil {
		s, err = store.Open(filepath.Join(home, "ak.db"))
	}
	if err == nil {
		_, err = store.BumpEpoch(s.DB, store.Leader{PID: os.Getpid(), AcquiredAt: 1})
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "ak: supervising %s (stub), up to 1 live lane\n", home)
	<-stop
	return 0
}

func stub(t *testing.T, h *Home, mode string) *exec.Cmd {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(self)
	c.Env = append(os.Environ(), "AK_TESTENV_STUB="+mode, h.Env())
	return c
}

func TestSupervise(t *testing.T) {
	h := NewHome(t)
	sv := h.Supervise(t, stub(t, h, "ok"))
	select {
	case <-sv.Exited():
		t.Fatal("supervisor exited after it was ready")
	default:
	}
	sv.Stop()
	select {
	case <-sv.Exited():
	default:
		t.Fatal("Stop returned before the supervisor was reaped")
	}
	if !sv.Cmd.ProcessState.Exited() {
		t.Fatalf("stub ended with %v", sv.Cmd.ProcessState)
	}
	sv.Stop() // a second Stop, and the cleanup's, return at once
}

// A child that outlives the supervisor must not hang Stop, and Stop kills it.
func TestSuperviseStray(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("no sleep")
	}
	h := NewHome(t)
	sv := h.Supervise(t, stub(t, h, "stray"))
	var pid int
	for _, line := range strings.Split(sv.Log(), "\n") {
		if p, ok := strings.CutPrefix(line, "stray "); ok {
			pid, _ = strconv.Atoi(p)
		}
	}
	if pid == 0 {
		t.Fatalf("no stray pid in:\n%s", sv.Log())
	}
	done := make(chan struct{})
	go func() { sv.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Stop hung on the stray child's pipe")
	}
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; {
		if time.Now().After(deadline) {
			t.Fatalf("stray child %d still running", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSuperviseEarlyExit(t *testing.T) {
	h := NewHome(t)
	ft := &fakeTB{TB: t}
	ft.run(func() { h.Supervise(ft, stub(t, h, "exit")) })
	if !strings.Contains(ft.msg, "exited before it was ready") {
		t.Fatalf("Supervise reported %q", ft.msg)
	}
	ft.cleanup()
	if !strings.Contains(ft.logs, "stub refuses to start") {
		t.Fatalf("cleanup logged %q", ft.logs)
	}
}

func TestSuperviseWantsHomeEnv(t *testing.T) {
	h := NewHome(t)
	ft := &fakeTB{TB: t}
	ft.run(func() { h.Supervise(ft, exec.Command("true")) })
	if !strings.Contains(ft.msg, "does not set AK_HOME=") {
		t.Fatalf("Supervise reported %q", ft.msg)
	}
}

// NewHome refuses a temp dir inside the user's kernel home.
func TestNewHomeRefusesUserHome(t *testing.T) {
	user, err := os.MkdirTemp("", "akuser")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(user)
	tmp := filepath.Join(user, ".agent-kernel", "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", user)
	t.Setenv("TMPDIR", tmp)
	t.Setenv("GOTMPDIR", tmp) // t.TempDir prefers it to TMPDIR
	// A subtest's TempDir is made under the dir set above.
	t.Run("home", func(t *testing.T) {
		ft := &fakeTB{TB: t}
		ft.run(func() { NewHome(ft) })
		if !strings.Contains(ft.msg, "inside the user's kernel home") {
			t.Fatalf("NewHome reported %q", ft.msg)
		}
	})
}

func TestNewHomeIsPrivate(t *testing.T) {
	h := NewHome(t)
	if h.Env() != "AK_HOME="+h.Dir || filepath.Dir(h.DBPath()) != h.Dir {
		t.Fatalf("env %q, db %q", h.Env(), h.DBPath())
	}
	h.CheckDB(t, h.DBPath())
	if NewHome(t).Dir == h.Dir {
		t.Fatal("two homes share a directory")
	}
	ft := &fakeTB{TB: t}
	ft.run(func() { h.CheckDB(ft, filepath.Join(filepath.Dir(h.Dir), "ak.db")) })
	if !strings.Contains(ft.msg, "is not under the test home") {
		t.Fatalf("CheckDB reported %q", ft.msg)
	}
}

func TestEnvHas(t *testing.T) {
	for _, c := range []struct {
		env  []string
		want bool
	}{
		{[]string{"AK_HOME=/a"}, true},
		{[]string{"AK_HOME=/b"}, false},
		{[]string{"AK_HOME=/a", "AK_HOME=/b"}, false},
		{[]string{"AK_HOME=/b", "AK_HOME=/a"}, true},
		{nil, false},
	} {
		if got := envHas(c.env, "AK_HOME=/a"); got != c.want {
			t.Errorf("envHas(%q) = %v", c.env, got)
		}
	}
}

// A symlink into the user's kernel home, or out of the test home, doesn't
// fool the checks.
func TestWithinSymlinks(t *testing.T) {
	dir := t.TempDir()
	kernel, other := filepath.Join(dir, "kernel"), filepath.Join(dir, "other")
	for _, d := range []string{kernel, other} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(kernel, link); err != nil {
		t.Fatal(err)
	}
	if !within(kernel, filepath.Join(link, "tmp", "home")) {
		t.Fatal("a path through a symlink into the kernel home is not inside it")
	}
	h := &Home{Dir: filepath.Join(other, "home")}
	if err := os.Mkdir(h.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(h.Dir, "out")
	if err := os.Symlink(kernel, out); err != nil {
		t.Fatal(err)
	}
	ft := &fakeTB{TB: t}
	ft.run(func() { h.CheckDB(ft, filepath.Join(out, "ak.db")) })
	if !strings.Contains(ft.msg, "is not under the test home") {
		t.Fatalf("CheckDB took a symlink out of the home: %q", ft.msg)
	}
}

func TestWithin(t *testing.T) {
	for path, want := range map[string]bool{"/h/ak.db": true, "/h": true, "/h2/ak.db": false, "/ak.db": false} {
		if within("/h", path) != want {
			t.Errorf("within(/h, %s) != %v", path, want)
		}
	}
}

// fakeTB records a fatal failure instead of failing the real test. It keeps
// its cleanups to run on demand and passes everything else to TB.
type fakeTB struct {
	testing.TB
	mu       sync.Mutex
	failed   bool
	msg      string
	logs     string
	cleanups []func()
}

// run calls f on its own goroutine, as a test body, and returns when it ends
// or calls Fatal.
func (f *fakeTB) run(fn func()) {
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	<-done
}

func (f *fakeTB) cleanup() {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
}

func (f *fakeTB) Helper()                 { f.TB.Helper() }
func (f *fakeTB) Cleanup(fn func())       { f.cleanups = append(f.cleanups, fn) }
func (f *fakeTB) Failed() bool            { f.mu.Lock(); defer f.mu.Unlock(); return f.failed }
func (f *fakeTB) Fatal(args ...any)       { f.Fatalf("%s", fmt.Sprint(args...)) }
func (f *fakeTB) Logf(s string, a ...any) { f.mu.Lock(); f.logs += fmt.Sprintf(s, a...); f.mu.Unlock() }
func (f *fakeTB) Fatalf(s string, a ...any) {
	f.mu.Lock()
	f.failed, f.msg = true, fmt.Sprintf(s, a...)
	f.mu.Unlock()
	runtime.Goexit()
}
