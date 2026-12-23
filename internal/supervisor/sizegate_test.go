package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// commitLines commits file with n lines in r's worktree and reports complete.
func (e *env) commitLines(r *stub.Run, file string, n int) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(r.Spec.Worktree, file), []byte(strings.Repeat("x\n", n)), 0o644); err != nil {
		e.t.Fatal(err)
	}
	git(e.t, r.Spec.Worktree, "add", ".")
	git(e.t, r.Spec.Worktree, "commit", "-qm", "add "+file)
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "added " + file})
	e.tick()
}

// sizeQuestion checks that lane id parked with the diff size question.
func (e *env) sizeQuestion(id, lines string) {
	e.t.Helper()
	l := e.want(id, "parked/decision")
	qs, err := store.Decisions(e.sv.S.DB, id, true)
	if err != nil || len(qs) != 1 || qs[0].Asker != store.AskerKernel || !strings.Contains(qs[0].Question, lines+" lines") ||
		strings.Join(qs[0].Options, "|") != SizeDeliver+"|"+SizeSplit || !l.SizeGate.Pending {
		e.t.Fatalf("questions %+v, err %v, gate %+v", qs, err, l.SizeGate)
	}
	if !e.audited(id, "diff_size", lines+" changed lines") || !e.audited(id, "diff_size", "parked") {
		e.t.Fatal("parked diff size not audited")
	}
}

func TestSizeGateParksThenDeliverAnyway(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10})
	id := e.submit("x")
	e.tick()
	e.commitLines(e.launches(1), "big.txt", 11)
	e.sizeQuestion(id, "11")
	if remote := git(t, e.repo, "ls-remote", "origin", e.lane(id).Branch); remote != "" {
		t.Fatalf("pushed past the gate: %s", remote)
	}
	for _, kind := range []string{CmdResume, CmdSteer} {
		if res := e.send(kind, id, Command{Text: "go on"}); !strings.Contains(res, "answer the diff size question") {
			t.Fatalf("%s bypassed the diff size question: %s", kind, res)
		}
	}
	if res := e.send(CmdAnswer, id, Command{Answer: "ship anyway"}); !strings.Contains(res, "deliver anyway or split") {
		t.Fatalf("wrong answer accepted: %s", res)
	}
	e.send(CmdAnswer, id, Command{Answer: SizeDeliver})
	e.tick()
	l := e.want(id, "done")
	if l.SizeGate.Pending || l.SizeGate.Allowed != 11 {
		t.Fatalf("gate %+v", l.SizeGate)
	}
	if !e.audited(id, "diff_size", "captain answered deliver anyway") || !e.audited(id, "diff_size", "pass, the captain allowed up to 11") {
		t.Fatal("answer or delivery not audited")
	}
}

func TestSizeGateSplitReturnsToWorker(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10})
	id := e.submit("x")
	e.tick()
	e.commitLines(e.launches(1), "big.txt", 11)
	e.sizeQuestion(id, "11")
	e.send(CmdAnswer, id, Command{Answer: SizeSplit})
	e.tick()
	e.want(id, "running")
	if p := e.launches(2).Spec.Prompt; !strings.Contains(p, "split this change") {
		t.Fatalf("worker not told to split:\n%s", p)
	}
}

func TestSizeGateExcludedPathsDontCount(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10, DiffExclude: []string{"*.lock"}})
	id := e.submit("x")
	e.tick()
	r := e.launches(1)
	if err := os.WriteFile(filepath.Join(r.Spec.Worktree, "deps.lock"), []byte(strings.Repeat("x\n", 50)), 0o644); err != nil {
		t.Fatal(err)
	}
	e.commitLines(r, "small.txt", 3)
	e.want(id, "done")
	if !e.audited(id, "diff_size", "3 changed lines in 1 files, limit 10: pass") {
		t.Fatal("pass not audited")
	}
}

func TestSizeGateFollowRoundGrowsPastAllowance(t *testing.T) {
	t.Parallel()
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 5})
	e.send(CmdSteer, l.ID, Command{Text: "add more"})
	e.commitLines(e.launches(2), "more.txt", 6)
	// hello.txt's one line counts too: the whole PR is measured.
	e.sizeQuestion(l.ID, "7")
	e.send(CmdAnswer, l.ID, Command{Answer: SizeDeliver})
	e.tick()
	e.want(l.ID, "following")

	e.send(CmdSteer, l.ID, Command{Text: "and more"})
	r := e.launches(3)
	e.hook(r, adapter.HookBusy)
	e.commitLines(r, "more.txt", 9)
	e.sizeQuestion(l.ID, "10")
}

// An over-limit follow round whose PR ended meanwhile ends following, as any
// round does, instead of asking about its size.
func TestSizeGatePREndedWins(t *testing.T) {
	parallelForgeTest(t)
	for _, state := range []string{"CLOSED", "MERGED"} {
		t.Run(state, func(t *testing.T) {
			e, ff := newFollowEnv(t)
			l, head, _ := e.following(ff)
			e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 5})
			e.send(CmdSteer, l.ID, Command{Text: "add more"})
			st := green(l, head)
			st.State = state
			ff.set(l.PRURL, st)
			e.commitLines(e.launches(2), "more.txt", 6)
			e.tick()
			v := e.want(l.ID, "done")
			if v.FollowEnd != strings.ToLower(state) || v.SizeGate.Pending {
				t.Fatalf("lane %+v", v)
			}
			if qs, _ := store.Decisions(e.sv.S.DB, l.ID, true); len(qs) != 0 {
				t.Fatalf("open questions %+v", qs)
			}
		})
	}
}

// A PR that ends while the lane waits on the size question withdraws the
// question, and the lane no longer waits on its answer.
func TestSizeGatePREndsWhileParked(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 5})
	e.send(CmdSteer, l.ID, Command{Text: "add more"})
	e.commitLines(e.launches(2), "more.txt", 6)
	e.sizeQuestion(l.ID, "7")
	st := green(l, head)
	st.State = "CLOSED"
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	if v := e.want(l.ID, "done"); v.SizeGate.Pending || v.FollowEnd != "closed" {
		t.Fatalf("lane %+v", v)
	}
	if qs, _ := store.Decisions(e.sv.S.DB, l.ID, true); len(qs) != 0 {
		t.Fatalf("open questions %+v", qs)
	}
	if res := e.send(CmdResume, l.ID, Command{}); strings.Contains(res, "diff size") {
		t.Fatalf("resume refused: %s", res)
	}
}
