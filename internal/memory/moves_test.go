package memory

import (
	"fmt"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// testNote saves a worker's test note on repo and confirms it at now.
func testNote(t *testing.T, s *store.Store, now int64, text string) store.Memory {
	t.Helper()
	m := add(t, s, now, Note{Scope: Repo, Repo: repo, Text: text, Source: FromWorker, Category: Tests}).Note
	res, err := Confirm(s.DB, now, []int64{m.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Over != nil {
		t.Fatalf("a test note counts toward the budget: %+v", res[0].Over)
	}
	return *get(t, s, m.ID)
}

// A confirmed test note waits for a docs move: it is out of the repo's
// brief and budget. A note with no category is confirmed as before.
func TestConfirmTestNoteMoves(t *testing.T) {
	s := open(t)
	big := strings.Repeat("flaky under load ", 50)
	var ids []int64
	for i := range 15 {
		m := testNote(t, s, 10, fmt.Sprintf("%s%d", big, i))
		if m.Status != Moving || m.Category != Tests {
			t.Fatalf("confirmed test note %+v", m)
		}
		ids = append(ids, m.ID)
	}
	plain := learned(t, s, 10, "Run go vet before go test.")
	if plain.Status != Active {
		t.Fatalf("a plain note confirmed as %s", plain.Status)
	}
	over, err := Overages(s.DB, 10)
	if err != nil || len(over) != 0 {
		t.Fatalf("15 KB of test notes put the repo over budget: %+v %v", over, err)
	}
	set, err := Load(s.DB, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Approved) != 1 || set.Approved[0].ID != plain.ID || len(set.Moving) != 15 {
		t.Fatalf("approved %d, moving %d", len(set.Approved), len(set.Moving))
	}
	if text, shown, _ := set.Section(10); len(shown) != 1 || strings.Contains(text, "flaky") {
		t.Fatalf("a brief shows a note pending a docs move: %v\n%s", shown, text)
	}
	// Restating it adds nothing: it is still a live note.
	if r := add(t, s, 11, Note{Scope: Repo, Repo: repo, Text: big + "0", Source: FromWorker}); !r.Existing || r.Note.ID != ids[0] {
		t.Fatalf("restating a moving note: %+v", r)
	}
	// Only a worker gives a category, and only a known one.
	if r := add(t, s, 12, Note{Scope: Repo, Repo: repo, Text: "user words", Category: Tests}); r.Note.Category != "" {
		t.Fatalf("a user note kept category %q", r.Note.Category)
	}
	_, err = Add(s.DB, 12, Note{Scope: Repo, Repo: repo, Text: "x", Source: FromWorker, Category: "docs"})
	refused(t, err, "category must be test")
}

// The batch is due at MoveBatch notes, or once the oldest was confirmed
// MoveLaneDays lane-days ago, and it lists every note no live lane took.
func TestPendingMoves(t *testing.T) {
	s := open(t)
	now := int64(100 * day)
	for i := range MoveBatch - 1 {
		testNote(t, s, now, fmt.Sprintf("TestFlaky%d flakes under load.", i))
	}
	if mv, err := PendingMoves(s.DB, now); err != nil || len(mv) != 0 {
		t.Fatalf("%d notes are due a lane: %+v %v", MoveBatch-1, mv, err)
	}
	// Lane-days on the repo age the batch.
	for d := int64(1); d <= MoveLaneDays; d++ {
		ran(t, s, 0, repo, now+d*day, now+d*day+60)
	}
	later := now + MoveLaneDays*day + 3600
	mv, err := PendingMoves(s.DB, later)
	if err != nil || len(mv) != 1 || len(mv[0].IDs) != MoveBatch-1 || mv[0].Repo != repo {
		t.Fatalf("aged batch %+v %v", mv, err)
	}
	// So does one more note, at once.
	s2 := open(t)
	for i := range MoveBatch {
		testNote(t, s2, now, fmt.Sprintf("TestFlaky%d flakes under load.", i))
	}
	mv, err = PendingMoves(s2.DB, now)
	if err != nil || len(mv) != 1 || len(mv[0].IDs) != MoveBatch || !strings.Contains(mv[0].List(), `"TestFlaky0 flakes under load."`) {
		t.Fatalf("full batch %+v %v", mv, err)
	}
}

// A lane takes the batch, and when its PR merges, Moved archives each note
// with the moved reason. A lane that ends without merging leaves its notes
// for the next batch, and an archived note comes back with restore.
func TestTakeAndMoved(t *testing.T) {
	s := open(t)
	var ids []int64
	for i := range MoveBatch {
		ids = append(ids, testNote(t, s, 10, fmt.Sprintf("TestFlaky%d flakes under load.", i)).ID)
	}
	plain := learned(t, s, 10, "Run go vet before go test.")
	docs := store.Lane{ID: "ldocs", Pack: "dev", Title: "t", Task: "t", Repo: "/src/r", BaseBranch: "main", Branch: "b",
		State: "running", CreatedAt: 10, UpdatedAt: 10}
	if err := store.InsertLane(s.DB, &docs); err != nil {
		t.Fatal(err)
	}
	refused(t, TakeMoves(s.DB, docs.ID, repo, []int64{plain.ID}), "isn't pending a docs move")
	refused(t, TakeMoves(s.DB, docs.ID, "github.com/o/other", ids), "isn't pending a docs move")
	if err := TakeMoves(s.DB, docs.ID, repo, ids); err != nil {
		t.Fatal(err)
	}
	if mv, err := PendingMoves(s.DB, 10); err != nil || len(mv) != 0 {
		t.Fatalf("a taken batch is still due: %+v %v", mv, err)
	}
	refused(t, TakeMoves(s.DB, "lother", repo, ids[:1]), "lane ldocs already moves")
	// A lane done with its PR open still holds them. One done without a PR,
	// or whose PR closed unmerged, gives them back, and so does one closed
	// (discarded or cleaned up) before its PR merged.
	for _, c := range []struct {
		state, pr, end string
		due            int
	}{{"done", "https://github.com/o/r/pull/1", "", 0}, {"done", "https://github.com/o/r/pull/1", "closed", 1},
		{"done", "", "", 1}, {"closed", "https://github.com/o/r/pull/1", "", 1}} {
		if _, err := s.DB.Exec(`UPDATE lanes SET state = ?, pr_url = ?, follow_end = ? WHERE id = ?`,
			c.state, c.pr, c.end, docs.ID); err != nil {
			t.Fatal(err)
		}
		if mv, err := PendingMoves(s.DB, 10); err != nil || len(mv) != c.due {
			t.Fatalf("%s lane, PR %q ended %q: due %+v %v", c.state, c.pr, c.end, mv, err)
		}
	}
	// The lane fails: its notes are due again, and another lane may take them.
	if _, err := s.DB.Exec(`UPDATE lanes SET state = 'failed' WHERE id = ?`, docs.ID); err != nil {
		t.Fatal(err)
	}
	if mv, err := PendingMoves(s.DB, 10); err != nil || len(mv) != 1 {
		t.Fatalf("a failed lane's notes aren't due again: %+v %v", mv, err)
	}
	if err := TakeMoves(s.DB, "lnext", repo, ids); err != nil {
		t.Fatal(err)
	}
	moved, err := Moved(s.DB, 20, "lnext")
	if err != nil || len(moved) != MoveBatch {
		t.Fatalf("moved %d %v", len(moved), err)
	}
	for _, id := range ids {
		m := get(t, s, id)
		if m.Status != Archived || m.ArchiveReason != "by the kernel: moved to docs by lane lnext, whose PR merged" {
			t.Fatalf("#%d after the merge: %s %q", id, m.Status, m.ArchiveReason)
		}
	}
	if get(t, s, plain.ID).Status != Active {
		t.Fatal("a plain note was archived")
	}
	if again, err := Moved(s.DB, 21, "lnext"); err != nil || len(again) != 0 {
		t.Fatalf("Moved again %d %v", len(again), err)
	}
	r, err := Restore(s.DB, 30, ids[0])
	if err != nil || r.Note.Status != Unreviewed || r.Note.Category != Tests || r.Note.Text != "TestFlaky0 flakes under load." {
		t.Fatalf("restore %+v %v", r.Note, err)
	}
}

// A note pending a docs move isn't revised, which would make it an active
// note in briefs again, and confirming it again keeps its batch clock.
func TestMovingNoteReviseConfirm(t *testing.T) {
	s := open(t)
	m := testNote(t, s, 10, "TestFlaky flakes under load.")
	_, err := Revise(s.DB, 20, []int64{m.ID}, "TestFlaky flakes on slow disks.", "", "")
	refused(t, err, "pending a docs move, so it isn't revised")
	if got := get(t, s, m.ID); got.Status != Moving || got.Text != m.Text {
		t.Fatalf("after revise: %+v", got)
	}
	if _, err := Confirm(s.DB, 30, []int64{m.ID}, ""); err != nil {
		t.Fatal(err)
	}
	if r := add(t, s, 40, Note{Scope: Repo, Repo: repo, Text: m.Text, Source: FromWorker, Category: Tests}); !r.Existing {
		t.Fatalf("restating: %+v", r)
	}
	if got := get(t, s, m.ID); got.Status != Moving || got.ConfirmedAt != 10 || got.ReinforcedAt != 30 {
		t.Fatalf("confirmed again: %+v", got)
	}
}
