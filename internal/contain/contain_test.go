package contain_test

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	. "github.com/venkatsowrirajan/agent-kernel/internal/contain"
	"github.com/venkatsowrirajan/agent-kernel/internal/contain/containtest"
)

// start runs script contained under limit, with the shim dir first on PATH.
func start(t *testing.T, limit int, shim, script string) (*exec.Cmd, *Box) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+shim+":"+os.Getenv("PATH"), "AK_SHIM="+shim)
	b, err := Wrap(cmd, limit)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		b.Close()
		t.Fatal(err)
	}
	if err := b.Release(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b.Sweep(5 * time.Second)
		cmd.Process.Kill()
		cmd.Wait()
	})
	return cmd, b
}

// An orphaned, setsid'd shim chain stops at the cap, the watch sees it, and
// a sweep leaves nothing alive.
func TestCapStopsForkChain(t *testing.T) {
	containtest.Need(t)
	shim := containtest.Shim(t)
	const limit = 200
	_, b := start(t, limit, shim, `(setsid git status </dev/null >/dev/null 2>&1 &); exec sleep 120`)
	done := make(chan struct{})
	hit := make(chan bool, 1)
	go func() { hit <- b.Watch(done) }()
	select {
	case ok := <-hit:
		if !ok {
			t.Fatal("watch ended without hitting the cap")
		}
	case <-time.After(30 * time.Second):
		close(done)
		t.Fatalf("the chain never reached the cap of %d: %d tasks, %d shim processes", limit, b.Tasks(), containtest.Survivors(shim))
	}
	if n := containtest.Survivors(shim); n > Hard(limit) {
		t.Errorf("%d shim processes ran under a cap of %d", n, limit)
	}
	if n := b.Sweep(10 * time.Second); n != 0 {
		t.Fatalf("%d processes left after the sweep", n)
	}
	if n := containtest.Survivors(shim); n != 0 {
		t.Fatalf("%d shim processes survived", n)
	}
}

// Killing the top process of a run doesn't free what it started: a sweep
// of its namespace still reaps the orphaned chain and a setsid'd sleeper.
func TestSweepAfterTopKilled(t *testing.T) {
	containtest.Need(t)
	shim := containtest.Shim(t)
	cmd, b := start(t, 64, shim,
		`(setsid git status </dev/null >/dev/null 2>&1 &); setsid sleep 300 & exec sleep 120`)
	deadline := time.Now().Add(20 * time.Second)
	for containtest.Survivors(shim) < 10 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	cmd.Process.Signal(syscall.SIGKILL)
	cmd.Wait()
	if containtest.Survivors(shim) == 0 {
		t.Fatal("nothing outlived the top, so this test proves nothing")
	}
	if n := b.Sweep(10 * time.Second); n != 0 {
		t.Fatalf("%d processes left after the sweep", n)
	}
	if n := containtest.Survivors(shim); n != 0 {
		t.Fatalf("%d shim processes survived", n)
	}
}

// A process can't raise its hard limit past the cap.
func TestCapCannotBeRaised(t *testing.T) {
	containtest.Need(t)
	cmd := exec.Command("bash", "-c", `ulimit -H -u 100000 2>/dev/null && echo raised; ulimit -H -u`)
	b, err := Wrap(cmd, 32)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := b.Release(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	if got := strings.TrimSpace(out.String()); got != strconv.Itoa(Hard(32)) {
		t.Fatalf("hard limit inside the run: %q, want %d", got, Hard(32))
	}
}

func TestCapFromEnv(t *testing.T) {
	env := func(v string) func(string) string { return func(string) string { return v } }
	if n, err := CapFromEnv(env("")); n != DefaultCap || err != nil {
		t.Fatalf("unset: %d %v", n, err)
	}
	if n, err := CapFromEnv(env("0")); n != 0 || err != nil {
		t.Fatalf("0: %d %v", n, err)
	}
	if _, err := CapFromEnv(env("-1")); err == nil {
		t.Fatal("-1 accepted")
	}
}
