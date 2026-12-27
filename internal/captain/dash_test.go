package captain

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
)

// A record whose process is gone, or whose pid another process now has,
// names no dash: Running finds none, Login refuses, and Stop removes the
// record without signalling anyone.
func TestDashStaleRecord(t *testing.T) {
	sleep := exec.Command("sleep", "300")
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sleep.Process.Kill(); sleep.Wait() })
	pid := sleep.Process.Pid
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, record string }{
		{"exited", fmt.Sprintf("%d %s\n", gone.Process.Pid, "1")},
		{"pid reused", fmt.Sprintf("%d %s\n", pid, "1")},
		{"garbage", "not a pid\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := DashStarter{Home: t.TempDir()}
			if err := os.WriteFile(d.pidPath(), []byte(c.record), 0o600); err != nil {
				t.Fatal(err)
			}
			if r, err := d.Running(); err != nil || r.PID != 0 {
				t.Fatalf("Running: %+v, %v", r, err)
			}
			if _, err := d.Login(time.Second); err == nil || !strings.Contains(err.Error(), "no dash serves") {
				t.Fatalf("Login: %v", err)
			}
			if got, err := d.Stop(time.Second); got != 0 || err != nil {
				t.Fatalf("Stop: %d, %v", got, err)
			}
			if _, err := os.Stat(d.pidPath()); !os.IsNotExist(err) {
				t.Fatalf("stale record left: %v", err)
			}
			if !proc.Alive(pid, proc.StartTime(pid)) {
				t.Fatal("Stop signalled the process that has the recorded pid now")
			}
		})
	}
}

// A live process that never recorded itself as serving, as a dash from
// before ak dash login, gets no SIGUSR1, which would kill it. Stop still
// stops it, with SIGKILL once it ignores SIGTERM.
func TestDashOldProcess(t *testing.T) {
	d := DashStarter{Home: t.TempDir()}
	sh := exec.Command("/bin/sh", "-c", `trap "" TERM; while :; do sleep 0.1; done`)
	if err := sh.Start(); err != nil {
		t.Fatal(err)
	}
	// One waiter reaps it, so a kill shows as gone. Cleanup waits on it
	// rather than calling Wait a second time.
	reaped := make(chan struct{})
	go func() { sh.Wait(); close(reaped) }()
	t.Cleanup(func() { sh.Process.Kill(); <-reaped })
	pid := sh.Process.Pid
	start := proc.StartTime(pid)
	if err := os.WriteFile(d.pidPath(), []byte(fmt.Sprintf("%d %s\n", pid, start)), 0o600); err != nil {
		t.Fatal(err)
	}
	if r, _ := d.Running(); r.PID != pid || r.Addr != "" {
		t.Fatalf("Running: %+v", r)
	}
	if _, err := d.Login(time.Second); err == nil || !strings.Contains(err.Error(), "predates") {
		t.Fatalf("Login: %v", err)
	}
	if !proc.Alive(pid, start) {
		t.Fatal("Login killed a process that doesn't answer it")
	}
	if got, err := d.Stop(300 * time.Millisecond); got != pid || err != nil {
		t.Fatalf("Stop: %d, %v", got, err)
	}
	if proc.Alive(pid, start) {
		t.Fatal("Stop left it running")
	}
}

// A serve record from an earlier process with the same pid doesn't count,
// and RecordServing sweeps records of dead dashes.
func TestRecordServing(t *testing.T) {
	home := t.TempDir()
	dead := serveFile(home, 999999999)
	if err := os.MkdirAll(filepath.Dir(dead), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(dead, []byte("123\n127.0.0.1:9\n"), 0o600)
	done, err := RecordServing(home, "127.0.0.1:4242")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatalf("dead record kept: %v", err)
	}
	me, start := os.Getpid(), proc.StartTime(os.Getpid())
	if got := servingAddr(home, me, start); got != "127.0.0.1:4242" {
		t.Fatalf("servingAddr = %q", got)
	}
	if got := servingAddr(home, me, "other"); got != "" {
		t.Fatalf("another start time read %q", got)
	}
	done()
	if got := servingAddr(home, me, start); got != "" {
		t.Fatalf("after done: %q", got)
	}
}

// Signals coalesce, so one SIGUSR1 can stand for several ak dash login
// requests: one AnswerLogins call answers every pending one, each with its
// own address, and leaves no request or reply files behind. This test
// process plays the dash and answers exactly once, after all requests are
// in.
func TestDashLoginsShareOneSignal(t *testing.T) {
	const n = 4
	d := DashStarter{Home: t.TempDir()}
	me := os.Getpid()
	if err := os.WriteFile(d.pidPath(), []byte(fmt.Sprintf("%d %s\n", me, proc.StartTime(me))), 0o600); err != nil {
		t.Fatal(err)
	}
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	defer signal.Stop(usr1)
	done, err := RecordServing(d.Home, "127.0.0.1:4242")
	if err != nil {
		t.Fatal(err)
	}
	defer done()

	dir := filepath.Join(d.Home, "dash")
	pending := func() []string {
		m, _ := filepath.Glob(filepath.Join(dir, "login-*"))
		return m
	}
	answered := make(chan error, 1)
	go func() {
		<-usr1
		for deadline := time.Now().Add(5 * time.Second); len(pending()) < n; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				answered <- fmt.Errorf("only %d requests arrived", len(pending()))
				return
			}
		}
		var minted atomic.Int32
		answered <- AnswerLogins(d.Home, func() (string, error) {
			return fmt.Sprintf("http://127.0.0.1:4242/login?t=%d", minted.Add(1)), nil
		})
	}()

	urls := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { urls[i], errs[i] = d.Login(10 * time.Second) })
	}
	wg.Wait()
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i := range n {
		if errs[i] != nil || seen[urls[i]] || !strings.HasPrefix(urls[i], "http://127.0.0.1:4242/login?t=") {
			t.Fatalf("login %d: %q, %v (all: %q)", i, urls[i], errs[i], urls)
		}
		seen[urls[i]] = true
	}
	if left := pending(); len(left) != 0 {
		t.Fatalf("left behind: %q", left)
	}
}
