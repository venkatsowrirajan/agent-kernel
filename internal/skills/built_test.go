package skills

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The served list is every skill in the built plugin, sorted, with its
// description.
func TestBuiltSkills(t *testing.T) {
	dir := pluginDir(t, map[string]string{"review": doc("review", ""), "implement": doc("implement", "")})
	got, err := BuiltSkills(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "implement" || got[1].Name != "review" || got[0].Description != "d" {
		t.Fatalf("got %+v", got)
	}
	if _, err := BuiltSkills(filepath.Join(t.TempDir(), "none")); err == nil || !strings.Contains(err.Error(), "no skills pack") {
		t.Fatalf("missing plugin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skills", "stray"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := BuiltSkills(dir); err != nil || len(got) != 2 {
		t.Fatalf("a stray file isn't a skill: %+v, %v", got, err)
	}
}

// BuiltFile serves a skill's own files and nothing outside them.
func TestBuiltFile(t *testing.T) {
	dir := pluginDir(t, map[string]string{"review": doc("review", ""), "implement": doc("implement", "")})
	ref := filepath.Join(dir, "skills", "review", "references", "depth.md")
	if err := os.MkdirAll(filepath.Dir(ref), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ref, []byte("thorough"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret"), []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := BuiltFile(dir, "review", ""); err != nil || !strings.Contains(string(b), "name: review") {
		t.Fatalf("SKILL.md: %q, %v", b, err)
	}
	if b, err := BuiltFile(dir, "review", "references/depth.md"); err != nil || string(b) != "thorough" {
		t.Fatalf("reference: %q, %v", b, err)
	}
	big := filepath.Join(dir, "skills", "review", "big")
	if err := os.WriteFile(big, make([]byte, MaxBuiltFile+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "secret"), filepath.Join(dir, "skills", "review", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "skills", "review", "references"), filepath.Join(dir, "skills", "review", "refs")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "skills", "review", "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ skill, path, want string }{
		{"commit", "", "no skill commit"},
		{"../review", "", "no skill ../review"},
		{"", "", "no skill"},
		{"review", "../implement/SKILL.md", "climbs out"},
		{"review", "../../secret", "climbs out"},
		{"review", "/etc/passwd", "absolute"},
		{"review", "references/./depth.md", "isn't a clean path"},
		{"review", "references", "not a regular file"},
		{"review", "missing.md", "does not exist"},
		{"review", "link", "symlink"},
		{"review", "refs/depth.md", "symlink"},
		{"review", "fifo", "not a regular file"},
		{"review", "big", "over the"},
	} {
		if _, err := BuiltFile(dir, c.skill, c.path); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %q: got %v, want %q", c.skill, c.path, err, c.want)
		}
	}
}
