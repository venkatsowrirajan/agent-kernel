package supervisor

import (
	"context"
	"log"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// A pack whose skills have other names than the built-in map starts every
// run with the skill its graph names: a dev run by its trigger, a review by
// the dev skill's default move, a dev run after review asked for changes by
// the review's changes move, a follow round by its kind's trigger (the
// review kind's when two disagree, logged once) and a PR review by its
// trigger.
func TestGraphStartSkills(t *testing.T) {
	t.Parallel()
	caps := skilled
	caps.SkillTool, caps.SkillNamespaced = "Skill", true
	var logs syncBuffer
	e := newEnv(t, caps, func(c *Config) { c.Log = log.New(&logs, "", 0) })
	registry := strings.NewReplacer(
		`"pr_review_comments", "pr_ci_failure", "pr_conflict"`, `"pr_review_comments", "pr_conflict"`,
		`{"name": "check"`, `{"name": "fix-ci", "entry": {"on": ["pr_ci_failure"]}}, {"name": "check"`,
		`{"to": "build", "on": "changes"`, `{"to": "fix-pr", "on": "changes"`,
		`"dev": {"skills": ["build", "fix-pr"]}`, `"dev": {"skills": ["build", "fix-pr", "fix-ci"]}`,
	).Replace(skillstest.Renamed)
	url, _ := skillstest.GraphRepo(t, registry)
	if _, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "graph"); err != nil {
		t.Fatal(err)
	}
	names := func(r *stub.Run, skill string) {
		t.Helper()
		if call := `call the Skill tool with skill "factory:` + skill + `"`; !strings.Contains(r.Spec.Prompt, call) {
			t.Fatalf("prompt lacks %q:\n%s", call, r.Spec.Prompt)
		}
	}
	id := e.submitReviewed("task")
	e.tick()
	r := e.launches(1)
	names(r, "build")
	_, rr := e.finish(id, r, "a.txt")
	names(rr, "check")
	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges, Note: "fix a.txt"})
	e.tick()
	e.tick()
	r = e.launches(3)
	if r.Spec.LaneID != id {
		t.Fatalf("launch 3 is lane %s's", r.Spec.LaneID)
	}
	names(r, "fix-pr")
	if l := e.lane(id); l.SkillsStart != `{"dev":"build","dev.changes":"fix-pr","dev.follow":"fix-pr","dev.follow.ci":"fix-ci","dev.follow.conflict":"fix-pr"}` {
		t.Fatalf("lane starts %s", l.SkillsStart)
	}

	retry := func(round string) *stub.Run {
		t.Helper()
		n := len(e.ad.Launches())
		e.declare(e.ad.Launches()[n-1], worker.Declaration{Kind: worker.Fail, Note: "broke"})
		e.tick()
		l := e.lane(id)
		l.FollowRound = round
		if err := store.SaveLane(e.sv.S.DB, l, e.clk.Now()); err != nil {
			t.Fatal(err)
		}
		e.send(CmdRetry, id, Command{})
		return e.launches(n + 1)
	}
	names(retry("ci"), "fix-ci")
	names(retry("review,ci"), "fix-pr")
	names(retry("review,ci"), "fix-pr")
	const note = "a follow round of kinds review,ci starts with fix-pr, the review kind's skill, though the ci kind's trigger names fix-ci"
	if n := strings.Count(logs.String(), note); n != 1 {
		t.Fatalf("logged the disagreement %d times, want once:\n%s", n, logs.String())
	}

	git(t, e.repo, "push", "-q", "origin", "HEAD:refs/pull/7/head")
	if _, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "Review it", Repo: e.repo, Kind: lane.KindReport, PR: 7}); err != nil {
		t.Fatal(err)
	}
	e.tick()
	names(e.launches(len(e.ad.Launches())), "pr-review")
}

// A pack with a graph version the kernel doesn't read records the built-in
// start map.
func TestGraphStartUnknownVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t, skilled, nil)
	url, _ := skillstest.GraphRepo(t, strings.Replace(skillstest.Registry, `"version": 1`, `"version": 2`, 1))
	if _, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "graph"); err != nil {
		t.Fatal(err)
	}
	id := e.submit("task")
	e.tick()
	e.launches(1)
	if l := e.lane(id); l.SkillsStart != `{"dev":"implement","dev.follow":"pr-fix"}` {
		t.Fatalf("lane starts %s", l.SkillsStart)
	}
}

// ReviewLoopCap is the limit on review's changes move for a lane state,
// else graph.limit: the undelivered move caps rounds before the PR, and the
// delivered one caps findings rounds on it.
func TestReviewLoopCap(t *testing.T) {
	limits := strings.NewReplacer(
		`"when": "undelivered", "default": true, "loop": true}`, `"when": "undelivered", "default": true, "loop": true, "limit": 2}`,
		`"when": "delivered", "default": true, "loop": true}`, `"when": "delivered", "default": true, "loop": true, "limit": 7}`,
	)
	// Renamed's review skill is check, so its caps come from check's moves,
	// not from a skill named review.
	for name, base := range map[string]string{"fixture": skillstest.Registry, "renamed": skillstest.Renamed} {
		registry := limits.Replace(base)
		if registry == base {
			t.Fatalf("%s: no move limits set", name)
		}
		dir := t.TempDir()
		skillstest.WritePack(t, dir, registry)
		g, ok, err := skills.ReadGraph(dir)
		if err != nil || !ok {
			t.Fatalf("%s: ReadGraph = %v, %v", name, ok, err)
		}
		if n := ReviewLoopCap(g, skills.Undelivered); n != 2 {
			t.Errorf("%s: undelivered cap %d, want 2", name, n)
		}
		if n := ReviewLoopCap(g, skills.Delivered); n != 7 {
			t.Errorf("%s: delivered cap %d, want 7", name, n)
		}
		if n := ReviewLoopCap(g, ReviewState(&store.Lane{PRURL: "https://example.invalid/pull/1"})); n != 7 {
			t.Errorf("%s: a lane with a PR has cap %d, want 7", name, n)
		}
	}
	var g skills.Graph
	dir := t.TempDir()
	skillstest.WritePack(t, dir, skillstest.Registry)
	if g, _, _ = skills.ReadGraph(dir); ReviewLoopCap(g, skills.Delivered) != 4 {
		t.Errorf("with no move limit, cap %d, want graph.limit 4", ReviewLoopCap(g, skills.Delivered))
	}
}

// A pin made before pinning checked the review move, whose dev start skill's
// done move ends, launches no review lane, and the refusal names the
// missing done move.
func TestGraphReviewSkillMissing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, skilled, nil)
	registry := strings.Replace(skillstest.Renamed,
		`"next": [{"to": "check", "default": true}, {"to": "end"}]},
    {"name": "fix-pr"`, `"next": [{"to": "end", "default": true}]},
    {"name": "fix-pr"`, 1)
	if registry == skillstest.Renamed {
		t.Fatal("build's next isn't in the fixture")
	}
	url, sha := skillstest.GraphRepo(t, registry)
	if _, err := skills.Fetch(e.cfg.Home, url, "", "graph"); err == nil {
		t.Fatal("pinning took a graph whose dev start skill ends")
	}
	// Clone and save it as an older kernel would have.
	p := skills.Pin{Repo: strings.TrimPrefix(url, "file://"), Tag: "graph", SHA: sha, Reviewer: skills.ReviewerPresent}
	if err := skills.Ensure(context.Background(), e.cfg.Home, p); err != nil {
		t.Fatal(err)
	}
	if err := skills.Save(e.sv.S.DB, p); err != nil {
		t.Fatal(err)
	}
	id := e.submitReviewed("x")
	e.tick()
	r := e.launches(1)
	e.commit(r, "a.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete})
	e.tick()
	e.tick()
	e.tick()
	l := e.want(id, "failed")
	want := "review could not finish: review lane " + id + "-r1 ended failed: review lanes run the factory-reviewer skills, but " +
		"the skill graph of the skills pack graph@" + sha[:7] + " names no review skill (registry.json graph: " +
		"the dev start skill build has no default done move to a skill"
	if !strings.HasPrefix(l.OutcomeReason, want) || len(e.ad.Launches()) != 1 {
		t.Fatalf("reason %q, %d launches, want %q", l.OutcomeReason, len(e.ad.Launches()), want)
	}
}
