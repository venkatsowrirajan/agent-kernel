package devlane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/goenv"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// When a lane's go test check fails only in packages its change doesn't
// touch, the kernel runs those tests again on the lane's base. Tests that
// fail there too are the base's, not the worker's to fix.

// DefaultBaseRerunTimeout caps a rerun of failed tests on a lane's base.
const DefaultBaseRerunTimeout = 10 * time.Minute

// BaseTests is how a lane's failed Go tests went when the kernel ran them
// again on the lane's base at SHA. Each test is "<package> <Test>", the
// package relative to its module. Missed are the ones that didn't finish
// there, as when their package didn't build.
type BaseTests struct {
	SHA    string   `json:"sha"`
	Failed []string `json:"failed,omitempty"`
	Passed []string `json:"passed,omitempty"`
	Missed []string `json:"missed,omitempty"`
	Log    string   `json:"log,omitempty"`
}

// BaseCheckLog is the file in a run dir that holds the output of the
// rerun on the lane's base.
const BaseCheckLog = "checks-base.log"

// Text says in a few words how the tests went on the base.
func (b *BaseTests) Text() string {
	var parts []string
	if len(b.Failed) > 0 {
		parts = append(parts, "failed there too: "+strings.Join(b.Failed, ", "))
	}
	if len(b.Passed) > 0 {
		parts = append(parts, "passed there: "+strings.Join(b.Passed, ", "))
	}
	if len(b.Missed) > 0 {
		parts = append(parts, "didn't finish there: "+strings.Join(b.Missed, ", "))
	}
	return strings.Join(parts, "; ")
}

// PreExisting reports whether every failed test fails on the base too.
func (b *BaseTests) PreExisting() bool {
	return b != nil && len(b.Failed) > 0 && len(b.Passed) == 0 && len(b.Missed) == 0
}

// goTest is a top-level test by its package's import path.
type goTest struct{ pkg, name string }

// goTestOut is what go test output says: the top-level tests that failed and
// passed, and whether every failed package names a failed test.
type goTestOut struct {
	failed, passed []goTest
	named          bool
}

// testEvent is a go test -json event.
type testEvent struct{ Action, Package, Test, Output string }

var (
	textFail   = regexp.MustCompile(`^--- FAIL: (\S+)`)
	textPkgBad = regexp.MustCompile(`^FAIL\t(\S+)`)
	testName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	importPath = regexp.MustCompile(`^[A-Za-z0-9._~/-]+$`)
	// crashed starts a line go test prints when a test binary panicked, timed
	// out or found a race. A test's own log lines are indented, so they don't
	// match.
	crashed = regexp.MustCompile(`^(panic: |WARNING: DATA RACE|testing: race detected|\s*running tests:\s*$)`)
	// pkgLine is a line go test prints for a package itself, outside any
	// test. Any other such line, as from a TestMain that prints before it
	// exits, says something besides the failed tests went wrong.
	pkgLine = regexp.MustCompile(`^(|FAIL|PASS|(FAIL|ok|\?) *\t.*|coverage: .*|testing: warning: no tests to run)$`)
)

// parseGoTests reads go test output: -json events when it has any, else the
// text go test prints, which scripts like testskips pass through. In text, a
// top-level "--- FAIL: Test" line belongs to the next "FAIL\t<package>"
// line. Names that can't be a test or a package leave the output unnamed, and
// so do signs that the failed tests aren't the whole story: a panic, a
// timeout or a race report, a test that started and never ended (it hung,
// or called os.Exit), or a package line go test doesn't print itself. Only
// the first three show in text.
func parseGoTests(out string) goTestOut {
	var o goTestOut
	pkgFailed := map[string]bool{}
	unended := map[goTest]bool{}
	odd := false
	add := func(list *[]goTest, pkg, test string) {
		test, _, _ = strings.Cut(test, "/")
		t := goTest{pkg, test}
		if !slices.Contains(*list, t) {
			*list = append(*list, t)
		}
	}
	var events bool
	var pending, texts []string
	for _, line := range strings.Split(out, "\n") {
		var e testEvent
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &e) == nil && e.Action != "" {
			events = true
			t := goTest{e.Package, e.Test}
			switch {
			case e.Action == "run":
				unended[t] = true
			case e.Action == "pass" || e.Action == "fail" || e.Action == "skip":
				delete(unended, t)
			case e.Action == "output":
				line := strings.TrimSuffix(e.Output, "\n")
				odd = odd || crashed.MatchString(line) || e.Test == "" && !pkgLine.MatchString(line)
			}
			switch {
			case e.Action == "fail" && e.Test == "":
				pkgFailed[e.Package] = true
			case e.Action == "fail":
				add(&o.failed, e.Package, e.Test)
			case e.Action == "pass" && e.Test != "" && !strings.Contains(e.Test, "/"):
				add(&o.passed, e.Package, e.Test)
			}
			continue
		}
		texts = append(texts, line)
	}
	if !events {
		for _, line := range texts {
			odd = odd || crashed.MatchString(line)
			if m := textFail.FindStringSubmatch(line); m != nil {
				pending = append(pending, m[1])
			} else if m := textPkgBad.FindStringSubmatch(line); m != nil {
				pkgFailed[m[1]] = true
				for _, t := range pending {
					add(&o.failed, m[1], t)
				}
				pending = nil
			}
		}
	}
	o.named = len(o.failed) > 0 && len(pending) == 0 && !odd && len(unended) == 0
	for p := range pkgFailed {
		o.named = o.named && slices.ContainsFunc(o.failed, func(t goTest) bool { return t.pkg == p })
	}
	for _, t := range o.failed {
		o.named = o.named && testName.MatchString(t.name) && importPath.MatchString(t.pkg) &&
			!strings.HasPrefix(t.pkg, "-")
	}
	return o
}

// commandOutput is what command cmd wrote to the checks log at path: the
// log after the last line that starts it.
func commandOutput(path, cmd string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := string(b)
	start := "$ " + cmd + "\n"
	i := strings.LastIndex(s, start)
	if i < 0 {
		return "", fmt.Errorf("the log has no output of %s", cmd)
	}
	return s[i+len(start):], nil
}

// modulePath is the module path go.mod at dir names, or "".
func modulePath(dir string) string {
	for _, line := range strings.Split(readSmall(filepath.Join(dir, "go.mod"), 1<<20), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module"); ok && rest != "" &&
			(rest[0] == ' ' || rest[0] == '\t') {
			return strings.Trim(strings.TrimSpace(rest), `"`)
		}
	}
	return ""
}

// relPkg is import path pkg relative to module mod, as a ./dir, or "" when
// it isn't in mod.
func relPkg(mod, pkg string) string {
	if pkg == mod {
		return "."
	}
	if rest, ok := strings.CutPrefix(pkg, mod+"/"); ok {
		return "./" + rest
	}
	return ""
}

// goPattern is a package pattern on a plain go test command line.
var goPattern = regexp.MustCompile(`^[A-Za-z0-9._~/-]+$`)

// plainGoTest reports whether cmd is go test with only -json or -v and
// package patterns: no other flag, no env prefix, nothing for the shell to
// do. The rerun on the base runs the tests with none of those, so any of
// them could make the two runs differ.
func plainGoTest(cmd string) bool {
	f := strings.Fields(cmd)
	if len(f) < 2 || f[0] != "go" || f[1] != "test" {
		return false
	}
	for _, a := range f[2:] {
		if a != "-json" && a != "-v" && (strings.HasPrefix(a, "-") || !goPattern.MatchString(a)) {
			return false
		}
	}
	return true
}

// testLabel is t as the kernel names it: its package relative to module
// mod, then the test.
func testLabel(mod string, t goTest) string {
	return strings.TrimPrefix(relPkg(mod, t.pkg), "./") + " " + t.name
}

// BaseRerun is a rerun of a lane's failed Go tests on its base.
type BaseRerun struct {
	Lane    *store.Lane
	Head    string        // the commit the checks failed on
	Result  CheckResult   // the failed checks
	Cmds    []string      // the commands the checks ran, in order
	Tree    string        // where the base's worktree goes; removed after
	Log     string        // the rerun's own log
	Timeout time.Duration // the rerun's cap
	Go      goenv.Settings
}

// Run reruns the failed tests on the base, when the failed check is a
// plain go test (see plainGoTest) whose failed tests it can name and none is
// in a package the lane's change touches. It must be the last of the checks'
// commands, and the only one with its text: the checks stop at the first
// failure, so a result on the base can't speak for commands after it, which
// never ran. It returns nil and why not when it ran no rerun, or the rerun
// didn't finish, as when it hit its time limit.
func (r BaseRerun) Run(ctx context.Context) (*BaseTests, string) {
	res := r.Result
	if res.Passed || !strings.Contains(res.Command, "go test") || res.TimedOut || res.ProcCap > 0 || res.Missing != "" {
		return nil, ""
	}
	if !plainGoTest(res.Command) {
		return nil, "it isn't a plain go test command, with only -json or -v and packages"
	}
	if i := slices.Index(r.Cmds, res.Command); i < 0 || i != len(r.Cmds)-1 {
		return nil, "it isn't the last check, and the checks after it didn't run"
	}
	out, err := commandOutput(res.Log, res.Command)
	if err != nil {
		return nil, err.Error()
	}
	o := parseGoTests(out)
	if !o.named {
		return nil, "the failed tests could not be named from the output"
	}
	l := r.Lane
	mod := modulePath(l.Worktree)
	if mod == "" {
		return nil, "the worktree has no go.mod at its top"
	}
	base, err := gitCtx(ctx, l.Worktree, "merge-base", ResolveBase(l.BaseBranch).Ref, r.Head)
	if err != nil {
		return nil, "finding the base commit: " + err.Error()
	}
	touched, err := TouchedGoPackages(ctx, l.Repo, l.Worktree, base, r.Head)
	switch {
	case err != nil:
		return nil, "listing the packages the change touches: " + err.Error()
	case !touched.OneModule:
		return nil, "the change touches more than one module"
	case touched.AllPkgs:
		return nil, "the change touches go.mod, go.sum or go.work"
	}
	var pkgs, names []string
	for _, t := range o.failed {
		rel := relPkg(mod, t.pkg)
		switch {
		case rel == "":
			return nil, fmt.Sprintf("%s is not in module %s", t.pkg, mod)
		case slices.ContainsFunc(touched.Pkgs, func(p string) bool { return path.Clean(p) == path.Clean(rel) }):
			return nil, fmt.Sprintf("%s fails in %s, which the change touches", t.name, strings.TrimPrefix(rel, "./"))
		}
		if !slices.Contains(pkgs, rel) {
			pkgs = append(pkgs, rel)
		}
		if !slices.Contains(names, t.name) {
			names = append(names, t.name)
		}
	}
	defer RemoveMergedTree(l.Repo, r.Tree)
	RemoveMergedTree(l.Repo, r.Tree)
	if err := addWorktree(ctx, l.Repo, r.Tree, base, nil, "--force", "--detach", r.Tree, base); err != nil {
		return nil, "checking out the base: " + err.Error()
	}
	cmd := fmt.Sprintf("go test -count=1 -json -run '^(%s)$' %s", strings.Join(names, "|"), strings.Join(pkgs, " "))
	note := fmt.Sprintf("[the failed tests of %s, run again on the lane's base %s at %s]\n\n", r.Head, l.BaseBranch, base)
	rr, err := runChecks(ctx, r.Tree, []string{cmd}, note, r.Log, r.Timeout, r.Go)
	switch {
	case rr.TimedOut || errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return nil, fmt.Sprintf("the rerun on the base hit its time limit of %s", r.Timeout)
	case err != nil:
		return nil, "running them on the base: " + err.Error()
	case rr.ProcCap > 0 || rr.Missing != "":
		return nil, "the rerun on the base could not finish: " + rr.Summary()
	}
	bout, err := commandOutput(r.Log, cmd)
	if err != nil {
		return nil, err.Error()
	}
	on := parseGoTests(bout)
	b := &BaseTests{SHA: base, Log: r.Log}
	for _, t := range o.failed {
		switch {
		case slices.Contains(on.failed, t):
			b.Failed = append(b.Failed, testLabel(mod, t))
		case slices.Contains(on.passed, t):
			b.Passed = append(b.Passed, testLabel(mod, t))
		default:
			b.Missed = append(b.Missed, testLabel(mod, t))
		}
	}
	return b, ""
}
