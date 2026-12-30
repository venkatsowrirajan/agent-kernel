package skills

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A report skill picks the first of review, dev and captain that carries
// it, and builds that role's plugin.
func TestReportRole(t *testing.T) {
	home, p := rolesPack(t)
	dir := Dir(home, p)
	for skill, want := range map[string]string{"review": RoleReview, "implement": RoleDev, "clarify": RoleCaptain} {
		if role, err := ReportRole(dir, skill); role != want || err != nil {
			t.Errorf("%s: role %q, %v; want %s", skill, role, err, want)
		}
	}
	dst, err := ReportDir(home, p, "clarify", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(files(t, dst), " "); got != ".claude-plugin/plugin.json skills/clarify/SKILL.md" {
		t.Fatalf("clarify built %s", got)
	}
}

// A skill in two roles takes the review role, so today's report lanes keep
// their plugin.
func TestReportRoleOrder(t *testing.T) {
	home, p := rolesPack(t)
	dir := Dir(home, p)
	put(t, filepath.Join(dir, "registry.json"), `{"schema": 1,
  "skills": [{"name": "write-like-me"}, {"name": "review"}],
  "roles": {"captain": {"skills": ["write-like-me"]}, "dev": {"skills": ["write-like-me"]},
    "review": {"skills": ["review", "write-like-me"]}}}`, 0o644)
	put(t, filepath.Join(dir, "skills", "write-like-me", "SKILL.md"), skillMD("write-like-me"), 0o644)
	if role, err := ReportRole(dir, "write-like-me"); role != RoleReview || err != nil {
		t.Fatalf("role %q, %v", role, err)
	}
}

func TestReportRoleRefuses(t *testing.T) {
	home, p := rolesPack(t)
	dir := Dir(home, p)
	put(t, filepath.Join(dir, "registry.json"), `{"schema": 1,
  "skills": [{"name": "review"}, {"name": "clarify"}, {"name": "plan", "entry": {"on": ["requirements"]}},
    {"name": "hidden"}, {"name": "loose"}],
  "roles": {"review": {"skills": ["review"]}, "captain": {"skills": ["clarify", "plan", "hidden"]}}}`, 0o644)
	put(t, filepath.Join(dir, "skills", "plan", "SKILL.md"),
		"---\nname: plan\ndescription: d\ndisable-model-invocation: true\n---\n", 0o644)
	put(t, filepath.Join(dir, "skills", "hidden", "SKILL.md"),
		"---\nname: hidden\ndescription: d\ndisable-model-invocation: true\n---\n", 0o644)
	put(t, filepath.Join(dir, "skills", "loose", "SKILL.md"), skillMD("loose"), 0o644)
	// The worker is told to invoke its skill, so even a graph entry the
	// model can't invoke is refused.
	for skill, want := range map[string]string{
		"plan":   "skill plan counts as absent: " + filepath.Join(dir, "skills", "plan", "SKILL.md") + " sets disable-model-invocation",
		"nope":   "the pack has no skill nope in its review, dev, captain roles",
		"loose":  "skill loose is in no role the kernel builds (review, dev, captain)",
		"hidden": "sets disable-model-invocation",
		"Bad":    `skill name "Bad" isn't [a-z0-9-]`,
	} {
		if role, err := ReportRole(dir, skill); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: role %q, %v; want %q", skill, role, err, want)
		}
	}
	if _, err := ReportDir(home, p, "nope", t.TempDir()); err == nil || !strings.Contains(err.Error(), "skills v9@abcdef1 unavailable") {
		t.Fatalf("ReportDir: %v", err)
	}
}

// A legacy pack finds the skill in its role's plugin.
func TestReportRoleLegacy(t *testing.T) {
	home, p := legacyPack(t, Plugin, ReviewerPlugin, CaptainPlugin)
	if role, err := ReportRole(Dir(home, p), "clarify"); role != RoleCaptain || err != nil {
		t.Fatalf("role %q, %v", role, err)
	}
	home, p = legacyPack(t, Plugin)
	if role, err := ReportRole(Dir(home, p), "implement"); role != RoleDev || err != nil {
		t.Fatalf("no reviewer: role %q, %v", role, err)
	}
}

// A report lane's own skill is its start, recorded whatever the plugin
// says, and a report lane with none keeps today's starts.
func TestRecordReportSkill(t *testing.T) {
	captain := pluginDir(t, map[string]string{"clarify": doc("clarify", "")})
	l := store.Lane{Pack: lane.KindReport, PR: 7, SkillsStart: ReportStart("clarify")}
	if got := ReportSkill(&l); got != "clarify" {
		t.Fatalf("ReportSkill = %q", got)
	}
	rec, warn := Record(captain, &l, Starts)
	if rec != `{"report":"clarify"}` || len(warn) != 0 {
		t.Fatalf("Record = %s, %v", rec, warn)
	}
	l.SkillsStart = rec
	if got, err := Start(rec, StartContext(&l)); got != "clarify" || err != nil {
		t.Fatalf("Start = %q, %v", got, err)
	}
	// The lane keeps its skill even if the plugin lost it, so a retry
	// loads the same role.
	hidden := pluginDir(t, map[string]string{"plan": doc("plan", "disable-model-invocation: true\n")})
	l.SkillsStart = ReportStart("plan")
	if rec, warn := Record(hidden, &l, Starts); rec != `{"report":"plan"}` || len(warn) != 1 {
		t.Fatalf("hidden skill: Record = %s, %v", rec, warn)
	}
	for _, other := range []store.Lane{{Pack: lane.KindReport}, {Pack: lane.KindDev, SkillsStart: ReportStart("clarify")},
		{Pack: lane.KindReport, SkillsStart: "{bad"}} {
		if got := ReportSkill(&other); got != "" {
			t.Fatalf("%+v: ReportSkill = %q", other, got)
		}
	}
}
