package devlane

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// mergedFixture is a Go module on origin's main, a lane branch that changes
// package a, and main moved on since with a change to package b.
func mergedFixture(t *testing.T) (f *fixture, l *store.Lane, oldBase, head string) {
	t.Helper()
	f = newFixture(t)
	for _, p := range []string{"a", "b"} {
		if err := os.MkdirAll(filepath.Join(f.seed, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(f.seed, "go.mod"), "module m\n")
	write(t, filepath.Join(f.seed, "a/a.go"), "package a\n")
	write(t, filepath.Join(f.seed, "b/b.go"), "package b\n")
	must(t, f.seed, "add", ".")
	must(t, f.seed, "commit", "-qm", "module")
	must(t, f.seed, "push", "-q", "origin", "HEAD:main")
	oldBase = must(t, f.seed, "rev-parse", "HEAD")
	wt := f.worktree(t, "l1")
	commit(t, wt, "a/a2.go", "package a\n")
	if err := os.MkdirAll(filepath.Join(wt, "c/testdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	commit(t, wt, "c/testdata/x.go", "package x\n")
	head = commit(t, wt, "doc.txt", "docs\n")
	commit(t, f.seed, "b/b2.go", "package b\n")
	must(t, f.seed, "push", "-q", "origin", "HEAD:main")
	return f, &store.Lane{ID: "l1", Repo: f.repo, BaseBranch: "main"}, oldBase, head
}

// TestMergedTree merges a PR head onto its moved base in a scratch worktree
// and lists the Go packages the PR touches, leaving the lane's own files
// alone.
func TestMergedTree(t *testing.T) {
	f, l, oldBase, head := mergedFixture(t)
	ctx := context.Background()
	base, err := FetchBase(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	if base == oldBase || base != must(t, f.seed, "rev-parse", "HEAD") {
		t.Fatalf("base %s: want origin's new tip", base)
	}
	if err := HaveCommit(ctx, l, head, 7); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.tmp, "merged")
	conflicts, err := MergedTree(ctx, f.repo, dir, base, head)
	if err != nil || conflicts != nil {
		t.Fatalf("MergedTree: %v, conflicts %v", err, conflicts)
	}
	for _, p := range []string{"a/a2.go", "b/b2.go"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("merged tree lacks %s: %v", p, err)
		}
	}
	pkgs, ok, err := TouchedGoPackages(ctx, f.repo, dir, base, head)
	if err != nil || !ok || !slices.Equal(pkgs, []string{"./a"}) {
		t.Fatalf("TouchedGoPackages = %v, %v, %v; want [./a] (no testdata, nothing from the base's own change)",
			pkgs, ok, err)
	}
	// A second build replaces the first.
	if _, err := MergedTree(ctx, f.repo, dir, base, head); err != nil {
		t.Fatalf("building again: %v", err)
	}
	RemoveMergedTree(f.repo, dir)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("merged tree left behind: %v", err)
	}
	if out := must(t, f.repo, "worktree", "list", "--porcelain"); slices.Contains(strings.Split(out, "\n"), "worktree "+dir) {
		t.Fatalf("git still lists the merged tree:\n%s", out)
	}
}

// TestMergedTreeConflict reports a head that doesn't merge onto the new base
// as its conflicting files, with no worktree.
func TestMergedTreeConflict(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "l1")
	head := commit(t, wt, "README", "lane\n")
	base := commit(t, f.seed, "README", "main\n")
	must(t, f.seed, "push", "-q", "origin", "HEAD:main")
	l := &store.Lane{ID: "l1", Repo: f.repo, BaseBranch: "main"}
	if got, err := FetchBase(context.Background(), l); err != nil || got != base {
		t.Fatalf("FetchBase = %s, %v; want %s", got, err, base)
	}
	dir := filepath.Join(f.tmp, "merged")
	conflicts, err := MergedTree(context.Background(), f.repo, dir, base, head)
	if err != nil || !slices.Equal(conflicts, []string{"README"}) {
		t.Fatalf("MergedTree = %v, %v; want the README conflict", conflicts, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("a conflict left a worktree: %v", err)
	}
}

func TestMergedCmds(t *testing.T) {
	repo := []string{"gofmt -l .", "go vet ./...", "set -o pipefail; go test -json ./... | testskips"}
	for _, c := range []struct {
		name   string
		checks []string
		pkgs   []string
		goMod  bool
		want   []string
	}{
		{"go repo", repo, []string{"./a", "./b c"}, true,
			[]string{"go vet ./...", "set -o pipefail; go test -json ./a './b c' | testskips"}},
		{"no Go package touched", repo, nil, true, []string{"go vet ./..."}},
		{"not one Go module", repo, []string{"./a"}, false, repo},
		{"no vet step", []string{"go test ./..."}, []string{"./a"}, true, []string{"go test ./..."}},
		{"test names its packages", []string{"go vet ./...", "go test ./x"}, []string{"./a"}, true,
			[]string{"go vet ./...", "go test ./x"}},
		{"make", []string{"make test"}, nil, false, []string{"make test"}},
	} {
		if got := MergedCmds(c.checks, c.pkgs, c.goMod); !slices.Equal(got, c.want) {
			t.Errorf("%s: MergedCmds = %q, want %q", c.name, got, c.want)
		}
	}
}
