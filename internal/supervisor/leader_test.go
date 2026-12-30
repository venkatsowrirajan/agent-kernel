package supervisor

import (
	"fmt"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// leaderRows are the audit rows with action after row mark.
func leaderRows(t *testing.T, q store.Q, mark int64, action string) []store.AuditRow {
	t.Helper()
	rows, err := store.AuditSince(q, mark, action)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// maxID is the newest id in table, 0 for none.
func maxID(t *testing.T, q store.Q, table string) int64 {
	t.Helper()
	var id int64
	if err := q.QueryRow(`SELECT coalesce(max(id), 0) FROM ` + table).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// edit changes the closed supervisor's database, as another process or a
// reboot would between two leaders.
func (e *env) edit(stmts ...string) {
	e.t.Helper()
	s, err := store.Open(DBPath(e.cfg.Home))
	if err != nil {
		e.t.Fatal(err)
	}
	defer s.Close()
	for _, q := range stmts {
		if _, err := s.DB.Exec(q); err != nil {
			e.t.Fatal(err)
		}
	}
}

// Every leader start says why the last leader went away and what the new
// one found: one leader_acquired row, from the old epoch to the new.
func TestLeaderAcquired(t *testing.T) {
	// Another process took the lock: what tells this start from a restart
	// in place.
	other := `UPDATE leader SET pid_start = 'another process'`
	unreleased := `DELETE FROM audit WHERE action = 'leader_released'`
	for _, tc := range []struct {
		cause string
		edits []string
	}{
		{"restart", nil},
		{"stop", []string{other}},
		{"reboot", []string{other, unreleased, `UPDATE leader SET boot_id = 'another boot'`}},
		{"crash", []string{other, unreleased}},
	} {
		t.Run(tc.cause, func(t *testing.T) {
			e := newEnv(t, hooked, nil)
			if rows := leaderRows(t, e.sv.S.DB, 0, "leader_acquired"); len(rows) != 1 || rows[0].Before != "0" ||
				rows[0].After != "1" || rows[0].Detail != "first: down 0s, adopted 0, lost 0, orphaned 0" {
				t.Fatalf("first start: %+v", rows)
			}
			e.tick()
			mark := maxID(t, e.sv.S.DB, "audit")
			e.sv.Close()
			e.clk.Add(90)
			e.edit(tc.edits...)
			e.openAgain()
			rows := leaderRows(t, e.sv.S.DB, mark, "leader_acquired")
			if want := tc.cause + ": down 90s, adopted 0, lost 0, orphaned 0"; len(rows) != 1 ||
				rows[0].Before != "1" || rows[0].After != "2" || rows[0].Detail != want {
				t.Fatalf("leader_acquired rows %+v, want one from 1 to 2 with %q", rows, want)
			}
		})
	}
}

// The run counts in leader_acquired are what the reconcile wrote.
func TestLeaderAcquiredCounts(t *testing.T) {
	e := newEnv(t, hooked, nil)
	adopted, lost, orphan := e.submit("adopted"), e.submit("lost"), e.submit("orphan")
	e.tick()
	e.want(adopted, "running")
	auditMark, eventMark := maxID(t, e.sv.S.DB, "audit"), maxID(t, e.sv.S.DB, "events")
	e.sv.Close()
	for _, r := range e.ad.Launches() {
		if r.Spec.LaneID == lost {
			crash(t, r)
		}
	}
	e.clk.Add(30)
	e.edit(`UPDATE leader SET pid_start = 'another process'`, `DELETE FROM audit WHERE action = 'leader_released'`,
		fmt.Sprintf(`UPDATE lanes SET state = 'parked' WHERE id = '%s'`, orphan))
	e.openAgain()
	count := func(q string, args ...any) int {
		var n int
		if err := e.sv.S.DB.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	audits := func(action string) int {
		return count(`SELECT count(*) FROM audit WHERE id > ? AND action = ?`, auditMark, action)
	}
	exited := count(`SELECT count(*) FROM events WHERE id > ? AND type = 'kernel.run_exited'`, eventMark)
	want := fmt.Sprintf("crash: down 30s, adopted %d, lost %d, orphaned %d", audits("adopt"), exited,
		audits("orphan_exit"))
	if want != "crash: down 30s, adopted 1, lost 1, orphaned 1" {
		t.Fatalf("reconcile wrote %s, want one of each", want)
	}
	rows := leaderRows(t, e.sv.S.DB, auditMark, "leader_acquired")
	if len(rows) != 1 || rows[0].Detail != want {
		t.Fatalf("leader_acquired %+v, want %q", rows, want)
	}
}

// A clean stop records itself, and a leader a newer one fenced does not.
func TestLeaderReleased(t *testing.T) {
	e := newEnv(t, hooked, nil)
	e.clk.Add(5)
	e.reopen()
	rows := leaderRows(t, e.sv.S.DB, 0, "leader_released")
	if len(rows) != 1 || rows[0].After != "1" || rows[0].Before != "1" || rows[0].At != 1005 {
		t.Fatalf("leader_released after a clean stop: %+v", rows)
	}
	if _, err := store.BumpEpoch(e.sv.S.DB, store.Leader{PID: 1}); err != nil {
		t.Fatal(err)
	}
	e.sv.Close()
	s, err := store.Open(DBPath(e.cfg.Home))
	if err != nil {
		t.Fatal(err)
	}
	rows = leaderRows(t, s.DB, 0, "leader_released")
	s.Close()
	if len(rows) != 1 {
		t.Fatalf("a fenced leader recorded a release: %+v", rows)
	}
	e.openAgain()
}
