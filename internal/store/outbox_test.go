package store

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// note enqueues a row with key in state for workspace ws at now.
func note(t *testing.T, s *Store, now int64, key, state string, ws int64) int64 {
	t.Helper()
	id, added, err := EnqueueNote(s.DB, now, OutboxRow{Key: key, WorkspaceID: ws, Kind: "question", Body: "{}", State: state})
	if err != nil || !added {
		t.Fatalf("enqueue %s: added %v, %v", key, added, err)
	}
	return id
}

func noteState(t *testing.T, s *Store, id int64) OutboxRow {
	t.Helper()
	r, err := GetNote(s.DB, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A fresh database and one opened at gen 19 both have the outbox, and it
// takes only the notify sink.
func TestOutboxTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ak.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DROP TABLE outbox`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE meta SET value = '19' WHERE key = ?`, SchemaGenMeta); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if id := note(t, s, 1, "a", NotePending, 0); noteState(t, s, id).Sink != "notify" {
		t.Fatal("a note's sink isn't notify")
	}
	_, err = s.DB.Exec(`INSERT INTO outbox (key, sink, kind, body, state, created_at, updated_at)
		VALUES ('b', 'slack', 'x', '{}', 'pending', 1, 1)`)
	if err == nil || !strings.Contains(err.Error(), "CHECK") {
		t.Fatalf("a slack row went in: %v", err)
	}
}

// A note's key is enqueued once, and only as pending or held.
func TestOutboxEnqueue(t *testing.T) {
	s := open(t)
	id := note(t, s, 1, "q:1", NotePending, 0)
	again, added, err := EnqueueNote(s.DB, 2, OutboxRow{Key: "q:1", Kind: "question", Body: "{}", State: NotePending})
	if err != nil || added || again != id {
		t.Fatalf("second enqueue gave %d, added %v, %v, want %d", again, added, err, id)
	}
	if _, _, err := EnqueueNote(s.DB, 2, OutboxRow{Key: "q:2", Kind: "question", Body: "{}", State: NoteSent}); err == nil {
		t.Fatal("a note went in as sent")
	}
}

// The oldest due pending row goes first. A row waiting out its backoff and
// a row in any other state wait.
func TestOutboxNextDue(t *testing.T) {
	s := open(t)
	held := note(t, s, 1, "h", NoteHeld, 1)
	first := note(t, s, 1, "a", NotePending, 0)
	second := note(t, s, 1, "b", NotePending, 0)
	if r, err := NextDueNote(s.DB, 1); err != nil || r == nil || r.ID != first {
		t.Fatalf("next %+v, %v, want %d", r, err, first)
	}
	if err := StartNote(s.DB, first, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := FinishNote(s.DB, first, 1, NoteResult{Err: "exit 1"}, 6, 900); err != nil {
		t.Fatal(err)
	}
	if r, err := NextDueNote(s.DB, 1); err != nil || r == nil || r.ID != second {
		t.Fatalf("next %+v, %v, want %d", r, err, second)
	}
	if err := ExpireNote(s.DB, second, 1); err != nil {
		t.Fatal(err)
	}
	if r, err := NextDueNote(s.DB, 30); err != nil || r != nil {
		t.Fatalf("next %+v, %v, want none", r, err)
	}
	if r, err := NextDueNote(s.DB, 31); err != nil || r == nil || r.ID != first {
		t.Fatalf("next %+v, %v, want %d after its backoff", r, err, first)
	}
	if noteState(t, s, held).State != NoteHeld {
		t.Fatal("the held row moved")
	}
}

// A failed attempt retries 30, 60, 120, 240 and 480 s later and the 6th
// fails the note. Success and an unknown outcome end it at once.
func TestOutboxFinish(t *testing.T) {
	s := open(t)
	const now = 1000
	id := note(t, s, now, "a", NotePending, 0)
	for i, wait := range []int64{30, 60, 120, 240, 480} {
		if err := StartNote(s.DB, id, now); err != nil {
			t.Fatal(err)
		}
		state, err := FinishNote(s.DB, id, now, NoteResult{Err: "exit 1"}, 6, 900)
		r := noteState(t, s, id)
		if err != nil || state != NotePending || r.State != NotePending || r.NextAt != now+wait ||
			r.Attempts != i+1 || r.LastError != "exit 1" {
			t.Fatalf("attempt %d: %s %+v, %v, want pending at +%d", i+1, state, r, err, wait)
		}
	}
	if err := StartNote(s.DB, id, now); err != nil {
		t.Fatal(err)
	}
	if state, err := FinishNote(s.DB, id, now, NoteResult{Err: "exit 2"}, 6, 900); err != nil || state != NoteFailed {
		t.Fatalf("6th attempt: %s, %v", state, err)
	}
	if r := noteState(t, s, id); r.State != NoteFailed || r.LastError != "exit 2" || r.Attempts != 6 {
		t.Fatalf("after 6 attempts %+v", r)
	}

	// The backoff stops at its cap.
	capped := note(t, s, now, "capped", NotePending, 0)
	for range 8 {
		if err := StartNote(s.DB, capped, now); err != nil {
			t.Fatal(err)
		}
		if _, err := FinishNote(s.DB, capped, now, NoteResult{Err: "x"}, 99, 900); err != nil {
			t.Fatal(err)
		}
	}
	if r := noteState(t, s, capped); r.NextAt != now+900 {
		t.Fatalf("8th retry at +%d, want +900", r.NextAt-now)
	}

	for _, c := range []struct {
		res  NoteResult
		want string
	}{
		{NoteResult{Sent: true}, NoteSent},
		{NoteResult{Unknown: true, Err: "outcome unknown: timed out after 10s"}, NoteUnknown},
	} {
		id := note(t, s, now, c.want, NotePending, 0)
		if _, err := FinishNote(s.DB, id, now, c.res, 6, 900); err == nil {
			t.Fatalf("%s: finished a note that wasn't sending", c.want)
		}
		if err := StartNote(s.DB, id, now); err != nil {
			t.Fatal(err)
		}
		if state, err := FinishNote(s.DB, id, now, c.res, 6, 900); err != nil || state != c.want {
			t.Fatalf("got %s, %v, want %s", state, err, c.want)
		}
		if r := noteState(t, s, id); r.State != c.want || r.LastError != c.res.Err || r.Attempts != 1 {
			t.Fatalf("%+v, want %s", r, c.want)
		}
	}
}

// Each move happens only from the state it expects, and a refused one
// changes nothing.
func TestOutboxGuards(t *testing.T) {
	s := open(t)
	id := note(t, s, 1, "a", NotePending, 0)
	if err := StartNote(s.DB, id, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := FinishNote(s.DB, id, 1, NoteResult{Sent: true}, 6, 900); err != nil {
		t.Fatal(err)
	}
	before := noteState(t, s, id)
	for name, move := range map[string]func() error{
		"start":  func() error { return StartNote(s.DB, id, 2) },
		"expire": func() error { return ExpireNote(s.DB, id, 2) },
		"resend": func() error { return ResendNote(s.DB, id, 2) },
	} {
		if err := move(); err == nil {
			t.Errorf("%s moved a sent note", name)
		}
	}
	if err := ResendNote(s.DB, id, 2); err == nil ||
		err.Error() != "note 1 is sent, only a failed or unknown note can be resent" {
		t.Errorf("resend of a sent note: %v", err)
	}
	if after := noteState(t, s, id); after != before {
		t.Errorf("refused moves changed the row: %+v, was %+v", after, before)
	}
	if err := ResendNote(s.DB, 99, 2); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("resend of a missing note: %v", err)
	}
}

// Only sending rows become unknown at startup, and a failed or unknown row
// can be resent with a fresh budget.
func TestOutboxUnknownAndResend(t *testing.T) {
	s := open(t)
	sending := note(t, s, 1, "a", NotePending, 0)
	pending := note(t, s, 1, "b", NotePending, 0)
	held := note(t, s, 1, "c", NoteHeld, 1)
	if err := StartNote(s.DB, sending, 1); err != nil {
		t.Fatal(err)
	}
	if n, err := UnknownSending(s.DB, 5); err != nil || n != 1 {
		t.Fatalf("moved %d, %v, want 1", n, err)
	}
	r := noteState(t, s, sending)
	if r.State != NoteUnknown || !strings.HasPrefix(r.LastError, "outcome unknown") {
		t.Fatalf("the sending row is %+v", r)
	}
	if noteState(t, s, pending).State != NotePending || noteState(t, s, held).State != NoteHeld {
		t.Fatal("UnknownSending moved a row that wasn't sending")
	}

	failed := note(t, s, 1, "d", NotePending, 0)
	if err := StartNote(s.DB, failed, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := FinishNote(s.DB, failed, 1, NoteResult{Err: "x"}, 1, 900); err != nil {
		t.Fatal(err)
	}
	problems, err := NotifyProblems(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, p := range problems {
		ids = append(ids, p.ID)
	}
	if !slices.Equal(ids, []int64{sending, failed}) {
		t.Fatalf("problems %v, want %d and %d", ids, sending, failed)
	}
	for _, id := range ids {
		if err := ResendNote(s.DB, id, 9); err != nil {
			t.Fatal(err)
		}
		if r := noteState(t, s, id); r.State != NotePending || r.Attempts != 0 || r.NextAt != 9 {
			t.Fatalf("resent %+v", r)
		}
	}
	if problems, err := NotifyProblems(s.DB); err != nil || len(problems) != 0 {
		t.Fatalf("problems after resend %v, %v", problems, err)
	}
}

// A digest marks every listed held row digested with its id in one
// transaction, and a bad id leaves everything as it was.
func TestOutboxDigest(t *testing.T) {
	s := open(t)
	a := note(t, s, 1, "a", NoteHeld, 1)
	b := note(t, s, 1, "b", NoteHeld, 1)
	other := note(t, s, 1, "c", NoteHeld, 2)
	pending := note(t, s, 1, "d", NotePending, 1)
	held, err := HeldNotes(s.DB, 1)
	if err != nil || len(held) != 2 || held[0].ID != a || held[1].ID != b {
		t.Fatalf("held %+v, %v, want %d and %d", held, err, a, b)
	}

	digest := OutboxRow{Key: "digest:1:2", WorkspaceID: 1, Kind: "digest", Body: "{}"}
	for _, bad := range [][]int64{nil, {a, other}, {a, pending}, {a, 99}} {
		if _, err := s.Digest(2, digest, bad); err == nil {
			t.Fatalf("digest of %v went through", bad)
		}
		if noteState(t, s, a).State != NoteHeld {
			t.Fatalf("a refused digest of %v moved note %d", bad, a)
		}
	}
	if _, err := GetNote(s.DB, pending+1); err == nil {
		t.Fatal("a refused digest left its row")
	}

	id, err := s.Digest(2, digest, []int64{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if r := noteState(t, s, id); r.State != NotePending || r.Kind != "digest" || r.WorkspaceID != 1 {
		t.Fatalf("digest row %+v", r)
	}
	for _, h := range []int64{a, b} {
		if r := noteState(t, s, h); r.State != NoteDigested || r.DigestID != id {
			t.Fatalf("held row %+v, want digested into %d", r, id)
		}
	}
	if r := noteState(t, s, other); r.State != NoteHeld {
		t.Fatal("another workspace's held row moved")
	}
	if _, err := s.Digest(3, digest, []int64{other}); err == nil {
		t.Fatal("a second digest with the same key went in")
	}
}
