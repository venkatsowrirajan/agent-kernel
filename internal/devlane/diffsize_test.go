package devlane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func TestParseNumstat(t *testing.T) {
	out := "3\t1\tmain.go\x00" + "-\t-\tlogo.png\x00" + "2\t2\t\x00old/name.go\x00new/name.go\x00" +
		"500\t0\tgo.sum\x00" + "40\t0\tvendor/x/y.go\x00" + "7\t0\tsub/yarn.lock\x00"
	st, bin, err := parseNumstat(out, []string{"go.sum", "vendor/**", "*.lock"})
	if err != nil || st.Lines != 8 || st.Files != 3 || len(bin) != 1 || bin[0] != "logo.png" {
		t.Fatalf("got %+v %q, %v; want 8 lines in 3 files, logo.png binary", st, bin, err)
	}
	if st, _, _ := parseNumstat(out, nil); st.Lines != 555 || st.Files != 6 {
		t.Fatalf("without exclusions got %+v", st)
	}
	if _, _, err := parseNumstat("x\ty\n", nil); err == nil {
		t.Fatal("malformed output accepted")
	}
}

func TestExcludedPath(t *testing.T) {
	for _, c := range []struct {
		path, glob string
		want       bool
	}{
		{"go.sum", "go.sum", true},
		{"tools/go.sum", "go.sum", true},
		{"api/gen/x.pb.go", "api/gen/*.pb.go", true},
		{"x.pb.go", "api/gen/*.pb.go", false},
		{"vendor/a/b.go", "vendor/**", true},
		{"vendorx/b.go", "vendor/**", false},
		{"main.go", "*.lock", false},
		{"vendor", "vendor/**", true},
		{"api/v1/gen/x.pb.go", "**/*.pb.go", true},
		{"x.pb.go", "**/*.pb.go", true},
		{"a/b/c/d.txt", "a/**/d.txt", true},
		{"a/d.txt", "a/**/d.txt", true},
		{"a/b/c/e.txt", "a/**/d.txt", false},
	} {
		if got := ExcludedPath(c.path, []string{c.glob}); got != c.want {
			t.Errorf("ExcludedPath(%q, %q) = %v", c.path, c.glob, got)
		}
	}
}

func TestValidDiffExclude(t *testing.T) {
	if err := ValidDiffExclude([]string{"go.sum", "vendor/**", "**/*.pb.go", "a/**/b"}); err != nil {
		t.Fatal(err)
	}
	for _, g := range []string{"", "a/[", "a**/x", "gen/**.go"} {
		if err := ValidDiffExclude([]string{g}); err == nil {
			t.Errorf("ValidDiffExclude(%q) accepted", g)
		}
	}
}

// Attributes that make git show a file as binary, committed or local to the
// clone, don't hide its lines from the count.
func TestDiffSizeCountsFilesMarkedBinary(t *testing.T) {
	for _, route := range []string{"committed", "info"} {
		t.Run(route, func(t *testing.T) {
			f := newFixture(t)
			wt := f.worktree(t, "big")
			if route == "committed" {
				write(t, filepath.Join(wt, ".gitattributes"), "* -diff\n")
			} else {
				if err := os.MkdirAll(filepath.Join(f.repo, ".git", "info"), 0o755); err != nil {
					t.Fatal(err)
				}
				write(t, filepath.Join(f.repo, ".git", "info", "attributes"), "* binary\n")
			}
			must(t, wt, "mv", "README", "README.md")
			head := commit(t, wt, "big.txt", strings.Repeat("x\n", 500))
			l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
			st, err := DiffSize(context.Background(), l, head, []string{".gitattributes"})
			// big.txt's 500 lines and README's rename with no change.
			if err != nil || st.Lines != 500 || st.Files != 2 {
				t.Fatalf("got %+v, %v; want 500 lines in 2 files", st, err)
			}
		})
	}
}

func TestCountPatchLines(t *testing.T) {
	patch := "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1,2 @@\n-old\n+++new\n+--more\n\\ No newline at end of file\n" +
		"diff --git a/y b/y\nnew file mode 100644\n--- /dev/null\n+++ b/y\n@@ -0,0 +1 @@\n+y\n"
	if n := countPatchLines(patch); n != 4 {
		t.Fatalf("counted %d lines, want 4", n)
	}
}
