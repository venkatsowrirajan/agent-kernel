package skills

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func skillMD(name string) string {
	return "---\nname: " + name + "\ndescription: does " + name + "\n---\nGo.\n"
}

// pluginExtras are what a pack's plugin may hold besides skills. A built
// role carries none of them.
var pluginExtras = []string{"hooks/hooks.json", "agents/a.md", "commands/c.md", ".mcp.json", ".claude-plugin/plugin.json"}

// rolesPack is a clone with roles: implement flattened under skills/, pr-fix
// still in its plugin, and clarify for the captain.
func rolesPack(t *testing.T) (string, Pin) {
	t.Helper()
	home, p := t.TempDir(), Pin{Tag: "v9", SHA: "abcdef1234567890"}
	dir := Dir(home, p)
	put(t, filepath.Join(dir, "registry.json"), `{"schema": 1,
  "skills": [{"name": "implement", "plugin": "factory-worker"}, {"name": "pr-fix", "plugin": "factory-worker"},
    {"name": "review", "plugin": "factory-reviewer"}, {"name": "clarify", "plugin": "factory-captain"}],
  "roles": {"dev": {"skills": ["pr-fix", "implement"], "entry": {"dev": "implement"}},
    "review": {"skills": ["review"]}, "captain": {"skills": ["clarify"], "entry": {}}}}`, 0o644)
	put(t, filepath.Join(dir, "skills", "implement", "SKILL.md"), skillMD("implement"), 0o644)
	put(t, filepath.Join(dir, "skills", "implement", "scripts", "run.sh"), "#!/bin/sh\n", 0o755)
	put(t, filepath.Join(dir, "skills", "implement", "references", "tdd.md"), "tdd\n", 0o644)
	put(t, filepath.Join(dir, "plugins", "factory-worker", "skills", "pr-fix", "SKILL.md"), skillMD("pr-fix"), 0o644)
	put(t, filepath.Join(dir, "skills", "review", "SKILL.md"), skillMD("review"), 0o644)
	put(t, filepath.Join(dir, "skills", "clarify", "SKILL.md"), skillMD("clarify"), 0o644)
	for _, x := range pluginExtras {
		put(t, filepath.Join(dir, "plugins", "factory-worker", x), "{}\n", 0o644)
	}
	return home, p
}

// legacyPack is a clone from before roles, as v0.2.0 was: a registry with
// no roles, and the dev skills in plugins/factory-worker/skills.
func legacyPack(t *testing.T) (string, Pin) {
	t.Helper()
	home, p := t.TempDir(), Pin{Tag: "v0.2.0", SHA: "0123456789abcdef"}
	dir := Dir(home, p)
	put(t, filepath.Join(dir, "registry.json"), `{"skills": [{"name": "implement", "plugin": "factory-worker"}]}`, 0o644)
	put(t, filepath.Join(dir, "plugins", "factory-worker", "skills", "implement", "SKILL.md"), skillMD("implement"), 0o644)
	return home, p
}

// files lists every file under dir, relative and slash-separated.
func files(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func checkManifest(t *testing.T, dst string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dst, ".claude-plugin", "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m["name"] != PackName {
		t.Fatalf("plugin.json %s: %v", b, err)
	}
}

func TestBuildRolesPack(t *testing.T) {
	home, p := rolesPack(t)
	dst := filepath.Join(t.TempDir(), "pack")
	put(t, filepath.Join(dst, "stale.md"), "old\n", 0o644)
	if err := Build(home, p, RoleDev, dst); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(files(t, dst), " ")
	want := ".claude-plugin/plugin.json skills/implement/SKILL.md skills/implement/references/tdd.md " +
		"skills/implement/scripts/run.sh skills/pr-fix/SKILL.md"
	if got != want {
		t.Fatalf("built %s, want %s", got, want)
	}
	checkManifest(t, dst)
	if info, err := os.Stat(filepath.Join(dst, "skills", "implement", "scripts", "run.sh")); err != nil || info.Mode()&0o100 == 0 {
		t.Fatalf("script lost its execute bit: %v", err)
	}
	if err := Build(home, p, RoleCaptain, dst); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(files(t, dst), " "); got != ".claude-plugin/plugin.json skills/clarify/SKILL.md" {
		t.Fatalf("captain built %s", got)
	}
	if role, err := LaneRole(home, p, "review", false); role != RoleReview || err != nil {
		t.Fatalf("review lane: %q, %v", role, err)
	}
	if role, err := LaneRole(home, p, "judge", false); role != "" || err != nil {
		t.Fatalf("judge lane: %q, %v", role, err)
	}
	if err := Build(home, p, "nope", dst); err == nil || !strings.Contains(err.Error(), "no role nope") {
		t.Fatalf("built a missing role: %v", err)
	}
}

// A pack with no roles, or with no registry at all, is refused with the
// contract that dropped it and the oldest one the kernel supports.
func TestRefusesLegacyPack(t *testing.T) {
	home, p := legacyPack(t)
	dir := Dir(home, p)
	check := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "Skills pack contract 2 dropped packs with no roles") ||
			!strings.Contains(err.Error(), "the oldest this kernel supports is contract 1 with a roles map") {
			t.Fatalf("%s: %v", what, err)
		}
	}
	check("validate", validate(dir, p.Tag))
	if !strings.Contains(validate(dir, p.Tag).Error(), "the pack has no roles in registry.json") {
		t.Fatalf("a registry with no roles: %v", validate(dir, p.Tag))
	}
	if !strings.HasPrefix(validate(dir, p.Tag).Error(), "tag v0.2.0: ") {
		t.Fatalf("validate names no tag: %v", validate(dir, p.Tag))
	}
	check("build", Build(home, p, RoleDev, filepath.Join(t.TempDir(), "pack")))
	_, err := HasRole(dir, RoleReview)
	check("HasRole", err)
	_, err = ReportRole(dir, "implement")
	check("ReportRole", err)
	_, _, err = PackStarts(dir)
	check("PackStarts", err)

	if err := os.Remove(filepath.Join(dir, "registry.json")); err != nil {
		t.Fatal(err)
	}
	check("no registry", validate(dir, p.Tag))
	if err := validate(dir, p.Tag); !strings.Contains(err.Error(), "no registry.json in "+dir) {
		t.Fatalf("no registry names no registry.json: %v", err)
	}
}

func TestBuildRefusesSymlinks(t *testing.T) {
	for name, link := range map[string]func(t *testing.T, dir string){
		"file in a skill": func(t *testing.T, dir string) {
			os.Symlink("/etc/passwd", filepath.Join(dir, "skills", "implement", "references", "x.md"))
		},
		"skill dir": func(t *testing.T, dir string) {
			os.RemoveAll(filepath.Join(dir, "skills", "implement"))
			os.Symlink(filepath.Join(dir, "skills", "clarify"), filepath.Join(dir, "skills", "implement"))
		},
		"SKILL.md": func(t *testing.T, dir string) {
			md := filepath.Join(dir, "skills", "implement", "SKILL.md")
			os.Rename(md, md+".real")
			os.Symlink("SKILL.md.real", md)
		},
		"plugin dir": func(t *testing.T, dir string) {
			plugin := filepath.Join(dir, "plugins", "factory-worker")
			os.Rename(plugin, plugin+"-real")
			os.Symlink("factory-worker-real", plugin)
		},
		"registry.json": func(t *testing.T, dir string) {
			reg := filepath.Join(dir, "registry.json")
			os.Rename(reg, reg+".real")
			os.Symlink("registry.json.real", reg)
		},
	} {
		t.Run(name, func(t *testing.T) {
			home, p := rolesPack(t)
			link(t, Dir(home, p))
			dst := filepath.Join(t.TempDir(), "pack")
			if err := Build(home, p, RoleDev, dst); err == nil {
				t.Fatalf("built with a symlink: %v", files(t, dst))
			}
			if err := validate(Dir(home, p), p.Tag); err == nil {
				t.Fatal("pinned with a symlink")
			}
		})
	}

}

func TestBuildRefusesBadNames(t *testing.T) {
	for _, name := range []string{"../escape", "Implement", "a_b", "a/b", ".hidden", ""} {
		home, p := rolesPack(t)
		b, _ := json.Marshal(map[string]any{"roles": map[string]any{"dev": map[string]any{"skills": []string{name}}}})
		put(t, filepath.Join(Dir(home, p), "registry.json"), string(b), 0o644)
		if err := Build(home, p, RoleDev, filepath.Join(t.TempDir(), "pack")); err == nil ||
			!strings.Contains(err.Error(), "isn't [a-z0-9-]") {
			t.Fatalf("built skill %q: %v", name, err)
		}
	}
	// A registry entry's plugin is a path element too.
	home, p := rolesPack(t)
	put(t, filepath.Join(Dir(home, p), "registry.json"), `{"skills": [{"name": "gone", "plugin": "../.."}],
  "roles": {"dev": {"skills": ["gone"]}}}`, 0o644)
	if err := Build(home, p, RoleDev, filepath.Join(t.TempDir(), "pack")); err == nil {
		t.Fatal("followed a plugin that is not a plain name")
	}
	// Even when the dir it points at holds a valid skill.
	home, p = rolesPack(t)
	put(t, filepath.Join(home, "evil", "skills", "ghost", "SKILL.md"), skillMD("ghost"), 0o644)
	put(t, filepath.Join(Dir(home, p), "registry.json"), `{"skills": [{"name": "ghost", "plugin": "../../../evil"}],
  "roles": {"dev": {"skills": ["ghost"]}}}`, 0o644)
	if err := Build(home, p, RoleDev, filepath.Join(t.TempDir(), "pack")); err == nil ||
		!strings.Contains(err.Error(), "no plugin to find it in") {
		t.Fatalf("followed plugin ../../../evil: %v", err)
	}

}

// A role naming a skill with no dir, or a skill with bad frontmatter, is
// refused at pin time.
func TestValidateRoles(t *testing.T) {
	home, p := rolesPack(t)
	dir := Dir(home, p)
	if err := validate(dir, p.Tag); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "skills", "review", "SKILL.md"), "---\nname: review\n---\n", 0o644)
	if err := validate(dir, p.Tag); err == nil || !strings.Contains(err.Error(), "skills/review/SKILL.md") {
		t.Fatalf("bad review frontmatter accepted: %v", err)
	}
	os.RemoveAll(filepath.Join(dir, "plugins", "factory-worker", "skills", "pr-fix"))
	if err := validate(dir, p.Tag); err == nil {
		t.Fatal("a dev skill with no dir accepted")
	}
}

// A kernel-started PR review loads the pack's review.pr role when it has
// one, and the review role a captain's PR report loads when it doesn't.
func TestPRReviewDir(t *testing.T) {
	home, p := rolesPack(t)
	run := t.TempDir()
	dst, err := PRReviewDir(home, p, false, run)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(files(t, dst), " "); got != ".claude-plugin/plugin.json skills/review/SKILL.md" {
		t.Fatalf("without review.pr built %s", got)
	}

	dir := Dir(home, p)
	put(t, filepath.Join(dir, "registry.json"), `{"schema": 1,
  "skills": [{"name": "review", "plugin": "factory-reviewer"}, {"name": "review-pr", "plugin": "factory-reviewer"}],
  "roles": {"dev": {"skills": ["implement"]}, "review": {"skills": ["review"]},
    "review.pr": {"skills": ["review", "review-pr"]}}}`, 0o644)
	put(t, filepath.Join(dir, "skills", "review-pr", "SKILL.md"), skillMD("review-pr"), 0o644)
	if dst, err = PRReviewDir(home, p, false, run); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(files(t, dst), " "); got != ".claude-plugin/plugin.json skills/review/SKILL.md skills/review-pr/SKILL.md" {
		t.Fatalf("with review.pr built %s", got)
	}
}
