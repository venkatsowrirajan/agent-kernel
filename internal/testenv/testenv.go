// Package testenv holds setup shared by the test binaries. Only tests import
// it.
package testenv

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/gitenv"
	"github.com/venkatsowrirajan/agent-kernel/internal/housekeep"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
)

// ScrubAK removes inherited kernel configuration before m.Run. Keep names
// only for the test runner's own opt-in switches and replay controls.
func ScrubAK(keep ...string) {
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "AK_") && !slices.Contains(keep, k) {
			os.Unsetenv(k)
		}
	}
}

// ScrubGit unsets the variables through which the environment running
// `go test` changes what the tests' own git commands do: the repo-local ones
// (GIT_DIR and the rest of `git rev-parse --local-env-vars`) and config
// injected with GIT_CONFIG_COUNT, GIT_CONFIG_KEY_n, GIT_CONFIG_VALUE_n or
// GIT_CONFIG_PARAMETERS. A git hook or `git rebase -x` sets the first kind,
// and an agent harness can set core.hooksPath through the second, which makes
// `git lfs install` in the fixtures refuse. Call it from TestMain before
// m.Run.
func ScrubGit() {
	for _, v := range gitenv.RepoVars() {
		os.Unsetenv(v)
	}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "GIT_CONFIG_KEY_") || strings.HasPrefix(k, "GIT_CONFIG_VALUE_") ||
			k == "GIT_CONFIG_COUNT" || k == "GIT_CONFIG_PARAMETERS" {
			os.Unsetenv(k)
		}
	}
}

// UTC makes time.Local UTC for the rest of the test binary and for the
// processes it starts, so tests can print times without depending on the
// host's zone. Call it from TestMain before m.Run. The time package loads
// Local from TZ on first use, so setting TZ here works as long as nothing has
// read a local time yet, and UTC panics if something has. Assigning
// time.Local in a test instead races with every time.Now on another
// goroutine, such as a supervisor's ticker.
func UTC() {
	os.Setenv("TZ", "UTC")
	if _, off := time.Now().Zone(); off != 0 {
		panic("testenv.UTC: time.Local was loaded before TZ was set")
	}
}

// Token is a run token unique to this test binary and test. An adapter's Exit
// kills every process whose environment carries the run's token, and the
// packages' test binaries run in parallel, so a fixed token shared by two
// fixtures lets one test's cleanup kill another test's processes.
func Token(t testing.TB) string {
	return fmt.Sprintf("tok-%d-%s", os.Getpid(), t.Name())
}

// WithCache runs run with XDG_CACHE_HOME pointing at a fresh dir and removes
// that dir after. A supervisor puts each worker run's TMPDIR in the user's
// cache dir, and a test can end with runs still live, so their dirs would
// otherwise stay in the real one. The dir goes in the real cache dir when
// that is short, so runs' dirs fit in it rather than falling back to /tmp.
func WithCache(run func() int) int {
	real, err := os.UserCacheDir()
	// go test doesn't pass GOCACHE on, and the go builds the tests run would
	// otherwise start from an empty build cache in the fresh dir. Ask the go
	// command, so a cache set with `go env -w` is kept too.
	if err == nil && os.Getenv("GOCACHE") == "" {
		c := filepath.Join(real, "go-build")
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil && len(bytes.TrimSpace(out)) > 0 {
			c = string(bytes.TrimSpace(out))
		}
		os.Setenv("GOCACHE", c)
	}
	base := real
	// MkdirTemp adds "/akc" and up to 10 digits.
	if err != nil || len(base)+14 > housekeep.MaxScratch {
		base = "/tmp"
	}
	os.MkdirAll(base, 0o700)
	sweepCaches(base)
	dir, err := os.MkdirTemp(base, "akc")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer removeCache(dir)
	pid := os.Getpid()
	if err := os.WriteFile(filepath.Join(dir, cacheOwner), []byte(fmt.Sprintf("%d %s", pid, proc.StartTime(pid))), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	os.Setenv("XDG_CACHE_HOME", dir)
	return run()
}

// cacheOwner is the file in a WithCache dir that names the test binary that
// made it, as "pid start".
const cacheOwner = "owner"

// sweepCaches removes the WithCache dirs in base whose test binary is gone. A
// binary killed or timed out never removed its own. A dir with no owner file
// is still being made, or isn't one of them, and stays.
func sweepCaches(base string) {
	dirs, _ := filepath.Glob(filepath.Join(base, "akc*"))
	for _, d := range dirs {
		b, err := os.ReadFile(filepath.Join(d, cacheOwner))
		if err != nil {
			continue
		}
		p, start, _ := strings.Cut(string(b), " ")
		if pid, err := strconv.Atoi(p); err == nil && start != "" && !proc.Alive(pid, start) {
			removeCache(d)
		}
	}
}

// removeCache removes a WithCache dir, read-only trees in it too, and says
// on stderr when it can't.
func removeCache(d string) {
	if err := housekeep.RemoveTree(d); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}
