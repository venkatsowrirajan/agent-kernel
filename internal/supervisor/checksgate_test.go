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

// Cancel and discard withdraw the no-checks question, so the lane no longer
// waits on its answer.
func TestChecksGateCancelDiscard(t *testing.T) {
	parallelForgeTest(t)
	for _, kind := range []string{CmdCancel, CmdDiscard} {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t, hooked, nil)
			e.saveRepoConfig(devlane.RepoConfig{NoReview: true})
			id := e.submit("x")
			e.tick()
			e.commitLines(e.launches(1), "a.txt", 1)
			e.checksQuestion(id)
			e.send(kind, id, Command{})
			want := map[string]string{CmdCancel: "cancelled", CmdDiscard: "closed"}[kind]
			if l := e.want(id, want); l.ChecksGate.Pending || l.ChecksGate.Head != "" {
				t.Fatalf("gate left set: %+v", l.ChecksGate)
			}
			if qs, _ := store.Decisions(e.sv.S.DB, id, true); len(qs) != 0 {
				t.Fatalf("open questions %+v", qs)
			}
			if res := e.send(CmdAnswer, id, Command{Answer: ChecksWithout}); !strings.HasPrefix(res, "rejected") {
				t.Fatalf("answer after %s accepted: %s", kind, res)
			}
		})
	}
}

// A follow round with no checks parks at the gate while its PR is open, and
// its PR stays where it was.
func TestChecksGateFollowRoundParks(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	e.saveRepoConfig(devlane.RepoConfig{NoReview: true})
	e.send(CmdSteer, l.ID, Command{Text: "add more"})
	e.commitLines(e.launches(2), "more.txt", 1)
	e.want(l.ID, "parked/decision")
	v := e.lane(l.ID)
	if !v.ChecksGate.Pending || v.FollowEnd != "" || v.PRURL != l.PRURL {
		t.Fatalf("lane %+v", v)
	}
	if !e.audited(l.ID, "checks_gate", "parked") {
		t.Fatal("parked lane not audited")
	}
}

// A no-checks follow round whose PR ended meanwhile ends following, as any
// round does, instead of asking about checks.
func TestChecksGatePREndedWins(t *testing.T) {
	parallelForgeTest(t)
	for _, state := range []string{"CLOSED", "MERGED"} {
		t.Run(state, func(t *testing.T) {
			e, ff := newFollowEnv(t)
			l, head, _ := e.following(ff)
			e.saveRepoConfig(devlane.RepoConfig{NoReview: true})
			e.send(CmdSteer, l.ID, Command{Text: "add more"})
			st := green(l, head)
			st.State = state
			ff.set(l.PRURL, st)
			e.commitLines(e.launches(2), "more.txt", 1)
			e.tick()
			v := e.want(l.ID, "done")
			if v.FollowEnd != strings.ToLower(state) || v.ChecksGate.Pending {
				t.Fatalf("lane %+v", v)
			}
			if qs, _ := store.Decisions(e.sv.S.DB, l.ID, true); len(qs) != 0 {
				t.Fatalf("open questions %+v", qs)
			}
		})
	}
}
