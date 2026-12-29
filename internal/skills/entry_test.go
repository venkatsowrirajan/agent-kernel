package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// pluginDir writes a plugin dir with the given SKILL.md files, by skill dir.
func pluginDir(t *testing.T, docs map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "factory-reviewer")
	for skill, doc := range docs {
		p := filepath.Join(dir, "skills", skill, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func doc(name, extra string) string {
	return "---\nname: " + name + "\ndescription: d\n" + extra + "---\nBody.\n"
}

// Each lane context maps to its skill, named only when the plugin has it.
func TestRecordAndStart(t *testing.T) {
	worker := pluginDir(t, map[string]string{"implement": doc("implement", ""), "pr-fix": doc("pr-fix", "")})
	reviewer := pluginDir(t, map[string]string{"review": doc("review", ""), "review-pr": doc("review-pr", ""),
		"review-core": doc("review-core", "disable-model-invocation: true\n")})
	onlyReview := pluginDir(t, map[string]string{"review": doc("review", "")})
	// record is the full JSON a lane stores in lanes.skills_start, so it
	// pins the role keys.
	for _, c := range []struct {
		name         string
		dir          string
		l            store.Lane
		want, record string
		warn         string
	}{
		{"dev", worker, store.Lane{Pack: lane.KindDev}, "implement", `{"dev":"implement","dev.follow":"pr-fix"}`, ""},
		{"follow", worker, store.Lane{Pack: lane.KindDev, FollowRound: "r"}, "pr-fix", `{"dev":"implement","dev.follow":"pr-fix"}`, ""},
		{"review", reviewer, store.Lane{Pack: lane.KindReview}, "review", `{"review":"review"}`, ""},
		{"pr report", reviewer, store.Lane{Pack: lane.KindReport, PR: 7}, "review-pr", `{"report.pr":"review-pr"}`, ""},
		{"plain report", reviewer, store.Lane{Pack: lane.KindReport}, "", `{}`, ""},
		{"judge", reviewer, store.Lane{Pack: lane.KindJudge}, "", `{}`, ""},
		{"pr report, no review-pr", onlyReview, store.Lane{Pack: lane.KindReport, PR: 7}, "", `{}`, ""},
		{"follow, no pr-fix", pluginDir(t, map[string]string{"implement": doc("implement", "")}),
			store.Lane{Pack: lane.KindDev, FollowRound: "r"}, "", `{"dev":"implement"}`, ""},
		{"wrong name in dir", pluginDir(t, map[string]string{"review": doc("other", "")}), store.Lane{Pack: lane.KindReview},
			"", `{}`, `names skill "other"`},
		{"not model invocable", pluginDir(t, map[string]string{"review": doc("review", "disable-model-invocation: true\n")}),
			store.Lane{Pack: lane.KindReview}, "", `{}`, "sets disable-model-invocation"},
	} {
		rec, warnings := Record(c.dir, &c.l, Starts)
		if rec != c.record || c.warn == "" && len(warnings) > 0 ||
			c.warn != "" && (len(warnings) != 1 || !strings.Contains(warnings[0], c.warn)) {
			t.Errorf("%s: record %s, warnings %q, want %s and %q", c.name, rec, warnings, c.record, c.warn)
		}
		if got, note, err := Start(rec, &c.l); err != nil || note != "" || got != c.want {
			t.Errorf("%s: %q (record %s), want %q", c.name, got, rec, c.want)
		}
	}
	dev := &store.Lane{Pack: lane.KindDev}
	if got, _, err := Start("", dev); got != "" || err != nil {
		t.Errorf("a lane with no record: %q %v", got, err)
	}
	if got, _, err := Start("{not json", dev); got != "" || err == nil {
		t.Errorf("an unparsable record: %q %v", got, err)
	}
}

// A skill Record can't read is absent with a warning, never a refusal.
func TestRecordUnreadableSkill(t *testing.T) {
	// This calls Record directly. In a launch, pack validation refuses the
	// broken pr-fix frontmatter before Record runs. Only the ENOTDIR case
	// below can reach Record that way.
	dir := pluginDir(t, map[string]string{"pr-fix": "---\nname: [pr-fix\n---\n"})
	if err := os.MkdirAll(filepath.Join(dir, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	// skills/implement is a file, so reading skills/implement/SKILL.md
	// fails with ENOTDIR, not "not exist".
	if err := os.WriteFile(filepath.Join(dir, "skills", "implement"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, warnings := Record(dir, &store.Lane{Pack: lane.KindDev}, Starts)
	if rec != "{}" || len(warnings) != 2 || !strings.Contains(warnings[0], "implement") ||
		!strings.Contains(warnings[1], "pr-fix") {
		t.Fatalf("record %q, warnings %q", rec, warnings)
	}
}

func TestPluginName(t *testing.T) {
	dir := pluginDir(t, nil)
	if got := PluginName(dir); got != "factory-reviewer" {
		t.Errorf("no manifest: %q", got)
	}
	os.MkdirAll(filepath.Join(dir, ".claude-plugin"), 0o755)
	os.WriteFile(filepath.Join(dir, ".claude-plugin", "plugin.json"), []byte(`{"name":"reviewers"}`), 0o644)
	if got := PluginName(dir); got != "reviewers" {
		t.Errorf("manifest: %q", got)
	}
}
