package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

// TestEnsure runs ak ensure on a home with no build and no supervisor, with
// the plugin's launcher and a fake go: it builds ak the launcher's way and
// starts a supervisor from that build, and a second run changes nothing.
// With no go, the build needs the user and no supervisor starts, while the
// dashboard, which needs no supervisor, still does.
func TestEnsure(t *testing.T) {
	needTmux(t)
	if testing.Short() {
		t.Skip("builds the binary and runs it")
	}
	bin := filepath.Join(t.TempDir(), "ak")
	// No VCS stamp, so the plugin's build (a copy of this one) and this one
	// tell apart only by path: the supervisor ensure starts must not then
	// look out of date to it.
	buildAK(t, bin, "-buildvcs=false")
	fakes, _ := filepath.Abs("../../demo")

	run := func(t *testing.T, e *launchEnv, extra ...string) (map[string]captain.Step, bool, int) {
		t.Helper()
		args := []string{"ensure", "-json"}
		var env []string
		for _, x := range extra {
			if strings.HasPrefix(x, "-") {
				args = append(args, x)
			} else {
				env = append(env, x)
			}
		}
		cmd := exec.Command(bin, args...)
		cmd.Env = append(append(append([]string{}, e.env...), "AK_SRC="+e.src, "AK_LAUNCH_SCRIPT="+e.script,
			"CLAUDE_CONFIG_DIR="+e.dir, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			// Not a real copilot on PATH: the supervisor reads its version, and
			// it unpacks itself into HOME while the test cleans up.
			"AK_COPILOT="+fakes+"/fake-copilot"), env...)
		out, err := cmd.Output()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		var r struct {
			Ready bool
			Steps []captain.Step
		}
		if err := json.Unmarshal(out, &r); err != nil {
			t.Fatalf("ak ensure: %v\n%s", err, out)
		}
		steps := map[string]captain.Step{}
		for _, s := range r.Steps {
			steps[s.Name] = s
		}
		return steps, r.Ready, code
	}
	stop := func(t *testing.T, home string) {
		testenv.CleanupTmux(t, homeTag(home))
		t.Cleanup(func() {
			if pid := (captain.DashStarter{Home: home}).Serving(); pid != 0 {
				syscall.Kill(pid, syscall.SIGTERM)
				if !proc.WaitGone(pid, proc.StartTime(pid), 15*time.Second) {
					syscall.Kill(pid, syscall.SIGKILL)
				}
			}
			if o := captain.Leader(home); o != nil {
				syscall.Kill(o.PID, syscall.SIGTERM)
				// Gone before the temp home is removed under it.
				if !proc.WaitGone(o.PID, o.PIDStart, 15*time.Second) {
					syscall.Kill(o.PID, syscall.SIGKILL)
				}
			}
		})
	}

	t.Run("fixes", func(t *testing.T) {
		e := newLaunchEnv(t, bin)
		stop(t, e.akHome)
		steps, ready, code := run(t, e)
		if !ready || code != 0 {
			t.Fatalf("first run: ready %v, exit %d: %+v", ready, code, steps)
		}
		if s := steps["build"]; s.Status != captain.StepFixed || !strings.Contains(s.Detail, "built "+filepath.Join(e.akHome, "bin", "ak")) {
			t.Fatalf("build: %+v", s)
		}
		if s := steps["supervisor"]; s.Status != captain.StepFixed || !strings.Contains(s.Detail, "started (pid") {
			t.Fatalf("supervisor: %+v", s)
		}
		// The real ak dash started, and its readiness check took the real
		// output's login line.
		if s := steps["dash"]; s.Status != captain.StepFixed || !strings.Contains(s.Detail, "started (pid") {
			t.Fatalf("dash: %+v", s)
		}
		if b, _ := os.ReadFile(filepath.Join(e.akHome, "dash.log")); !strings.Contains(string(b), "ak dash: open http://127.0.0.1:") {
			t.Fatalf("dash.log:\n%s", b)
		}
		for name, s := range steps {
			if name != "build" && name != "supervisor" && name != "dash" && s.Status != captain.StepOK {
				t.Errorf("%s: %+v", name, s)
			}
		}
		build, leader := e.build(t), captain.Leader(e.akHome)
		if leader == nil {
			t.Fatal("no supervisor after ensure")
		}
		// The lock is taken before the fingerprint is recorded, and without
		// one the stale step below can't name the restart fix.
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if f, err := supervisor.ReadFingerprint(e.akHome); err == nil && f.PID == leader.PID {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the supervisor recorded no fingerprint")
			}
		}
		// The supervisor runs the plugin's build, not this one.
		if exe, _ := os.Readlink(filepath.Join("/proc", strconv.Itoa(leader.PID), "exe")); exe != "" && exe != build {
			t.Fatalf("supervisor runs %s, want %s", exe, build)
		}
		// The supervisor takes the lock before it opens the store and writes
		// its fingerprint. Until then ensure can't read its database or tell
		// from the fingerprint whether it is out of date, so wait for that.
		for i := 0; ; i++ {
			if fp, err := supervisor.ReadFingerprint(e.akHome); err == nil && fp.PID == leader.PID && fp.PIDStart == leader.PIDStart {
				break
			}
			if i == 600 {
				t.Fatal("the supervisor never recorded its fingerprint")
			}
			time.Sleep(50 * time.Millisecond)
		}

		steps, ready, code = run(t, e)
		if !ready || code != 0 {
			t.Fatalf("second run: ready %v, exit %d: %+v", ready, code, steps)
		}
		for name, s := range steps {
			if s.Status != captain.StepOK {
				t.Errorf("second run changed %s: %+v", name, s)
			}
		}
		if o := captain.Leader(e.akHome); o == nil || o.PID != leader.PID || e.build(t) != build {
			t.Fatalf("second run changed the supervisor (%v) or the build (%s, was %s)", o, e.build(t), build)
		}
		if b, _ := os.ReadFile(filepath.Join(e.dir, "go.log")); strings.Count(string(b), "\n") != 1 {
			t.Fatalf("go ran %q", b)
		}
		steps, ready, code = run(t, e, "-no-dash")
		if s := steps["dash"]; !ready || code != 0 || s.Status != captain.StepOK || s.Detail != "skipped, as asked" {
			t.Fatalf("-no-dash: ready %v, exit %d, dash %+v", ready, code, s)
		}

		// A newer build makes the running supervisor stale: ensure says so
		// and how to restart it, and leaves it running.
		if runtime.GOOS == "linux" {
			newer := filepath.Join(e.akHome, "bin", "ak.9999999999.1")
			b, _ := os.ReadFile(build)
			os.WriteFile(newer, b, 0o755)
			link := filepath.Join(e.akHome, "bin", "ak.link.test")
			if err := os.Symlink(filepath.Base(newer), link); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(link, filepath.Join(e.akHome, "bin", "ak")); err != nil {
				t.Fatal(err)
			}
			steps, ready, code = run(t, e, "-no-dash")
			s := steps["supervisor"]
			if ready || code == 0 || s.Status != captain.StepYou || !strings.Contains(s.Detail, "out of date") ||
				!strings.Contains(s.Detail, "current build is") || !strings.HasPrefix(s.Fix, "run `ak supervise -restart`") ||
				!strings.Contains(s.Fix, fmt.Sprintf("kill %d", leader.PID)) {
				t.Fatalf("stale: ready %v, exit %d, supervisor %+v", ready, code, s)
			}
			if o := captain.Leader(e.akHome); o == nil || o.PID != leader.PID {
				t.Fatalf("ensure touched a stale supervisor: %v", o)
			}
		}
	})

	// A captain server with -no-autostart never starts a supervisor, even
	// from ensure_setup.
	t.Run("no autostart", func(t *testing.T) {
		e := newLaunchEnv(t, bin)
		stop(t, e.akHome)
		c := e.start(t, "AK_BIN="+bin, "CLAUDE_CONFIG_DIR="+e.dir, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"AK_COPILOT="+fakes+"/fake-copilot")
		out, _ := c.call("ensure_setup")
		if !strings.Contains(out, "not started, since this server runs with -no-autostart") || captain.Leader(e.akHome) != nil {
			t.Fatalf("ensure_setup with -no-autostart:\n%s", out)
		}
	})

	t.Run("no go", func(t *testing.T) {
		e := newLaunchEnv(t, bin)
		stop(t, e.akHome)
		steps, ready, code := run(t, e, "AK_GO="+filepath.Join(e.dir, "no-go"))
		if ready || code == 0 {
			t.Fatalf("ready %v, exit %d: %+v", ready, code, steps)
		}
		if s := steps["build"]; s.Status != captain.StepYou || !strings.Contains(s.Fix, "install Go") {
			t.Fatalf("build: %+v", s)
		}
		if s := steps["supervisor"]; s.Status != captain.StepYou || captain.Leader(e.akHome) != nil {
			t.Fatalf("supervisor: %+v", s)
		}
		// The dashboard step runs whatever the supervisor step said.
		if s := steps["dash"]; s.Status != captain.StepFixed {
			t.Fatalf("dash: %+v", s)
		}
		if _, err := os.Stat(filepath.Join(e.akHome, "bin")); !os.IsNotExist(err) {
			t.Fatalf("ensure with no go touched the build dir: %v", err)
		}
	})
}
