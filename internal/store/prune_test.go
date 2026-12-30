package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// pruneFixture holds two lanes, one open and one closed, and two runs of the
// open lane, one exited and one live.
type pruneFixture struct {
	s            *Store
	exited, live int64
	n            int // rows made, for unique dedup keys
}

func newPruneFixture(t *testing.T) *pruneFixture {
	t.Helper()
	s := open(t)
	for _, l := range []Lane{{ID: "open", Pack: "dev", State: "running"}, {ID: "shut", Pack: "dev", State: "closed"}} {
		if err := InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
	}
	f := &pruneFixture{s: s}
	for i, phase := range []string{PhaseExited, PhaseLive} {
		r := &Run{LaneID: "open", Incarnation: i + 1, Token: fmt.Sprint("tok", i), Phase: phase}
		if err := InsertRun(s.DB, r); err != nil {
			t.Fatal(err)
		}
		if phase == PhaseExited {
			f.exited = r.ID
		} else {
			f.live = r.ID
		}
	}
	return f
}

// event inserts a hook event of run at now with status.
func (f *pruneFixture) event(t *testing.T, now int64, typ string, run int64, status string) int64 {
	t.Helper()
	id, _, err := InsertEvent(f.s.DB, now, NewEvent{Source: "hook", Type: typ, LaneID: "open", RunID: run,
		DedupKey: fmt.Sprintf("hook:%d:%d", run, f.next())})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.DB.Exec(`UPDATE events SET status = ? WHERE id = ?`, status, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// timer arms a timer of lane and run at now and fires it, so its
// "timer:<id>" event is in events, as FireDueTimers leaves it.
func (f *pruneFixture) timer(t *testing.T, now int64, lane string, run int64) int64 {
	t.Helper()
	key := fmt.Sprint("t:", f.next())
	if err := ArmTimer(f.s.DB, now, NewTimer{FireAt: now, Type: "x", LaneID: lane, RunID: run, DedupKey: key}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.FireDueTimers(now); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := f.s.DB.QueryRow(`SELECT id FROM timers WHERE dedup_key = ?`, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	// Handled, as the supervisor would.
	if _, err := f.s.DB.Exec(`UPDATE events SET status = 'done' WHERE dedup_key = ?`, fmt.Sprint("timer:", id)); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *pruneFixture) next() int { f.n++; return f.n }

func (f *pruneFixture) ids(t *testing.T, table string) []int64 {
	t.Helper()
	rows, err := f.s.DB.Query(`SELECT id FROM ` + table + ` ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

const day = 24 * 60 * 60

// The prune deletes only done hook events of exited runs, and fired or
// cancelled timers of exited runs or closed lanes, from before the cutoff.
// It keeps each table's newest row whatever its age.
func TestPruneRows(t *testing.T) {
	f := newPruneFixture(t)
	old, recent, now := int64(day), int64(9*day), int64(10*day)
	cutoff := now - 3*day

	gone := f.event(t, old, "hook.activity", f.exited, "done")
	keep := []int64{
		f.event(t, old, "hook.activity", f.exited, "pending"),
		f.event(t, old, "hook.activity", f.exited, "claimed"),
		f.event(t, old, "hook.activity", f.exited, "dead"),
		f.event(t, old, "hook.activity", f.live, "done"),      // a live run's
		f.event(t, recent, "hook.activity", f.exited, "done"), // inside the window
		f.event(t, old, "kernel.checked", f.exited, "done"),   // not a hook's
	}

	firedGone := f.timer(t, old, "open", f.exited)
	cancelledGone := f.timer(t, old, "shut", 0)
	if _, err := f.s.DB.Exec(`UPDATE timers SET fired_at = 0, cancelled_at = ? WHERE id = ?`, old, cancelledGone); err != nil {
		t.Fatal(err)
	}
	liveTimer := f.timer(t, old, "open", f.live)
	recentTimer := f.timer(t, recent, "open", f.exited)
	// A timer whose event isn't done yet stays, whatever that event's status.
	var unhandled []int64
	for _, status := range []string{"pending", "claimed", "dead"} {
		id := f.timer(t, old, "open", f.exited)
		if _, err := f.s.DB.Exec(`UPDATE events SET status = ? WHERE dedup_key = ?`, status, fmt.Sprint("timer:", id)); err != nil {
			t.Fatal(err)
		}
		unhandled = append(unhandled, id)
	}
	if err := ArmTimer(f.s.DB, old, NewTimer{FireAt: now + day, Type: "x", LaneID: "open", RunID: f.exited, DedupKey: "pending"}); err != nil {
		t.Fatal(err)
	}
	pendingTimer := f.ids(t, "timers")[len(f.ids(t, "timers"))-1]
	// The newest rows of each table are old and prunable but for being newest.
	maxTimer := f.timer(t, old, "open", f.exited)
	maxEvent := f.event(t, old, "hook.activity", f.exited, "done")

	p, err := f.s.PruneRows(cutoff, PruneBatch)
	if err != nil {
		t.Fatal(err)
	}
	if p != (Pruned{Events: 1, Timers: 2}) {
		t.Errorf("pruned %+v, want 1 event and 2 timers", p)
	}
	events := f.ids(t, "events")
	if slices.Contains(events, gone) {
		t.Error("a done hook event of an exited run past the window stayed")
	}
	for _, id := range append(keep, maxEvent) {
		if !slices.Contains(events, id) {
			t.Errorf("event %d was pruned", id)
		}
	}
	timers := f.ids(t, "timers")
	if slices.Contains(timers, firedGone) || slices.Contains(timers, cancelledGone) {
		t.Errorf("finished timers past the window stayed: %v", timers)
	}
	for _, id := range append(unhandled, liveTimer, recentTimer, pendingTimer, maxTimer) {
		if !slices.Contains(timers, id) {
			t.Errorf("timer %d was pruned", id)
		}
	}

	// A timer armed after the prune takes a new id, so its event isn't
	// swallowed by the dedup key of an old timer's event.
	if err := ArmTimer(f.s.DB, now, NewTimer{FireAt: now, Type: "after", LaneID: "open", RunID: f.live, DedupKey: "after"}); err != nil {
		t.Fatal(err)
	}
	if n, err := f.s.FireDueTimers(now); err != nil || n != 1 {
		t.Fatalf("fired %d: %v", n, err)
	}
	var typ string
	err = f.s.DB.QueryRow(`SELECT e.type FROM timers t JOIN events e ON e.dedup_key = 'timer:' || t.id
		WHERE t.dedup_key = 'after'`).Scan(&typ)
	if err != nil || typ != "timer.after" {
		t.Fatalf("the new timer's event is %q, want timer.after: %v", typ, err)
	}
}

// The prune deletes batch rows at a time and goes on until a batch comes
// back short.
func TestPruneRowsBatches(t *testing.T) {
	f := newPruneFixture(t)
	for range 5 {
		f.event(t, day, "hook.activity", f.exited, "done")
	}
	last := f.event(t, day, "hook.activity", f.exited, "done")
	p, err := f.s.PruneRows(10*day, 2)
	if err != nil || p.Events != 5 {
		t.Fatalf("pruned %+v, want 5 events: %v", p, err)
	}
	if got := f.ids(t, "events"); !slices.Equal(got, []int64{last}) {
		t.Fatalf("events left %v, want only %d", got, last)
	}
}

// A batch that fails names its table, and PruneRows still returns the rows
// the batches before it deleted.
func TestPruneRowsFailure(t *testing.T) {
	f := newPruneFixture(t)
	var ids []int64
	for range 6 {
		ids = append(ids, f.event(t, day, "hook.activity", f.exited, "done"))
	}
	if _, err := f.s.DB.Exec(fmt.Sprintf(`CREATE TRIGGER no_prune BEFORE DELETE ON events WHEN OLD.id > %d
		BEGIN SELECT RAISE(ABORT, 'disk on fire'); END`, ids[1])); err != nil {
		t.Fatal(err)
	}
	p, err := f.s.PruneRows(10*day, 2)
	if err == nil || !strings.Contains(err.Error(), "pruning events: ") || !strings.Contains(err.Error(), "disk on fire") {
		t.Fatalf("error %v, want it to name the events table", err)
	}
	if p.Events != 2 {
		t.Fatalf("pruned %+v, want the first batch's 2 events", p)
	}
}

// The prune deletes sent, expired and digested notes that finished before
// the cutoff. It keeps every note still waiting on a send or the captain,
// and the newest row whatever its state.
func TestPruneNotes(t *testing.T) {
	s := open(t)
	old, recent, now := int64(day), int64(9*day), int64(10*day)
	cutoff := now - 3*day
	at := func(id, when int64, state string) int64 {
		if _, err := s.DB.Exec(`UPDATE outbox SET state = ?, updated_at = ? WHERE id = ?`, state, when, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	var gone, keep []int64
	for _, state := range []string{NoteSent, NoteExpired, NoteDigested} {
		gone = append(gone, at(note(t, s, old, "gone-"+state, NotePending, 0), old, state))
		keep = append(keep, at(note(t, s, old, "recent-"+state, NotePending, 0), recent, state))
	}
	for _, state := range []string{NotePending, NoteSending, NoteHeld, NoteFailed, NoteUnknown} {
		keep = append(keep, at(note(t, s, old, "keep-"+state, NotePending, 0), old, state))
	}
	maxNote := at(note(t, s, old, "max", NotePending, 0), old, NoteSent)

	p, err := s.PruneRows(cutoff, PruneBatch)
	if err != nil {
		t.Fatal(err)
	}
	if p != (Pruned{Notes: len(gone)}) {
		t.Errorf("pruned %+v, want %d notes", p, len(gone))
	}
	f := &pruneFixture{s: s}
	left := f.ids(t, "outbox")
	for _, id := range gone {
		if slices.Contains(left, id) {
			t.Errorf("finished note %d past the window stayed", id)
		}
	}
	for _, id := range append(keep, maxNote) {
		if !slices.Contains(left, id) {
			t.Errorf("note %d was pruned", id)
		}
	}
}

// A schedule's timers have no run or lane. Once fired and handled, or
// cancelled by a pause, they go. A timer not fired yet, or whose slot event
// isn't done, stays, and so does the newest timer.
func TestPruneScheduleTimers(t *testing.T) {
	s := open(t)
	f := &pruneFixture{s: s}
	const half = 30 * 60
	every := NewSchedule{Key: "a", Spec: "every 30m", TZ: "UTC", Command: "{}", Repo: "/r"}
	a, _ := addSchedule(t, s, day, every)
	every.Key = "b"
	b, _ := addSchedule(t, s, day, every)
	timer := func(id, slot int64) int64 {
		t.Helper()
		var tid int64
		if err := s.DB.QueryRow(`SELECT id FROM timers WHERE dedup_key = ?`, ScheduleTimerKey(id, slot)).Scan(&tid); err != nil {
			t.Fatal(err)
		}
		return tid
	}
	handled := func(tid int64) {
		t.Helper()
		if _, err := s.DB.Exec(`UPDATE events SET status = 'done' WHERE dedup_key = ?`, fmt.Sprint("timer:", tid)); err != nil {
			t.Fatal(err)
		}
	}
	fire := func(slot int64) {
		t.Helper()
		if _, err := s.FireDueTimers(slot); err != nil {
			t.Fatal(err)
		}
	}

	paused := timer(b, day+half)
	if err := setState(s, day+1, b, SchedulePaused); err != nil {
		t.Fatal(err)
	}
	fire(day + half)
	done := timer(a, day+half)
	handled(done)
	if _, err := advance(s, day+half, a, day+half, "l1"); err != nil {
		t.Fatal(err)
	}
	fire(day + 2*half)
	waiting := timer(a, day+2*half) // its event is pending
	if _, err := advance(s, day+2*half, a, day+2*half, "l2"); err != nil {
		t.Fatal(err)
	}
	unfired := timer(a, day+3*half)

	cutoff := int64(10 * day)
	if p, err := s.PruneRows(cutoff, PruneBatch); err != nil || p.Timers != 2 {
		t.Fatalf("pruned %+v, want 2 timers: %v", p, err)
	}
	if got := f.ids(t, "timers"); !slices.Equal(got, []int64{waiting, unfired}) {
		t.Fatalf("timers left %v, want %v (pruned %d and %d)", got, []int64{waiting, unfired}, paused, done)
	}

	// Handled, both go but the newest.
	handled(waiting)
	fire(day + 3*half)
	handled(unfired)
	if p, err := s.PruneRows(cutoff, PruneBatch); err != nil || p.Timers != 1 {
		t.Fatalf("pruned %+v, want 1 timer: %v", p, err)
	}
	if got := f.ids(t, "timers"); !slices.Equal(got, []int64{unfired}) {
		t.Fatalf("timers left %v, want the newest %d", got, unfired)
	}
}
