package devlane

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func TestParseNumstat(t *testing.T) {
	out := "3\t1\tmain.go\x00" + "-\t-\tlogo.png\x00" + "2\t2\t\x00old/name.go\x00new/name.go\x00" +
		"500\t0\tgo.sum\x00" + "40\t0\tvendor/x/y.go\x00" + "7\t0\tsub/yarn.lock\x00"
	st, bin, err := parseNumstat(out, []string{"go.sum", "vendor/**", "*.lock"})
	if from, ok := bin["logo.png"]; err != nil || st.Lines != 5 || st.Files != 3 || len(bin) != 1 || !ok || from != "" {
		t.Fatalf("got %+v %v, %v; want 5 added lines in 3 files, logo.png binary", st, bin, err)
	}
	if st, _, _ := parseNumstat(out, nil); st.Lines != 552 || st.Files != 6 {
		t.Fatalf("without exclusions got %+v", st)
	}
	if _, _, err := parseNumstat("x\ty\n", nil); err == nil {
		t.Fatal("malformed output accepted")
	}
}

// A binary rename reports its old path, so the recount can see one renamed
// out of an excluded path.
func TestParseNumstatBinaryRenameSources(t *testing.T) {
	out := "-\t-\t\x00vendor/big.bin\x00big.bin\x00" + "1\t0\t\x00a.go\x00b.go\x00" + "-\t-\tlogo.png\x00"
	_, bin, err := parseNumstat(out, nil)
	if err != nil || !maps.Equal(bin, map[string]string{"big.bin": "vendor/big.bin", "logo.png": ""}) {
		t.Fatalf("got %q, %v", bin, err)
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
	for _, g := range []string{"", "a/[", "a**/x", "gen/**.go", "/vendor/**", "../x", "a//b", "./x", "a/", "x/../y",
		"[!x]ig.dat", "a/[[:alpha:]].go"} {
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

// Git config that drops or changes the a/ and b/ prefixes in diff headers
// doesn't hide the lines of files marked binary.
func TestDiffSizeIgnoresPrefixConfig(t *testing.T) {
	for _, key := range []string{"diff.noprefix", "diff.mnemonicPrefix"} {
		t.Run(key, func(t *testing.T) {
			f := newFixture(t)
			wt := f.worktree(t, "big")
			must(t, f.repo, "config", key, "true")
			write(t, filepath.Join(wt, ".gitattributes"), "* binary\n")
			head := commit(t, wt, "big.go", strings.Repeat("x\n", 500))
			l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
			st, err := DiffSize(context.Background(), l, head, []string{".gitattributes"})
			if err != nil || st != (DiffStat{Lines: 500, Files: 1}) {
				t.Fatalf("got %+v, %v; want 500 lines in 1 file", st, err)
			}
		})
	}
}

// A binary path the patch parser can't find, or finds renamed from another
// path than numstat showed, makes every patch line outside the excludes
// count, never 0.
func TestRecountFailsClosed(t *testing.T) {
	files := []patchFile{{path: "go.sum", lines: 40}, {path: "odd", lines: 500}, {path: "logo.png", lines: 3, nul: true},
		{path: "moved.bin", lines: 7, from: "other.txt"}}
	exclude := []string{"go.sum"}
	st := recount(DiffStat{Lines: 2, Files: 3}, map[string]string{"logo.png": "", "missing": ""}, files, exclude)
	if st.Lines != 510 || st.Unmatched != 1 {
		t.Fatalf("got %+v, want the 510 patch lines outside the excludes", st)
	}
	st = recount(DiffStat{Lines: 2, Files: 3}, map[string]string{"moved.bin": "vendor/moved.bin"}, files, exclude)
	if st.Lines != 510 || st.Unmatched != 1 {
		t.Fatalf("a rename from another path matched: %+v", st)
	}
	st = recount(DiffStat{Lines: 2, Files: 3}, map[string]string{"logo.png": "", "odd": ""}, files, exclude)
	if st != (DiffStat{Lines: 505, Files: 3, Binary: 1}) {
		t.Fatalf("got %+v", st)
	}
}

// A path with a control character and a byte that isn't UTF-8 comes back
// from git's quoting exactly, so its lines count as text.
func TestDiffSizeOddPathBytes(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("APFS rejects non-UTF-8 filenames (EILSEQ)")
	}
	f := newFixture(t)
	wt := f.worktree(t, "odd")
	write(t, filepath.Join(wt, ".gitattributes"), "* binary\n")
	head := commit(t, wt, "a\xff\tb.go", strings.Repeat("x\n", 30))
	l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	st, err := DiffSize(context.Background(), l, head, []string{".gitattributes"})
	if err != nil || st != (DiffStat{Lines: 30, Files: 1}) {
		t.Fatalf("got %+v, %v; want 30 lines in 1 file", st, err)
	}
}

// The recount's patch leaves out excluded paths, so a big lockfile doesn't
// make it bigger.
func TestExcludePathspecs(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "ex")
	for _, p := range []string{"sub/go.sum", "vendor/x/y.go", "api/v1/x.pb.go"} {
		if err := os.MkdirAll(filepath.Join(wt, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(wt, p), "x\n")
	}
	write(t, filepath.Join(wt, "go.sum"), "x\n")
	head := commit(t, wt, "main.go", "x\n")
	args := append([]string{"diff", "--src-prefix=a/", "--dst-prefix=b/", "origin/main..." + head, "--"},
		excludePathspecs([]string{"go.sum", "vendor/**", "**/*.pb.go"})...)
	out, err := LaneWorktree(&store.Lane{Repo: f.repo, Worktree: wt}).gitCtx(context.Background(), args...)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, pf := range patchFiles(out) {
		got = append(got, pf.path)
	}
	if !slices.Equal(got, []string{"main.go"}) {
		t.Fatalf("patch has %q, want only main.go", got)
	}
}

// A NUL byte drops only the line that holds it, not the whole file.
func TestDiffSizeNulLinesOnly(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "nul")
	head := commit(t, wt, "gen.go", "\x00 header\n"+strings.Repeat("x := 1\n", 2000))
	l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	st, err := DiffSize(context.Background(), l, head, nil)
	if err != nil || st != (DiffStat{Lines: 2000, Files: 1, Binary: 1}) {
		t.Fatalf("got %+v, %v; want 2000 lines in 1 binary file", st, err)
	}
}

// A real binary's lines without a NUL byte count, as any changed line does.
// Repos leave assets out with diff_exclude.
func TestDiffSizeRealBinaryCountsNulFreeLines(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "png")
	png := "\x89PNG\r\n\x1a\n" + strings.Repeat("\x00\x01IDAT\n", 10) + strings.Repeat("\xff\xfe\xfd\n", 6)
	head := commit(t, wt, "logo.png", png)
	l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	st, err := DiffSize(context.Background(), l, head, nil)
	// The 2 header lines and the 6 NUL-free lines count, the 10 with a NUL
	// don't.
	if err != nil || st != (DiffStat{Lines: 8, Files: 1, Binary: 1}) {
		t.Fatalf("got %+v, %v; want 8 lines in 1 binary file", st, err)
	}
	if st, err := DiffSize(context.Background(), l, head, []string{"*.png"}); err != nil || st != (DiffStat{}) {
		t.Fatalf("excluded asset counted: %+v, %v", st, err)
	}
}

// A deleted line with a NUL byte still makes the file binary. Deleted lines
// don't count.
func TestPatchFilesDeletedNulLine(t *testing.T) {
	got := patchFiles("diff --git a/x b/x\n@@ -1,2 +0,0 @@\n-a\x00b\n-text\n")
	if !slices.Equal(got, []patchFile{{path: "x", nul: true}}) {
		t.Fatalf("got %+v", got)
	}
}

// A diff_exclude glob saved before validation that git refuses as a
// pathspec, such as /vendor/** or ../x, doesn't break the recount.
func TestDiffSizeSkipsInvalidSavedGlobs(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "bad")
	write(t, filepath.Join(wt, ".gitattributes"), "* binary\n")
	head := commit(t, wt, "big.go", strings.Repeat("x\n", 40))
	l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	st, err := DiffSize(context.Background(), l, head, []string{"/vendor/**", "../x", ".gitattributes"})
	if err != nil || st != (DiffStat{Lines: 40, Files: 1}) {
		t.Fatalf("got %+v, %v; want 40 lines in 1 file", st, err)
	}
}

// A binary-marked file renamed out of an excluded path counts its changed
// lines, not its whole content as new.
func TestDiffSizeRenameOutOfExcluded(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "mv")
	if err := os.MkdirAll(filepath.Join(wt, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(wt, ".gitattributes"), "* binary\n")
	commit(t, wt, "vendor/big.txt", strings.Repeat("line\n", 3000))
	must(t, wt, "push", "-q", "origin", "HEAD:main")
	must(t, wt, "fetch", "-q", "origin")
	must(t, wt, "mv", "vendor/big.txt", "big.txt")
	head := commit(t, wt, "big.txt", strings.Repeat("line\n", 3000)+"one more\n")
	l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	st, err := DiffSize(context.Background(), l, head, []string{"vendor/**"})
	if err != nil || st != (DiffStat{Lines: 1, Files: 1}) {
		t.Fatalf("got %+v, %v; want 1 line in 1 file", st, err)
	}
}

// A glob git reads unlike ExcludedPath, saved before validation refused it,
// drops a binary file from the recount patch that ExcludedPath keeps: the
// recount measures again over every path instead of counting it as 0.
func TestDiffSizeGlobReadDifferently(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "neg")
	write(t, filepath.Join(wt, ".gitattributes"), "*.dat binary\n")
	head := commit(t, wt, "big.dat", strings.Repeat("x\n", 5000))
	l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	st, err := DiffSize(context.Background(), l, head, []string{"[!x]ig.dat", ".gitattributes"})
	if err != nil || st != (DiffStat{Lines: 5000, Files: 1}) {
		t.Fatalf("got %+v, %v; want 5000 lines in 1 file", st, err)
	}
}

// An excluded path can make git pair renames differently in the recount
// patch: with a file moved into vendor/ left out, a new binary file pairs
// with the moved file's old path. The recount measures again over every
// path and counts the new file in full.
func TestDiffSizeExcludeRepairsRename(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "pair")
	write(t, filepath.Join(wt, ".gitattributes"), "*.bin binary\n")
	body := strings.Repeat("shared line\n", 70)
	commit(t, wt, "s.txt", body+strings.Repeat("s\n", 30))
	must(t, wt, "push", "-q", "origin", "HEAD:main")
	must(t, wt, "fetch", "-q", "origin")
	if err := os.MkdirAll(filepath.Join(wt, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, wt, "mv", "s.txt", "vendor/z.txt")
	head := commit(t, wt, "y.bin", body+strings.Repeat("y\n", 30))
	l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	st, err := DiffSize(context.Background(), l, head, []string{"vendor/**", ".gitattributes"})
	if err != nil || st != (DiffStat{Lines: 100, Files: 1}) {
		t.Fatalf("got %+v, %v; want 100 lines in 1 file", st, err)
	}
}

// A change that mostly deletes stays small: only added lines count, so a
// doc cut of +2 -300 is 2 lines.
func TestDiffSizeCountsAddedLinesOnly(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "cut")
	commit(t, wt, "doc.md", strings.Repeat("old line\n", 300))
	must(t, wt, "push", "-q", "origin", "HEAD:main")
	must(t, wt, "fetch", "-q", "origin")
	head := commit(t, wt, "doc.md", "new\nshort\n")
	l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	st, err := DiffSize(context.Background(), l, head, nil)
	if err != nil || st != (DiffStat{Lines: 2, Files: 1}) {
		t.Fatalf("got %+v, %v; want 2 added lines in 1 file", st, err)
	}
}

func TestPatchFiles(t *testing.T) {
	patch := "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1,2 @@\n-old\n+++new\n+--more\n\\ No newline at end of file\n" +
		"diff --git a/dir with space/y b/dir with space/y\nnew file mode 100644\n--- /dev/null\n+++ b/dir with space/y\n@@ -0,0 +1 @@\n+y\x00z\n" +
		"diff --git a/old name b/new name\nsimilarity index 50%\nrename from old name\nrename to new name\n@@ -1 +1 @@\n-a\n+b\n" +
		"diff --git \"a/q\\\"uote\" \"b/q\\\"uote\"\ndeleted file mode 100644\n--- \"a/q\\\"uote\"\n+++ /dev/null\n@@ -1 +0,0 @@\n-q\n" +
		"diff --git a/l b/l\ndeleted file mode 120000\n@@ -1 +0,0 @@\n-x\n" +
		"diff --git a/l b/l\nnew file mode 100644\n@@ -0,0 +1 @@\n+x\n"
	got := patchFiles(patch)
	want := []patchFile{{path: "x", lines: 2}, {path: "dir with space/y", nul: true},
		{path: "new name", lines: 1, from: "old name"}, {path: `q"uote`}, {path: "l"}, {path: "l", lines: 1}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

// A file whose every changed line holds a NUL byte counts no lines, but
// still counts as a changed, binary file.
func TestDiffSizeNulOnEveryLineCountsNone(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "bin")
	write(t, filepath.Join(wt, "logo.png"), strings.Repeat("\x89PNG\x00\n", 300))
	head := commit(t, wt, "big.txt", strings.Repeat("x\n", 20))
	l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	st, err := DiffSize(context.Background(), l, head, nil)
	if err != nil || st != (DiffStat{Lines: 20, Files: 2, Binary: 1}) {
		t.Fatalf("got %+v, %v; want 20 lines in 2 files, 1 binary", st, err)
	}
}

// Thousands of files git shows as binary, with long paths, overflow a
// command line if the recount passes their paths to git.
func TestDiffSizeManyBinaryPaths(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "many")
	write(t, filepath.Join(wt, ".gitattributes"), "* binary\n")
	dir := wt
	for c := range "abcd" {
		dir = filepath.Join(dir, strings.Repeat(string(rune('a'+c)), 200))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const n = 3000 // about 2.4 MB of paths, past Linux's 2 MB default
	for i := range n {
		write(t, filepath.Join(dir, fmt.Sprintf("file-%06d.txt", i)), "x\n")
	}
	head := commit(t, wt, "more.txt", "y\n")
	l := &store.Lane{Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	st, err := DiffSize(context.Background(), l, head, []string{".gitattributes"})
	if err != nil || st != (DiffStat{Lines: n + 1, Files: n + 1}) {
		t.Fatalf("got %+v, %.300v; want %d lines in %[3]d files", st, err, n+1)
	}
}

// Lockfiles don't count unless the repo sets its own list, and an empty list
// counts every path. The JSON keeps an empty list apart from none.
func TestDiffExcludes(t *testing.T) {
	var c RepoConfig
	for _, p := range []string{"go.sum", "web/package-lock.json", "yarn.lock", "a/pnpm-lock.yaml", "Cargo.lock",
		"poetry.lock", "uv.lock"} {
		if !ExcludedPath(p, c.DiffExcludes()) {
			t.Errorf("%s counts by default", p)
		}
	}
	if ExcludedPath("main.go", c.DiffExcludes()) || ExcludedPath("go.mod", c.DiffExcludes()) {
		t.Error("source excluded by default")
	}
	if err := ValidDiffExclude(DefaultDiffExclude); err != nil {
		t.Fatal(err)
	}
	c.DiffExclude = []string{"*.gen.go"}
	if ExcludedPath("go.sum", c.DiffExcludes()) || !ExcludedPath("x.gen.go", c.DiffExcludes()) {
		t.Error("a repo's list doesn't replace the defaults")
	}
	for _, set := range [][]string{nil, {}} {
		b, err := json.Marshal(RepoConfig{DiffExclude: set})
		if err != nil {
			t.Fatal(err)
		}
		var got RepoConfig
		if err := json.Unmarshal(b, &got); err != nil || (got.DiffExclude == nil) != (set == nil) ||
			got.IsZero() != (set == nil) {
			t.Fatalf("%s read back as %#v, %v", b, got.DiffExclude, err)
		}
	}
	c.DiffExclude = []string{DiffExcludeDefault, "*.gen.go"}
	if got := c.DiffExcludes(); !slices.Equal(got, append(slices.Clone(DefaultDiffExclude), "*.gen.go")) {
		t.Errorf("default doesn't stand for the defaults: %q", got)
	}
	if len((RepoConfig{DiffExclude: []string{}}).DiffExcludes()) != 0 {
		t.Error("an empty list doesn't count every path")
	}
}
