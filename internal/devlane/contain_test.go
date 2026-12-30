package devlane

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/contain"
	"github.com/venkatsowrirajan/agent-kernel/internal/contain/containtest"
	"github.com/venkatsowrirajan/agent-kernel/internal/goenv"
)

// A check that starts a self-recursive shim chain, orphaned and setsid'd so
// neither its process group nor its exit stops it, is killed at its process
// cap well below the chain's own bound. The checks fail with the cap as
// their reason, not a timeout, and nothing of the chain survives.
func TestChecksProcessCap(t *testing.T) {
	containtest.Need(t)
	isolateGit(t)
	shim := containtest.Shim(t)
	t.Setenv("PATH", shim+":"+os.Getenv("PATH"))
	t.Setenv("AK_SHIM", shim)
	t.Cleanup(func() {
		proc := containtest.Survivors(shim)
		if proc != 0 {
			t.Errorf("%d shim processes survived the test", proc)
		}
	})
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "run", CheckLog)
	const limit = 100
	start := time.Now()
	res, err := runChecks(context.Background(), dir, []string{`(setsid git status </dev/null >/dev/null 2>&1 &); sleep 60`},
		"", log, 90*time.Second, goenv.Settings{ProcCap: limit})
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed || res.TimedOut || res.ProcCap != limit || time.Since(start) > 30*time.Second {
		t.Fatalf("after %v: %+v", time.Since(start), res)
	}
	if !strings.Contains(res.Summary(), "hit the process cap of 100") || !strings.Contains(res.Feedback(), contain.CapVar) {
		t.Fatalf("summary %q\nfeedback %q", res.Summary(), res.Feedback())
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), contain.CapMessage(limit)) {
		t.Fatalf("log:\n%s", b)
	}
	if n := containtest.Survivors(shim); n != 0 {
		t.Fatalf("%d shim processes survived the checks", n)
	}
}

// A passing check's setsid'd background child, which its process group
// kill misses, is reaped when the check ends.
func TestChecksReapBackgroundChild(t *testing.T) {
	containtest.Need(t)
	isolateGit(t)
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "run", CheckLog)
	mark := filepath.Join(dir, "mark")
	t.Setenv("AK_SHIM", mark)
	res, err := runChecks(context.Background(), dir, []string{"setsid sh -c 'sleep 2; touch late' & echo started"},
		"", log, time.Minute, goenv.Settings{ProcCap: 64})
	if err != nil || !res.Passed {
		t.Fatalf("%+v %v", res, err)
	}
	if n := containtest.Survivors(mark); n != 0 {
		t.Fatalf("%d of the check's processes outlived it", n)
	}
	time.Sleep(3 * time.Second)
	if exists(filepath.Join(dir, "late")) {
		t.Fatal("background child outlived its check")
	}
}

// Checks left by a supervisor that died are found by their tag, and the
// whole namespace goes, setsid'd members included.
func TestKillLeftoverContainedChecks(t *testing.T) {
	containtest.Need(t)
	mark := t.TempDir()
	// A tag of this test binary's own: t.TempDir's base name is the same in
	// every run, and the kill below would reach a run in another binary.
	tag := fmt.Sprintf("leftover-%d", os.Getpid())
	cmd := exec.Command("/bin/sh", "-c", "setsid sleep 60 & sleep 60")
	cmd.Env = append(os.Environ(), CheckTagEnv+"="+tag, "AK_SHIM="+mark)
	box, err := contain.Wrap(cmd, 32)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := box.Release(); err != nil {
		t.Fatal(err)
	}
	defer box.Sweep(5 * time.Second)
	go cmd.Wait()
	for i := 0; containtest.Survivors(mark) < 2; i++ {
		if i == 100 {
			t.Fatal("the check never started its sleeps")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The group's leader has another start time, as after pid reuse, so only
	// the tag can find these.
	pidPath := filepath.Join(t.TempDir(), CheckPID)
	os.WriteFile(pidPath, []byte(fmt.Sprintf("%d %s %s\n", cmd.Process.Pid, "another-start", tag)), 0o600)
	KillLeftoverChecks(pidPath)
	if n := containtest.Survivors(mark); n != 0 {
		t.Fatalf("%d processes of the leftover check survived", n)
	}
}

// An empty or blank checks.pid, left by a crash between creating and
// writing it, is removed without a panic: every supervisor start reads it.
func TestKillLeftoverChecksEmptyFile(t *testing.T) {
	for _, body := range []string{"", " \n"} {
		pidPath := filepath.Join(t.TempDir(), CheckPID)
		os.WriteFile(pidPath, []byte(body), 0o600)
		KillLeftoverChecks(pidPath)
		if exists(pidPath) {
			t.Fatalf("%q: pid file kept", body)
		}
	}
}
