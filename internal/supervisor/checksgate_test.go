package supervisor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// checksQuestion checks that lane id parked with the no-checks question and
// pushed nothing.
func (e *env) checksQuestion(id string) {
	e.t.Helper()
	l := e.want(id, "parked/decision")
	qs, err := store.Decisions(e.sv.S.DB, id, true)
	if err != nil || len(qs) != 1 || qs[0].Asker != store.AskerKernel || !strings.Contains(qs[0].Question, "no checks to run") ||
		strings.Join(qs[0].Options, "|") != ChecksAgain+"|"+ChecksWithout || !l.ChecksGate.Pending || l.ChecksGate.Head == "" {
		e.t.Fatalf("questions %+v, err %v, gate %+v", qs, err, l.ChecksGate)
	}
	if !e.audited(id, "checks_gate", "parked") {
		e.t.Fatal("parked lane not audited")
	}
	if remote := git(e.t, e.repo, "ls-remote", "origin", l.Branch); remote != "" {
		e.t.Fatalf("pushed past the gate: %s", remote)
	}
}

// A dev lane with no saved or detected checks parks instead of delivering.
// Delivering without checks takes the captain's answer, and turns checks off
// for the lane.
func TestChecksGateParksThenDeliverWithout(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.saveRepoConfig(devlane.RepoConfig{NoReview: true})
	id := e.submit("x")
	e.tick()
	e.commitLines(e.launches(1), "a.txt", 1)
	e.checksQuestion(id)
	for _, kind := range []string{CmdResume, CmdSteer} {
		if res := e.send(kind, id, Command{Text: "go on"}); !strings.Contains(res, "answer the no-checks question") {
			t.Fatalf("%s bypassed the no-checks question: %s", kind, res)
		}
	}
	if res := e.send(CmdAnswer, id, Command{Answer: SizeDeliver}); !strings.Contains(res, ChecksAgain+" or "+ChecksWithout) {
		t.Fatalf("wrong answer accepted: %s", res)
	}
	if res := e.send(CmdAnswer, id, Command{Answer: ChecksAgain}); !strings.Contains(res, "still has no checks") {
		t.Fatalf("verify again with no checks accepted: %s", res)
	}
	e.want(id, "parked/decision")
	e.send(CmdAnswer, id, Command{Answer: ChecksWithout})
	e.tick()
	l := e.want(id, "done")
	if l.ChecksGate.Pending || !l.NoChecks {
		t.Fatalf("lane %+v", l)
	}
	if !e.audited(id, "checks_gate", "captain answered deliver without checks") || !e.audited(id, "checks_skipped", "turned off for this lane") {
		t.Fatal("answer or delivery not audited")
	}
}

// After the captain adds checks, verify again runs them and delivers.
func TestChecksGateVerifyAgain(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.saveRepoConfig(devlane.RepoConfig{NoReview: true})
	id := e.submit("x")
	e.tick()
	e.commitLines(e.launches(1), "a.txt", 1)
	e.checksQuestion(id)
	e.send(CmdSetChecks, id, Command{Checks: []string{"true"}})
	e.want(id, "parked/decision")
	e.send(CmdAnswer, id, Command{Answer: ChecksAgain})
	e.tick()
	e.waitChecks()
	e.tick()
	l := e.want(id, "done")
	if l.ChecksGate.Pending || l.NoChecks || !e.audited(id, "checks_passed", "") {
		t.Fatalf("lane %+v", l)
	}
}

// Checks turned off for the repo still deliver without asking, for now.
func TestChecksGateOffDelivers(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.saveRepoConfig(devlane.RepoConfig{NoChecks: true, NoReview: true})
	id := e.submit("x")
	e.tick()
	e.commitLines(e.launches(1), "a.txt", 1)
	e.want(id, "done")
}

// A detected stack whose tool is not on the supervisor's PATH fails the
// lane's checks with the tool's name, instead of being skipped.
func TestChecksMissingToolFails(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(gitBin, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, hooked, nil)
	e.saveRepoConfig(devlane.RepoConfig{NoReview: true})
	id := e.submit("x")
	e.tick()
	r := e.launches(1)
	// The supervisor looks for the tool when the checks start.
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(r.Spec.Worktree, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, r.Spec.Worktree, "add", ".")
	git(t, r.Spec.Worktree, "commit", "-qm", "add go.mod")
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "added go.mod"})
	e.tick()
	e.waitChecks()
	e.tick()
	l := e.want(id, "failed")
	if !strings.HasPrefix(l.OutcomeReason, "checks could not run: check `go vet ./...` could not run: go is not on the supervisor's PATH") ||
		!strings.Contains(l.Feedback, "go.mod found but go is not on PATH") || len(e.ad.Launches()) != 1 {
		t.Fatalf("lane %+v", l)
	}
}
