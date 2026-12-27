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
	touched, err := TouchedGoPackages(ctx, f.repo, dir, base, head)
	if err != nil || !touched.OneModule || touched.AllPkgs || !slices.Equal(touched.Pkgs, []string{"./a"}) {
		t.Fatalf("TouchedGoPackages = %+v, %v; want [./a] (nothing from testdata with no package above it, "+
			"nothing from the base's own change)", touched, err)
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
	mod := func(pkgs ...string) Touched { return Touched{OneModule: true, Pkgs: pkgs} }
	for _, c := range []struct {
		name   string
		checks []string
		t      Touched
		want   []string
		scope  string
	}{
		{"go repo", repo, mod("./a", "./b c"),
			[]string{"go vet ./...", "set -o pipefail; go test -json ./a './b c' | testskips"},
			"vet and the tests of 2 packages"},
		{"no Go package touched", repo, mod(), []string{"go vet ./..."}, "vet only, no package touched"},
		{"go.mod changed", repo, Touched{OneModule: true, AllPkgs: true}, repo[1:],
			"vet and every package's tests, since a go.mod, go.sum or go.work file changed"},
		{"not one Go module", repo, Touched{Pkgs: []string{"./a"}}, repo, "the repo's checks"},
		{"no vet step", []string{"go test ./..."}, mod("./a"), []string{"go test ./..."}, "the repo's checks"},
		{"test names its packages", []string{"go vet ./...", "go test ./x"}, mod("./a"),
			[]string{"go vet ./...", "go test ./x"}, "the repo's checks"},
		{"make", []string{"make test"}, Touched{}, []string{"make test"}, "the repo's checks"},
	} {
		got, scope := MergedCmds(c.checks, c.t)
		if !slices.Equal(got, c.want) || scope != c.scope {
			t.Errorf("%s: MergedCmds = %q, %q, want %q, %q", c.name, got, scope, c.want, c.scope)
		}
	}
}

// TestTouchedGoPackages maps each changed file, Go or not, to the package
// it belongs to, and leaves out dirs go can't load.
func TestTouchedGoPackages(t *testing.T) {
	tree := map[string]string{
		"go.mod":               "module m\n\ngo 1.21\n",
		"store/store.go":       "package store\n",
		"store/schema.sql":     "create table t (x int);\n",
		"store/testdata/g.txt": "golden\n",
		"gen/gen.go":           "//go:build ignore\n\npackage gen\n",
		"onlytest/x_test.go":   "package onlytest\n",
		"docs/a.md":            "docs\n",
		".github/ci.yml":       "ci\n",
		"sub/go.mod":           "module sub\n",
		"sub/s.go":             "package s\n",
	}
	for _, c := range []struct {
		name    string
		changed []string
		want    Touched
	}{
		{"embedded file", []string{"store/schema.sql"}, Touched{OneModule: true, Pkgs: []string{"./store"}}},
		{"testdata golden", []string{"store/testdata/g.txt"}, Touched{OneModule: true, Pkgs: []string{"./store"}}},
		{"test-only package", []string{"onlytest/x_test.go"}, Touched{OneModule: true, Pkgs: []string{"./onlytest"}}},
		{"build-constrained dir", []string{"gen/gen.go", "store/store.go"},
			Touched{OneModule: true, Pkgs: []string{"./store"}}},
		{"docs and CI only", []string{"docs/a.md", ".github/ci.yml"}, Touched{OneModule: true}},
		{"go.sum", []string{"go.sum", "store/store.go"}, Touched{OneModule: true, AllPkgs: true}},
		{"nested module", []string{"sub/s.go"}, Touched{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			for p, body := range tree {
				if err := os.MkdirAll(filepath.Join(f.seed, filepath.Dir(p)), 0o755); err != nil {
					t.Fatal(err)
				}
				write(t, filepath.Join(f.seed, p), body)
			}
			must(t, f.seed, "add", ".")
			must(t, f.seed, "commit", "-qm", "tree")
			base := must(t, f.seed, "rev-parse", "HEAD")
			for _, p := range c.changed {
				write(t, filepath.Join(f.seed, p), tree[p]+"// changed\n")
			}
			must(t, f.seed, "add", ".")
			must(t, f.seed, "commit", "-qm", "change")
			head := must(t, f.seed, "rev-parse", "HEAD")
			got, err := TouchedGoPackages(context.Background(), f.seed, f.seed, base, head)
			if err != nil || got.OneModule != c.want.OneModule || got.AllPkgs != c.want.AllPkgs ||
				!slices.Equal(got.Pkgs, c.want.Pkgs) {
				t.Fatalf("TouchedGoPackages = %+v, %v; want %+v", got, err, c.want)
			}
		})
	}
}
