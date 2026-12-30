package supervisor

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// submitSkill submits a report lane that starts with skill, ticks, and
// returns the lane and its submit event.
func (e *env) submitSkill(skill string) (string, *store.Event) {
	e.t.Helper()
	id, evID, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "Look into it", Repo: e.repo, Kind: lane.KindReport, Skill: skill})
	if err != nil {
		e.t.Fatal(err)
	}
	e.tick()
	ev, err := store.GetEvent(e.sv.S.DB, evID)
	if err != nil {
		e.t.Fatal(err)
	}
	return id, ev
}

// A report lane submitted with clarify loads the captain role and starts
// with factory:clarify, on its retry too. One with no skill loads the
// review role as before.
func TestReportSkillLoadsItsRole(t *testing.T) {
	t.Parallel()
	caps := skilled
	caps.SkillTool, caps.SkillNamespaced = "Skill", true
	e := newEnv(t, caps, nil)
	url, _ := skillstest.RolesRepo(t, skillstest.RolesRegistry)
	p, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "roles")
	if err != nil {
		t.Fatal(err)
	}
	const clarify = `call the Skill tool with skill "factory:clarify"`
	id, ev := e.submitSkill("clarify")
	if ev.Status != "done" || strings.HasPrefix(ev.Result, "rejected") {
		t.Fatalf("submit %s: %s", ev.Status, ev.Result)
	}
	r1 := e.launches(1)
	l := e.want(id, "running")
	if !builtWith(r1.Spec, "clarify") || builtWith(r1.Spec, "review") || !strings.Contains(r1.Spec.Prompt, clarify) ||
		l.Skills != p.Version() || l.SkillsStart != `{"report":"clarify"}` {
		t.Fatalf("lane skills %q start %q, plugin %q:\n%s", l.Skills, l.SkillsStart, r1.Spec.Skills, r1.Spec.Prompt)
	}
	e.declare(r1, worker.Declaration{Kind: worker.Fail, Note: "broke"})
	e.tick()
	e.send(CmdRetry, id, Command{})
	if r := e.launches(2); !builtWith(r.Spec, "clarify") || !strings.Contains(r.Spec.Prompt, clarify) {
		t.Fatalf("retry lost the captain role, plugin %q:\n%s", r.Spec.Skills, r.Spec.Prompt)
	}

	plain := e.submitReport("investigate")
	e.tick()
	r3 := e.launches(3)
	if l := e.want(plain, "running"); !builtWith(r3.Spec, "review") || builtWith(r3.Spec, "clarify") ||
		strings.Contains(r3.Spec.Prompt, "## Skill") || l.SkillsStart != "{}" {
		t.Fatalf("plain report: plugin %q start %q:\n%s", r3.Spec.Skills, l.SkillsStart, r3.Spec.Prompt)
	}
}

// The supervisor refuses a skill the pinned pack can't start a report with,
// naming the version, and any skill with no pin, naming pin_skills.
func TestReportSkillRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t, skilled, nil)
	_, ev := e.submitSkill("clarify")
	if !strings.HasPrefix(ev.Result, "rejected") || !strings.Contains(ev.Result, "pin_skills") {
		t.Fatalf("no pin: %s %s", ev.Status, ev.Result)
	}
	url, _ := skillstest.RolesRepo(t, skillstest.RolesRegistry)
	p, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "roles")
	if err != nil {
		t.Fatal(err)
	}
	if _, ev := e.submitSkill("nope"); !strings.HasPrefix(ev.Result, "rejected") ||
		!strings.Contains(ev.Result, "skills pack "+skills.Short(p.Version())+" can't start a report with skill nope") {
		t.Fatalf("unknown skill: %s %s", ev.Status, ev.Result)
	}
	for kind, want := range map[string]string{lane.KindDev: "only a report lane", lane.KindReport: `bad skill "Bad"`} {
		skill := map[string]string{lane.KindDev: "clarify", lane.KindReport: "Bad"}[kind]
		if _, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "t", Repo: e.repo, Kind: kind, Skill: skill}); err == nil ||
			!strings.Contains(err.Error(), want) {
			t.Fatalf("%s lane, skill %s: %v", kind, skill, err)
		}
	}
	if err := CheckReportSkill(e.sv.S.DB, e.cfg.Home, "nope"); err == nil ||
		!strings.Contains(err.Error(), "skills pack "+skills.Short(p.Version())+" can't start a report with skill nope") {
		t.Fatalf("CheckReportSkill: %v", err)
	}
}

// A harness that loads no pack can't start with a skill.
func TestReportSkillNeedsPackHarness(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	url, _ := skillstest.RolesRepo(t, skillstest.RolesRegistry)
	if _, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "roles"); err != nil {
		t.Fatal(err)
	}
	if _, ev := e.submitSkill("clarify"); !strings.HasPrefix(ev.Result, "rejected") || !strings.Contains(ev.Result, "can't load a skills pack") {
		t.Fatalf("%s %s", ev.Status, ev.Result)
	}
}

// A pack with no review role still starts a clarify report in its captain
// role: the reviewer's absence keeps only plain report lanes off the pack.
func TestReportSkillWithoutReviewRole(t *testing.T) {
	t.Parallel()
	caps := skilled
	caps.SkillTool, caps.SkillNamespaced = "Skill", true
	e := newEnv(t, caps, nil)
	url, _ := skillstest.RolesRepo(t, skillstest.NoReviewRegistry)
	p, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "roles")
	if err != nil {
		t.Fatal(err)
	}
	if p.Reviewer != skills.ReviewerAbsent {
		t.Fatalf("reviewer %q", p.Reviewer)
	}
	id, ev := e.submitSkill("clarify")
	if strings.HasPrefix(ev.Result, "rejected") {
		t.Fatalf("submit: %s", ev.Result)
	}
	r := e.launches(1)
	if l := e.want(id, "running"); !builtWith(r.Spec, "clarify") || l.Skills != p.Version() ||
		!strings.Contains(r.Spec.Prompt, `call the Skill tool with skill "factory:clarify"`) {
		t.Fatalf("lane skills %q, plugin %q:\n%s", l.Skills, r.Spec.Skills, r.Spec.Prompt)
	}
	plain := e.submitReport("investigate")
	e.tick()
	if l := e.want(plain, "running"); l.Skills != "" || e.launches(2).Spec.Skills != "" {
		t.Fatalf("plain report loaded %q", l.Skills)
	}
}

// A report whose pin is gone by its launch refuses to launch rather than
// run without its skill.
func TestReportSkillUnpinnedAtLaunch(t *testing.T) {
	t.Parallel()
	e := newEnv(t, skilled, nil)
	url, _ := skillstest.RolesRepo(t, skillstest.RolesRegistry)
	if _, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "roles"); err != nil {
		t.Fatal(err)
	}
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "Look into it", Repo: e.repo, Kind: lane.KindReport, Skill: "clarify"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.sv.drain(200); err != nil {
		t.Fatal(err)
	}
	e.want(id, "queued")
	if _, _, err := skills.Unpin(e.sv.S.DB); err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.tick()
	if l := e.want(id, "failed"); !strings.Contains(l.OutcomeReason, "starts with skill clarify") ||
		!strings.Contains(l.OutcomeReason, "pin_skills") || len(e.ad.Launches()) != 0 {
		t.Fatalf("lane %+v, %d launches", l, len(e.ad.Launches()))
	}
}
