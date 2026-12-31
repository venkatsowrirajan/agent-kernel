package supervisor

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// monday7 is 07:00 on Monday 2027-01-04 in Los Angeles.
var monday7 = time.Date(2027, 1, 4, 7, 0, 0, 0, mustZone("America/Los_Angeles")).Unix()

func mustZone(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// scheduleEnv is an env whose clock reads monday7.
func scheduleEnv(t *testing.T) *env { return scheduleEnvWith(t, nil) }

func scheduleEnvWith(t *testing.T, tweak func(*Config)) *env {
	parallelForgeTest(t)
	e := newEnv(t, hooked, tweak)
	e.clk.Add(monday7 - e.clk.Now())
	return e
}

// schedule makes a schedule of task in Los Angeles.
func (e *env) schedule(spec, task string) int64 {
	e.t.Helper()
	id, made, err := AddSchedule(e.sv.S, e.clk.Now(), "", Command{Task: task, Repo: e.repo, Kind: "report"},
		store.NewSchedule{Spec: spec, TZ: "America/Los_Angeles", Name: "digest"})
	if err != nil || !made {
		e.t.Fatalf("schedule %q: %d %v %v", spec, id, made, err)
	}
	return id
}

func (e *env) sched(id int64) store.Schedule {
	e.t.Helper()
	s, err := store.GetSchedule(e.sv.S.DB, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

// tickAt sets the clock to at and ticks.
func (e *env) tickAt(at int64) {
	e.t.Helper()
	e.clk.Add(at - e.clk.Now())
	e.tick()
}

// scheduled lists the lanes schedule id opened, oldest first.
func (e *env) scheduled(id int64) []store.Lane {
	e.t.Helper()
	ls, err := store.ListLanes(e.sv.S.DB, "")
	if err != nil {
		e.t.Fatal(err)
	}
	var out []store.Lane
	for _, l := range ls {
		if rows, _ := store.AuditLog(e.sv.S.DB, l.ID, 50); strings.Contains(fmt.Sprint(rows),
			fmt.Sprintf("opened by schedule %d", id)) {
			out = append(out, l)
		}
	}
	return out
}

// audits lists the details of schedule audit rows of action.
func (e *env) audits(action string) []string {
	e.t.Helper()
	rows, err := store.AuditSince(e.sv.S.DB, 0, action)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Detail)
	}
	return out
}

func (e *env) cancel(id string) {
	e.t.Helper()
	if res := e.send(CmdCancel, id, Command{}); !strings.Contains(res, "cancel") {
		e.t.Fatalf("cancel %s: %s", id, res)
	}
}

func at(day, hour int) int64 { return monday7 + int64(day*24*3600+(hour-7)*3600) }

// A schedule takes submit's checks when it is made, and its row and first
// slot's timer land together. An older leader refuses it.
func TestScheduleCreate(t *testing.T) {
	e := scheduleEnv(t)
	for _, c := range []struct {
		name string
		cmd  Command
		want string
	}{
		{"secret", Command{Task: "use ghp_" + strings.Repeat("a", 36), Repo: e.repo}, "secret"},
		{"repo", Command{Task: "x", Repo: e.tmp + "/nowhere"}, "nowhere"},
		{"harness", Command{Task: "x", Repo: e.repo, Harness: "Bad Name"}, "bad harness"},
	} {
		_, _, err := AddSchedule(e.sv.S, e.clk.Now(), "", c.cmd, store.NewSchedule{Spec: "daily 08:00"})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	if list, _ := store.ListSchedules(e.sv.S.DB); len(list) != 0 {
		t.Fatalf("refused creates stored %+v", list)
	}
	id := e.schedule("daily 08:00", "digest the news")
	var key string
	if err := e.sv.S.DB.QueryRow(`SELECT dedup_key FROM timers WHERE type = ?`, store.ScheduleTimer).Scan(&key); err != nil ||
		key != store.ScheduleTimerKey(id, at(0, 8)) {
		t.Fatalf("timer %q %v", key, err)
	}
	if again, made, err := AddSchedule(e.sv.S, e.clk.Now(), "", Command{Task: "x", Repo: e.repo},
		store.NewSchedule{Spec: "daily 09:00", Key: e.sched(id).Key}); err != nil || made || again != id {
		t.Fatalf("same key: %d %v %v", again, made, err)
	}
	if _, err := e.sv.S.DB.Exec(`UPDATE leader SET schedule_epoch = 0`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := AddSchedule(e.sv.S, e.clk.Now(), "", Command{Task: "x", Repo: e.repo},
		store.NewSchedule{Spec: "daily 08:00"}); err == nil || !strings.Contains(err.Error(), "can't fire schedules") {
		t.Fatalf("older leader: %v", err)
	}
}

// A daily schedule opens one lane a day at the first tick at or after its
// time in its zone, with the task as stored, and each lane takes the repo
// defaults current when it opens.
func TestScheduleDaily(t *testing.T) {
	e := scheduleEnv(t)
	e.ad.Capability.PickModel = true
	task := "  digest the news\n\nthen file it  "
	id := e.schedule("daily 08:00", task)
	for day := range 3 {
		e.tickAt(at(day, 8) - 60)
		if got := e.scheduled(id); len(got) != day {
			t.Fatalf("day %d before 08:00: %d lanes", day, len(got))
		}
		if day == 2 {
			e.saveRepoConfig(devlane.RepoConfig{NoChecks: true, NoReview: true, NoPRReview: true, Model: "opus-x"})
		}
		e.tickAt(at(day, 8) + 30)
		got := e.scheduled(id)
		if len(got) != day+1 {
			t.Fatalf("day %d: %d lanes", day, len(got))
		}
		l := got[day]
		if l.Task != strings.TrimSpace(task) {
			t.Fatalf("task %q", l.Task)
		}
		if want := map[bool]string{true: "opus-x", false: ""}[day == 2]; l.Model != want {
			t.Fatalf("day %d model %q, want %q", day, l.Model, want)
		}
		if s := e.sched(id); s.LastLane != l.ID || s.NextAt != at(day+1, 8) || s.LastAt != at(day, 8)+30 {
			t.Fatalf("schedule %+v", s)
		}
		e.cancel(l.ID)
	}
	if fired := e.audits(AuditScheduleFired); len(fired) != 3 || strings.Contains(fmt.Sprint(fired), "missed") {
		t.Fatalf("fired %q", fired)
	}
}

// Slots that pass with no supervisor running fold into one lane at the
// first tick after start, and the audit row counts the ones it missed.
func TestScheduleMissedSlots(t *testing.T) {
	e := scheduleEnv(t)
	id := e.schedule("daily 08:00", "digest")
	e.sv.Close()
	e.clk.Add(at(2, 9) - e.clk.Now())
	e.openAgain()
	e.tick()
	if got := e.scheduled(id); len(got) != 1 {
		t.Fatalf("%d lanes", len(got))
	}
	if s := e.sched(id); s.NextAt != at(3, 8) {
		t.Fatalf("next %d, want %d", s.NextAt, at(3, 8))
	}
	if fired := e.audits(AuditScheduleFired); len(fired) != 1 || !strings.Contains(fired[0], "2 missed slot(s)") {
		t.Fatalf("fired %q", fired)
	}
}

// A one-shot opens one lane, ends done and never fires again.
func TestScheduleOnce(t *testing.T) {
	e := scheduleEnv(t)
	id := e.schedule("at 2h", "once")
	e.tickAt(monday7 + 2*3600)
	if got := e.scheduled(id); len(got) != 1 {
		t.Fatalf("%d lanes", len(got))
	}
	e.cancel(e.scheduled(id)[0].ID)
	if s := e.sched(id); s.State != store.ScheduleDone || s.NextAt != 0 {
		t.Fatalf("schedule %+v", s)
	}
	e.tickAt(at(3, 8))
	if got := e.scheduled(id); len(got) != 1 {
		t.Fatalf("%d lanes", len(got))
	}
}

// A slot whose timer fired after its schedule paused is dropped and
// audited.
func TestScheduleStaleSlot(t *testing.T) {
	e := scheduleEnv(t)
	id := e.schedule("daily 08:00", "digest")
	e.clk.Add(at(0, 8) - e.clk.Now())
	if n, err := e.sv.S.FireDueTimers(e.clk.Now()); err != nil || n != 1 {
		t.Fatalf("fired %d %v", n, err)
	}
	if err := e.sv.S.Tx(func(tx *sql.Tx) error {
		return store.SetScheduleState(tx, e.clk.Now(), id, store.SchedulePaused)
	}); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if got := e.scheduled(id); len(got) != 0 {
		t.Fatalf("%d lanes", len(got))
	}
	if stale := e.audits(AuditScheduleStale); len(stale) != 1 || !strings.Contains(stale[0], "it is paused") {
		t.Fatalf("stale %q", stale)
	}
}

// attention lists the open schedule items by key.
func (e *env) scheduleAttention() map[string]string {
	e.t.Helper()
	items, _, err := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]string{}
	for _, it := range items {
		if it.Schedule != nil {
			out[it.Key] = it.Note().Text
		}
	}
	return out
}

// attnRecorded counts the attention rows recorded with key prefix.
func (e *env) attnRecorded(prefix string) int {
	e.t.Helper()
	var n int
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM attention WHERE key LIKE ?`, prefix+"%").Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// A slot that comes due while the schedule's last lane is open opens no
// lane. The skip is audited, and the lane that blocked it gets one item
// however many slots it blocks. It needs nothing, so away mode holds its
// note.
func TestScheduleOverlapSkips(t *testing.T) {
	e := scheduleEnvWith(t, func(c *Config) { c.NotifyCmd = "cat >> " + filepath.Join(t.TempDir(), "notes") })
	if err := store.SetPresence(e.sv.S.DB, store.Presence{Workspace: 0, Mode: store.Away,
		Since: e.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	id := e.schedule("daily 08:00", "digest")
	e.tickAt(at(0, 8))
	first := e.scheduled(id)[0].ID
	e.tickAt(at(1, 8))
	e.tickAt(at(2, 8))
	if got := e.scheduled(id); len(got) != 1 {
		t.Fatalf("%d lanes", len(got))
	}
	if skips := e.audits(AuditScheduleSkipped); len(skips) != 2 || !strings.Contains(skips[0], "lane "+first+" is still") {
		t.Fatalf("skips %q", skips)
	}
	key := fmt.Sprintf("%s:%d:%s", AttnScheduleSkipped, id, first)
	if items := e.scheduleAttention(); len(items) != 1 || !strings.Contains(items[key], `schedule 1 ("digest")`) {
		t.Fatalf("items %q", items)
	}
	if n := e.attnRecorded(AttnScheduleSkipped); n != 1 {
		t.Fatalf("%d skip items recorded", n)
	}
	var notes, held int
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*), COALESCE(SUM(state = ?), 0) FROM outbox WHERE kind = ?`,
		store.NoteHeld, AttnScheduleSkipped).Scan(&notes, &held); err != nil || notes != 1 || held != 1 {
		t.Fatalf("skip notes %d, %d held, want 1 held: %v", notes, held, err)
	}
	if s := e.sched(id); s.NextAt != at(3, 8) || s.LastLane != first {
		t.Fatalf("schedule %+v", s)
	}
	e.cancel(first)
	e.tickAt(at(3, 8))
	if got := e.scheduled(id); len(got) != 2 {
		t.Fatalf("%d lanes after the first ended", len(got))
	}
}

// A lane whose submit waits to be handled holds the schedule's next slot.
func TestScheduleLaneOpen(t *testing.T) {
	e := scheduleEnv(t)
	id := e.submit("x")
	if state, open, err := laneOpen(e.sv.S.DB, id); err != nil || !open {
		t.Fatalf("pending submit: %q %v %v", state, open, err)
	}
	e.tick()
	if _, open, _ := laneOpen(e.sv.S.DB, id); !open {
		t.Fatal("running lane not open")
	}
	e.cancel(id)
	if _, open, _ := laneOpen(e.sv.S.DB, id); open {
		t.Fatal("cancelled lane open")
	}
	if _, open, _ := laneOpen(e.sv.S.DB, "lnone"); open {
		t.Fatal("refused submit open")
	}
}

// refusedItems lists the open refused items' slots.
func (e *env) refusedItems(id int64) []int64 {
	e.t.Helper()
	var out []int64
	for k := range e.scheduleAttention() {
		var sid, slot int64
		if _, err := fmt.Sscanf(k, AttnScheduleRefused+":%d:%d", &sid, &slot); err == nil && sid == id {
			out = append(out, slot)
		}
	}
	slices.Sort(out)
	return out
}

// A slot whose submit the kernel refuses raises an item quoting why, and
// the next slot still fires. A slot that opens a lane ends the run of
// refusals and closes their items. After store.RefuseLimit refusals in a row
// the schedule pauses, which raises an item that stays while it is paused.
// Resuming starts the count again and closes the items.
func TestScheduleRefused(t *testing.T) {
	e := scheduleEnv(t)
	id := e.schedule("daily 08:00", "digest")
	gone := e.repo + ".gone"
	refuse := func(days ...int) {
		t.Helper()
		if err := os.Rename(e.repo, gone); err != nil {
			t.Fatal(err)
		}
		for _, day := range days {
			e.tickAt(at(day, 8))
			e.tick()
			key := fmt.Sprintf("%s:%d:%d", AttnScheduleRefused, id, at(day, 8))
			if text := e.scheduleAttention()[key]; !strings.Contains(text, "refused") || !strings.Contains(text, "repo") {
				t.Fatalf("day %d item %q in %q", day, text, e.scheduleAttention())
			}
		}
		if err := os.Rename(gone, e.repo); err != nil {
			t.Fatal(err)
		}
	}
	refuse(0, 1)
	e.tickAt(at(2, 8))
	opened := e.scheduled(id)
	if len(opened) != 1 || len(e.refusedItems(id)) != 0 {
		t.Fatalf("%d lanes, refused items %v", len(opened), e.refusedItems(id))
	}
	e.cancel(opened[0].ID)
	refuse(3, 4)
	if s := e.sched(id); s.State != store.ScheduleActive || s.Refusals != 2 {
		t.Fatalf("after a lane opened between refusals: %+v", s)
	}
	if got := e.refusedItems(id); fmt.Sprint(got) != fmt.Sprint([]int64{at(3, 8), at(4, 8)}) {
		t.Fatalf("refused items %v", got)
	}
	refuse(5)
	if n := e.attnRecorded(AttnScheduleRefused); n != 5 {
		t.Fatalf("%d refused items recorded", n)
	}
	s := e.sched(id)
	if s.State != store.SchedulePaused || s.Refusals != store.RefuseLimit {
		t.Fatalf("schedule %+v", s)
	}
	e.tickAt(at(8, 8))
	if got := e.scheduled(id); len(got) != 1 {
		t.Fatalf("paused schedule opened %d lanes", len(got)-1)
	}
	paused := fmt.Sprintf("%s:%d:", AttnSchedulePaused, id)
	if n, items := e.attnRecorded(AttnSchedulePaused), fmt.Sprint(e.scheduleAttention()); n != 1 ||
		!strings.Contains(items, paused) {
		t.Fatalf("%d pause items recorded, open %s", n, items)
	}
	if err := e.sv.S.Tx(func(tx *sql.Tx) error {
		return store.SetScheduleState(tx, e.clk.Now(), id, store.ScheduleActive)
	}); err != nil {
		t.Fatal(err)
	}
	if s := e.sched(id); s.Refusals != 0 || s.NextAt != at(9, 8) {
		t.Fatalf("resumed %+v", s)
	}
	if items := e.scheduleAttention(); len(items) != 0 {
		t.Fatalf("items after resume %q", items)
	}
	e.tickAt(at(9, 8))
	if got := e.scheduled(id); len(got) != 2 {
		t.Fatalf("%d lanes after resume", len(got))
	}
}

// A one-shot is done once its slot fires, so its refused item stays for
// NewsWindow and then closes. A removed schedule's refused item closes at
// once.
func TestScheduleRefusedEnds(t *testing.T) {
	for _, c := range []struct{ name, spec string }{{"done one-shot", "at 1h"}, {"removed", "daily 08:00"}} {
		t.Run(c.name, func(t *testing.T) {
			e := scheduleEnv(t)
			id := e.schedule(c.spec, "digest")
			if err := os.Rename(e.repo, e.repo+".gone"); err != nil {
				t.Fatal(err)
			}
			e.tickAt(at(0, 8))
			e.tick()
			if got := e.refusedItems(id); fmt.Sprint(got) != fmt.Sprint([]int64{at(0, 8)}) {
				t.Fatalf("refused items %v", got)
			}
			if e.sched(id).State == store.ScheduleActive {
				if err := e.sv.S.Tx(func(tx *sql.Tx) error {
					return store.SetScheduleState(tx, e.clk.Now(), id, store.ScheduleRemoved)
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				if s := e.sched(id); s.State != store.ScheduleDone {
					t.Fatalf("schedule %+v", s)
				}
				e.clk.Add(NewsWindow - 60)
				if got := e.refusedItems(id); len(got) != 1 {
					t.Fatalf("refused items before the window ends %v", got)
				}
				e.clk.Add(60)
			}
			if s := e.sched(id); s.Refusals != 1 {
				t.Fatalf("schedule %+v", s)
			}
			if items := e.scheduleAttention(); len(items) != 0 {
				t.Fatalf("items after the schedule ended %q", items)
			}
		})
	}
}

// A supervisor that dies at any step between a slot's timer firing and its
// lane's submit being handled still opens exactly one lane for the slot.
func TestScheduleRestart(t *testing.T) {
	timerEvent := func(e *env) int64 {
		e.t.Helper()
		e.clk.Add(at(0, 8) - e.clk.Now())
		if n, err := e.sv.S.FireDueTimers(e.clk.Now()); err != nil || n != 1 {
			e.t.Fatalf("fired %d %v", n, err)
		}
		var id int64
		if err := e.sv.S.DB.QueryRow(`SELECT id FROM events WHERE type = ?`, "timer."+store.ScheduleTimer).Scan(&id); err != nil {
			e.t.Fatal(err)
		}
		return id
	}
	// handled takes the timer event and leaves the slot's submit pending.
	handled := func(e *env) int64 {
		e.t.Helper()
		timerEvent(e)
		if err := e.sv.drain(1); err != nil {
			e.t.Fatal(err)
		}
		var id int64
		if err := e.sv.S.DB.QueryRow(`SELECT id FROM events WHERE dedup_key LIKE 'schedule:%' AND status = 'pending'`).
			Scan(&id); err != nil {
			e.t.Fatal(err)
		}
		return id
	}
	for _, c := range []struct {
		name string
		die  func(e *env)
	}{
		{"timer fired", func(e *env) { timerEvent(e); e.reopen() }},
		{"timer event claimed", func(e *env) { e.claimAndDie(timerEvent(e), noCrash{}) }},
		{"timer event handled", func(e *env) { handled(e); e.reopen() }},
		{"submit claimed", func(e *env) { e.claimAndDie(handled(e), noCrash{}) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := scheduleEnv(t)
			id := e.schedule("daily 08:00", "digest")
			c.die(e)
			e.tick()
			e.tickAt(at(0, 9))
			if got := e.scheduled(id); len(got) != 1 {
				t.Fatalf("%d lanes", len(got))
			}
			if fired := e.audits(AuditScheduleFired); len(fired) != 1 {
				t.Fatalf("fired %q", fired)
			}
			if s := e.sched(id); s.NextAt != at(1, 8) || s.LastLane != e.scheduled(id)[0].ID {
				t.Fatalf("schedule %+v", s)
			}
		})
	}
}

// The user's pause stops a schedule's slots, resume picks up at the first
// slot after now with no catch-up, and remove ends it. Each leaves an audit
// row apart from the kernel's own pause, so none raises attention.
func TestSchedulePauseResume(t *testing.T) {
	e := scheduleEnv(t)
	id := e.schedule("daily 08:00", "digest")
	if _, err := SetSchedule(e.sv.S, e.clk.Now(), id, "pause", "cli"); err != nil {
		t.Fatal(err)
	}
	e.tickAt(at(0, 9))
	e.tickAt(at(1, 9))
	if ls := e.scheduled(id); len(ls) != 0 {
		t.Fatalf("a paused schedule opened %d lanes", len(ls))
	}
	s, err := SetSchedule(e.sv.S, at(1, 10), id, "resume", "cli")
	if err != nil || s.State != store.ScheduleActive || s.NextAt != at(2, 8) {
		t.Fatalf("resume: %+v %v; want next %d", s, err, at(2, 8))
	}
	e.tickAt(at(1, 11))
	if ls := e.scheduled(id); len(ls) != 0 {
		t.Fatalf("resume caught up with %d lanes", len(ls))
	}
	if _, err := SetSchedule(e.sv.S, at(1, 12), id, "resume", "cli"); err == nil {
		t.Fatal("resumed an active schedule")
	}
	if s, err := SetSchedule(e.sv.S, at(1, 12), id, "remove", "captain"); err != nil || s.State != store.ScheduleRemoved {
		t.Fatalf("remove: %+v %v", s, err)
	}
	e.tickAt(at(2, 9))
	if ls := e.scheduled(id); len(ls) != 0 {
		t.Fatalf("a removed schedule opened %d lanes", len(ls))
	}
	if _, err := SetSchedule(e.sv.S, at(2, 9), 99, "pause", "cli"); err == nil || !strings.Contains(err.Error(), "no schedule 99") {
		t.Fatalf("pause of no schedule: %v", err)
	}
	if _, err := SetSchedule(e.sv.S, at(2, 9), id, "delete", "cli"); err == nil {
		t.Fatal("took a bad action")
	}
	for _, c := range []struct{ action, want string }{
		{AuditSchedulePause, "cli set schedule 1 (\"digest\") from active to paused"},
		{AuditScheduleResume, "from paused to active, next slot 2027-01-06 08:00 PST"},
		{AuditScheduleRemove, "captain set schedule 1 (\"digest\") from active to removed"},
	} {
		if got := e.audits(c.action); len(got) != 1 || !strings.Contains(got[0], c.want) {
			t.Errorf("%s audits: %q, want %q", c.action, got, c.want)
		}
	}
	if items := e.scheduleAttention(); len(items) != 0 {
		t.Errorf("the user's changes raised attention: %v", items)
	}
}
