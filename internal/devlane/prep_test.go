package devlane

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// realGit is git as PATH had it when the package loaded, before any test put
// a shim in front of it.
var realGit, realGitErr = exec.LookPath("git")

// cutShortGit puts a git on PATH that, for one worktree add of path, does
// what a git killed while it removes its half-made worktree leaves: git's
// record of the worktree and the .git file gone, the checkout still there,
// and a failed exit.
func cutShortGit(t *testing.T, path string) {
	t.Helper()
	if realGitErr != nil {
		t.Fatal(realGitErr)
	}
	// A shim that ran itself as the real git would fork without end.
	for _, tmp := range []string{os.TempDir(), os.Getenv("GOTMPDIR")} {
		if rel, err := filepath.Rel(tmp, realGit); tmp != "" && err == nil && !strings.HasPrefix(rel, "..") {
			t.Fatalf("the real git %s is under %s, so it may be a test's shim", realGit, tmp)
		}
	}
	bin := t.TempDir()
	flag := filepath.Join(bin, "fail-once")
	write(t, flag, "")
	script := `#!/bin/sh
REAL_GIT=` + shq(realGit) + `
[ "$REAL_GIT" -ef "$0" ] && { echo "git shim: REAL_GIT is this shim" >&2; exit 97; }
"$REAL_GIT" "$@" || exit
case " $* " in *" worktree add "*) ;; *) exit 0 ;; esac
[ -e ` + shq(flag) + ` ] || exit 0
rm -f ` + shq(flag) + `
admin=$(sed -n 's/^gitdir: //p' ` + shq(filepath.Join(path, ".git")) + `)
rm -rf "$admin" ` + shq(filepath.Join(path, ".git")) + `
head -c 1048576 /dev/zero >` + shq(filepath.Join(path, "big")) + `
exit 143
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// shq quotes s for sh.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// noLeaks fails unless repo has no worktree but its own and nothing is left
// at path or its marker.
func noLeaks(t *testing.T, repo, path string) {
	t.Helper()
	for _, p := range []string{path, prepMarker(path)} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s left behind", p)
		}
	}
	if n := strings.Count(must(t, repo, "worktree", "list", "--porcelain"), "worktree "); n != 1 {
		t.Errorf("git lists %d worktrees, want only the repo's own", n)
	}
}

// A worktree add cut short removes its own partial checkout, and the retry
// makes the worktree.
func TestPrepCutShortCleansUp(t *testing.T) {
	for _, start := range []bool{false, true} {
		t.Run(fmt.Sprintf("start=%v", start), func(t *testing.T) {
			f := newFixture(t)
			wt := filepath.Join(f.tmp, "wt")
			var commit string
			if start {
				commit = must(t, f.repo, "rev-parse", "HEAD")
			}
			cutShortGit(t, wt)
			if err := EnsureWorktree(context.Background(), f.repo, wt, "ak/p", "main", commit); err == nil {
				t.Fatal("EnsureWorktree succeeded through the fault")
			}
			noLeaks(t, f.repo, wt)
			if err := EnsureWorktree(context.Background(), f.repo, wt, "ak/p", "main", commit); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if must(t, wt, "symbolic-ref", "--short", "HEAD") != "ak/p" {
				t.Fatal("retry's worktree is not on the lane's branch")
			}
			if _, err := os.Lstat(prepMarker(wt)); err == nil {
				t.Fatal("marker left next to a finished worktree")
			}
		})
	}
}

// A partial checkout a crashed prep left, with its marker, is replaced. One
// without the marker isn't the kernel's and is kept, as is a worktree with
// a live .git.
func TestPrepLeftover(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	ours := filepath.Join(f.tmp, "ours")
	if err := os.MkdirAll(filepath.Join(ours, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(ours, "sub", "half"), "x")
	os.Chmod(filepath.Join(ours, "sub"), 0o555)
	t.Cleanup(func() { os.Chmod(filepath.Join(ours, "sub"), 0o755) })
	write(t, prepMarker(ours), "")
	if err := EnsureWorktree(ctx, f.repo, ours, "ak/ours", "main", ""); err != nil {
		t.Fatalf("partial with marker: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(ours, "sub")); err == nil {
		t.Fatal("partial checkout's files survived")
	}
	if _, err := os.Lstat(prepMarker(ours)); err == nil {
		t.Fatal("marker left")
	}

	theirs := filepath.Join(f.tmp, "theirs")
	if err := os.Mkdir(theirs, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(theirs, "keep"), "x")
	if err := EnsureWorktree(ctx, f.repo, theirs, "ak/theirs", "main", ""); err == nil ||
		!strings.Contains(err.Error(), "is not a worktree") {
		t.Fatalf("dir without marker: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(theirs, "keep")); err != nil {
		t.Fatal("removed a directory the kernel didn't make")
	}

	// The kernel crashed after git made the worktree, before it dropped the
	// marker, and the worker has started.
	live := f.worktree(t, "live")
	write(t, filepath.Join(live, "work"), "x")
	write(t, prepMarker(live), "")
	if err := EnsureWorktree(ctx, f.repo, live, "ak/live", "main", ""); err != nil {
		t.Fatalf("live worktree with marker: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(live, "work")); err != nil {
		t.Fatal("removed a live worktree")
	}
	if _, err := os.Lstat(prepMarker(live)); err == nil {
		t.Fatal("marker left next to a live worktree")
	}
}
