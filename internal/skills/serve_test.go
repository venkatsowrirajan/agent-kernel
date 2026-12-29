package skills

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// pluginPack is a clone in the v0.4.1 layout: roles in registry.json, and
// every skill in the plugin its registry entry names. write-like-me sits in
// two plugins, as it does in v0.4.1, and the registry picks the reviewer's.
func pluginPack(t *testing.T) (string, Pin) {
	t.Helper()
	home, p := t.TempDir(), Pin{Tag: "v0.4.1", SHA: "b22f0014be96aaaa"}
	dir := Dir(home, p)
	put(t, filepath.Join(dir, "registry.json"), `{"schema": 1,
  "skills": [{"name": "implement", "plugin": "factory-worker"}, {"name": "clarify", "plugin": "factory-captain"},
    {"name": "plan", "plugin": "factory-captain"}, {"name": "review", "plugin": "factory-reviewer"},
    {"name": "write-like-me", "plugin": "factory-reviewer"}],
  "roles": {"dev": {"skills": ["implement"]}, "review": {"skills": ["review", "write-like-me"]},
    "captain": {"skills": ["clarify", "plan", "write-like-me"]}}}`, 0o644)
	for plugin, names := range map[string][]string{
		"factory-worker":   {"implement", "write-like-me"},
		"factory-captain":  {"clarify", "plan", "write-like-me"},
		"factory-reviewer": {"review", "write-like-me"},
	} {
		for _, name := range names {
			put(t, filepath.Join(dir, "plugins", plugin, "skills", name, "SKILL.md"), skillMD(name), 0o644)
		}
	}
	put(t, filepath.Join(dir, "plugins", "factory-captain", "skills", "plan", "references", "slices.md"), "slice it\n", 0o644)
	return home, p
}

func names(list []ServedSkill) string {
	var out []string
	for _, s := range list {
		out = append(out, s.Name+":"+s.Description)
	}
	return strings.Join(out, " ")
}

func TestServeListsRoles(t *testing.T) {
	home, p := pluginPack(t)
	list, err := ServeList(home, p, []string{RoleCaptain, RoleReview})
	if err != nil {
		t.Fatal(err)
	}
	want := "clarify:does clarify plan:does plan review:does review write-like-me:does write-like-me"
	if got := names(list); got != want {
		t.Fatalf("listed %s, want %s", got, want)
	}

	home, p = rolesPack(t)
	list, err = ServeList(home, p, []string{RoleCaptain, RoleReview})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(list); got != "clarify:does clarify review:does review" {
		t.Fatalf("flat pack listed %s", got)
	}

	if _, err := ServeList(home, p, nil); err == nil || err.Error() != "name at least one role" {
		t.Fatalf("no roles: %v", err)
	}
	if _, err := ServeList(home, p, []string{"ops"}); err == nil || !strings.Contains(err.Error(), "registry.json has no role ops") {
		t.Fatalf("unknown role: %v", err)
	}
}

func TestServeFile(t *testing.T) {
	home, p := pluginPack(t)
	captain := []string{RoleCaptain}
	for path, want := range map[string]string{"": skillMD("plan"), "SKILL.md": skillMD("plan"), "references/slices.md": "slice it\n"} {
		b, err := ServeFile(home, p, captain, "plan", path)
		if err != nil || string(b) != want {
			t.Fatalf("plan %q: %q, %v", path, b, err)
		}
	}
	// The registry's plugin wins for a skill two plugins carry.
	dir := Dir(home, p)
	put(t, filepath.Join(dir, "plugins", "factory-reviewer", "skills", "write-like-me", "voice.md"), "reviewer\n", 0o644)
	if b, err := ServeFile(home, p, captain, "write-like-me", "voice.md"); err != nil || string(b) != "reviewer\n" {
		t.Fatalf("write-like-me: %q, %v", b, err)
	}

	home, p = rolesPack(t)
	if b, err := ServeFile(home, p, []string{RoleDev}, "implement", "references/tdd.md"); err != nil || string(b) != "tdd\n" {
		t.Fatalf("flat pack: %q, %v", b, err)
	}
}

func TestServeRefuses(t *testing.T) {
	home, p := rolesPack(t)
	dir := Dir(home, p)
	put(t, filepath.Join(dir, "skills", "implement", "big.md"), strings.Repeat("x", MaxServeFile+1), 0o644)
	put(t, filepath.Join(dir, "skills", "secret.md"), "outside\n", 0o644)
	dev := []string{RoleDev}
	for _, c := range []struct{ skill, path, want string }{
		{"implement", "../review/SKILL.md", `path "../review/SKILL.md" climbs out of skill implement`},
		{"implement", "references/../../secret.md", `path "references/../../secret.md" climbs out of skill implement`},
		{"implement", "./references//tdd.md", `path "./references//tdd.md" isn't a clean path in skill implement`},
		{"implement", "/etc/passwd", `path "/etc/passwd" is absolute: give it relative to skill implement's dir`},
		{"implement", "big.md", "skills/implement/big.md is over the 262144 byte cap"},
		{"implement", "references", "skills/implement/references is not a regular file"},
		{"implement", "nope.md", "skills/implement/nope.md does not exist"},
		{"review", "SKILL.md", "skill review isn't in role dev"},
		{"clarify", "SKILL.md", "skill clarify isn't in role dev"},
		{"../review", "SKILL.md", "skill ../review isn't in role dev"},
	} {
		_, err := ServeFile(home, p, dev, c.skill, c.path)
		if err == nil || !strings.HasSuffix(err.Error(), c.want) {
			t.Errorf("%s %q: got %v, want %q", c.skill, c.path, err, c.want)
		}
	}
}

// TestServeRefusesBadSkill checks that a skill the role build would refuse
// is refused whole, by the listing and for every file in it, including a
// FIFO, which would block a read forever.
func TestServeRefusesBadSkill(t *testing.T) {
	for _, c := range []struct {
		name, path, want string
		plant            func(t *testing.T, impl string) error
	}{
		{"symlinked file", "references/passwd.md", "skills/implement/references/passwd.md is a symlink",
			func(t *testing.T, impl string) error {
				return os.Symlink("/etc/passwd", filepath.Join(impl, "references", "passwd.md"))
			}},
		{"symlinked dir", "refs/tdd.md", "skills/implement/refs is a symlink",
			func(t *testing.T, impl string) error { return os.Symlink("references", filepath.Join(impl, "refs")) }},
		{"FIFO", "pipe", "skills/implement/pipe is not a regular file",
			func(t *testing.T, impl string) error { return syscall.Mkfifo(filepath.Join(impl, "pipe"), 0o644) }},
		{"FIFO SKILL.md", "references/tdd.md", "skills/implement/SKILL.md is not a regular file",
			func(t *testing.T, impl string) error {
				md := filepath.Join(impl, "SKILL.md")
				if err := os.Remove(md); err != nil {
					return err
				}
				return syscall.Mkfifo(md, 0o644)
			}},
		{"no frontmatter", "references/tdd.md", "skills/implement/SKILL.md has no frontmatter with a name and a description",
			func(t *testing.T, impl string) error {
				return os.WriteFile(filepath.Join(impl, "SKILL.md"), []byte("no frontmatter\n"), 0o644)
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			home, p := rolesPack(t)
			if err := c.plant(t, filepath.Join(Dir(home, p), "skills", "implement")); err != nil {
				t.Fatal(err)
			}
			dev := []string{RoleDev}
			done := make(chan error, 1)
			go func() { _, err := ServeFile(home, p, dev, "implement", c.path); done <- err }()
			select {
			case err := <-done:
				if err == nil || !strings.HasSuffix(err.Error(), c.want) {
					t.Errorf("ServeFile %q: got %v, want %q", c.path, err, c.want)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("ServeFile %q still blocked after 10s", c.path)
			}
			if _, err := ServeFile(home, p, dev, "pr-fix", ""); err != nil {
				t.Errorf("pr-fix: %v", err)
			}
			if _, err := ServeList(home, p, dev); err == nil || !strings.HasSuffix(err.Error(), c.want) {
				t.Errorf("ServeList: got %v, want %q", err, c.want)
			}
		})
	}
}
