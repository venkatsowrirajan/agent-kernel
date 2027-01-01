package skills

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A pin with no path reads and writes the same JSON as before, and its pack
// is the clone's root.
func TestPinWithoutPathUnchanged(t *testing.T) {
	old := `{"repo":"https://example.com/pack","tag":"v0.4.1","sha":"b22f0014be96aa","reviewer":"present"}`
	var p Pin
	if err := json.Unmarshal([]byte(old), &p); err != nil {
		t.Fatal(err)
	}
	if p.Path != "" {
		t.Fatalf("old pin has path %q", p.Path)
	}
	if b, _ := json.Marshal(p); string(b) != old {
		t.Fatalf("old pin saves as %s, want %s", b, old)
	}
	if home := t.TempDir(); PackRoot(home, p) != Dir(home, p) {
		t.Fatalf("pack dir %s, want the clone %s", PackRoot(home, p), Dir(home, p))
	}
	// A lane recorded before paths keeps loading the clone's root.
	l := &store.Lane{Skills: p.Version()}
	if got, ok := LanePin(l); !ok || got != (Pin{Repo: DefaultRepo, Tag: p.Tag, SHA: p.SHA}) {
		t.Fatalf("lane pin %+v %v", got, ok)
	}
}

// A pin with a path loads registry.json and the skills from that dir of
// the clone, and a lane that recorded it loads the same.
func TestPinSubdir(t *testing.T) {
	url, sha := skillstest.SubdirRepo(t)
	home, s := t.TempDir(), open(t)
	p, err := Fetch(home, url, "apps/factory", "sub")
	if err != nil {
		t.Fatal(err)
	}
	if p != (Pin{Repo: url, Tag: "sub", SHA: sha, Path: "apps/factory", Reviewer: ReviewerPresent}) {
		t.Fatalf("pin %+v", p)
	}
	if err := Save(s.DB, p); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := Current(s.DB); got != p {
		t.Fatalf("current %+v, want %+v", got, p)
	}
	if want := filepath.Join(Dir(home, p), "apps", "factory"); PackRoot(home, p) != want {
		t.Fatalf("pack dir %s, want %s", PackRoot(home, p), want)
	}
	dir, err := LaneDir(home, p, lane.KindDev, false, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "implement", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if g, ok, err := ReadGraph(PackRoot(home, p)); err != nil || !ok || g.ReviewSkill() != "review" {
		t.Fatalf("graph %+v %v %v", g, ok, err)
	}
	list, err := ServeList(home, p, []string{RoleReview})
	if err != nil || len(list) != 2 {
		t.Fatalf("served %+v %v", list, err)
	}
	l := &store.Lane{Skills: p.Version(), SkillsRepo: url, SkillsPath: p.Path}
	if got, ok := LanePin(l); !ok || got != (Pin{Repo: url, Tag: "sub", SHA: sha, Path: "apps/factory"}) {
		t.Fatalf("lane pin %+v %v", got, ok)
	}
	// A lost clone comes back with the pack in the same place.
	os.RemoveAll(Dir(home, p))
	if missing, err := Check(home, p); !missing || err != nil {
		t.Fatalf("check %v %v", missing, err)
	}
	if err := Ensure(t.Context(), home, p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(PackRoot(home, p), "registry.json")); err != nil {
		t.Fatal(err)
	}
}

// A path that isn't a plain dir in the tag is refused with a clear error,
// and the pin stays as it was.
func TestPinSubdirRefused(t *testing.T) {
	url, _ := skillstest.SubdirRepo(t)
	home := t.TempDir()
	for path, want := range map[string]string{
		"":                     "no skills in plugins/factory-worker/skills",
		"missing":              `path "missing" isn't in tag sub`,
		"notadir":              `path "notadir" in tag sub isn't a dir`,
		"link":                 `path "link" in tag sub is a symlink`,
		"link/x":               `path "link/x" in tag sub is a symlink`,
		"../up":                `path "../up" isn't a plain relative path`,
		"/abs":                 `path "/abs" isn't a plain relative path`,
		"apps/../apps/factory": "isn't a plain relative path",
		"apps/factory/":        "isn't a plain relative path",
		"apps//factory":        "isn't a plain relative path",
		".git":                 "isn't a plain relative path",
	} {
		_, err := Fetch(home, url, path, "sub")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("path %q: %v, want %q", path, err, want)
		}
	}
	// A recorded pin whose path went bad is refused at launch, not loaded
	// from the clone's root.
	p, err := Fetch(home, url, "apps/factory", "sub")
	if err != nil {
		t.Fatal(err)
	}
	p.Path = "link"
	if _, err := Check(home, p); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("check of a symlinked path: %v", err)
	}
	if _, err := LaneDir(home, p, lane.KindDev, false, t.TempDir()); err == nil {
		t.Fatal("built a lane's plugin through a symlinked path")
	}
}
