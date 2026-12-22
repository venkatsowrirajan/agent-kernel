package store

import (
	"fmt"
	"path/filepath"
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
