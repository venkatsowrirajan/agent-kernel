package memory

import (
	"fmt"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// stowNote is a note stow lane lane saves for captain session 7.
func stowNote(scope, text, lane string) Note {
	n := Note{Scope: scope, Text: text, Source: FromStow, LaneID: lane, CaptainSession: 7}
	if scope == Repo {
		n.Repo = repo
	}
	return n
}

func TestStowNoteIsUnreviewed(t *testing.T) {
	s := open(t)
	ws := workspace(t, s, "work")
	for _, n := range []Note{
		stowNote(User, "The user wants plans to fit one screen.", "ls1"),
		stowNote(Repo, "Run go test with -timeout 40m.", "ls1"),
		{Scope: Workspace, WorkspaceID: ws, Text: "Work repos use the work account.", Source: FromStow, LaneID: "ls1",
			CaptainSession: 7},
	} {
		m := add(t, s, 100, n).Note
		if m.Status != Unreviewed || m.Source != FromStow || m.CaptainSession != 7 || m.LaneID != "ls1" ||
			m.Tier != Aging {
			t.Fatalf("%s stow note saved as %+v; want unreviewed, aging, tagged with session 7", n.Scope, m)
		}
		if got := get(t, s, m.ID); got.CaptainSession != 7 {
			t.Fatalf("stored captain session %d; want 7", got.CaptainSession)
		}
	}
	// No worker brief shows it until the user keeps it.
	set, err := Load(s.DB, repo, 0)
	if err != nil || len(set.User) != 0 || len(set.Approved) != 0 {
		t.Fatalf("Load = %+v, %v; want no confirmed notes", set, err)
	}

	_, err = Add(s.DB, 100, Note{Scope: User, Text: "x", Source: FromStow, LaneID: "ls1"})
	refused(t, err, "captain session")
	_, err = Add(s.DB, 100, Note{Scope: User, Text: "x", Source: FromStow, CaptainSession: 7})
	refused(t, err, "stow lane")
	_, err = Add(s.DB, 100, Note{Scope: User, Text: "x", Tier: Pinned, Source: FromStow, LaneID: "ls1", CaptainSession: 7})
	refused(t, err, "only the user pins")

	// The user keeping it makes it active, and briefs show it.
	if _, err := Confirm(s.DB, 200, []int64{1}, ""); err != nil {
		t.Fatal(err)
	}
	if set, _ := Load(s.DB, repo, 0); len(set.User) != 1 || set.User[0].Text != "The user wants plans to fit one screen." {
		t.Fatalf("after confirm, user notes = %+v", set.User)
	}
}

func TestStowNoteRestatesLiveNote(t *testing.T) {
	s := open(t)
	user := add(t, s, 100, Note{Scope: User, Text: "Use rg, not grep."}).Note
	worker := add(t, s, 100, Note{Scope: Repo, Repo: repo, Text: "Bump SchemaGen.", Source: FromWorker, LaneID: "lw"}).Note
	for _, tc := range []struct {
		n    Note
		want store.Memory
	}{
		{stowNote(User, "use rg, not grep", "ls1"), user},
		{stowNote(Repo, "Bump `SchemaGen`.", "ls1"), worker},
	} {
		res := add(t, s, 200, tc.n)
		if !res.Existing || res.Note.ID != tc.want.ID {
			t.Fatalf("stow restating #%d = %+v; want that note", tc.want.ID, res)
		}
		// Nothing about the note changes: a stow isn't the user's word.
		if got := get(t, s, tc.want.ID); *got != tc.want {
			t.Fatalf("note changed: %+v; want %+v", *got, tc.want)
		}
	}
	if n, err := store.StowItems(s.DB, "ls1"); err != nil || n != 0 {
		t.Fatalf("StowItems = %d, %v; want 0, since nothing new was saved", n, err)
	}

	// A note the user dropped isn't saved again.
	gone := add(t, s, 300, stowNote(User, "Prefer tabs.", "ls1")).Note
	if _, err := Forget(s.DB, 310, []int64{gone.ID}, "", ByUser); err != nil {
		t.Fatal(err)
	}
	_, err := Add(s.DB, 320, stowNote(User, "Prefer tabs.", "ls2"))
	refused(t, err, "the user dropped this note")
}

func TestStowCap(t *testing.T) {
	s := open(t)
	if _, _, err := store.AddProposedTodo(s.DB, store.ProposedTodo{Text: "a todo", CaptainSession: 7, LaneID: "ls1"},
		100); err != nil {
		t.Fatal(err)
	}
	for i := range store.MaxStowItems - 1 {
		add(t, s, 100, stowNote(User, fmt.Sprintf("Note %d.", i), "ls1"))
	}
	_, err := Add(s.DB, 100, stowNote(User, "The ninth item.", "ls1"))
	refused(t, err, "already saved 8 items")
	// Another stow counts its own.
	add(t, s, 100, stowNote(User, "The ninth item.", "ls2"))
}

func TestStowNeverDropsWorkerNote(t *testing.T) {
	s := open(t)
	t.Setenv(EnvUnreviewedBudget, fmt.Sprint(MinBudget))
	text := func(c string) string { return strings.Repeat(c, 300) }
	w := add(t, s, 100, Note{Scope: Repo, Repo: repo, Text: text("w"), Source: FromWorker, LaneID: "lw"}).Note
	st := add(t, s, 110, stowNote(Repo, text("a"), "ls1")).Note
	// Over the budget a stow note drops an older stow note, never the
	// worker's, even when the worker's is the older.
	res := add(t, s, 120, stowNote(Repo, text("b"), "ls1"))
	if len(res.Dropped) != 1 || res.Dropped[0].ID != st.ID {
		t.Fatalf("dropped %+v; want only stow note #%d", res.Dropped, st.ID)
	}
	if got := get(t, s, w.ID); got.Status != Unreviewed {
		t.Fatalf("worker note is %s; want it kept", got.Status)
	}
	// With no stow note left to drop, the stow note is refused.
	if _, err := Confirm(s.DB, 130, []int64{res.Note.ID}, ""); err != nil {
		t.Fatal(err)
	}
	w2 := add(t, s, 140, Note{Scope: Repo, Repo: repo, Text: text("x"), Source: FromWorker, LaneID: "lw"}).Note
	_, err := Add(s.DB, 150, stowNote(Repo, text("c"), "ls2"))
	refused(t, err, "over their")
	for _, id := range []int64{w.ID, w2.ID} {
		if got := get(t, s, id); got.Status != Unreviewed {
			t.Fatalf("worker note #%d is %s; want it kept", id, got.Status)
		}
	}
}

func TestWorkerNoteDropsStowNote(t *testing.T) {
	s := open(t)
	t.Setenv(EnvUnreviewedBudget, fmt.Sprint(MinBudget))
	text := func(c string) string { return strings.Repeat(c, 300) }
	st := add(t, s, 100, stowNote(Repo, text("a"), "ls1")).Note
	add(t, s, 110, Note{Scope: Repo, Repo: repo, Text: text("w"), Source: FromWorker, LaneID: "lw"})
	// The budget is shared: the oldest unreviewed note goes, a stow's or not.
	res := add(t, s, 120, Note{Scope: Repo, Repo: repo, Text: text("x"), Source: FromWorker, LaneID: "lw"})
	if len(res.Dropped) != 1 || res.Dropped[0].ID != st.ID {
		t.Fatalf("dropped %+v; want stow note #%d", res.Dropped, st.ID)
	}
}

func TestStowNoteBudgetUser(t *testing.T) {
	s := open(t)
	t.Setenv(EnvUnreviewedBudget, fmt.Sprint(MinBudget))
	first := add(t, s, 100, stowNote(User, strings.Repeat("a", 600), "ls1")).Note
	res := add(t, s, 110, stowNote(User, strings.Repeat("b", 600), "ls1"))
	if len(res.Dropped) != 1 || res.Dropped[0].ID != first.ID {
		t.Fatalf("dropped %+v; want the older stow note #%d", res.Dropped, first.ID)
	}
}

// An unkept stow note ages on its scope's lane-days, as a worker's does: any
// lane for a user note, one on its repo for a repo note.
func TestStowNoteExpires(t *testing.T) {
	s := open(t)
	m := add(t, s, 100, stowNote(User, "Ask before rebasing.", "ls1")).Note
	r := add(t, s, 100, stowNote(Repo, "The macOS job flakes.", "ls1")).Note
	w := add(t, s, 100, Note{Scope: Repo, Repo: repo, Text: "Worker note.", Source: FromWorker, LaneID: "lw"}).Note
	// Days 1 to 14 on another repo count for the user note only, and days 1
	// to 13 on this repo leave its notes a lane-day short.
	ran(t, s, 0, "github.com/o/other", 1*day, UnreviewedLaneDays*day+1)
	ran(t, s, 0, repo, 1*day, (UnreviewedLaneDays-1)*day+1)
	now := int64(UnreviewedLaneDays*day + 10)
	archived := func() []int64 {
		t.Helper()
		out, err := Curate(s.DB, now)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, a := range out {
			ids = append(ids, a.ID)
		}
		return ids
	}
	if ids := archived(); len(ids) != 1 || ids[0] != m.ID {
		t.Fatalf("archived %v; want only user stow note #%d", ids, m.ID)
	}
	if got := get(t, s, m.ID); got.ArchiveReason != byKernel+"unreviewed for 14 lane-days" {
		t.Fatalf("reason %q", got.ArchiveReason)
	}
	// A 14th lane-day on this repo ages its stow and worker notes alike.
	ran(t, s, 0, repo, UnreviewedLaneDays*day, UnreviewedLaneDays*day+1)
	if ids := archived(); len(ids) != 2 || !has(ids, r.ID) || !has(ids, w.ID) {
		t.Fatalf("archived %v; want #%d and #%d", ids, r.ID, w.ID)
	}
}

func TestKeptUserStowNoteIsPinned(t *testing.T) {
	s := open(t)
	confirmed := add(t, s, 100, stowNote(User, "Plans fit one screen.", "ls1")).Note
	restated := add(t, s, 100, stowNote(User, "Ask before rebasing.", "ls1")).Note
	tiered := add(t, s, 100, stowNote(User, "Use rg.", "ls1")).Note
	repoNote := add(t, s, 100, stowNote(Repo, "Bump SchemaGen.", "ls1")).Note

	// Keeping a user stow note with no tier pins it, as any user note is.
	if _, err := Confirm(s.DB, 200, []int64{confirmed.ID, repoNote.ID}, ""); err != nil {
		t.Fatal(err)
	}
	// So does the user saving its text.
	if res := add(t, s, 200, Note{Scope: User, Text: "ask before rebasing"}); !res.Existing || res.Note.ID != restated.ID {
		t.Fatalf("user restating #%d = %+v", restated.ID, res)
	}
	// A tier the user names wins.
	if _, err := Confirm(s.DB, 200, []int64{tiered.ID}, Aging); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id   int64
		tier string
	}{{confirmed.ID, Pinned}, {restated.ID, Pinned}, {tiered.ID, Aging}, {repoNote.ID, Aging}} {
		if got := get(t, s, tc.id); got.Status != Active || got.Tier != tc.tier {
			t.Fatalf("#%d is %s %s; want active %s", tc.id, got.Status, got.Tier, tc.tier)
		}
	}
}

func TestCurateTrimsUserStowNotes(t *testing.T) {
	s := open(t)
	t.Setenv(EnvUnreviewedBudget, fmt.Sprint(5000))
	var ids []int64
	for i, c := range []string{"a", "b", "c"} {
		ids = append(ids, add(t, s, int64(100+i), stowNote(User, strings.Repeat(c, 600), "ls1")).Note.ID)
	}
	t.Setenv(EnvUnreviewedBudget, fmt.Sprint(MinBudget))
	out, err := Curate(s.DB, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[0].ID != ids[0] || out[1].ID != ids[1] {
		t.Fatalf("Curate archived %+v; want the two oldest, #%d and #%d", out, ids[0], ids[1])
	}
	if got := get(t, s, ids[2]); got.Status != Unreviewed {
		t.Fatalf("newest stow note is %s; want it kept", got.Status)
	}
}

func TestProposeTodoChecksText(t *testing.T) {
	s := open(t)
	todo := func(text string) store.ProposedTodo {
		return store.ProposedTodo{Text: text, CaptainSession: 7, LaneID: "ls1"}
	}
	_, _, err := ProposeTodo(s.DB, todo(" \u200b "), 100)
	refused(t, err, "empty")
	_, _, err = ProposeTodo(s.DB, todo(strings.Repeat("x", MaxText+1)), 100)
	refused(t, err, "bytes")
	_, _, err = ProposeTodo(s.DB, todo("Rotate ghp_"+strings.Repeat("a", 36)), 100)
	refused(t, err, "secret")
	id, _, err := ProposeTodo(s.DB, todo("  Check the\x07 macOS job  "), 100)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.ListProposedTodos(s.DB, 7, -1); err != nil || len(got) != 1 || got[0].ID != id ||
		got[0].Text != "Check the macOS job" {
		t.Fatalf("ListProposedTodos = %+v, %v; want the cleaned text", got, err)
	}
	for i := 1; i < store.MaxStowItems; i++ {
		if _, _, err := ProposeTodo(s.DB, todo(fmt.Sprintf("todo %d", i)), 100); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err = ProposeTodo(s.DB, todo("one too many"), 100)
	refused(t, err, "already saved 8 items")
}

func TestSaveWhereWeWere(t *testing.T) {
	s := open(t)
	cs := store.CaptainSession{Harness: "claude", SessionID: "c1", Cwd: "/w", PID: 1, PIDStart: "1"}
	if err := store.TouchCaptainSession(s.DB, cs, 100); err != nil {
		t.Fatal(err)
	}
	row, err := store.CaptainSessionRow(s.DB, cs)
	if err != nil {
		t.Fatal(err)
	}
	refused(t, SaveWhereWeWere(s.DB, row, "\n\t ", 200), "empty")
	refused(t, SaveWhereWeWere(s.DB, row, strings.Repeat("x", store.MaxWhereWeWere+1), 200), "bytes")
	refused(t, SaveWhereWeWere(s.DB, row, "token ghp_"+strings.Repeat("a", 36), 200), "secret")
	if err := SaveWhereWeWere(s.DB, row, "  Reviewing PR 513.\x1b  ", 200); err != nil {
		t.Fatal(err)
	}
	if st, err := store.GetStowState(s.DB, row); err != nil || st.WhereWeWere != "Reviewing PR 513." || st.SavedAt != 200 {
		t.Fatalf("GetStowState = %+v, %v", st, err)
	}
}

func TestRevisedUserStowNoteIsPinned(t *testing.T) {
	s := open(t)
	user := add(t, s, 100, stowNote(User, "Plans fit one screen.", "ls1")).Note
	repoNote := add(t, s, 100, stowNote(Repo, "Bump SchemaGen.", "ls1")).Note
	named := add(t, s, 100, stowNote(User, "Use rg.", "ls1")).Note
	for _, tc := range []struct {
		id         int64
		text, tier string
		want       string
	}{
		{user.ID, "Plans fit on one screen.", "", Pinned},
		{repoNote.ID, "Bump store.SchemaGen.", "", Aging},
		{named.ID, "Use rg, not grep.", Aging, Aging},
	} {
		res, err := Revise(s.DB, 200, []int64{tc.id}, tc.text, tc.tier, "")
		if err != nil {
			t.Fatal(err)
		}
		if res.Note.Status != Active || res.Note.Tier != tc.want {
			t.Fatalf("revising #%d gave %s %s; want active %s", tc.id, res.Note.Status, res.Note.Tier, tc.want)
		}
	}
}

// Only keeping a pending stow note pins it: one the user kept as aging stays
// aging when confirmed again.
func TestReconfirmedStowNoteKeepsTier(t *testing.T) {
	s := open(t)
	m := add(t, s, 100, stowNote(User, "Plans fit one screen.", "ls1")).Note
	if _, err := Confirm(s.DB, 200, []int64{m.ID}, Aging); err != nil {
		t.Fatal(err)
	}
	if _, err := Confirm(s.DB, 300, []int64{m.ID}, ""); err != nil {
		t.Fatal(err)
	}
	if got := get(t, s, m.ID); got.Status != Active || got.Tier != Aging {
		t.Fatalf("reconfirmed note is %s %s; want active aging", got.Status, got.Tier)
	}
}
