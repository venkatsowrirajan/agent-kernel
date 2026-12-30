package store

import (
	"database/sql"
	"errors"
	"testing"
)

func TestMergeGrants(t *testing.T) {
	s := open(t)
	if err := InsertRepo(s.DB, &Repo{Name: "ak", Path: "/src/ak", Origin: "git@github.com:o/ak.git", CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := LatestGrant(s.DB, "ak"); err != nil || found {
		t.Fatalf("grant before any: found %v, %v", found, err)
	}
	for i, mode := range []string{MergeShadow, MergeOn} {
		g := &MergeGrant{Repo: "ak", Origin: "github.com/o/ak", Mode: mode, SetBy: "cli", At: int64(10 + i)}
		if err := s.Tx(func(tx *sql.Tx) error { return AddGrant(tx, g) }); err != nil || g.ID == 0 || g.Method != "squash" {
			t.Fatalf("add %s: %+v %v", mode, g, err)
		}
	}
	if err := AddGrant(s.DB, &MergeGrant{Repo: "other", Mode: "yes", SetBy: "cli", At: 12}); err == nil {
		t.Fatal("a mode other than off, shadow or on was taken")
	}
	g, found, err := LatestGrant(s.DB, "ak")
	if err != nil || !found || g.Mode != MergeOn || !g.Audited || g.Effective() != MergeOn {
		t.Fatalf("latest %+v %v %v", g, found, err)
	}
	h, err := GrantHistory(s.DB, "")
	if err != nil || len(h) != 2 || h[0].Mode != MergeOn || h[1].Mode != MergeShadow {
		t.Fatalf("history %+v %v", h, err)
	}
	log, err := AuditLog(s.DB, "", 10)
	if err != nil || len(log) != 2 || log[0].Action != "merge_grant" || log[0].Before != MergeShadow ||
		log[0].After != MergeOn || log[1].Before != "" {
		t.Fatalf("audit %+v %v", log, err)
	}
}

// A grant row written around AddGrant, or changed after it, has no matching
// audit row and reads as off.
func TestMergeGrantUnaudited(t *testing.T) {
	s := open(t)
	for _, name := range []string{"ak", "b"} {
		if err := InsertRepo(s.DB, &Repo{Name: name, Path: "/src/" + name}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB.Exec(`INSERT INTO merge_grants (repo, origin, mode, set_by, at) VALUES ('ak', '/src/ak', 'on', 'cli', 5)`); err != nil {
		t.Fatal(err)
	}
	g, _, err := LatestGrant(s.DB, "ak")
	if err != nil || g.Audited || !g.Current || g.Effective() != MergeOff {
		t.Fatalf("inserted row: %+v %v", g, err)
	}
	if err := AddGrant(s.DB, &MergeGrant{Repo: "b", Origin: "/src/b", Mode: MergeShadow, SetBy: "cli", At: 6}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE merge_grants SET mode = 'on' WHERE repo = 'b'`); err != nil {
		t.Fatal(err)
	}
	gs, err := LatestGrants(s.DB)
	if err != nil || len(gs) != 2 || gs[0].Repo != "ak" || gs[1].Repo != "b" || gs[1].Mode != MergeOn ||
		gs[1].Effective() != MergeOff {
		t.Fatalf("updated row: %+v %v", gs, err)
	}
}

// A grant holds only for the repo it was set on. Removing the repo,
// renaming it away, or registering another checkout or the same one again
// under its name turns the grant off.
func TestMergeGrantStale(t *testing.T) {
	s := open(t)
	add := func(name, origin string, at int64) {
		t.Helper()
		if err := InsertRepo(s.DB, &Repo{Name: name, Path: "/src/" + name, Origin: origin, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	effective := func(name string) string {
		t.Helper()
		g, _, err := LatestGrant(s.DB, name)
		if err != nil {
			t.Fatal(err)
		}
		return g.Effective()
	}
	add("ak", "git@github.com:o/ak.git", 1)
	if err := AddGrant(s.DB, &MergeGrant{Repo: "ak", Origin: "github.com/o/ak", Mode: MergeOn, SetBy: "cli", At: 5}); err != nil {
		t.Fatal(err)
	}
	if got := effective("ak"); got != MergeOn {
		t.Fatalf("granted repo reads %s", got)
	}
	steps := []struct {
		name string
		do   func() error
	}{
		{"removed", func() error { return DeleteRepo(s.DB, "ak") }},
		{"another origin under the name", func() error { add("ak", "git@github.com:x/ak.git", 2); return nil }},
		{"re-added after the grant", func() error {
			if err := DeleteRepo(s.DB, "ak"); err != nil {
				return err
			}
			add("ak", "git@github.com:o/ak.git", 7)
			return nil
		}},
		{"renamed away", func() error { return UpdateRepo(s.DB, "ak", "ak2", "", "") }},
	}
	for _, st := range steps {
		if err := st.do(); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if got := effective("ak"); got != MergeOff {
			t.Fatalf("%s: the old grant reads %s", st.name, got)
		}
	}
	if got := effective("ak2"); got != MergeOff {
		t.Fatalf("the renamed repo took a grant: %s", got)
	}
}

func TestMergePause(t *testing.T) {
	s := open(t)
	if _, paused, err := MergesPaused(s.DB); err != nil || paused {
		t.Fatal(paused, err)
	}
	for _, at := range []int64{7, 8} {
		if err := PauseMerges(s.DB, at, "cli"); err != nil {
			t.Fatal(err)
		}
	}
	if since, paused, err := MergesPaused(s.DB); err != nil || !paused || since != 7 {
		t.Fatalf("paused %v since %d: %v", paused, since, err)
	}
	for _, at := range []int64{9, 10} {
		if err := ResumeMerges(s.DB, at, "cli"); err != nil {
			t.Fatal(err)
		}
	}
	if _, paused, err := MergesPaused(s.DB); err != nil || paused {
		t.Fatal(paused, err)
	}
	log, _ := AuditLog(s.DB, "", 10)
	if len(log) != 2 || log[0].Action != "merge_resume" || log[1].Action != "merge_pause" {
		t.Fatalf("audit %+v", log)
	}
}

func TestMergeRecords(t *testing.T) {
	s := open(t)
	rec := func(lane, repo, head string) *Merge {
		return &Merge{LaneID: lane, Repo: repo, PR: 4, PRURL: "u", Head: head, BaseBranch: "main", Method: "squash",
			GrantID: 1, State: "shadow", CreatedAt: 3}
	}
	for _, m := range []*Merge{rec("l1", "r", "h1"), rec("l1", "r", "h2"), rec("l2", "q", "h1")} {
		if err := InsertMerge(s.DB, m); err != nil || m.ID == 0 {
			t.Fatal(m.ID, err)
		}
	}
	if err := InsertMerge(s.DB, rec("l1", "r", "h2")); !errors.Is(err, ErrMergeExists) {
		t.Fatalf("second record for a head: %v", err)
	}
	ms, err := ListMerges(s.DB, "r", 10)
	if err != nil || len(ms) != 2 || ms[0].Head != "h2" || ms[1].Head != "h1" || ms[0].Gates != "[]" {
		t.Fatalf("list %+v %v", ms, err)
	}
	if ms, _ := ListMerges(s.DB, "", 10); len(ms) != 3 || ms[0].LaneID != "l2" {
		t.Fatalf("list all %+v", ms)
	}
	if m, err := MergeByID(s.DB, 2); err != nil || m.Head != "h2" {
		t.Fatalf("by id %+v %v", m, err)
	}
	if _, err := MergeByID(s.DB, 9); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing id: %v", err)
	}
	if _, err := s.PruneRows(1<<40, 100); err != nil {
		t.Fatal(err)
	}
	if ms, _ := ListMerges(s.DB, "", 10); len(ms) != 3 {
		t.Fatalf("prune removed merge records: %+v", ms)
	}
}

// A grant's hold paths read from its row: none by default, and the list a
// row holds otherwise.
func TestGrantHoldPaths(t *testing.T) {
	s := open(t)
	g := &MergeGrant{Repo: "ak", Origin: "github.com/o/ak", Mode: MergeOn, SetBy: "cli", At: 5}
	if err := AddGrant(s.DB, g); err != nil {
		t.Fatal(err)
	}
	if paths, err := GrantHoldPaths(s.DB, g.ID); err != nil || len(paths) != 0 {
		t.Fatalf("default hold paths %q %v", paths, err)
	}
	if _, err := s.DB.Exec(`UPDATE merge_grants SET hold_paths = '[".github/"]' WHERE id = ?`, g.ID); err != nil {
		t.Fatal(err)
	}
	if paths, err := GrantHoldPaths(s.DB, g.ID); err != nil || len(paths) != 1 || paths[0] != ".github/" {
		t.Fatalf("hold paths %q %v", paths, err)
	}
	if _, err := GrantHoldPaths(s.DB, g.ID+1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing grant: %v", err)
	}
}
