// Package containtest has the fork-chain fixtures that tests of process
// containment share.
package containtest

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/contain"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
)

// MaxDepth bounds every shim chain, so a broken cap can't fork more than
// this many processes on the host.
const MaxDepth = 400

// Shim writes a git that calls git again, the self-recursive shim that once
// forked about 216,000 processes, and returns its dir, to put first on PATH.
// Each copy waits for the next, so the chain grows until something stops it.
// Past MaxDepth a copy only sleeps. Each copy exports AK_SHIM as the dir, so
// Survivors can count its descendants from outside.
func Shim(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"d=${AK_SHIM_DEPTH:-0}\n" +
		"export AK_SHIM=" + dir + "\n" +
		"[ \"$d\" -ge " + strconv.Itoa(MaxDepth) + " ] && exec sleep 120\n" +
		"AK_SHIM_DEPTH=$((d + 1)) git \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Survivors counts live processes started with AK_SHIM set to dir: a shim
// copy, anything it started, or anything a test gave that variable.
func Survivors(dir string) int { return len(proc.WithEnv("AK_SHIM", dir)) }

// Need skips t where this host can't contain a process.
func Need(t *testing.T) {
	t.Helper()
	if err := contain.Probe(); err != nil {
		t.Skipf("process containment isn't available here: %v", err)
	}
}
