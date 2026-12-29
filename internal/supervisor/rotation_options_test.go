package supervisor

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

func TestRotationRunningReviewUsesCurrentCap(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"lane", "repo"} {
		t.Run(scope, func(t *testing.T) {
			e := newEnv(t, hooked, nil)
			e.ad.Capability.PickModel = true
			rc := devlane.RepoConfig{NoChecks: true, Review: true, ReviewRounds: 1,
				ReviewModels: []store.ReviewModel{{Model: "a"}, {Model: "b"}}}
			e.repoChecks(rc)
			id := e.submit("task")
			e.tick()
			rv, rr := e.finish(id, e.launches(1), "change.txt")
			if scope == "lane" {
				e.send(CmdSetChecks, id, Command{ReviewRounds: 4})
			} else {
				rc.ReviewRounds = 4
				e.repoChecks(rc)
			}
			if l := e.lane(id); l.ReviewLane != rv.ID || l.VerifyStep != StepReview {
				t.Fatalf("budget update replaced the running reviewer: %+v", l)
			}
			e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges,
				Findings: []store.Finding{{Text: "must fix", Severity: worker.SevBlocking}}})
			e.tick()
			e.tick()
			l := e.want(id, "running")
			if l.ReviewCycle.Pending || len(l.ReviewCycle.History) != 1 || l.ReviewCycle.History[0].Model != "a" {
				t.Fatalf("raised cap or reviewer identity lost: %+v", l.ReviewCycle)
			}
			_, next := e.finish(id, e.launches(3), "fixed.txt")
			if next.Spec.Model != "b" {
				t.Fatalf("rotation did not continue: %+v", next.Spec)
			}
		})
	}
}

func TestRotationSubmitAndSetChecks(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	e.ad.Capability.PickModel = true
	models := []store.ReviewModel{{Model: "a"}, {Model: "b"}}
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "x", Repo: e.repo,
		NoChecks: true, Review: ReviewOn, ReviewModels: models, ReviewRounds: 7})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	l := e.lane(id)
	if len(l.ReviewCycle.Models) != 2 || l.ReviewCycle.Rounds != 7 {
		t.Fatalf("submit lost settings: %+v", l.ReviewCycle)
	}
	e.send(CmdSetChecks, id, Command{ReviewRounds: 9})
	if l = e.lane(id); l.ReviewCycle.Rounds != 9 || len(l.ReviewCycle.Models) != 2 {
		t.Fatalf("set checks lost settings: %+v", l.ReviewCycle)
	}
	for _, c := range []Command{
		{ReviewRounds: -1}, {ReviewModels: []store.ReviewModel{{Model: ""}}},
		{ReviewModels: []store.ReviewModel{{Model: "a", Harness: "agy"}}},
		{ReviewModels: []store.ReviewModel{{Model: "a", Effort: "bogus"}}},
	} {
		c.Task, c.Repo = "bad", e.repo
		if _, _, err := Submit(e.sv.S, e.clk.Now(), "", c); err == nil {
			t.Fatalf("invalid configuration accepted: %+v", c)
		}
	}

}

func TestRotationResetInheritsDefaults(t *testing.T) {
	t.Setenv("AK_REVIEW_MODELS", "environment")
	t.Setenv("AK_REVIEW_ROUNDS", "8")
	e := newEnv(t, hooked, nil)
	e.ad.Capability.PickModel = true
	rc := devlane.RepoConfig{ReviewModels: []store.ReviewModel{{Model: "repo"}}, ReviewRounds: 6}
	e.repoChecks(rc)
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo,
		ReviewModels: []store.ReviewModel{{Model: "lane"}}, ReviewRounds: 3})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.send(CmdSetChecks, id, Command{ReviewModelsSet: true})
	l := e.lane(id)
	if len(l.ReviewCycle.Models) != 0 || l.ReviewCycle.Rounds != 3 {
		t.Fatalf("models reset altered the cap: %+v", l.ReviewCycle)
	}
	e.send(CmdSetChecks, id, Command{NoChecks: true})
	if e.lane(id).ReviewCycle.Rounds != 3 {
		t.Fatal("omitted cap cleared the override")
	}
	e.send(CmdSetChecks, id, Command{ReviewRoundsSet: true})
	e.reopen()
	l = e.lane(id)
	if len(l.ReviewCycle.Models) != 0 || l.ReviewCycle.Rounds != 0 {
		t.Fatalf("reset did not survive restart: %+v", l.ReviewCycle)
	}
	rc.ReviewModels, rc.ReviewRounds = []store.ReviewModel{{Model: "new-repo"}}, 5
	e.repoChecks(rc)
	models, cap, _, err := e.sv.defaults.reviewRotation(l, rc, "stub")
	if err != nil || len(models) != 1 || models[0].Model != "new-repo" || cap != 5 {
		t.Fatalf("did not inherit later repo defaults: %+v, %d, %v", models, cap, err)
	}
	rc.ReviewModels, rc.ReviewRounds = nil, 0
	e.repoChecks(rc)
	models, cap, _, err = e.sv.defaults.reviewRotation(l, rc, "stub")
	if err != nil || len(models) != 1 || models[0].Model != "environment" || cap != 8 {
		t.Fatalf("did not inherit environment defaults: %+v, %d, %v", models, cap, err)
	}
}

func TestRotationResetReturnsToLegacy(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	e.ad.Capability.PickModel = true
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo, NoChecks: true, Review: ReviewOn,
		ReviewModels: []store.ReviewModel{{Model: "a"}, {Model: "b"}}, ReviewRounds: 3})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.send(CmdSetChecks, id, Command{ReviewModelsSet: true, ReviewRoundsSet: true})
	rv, rr := e.finish(id, e.launches(1), "change.txt")
	if rv.Severities || len(rv.ReviewCycle.Models) != 0 {
		t.Fatalf("cleared overrides still enabled rotation: %+v", rv)
	}
	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictApprove})
	e.tick()
	e.tick()
	e.want(id, "done")
}

func TestOldSupervisorRefusesRotationResets(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	if err := store.ClearMeta(e.sv.S.DB, store.RotationOverridesMeta); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Command{{ReviewModelsSet: true}, {ReviewRoundsSet: true}} {
		if _, err := Send(e.sv.S, e.clk.Now(), CmdSetChecks, "lane", c); err == nil {
			t.Fatalf("sent a reset to an older supervisor: %+v", c)
		}
	}
	if _, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo,
		ReviewModels: []store.ReviewModel{}}); err != nil {
		t.Fatalf("an empty initial list is inheritance, not a reset: %v", err)
	}
}

// The review round cap is the lane's, else the repo's, else
// AK_REVIEW_ROUNDS, else the limit of the review changes move for the
// lane's state in the graph of its pinned pack, else the graph's limit,
// else 4. Only the first three turn a rotation on.
func TestReviewRoundLimitPrecedence(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	pin := func(registry string) string {
		url, _ := skillstest.GraphRepo(t, registry)
		p, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "graph")
		if err != nil {
			t.Fatal(err)
		}
		return p.Version()
	}
	six := pin(strings.Replace(skillstest.Registry, `"limit": 4`, `"limit": 6`, 1))
	v2 := pin(strings.NewReplacer(`"version": 1`, `"version": 2`, `"limit": 4`, `"limit": 6`).Replace(skillstest.Registry))
	noCap := pin(strings.Replace(skillstest.Registry, `"limit": 4, `, ``, 1))
	moveCap := pin(strings.Replace(skillstest.Registry, `"when": "undelivered", "default": true, "loop": true}`,
		`"when": "undelivered", "default": true, "loop": true, "limit": 2}`, 1))
	for _, c := range []struct {
		name         string
		lane, repo   int
		env, pack    string
		want         int
		wantExplicit bool
	}{
		{"lane", 2, 3, "5", six, 2, true},
		{"repo", 0, 3, "5", six, 3, true},
		{"env", 0, 0, "5", six, 5, true},
		{"pack", 0, 0, "", six, 6, false},
		{"no pack", 0, 0, "", "", 4, false},
		{"pack with no cap", 0, 0, "", noCap, 4, false},
		{"unknown graph version", 0, 0, "", v2, 4, false},
		{"move limit", 0, 0, "", moveCap, 2, false},
		{"env over move limit", 0, 0, "5", moveCap, 5, true},
		{"repo over move limit", 0, 3, "", moveCap, 3, true},
		{"lane over move limit", 1, 3, "5", moveCap, 1, true},
	} {
		d := e.sv.defaults
		d.Env = map[string]string{"AK_REVIEW_ROUNDS": c.env}
		l := &store.Lane{ID: "l1", Skills: c.pack, ReviewCycle: store.ReviewCycle{Rounds: c.lane, Extra: 1}}
		got, explicit, err := d.reviewRoundLimit(l, devlane.RepoConfig{ReviewRounds: c.repo})
		if err != nil || got != c.want+1 || explicit != c.wantExplicit {
			t.Errorf("%s: reviewRoundLimit = %d, %v, %v, want %d, %v", c.name, got, explicit, err, c.want+1, c.wantExplicit)
		}
	}
}

// A lane with review models and no cap of its own stops at its pinned
// pack's cap and asks the captain.
func TestReviewRoundLimitFromPack(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	e.ad.Capability.PickModel = true
	e.ad.Capability.LoadSkills = true
	url, _ := skillstest.GraphRepo(t, strings.Replace(skillstest.Registry, `"limit": 4`, `"limit": 1`, 1))
	if _, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "graph"); err != nil {
		t.Fatal(err)
	}
	e.repoChecks(devlane.RepoConfig{NoChecks: true, Review: true, ReviewModels: []store.ReviewModel{{Model: "a"}, {Model: "b"}}})
	id := e.submit("task")
	e.tick()
	_, rr := e.finish(id, e.launches(1), "change.txt")
	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges,
		Findings: []store.Finding{{Text: "must fix", Severity: worker.SevBlocking}}})
	e.tick()
	e.tick()
	if l := e.want(id, "parked/decision"); !strings.Contains(l.OutcomeReason, "used its 1 rounds") {
		t.Fatalf("lane %+v", l)
	}
}
