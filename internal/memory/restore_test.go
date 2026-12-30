package memory

import (
	"strconv"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func count(t *testing.T, s *store.Store) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(`SELECT count(*) FROM memory`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Forget archives, restore brings the text back under a new id, and
// nothing is deleted.
func TestRestoreUserNote(t *testing.T) {
	s := open(t)
	m := add(t, s, 100, Note{Scope: Repo, Repo: repo, Text: "run race tests alone", Until: "PR 9 lands"}).Note
	if _, err := Forget(s.DB, 200, []int64{m.ID}, "", ByUser); err != nil {
		t.Fatal(err)
	}
	res, err := Restore(s.DB, 300, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := res.Note
	if n.ID == m.ID || n.Status != Active || n.Source != FromUser || n.Text != m.Text || n.Tier != Perishable ||
		n.Until != "PR 9 lands" || n.CreatedAt != 300 || n.ReinforcedAt != 300 {
		t.Fatalf("restored = %+v", n)
	}
	if old := get(t, s, m.ID); old.Status != Archived {
		t.Fatalf("the old note is %s, want it left archived", old.Status)
	}
	if count(t, s) != 2 {
		t.Fatalf("%d notes, want the archived one and its restored copy", count(t, s))
	}
	// Restoring again finds the text live.
	if _, err := Restore(s.DB, 301, m.ID); !IsRefused(err) {
		t.Fatalf("second restore: %v", err)
	}
	refused(t, func() error { _, err := Restore(s.DB, 302, n.ID); return err }(), "isn't archived")
	refused(t, func() error { _, err := Restore(s.DB, 302, 999); return err }(), "no note #999")
	if count(t, s) != 2 {
		t.Fatalf("a refused restore inserted a note")
	}
}

// A restored worker note stays the worker's: unreviewed, with its lane and
// the note it corrects, and out of briefs until the user confirms it.
func TestRestoreKeepsWorkerSource(t *testing.T) {
	s := open(t)
	wrong := learned(t, s, 100, "tests need -p 1")
	m := add(t, s, 110, Note{Scope: Repo, Repo: repo, Text: "tests run in parallel fine", Source: FromWorker,
		LaneID: "l1", Corrects: wrong.ID}).Note
	if _, err := Forget(s.DB, 120, []int64{m.ID}, "not sure", ByUser); err != nil {
		t.Fatal(err)
	}
	// Add refuses a worker's copy of a rejected note; Restore is the user's word.
	if _, err := Add(s.DB, 125, Note{Scope: Repo, Repo: repo, Text: m.Text, Source: FromWorker}); !IsRefused(err) {
		t.Fatalf("worker re-add of a rejected note: %v", err)
	}
	res, err := Restore(s.DB, 130, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := res.Note
	if n.Status != Unreviewed || n.Source != FromWorker || n.LaneID != "l1" || n.Corrects != wrong.ID || n.Tier != Aging {
		t.Fatalf("restored = %+v", n)
	}
	set, err := Load(s.DB, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, shown, _ := set.Section(130); has(shown, n.ID) {
		t.Fatalf("an unreviewed restored note reached the brief: %v", shown)
	}
	// Once the corrected note is gone, the restored copy names nothing.
	if _, err := Forget(s.DB, 140, []int64{n.ID, wrong.ID}, "", ByUser); err != nil {
		t.Fatal(err)
	}
	if res, err = Restore(s.DB, 150, n.ID); err != nil || res.Note.Corrects != 0 {
		t.Fatalf("restore with an archived target: %+v, %v", res.Note, err)
	}
}

// A worker's note the user pinned comes back aging, since only the user
// pins, and a note archived for a secret can't come back.
func TestRestoreRefusesWhatAddWould(t *testing.T) {
	s := open(t)
	m := learned(t, s, 100, "the deploy key lives in vault")
	if _, err := Confirm(s.DB, 110, []int64{m.ID}, Pinned); err != nil {
		t.Fatal(err)
	}
	if _, err := Forget(s.DB, 120, []int64{m.ID}, "", ByUser); err != nil {
		t.Fatal(err)
	}
	res, err := Restore(s.DB, 130, m.ID)
	if err != nil || res.Note.Tier != Aging || res.Note.Status != Unreviewed {
		t.Fatalf("restore of a pinned worker note: %+v, %v", res.Note, err)
	}
	leak := store.Memory{Scope: User, Text: "token ghp_" + "abcdefghijklmnopqrstuvwxyz0123", Norm: "x", Tier: Pinned,
		Status: Archived, Source: FromUser, ArchiveReason: "holds a secret (a token or private key)"}
	if err := store.InsertMemory(s.DB, &leak); err != nil {
		t.Fatal(err)
	}
	refused(t, func() error { _, err := Restore(s.DB, 140, leak.ID); return err }(), "secret")
}

// Restore keeps a repo's unreviewed notes in their budget, as Add does,
// and never drops the note it just restored for it. Confirmed notes over
// their budget all stay, and the result says by how much.
func TestRestoreKeepsBudget(t *testing.T) {
	t.Setenv(EnvUnreviewedBudget, "4000")
	s := open(t)
	big := func(i int) string { return strings.Repeat("x", 980) + " fact " + strconv.Itoa(i) }
	var ids []int64
	for i := range 4 {
		ids = append(ids, add(t, s, int64(100+i), Note{Scope: Repo, Repo: repo, Text: big(i), Source: FromWorker}).Note.ID)
		if i == 2 {
			if _, err := Forget(s.DB, 110, []int64{ids[2]}, "", ByUser); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Restored at an earlier time, the copy is the least recently
	// reinforced, so only keeping it saves it from the trim.
	res, err := Restore(s.DB, 50, ids[2])
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dropped) != 1 || res.Dropped[0].ID != ids[0] || get(t, s, res.Note.ID).Status != Unreviewed {
		var got []int64
		for _, m := range res.Dropped {
			got = append(got, m.ID)
		}
		t.Fatalf("restore dropped %v, want note %d and the restored note %d kept", got, ids[0], res.Note.ID)
	}

	for i := range 7 {
		ids = append(ids, add(t, s, int64(200+i), Note{Scope: User, Text: big(10 + i)}).Note.ID)
	}
	mine := ids[len(ids)-1]
	if _, err := Forget(s.DB, 210, []int64{mine}, "", ByUser); err != nil {
		t.Fatal(err)
	}
	if res, err = Restore(s.DB, 220, mine); err != nil {
		t.Fatal(err)
	}
	if len(res.Dropped) != 0 || res.Over == nil || res.Over.Scope != User || res.Over.Over() <= 0 {
		t.Fatalf("restore over the user budget: dropped %+v, over %+v", res.Dropped, res.Over)
	}
	live, err := store.ListMemory(s.DB, store.MemoryFilter{Scope: User, Statuses: []string{Active}})
	if err != nil || len(live) != 7 {
		t.Fatalf("%d live user notes, want all 7 kept: %v", len(live), err)
	}
}

// A note whose until holds a secret can't come back, and a worker's
// correction names the note an aliased target was merged into.
func TestRestoreChecksUntilAndAliases(t *testing.T) {
	s := open(t)
	leak := store.Memory{Scope: User, Text: "rotate keys monthly", Norm: "rotate keys monthly", Tier: Perishable,
		Until: "token ghp_" + "abcdefghijklmnopqrstuvwxyz0123", Status: Archived, Source: FromUser,
		ArchiveReason: "forgotten by the user"}
	if err := store.InsertMemory(s.DB, &leak); err != nil {
		t.Fatal(err)
	}
	refused(t, func() error { _, err := Restore(s.DB, 100, leak.ID); return err }(), "until looks like it holds a secret")
	if count(t, s) != 1 {
		t.Fatalf("a refused restore inserted a note")
	}
	target := learned(t, s, 100, "a worker's fact")
	if _, err := s.DB.Exec(`INSERT INTO memory_note_aliases (old_id, note_id) VALUES (?, ?)`, 9001, target.ID); err != nil {
		t.Fatal(err)
	}
	fix := store.Memory{Scope: Repo, Repo: repo, Text: "the fix", Norm: "the fix", Tier: Aging, Status: Archived,
		Source: FromWorker, Corrects: 9001, ArchiveReason: "forgotten by the user"}
	if err := store.InsertMemory(s.DB, &fix); err != nil {
		t.Fatal(err)
	}
	res, err := Restore(s.DB, 110, fix.ID)
	if err != nil || res.Note.Corrects != target.ID {
		t.Fatalf("restored %+v, %v; want corrects %d", res.Note, err, target.ID)
	}
}

// Restore follows a renamed repo and an aliased note id, keeps a user
// note's scope, and keeps corrects only for a worker's note whose target
// is live, in the same scope and not protected.
func TestRestoreBranches(t *testing.T) {
	s := open(t)
	archived := func(m store.Memory) store.Memory {
		t.Helper()
		m.Status, m.ArchiveReason, m.Norm = Archived, "forgotten by the user", Normalize(m.Text)
		if m.Tier == "" {
			m.Tier = Aging
		}
		if err := store.InsertMemory(s.DB, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	restore := func(id int64) store.Memory {
		t.Helper()
		res, err := Restore(s.DB, 500, id)
		if err != nil {
			t.Fatal(err)
		}
		return res.Note
	}

	// A note saved under a repo's old key comes back under its new one.
	if _, err := s.DB.Exec(`INSERT INTO memory_repo_aliases (old_key, repo) VALUES (?, ?)`, "github.com/o/old", repo); err != nil {
		t.Fatal(err)
	}
	if n := restore(archived(store.Memory{Scope: Repo, Repo: "github.com/o/old", Text: "renamed", Source: FromUser}).ID); n.Repo != repo {
		t.Errorf("restored under %q, want %q", n.Repo, repo)
	}
	// An id merged into another names that note.
	old := archived(store.Memory{Scope: Repo, Repo: repo, Text: "aliased", Source: FromUser})
	if _, err := s.DB.Exec(`INSERT INTO memory_note_aliases (old_id, note_id) VALUES (?, ?)`, 9000, old.ID); err != nil {
		t.Fatal(err)
	}
	if n := restore(9000); n.Text != "aliased" {
		t.Errorf("restoring an aliased id gave %+v", n)
	}
	// A user note stays in user scope, pinned, and never corrects anything.
	target := learned(t, s, 100, "a worker's fact")
	if n := restore(archived(store.Memory{Scope: User, Text: "mine", Tier: Pinned, Source: FromUser,
		Corrects: target.ID}).ID); n.Scope != User || n.Repo != "" || n.Tier != Pinned || n.Status != Active || n.Corrects != 0 {
		t.Errorf("user note restored as %+v", n)
	}
	// A worker's correction keeps a live target, and drops one another
	// scope holds or one the user pinned.
	if n := restore(archived(store.Memory{Scope: Repo, Repo: repo, Text: "fix 1", Source: FromWorker,
		Corrects: target.ID}).ID); n.Corrects != target.ID {
		t.Errorf("a live target was dropped: %+v", n)
	}
	if n := restore(archived(store.Memory{Scope: Repo, Repo: repo, Text: "my fix", Source: FromUser,
		Corrects: target.ID}).ID); n.Corrects != 0 {
		t.Errorf("a user note kept a corrects: %+v", n)
	}
	other := learned(t, s, 100, "another fact")
	if _, err := s.DB.Exec(`UPDATE memory SET repo = 'github.com/o/elsewhere' WHERE id = ?`, other.ID); err != nil {
		t.Fatal(err)
	}
	if n := restore(archived(store.Memory{Scope: Repo, Repo: repo, Text: "fix 2", Source: FromWorker,
		Corrects: other.ID}).ID); n.Corrects != 0 {
		t.Errorf("a target in another repo was kept: %+v", n)
	}
	if _, err := Confirm(s.DB, 200, []int64{target.ID}, Pinned); err != nil {
		t.Fatal(err)
	}
	if n := restore(archived(store.Memory{Scope: Repo, Repo: repo, Text: "fix 3", Source: FromWorker,
		Corrects: target.ID}).ID); n.Corrects != 0 {
		t.Errorf("a pinned target was kept: %+v", n)
	}
}

// A read that fails for a reason other than a missing note is that error,
// not a refusal saying there is no such note.
func TestRestoreReadFails(t *testing.T) {
	s := open(t)
	m := add(t, s, 100, Note{Scope: Repo, Repo: repo, Text: "run race tests alone"}).Note
	s.DB.Close()
	_, err := Restore(s.DB, 300, m.ID)
	if err == nil || IsRefused(err) || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Restore on a closed store = %v, want the store's error", err)
	}
}
