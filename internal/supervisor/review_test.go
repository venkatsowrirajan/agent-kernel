package supervisor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

func (e *env) submitReviewed(task string) string {
	e.t.Helper()
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: task, Repo: e.repo, NoChecks: true, Review: ReviewOn})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// finish has run r commit a file and report complete, then ticks until the
// lane's review launches, and returns the review lane and its run.
func (e *env) finish(id string, r *stub.Run, file string) (*store.Lane, *stub.Run) {
	e.t.Helper()
	e.commit(r, file)
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "did " + file})
	n := len(e.ad.Launches())
	e.tick()
	l := e.want(id, "verifying")
	if l.VerifyStep != StepReview || l.ReviewLane == "" {
		e.t.Fatalf("lane %+v", l)
	}
	rv := e.lane(l.ReviewLane)
	if rv.ReviewOf != id || rv.Pack != lane.KindReview || rv.StartAt != git(e.t, r.Spec.Worktree, "rev-parse", "HEAD") {
		e.t.Fatalf("review lane %+v", rv)
	}
	if len(e.ad.Launches()) == n {
		e.tick()
	}
	return rv, e.launches(n + 1)
}

func TestReviewChangesThenApprove(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitReviewed("add a greeting")
	e.tick()
	r1 := e.launches(1)
	rv, rr := e.finish(id, r1, "a.txt")
	if rr.Spec.Worktree == r1.Spec.Worktree || git(t, rr.Spec.Worktree, "rev-parse", "HEAD") != rv.StartAt {
		t.Fatalf("reviewer worktree %s", rr.Spec.Worktree)
	}
	if p := rr.Spec.Prompt; !strings.Contains(p, "add a greeting") || !strings.Contains(p, "git diff origin/main...HEAD") ||
		!strings.Contains(p, "request_changes") || strings.Contains(p, "did a.txt") {
		t.Fatalf("review prompt:\n%s", p)
	}
	views, _ := Status(e.sv.S, e.clk.Now(), DefaultBusyStale)
	for _, v := range views {
		if v.ID == id && v.Activity != "in review by lane "+rv.ID {
			t.Fatalf("activity %q", v.Activity)
		}
	}
	if items, _, _ := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale); len(items) != 0 {
		t.Fatalf("attention %+v", items)
	}
	if res := e.send(CmdCancel, rv.ID, Command{}); !strings.Contains(res, "the kernel's review of lane "+id) {
		t.Fatalf("cancel review lane: %q", res)
	}

	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges, Note: "a.txt lacks a newline check"})
	e.tick()
	e.tick()
	l := e.lane(id)
	if l.VerifyAttempts != 1 || !strings.Contains(l.Feedback, "a.txt lacks a newline check") || l.VerifyStep != "" {
		t.Fatalf("lane %+v", l)
	}
	if c := e.want(rv.ID, "closed"); c.WorktreeState != "removed" || exists(c.Worktree) {
		t.Fatalf("review lane %+v", c)
	}
	if out := git(t, e.repo, "branch", "--list", rv.Branch); out != "" {
		t.Fatalf("review branch left: %s", out)
	}
	r2 := e.launches(3)
	if r2.Spec.LaneID != id || !strings.Contains(r2.Spec.Prompt, "a.txt lacks a newline check") {
		t.Fatalf("rerun %s prompt:\n%s", r2.Spec.LaneID, r2.Spec.Prompt)
	}
	if !e.audited(id, "verify_reject", "asked for changes") {
		t.Fatal("audit trail lacks the rejection")
	}

	rv2, rr2 := e.finish(id, r2, "b.txt")
	if rv2.ID == rv.ID {
		t.Fatalf("review lane reused: %s", rv2.ID)
	}
	e.declare(rr2, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictApprove, Note: "looks right"})
	e.tick()
	e.tick()
	l = e.want(id, "done")
	if l.PRURL == "" || l.ReviewedHead != rv2.StartAt || e.fg.creates != 1 {
		t.Fatalf("lane %+v", l)
	}
	if !e.audited(id, "review_approved", "looks right") {
		t.Fatal("audit trail lacks the approval")
	}
	e.want(rv2.ID, "closed")
}

func TestReviewChangesFailFinal(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, func(c *Config) { c.MaxVerifyRejects = 1 })
	id := e.submitReviewed("x")
	e.tick()
	for i, f := range []string{"a.txt", "b.txt"} {
		r := e.launches(1 + 2*i)
		_, rr := e.finish(id, r, f)
		e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges, Note: "still wrong " + f})
		e.tick()
		e.tick()
	}
	l := e.want(id, "failed")
	if !strings.HasPrefix(l.OutcomeReason, "failed verification: review by lane") || !strings.Contains(l.Feedback, "still wrong b.txt") {
		t.Fatalf("lane %+v", l)
	}
	items, _, _ := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale)
	if len(items) != 1 || items[0].Kind != AttnFailed || items[0].Lane.ID != id {
		t.Fatalf("attention %+v", items)
	}
}

// A reviewer that cannot finish fails the lane without a verdict; retry
// starts a new review.
func TestReviewCouldNotFinish(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitReviewed("x")
	e.tick()
	rv, rr := e.finish(id, e.launches(1), "a.txt")
	e.declare(rr, worker.Declaration{Kind: worker.Blocked, Note: "cannot fetch origin"})
	e.tick()
	e.tick()
	l := e.want(id, "failed")
	if !strings.Contains(l.OutcomeReason, "review could not finish: review lane "+rv.ID+" ended parked/blocked") ||
		!strings.Contains(l.OutcomeReason, "cannot fetch origin") || l.VerifyAttempts != 0 {
		t.Fatalf("lane %+v", l)
	}
	e.want(rv.ID, "closed")

	if res := e.send(CmdRetry, id, Command{}); !strings.Contains(res, "requeued") {
		t.Fatalf("retry: %q", res)
	}
	r2 := e.launches(3)
	e.declare(r2, worker.Declaration{Kind: worker.Complete})
	e.tick()
	if l := e.want(id, "verifying"); l.VerifyStep != StepReview || l.ReviewLane == rv.ID {
		t.Fatalf("lane %+v", l)
	}
}

// A reviewer parked because its cloud credentials didn't load says so in the
// lane's reason, apart from a reviewer that reports blocked.
func TestReviewerCredentialsNotLoaded(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitReviewed("x")
	e.tick()
	rv, rr := e.finish(id, e.launches(1), "a.txt")
	e.ad.Screen = "NO CREDENTIALS"
	for range 3 {
		e.hook(rr, adapter.HookBusy)
		e.stop(rr, "credentials")
		e.tick()
		e.clk.Add(61)
		e.tick()
	}
	e.tick()
	l := e.want(id, "failed")
	want := "review could not finish: review lane " + rv.ID + " ended parked/stale: " +
		adapter.CredentialsNotLoaded + ": credentials error on screen (idle after 2 nudges)"
	if l.OutcomeReason != want {
		t.Fatalf("reason %q", l.OutcomeReason)
	}
	if s := rr.Sent(); len(s) != 2 || s[0] != ReviewNudgeText || !strings.Contains(s[0], "wait_minutes") {
		t.Fatalf("reviewer sent %q", s)
	}
}

// Cancelling a lane in review stops its reviewer; turning review off moves on
// to delivery.
func TestReviewStopped(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitReviewed("x")
	e.tick()
	rv, rr := e.finish(id, e.launches(1), "a.txt")
	if res := e.send(CmdCancel, id, Command{}); !strings.HasPrefix(res, "cancelled") {
		t.Fatalf("cancel: %q", res)
	}
	if c := e.want(rv.ID, "closed"); exists(c.Worktree) {
		t.Fatalf("review lane %+v", c)
	}
	if exits := e.ad.Exits(); len(exits) == 0 || exits[len(exits)-1].SessionName != rr.Handle.SessionName {
		t.Fatalf("exits %+v", exits)
	}
	// A verdict arriving after the cancel changes nothing.
	if _, err := worker.Declare(e.sv.S, e.clk.Now(), rr.Spec.Token, worker.Declaration{Kind: worker.Complete,
		Verdict: worker.VerdictApprove}); err == nil {
		e.tick()
	}
	e.want(id, "cancelled")

	e.send(CmdRetry, id, Command{})
	r2 := e.launches(3)
	rv2, _ := e.finish(id, r2, "b.txt")
	res := e.send(CmdSetChecks, id, Command{Review: ReviewOff})
	if !strings.Contains(res, "no review (turned off for this lane)") || !strings.Contains(res, "the running review stopped") {
		t.Fatalf("set_checks: %q", res)
	}
	e.tick()
	if l := e.want(id, "done"); l.PRURL == "" {
		t.Fatalf("lane %+v", l)
	}
	e.want(rv2.ID, "closed")
}

// Review settings: per lane, per repo, and refused where they mean nothing.
func TestReviewSettings(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, Review: true})
	id := e.submit("x")
	e.tick()
	_, rr := e.finish(id, e.launches(1), "a.txt")
	if !strings.Contains(ChecksText(e.sv.S.DB, e.lane(id)), "review by a fresh worker (on for this repo)") {
		t.Fatalf("checks text %q", ChecksText(e.sv.S.DB, e.lane(id)))
	}
	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictApprove})
	e.tick()
	e.tick()
	e.want(id, "done")

	off, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "x", Repo: e.repo, Review: ReviewOff})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	r := e.launches(3)
	e.commit(r, "c.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete})
	e.tick()
	if l := e.want(off, "done"); l.ReviewLane != "" {
		t.Fatalf("lane %+v", l)
	}

	for _, c := range []Command{{Review: ReviewRepo}, {Review: "maybe"}, {Kind: "report", Review: ReviewOn}} {
		c.Task, c.Repo = "x", e.repo
		if _, _, err := Submit(e.sv.S, e.clk.Now(), "", c); err == nil {
			t.Errorf("submit %+v accepted", c)
		}
	}
}

// A reviewer whose harness can't run fails the lane with that cause in the
// kernel's lead, since a new reviewer would meet it again. A reviewer saying
// the same in its own note gets no such lead.
func TestReviewerHarnessFailed(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitReviewed("x")
	e.tick()
	rv, rr := e.finish(id, e.launches(1), "a.txt")
	why := "worker not logged in: Not logged in · Please run /login"
	if err := worker.Hook(e.sv.S, e.clk.Now(), rr.Spec.Token, adapter.HookFatal, "StopFailure", why); err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.tick()
	l := e.want(id, "failed")
	if want := "review could not finish: review lane " + rv.ID + " could not run: " + why; l.OutcomeReason != want {
		t.Fatalf("reason %q, want %q", l.OutcomeReason, want)
	}
	if lead, words := SplitWords(l.OutcomeReason, false); lead != "review could not finish: review lane "+rv.ID+" could not run" || words != why {
		t.Fatalf("split %q %q", lead, words)
	}

	id2 := e.submitReviewed("y")
	e.tick()
	rv2, rr2 := e.finish(id2, e.launches(3), "b.txt")
	e.declare(rr2, worker.Declaration{Kind: worker.Blocked, Note: why})
	e.tick()
	e.tick()
	l2 := e.want(id2, "failed")
	if want := "review could not finish: review lane " + rv2.ID + " ended parked/blocked: " + why; l2.OutcomeReason != want {
		t.Fatalf("reviewer's own note: %q", l2.OutcomeReason)
	}
}

// A review lane that cannot launch fails the lane it reviews.
func TestReviewLaunchRefused(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitReviewed("x")
	e.tick()
	r := e.launches(1)
	e.commit(r, "a.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete})
	e.ad.PrepareErr = errors.New("trust store locked")
	e.tick()
	e.tick()
	e.tick()
	l := e.want(id, "failed")
	if !strings.Contains(l.OutcomeReason, "review could not finish: review lane "+id+"-r1 ended failed") ||
		!strings.Contains(l.OutcomeReason, "trust store locked") || l.VerifyAttempts != 0 {
		t.Fatalf("lane %+v", l)
	}
	e.want(id+"-r1", "closed")
}

// A supervisor restarted while a review runs takes its verdict.
func TestReviewAcrossRestart(t *testing.T) {
	e := newEnv(t, hooked, nil)
	id := e.submitReviewed("x")
	e.tick()
	rv, rr := e.finish(id, e.launches(1), "a.txt")
	e.reopen()
	e.tick()
	e.want(rv.ID, "running")
	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictApprove})
	e.tick()
	e.tick()
	if l := e.want(id, "done"); l.ReviewedHead != rv.StartAt {
		t.Fatalf("lane %+v", l)
	}
	e.want(rv.ID, "closed")
}

// A review lane doesn't pin origin: it fetches, remembers and delivers
// nothing. Origin moving while it waits for a slot leaves the parent's
// delivery to go dead and be redriven, with no new worker run.
func TestReviewIgnoresMovedOrigin(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, func(c *Config) { c.MaxAttempts = 2 })
	id := e.submitReviewed("x")
	e.tick()
	r := e.launches(1)
	e.commit(r, "a.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete})
	e.sv.cfg.MaxLive = 0
	e.tick()
	e.tick()
	other := filepath.Join(e.tmp, "other.git")
	git(t, e.tmp, "init", "-q", "--bare", "-b", "main", other)
	git(t, e.repo, "remote", "set-url", "origin", other)
	e.sv.cfg.MaxLive = 2
	e.tick()
	rr := e.launches(2)
	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictApprove})
	e.tick()
	e.clk.Add(10)
	e.tick()
	dead, _ := store.ListEvents(e.sv.S.DB, "dead", id, 10)
	if len(dead) != 1 || dead[0].Type != "kernel.deliver" || !strings.HasSuffix(dead[0].LastError, "then redrive the delivery") {
		t.Fatalf("dead %+v", dead)
	}
	git(t, e.repo, "remote", "set-url", "origin", e.origin)
	if res := e.send(CmdRedrive, "", Command{Event: dead[0].ID}); !strings.Contains(res, "requeued") {
		t.Fatalf("redrive: %q", res)
	}
	e.tick()
	e.want(id, "done")
	if n := len(e.ad.Launches()); n != 2 {
		t.Fatalf("%d launches, want 2", n)
	}
}

// A kernel.reviewed with a bad payload is refused, even for a lane that is
// gone, rather than retried until dead.
func TestReviewedBadPayloadRejected(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	evID, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "kernel", Type: "kernel.reviewed",
		LaneID: "gone", DedupKey: "reviewed:gone", Payload: `{"review": 1}`})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	if ev, _ := store.GetEvent(e.sv.S.DB, evID); ev.Status != "done" || !strings.HasPrefix(ev.Result, "rejected: bad payload") {
		t.Fatalf("event %+v", ev)
	}
}

// A reviewer judges against the task as the captain has since changed it: the
// steer and the answered question follow the task, oldest first, marked as
// overriding it. A lane told nothing since gets the brief it always got.
func TestReviewSeesCaptainDirection(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	plain := e.submitReviewed("add a model table")
	e.tick()
	_, rr := e.finish(plain, e.launches(1), "a.txt")
	if p := rr.Spec.Prompt; strings.Contains(p, "later direction") ||
		!strings.Contains(p, "## Task\n\nadd a model table\n\n## The change\n") {
		t.Fatalf("review prompt with no messages:\n%s", p)
	}

	id := e.submitReviewed("add a model table")
	e.tick()
	r1 := e.launches(3)
	e.hook(r1, adapter.HookBusy)
	e.send(CmdSteer, id, Command{Text: "drop the concrete model table"})
	e.tick()
	e.declare(r1, worker.Declaration{Kind: worker.NeedsDecision, Question: "Keep a default model?", Options: []string{"yes", "no"}})
	e.tick()
	e.tick()
	e.send(CmdAnswer, id, Command{Answer: "no, read it from config"})
	r2 := e.launches(4)
	_, rr = e.finish(id, r2, "b.txt")
	p := rr.Spec.Prompt
	task := strings.Index(p, "add a model table")
	dir := strings.Index(p, "## The captain's later direction")
	steer := strings.Index(p, "> drop the concrete model table")
	q := strings.Index(p, "> | Keep a default model?")
	a := strings.Index(p, "> no, read it from config")
	change := strings.Index(p, "## The change")
	if !(task >= 0 && task < dir && dir < steer && steer < q && q < a && a < change) ||
		!strings.Contains(p, "override the task wherever they conflict") {
		t.Fatalf("review prompt:\n%s", p)
	}
}

// Every review lane runs factory-reviewer: its brief sends the reviewer to
// the factory:review skill, with no built-in rubric to fall back on.
func TestReviewRunsFactoryReviewer(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitReviewed("x")
	e.tick()
	rv, rr := e.finish(id, e.launches(1), "a.txt")
	if rv.Skills == "" || !builtWith(rr.Spec, "review") || !strings.Contains(rr.Spec.Prompt, "factory:review skill") ||
		!strings.Contains(rr.Spec.Prompt, "Don't review without it") || strings.Contains(rr.Spec.Prompt, "What to look for") {
		t.Fatalf("review lane %+v, skills %q, prompt:\n%s", rv, rr.Spec.Skills, rr.Spec.Prompt)
	}
}

// A review with no factory-reviewer to run refuses with the reason, and the
// change isn't reviewed without it.
func TestReviewNeedsReviewerPack(t *testing.T) {
	for _, c := range []struct {
		name, want string
		caps       adapter.Caps
		pin        bool
		rotation   bool
	}{
		{"no pin", "no skills pack with factory-reviewer is pinned", skilled, false, false},
		{"harness can't load", "harness stub can't load a skills pack", hooked, true, false},
		// On the rotation path the refusal is final too: a retry would be
		// refused the same way and lose the reason.
		{"rotation", "no skills pack with factory-reviewer is pinned", skilled, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			parallelForgeTest(t)
			e := newEnv(t, c.caps, nil)
			e.noReviewPack = true
			if c.pin {
				url, _ := skillstest.ReviewerRepo(t)
				if _, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "reviewer"); err != nil {
					t.Fatal(err)
				}
			}
			var id string
			if c.rotation {
				e.repoChecks(devlane.RepoConfig{NoChecks: true, Review: true, ReviewRounds: 4})
				id = e.submit("x")
			} else {
				id = e.submitReviewed("x")
			}
			e.tick()
			r := e.launches(1)
			e.commit(r, "a.txt")
			e.declare(r, worker.Declaration{Kind: worker.Complete})
			e.tick()
			e.tick()
			e.tick()
			l := e.want(id, "failed")
			want := "review could not finish: review lane " + id + "-r1 ended failed: " +
				"review lanes run the factory-reviewer skills, but " + c.want
			if !strings.HasPrefix(l.OutcomeReason, want) || len(e.ad.Launches()) != 1 {
				t.Fatalf("lane %+v, %d launches", l, len(e.ad.Launches()))
			}
			e.want(id+"-r1", "closed")
			if _, err := store.GetLane(e.sv.S.DB, id+"-r2"); err == nil {
				t.Fatal("a second review lane started after the refusal")
			}
		})
	}
}

// A review lane refuses when its pack names no review start skill, and a
// relaunch whose first run had no pack says it needs a fresh review. A lane
// from before start skills were recorded needs the plugin's review skill.
func TestReviewPackMissingReasons(t *testing.T) {
	a := &stub.Adapter{Capability: skilled}
	pack := lanePack{version: "v1@0123456789abcdef"}
	dir := t.TempDir()
	if got := reviewPackMissing(a, pack, dir, "", "", false, false); !strings.HasPrefix(got, reviewPackLead+"the skills pack v1@0123456 "+
		"has no review skill in its review role") {
		t.Errorf("no review skill: %q", got)
	}
	if got := reviewPackMissing(a, pack, dir, "check", "", false, false); got != "" {
		t.Errorf("with a start skill: %q", got)
	}
	why := "registry.json graph: the dev start skill build has no default done move to a skill, which names the skill review runs start with"
	if got := reviewPackMissing(a, pack, dir, "", why, false, false); got != reviewPackLead+"the skill graph of the skills pack "+
		"v1@0123456 names no review skill ("+why+"); pin a version whose graph does with ak skills pin TAG, then retry the review" {
		t.Errorf("a graph with no review skill: %q", got)
	}
	if err := os.MkdirAll(filepath.Join(dir, "skills", "review"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skills", "review", "SKILL.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := reviewPackMissing(a, pack, dir, "", "", true, false); got != "" {
		t.Errorf("an unrecorded lane with the review skill: %q", got)
	}
	if got := reviewPackMissing(a, pack, dir, "", "", false, false); got == "" {
		t.Errorf("a recorded lane with no review start skill launched")
	}
	if got := reviewPackMissing(a, lanePack{}, "", "", "", false, true); !strings.HasPrefix(got, reviewPackLead+
		"this review lane first ran without a skills pack and keeps none; it needs a fresh review") {
		t.Errorf("packless relaunch: %q", got)
	}
}
