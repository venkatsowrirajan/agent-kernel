package store

import (
	"path/filepath"
	"testing"
)

func TestAttentionRecordOnce(t *testing.T) {
	s := open(t)
	a, added, err := RecordAttention(s.DB, 1, "question:1", "l1", "question", "")
	if err != nil || !added {
		t.Fatalf("first record: %d %v %v", a, added, err)
	}
	again, added, err := RecordAttention(s.DB, 2, "question:1", "l1", "question", "")
	if err != nil || added || again != a {
		t.Fatalf("second record of the same key: %d %v %v", again, added, err)
	}
	b, _, _ := RecordAttention(s.DB, 3, "dead:7:3", "", "dead", "")
	if max, _ := MaxAttention(s.DB); max != b || b <= a {
		t.Fatalf("max %d, ids %d %d", max, a, b)
	}
	got, err := AttentionBetween(s.DB, a, b)
	if err != nil || len(got) != 1 || got["dead:7:3"] != b {
		t.Fatalf("between %d and %d: %v %v", a, b, got, err)
	}
}

func TestLastMove(t *testing.T) {
	s := open(t)
	Audit(s.DB, AuditRow{At: 1, Actor: "kernel", LaneID: "l1", Action: "launch", Before: "queued", After: "running"})
	Audit(s.DB, AuditRow{At: 2, Actor: "kernel", LaneID: "l1", Action: "nudge", Before: "running", After: "running"})
	rows, _ := AuditLog(s.DB, "l1", 2)
	if id, err := LastMove(s.DB, "l1"); err != nil || id != rows[1].ID {
		t.Fatalf("last move %d %v, want %d", id, err, rows[1].ID)
	}
	if id, _ := LastMove(s.DB, "nope"); id != 0 {
		t.Fatalf("unknown lane: %d", id)
	}
	// LastMoveAt skips rows that didn't change the state, like the nudge.
	if id, at, err := LastMoveAt(s.DB, "l1"); err != nil || id != rows[1].ID || at != 1 {
		t.Fatalf("last move at: %d %d %v, want %d at 1", id, at, err, rows[1].ID)
	}
	if id, at, err := LastMoveAt(s.DB, "nope"); err != nil || id != 0 || at != 0 {
		t.Fatalf("unknown lane: %d %d %v", id, at, err)
	}
}

// Items recorded before cleared_at existed get -1 when it is added, and
// ClearAttention leaves them so. An open item clears once, at its first
// clear without its key.
func TestAttentionClearedAt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ak.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordAttention(s.DB, 1, "old", "", "dead", ""); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"DROP INDEX attention_open", "ALTER TABLE attention DROP COLUMN cleared_at"} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, k := range []string{"open", "gone"} {
		if _, _, err := RecordAttention(s.DB, 2, k, "", "dead", "housekeeping"); err != nil {
			t.Fatal(err)
		}
	}
	cleared := func() string {
		t.Helper()
		var got string
		if err := s.DB.QueryRow(`SELECT group_concat(key || '=' || cleared_at, ' ') FROM (SELECT * FROM attention ORDER BY id)`).
			Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := cleared(); got != "old=-1 open=0 gone=0" {
		t.Fatalf("after upgrade: %s", got)
	}
	for _, now := range []int64{5, 9} {
		if err := ClearAttention(s.DB, now, []string{"open"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := cleared(); got != "old=-1 open=0 gone=5" {
		t.Fatalf("after clearing: %s", got)
	}
	// With nothing open, every open item clears.
	if err := ClearAttention(s.DB, 12, nil); err != nil {
		t.Fatal(err)
	}
	if got := cleared(); got != "old=-1 open=12 gone=5" {
		t.Fatalf("after clearing with nothing open: %s", got)
	}
}
