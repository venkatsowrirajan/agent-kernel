// Package testenv holds setup shared by the test binaries. Only tests import
// it.
package testenv

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/gitenv"
	"github.com/venkatsowrirajan/agent-kernel/internal/housekeep"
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
	// MkdirTemp adds "/akc" and up to 10 digits.
	base, err := os.UserCacheDir()
	if err != nil || len(base)+14 > housekeep.MaxScratch {
		base = "/tmp"
	}
	os.MkdirAll(base, 0o700)
	dir, err := os.MkdirTemp(base, "akc")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	os.Setenv("XDG_CACHE_HOME", dir)
	return run()
}
