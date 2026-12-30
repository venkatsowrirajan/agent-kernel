package contain_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	. "github.com/venkatsowrirajan/agent-kernel/internal/contain"
	"github.com/venkatsowrirajan/agent-kernel/internal/contain/containtest"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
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
	const limit = 100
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

// A runaway that passes the cap is still there when the watch looks late,
// as it can on a loaded host. A chain of shells unwinds the moment a fork
// fails at the hard limit, so a limit too close to the cap lets the run
// carry on with nothing to show it hit its cap.
func TestRunawayOutlastsLateWatch(t *testing.T) {
	containtest.Need(t)
	shim := containtest.Shim(t)
	const limit = 100
	_, b := start(t, limit, shim, `(setsid git status </dev/null >/dev/null 2>&1 &); exec sleep 120`)
	// No watch runs while the chain grows to the shim's depth bound or to
	// the hard limit, and settles.
	deadline := time.Now().Add(20 * time.Second)
	for prev, n := -1, containtest.Survivors(shim); n != prev && time.Now().Before(deadline); n = containtest.Survivors(shim) {
		prev = n
		time.Sleep(300 * time.Millisecond)
	}
	if n := b.Tasks(); n < limit {
		t.Fatalf("the chain unwound to %d tasks before the watch looked, under a cap of %d", n, limit)
	}
	done := make(chan struct{})
	defer close(done)
	if !b.Watch(done) {
		t.Fatal("watch ended without hitting the cap")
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

// TestMain lets the test binary play ak contain, as the child the Main tests
// start.
func TestMain(m *testing.M) {
	if os.Getenv("AK_TEST_CONTAIN_MAIN") == "1" {
		os.Exit(Main(os.Args[1:], os.Stderr))
	}
	os.Exit(m.Run())
}

// mainCmd is the test binary run as ak contain with args, a worker session's
// top process, carrying the shim's PATH and a run token.
func mainCmd(t *testing.T, shim, token string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "AK_TEST_CONTAIN_MAIN=1", "PATH="+shim+":"+os.Getenv("PATH"),
		"AK_SHIM="+shim, "AK_TOKEN="+token)
	return cmd
}

// A worker stand-in that starts the shim chain under ak contain is killed
// whole at its cap: ak contain exits CapExit, writes the cap where the
// supervisor reads it, and leaves no process behind.
func TestMainCap(t *testing.T) {
	containtest.Need(t)
	shim := containtest.Shim(t)
	reason := filepath.Join(t.TempDir(), "proc-cap")
	cmd := mainCmd(t, shim, "tok-cap", "-cap", "100", "-reason", reason, "--",
		"/bin/sh", "-c", "(setsid git status </dev/null >/dev/null 2>&1 &); exec sleep 60")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	start := time.Now()
	err := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != CapExit || time.Since(start) > 30*time.Second {
		t.Fatalf("after %v: %v\n%s", time.Since(start), err, stderr.String())
	}
	if ReadReason(reason) != 100 || !strings.Contains(stderr.String(), CapMessage(100)) {
		t.Fatalf("reason %d, stderr %q", ReadReason(reason), stderr.String())
	}
	if n := containtest.Survivors(shim); n != 0 {
		t.Fatalf("%d shim processes survived", n)
	}
}

// When the top process of a run is killed outright, as a user does from
// outside on an overloaded host, nothing reaps for it. The supervisor's
// run-end sweep by token, which also takes the token's namespace, still
// leaves nothing alive, setsid'd and orphaned processes included.
func TestMainTopKilled(t *testing.T) {
	containtest.Need(t)
	shim := containtest.Shim(t)
	// Its own token: the sweep below would also kill a run of this test in
	// another test binary at the same time.
	tok := "tok-killed-" + strconv.Itoa(os.Getpid())
	cmd := mainCmd(t, shim, tok, "-cap", "100000", "--",
		"/bin/sh", "-c", "(setsid git status </dev/null >/dev/null 2>&1 &); setsid sleep 300 & exec sleep 60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; containtest.Survivors(shim) < 50; i++ {
		if i == 500 {
			t.Fatalf("the chain never grew: %d", containtest.Survivors(shim))
		}
		time.Sleep(20 * time.Millisecond)
	}
	cmd.Process.Kill()
	cmd.Wait()
	if containtest.Survivors(shim) == 0 {
		t.Fatal("nothing outlived the top, so this test proves nothing")
	}
	left := proc.Kill(func() []proc.P { return proc.WithEnvNS("AK_TOKEN", tok) }, time.Second)
	if len(left) != 0 {
		t.Fatalf("still alive: %v", left)
	}
	if n := containtest.Survivors(shim); n != 0 {
		t.Fatalf("%d shim processes survived", n)
	}
}

// Where the user's own hard limit on processes is below what the cap asks
// for, as on GitHub's runners, ak contain still runs the command, under
// that limit, instead of failing to raise it. The limit stays high, since
// it counts every process of this user on the host.
func TestCapFitsInheritedLimit(t *testing.T) {
	containtest.Need(t)
	cmd := exec.Command("bash", "-c", `h=$(ulimit -Hu)
if [ "$h" = unlimited ] || [ "$h" -gt 150000 ]; then h=150000; fi
ulimit -u "$h" && echo "$h" && exec "$0" "$@"`, os.Args[0],
		"-cap", "100000", "--", "bash", "-c", "ulimit -Hu")
	cmd.Env = append(os.Environ(), "AK_TEST_CONTAIN_MAIN=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	f := strings.Fields(string(out))
	if len(f) != 2 || f[0] != f[1] {
		t.Fatalf("hard limit outside, then inside the run: %q", out)
	}
}

// ak contain must not hand the session's command SIGINT or SIGQUIT
// ignored: ignored signals survive exec, so Ctrl-C would stop working in
// the whole worker session.
func TestMainKeepsChildSignals(t *testing.T) {
	containtest.Need(t)
	cmd := mainCmd(t, t.TempDir(), "tok-sigs", "-cap", "64", "--", "cat", "/proc/self/status")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(line, "SigIgn:"); ok {
			mask, err := strconv.ParseUint(strings.TrimSpace(v), 16, 64)
			if err != nil {
				t.Fatal(err)
			}
			if bad := mask & (1<<(syscall.SIGINT-1) | 1<<(syscall.SIGQUIT-1)); bad != 0 {
				t.Fatalf("the command starts with SigIgn %s", strings.TrimSpace(v))
			}
			return
		}
	}
	t.Fatalf("no SigIgn in:\n%s", out)
}

// A box holds its namespace open from Release until its last sweep, so a
// namespace made meanwhile never gets the same inode and a sweep can't kill
// another run's processes. Inode numbers are reused as soon as a namespace
// dies.
func TestBoxPinsNamespace(t *testing.T) {
	containtest.Need(t)
	run := func() (*exec.Cmd, *Box) {
		cmd := exec.Command("/bin/true")
		b, err := Wrap(cmd, 16)
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if err := b.Release(); err != nil {
			t.Fatal(err)
		}
		cmd.Process.Wait() // gone, but its box hasn't finished with it
		return cmd, b
	}
	_, first := run()
	time.Sleep(200 * time.Millisecond) // the kernel frees a dead namespace from a work queue
	for i := 0; i < 20; i++ {
		_, b := run()
		if b.NS == first.NS {
			t.Fatalf("run %d got the namespace inode %d of a box still sweeping it", i, b.NS)
		}
	}
}
