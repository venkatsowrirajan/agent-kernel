package store

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// 2027-01-04 07:00 UTC, a Monday.
const monday7 = int64(1799046000)

const hour = 60 * 60

func addSchedule(t *testing.T, s *Store, now int64, n NewSchedule) (int64, bool) {
	t.Helper()
	var id int64
	var made bool
	err := s.Tx(func(tx *sql.Tx) (err error) {
		id, made, err = AddSchedule(tx, now, n)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id, made
}

func daily8(key string) NewSchedule {
	return NewSchedule{Key: key, Name: "digest", Spec: "Daily 8:00", TZ: "UTC", Command: `{"task":"x"}`,
		Repo: "/r", CreatedBy: "cli"}
}

// scheduleTimers lists the dedup keys of schedule id's armed timers.
func scheduleTimers(t *testing.T, s *Store) []string {
	t.Helper()
	ts, err := PendingTimers(s.DB, "")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, tm := range ts {
		var key string
		if err := s.DB.QueryRow(`SELECT dedup_key FROM timers WHERE id = ?`, tm.ID).Scan(&key); err != nil {
			t.Fatal(err)
		}
		if tm.Type != ScheduleTimer || tm.RunID != 0 || tm.LaneID != "" {
			t.Fatalf("schedule timer %+v", tm)
		}
		keys = append(keys, key)
	}
	return keys
}

// A schedule is stored with its spec in the form it parses back from, and
// its first slot's timer is armed with it. The same key again makes nothing.
func TestAddSchedule(t *testing.T) {
	s := open(t)
	id, made := addSchedule(t, s, monday7, daily8("k1"))
	if !made {
		t.Fatal("first add made nothing")
	}
	got, err := GetSchedule(s.DB, id)
	if err != nil {
		t.Fatal(err)
	}
	want := Schedule{ID: id, Key: "k1", Name: "digest", Spec: "daily 08:00", TZ: "UTC", Anchor: monday7,
		Command: `{"task":"x"}`, Repo: "/r", State: ScheduleActive, NextAt: monday7 + hour, CreatedBy: "cli",
		CreatedAt: monday7, UpdatedAt: monday7}
	if got != want {
		t.Fatalf("stored %+v\nwant %+v", got, want)
	}
	if keys := scheduleTimers(t, s); len(keys) != 1 || keys[0] != ScheduleTimerKey(id, monday7+hour) {
		t.Fatalf("armed %v", keys)
	}

	again, made := addSchedule(t, s, monday7+5, daily8("k1"))
	if made || again != id {
		t.Fatalf("a repeated key gave %d (made %v), want %d", again, made, id)
	}
	other, _ := addSchedule(t, s, monday7, daily8(""))
	o, err := GetSchedule(s.DB, other)
	if err != nil || other == id || !strings.HasPrefix(o.Key, "sched:") {
		t.Fatalf("a keyless schedule got %+v: %v", o, err)
	}
	list, err := ListSchedules(s.DB)
	if err != nil || len(list) != 2 || list[0].ID != id {
		t.Fatalf("listed %+v: %v", list, err)
	}

	err = s.Tx(func(tx *sql.Tx) error {
		_, _, err := AddSchedule(tx, monday7, NewSchedule{Key: "bad", Spec: "every 5m", TZ: "UTC", Repo: "/r"})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "too often") {
		t.Fatalf("a bad spec was stored: %v", err)
	}
	if _, err := GetSchedule(s.DB, 99); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetSchedule(99): %v", err)
	}
}

func advance(s *Store, now, id, slot int64, lane string) (Advanced, error) {
	var a Advanced
	err := s.Tx(func(tx *sql.Tx) (err error) {
		a, err = AdvanceSchedule(tx, now, id, slot, lane)
		return err
	})
	return a, err
}

// AdvanceSchedule moves next_at past now, counts the slots it skipped, and
// refuses a slot that isn't the row's next_at any more.
func TestAdvanceSchedule(t *testing.T) {
	s := open(t)
	id, _ := addSchedule(t, s, monday7, daily8("k"))
	slot := monday7 + hour
	// Three days late: Tuesday's and Wednesday's slots coalesce into Monday's.
	now := slot + 2*24*hour + 5
	a, err := advance(s, now, id, slot, "l1")
	if err != nil {
		t.Fatal(err)
	}
	if a != (Advanced{NextAt: slot + 3*24*hour, Missed: 2}) {
		t.Fatalf("advanced %+v", a)
	}
	got, _ := GetSchedule(s.DB, id)
	if got.NextAt != a.NextAt || got.LastAt != now || got.LastLane != "l1" || got.State != ScheduleActive {
		t.Fatalf("row %+v", got)
	}
	if keys := scheduleTimers(t, s); len(keys) != 2 || keys[1] != ScheduleTimerKey(id, a.NextAt) {
		t.Fatalf("armed %v", keys)
	}

	if _, err := advance(s, now+1, id, slot, "l2"); !errors.Is(err, ErrScheduleStale) {
		t.Fatalf("a stale slot advanced: %v", err)
	}
	// A slot that opens no lane keeps the last lane.
	if _, err := advance(s, a.NextAt, id, a.NextAt, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := GetSchedule(s.DB, id); got.LastLane != "l1" || got.LastAt != now {
		t.Fatalf("a skipped slot moved the last lane: %+v", got)
	}
}

// A one-shot schedule ends in done after its slot, with no timer left.
func TestAdvanceOneShot(t *testing.T) {
	s := open(t)
	n := daily8("once")
	n.Spec = "at 09:00"
	id, _ := addSchedule(t, s, monday7, n)
	slot := monday7 + 2*hour
	if keys := scheduleTimers(t, s); len(keys) != 1 || keys[0] != ScheduleTimerKey(id, slot) {
		t.Fatalf("armed %v", keys)
	}
	if _, err := s.FireDueTimers(slot); err != nil {
		t.Fatal(err)
	}
	a, err := advance(s, slot, id, slot, "l1")
	if err != nil || a != (Advanced{}) {
		t.Fatalf("advanced %+v: %v", a, err)
	}
	got, _ := GetSchedule(s.DB, id)
	if got.State != ScheduleDone || got.NextAt != 0 {
		t.Fatalf("row %+v", got)
	}
	if keys := scheduleTimers(t, s); len(keys) != 0 {
		t.Fatalf("armed %v", keys)
	}
}

func setState(s *Store, now, id int64, to string) error {
	return s.Tx(func(tx *sql.Tx) error { return SetScheduleState(tx, now, id, to) })
}

// Pause cancels the armed timer, and resume arms the first slot after now,
// even the slot the pause cancelled, and resets the refusal count.
func TestPauseResumeSchedule(t *testing.T) {
	s := open(t)
	id, _ := addSchedule(t, s, monday7, daily8("k"))
	slot := monday7 + hour
	if _, err := s.DB.Exec(`UPDATE schedules SET refusals = 2 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if err := setState(s, monday7+60, id, SchedulePaused); err != nil {
		t.Fatal(err)
	}
	if keys := scheduleTimers(t, s); len(keys) != 0 {
		t.Fatalf("a paused schedule has timers %v", keys)
	}
	if got, _ := GetSchedule(s.DB, id); got.State != SchedulePaused || got.Refusals != 2 {
		t.Fatalf("paused row %+v", got)
	}
	if _, err := advance(s, slot, id, slot, "l"); !errors.Is(err, ErrScheduleStale) {
		t.Fatalf("a paused schedule advanced: %v", err)
	}
	if err := setState(s, monday7+60, id, SchedulePaused); err == nil {
		t.Fatal("paused twice")
	}

	// Resumed before the cancelled slot: that slot's timer is armed again.
	if err := setState(s, monday7+120, id, ScheduleActive); err != nil {
		t.Fatal(err)
	}
	if keys := scheduleTimers(t, s); len(keys) != 1 || keys[0] != ScheduleTimerKey(id, slot) {
		t.Fatalf("armed %v", keys)
	}
	got, _ := GetSchedule(s.DB, id)
	if got.State != ScheduleActive || got.NextAt != slot || got.Refusals != 0 {
		t.Fatalf("resumed row %+v", got)
	}

	// Paused across two slots: resume skips them, with no catch-up.
	if err := setState(s, monday7+180, id, SchedulePaused); err != nil {
		t.Fatal(err)
	}
	late := slot + 24*hour + 60
	if err := setState(s, late, id, ScheduleActive); err != nil {
		t.Fatal(err)
	}
	if got, _ := GetSchedule(s.DB, id); got.NextAt != slot+2*24*hour {
		t.Fatalf("resumed late to %+v", got)
	}
	if keys := scheduleTimers(t, s); len(keys) != 1 || keys[0] != ScheduleTimerKey(id, slot+2*24*hour) {
		t.Fatalf("armed %v", keys)
	}
}

// Remove cancels the armed timer from any state, and a removed schedule
// can't come back. A one-shot whose time passed while paused resumes to done.
func TestRemoveSchedule(t *testing.T) {
	s := open(t)
	id, _ := addSchedule(t, s, monday7, daily8("k"))
	if err := setState(s, monday7+1, id, ScheduleRemoved); err != nil {
		t.Fatal(err)
	}
	if keys := scheduleTimers(t, s); len(keys) != 0 {
		t.Fatalf("a removed schedule has timers %v", keys)
	}
	for _, to := range []string{ScheduleActive, SchedulePaused, ScheduleRemoved} {
		if err := setState(s, monday7+2, id, to); err == nil {
			t.Fatalf("a removed schedule was set %s", to)
		}
	}
	if err := setState(s, monday7, 99, SchedulePaused); !errors.Is(err, ErrNotFound) {
		t.Fatalf("set a missing schedule: %v", err)
	}

	n := daily8("once")
	n.Spec = "at 09:00"
	once, _ := addSchedule(t, s, monday7, n)
	if err := setState(s, monday7+1, once, SchedulePaused); err != nil {
		t.Fatal(err)
	}
	if err := setState(s, monday7+3*hour, once, ScheduleActive); err != nil {
		t.Fatal(err)
	}
	if got, _ := GetSchedule(s.DB, once); got.State != ScheduleDone || got.NextAt != 0 {
		t.Fatalf("a passed one-shot resumed to %+v", got)
	}
	if keys := scheduleTimers(t, s); len(keys) != 0 {
		t.Fatalf("armed %v", keys)
	}
	if err := setState(s, monday7+4*hour, once, ScheduleRemoved); err != nil {
		t.Fatalf("a done schedule wasn't removed: %v", err)
	}
}

// older is BumpEpoch from before schedules: it claims every epoch but
// schedule_epoch. It may not lead while a schedule is active or paused, or a
// slot's event waits to be handled. BumpEpoch, which claims schedule_epoch,
// always may.
func TestScheduleGuard(t *testing.T) {
	const older = `INSERT INTO leader (id, epoch, pid, pid_start, boot_id, host, acquired_at, kinds_epoch, verify_epoch,
		judge_epoch, act_epoch, follow_epoch, account_epoch, skills_epoch, reviewer_epoch, workspace_epoch,
		workspace_account_epoch) VALUES (1, 1, 9, 's', 'b', 'h', 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1)
		ON CONFLICT(id) DO UPDATE SET epoch = epoch + 1, kinds_epoch = epoch + 1, verify_epoch = epoch + 1,
		judge_epoch = epoch + 1, act_epoch = epoch + 1, follow_epoch = epoch + 1, account_epoch = epoch + 1,
		skills_epoch = epoch + 1, reviewer_epoch = epoch + 1, workspace_epoch = epoch + 1,
		workspace_account_epoch = epoch + 1`
	s := open(t)
	check := func(what string, ok bool) {
		t.Helper()
		_, err := s.DB.Exec(older)
		if ok != (err == nil) || !ok && !strings.Contains(err.Error(), "older than the schedules") {
			t.Errorf("%s: %v", what, err)
		}
		if _, err := BumpEpoch(s.DB, Leader{PID: 1}); err != nil {
			t.Errorf("%s, a leader that fires schedules: %v", what, err)
		}
		if l, err := CurrentLeader(s.DB); err != nil || !l.Schedules {
			t.Errorf("%s: leader %+v %v, want schedules claimed", what, l, err)
		}
	}
	check("no schedule", true)
	id, _ := addSchedule(t, s, monday7, daily8("k"))
	check("an active schedule", false)
	for _, st := range []string{SchedulePaused, ScheduleRemoved} {
		if err := setState(s, monday7, id, st); err != nil {
			t.Fatal(err)
		}
		check("a "+st+" schedule", st == ScheduleRemoved)
	}
	if _, _, err := InsertEvent(s.DB, 1, NewEvent{Source: "timer", Type: "timer." + ScheduleTimer, DedupKey: "e"}); err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{"pending", "claimed", "dead", "done"} {
		if _, err := s.DB.Exec(`UPDATE events SET status = ? WHERE dedup_key = 'e'`, st); err != nil {
			t.Fatal(err)
		}
		check(st+" slot event", st == "dead" || st == "done")
	}
}

// olderThanPaths is BumpEpoch from before skills paths: it claims every
// epoch but skills_path_epoch. It may not lead while the pin names a path,
// or an open lane recorded one, since it would load the repo's root.
func TestSkillsPathGuard(t *testing.T) {
	const olderThanPaths = `INSERT INTO leader (id, epoch, pid, pid_start, boot_id, host, acquired_at, kinds_epoch, verify_epoch,
		judge_epoch, act_epoch, follow_epoch, account_epoch, skills_epoch, reviewer_epoch, workspace_epoch,
		workspace_account_epoch, schedule_epoch) VALUES (1, 1, 9, 's', 'b', 'h', 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1)
		ON CONFLICT(id) DO UPDATE SET epoch = epoch + 1, kinds_epoch = epoch + 1, verify_epoch = epoch + 1,
		judge_epoch = epoch + 1, act_epoch = epoch + 1, follow_epoch = epoch + 1, account_epoch = epoch + 1,
		skills_epoch = epoch + 1, reviewer_epoch = epoch + 1, workspace_epoch = epoch + 1,
		workspace_account_epoch = epoch + 1, schedule_epoch = epoch + 1`
	s := open(t)
	check := func(what string, ok bool) {
		t.Helper()
		_, err := s.DB.Exec(olderThanPaths)
		if ok != (err == nil) || !ok && !strings.Contains(err.Error(), "older than the skills pack") {
			t.Errorf("%s: %v", what, err)
		}
		if _, err := BumpEpoch(s.DB, Leader{PID: 1}); err != nil {
			t.Errorf("%s, a leader that loads paths: %v", what, err)
		}
		if l, err := CurrentLeader(s.DB); err != nil || !l.SkillsPath {
			t.Errorf("%s: leader %+v %v, want skills paths claimed", what, l, err)
		}
	}
	check("no pin", true)
	pin := func(v string) {
		t.Helper()
		if err := SetMeta(s.DB, "skills_pin", v); err != nil {
			t.Fatal(err)
		}
	}
	pin(`{"repo":"r","tag":"v1","sha":"abc"}`)
	check("a pin of the repo's root", true)
	pin(`{"repo":"r","tag":"v1","sha":"abc","path":"apps/factory"}`)
	check("a pin with a path", false)
	if err := ClearMeta(s.DB, "skills_pin"); err != nil {
		t.Fatal(err)
	}
	l := &Lane{ID: "l1", Title: "t", State: "running", Skills: "v1@abc", SkillsRepo: "r", SkillsPath: "apps/factory"}
	if err := InsertLane(s.DB, l); err != nil {
		t.Fatal(err)
	}
	check("an open lane with a path", false)
	if _, err := s.DB.Exec(`UPDATE lanes SET state = 'closed'`); err != nil {
		t.Fatal(err)
	}
	check("a closed lane with a path", true)
}

// olderThanAfter is BumpEpoch from before after: it claims every epoch but
// after_epoch. It may not lead while a lane could still wait for another,
// or a submit naming one waits to be handled, since it would start the
// lane at once.
func TestAfterGuard(t *testing.T) {
	const olderThanAfter = `INSERT INTO leader (id, epoch, pid, pid_start, boot_id, host, acquired_at, kinds_epoch, verify_epoch,
		judge_epoch, act_epoch, follow_epoch, account_epoch, skills_epoch, reviewer_epoch, workspace_epoch,
		workspace_account_epoch, schedule_epoch, skills_path_epoch) VALUES (1, 1, 9, 's', 'b', 'h', 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1)
		ON CONFLICT(id) DO UPDATE SET epoch = epoch + 1, kinds_epoch = epoch + 1, verify_epoch = epoch + 1,
		judge_epoch = epoch + 1, act_epoch = epoch + 1, follow_epoch = epoch + 1, account_epoch = epoch + 1,
		skills_epoch = epoch + 1, reviewer_epoch = epoch + 1, workspace_epoch = epoch + 1,
		workspace_account_epoch = epoch + 1, schedule_epoch = epoch + 1, skills_path_epoch = epoch + 1`
	s := open(t)
	check := func(what string, ok bool) {
		t.Helper()
		_, err := s.DB.Exec(olderThanAfter)
		if ok != (err == nil) || !ok && !strings.Contains(err.Error(), "wait for another lane") {
			t.Errorf("%s: %v", what, err)
		}
		if _, err := BumpEpoch(s.DB, Leader{PID: 1}); err != nil {
			t.Errorf("%s, a leader that holds after lanes: %v", what, err)
		}
		if l, err := CurrentLeader(s.DB); err != nil || !l.After {
			t.Errorf("%s: leader %+v %v, want after claimed", what, l, err)
		}
	}
	check("no lane waits", true)
	if _, _, err := InsertEvent(s.DB, 1, NewEvent{Source: "captain", Type: "captain.submit", LaneID: "l2",
		Payload: map[string]string{"task": "t", "after": "l1"}, DedupKey: "s"}); err != nil {
		t.Fatal(err)
	}
	check("a pending submit with after", false)
	if _, err := s.DB.Exec(`UPDATE events SET status = 'done' WHERE dedup_key = 's'`); err != nil {
		t.Fatal(err)
	}
	check("a handled submit with after", true)
	l := &Lane{ID: "l2", Title: "t", State: "queued", After: "l1"}
	if err := InsertLane(s.DB, l); err != nil {
		t.Fatal(err)
	}
	check("a queued lane with after", false)
	if got, err := GetLane(s.DB, "l2"); err != nil || got.After != "l1" || got.AfterState != AfterWaiting {
		t.Fatalf("lane %+v %v", got, err)
	}
	for _, st := range []string{"done", "failed", "cancelled", "closed"} {
		if _, err := s.DB.Exec(`UPDATE lanes SET state = ?`, st); err != nil {
			t.Fatal(err)
		}
		check("a "+st+" lane with after", true)
	}
}
