package devlane

import (
	"context"
	"encoding/json"
	"maps"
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
	// What go test prints without -json. It names the failed tests, but it
	// can't show one that never ended, so the kernel doesn't take it.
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
		{"json", jsonOut, []goTest{{"m/b", "TestB/sub"}, {"m/b", "TestB"}, {"m/c", "TestC"}}, true},
		{"text", text, nil, false},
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

// events is go test -json output: each event is action, package, test and
// output, the ones after the action optional.
func events(t *testing.T, evs ...[]string) string {
	t.Helper()
	var lines []string
	for _, e := range evs {
		e = append(e, "", "", "")
		b, err := json.Marshal(testEvent{Action: e[0], Package: e[1], Test: e[2], Output: e[3]})
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}
	return strings.Join(lines, "\n")
}

// A failed test that hides something worse leaves the output unnamed, so
// it's never taken for one that fails on the base too: a test that hung, or
// exited, after it, a panic, a race, or a TestMain that went wrong after the
// tests. These shapes are what go test -json prints for each.
func TestParseGoTestsCrashes(t *testing.T) {
	failA := [][]string{{"run", "m/x", "TestA"}, {"output", "m/x", "TestA", "=== RUN   TestA\n"},
		{"output", "m/x", "TestA", "    x_test.go:3: old\n"}, {"output", "m/x", "TestA", "--- FAIL: TestA (0.00s)\n"},
		{"fail", "m/x", "TestA"}}
	pkgFail := [][]string{{"output", "m/x", "", "FAIL\n"}, {"output", "m/x", "", "FAIL\tm/x\t0.013s\n"}, {"fail", "m/x"}}
	with := func(mid ...[]string) [][]string {
		return append(append(slices.Clone(failA), mid...), pkgFail...)
	}
	for _, c := range []struct {
		name  string
		evs   [][]string
		named bool
	}{
		{"a plain failure", append(with(), []string{"output", "m/n", "", "?   \tm/n\t[no test files]\n"},
			[]string{"output", "m/o", "", "ok  \tm/o\t0.1s\n"}), true},
		{"a test log that mentions a panic", with([]string{"output", "m/x", "TestA", "    x_test.go:4: panic: no\n"}), true},
		{"TestA and TestHang", with([]string{"run", "m/x", "TestHang"},
			[]string{"output", "m/x", "TestHang", "=== RUN   TestHang\n"},
			[]string{"output", "m/x", "TestHang", "panic: test timed out after 3s\n"},
			[]string{"output", "m/x", "TestHang", "\trunning tests:\n"},
			[]string{"output", "m/x", "TestHang", "\t\tTestHang (3s)\n"}), false},
		{"a test that never ended", with([]string{"run", "m/x", "TestExit"},
			[]string{"output", "m/x", "TestExit", "=== RUN   TestExit\n"}), false},
		{"a panic", with([]string{"output", "m/x", "TestA", "panic: boom\n"}), false},
		{"a race in a test", with([]string{"output", "m/x", "TestA", "WARNING: DATA RACE\n"}), false},
		{"a package-level race", with([]string{"output", "m/x", "", "testing: race detected outside of test execution\n"}),
			false},
		{"a TestMain exit after the tests", append(slices.Clone(failA), []string{"output", "m/x", "", "FAIL\n"},
			[]string{"output", "m/x", "", "leak check failed\n"}, []string{"output", "m/x", "", "FAIL\tm/x\t0.013s\n"},
			[]string{"fail", "m/x"}), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if o := parseGoTests(events(t, c.evs...)); o.named != c.named {
				t.Fatalf("parseGoTests = %+v, want named %v", o, c.named)
			}
		})
	}
}

func TestPlainGoTest(t *testing.T) {
	for cmd, want := range map[string]bool{
		"go test ./...":                         true,
		"go test -json ./...":                   true,
		"go test -v -json ./a ./b/...":          true,
		"go test -json -short ./...":            false,
		"go test -json -race ./...":             false,
		"CGO_ENABLED=0 go test -json ./...":     false,
		"env -u X go test ./...":                false,
		"go test -json ./... | go run ./x":      false,
		"go test -json ./... 2>&1":              false,
		"go test -run TestA ./...":              false,
		"bash -c \"go test -json ./...\"":       false,
		"go vet ./...":                          false,
		"go test -json ./... >/dev/null; false": false,
	} {
		if got := plainGoTest(cmd); got != want {
			t.Errorf("plainGoTest(%q) = %v, want %v", cmd, got, want)
		}
	}
}

// baseFixture is a Go module on main where b's TestB always fails, b's
// TestExit calls os.Exit once docs/exit exists and c's TestC fails once
// docs/marker exists, plus any extra files, and a lane worktree off it.
func baseFixture(t *testing.T, extra ...map[string]string) (f *fixture, wt string) {
	t.Helper()
	f = newFixture(t)
	tree := map[string]string{
		"go.mod":      "module m\n\ngo 1.21\n",
		"a/a.go":      "package a\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
		"b/b.go":      "package b\n",
		"b/b_test.go": "package b\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n" +
			"func TestB(t *testing.T) { t.Fatal(\"broken on main\") }\n\nfunc TestExit(t *testing.T) {\n" +
			"\tif _, err := os.Stat(\"../docs/exit\"); err == nil {\n\t\tos.Exit(1)\n\t}\n}\n",
		"c/c.go": "package c\n",
		"c/c_test.go": "package c\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestC(t *testing.T) {\n" +
			"\tif _, err := os.Stat(\"../docs/marker\"); err == nil {\n\t\tt.Fatal(\"marker\")\n\t}\n}\n",
	}
	for _, x := range extra {
		maps.Copy(tree, x)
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
	return rerunCmds(t, f, wt, []string{cmd}, timeout)
}

// rerunCmds is rerun with checks cmds.
func rerunCmds(t *testing.T, f *fixture, wt string, cmds []string, timeout time.Duration) (*BaseTests, string, CheckResult) {
	t.Helper()
	dir := t.TempDir()
	res, err := RunChecks(context.Background(), wt, cmds, filepath.Join(dir, CheckLog), time.Minute)
	if err != nil || res.Passed {
		t.Fatalf("checks %+v, %v", res, err)
	}
	return rerunResult(t, f, wt, dir, cmds, res, timeout)
}

// rerunResult reruns what failed in res, checks cmds whose log is in dir,
// on the base.
func rerunResult(t *testing.T, f *fixture, wt, dir string, cmds []string, res CheckResult,
	timeout time.Duration) (*BaseTests, string, CheckResult) {
	t.Helper()
	head := must(t, wt, "rev-parse", "HEAD")
	l := &store.Lane{ID: "l1", Repo: f.repo, Worktree: wt, BaseBranch: "main"}
	b, why := BaseRerun{Lane: l, Head: head, Result: res, Cmds: cmds, Tree: filepath.Join(dir, "base"),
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
	b, why, _ = rerun(t, f, wt, "go test -json ./...", time.Minute)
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
	for _, cmd := range []string{"go test -json -short ./...", "CGO_ENABLED=0 go test -json ./...",
		"go test -json ./... >/dev/null; false"} {
		if b, why, _ := rerun(t, f, wt, cmd, time.Minute); b != nil || !strings.Contains(why, "isn't a plain go test") {
			t.Fatalf("%s: %+v, %q", cmd, b, why)
		}
	}
	if b, why, _ := rerun(t, f, wt, "go test -json ./b", time.Nanosecond); b != nil ||
		!strings.Contains(why, "time limit") {
		t.Fatalf("timed out: %+v, %q", b, why)
	}
	if b, why, _ := rerun(t, f, wt, "echo FAIL; false", time.Minute); b != nil || why != "" {
		t.Fatalf("not go test: %+v, %q", b, why)
	}
	// Deliver anyway would count the check after it as passed, though it
	// never ran.
	if b, why, _ := rerunCmds(t, f, wt, []string{"go test -json ./...", "true"}, time.Minute); b != nil ||
		!strings.Contains(why, "isn't the last check") {
		t.Fatalf("not last: %+v, %q", b, why)
	}
	// The same command twice: the first one failed, so the second never ran.
	if b, why, _ := rerunCmds(t, f, wt, []string{"go test -json ./...", "go test -json ./..."}, time.Minute); b != nil ||
		!strings.Contains(why, "isn't the last check") {
		t.Fatalf("twice: %+v, %q", b, why)
	}
	commit(t, wt, "b/b2.go", "package b\n")
	if b, why, _ := rerun(t, f, wt, "go test -json ./...", time.Minute); b != nil ||
		!strings.Contains(why, "TestB fails in b, which the change touches") {
		t.Fatalf("touched: %+v, %q", b, why)
	}
}

// A failed test that doesn't finish on the base, here one the base doesn't
// have, is named as missed, and the failures aren't pre-existing.
func TestBaseRerunMissed(t *testing.T) {
	f, wt := baseFixture(t)
	commit(t, wt, "docs/x.md", "docs\n")
	dir := t.TempDir()
	cmd := "go test -json ./..."
	log := filepath.Join(dir, CheckLog)
	write(t, log, "$ "+cmd+"\n"+strings.Join([]string{
		`{"Action":"fail","Package":"m/b","Test":"TestB"}`,
		`{"Action":"fail","Package":"m/b"}`,
		`{"Action":"fail","Package":"m/a","Test":"TestGone"}`,
		`{"Action":"fail","Package":"m/a"}`,
	}, "\n")+"\n\n[exit 1]\n")
	res := CheckResult{Command: cmd, Exit: 1, Log: log}
	b, why, _ := rerunResult(t, f, wt, dir, []string{cmd}, res, time.Minute)
	if b == nil || b.PreExisting() || !slices.Equal(b.Failed, []string{"b TestB"}) ||
		!slices.Equal(b.Missed, []string{"a TestGone"}) || len(b.Passed) != 0 {
		t.Fatalf("rerun %+v, %q", b, why)
	}
	if !strings.Contains(b.Text(), "didn't finish there: a TestGone") {
		t.Fatalf("text %q", b.Text())
	}
}

// A test that hung after a failed one leaves the failure unnamed, so it's
// never run again on the base.
func TestBaseRerunHang(t *testing.T) {
	f, wt := baseFixture(t)
	commit(t, wt, "docs/x.md", "docs\n")
	dir := t.TempDir()
	cmd := "go test -json ./..."
	log := filepath.Join(dir, CheckLog)
	write(t, log, "$ "+cmd+"\n"+events(t, []string{"run", "m/b", "TestB"}, []string{"fail", "m/b", "TestB"},
		[]string{"run", "m/b", "TestHang"}, []string{"output", "m/b", "TestHang", "panic: test timed out after 3s\n"},
		[]string{"fail", "m/b"})+"\n\n[exit 1]\n")
	b, why, _ := rerunResult(t, f, wt, dir, []string{cmd}, CheckResult{Command: cmd, Exit: 1, Log: log}, time.Minute)
	if b != nil || !strings.Contains(why, "could not be named") {
		t.Fatalf("rerun %+v, %q", b, why)
	}
}

// A failed test in the module's root package, which the change touches,
// isn't run again on the base.
func TestBaseRerunRootPackage(t *testing.T) {
	f, wt := baseFixture(t)
	commit(t, wt, "root_test.go", "package m\n\nimport \"testing\"\n\nfunc TestRoot(t *testing.T) { t.Fatal(\"new\") }\n")
	if b, why, _ := rerun(t, f, wt, "go test -json .", time.Minute); b != nil ||
		!strings.Contains(why, "TestRoot fails in ., which the change touches") {
		t.Fatalf("rerun %+v, %q", b, why)
	}
}

// A change that makes a test call os.Exit, after an older test failed in the
// same package, isn't taken for a failure on the base. Without -json the
// output names only the old failure, so the kernel doesn't take text output.
func TestBaseRerunExitInText(t *testing.T) {
	f, wt := baseFixture(t)
	commit(t, wt, "docs/exit", "x\n")
	b, why, res := rerun(t, f, wt, "go test ./...", time.Minute)
	if b != nil || !strings.Contains(why, "could not be named") {
		t.Fatalf("text: %+v, %q", b, why)
	}
	if log, _ := os.ReadFile(res.Log); !strings.Contains(string(log), "--- FAIL: TestB") {
		t.Fatalf("log:\n%s", log)
	}
	if b, why, _ := rerun(t, f, wt, "go test -json ./...", time.Minute); b != nil ||
		!strings.Contains(why, "could not be named") {
		t.Fatalf("json: %+v, %q", b, why)
	}
}

// A lane that breaks one subtest isn't excused by another subtest of the same
// test that already fails on the base.
func TestBaseRerunSubtests(t *testing.T) {
	f, wt := baseFixture(t, map[string]string{
		"d/d.go": "package d\n",
		"d/d_test.go": "package d\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestTable(t *testing.T) {\n" +
			"\tt.Run(\"old\", func(t *testing.T) { t.Fatal(\"broken on main\") })\n" +
			"\tt.Run(\"new\", func(t *testing.T) {\n" +
			"\t\tif _, err := os.Stat(\"../docs/table\"); err == nil {\n\t\t\tt.Fatal(\"new\")\n\t\t}\n\t})\n}\n",
	})
	commit(t, wt, "docs/table", "x\n")
	b, why, _ := rerun(t, f, wt, "go test -json ./d", time.Minute)
	if b == nil || b.PreExisting() || !slices.Contains(b.Passed, "d TestTable/new") ||
		!slices.Contains(b.Failed, "d TestTable/old") {
		t.Fatalf("rerun %+v, %q", b, why)
	}
	if log, _ := os.ReadFile(b.Log); !strings.Contains(string(log), "-run '^(TestTable)$' ./d") {
		t.Fatalf("log:\n%s", log)
	}
}
