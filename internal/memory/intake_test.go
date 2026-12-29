package memory

import (
	"reflect"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func matches(t *testing.T, s *store.Store, kinds ...string) []store.MemoryMatch {
	t.Helper()
	ms, err := store.MemoryMatches(s.DB, 0, kinds...)
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

func worker(text, lane string, run int64) Note {
	return Note{Scope: Repo, Repo: repo, Text: text, Source: FromWorker, LaneID: lane, RunID: run}
}

// A worker saving a live note's text adds no note. Another lane that
// wasn't shown the note corroborates it, once; the note's own lane, or one
// whose brief showed the note, doesn't.
func TestRememberLiveMatchCorroborates(t *testing.T) {
	s := open(t)
	w := add(t, s, 0, worker("Tests need Docker.", "l1", 1)).Note
	u := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "Use make lint."}).Note

	for _, n := range []Note{worker("tests need docker", "l1", 2), func() Note {
		n := worker("use make lint", "l3", 4)
		n.Shown = []int64{u.ID}
		return n
	}()} {
		res := add(t, s, day, n)
		if !res.Existing || len(res.Matches) != 0 {
			t.Fatalf("restated by its own lane or one shown it: %+v", res)
		}
	}
	if got := matches(t, s); len(got) != 0 {
		t.Fatalf("logged %+v", got)
	}

	for range 2 {
		res := add(t, s, 2*day, worker("Tests need docker!", "l2", 3))
		if !res.Existing || res.Note.ID != w.ID {
			t.Fatalf("restated: %+v", res)
		}
	}
	got := matches(t, s)
	want := []store.MemoryMatch{{ID: got[0].ID, At: 2 * day, Kind: Corroboration, Matcher: ExactMatcher, Score: 1,
		NoteID: w.ID, SavedID: w.ID, Outcome: OutcomeKept, LaneID: "l2", RunID: 3}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("matches = %+v, want %+v", got, want)
	}
	if m := get(t, s, w.ID); m.Status != Unreviewed || m.ReinforcedAt != 0 || m.ConfirmedAt != 0 {
		t.Fatalf("corroboration changed the note: %+v", m)
	}
	ws, err := store.ListMemory(s.DB, store.MemoryFilter{Repo: repo})
	if err != nil || len(ws) != 2 {
		t.Fatalf("notes: %d, %v", len(ws), err)
	}
}

// A worker saving an archived note's text restores it, unreviewed and still
// not the user's word, and logs a recall miss with both ids.
func TestRememberArchivedMatchRestores(t *testing.T) {
	s := open(t)
	w := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "Lint is slow.", Until: "PR 9", Source: FromWorker,
		LaneID: "l1"}).Note
	u := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "Use go 1.27.", Tier: Pinned}).Note
	if _, err := Curate(s.DB, UnreviewedLaneDays*day); err != nil {
		t.Fatal(err)
	}
	if _, err := Forget(s.DB, UnreviewedLaneDays*day, []int64{u.ID}, "", ByCaptain); err != nil {
		t.Fatal(err)
	}
	now := int64(UnreviewedLaneDays*day + 1)
	back := add(t, s, now, worker("lint is slow", "l2", 7))
	if back.Existing || back.Note.ID == w.ID || back.Note.Status != Unreviewed || back.Note.Source != FromWorker ||
		back.Note.LaneID != "l1" || back.Note.Until != "PR 9" || back.Note.Text != "Lint is slow." {
		t.Fatalf("restored worker note: %+v", back.Note)
	}
	// The user's note comes back too, but as the worker's: their pin is
	// theirs to give again.
	ub := add(t, s, now, worker("Use go 1.27", "l2", 7)).Note
	if ub.Status != Unreviewed || ub.Source != FromWorker || ub.LaneID != "l2" || ub.Tier != Aging || ub.ConfirmedAt != 0 {
		t.Fatalf("restored user note: %+v", ub)
	}
	got := matches(t, s, RecallMiss)
	if len(got) != 2 || got[0].NoteID != w.ID || got[0].SavedID != back.Note.ID || got[0].Outcome != OutcomeRestored ||
		got[0].LaneID != "l2" || got[0].RunID != 7 || got[0].At != now || got[1].NoteID != u.ID || got[1].SavedID != ub.ID {
		t.Fatalf("recall misses: %+v", got)
	}
	if !reflect.DeepEqual(back.Matches, got[:1]) {
		t.Fatalf("result matches %+v", back.Matches)
	}
	if m := get(t, s, w.ID); m.Status != Archived {
		t.Fatalf("old note: %+v", m)
	}

	// A note replaced by another isn't restored: its replacement may say
	// it was wrong. The worker's note is new, and the miss is logged.
	c := learned(t, s, now, "Build with make.")
	fix := add(t, s, now, Note{Scope: Repo, Repo: repo, Text: "Build with just.", Source: FromWorker, Corrects: c.ID}).Note
	if _, err := Confirm(s.DB, now, []int64{fix.ID}, ""); err != nil {
		t.Fatal(err)
	}
	again := add(t, s, now+1, worker("Build with make.", "l3", 8)).Note
	if again.ID == c.ID || again.Status != Unreviewed || again.LaneID != "l3" {
		t.Fatalf("re-saved replaced note: %+v", again)
	}
	got = matches(t, s, RecallMiss)
	if last := got[len(got)-1]; last.NoteID != c.ID || last.SavedID != again.ID || last.Outcome != OutcomeReplaced {
		t.Fatalf("replaced miss: %+v", last)
	}
}

// A note the user dropped stays refused, and the refusal is logged once
// per lane so the digest can show a worker found it again.
func TestRememberUserDroppedLogsRefusal(t *testing.T) {
	s := open(t)
	w := add(t, s, 0, worker("Tests need Docker.", "l1", 1)).Note
	if _, err := Forget(s.DB, day, []int64{w.ID}, "wrong", ByUser); err != nil {
		t.Fatal(err)
	}
	n := worker("tests need docker", "l2", 5)
	for range 2 {
		_, err := Add(s.DB, 2*day, n)
		refused(t, err, "the user dropped this note as #1")
		if err := LogRefused(s.DB, 2*day, n, err); err != nil {
			t.Fatal(err)
		}
		err = Dropped(s.DB, n)
		refused(t, err, "the user dropped this note as #1")
		if err := LogRefused(s.DB, 2*day, n, err); err != nil {
			t.Fatal(err)
		}
	}
	got := matches(t, s)
	if len(got) != 1 || got[0].Kind != RecallMiss || got[0].NoteID != w.ID || got[0].SavedID != 0 ||
		got[0].Outcome != OutcomeRefused || got[0].LaneID != "l2" || got[0].RunID != 5 {
		t.Fatalf("matches: %+v", got)
	}
	// Other refusals log nothing.
	if err := LogRefused(s.DB, 2*day, n, refuse("too long")); err != nil {
		t.Fatal(err)
	}
	if got := matches(t, s); len(got) != 1 {
		t.Fatalf("matches: %+v", got)
	}
}

// The shadow matcher logs what it would have matched, with its score, and
// changes no note.
func TestRememberShadowLogsOnly(t *testing.T) {
	s := open(t)
	a := add(t, s, 0, worker("The dash refetch swaps the main element, so tests must wait for it.", "l1", 1)).Note
	add(t, s, 0, worker("Releases are tagged by hand.", "l1", 1))
	before, err := store.ListMemory(s.DB, store.MemoryFilter{})
	if err != nil {
		t.Fatal(err)
	}
	b := add(t, s, day, worker("Dash refetch swaps the <main> element; browser tests must wait for the swap.", "l2", 2))
	if b.Existing || b.Note.Status != Unreviewed {
		t.Fatalf("new note: %+v", b.Note)
	}
	after, err := store.ListMemory(s.DB, store.MemoryFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after[:len(before)], before) || len(after) != len(before)+1 {
		t.Fatalf("shadow changed notes:\nbefore %+v\nafter  %+v", before, after)
	}
	got := matches(t, s)
	if len(got) != 1 || got[0].Kind != ShadowMatch || got[0].Matcher != "overlap-v1" || got[0].NoteID != a.ID ||
		got[0].SavedID != b.Note.ID || got[0].Outcome != OutcomeNone || got[0].LaneID != "l2" || got[0].RunID != 2 ||
		got[0].At != day || got[0].Score < ShadowFloor || got[0].Score >= 1 {
		t.Fatalf("shadow: %+v", got)
	}
	// Unlike text logs nothing.
	add(t, s, day, worker("Go vet runs in CI.", "l2", 2))
	if got := matches(t, s); len(got) != 1 {
		t.Fatalf("matches: %+v", got)
	}
	// A record can be set aside, and only once.
	if _, err := store.UndoMemoryMatch(s.DB, 2*day, got[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UndoMemoryMatch(s.DB, 2*day, got[0].ID); err != store.ErrUndone {
		t.Fatalf("second undo: %v", err)
	}
}

// Only the user's confirm marks a worker's note confirmed. A revise saves
// a new note and archives the old one, so the worker's note never counts as
// confirmed, and the new note isn't confirmed either.
func TestReviseIsNotConfirm(t *testing.T) {
	s := open(t)
	w := add(t, s, 0, worker("Tests need Docker.", "l1", 1)).Note
	res, err := Revise(s.DB, day, []int64{w.ID}, "Tests need Docker 25.", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if m := get(t, s, w.ID); m.ConfirmedAt != 0 || m.Status != Archived {
		t.Fatalf("revised note: %+v", m)
	}
	if res.Note.ConfirmedAt != 0 {
		t.Fatalf("revision: %+v", res.Note)
	}
	c := add(t, s, 0, worker("Lint is slow.", "l1", 1)).Note
	if _, err := Confirm(s.DB, 2*day, []int64{c.ID}, ""); err != nil {
		t.Fatal(err)
	}
	if m := get(t, s, c.ID); m.ConfirmedAt != 2*day {
		t.Fatalf("confirmed note: %+v", m)
	}
	r := add(t, s, 0, worker("Docs use mkdocs.", "l1", 1)).Note
	add(t, s, 3*day, Note{Scope: Repo, Repo: repo, Text: "Docs use mkdocs."})
	if m := get(t, s, r.ID); m.ConfirmedAt != 3*day || m.Status != Active {
		t.Fatalf("note the user restated: %+v", m)
	}
}

func TestOverlapScore(t *testing.T) {
	o := Overlap{}
	if s := o.Score("Use make lint.", "use make lint"); s != 1 {
		t.Fatalf("same words: %v", s)
	}
	if s := o.Score("the and for", "the and for"); s != 0 {
		t.Fatalf("only common words: %v", s)
	}
	if s := o.Score("Tests need Docker.", "Releases are tagged by hand."); s != 0 {
		t.Fatalf("unlike: %v", s)
	}
}

// A worker's until and corrects outrank the archived note's on a restore:
// they are what the worker found now.
func TestRememberRestoreTakesWorkersUntilAndCorrects(t *testing.T) {
	s := open(t)
	old := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "Lint is slow.", Until: "PR 9", Source: FromWorker,
		LaneID: "l1"}).Note
	plain := add(t, s, 0, worker("Docs build slowly.", "l1", 1)).Note
	if _, err := Forget(s.DB, day, []int64{old.ID, plain.ID}, "", ByCaptain); err != nil {
		t.Fatal(err)
	}
	wrong := learned(t, s, day, "Lint takes a minute.")
	n := worker("lint is slow", "l2", 2)
	n.Until, n.Corrects = "https://github.com/o/r/pull/12", wrong.ID
	back := add(t, s, 2*day, n)
	if back.Existing || back.Note.ID == old.ID || back.Note.Until != n.Until || back.Note.Tier != Perishable ||
		back.Note.Corrects != wrong.ID {
		t.Fatalf("restored with the worker's until and corrects: %+v", back.Note)
	}
	if got := matches(t, s, RecallMiss); len(got) != 1 || got[0].NoteID != old.ID || got[0].SavedID != back.Note.ID {
		t.Fatalf("recall misses: %+v", got)
	}
	// An until on a note that had none makes it perishable.
	m := worker("Docs build slowly.", "l2", 2)
	m.Until = "lane l9"
	if b := add(t, s, 2*day, m).Note; b.Until != "lane l9" || b.Tier != Perishable {
		t.Fatalf("aging note restored with an until: %+v", b)
	}
}

// A live note whose time is up when a worker restates it is archived and
// the worker's note is new. It isn't a recall miss: the note was live.
func TestRememberExpiredNoteIsNotRestored(t *testing.T) {
	s := open(t)
	old := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "CI is red.", Until: "PR 42", Source: FromWorker,
		LaneID: "l1"}).Note
	again := add(t, s, PerishableDays*day, worker("CI is red.", "l2", 2)).Note
	if again.ID == old.ID || again.LaneID != "l2" || again.Until != "" || again.Tier != Aging {
		t.Fatalf("restated expired note: %+v", again)
	}
	if m := get(t, s, old.ID); m.Status != Archived || m.ArchiveReason != "by the kernel: perishable, not reinforced in 7 days" {
		t.Fatalf("expired note: %+v", m)
	}
	if got := matches(t, s, RecallMiss); len(got) != 0 {
		t.Fatalf("logged a recall miss: %+v", got)
	}
}
