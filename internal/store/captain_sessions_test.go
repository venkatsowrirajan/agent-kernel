package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestCaptainSessionsBounded(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if cs, err := LatestCaptainSession(s.DB); err != nil || cs != nil {
		t.Fatalf("fresh home: %+v %v", cs, err)
	}
	for i := range MaxCaptainSessions + 5 {
		cs := CaptainSession{Harness: "copilot", SessionID: fmt.Sprintf("s%d", i), Cwd: "/w", PID: 10, PIDStart: "1"}
		if err := TouchCaptainSession(s.DB, cs, int64(100+i)); err != nil {
			t.Fatal(err)
		}
	}
	// The same session after a server restart keeps its row and bound_at.
	again := CaptainSession{Harness: "copilot", SessionID: "s10", Cwd: "/w2", PID: 11, PIDStart: "2"}
	if err := TouchCaptainSession(s.DB, again, 500); err != nil {
		t.Fatal(err)
	}
	// Sessions without an id get a row per server process.
	for _, pid := range []int{20, 20, 21} {
		cs := CaptainSession{Harness: "unknown", Cwd: "/w", PID: pid, PIDStart: "3"}
		if err := TouchCaptainSession(s.DB, cs, int64(600+pid)); err != nil {
			t.Fatal(err)
		}
	}
	var n, noID int
	if err := s.DB.QueryRow(`SELECT COUNT(*), COALESCE(SUM(harness_session_id = ''), 0) FROM captain_sessions`).
		Scan(&n, &noID); err != nil || n != MaxCaptainSessions || noID != 2 {
		t.Fatalf("rows %d, without id %d, %v", n, noID, err)
	}
	var old int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM captain_sessions WHERE harness_session_id IN ('s0','s1','s2','s3','s4','s5','s6')`).
		Scan(&old); err != nil || old != 0 {
		t.Fatalf("oldest sessions kept: %d %v", old, err)
	}
	var re CaptainSession
	if err := s.DB.QueryRow(`SELECT pid, cwd, bound_at, seen_at FROM captain_sessions WHERE harness_session_id = 's10'`).
		Scan(&re.PID, &re.Cwd, &re.BoundAt, &re.SeenAt); err != nil ||
		re != (CaptainSession{PID: 11, Cwd: "/w2", BoundAt: 110, SeenAt: 500}) {
		t.Fatalf("restarted session: %+v %v", re, err)
	}
	if cs, err := LatestCaptainSession(s.DB); err != nil || cs.PID != 21 || cs.SessionID != "" {
		t.Fatalf("latest: %+v %v", cs, err)
	}
}

func TestBindCaptainSession(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	live := map[int]string{10: "a", 20: "b"}
	alive := func(pid int, start string) bool { return start != "" && live[pid] == start }
	first := CaptainSession{Harness: "claude-code", SessionID: "one", Cwd: "/w", PID: 10, PIDStart: "a"}
	second := CaptainSession{Harness: "copilot", SessionID: "two", Cwd: "/x", PID: 20, PIDStart: "b"}
	bind := func(cs CaptainSession, id, now int64) *CaptainSession {
		t.Helper()
		var h *CaptainSession
		if err := s.Tx(func(tx *sql.Tx) error {
			var err error
			h, err = BindCaptainSession(tx, cs, id, now, alive)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return h
	}
	bound := func(cs CaptainSession) int64 {
		t.Helper()
		got, err := GetCaptainSession(s.DB, cs)
		if err != nil || got == nil {
			t.Fatalf("%s: %+v %v", cs.SessionID, got, err)
		}
		return got.WorkspaceID
	}
	if h := bind(first, 3, 100); h != nil || bound(first) != 3 {
		t.Fatalf("first bind: holder %+v, bound %d", h, bound(first))
	}
	// A second live session is refused, and nothing changes.
	if h := bind(second, 3, 110); h == nil || h.SessionID != "one" || h.PID != 10 || h.Cwd != "/w" {
		t.Fatalf("second bind not refused with the holder: %+v", h)
	}
	if bound(first) != 3 {
		t.Fatal("refused bind moved the first session's binding")
	}
	if got, _ := GetCaptainSession(s.DB, second); got != nil {
		t.Fatalf("refused bind recorded the session: %+v", got)
	}
	// The same harness session coming back in a new process rebinds.
	resumed := first
	resumed.PID, resumed.PIDStart = 11, "c"
	live[11] = "c"
	if h := bind(resumed, 3, 120); h != nil || bound(first) != 3 {
		t.Fatalf("resume refused by its own row: %+v", h)
	}
	// Its pid reused by another process doesn't hold the binding.
	live[11] = "d"
	if h := bind(second, 3, 130); h != nil || bound(second) != 3 || bound(first) != 0 {
		t.Fatalf("dead holder kept the binding: %+v, first %d second %d", h, bound(first), bound(second))
	}
	// A stale row doesn't hold it either, even with its process alive.
	if h := bind(first, 3, 130+CaptainStale+1); h != nil || bound(first) != 3 || bound(second) != 0 {
		t.Fatalf("stale holder kept the binding: %+v", h)
	}
	// Binding 0 unbinds, and touching keeps the binding.
	if err := TouchCaptainSession(s.DB, first, 2000); err != nil || bound(first) != 3 {
		t.Fatalf("touch dropped the binding: %v", err)
	}
	if h := bind(first, 0, 2001); h != nil || bound(first) != 0 {
		t.Fatalf("unbind: %+v %d", h, bound(first))
	}
	var null int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM captain_sessions WHERE workspace_id IS NULL`).Scan(&null); err != nil || null != 2 {
		t.Fatalf("unbound rows %d, want NULL workspace_id on both: %v", null, err)
	}
}

func TestStowState(t *testing.T) {
	s := open(t)
	cs := CaptainSession{Harness: "claude", SessionID: "c1", Cwd: "/w", PID: 10, PIDStart: "1"}
	if err := TouchCaptainSession(s.DB, cs, 100); err != nil {
		t.Fatal(err)
	}
	row, err := CaptainSessionRow(s.DB, cs)
	if err != nil || row == 0 {
		t.Fatalf("CaptainSessionRow = %d, %v", row, err)
	}
	if st, err := GetStowState(s.DB, row); err != nil || st != (StowState{}) {
		t.Fatalf("fresh session: %+v, %v; want no stow state", st, err)
	}
	if err := SetWhereWeWere(s.DB, row, "Reviewing PR 497; the user wants the store first.", 200); err != nil {
		t.Fatal(err)
	}
	if err := SetStowMark(s.DB, row, 4096); err != nil {
		t.Fatal(err)
	}
	// One record per session: the next stow replaces it.
	full := strings.Repeat("x", MaxWhereWeWere)
	if err := SetWhereWeWere(s.DB, row, full, 300); err != nil {
		t.Fatal(err)
	}
	if err := SetWhereWeWere(s.DB, row, full+"x", 400); !errors.Is(err, ErrWhereWeWereSize) {
		t.Fatalf("a record over %d bytes = %v; want ErrWhereWeWereSize", MaxWhereWeWere, err)
	}
	// A later touch of the session leaves its stow state alone.
	if err := TouchCaptainSession(s.DB, cs, 500); err != nil {
		t.Fatal(err)
	}
	if st, err := GetStowState(s.DB, row); err != nil || st != (StowState{WhereWeWere: full, SavedAt: 300, Mark: 4096}) {
		t.Fatalf("GetStowState = %+v, %v", st, err)
	}
	if err := SetStowMark(s.DB, 999, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetStowMark of a gone row = %v; want ErrNotFound", err)
	}
	if _, err := GetStowState(s.DB, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetStowState of a gone row = %v; want ErrNotFound", err)
	}
}
