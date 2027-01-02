package supervisor

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The audit actions of a schedule's slots. They name the schedule, not a
// lane state: Before is the schedule's id and After the slot's unix time.
// A skip's row is on the lane that blocked the slot, the others on no lane.
const (
	AuditScheduleFired   = "schedule_fired"
	AuditScheduleSkipped = "schedule_skipped"
	AuditScheduleStale   = "schedule_stale"
	AuditScheduleRefused = "schedule_refused"
	AuditSchedulePaused  = "schedule_paused"
)

// The audit actions of the user's changes to a schedule, kept apart from
// the kernel's own pause, which is an attention item. Before is the
// schedule's id and After its new state.
const (
	AuditSchedulePause  = "schedule_pause"
	AuditScheduleResume = "schedule_resume"
	AuditScheduleRemove = "schedule_remove"
)

// scheduleSets maps the user's change to a schedule to the state it sets
// and its audit action.
var scheduleSets = map[string]struct{ to, action string }{
	"pause":  {store.SchedulePaused, AuditSchedulePause},
	"resume": {store.ScheduleActive, AuditScheduleResume},
	"remove": {store.ScheduleRemoved, AuditScheduleRemove},
}

// SetSchedule pauses, resumes or removes schedule id, as action says, for
// actor, and audits it in the same transaction. Resume picks up at the first
// slot after now, with no catch-up. It returns the schedule as it now is.
func SetSchedule(s *store.Store, now, id int64, action, actor string) (store.Schedule, error) {
	set, ok := scheduleSets[action]
	if !ok {
		return store.Schedule{}, fmt.Errorf("bad schedule action %q: give pause, resume or remove", action)
	}
	var out store.Schedule
	err := s.Tx(func(tx *sql.Tx) error {
		before, err := store.GetSchedule(tx, id)
		if err != nil {
			return err
		}
		if err := store.SetScheduleState(tx, now, id, set.to); err != nil {
			return err
		}
		if out, err = store.GetSchedule(tx, id); err != nil {
			return err
		}
		detail := fmt.Sprintf("%s set schedule %d%s from %s to %s", actor, id, named(out), before.State, out.State)
		if out.NextAt != 0 && out.State == store.ScheduleActive {
			detail += ", next slot " + SlotTime(out, out.NextAt)
		}
		return store.Audit(tx, store.AuditRow{At: now, Actor: actor, Action: set.action,
			Before: strconv.FormatInt(id, 10), After: out.State, Detail: detail})
	})
	if errors.Is(err, store.ErrNotFound) {
		err = fmt.Errorf("no schedule %d", id)
	}
	return out, err
}

// AddSchedule stores c to be submitted at each slot of n.Spec, read in
// n.TZ (UTC when empty). c gets submit's checks now and is stored with its
// defaults unresolved, so each slot's lane takes the defaults current when
// it opens. A key already stored returns that schedule's id with made
// false. The row and its first slot's timer land together.
func AddSchedule(s *store.Store, now int64, gh string, c Command, n store.NewSchedule) (id int64, made bool, err error) {
	if c.After != "" {
		// Each slot would wait for the same lane, and start at once once it is done.
		return 0, false, errors.New("after doesn't go with a schedule: each slot opens a new lane now")
	}
	if c, err = PrepareSubmit(s, gh, c); err != nil {
		return 0, false, err
	}
	// A submit leaves this to the supervisor, which refuses the lane. A
	// schedule would be refused at every slot.
	if _, err := devlane.RepoRoot(c.Repo); err != nil {
		return 0, false, err
	}
	if l, err := store.CurrentLeader(s.DB); err == nil && proc.Alive(l.PID, l.PIDStart) && !l.Schedules {
		return 0, false, fmt.Errorf("not scheduled: the running supervisor (pid %d) was started by an older ak, "+
			"which can't fire schedules; ask the user before restarting it with this ak, then try again", l.PID)
	}
	c.Schedule = 0
	cmd, err := json.Marshal(c)
	if err != nil {
		return 0, false, err
	}
	n.Command, n.Repo, n.WorkspaceID = string(cmd), c.Repo, c.WorkspaceID
	if n.TZ == "" {
		n.TZ = "UTC"
	}
	err = s.Tx(func(tx *sql.Tx) error {
		id, made, err = store.AddSchedule(tx, now, n)
		return err
	})
	return id, made, err
}

// slotPayload is a schedule_due timer's payload; see store.AddSchedule.
type slotPayload struct {
	Schedule int64 `json:"schedule"`
	Slot     int64 `json:"slot"`
}

// fireSchedule handles a schedule's due slot. A schedule no longer active,
// or moved past the slot, drops it. One whose last lane is still open skips
// it. Otherwise it queues the slot's submit, keyed by schedule and slot so
// the slot never opens two lanes. Each moves the schedule to its next slot
// in the event's ack, with a compare-and-set that fails, and so retries the
// event, if the row moved meanwhile.
func (sv *Supervisor) fireSchedule(ev *store.Event) (outcome, error) {
	var p slotPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil || p.Schedule == 0 {
		return outcome{}, reject("bad schedule slot %s", ev.Payload)
	}
	s, err := store.GetSchedule(sv.S.DB, p.Schedule)
	if errors.Is(err, store.ErrNotFound) {
		return outcome{}, reject("no schedule %d", p.Schedule)
	}
	if err != nil {
		return outcome{}, err
	}
	at := SlotTime(s, p.Slot)
	audit := func(q store.Q, laneID, action, detail string) error {
		return store.Audit(q, store.AuditRow{At: sv.now(), Actor: "kernel", LaneID: laneID, EventID: ev.ID,
			Action: action, Before: strconv.FormatInt(s.ID, 10), After: strconv.FormatInt(p.Slot, 10), Detail: detail})
	}
	if s.State != store.ScheduleActive || s.NextAt != p.Slot {
		why := "it is " + s.State
		if s.State == store.ScheduleActive {
			why = "its next slot is " + SlotTime(s, s.NextAt)
		}
		result := fmt.Sprintf("stale: schedule %d's slot at %s dropped, since %s", s.ID, at, why)
		return outcome{result, func(tx *sql.Tx) error { return audit(tx, "", AuditScheduleStale, result) }}, nil
	}
	state, open, err := laneOpen(sv.S.DB, s.LastLane)
	if err != nil {
		return outcome{}, err
	}
	if open {
		result := fmt.Sprintf("schedule %d%s skipped its slot at %s: its last lane %s is still %s", s.ID, named(s), at,
			s.LastLane, state)
		return outcome{result, func(tx *sql.Tx) error {
			if _, err := store.AdvanceSchedule(tx, sv.now(), s.ID, p.Slot, ""); err != nil {
				return err
			}
			return audit(tx, s.LastLane, AuditScheduleSkipped, result)
		}}, nil
	}
	var c Command
	if err := json.Unmarshal([]byte(s.Command), &c); err != nil {
		return outcome{}, reject("schedule %d's command: %v", s.ID, err)
	}
	c.Schedule = s.ID
	id := newLaneID()
	result := fmt.Sprintf("schedule %d%s opens lane %s for its slot at %s", s.ID, named(s), id, at)
	return outcome{result, func(tx *sql.Tx) error {
		ev, inserted, err := store.InsertEvent(tx, sv.now(), store.NewEvent{Source: "captain", Type: "captain." + CmdSubmit,
			LaneID: id, DedupKey: store.ScheduleTimerKey(s.ID, p.Slot), Payload: c})
		if err != nil {
			return err
		}
		if !inserted {
			// The slot's submit is in already: its lane is the slot's.
			e, err := store.GetEvent(tx, ev)
			if err != nil {
				return err
			}
			id = e.LaneID
		}
		a, err := store.AdvanceSchedule(tx, sv.now(), s.ID, p.Slot, id)
		if err != nil {
			return err
		}
		detail := result
		if a.Missed > 0 {
			detail += fmt.Sprintf(", %d missed slot(s) after it folded into this one", a.Missed)
		}
		return audit(tx, "", AuditScheduleFired, detail)
	}}, nil
}

// laneOpen says whether lane id, a schedule's last lane, still holds the
// schedule's next slot: it exists and hasn't ended, or its submit waits to
// be handled. state is what it is.
func laneOpen(q store.Q, id string) (state string, open bool, err error) {
	if id == "" {
		return "", false, nil
	}
	l, err := store.GetLane(q, id)
	if err == nil {
		switch lane.State(l.State) {
		case lane.Done, lane.Failed, lane.Cancelled, lane.Closed:
			return l.State, false, nil
		}
		return l.State, true, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return "", false, err
	}
	var n int
	err = q.QueryRow(`SELECT COUNT(*) FROM events WHERE lane_id = ? AND type = ? AND status IN ('pending', 'claimed')`,
		id, "captain."+CmdSubmit).Scan(&n)
	return "waiting to be submitted", n > 0, err
}

// scheduleRefused records that the kernel refused schedule id's slot
// submit ev, and pauses the schedule at store.RefuseLimit refusals in a
// row. Run it in the transaction that acks ev.
func (sv *Supervisor) scheduleRefused(tx *sql.Tx, ev *store.Event, id int64, why string) error {
	s, err := store.GetSchedule(tx, id)
	if err != nil {
		return err
	}
	slot := ev.CreatedAt
	if _, after, ok := strings.Cut(strings.TrimPrefix(ev.DedupKey, "schedule:"), ":"); ok {
		slot, _ = strconv.ParseInt(after, 10, 64)
	}
	paused, err := store.ScheduleRefused(tx, sv.now(), id)
	if err != nil {
		return err
	}
	row := store.AuditRow{At: sv.now(), Actor: "kernel", EventID: ev.ID, Action: AuditScheduleRefused,
		Before: strconv.FormatInt(id, 10), After: strconv.FormatInt(slot, 10),
		Detail: fmt.Sprintf("schedule %d%s's slot at %s opened no lane: the kernel refused it: %s", id, named(s),
			SlotTime(s, slot), why)}
	if err := store.Audit(tx, row); err != nil || !paused {
		return err
	}
	row.Action = AuditSchedulePaused
	row.Detail = pausedText(s)
	return store.Audit(tx, row)
}

// pausedText says the kernel paused s after refused slots.
func pausedText(s store.Schedule) string {
	return fmt.Sprintf("the kernel paused schedule %d%s after %d refused slots in a row; resuming it starts the "+
		"count again", s.ID, named(s), store.RefuseLimit)
}

// SlotTime is slot in s's zone, for audit, attention and list text.
func SlotTime(s store.Schedule, slot int64) string {
	loc, err := time.LoadLocation(s.TZ)
	if err != nil {
		loc = time.UTC
	}
	return time.Unix(slot, 0).In(loc).Format("2006-01-02 15:04 MST")
}

// named is s's name, quoted and set off, or "".
func named(s store.Schedule) string {
	if s.Name == "" {
		return ""
	}
	return fmt.Sprintf(" (%q)", s.Name)
}

// scheduleOf is the schedule whose slot submit ev is, or 0.
func scheduleOf(ev *store.Event) int64 {
	if ev.Type != "captain."+CmdSubmit || !strings.HasPrefix(ev.DedupKey, "schedule:") {
		return 0
	}
	var c Command
	json.Unmarshal(ev.Payload, &c)
	return c.Schedule
}

// Attention kinds of schedules: the kernel refused a slot's submit, skipped
// a slot for a lane still open, or paused a schedule after refusals.
const (
	AttnScheduleRefused = AuditScheduleRefused
	AttnScheduleSkipped = AuditScheduleSkipped
	AttnSchedulePaused  = AuditSchedulePaused
)

// ScheduleItem is what a schedule's attention item says, in the kernel's
// words.
type ScheduleItem struct {
	ID          int64
	WorkspaceID int64
	Lane        string // the lane that blocked a skipped slot
	At          int64  // when it happened
	Text        string
}

// scheduleItems are the schedule items open now. A refused slot's item
// stays while the slot is one of its schedule's refusals in a row, so a
// resume or a slot that opens a lane closes it. A schedule the kernel paused
// has one item while it stays paused. A lane that blocked slots has one item
// for NewsWindow.
func scheduleItems(q store.Q, now int64) ([]AttentionItem, error) {
	list, err := store.ListSchedules(q)
	if err != nil {
		return nil, err
	}
	byID := map[int64]store.Schedule{}
	var items []AttentionItem
	for _, s := range list {
		byID[s.ID] = s
		if s.State == store.SchedulePaused && s.Refusals >= store.RefuseLimit {
			// The pause stamped updated_at, and a paused schedule changes
			// no more until the user acts on it.
			items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%d:%d", AttnSchedulePaused, s.ID, s.UpdatedAt),
				Kind: AttnSchedulePaused, Schedule: &ScheduleItem{ID: s.ID, WorkspaceID: s.WorkspaceID, At: s.UpdatedAt,
					Text: pausedText(s)}})
		}
		// Removing a schedule settles its refusals, though nothing zeroes
		// the count.
		if s.Refusals == 0 || s.State == store.ScheduleRemoved {
			continue
		}
		rows, err := store.LastScheduleAudits(q, AuditScheduleRefused, s.ID, s.Refusals)
		if err != nil {
			return nil, err
		}
		for _, a := range rows {
			// A done schedule fires no more, so no slot ends its run of
			// refusals: its items age out like news.
			if s.State == store.ScheduleDone && a.At <= now-NewsWindow {
				continue
			}
			items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%d:%s", a.Action, s.ID, a.After),
				Kind: a.Action, Schedule: &ScheduleItem{ID: s.ID, WorkspaceID: s.WorkspaceID, At: a.At, Text: a.Detail}})
		}
	}
	after, err := store.AuditBefore(q, now-NewsWindow)
	if err != nil {
		return nil, err
	}
	rows, err := store.AuditSince(q, after, AuditScheduleSkipped)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, a := range rows {
		id, _ := strconv.ParseInt(a.Before, 10, 64)
		key := fmt.Sprintf("%s:%d:%s", a.Action, id, a.LaneID)
		if seen[key] {
			continue
		}
		seen[key] = true
		items = append(items, AttentionItem{Key: key, Kind: a.Action, Schedule: &ScheduleItem{ID: id,
			WorkspaceID: byID[id].WorkspaceID, Lane: a.LaneID, At: a.At, Text: a.Detail}})
	}
	return items, nil
}

// ScheduleNext is what the captain does about a schedule item of kind.
func ScheduleNext(kind string) string {
	switch kind {
	case AttnScheduleSkipped:
		return "nothing to undo: the schedule opens no lane while its last one is open, and fires again at its " +
			"next slot. Tell the user if that lane looks stuck."
	case AttnSchedulePaused:
		return "fix what the kernel named, then ask the user whether to resume the schedule with set_schedule. It opens no lane until then."
	}
	return fmt.Sprintf("fix what the kernel named before the next slot. After %d refused slots in a row the kernel "+
		"pauses the schedule.", store.RefuseLimit)
}
