package captain

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The catch-up header names every repo whose merge grant isn't off, and
// the pause, even when nothing else happened.
func TestCatchUpMergeGrants(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := &Service{S: s, User: "ann"}
	header := func() string {
		t.Helper()
		b, err := c.CatchUp("", false, "")
		if err != nil {
			t.Fatal(err)
		}
		return c.FormatBrief(b)
	}
	for _, name := range []string{"web", "ak"} {
		if err := store.InsertRepo(s.DB, &store.Repo{Name: name, Path: "/src/" + name}); err != nil {
			t.Fatal(err)
		}
	}
	// A grant for a repo no longer registered reads as off and isn't named.
	if err := store.AddGrant(s.DB, &store.MergeGrant{Repo: "gone", Origin: "/src/gone", Mode: store.MergeOn, SetBy: "cli",
		At: 5}); err != nil {
		t.Fatal(err)
	}
	if out := header(); strings.Contains(out, "merge grants") {
		t.Fatalf("no grants, but the header names some:\n%s", out)
	}
	for _, g := range []*store.MergeGrant{{Repo: "web", Mode: store.MergeOn}, {Repo: "web", Mode: store.MergeOff},
		{Repo: "ak", Mode: store.MergeShadow}} {
		g.Origin, g.SetBy, g.At = "/src/"+g.Repo, "cli", 5
		if err := store.AddGrant(s.DB, g); err != nil {
			t.Fatal(err)
		}
	}
	if out := header(); !strings.Contains(out, "merge grants: ak shadow. The kernel doesn't merge yet.\n") ||
		!strings.Contains(out, "nothing happened since then") {
		t.Fatalf("header:\n%s", out)
	}
	if _, err := s.DB.Exec(`INSERT INTO merge_grants (repo, origin, mode, set_by, at) VALUES ('web', '/src/web', 'on', 'cli', 6)`); err != nil {
		t.Fatal(err)
	}
	if err := store.PauseMerges(s.DB, 7, "cli"); err != nil {
		t.Fatal(err)
	}
	want := "merge grants: ak shadow, web on (no matching audit row, so read as off); every merge paused since "
	if out := header(); !strings.Contains(out, want) {
		t.Fatalf("header, want %q:\n%s", want, out)
	}
}
