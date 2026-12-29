package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestCaptainMessages(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, err := AddCaptainMessage(s.DB, "first", 10)
	if err != nil {
		t.Fatal(err)
	}
	b, err := AddCaptainMessage(s.DB, "second", 20)
	if err != nil {
		t.Fatal(err)
	}
	if err := ReplyCaptainMessage(s.DB, a, "done", 30); err != nil {
		t.Fatal(err)
	}
	if err := ReplyCaptainMessage(s.DB, a, "again", 40); !errors.Is(err, ErrReplied) {
		t.Fatalf("second reply: %v, want ErrReplied", err)
	}
	if err := ReplyCaptainMessage(s.DB, 99, "x", 40); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such message: %v, want ErrNotFound", err)
	}
	open, err := OpenCaptainMessages(s.DB)
	if err != nil || len(open) != 1 || open[0].ID != b || open[0].Text != "second" {
		t.Fatalf("open = %+v, %v", open, err)
	}
	recent, err := RecentCaptainMessages(s.DB, 5)
	if err != nil || len(recent) != 2 || recent[0].ID != b || recent[1].Reply != "done" || recent[1].RepliedAt != 30 {
		t.Fatalf("recent = %+v, %v", recent, err)
	}
	// An id is never reused, even after the newest row goes: an attention
	// key names it.
	if _, err := s.DB.Exec(`DELETE FROM captain_messages WHERE id = ?`, b); err != nil {
		t.Fatal(err)
	}
	if c, err := AddCaptainMessage(s.DB, "third", 50); err != nil || c <= b {
		t.Fatalf("id after delete = %d, %v; want above %d", c, err, b)
	}
}

func TestCaptainWatch(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cs := CaptainSession{Harness: "claude-code", SessionID: "s1", Cwd: "/w", PID: 5, PIDStart: "1"}
	if id, err := CaptainSessionRow(s.DB, cs); err != nil || id != 0 {
		t.Fatalf("row before touch = %d, %v", id, err)
	}
	if err := TouchCaptainSession(s.DB, cs, 100); err != nil {
		t.Fatal(err)
	}
	id, err := CaptainSessionRow(s.DB, cs)
	if err != nil || id == 0 {
		t.Fatalf("row = %d, %v", id, err)
	}
	old := CaptainWatch{Session: id, PID: 7, PIDStart: "a", Started: 100, Deadline: 200}
	if err := StartWatch(s.DB, old); err != nil {
		t.Fatal(err)
	}
	if ws, err := CaptainWatches(s.DB, 150); err != nil || len(ws) != 1 || ws[0] != old {
		t.Fatalf("watches = %+v, %v", ws, err)
	}
	if ws, err := CaptainWatches(s.DB, 200); err != nil || len(ws) != 0 {
		t.Fatalf("watches past the deadline = %+v, %v", ws, err)
	}
	// A second watch of the session overlaps it, and whichever ends first
	// leaves the other's row alone.
	newer := CaptainWatch{Session: id, PID: 8, PIDStart: "b", Started: 120, Deadline: 300}
	if err := StartWatch(s.DB, newer); err != nil {
		t.Fatal(err)
	}
	if ws, err := CaptainWatches(s.DB, 150); err != nil || len(ws) != 2 || ws[0] != newer || ws[1] != old {
		t.Fatalf("overlapping watches = %+v, %v", ws, err)
	}
	if err := EndWatch(s.DB, old); err != nil {
		t.Fatal(err)
	}
	if ws, err := CaptainWatches(s.DB, 150); err != nil || len(ws) != 1 || ws[0] != newer {
		t.Fatalf("watches after the old one ended = %+v, %v", ws, err)
	}
	// A watch starting drops the rows past their deadline, as a killed
	// watch leaves.
	gone := CaptainWatch{Session: id, PID: 9, PIDStart: "c", Started: 130, Deadline: 140}
	if err := StartWatch(s.DB, gone); err != nil {
		t.Fatal(err)
	}
	if err := StartWatch(s.DB, CaptainWatch{Session: id, PID: 10, PIDStart: "d", Started: 150, Deadline: 160}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM captain_watches WHERE pid = 9`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired row kept: %d %v", n, err)
	}
	if err := EndWatch(s.DB, CaptainWatch{Session: id, PID: 10, PIDStart: "d"}); err != nil {
		t.Fatal(err)
	}
	if err := EndWatch(s.DB, newer); err != nil {
		t.Fatal(err)
	}
	if ws, err := CaptainWatches(s.DB, 150); err != nil || len(ws) != 0 {
		t.Fatalf("watches after it ended = %+v, %v", ws, err)
	}
}

func TestCaptainMessageWorkspace(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, ws := range []int64{NoWorkspace, 0, 7} {
		if _, err := AddCaptainMessageIn(s.DB, "hi", ws, 10); err != nil {
			t.Fatal(err)
		}
	}
	open, err := OpenCaptainMessages(s.DB)
	if err != nil || len(open) != 3 {
		t.Fatalf("open = %+v, %v", open, err)
	}
	for i, want := range []int64{NoWorkspace, 0, 7} {
		if open[i].WorkspaceID != want {
			t.Errorf("message %d stamped %d, want %d", i, open[i].WorkspaceID, want)
		}
	}
}

// TestClearCaptainMessages clears a workspace's view and then the
// unfiltered one: only replied messages go, and the rows stay.
func TestClearCaptainMessages(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	add := func(text string, ws int64, reply bool) int64 {
		t.Helper()
		id, err := AddCaptainMessageIn(s.DB, text, ws, 10)
		if err == nil && reply {
			err = ReplyCaptainMessage(s.DB, id, "ok", 20)
		}
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	all := add("all, replied", NoWorkspace, true)
	ws2 := add("ws 2, replied", 2, true)
	ws3 := add("ws 3, replied", 3, true)
	open := add("ws 2, waiting", 2, false)
	add("all, replied after the page showed it", NoWorkspace, true)
	shown := func() (texts []string) {
		t.Helper()
		ms, err := ShownCaptainMessages(s.DB, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range ms {
			texts = append(texts, m.Text)
		}
		return texts
	}
	if n, err := ClearCaptainMessages(s.DB, 2, nil, 30); err != nil || n != 0 {
		t.Fatalf("clear nothing = %d, %v; want 0", n, err)
	}
	// ws 3's message is outside ws 2's view and the waiting one has no
	// reply, so only the two the page showed answered go.
	if n, err := ClearCaptainMessages(s.DB, 2, []int64{all, ws2, ws3, open}, 30); err != nil || n != 2 {
		t.Fatalf("clear ws 2 = %d, %v; want 2", n, err)
	}
	if got := fmt.Sprint(shown()); got != "[all, replied after the page showed it ws 2, waiting ws 3, replied]" {
		t.Fatalf("shown after clearing ws 2 = %s", got)
	}
	if n, err := ClearCaptainMessages(s.DB, NoWorkspace, []int64{ws3}, 40); err != nil || n != 1 {
		t.Fatalf("clear all = %d, %v; want 1", n, err)
	}
	if got := fmt.Sprint(shown()); got != "[all, replied after the page showed it ws 2, waiting]" {
		t.Fatalf("shown after clearing all = %s", got)
	}
	if o, err := OpenCaptainMessages(s.DB); err != nil || len(o) != 1 || o[0].ID != open {
		t.Fatalf("open = %+v, %v", o, err)
	}
	if r, err := RecentCaptainMessages(s.DB, 10); err != nil || len(r) != 5 {
		t.Fatalf("recent = %d rows, %v; want all 5 kept", len(r), err)
	}
}
