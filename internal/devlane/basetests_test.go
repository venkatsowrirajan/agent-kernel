package devlane

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func TestParseGoTests(t *testing.T) {
	jsonOut := strings.Join([]string{
		`{"Action":"run","Package":"m/b","Test":"TestB"}`,
		`{"Action":"fail","Package":"m/b","Test":"TestB/sub"}`,
		`{"Action":"fail","Package":"m/b","Test":"TestB"}`,
		`{"Action":"pass","Package":"m/b","Test":"TestOK"}`,
		`{"Action":"fail","Package":"m/b"}`,
		`{"Action":"fail","Package":"m/c","Test":"TestC"}`,
		`{"Action":"fail","Package":"m/c"}`,
	}, "\n")
	// What scripts/testskips prints of go test -json: the failed tests'
	// output, then the package lines, another package's ok between them.
	text := strings.Join([]string{
		"ok  \tm/a\t0.1s",
		"=== RUN   TestB",
		"    --- FAIL: TestB/sub (0.00s)",
		"--- FAIL: TestB (0.00s)",
		"ok  \tm/d\t0.1s",
		"FAIL",
		"FAIL\tm/b\t0.2s",
		"--- FAIL: TestC (0.00s)",
		"FAIL\tm/c\t0.2s",
	}, "\n")
	for _, c := range []struct {
		name   string
		out    string
		failed []goTest
		named  bool
	}{
		{"json", jsonOut, []goTest{{"m/b", "TestB"}, {"m/c", "TestC"}}, true},
		{"text", text, []goTest{{"m/b", "TestB"}, {"m/c", "TestC"}}, true},
		{"build failure", `{"Action":"fail","Package":"m/b"}` + "\n", nil, false},
		{"text build failure", "FAIL\tm/b [build failed]\n", nil, false},
		{"a package with no failed test", jsonOut + "\n" + `{"Action":"fail","Package":"m/e"}`, nil, false},
		{"a test with no package line", "--- FAIL: TestB (0.00s)\n", nil, false},
		{"no go test output", "make: *** [test] Error 1\n", nil, false},
		{"not a test name", "--- FAIL: Test$(x) (0.00s)\nFAIL\tm/b\t0.1s\n", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := parseGoTests(c.out)
			if o.named != c.named || c.named && !slices.Equal(o.failed, c.failed) {
				t.Fatalf("parseGoTests = %+v, want failed %v named %v", o, c.failed, c.named)
			}
		})
	}
	if o := parseGoTests(jsonOut); !slices.Equal(o.passed, []goTest{{"m/b", "TestOK"}}) {
		t.Fatalf("passed = %v", o.passed)
	}
}

// baseFixture is a Go module on main where b's TestB always fails and c's
// TestC fails once docs/marker exists, and a lane worktree off it.
func baseFixture(t *testing.T) (f *fixture, wt string) {
	t.Helper()
	f = newFixture(t)
	tree := map[string]string{
		"go.mod":      "module m\n\ngo 1.21\n",
		"a/a.go":      "package a\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
		"b/b.go":      "package b\n",
		"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) { t.Fatal(\"broken on main\") }\n",
		"c/c.go":      "package c\n",
		"c/c_test.go": "package c\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestC(t *testing.T) {\n" +
			"\tif _, err := os.Stat(\"../docs/marker\"); err == nil {\n\t\tt.Fatal(\"marker\")\n\t}\n}\n",
	}
	for p, body := range tree {
		if err := os.MkdirAll(filepath.Join(f.seed, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(f.seed, p), body)
	}
	must(t, f.seed, "add", ".")
	must(t, f.seed, "commit", "-qm", "module")
	must(t, f.seed, "push", "-q", "origin", "HEAD:main")
	must(t, f.repo, "fetch", "-q", "origin")
	wt = f.worktree(t, "l1")
	if err := os.MkdirAll(filepath.Join(wt, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	return f, wt
}

// rerun runs cmd as the lane's checks at its head, then reruns what failed
// on the base.
func rerun(t *testing.T, f *fixture, wt, cmd string, timeout time.Duration) (*BaseTests, string, CheckResult) {
	t.Helper()
	head := must(t, wt, "rev-parse", "HEAD")
	dir := t.TempDir()
	res, err := RunChecks(context.Background(), wt, []string{cmd}, filepath.Join(dir, CheckLog), time.Minute)
	if err != nil || res.Passed {
		t.Fatalf("checks %+v, %v", res, err)
	}
	l := &store.Lane{ID: "l1", Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	b, why := BaseRerun{Lane: l, Head: head, Result: res, Tree: filepath.Join(dir, "base"),
		Log: filepath.Join(dir, "checks-base.log"), Timeout: timeout}.Run(context.Background())
	if _, err := os.Stat(filepath.Join(dir, "base")); err == nil {
		t.Fatal("the base's worktree was left")
	}
	return b, why, res
}

// A test that fails on the base too is named as failing there, at the base
// the lane is on, and one that passes there is named as passing.
func TestBaseRerun(t *testing.T) {
	f, wt := baseFixture(t)
	base := must(t, wt, "rev-parse", "HEAD")
	commit(t, wt, "docs/x.md", "docs\n")
	b, why, _ := rerun(t, f, wt, "go test -json ./...", time.Minute)
	if b == nil || !b.PreExisting() || b.SHA != base || !slices.Equal(b.Failed, []string{"b TestB"}) {
		t.Fatalf("rerun %+v, %q", b, why)
	}
	if log, _ := os.ReadFile(b.Log); !strings.Contains(string(log), "go test -count=1 -json -run '^(TestB)$' ./b") {
		t.Fatalf("log:\n%s", log)
	}

	commit(t, wt, "docs/marker", "x\n")
	b, why, _ = rerun(t, f, wt, "go test ./... 2>&1", time.Minute)
	if b == nil || b.PreExisting() || !slices.Equal(b.Failed, []string{"b TestB"}) ||
		!slices.Equal(b.Passed, []string{"c TestC"}) {
		t.Fatalf("rerun %+v, %q", b, why)
	}
}

// The rerun applies only to a go test whose failed tests it can name, all
// outside the packages the change touches, and only when it finishes.
func TestBaseRerunFallsBack(t *testing.T) {
	f, wt := baseFixture(t)
	commit(t, wt, "docs/x.md", "docs\n")
	if b, why, _ := rerun(t, f, wt, "go test -json ./... >/dev/null; false", time.Minute); b != nil ||
		!strings.Contains(why, "could not be named") {
		t.Fatalf("unnamed: %+v, %q", b, why)
	}
	if b, why, _ := rerun(t, f, wt, "go test -json ./b", time.Nanosecond); b != nil ||
		!strings.Contains(why, "time limit") {
		t.Fatalf("timed out: %+v, %q", b, why)
	}
	if b, why, _ := rerun(t, f, wt, "echo FAIL; false", time.Minute); b != nil || why != "" {
		t.Fatalf("not go test: %+v, %q", b, why)
	}
	commit(t, wt, "b/b2.go", "package b\n")
	if b, why, _ := rerun(t, f, wt, "go test -json ./...", time.Minute); b != nil ||
		!strings.Contains(why, "TestB fails in b, which the change touches") {
		t.Fatalf("touched: %+v, %q", b, why)
	}
}
