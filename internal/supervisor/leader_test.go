package supervisor

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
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
		// The last leader ran a build that recorded no leader starts, so
		// nothing says why it went away.
		// Its clean stop stays, so the new row's id comes after the mark.
		{"first", []string{other, `DELETE FROM audit WHERE action = 'leader_acquired'`}},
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

// noSessions is a harness whose session list fails, so Open fails at
// reconcile.
type noSessions struct{ *stub.Adapter }

func (noSessions) Sessions() ([]string, error) { return nil, errors.New("no session list") }

// A start that fails after bumping the epoch is not a clean stop: the start
// after it reads as a crash.
func TestLeaderFailedStartNotReleased(t *testing.T) {
	e := newEnv(t, hooked, nil)
	e.sv.Close()
	e.cfg.Adapter = noSessions{e.ad}
	if _, err := Open(e.cfg); err == nil || !strings.Contains(err.Error(), "no session list") {
		t.Fatalf("Open with no session list: %v", err)
	}
	e.cfg.Adapter = e.ad
	e.edit(`UPDATE leader SET pid_start = 'another process'`)
	e.clk.Add(90)
	e.openAgain()
	rows := leaderRows(t, e.sv.S.DB, 0, "leader_acquired")
	if len(rows) != 2 || rows[1].Before != "2" || rows[1].After != "3" || !strings.HasPrefix(rows[1].Detail, "crash: ") {
		t.Fatalf("leader_acquired rows %+v, want the start after the failed one read as a crash from 2 to 3", rows)
	}
	if rows := leaderRows(t, e.sv.S.DB, 0, "leader_released"); len(rows) != 1 || rows[0].After != "1" {
		t.Fatalf("leader_released rows %+v, want only the first leader's", rows)
	}
}
