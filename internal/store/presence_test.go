package store

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestPresenceSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ak.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := GetPresence(s.DB, 0); err != nil || p != (Presence{Mode: Present}) {
		t.Fatalf("fresh home: %+v %v", p, err)
	}
	want := Presence{Mode: Away, Since: 100, AuditMark: 7, Instructions: "  say yes to lint fixes\n ",
		ExpectedReturn: "2026-12-19T10:00:00Z", Session: "session-one"}
	if err := StartAway(s.DB, &want); err != nil {
		t.Fatal(err)
	}
	if err := SetPresence(s.DB, want); err != nil {
		t.Fatal(err)
	}
	if err := SetPresence(s.DB, Presence{Mode: Quiet, Since: 200}); err != nil {
		t.Fatal(err)
	}
	if err := SetPresence(s.DB, want); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if p, err := GetPresence(s.DB, 0); err != nil || p != want {
		t.Fatalf("after reopen: %+v %v", p, err)
	}
}

func TestSeenPerUser(t *testing.T) {
	s := open(t)
	if seen, err := GetSeen(s.DB, "ann"); err != nil || seen != (Seen{}) {
		t.Fatalf("never seen: %+v %v", seen, err)
	}
	MarkSeen(s.DB, "ann", 10, 3)
	MarkSeen(s.DB, "bo", 20, 5)
	MarkSeen(s.DB, "ann", 30, 9)
	if seen, _ := GetSeen(s.DB, "ann"); seen != (Seen{At: 30, AuditMark: 9}) {
		t.Fatalf("ann: %+v", seen)
	}
	if seen, _ := GetSeen(s.DB, "bo"); seen != (Seen{At: 20, AuditMark: 5}) {
		t.Fatalf("bo: %+v", seen)
	}
}

func TestMovesSince(t *testing.T) {
	s := open(t)
	if m, err := MaxAudit(s.DB); err != nil || m != 0 {
		t.Fatalf("empty max: %d %v", m, err)
	}
	add := func(at int64, laneID, action, before, after string) {
		t.Helper()
		if err := Audit(s.DB, AuditRow{At: at, Actor: "kernel", LaneID: laneID, Action: action, Before: before, After: after}); err != nil {
			t.Fatal(err)
		}
	}
	add(10, "l1", "launch", "queued", "running")
	mark, _ := MaxAudit(s.DB)
	add(20, "l1", "nudge", "running", "running")
	add(30, "l2", "launch", "queued", "running")
	add(40, "l1", "verify_pass", "running", "done")
	add(50, "", "sweep", "", "x")
	add(60, "l2", "fail", "running", "failed")

	moves, err := MovesSince(s.DB, mark)
	if err != nil || len(moves) != 2 {
		t.Fatalf("moves: %+v %v", moves, err)
	}
	if moves[0].LaneID != "l1" || moves[0].After != "done" || moves[1].LaneID != "l2" || moves[1].After != "failed" {
		t.Fatalf("want l1 done then l2 failed: %+v", moves)
	}
	if b, _ := AuditBefore(s.DB, 30); b != mark+2 {
		t.Fatalf("audit before 30: %d, want %d", b, mark+2)
	}
	if b, _ := AuditBefore(s.DB, 5); b != 0 {
		t.Fatalf("audit before anything: %d", b)
	}
	if moves, _ := MovesSince(s.DB, mark+5); len(moves) != 0 {
		t.Fatalf("nothing after the last row: %+v", moves)
	}
}

// MovesSince takes each lane's highest id, MovesBetween its newest time and
// then highest id, inside an inclusive window.
func TestMovesBetweenAndSinceChooseDifferently(t *testing.T) {
	s := open(t)
	add := func(at int64, laneID, before, after string) {
		t.Helper()
		if err := Audit(s.DB, AuditRow{At: at, Actor: "kernel", LaneID: laneID, Action: "move", Before: before, After: after}); err != nil {
			t.Fatal(err)
		}
	}
	add(10, "edge-from", "queued", "running")
	add(30, "l1", "running", "done")
	add(20, "l1", "done", "failed") // recorded later with an earlier time
	add(25, "tie", "queued", "running")
	add(25, "tie", "running", "parked")
	add(40, "edge-to", "queued", "running")
	add(9, "before", "queued", "running")
	add(41, "after", "queued", "running")

	got := func(moves []AuditRow, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range moves {
			out = append(out, m.LaneID+":"+m.After)
		}
		return out
	}
	between := got(MovesBetween(s.DB, 10, 40))
	if want := []string{"edge-from:running", "l1:done", "tie:parked", "edge-to:running"}; !slices.Equal(between, want) {
		t.Fatalf("between: %v, want %v", between, want)
	}
	since := got(MovesSince(s.DB, 0))
	if want := []string{"edge-from:running", "l1:failed", "tie:parked", "edge-to:running", "before:running",
		"after:running"}; !slices.Equal(since, want) {
		t.Fatalf("since: %v, want %v", since, want)
	}
}

func TestAnsweredSince(t *testing.T) {
	s := open(t)
	for _, l := range []string{"l1", "l2", "l3"} {
		InsertDecision(s.DB, &Decision{LaneID: l, Question: "q " + l, CreatedAt: 1})
	}
	CloseDecisions(s.DB, 5, "l1", "old answer")
	CloseDecisions(s.DB, 20, "l2", "new answer")
	CloseDecisions(s.DB, 25, "l3", "") // withdrawn
	got, err := AnsweredSince(s.DB, 10)
	if err != nil || len(got) != 1 || got[0].LaneID != "l2" || got[0].Answer != "new answer" {
		t.Fatalf("answered since 10: %+v %v", got, err)
	}
}

// A database from before presence modes gains the tables on open.
func TestPresenceTablesOnOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ak.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DROP TABLE presence; DROP TABLE seen`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if p, err := GetPresence(s.DB, 0); err != nil || p.Mode != Present {
		t.Fatalf("%+v %v", p, err)
	}
	if err := MarkSeen(s.DB, "ann", 1, 1); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyAwayMandateUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ak.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	words := "  Say hi.\nRetry flaky lanes once.  "
	if _, err := s.DB.Exec(`DROP TABLE presence;
		CREATE TABLE presence (id INTEGER PRIMARY KEY, mode TEXT, since INTEGER, audit_mark INTEGER, instructions TEXT);
		INSERT INTO presence VALUES (1, 'away', 100, 7, ?)`, words); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := GetPresence(s.DB, 0)
	if err != nil || p.Instructions != words || p.Since != 100 || p.AuditMark != 7 || p.AwayID == 0 {
		t.Fatalf("legacy presence: %+v, %v", p, err)
	}
	ms, err := AwayMandates(s.DB, 0, 90, 110)
	if err != nil || len(ms) != 1 || ms[0].Words != words {
		t.Fatalf("legacy mandate: %+v, %v", ms, err)
	}
}

// Each workspace keeps its own mode, mandate and actions.
func TestPresencePerWorkspace(t *testing.T) {
	s := open(t)
	work := Presence{Workspace: 7, Mode: Away, Since: 100, Instructions: "Merge green work PRs."}
	if err := StartAway(s.DB, &work); err != nil {
		t.Fatal(err)
	}
	if err := SetPresence(s.DB, work); err != nil {
		t.Fatal(err)
	}
	if err := SetPresence(s.DB, Presence{Workspace: 0, Mode: Quiet, Since: 90}); err != nil {
		t.Fatal(err)
	}
	if p, err := GetPresence(s.DB, 7); err != nil || p != work {
		t.Fatalf("work: %+v %v, want %+v", p, err, work)
	}
	if p, err := GetPresence(s.DB, 8); err != nil || p != (Presence{Workspace: 8, Mode: Present}) {
		t.Fatalf("oss: %+v %v", p, err)
	}
	if p, err := GetPresence(s.DB, 0); err != nil || p.Mode != Quiet {
		t.Fatalf("default: %+v %v", p, err)
	}
	modes, err := Presences(s.DB)
	if err != nil || len(modes) != 2 || ModeIn(modes, 7) != Away || ModeIn(modes, 0) != Quiet || ModeIn(modes, 8) != Present {
		t.Fatalf("Presences: %+v %v", modes, err)
	}
	if err := RecordAwayAction(s.DB, 110, AwayAction{Workspace: 8, Action: "merged", Mandate: "Merge green work PRs."}); err == nil {
		t.Fatal("oss recorded an action under work's mandate")
	}
	if err := RecordAwayAction(s.DB, 110, AwayAction{Workspace: 7, Action: "merged", Mandate: "Merge green work PRs."}); err != nil {
		t.Fatal(err)
	}
	for ws, want := range map[int64]int{7: 1, 8: 0, -1: 1} {
		actions, err := AwayActions(s.DB, ws, 0, 120)
		if err != nil || len(actions) != want || want > 0 && actions[0].Workspace != 7 {
			t.Errorf("actions in %d: %+v %v", ws, actions, err)
		}
		ms, err := AwayMandates(s.DB, ws, 0, 120)
		if err != nil || len(ms) != want || want > 0 && ms[0].Words != work.Instructions {
			t.Errorf("mandates in %d: %+v %v", ws, ms, err)
		}
	}
}
