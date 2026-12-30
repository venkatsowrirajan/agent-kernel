package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// goModule puts a Go module on origin's main whose b.TestB always fails and
// whose c.TestC fails once docs/marker exists, with checks that run its
// tests, and returns main's commit.
func (e *env) goModule() string {
	e.t.Helper()
	tree := map[string]string{
		"go.mod":      "module m\n\ngo 1.21\n",
		"b/b.go":      "package b\n",
		"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) { t.Fatal(\"broken on main\") }\n",
		"c/c.go":      "package c\n",
		"c/c_test.go": "package c\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestC(t *testing.T) {\n" +
			"\tif _, err := os.Stat(\"../docs/marker\"); err == nil {\n\t\tt.Fatal(\"marker\")\n\t}\n}\n",
		"docs/README": "docs\n",
	}
	for p, body := range tree {
		if err := os.MkdirAll(filepath.Join(e.repo, filepath.Dir(p)), 0o755); err != nil {
			e.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.repo, p), []byte(body), 0o644); err != nil {
			e.t.Fatal(err)
		}
	}
	git(e.t, e.repo, "add", ".")
	git(e.t, e.repo, "commit", "-qm", "module")
	git(e.t, e.repo, "push", "-q", "origin", "HEAD:main")
	e.repoChecks(devlane.RepoConfig{Checks: []string{"go test -json ./..."}})
	return git(e.t, e.repo, "rev-parse", "HEAD")
}

// checkedWith has the worker of run r commit file and complete, and runs the
// lane's checks.
func (e *env) checkedWith(r *stub.Run, file string) {
	e.t.Helper()
	e.commit(r, file)
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "added " + file})
	e.tick()
	e.waitChecks()
	e.tick()
}

// baseRedQuestion checks that lane id parked with the question about checks
// failing on base at sha too, having spent no fix round.
func (e *env) baseRedQuestion(id, sha string) *store.Lane {
	e.t.Helper()
	l := e.want(id, "parked/decision")
	qs, err := store.Decisions(e.sv.S.DB, id, true)
	if err != nil || len(qs) != 1 || qs[0].Asker != store.AskerKernel ||
		!strings.HasPrefix(qs[0].Question, "checks fail on base too: b TestB.") ||
		strings.Join(qs[0].Options, "|") != BaseRedDeliver+"|"+BaseRedRetry {
		e.t.Fatalf("questions %+v, err %v", qs, err)
	}
	if g := l.ChecksGate; !g.Pending || g.Base != sha || strings.Join(g.Tests, ",") != "b TestB" || l.VerifyAttempts != 0 ||
		l.Feedback != "" || l.FirstCheck != "fail" {
		e.t.Fatalf("lane %+v", l)
	}
	if !e.audited(id, "checks_gate", "failed-pre-existing: b TestB fail on base "+sha[:7]+" too") {
		e.t.Fatal("parked lane not audited")
	}
	if remote := git(e.t, e.repo, "ls-remote", "origin", l.Branch); remote != "" {
		e.t.Fatalf("pushed past the gate: %s", remote)
	}
	return l
}

// A check that fails only in a test that fails on the lane's base too parks
// the lane with a question instead of sending the worker to fix it.
// Delivering anyway delivers the head without running the checks again.
func TestChecksFailOnBaseDeliverAnyway(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	sha := e.goModule()
	id := e.submit("x")
	e.tick()
	e.checkedWith(e.launches(1), "docs/x.md")
	l := e.baseRedQuestion(id, sha)
	e.launches(1)
	log, err := os.ReadFile(filepath.Join(RunDir(e.cfg.Home, id, 1), devlane.CheckLog))
	if err != nil || !strings.Contains(string(log), "failed there too: b TestB") {
		t.Fatalf("checks log %s, %v", log, err)
	}
	if _, err := os.Stat(filepath.Join(e.cfg.Home, "runs", id, "base")); err == nil {
		t.Fatal("the base's worktree was left")
	}
	for _, kind := range []string{CmdResume, CmdSteer} {
		if res := e.send(kind, id, Command{Text: "go on"}); !strings.Contains(res, "checks that fail on the base too") {
			t.Fatalf("%s bypassed the question: %s", kind, res)
		}
	}
	if res := e.send(CmdAnswer, id, Command{Answer: ChecksWithout}); !strings.Contains(res, BaseRedDeliver+" or "+BaseRedRetry) {
		t.Fatalf("wrong answer accepted: %s", res)
	}
	e.send(CmdAnswer, id, Command{Answer: BaseRedDeliver})
	e.tick()
	l = e.want(id, "done")
	if l.ChecksGate.Pending || l.PRURL == "" || l.VerifyAttempts != 0 ||
		!e.audited(id, "checks_gate", "captain answered deliver anyway") {
		t.Fatalf("lane %+v", l)
	}
}

// Retrying runs the checks again, and they park the lane again.
func TestChecksFailOnBaseRetry(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	sha := e.goModule()
	id := e.submit("x")
	e.tick()
	e.checkedWith(e.launches(1), "docs/x.md")
	e.baseRedQuestion(id, sha)
	e.send(CmdAnswer, id, Command{Answer: BaseRedRetry})
	if l := e.want(id, "verifying"); l.VerifyStep != StepChecks || l.ChecksGate.Pending {
		t.Fatalf("lane %+v", l)
	}
	e.waitChecks()
	e.tick()
	e.baseRedQuestion(id, sha)
	e.launches(1)
}

// A failed test that passes on the base goes to the worker, named as one
// that passes there. So do failures in a package the change touches, and
// any when the rerun on the base runs out of time.
func TestChecksFailNotOnBase(t *testing.T) {
	for _, c := range []struct {
		name, file string
		timeout    time.Duration
		checks     []string // the checks, when not just go test -json ./...
		feedback   string   // in the worker's feedback, "" for none about the base
	}{
		{"passes on base", "docs/marker", 0, nil, "These failed tests pass on the lane's base at %s, so look in your change first: c TestC"},
		{"touched package", "b/x.txt", 0, nil, ""},
		{"rerun timed out", "docs/x.md", time.Nanosecond, nil, ""},
		// The check after it never ran, so delivering anyway would skip it.
		{"not the last check", "docs/x.md", 0, []string{"go test -json ./...", "true"}, ""},
		// The rerun would drop the flag or the env, so it could differ.
		{"a flag", "docs/x.md", 0, []string{"go test -json -short ./..."}, ""},
		{"an env prefix", "docs/x.md", 0, []string{"GOFLAGS=-count=1 go test -json ./..."}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			parallelForgeTest(t)
			e := newEnv(t, hooked, func(cfg *Config) { cfg.BaseRerunTimeout = c.timeout })
			sha := e.goModule()
			check := "go test -json ./..."
			if c.checks != nil {
				e.repoChecks(devlane.RepoConfig{Checks: c.checks})
				check = c.checks[0]
			}
			id := e.submit("x")
			e.tick()
			e.checkedWith(e.launches(1), c.file)
			l := e.want(id, "running")
			if l.VerifyAttempts != 1 || l.ChecksGate.Pending || !strings.Contains(l.Feedback, "`"+check+"` failed") {
				t.Fatalf("lane %+v", l)
			}
			want := strings.ReplaceAll(c.feedback, "%s", sha[:7])
			if c.feedback == "" && strings.Contains(l.Feedback, "base") || !strings.Contains(l.Feedback, want) {
				t.Fatalf("feedback %s", l.Feedback)
			}
			e.launches(2)
		})
	}
}
