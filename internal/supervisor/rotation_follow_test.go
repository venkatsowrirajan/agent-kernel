package supervisor

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

func TestRotationFollowNoChangeResetsBudget(t *testing.T) {
	t.Parallel()
	e, ff := newFollowEnv(t)
	l, delivered, _ := e.following(ff)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, Review: true, ReviewRounds: 2})
	e.send(CmdSteer, l.ID, Command{Text: "make a follow-up"})
	_, rr := e.finish(l.ID, e.launches(2), "follow.txt")
	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges,
		Findings: []store.Finding{{Text: "blocking change", Severity: worker.SevBlocking}}})
	e.tick()
	e.tick()
	r := e.launches(4)
	l = e.lane(l.ID)
	l.ReviewCycle.Extra = 3
	if err := store.SaveLane(e.sv.S.DB, l, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	before := l.ReviewCycle
	git(t, r.Spec.Worktree, "reset", "--hard", delivered)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "discarded the follow-up"})
	e.tick()
	l = e.want(l.ID, "following")
	if l.ReviewCycle.Since != len(before.History) || l.ReviewCycle.Extra != 0 || l.ReviewCycle.Retry {
		t.Fatalf("no-change round retained its budget: %+v", l.ReviewCycle)
	}
	if len(l.ReviewCycle.History) != len(before.History) || l.ReviewCycle.Next != before.Next ||
		l.ReviewCycle.Started != before.Started {
		t.Fatalf("no-change round lost review history or rotation: before %+v, after %+v", before, l.ReviewCycle)
	}
	e.send(CmdSteer, l.ID, Command{Text: "try another follow-up"})
	_, rr = e.finish(l.ID, e.launches(5), "next.txt")
	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges,
		Findings: []store.Finding{{Text: "next blocking change", Severity: worker.SevBlocking}}})
	e.tick()
	e.tick()
	l = e.want(l.ID, "running")
	if l.ReviewCycle.Pending {
		t.Fatal("a spent round from the previous follow-up exhausted the new budget")
	}
}

func TestRotationFollowPushReviewsFullDiffAndDelta(t *testing.T) {
	t.Parallel()
	e, ff := newFollowEnv(t)
	l, oldHead, _ := e.following(ff)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, Review: true, ReviewRounds: 1})
	// A steer on the open PR is another delivery, not a bypass of review.
	e.send(CmdSteer, l.ID, Command{Text: "add a follow-up"})
	r := e.launches(2)
	l = e.lane(l.ID)
	l.ReviewCycle.History = []store.ReviewRound{{Lane: l.ID + "-r1", Model: "old", Head: oldHead, Verdict: "approve"}}
	l.ReviewCycle.Started, l.ReviewCycle.Since = 1, 1
	if err := store.SaveLane(e.sv.S.DB, l, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	rv, rr := e.finish(l.ID, r, "follow.txt")
	if !strings.Contains(rr.Spec.Prompt, "git diff origin/main...HEAD") ||
		!strings.Contains(rr.Spec.Prompt, "git log "+oldHead+"..HEAD") ||
		!strings.Contains(rr.Spec.Prompt, "full PR diff") {
		t.Fatalf("follow review lacks full diff/delta:\n%s", rr.Spec.Prompt)
	}
	if remote := git(t, e.repo, "ls-remote", "origin", l.Branch); !strings.Contains(remote, oldHead) {
		t.Fatalf("follow-up pushed before review: %s", remote)
	}
	ff.set(l.PRURL, green(l, rv.StartAt))
	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictApprove})
	e.tick()
	e.tick()
	l = e.want(l.ID, "following")
	if len(l.ReviewCycle.History) != 2 || l.ReviewCycle.Since != 2 {
		t.Fatalf("follow budget not reset: %+v", l.ReviewCycle)
	}
	e.send(CmdSteer, l.ID, Command{Text: "nothing else is needed"})
	r = e.launches(4)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "already done"})
	e.tick()
	e.want(l.ID, "following")
	if len(e.ad.Launches()) != 4 {
		t.Fatal("no-change follow round started a review")
	}
}
