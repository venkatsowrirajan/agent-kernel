package store

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/schedule"
)

// A schedule's states. Only an active schedule has an armed timer. Done is
// a one-shot schedule that fired, or one with no slot left when resumed.
// Removed is the user's delete: the row stays, since its id is in timer and
// event keys.
const (
	ScheduleActive  = "active"
	SchedulePaused  = "paused"
	ScheduleDone    = "done"
	ScheduleRemoved = "removed"
)

// ScheduleTimer is the type of the timer that fires a schedule's next slot.
const ScheduleTimer = "schedule_due"

// ErrScheduleStale means a schedule's row moved on (paused, removed, or its
// next slot changed) since the caller read it.
var ErrScheduleStale = errors.New("schedule changed since it was read")

// Schedule is a schedules row.
type Schedule struct {
	ID          int64  `json:"id"`
	Key         string `json:"key"`
	Name        string `json:"name,omitempty"`
	Spec        string `json:"spec"`
	TZ          string `json:"tz"`
	Anchor      int64  `json:"anchor"`
	Command     string `json:"command"` // the submit it fires, as JSON
	Repo        string `json:"repo"`
	WorkspaceID int64  `json:"workspace_id,omitempty"`
	State       string `json:"state"`
	NextAt      int64  `json:"next_at,omitempty"`
	LastAt      int64  `json:"last_at,omitempty"`
	LastLane    string `json:"last_lane,omitempty"`
	// Refusals counts the slots in a row whose submit the kernel refused.
	// Resuming the schedule resets it.
	Refusals  int    `json:"refusals,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

// When parses the row's spec in its zone.
func (s Schedule) When() (schedule.When, error) { return schedule.Parse(s.Spec, s.TZ, s.Anchor) }

// Live is whether the schedule is active or paused, so status lists it.
func (s Schedule) Live() bool { return s.State == ScheduleActive || s.State == SchedulePaused }

// Upcoming says when an active schedule runs next, in its own zone, like
// "next Fri 1 Jan 08:00 PST". A paused one says "paused", since resuming
// picks its next run afresh.
func (s Schedule) Upcoming() string {
	if s.State != ScheduleActive {
		return s.State
	}
	loc, err := time.LoadLocation(s.TZ)
	if err != nil {
		loc = time.UTC
	}
	return "next " + time.Unix(s.NextAt, 0).In(loc).Format("Mon 2 Jan 15:04 MST")
}

// NewSchedule is what AddSchedule stores. Spec is read in TZ, and Command is
// stored as given.
type NewSchedule struct {
	Key         string // "" for one of sched:<random>
	Name        string
	Spec        string
	TZ          string
	Command     string
	Repo        string
	WorkspaceID int64
	CreatedBy   string
}

// ScheduleTimerKey is the dedup key of the timer for schedule id's slot.
func ScheduleTimerKey(id, slot int64) string { return fmt.Sprintf("schedule:%d:%d", id, slot) }

// AddSchedule stores n, active and anchored at now, and arms the timer of
// its first slot. A key already stored makes nothing and returns that
// schedule's id with made false. Run it in a transaction.
func AddSchedule(q Q, now int64, n NewSchedule) (id int64, made bool, err error) {
	w, err := schedule.Parse(n.Spec, n.TZ, now)
	if err != nil {
		return 0, false, err
	}
	if n.Key == "" {
		n.Key = "sched:" + rand.Text()
	}
	next := w.Next(now)
	err = q.QueryRow(`INSERT INTO schedules (key, name, spec, tz, anchor, command, repo, workspace_id, next_at,
		created_by, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(key) DO NOTHING RETURNING id`,
		n.Key, n.Name, w.Spec(), n.TZ, now, n.Command, n.Repo, n.WorkspaceID, next, n.CreatedBy, now, now).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = q.QueryRow(`SELECT id FROM schedules WHERE key = ?`, n.Key).Scan(&id)
		return id, false, err
	}
	if err != nil {
		return 0, false, err
	}
	return id, true, armSchedule(q, now, id, next)
}

const scheduleCols = `id, key, name, spec, tz, anchor, command, repo, workspace_id, state, next_at, last_at,
	last_lane, refusals, created_by, created_at, updated_at`

func scanSchedule(r interface{ Scan(...any) error }) (Schedule, error) {
	var s Schedule
	err := r.Scan(&s.ID, &s.Key, &s.Name, &s.Spec, &s.TZ, &s.Anchor, &s.Command, &s.Repo, &s.WorkspaceID,
		&s.State, &s.NextAt, &s.LastAt, &s.LastLane, &s.Refusals, &s.CreatedBy, &s.CreatedAt, &s.UpdatedAt)
	return s, err
}

func GetSchedule(q Q, id int64) (Schedule, error) {
	s, err := scanSchedule(q.QueryRow(`SELECT `+scheduleCols+` FROM schedules WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

// ListSchedules lists every schedule by id, removed ones too.
func ListSchedules(q Q) ([]Schedule, error) {
	rows, err := q.Query(`SELECT ` + scheduleCols + ` FROM schedules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Schedule
	for rows.Next() {
		s, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Advanced is what AdvanceSchedule moved a schedule to.
type Advanced struct {
	NextAt int64 // 0 when the schedule has no slot left and is done
	Missed int   // slots after the handled one that came due by now
}

// AdvanceSchedule moves active schedule id past its slot at now: the slots
// that came due since coalesce into it, next_at moves to the first slot
// after now, and that slot's timer is armed. A one-shot ends in done. lane,
// when set, is the lane the slot opens. It compares state and next_at with
// what the caller saw and returns ErrScheduleStale when either moved. Run it
// in a transaction.
func AdvanceSchedule(q Q, now, id, slot int64, lane string) (Advanced, error) {
	s, err := GetSchedule(q, id)
	if err != nil {
		return Advanced{}, err
	}
	w, err := s.When()
	if err != nil {
		return Advanced{}, err
	}
	a := Advanced{NextAt: w.Next(now), Missed: w.Missed(slot, now)}
	state := ScheduleActive
	if a.NextAt == 0 {
		state = ScheduleDone
	}
	res, err := q.Exec(`UPDATE schedules SET state = ?, next_at = ?, updated_at = ?,
		last_at = CASE WHEN ? != '' THEN ? ELSE last_at END, last_lane = CASE WHEN ? != '' THEN ? ELSE last_lane END
		WHERE id = ? AND state = 'active' AND next_at = ?`,
		state, a.NextAt, now, lane, now, lane, lane, id, slot)
	if err := changedOne(res, err); err != nil {
		return Advanced{}, err
	}
	return a, armSchedule(q, now, id, a.NextAt)
}

// SetScheduleState pauses (to paused), resumes (to active) or removes (to
// removed) schedule id. Pause and remove cancel its armed timer. Resume
// moves next_at to the first slot after now, with no catch-up for the slots
// it missed while paused, arms that slot's timer and resets the refusal
// count. A one-shot whose time passed while paused resumes to done. It
// compares the state it read, so a concurrent change makes it fail with
// ErrScheduleStale. Run it in a transaction.
func SetScheduleState(q Q, now, id int64, to string) error {
	s, err := GetSchedule(q, id)
	if err != nil {
		return err
	}
	from := s.State
	next := s.NextAt
	switch {
	case to == SchedulePaused && from == ScheduleActive, to == ScheduleRemoved && from != ScheduleRemoved:
		if _, err := q.Exec(`UPDATE timers SET cancelled_at = ? WHERE type = ? AND dedup_key LIKE ?
			AND fired_at = 0 AND cancelled_at = 0`, now, ScheduleTimer, fmt.Sprintf("schedule:%d:%%", id)); err != nil {
			return err
		}
	case to == ScheduleActive && from == SchedulePaused:
		w, err := s.When()
		if err != nil {
			return err
		}
		if next = w.Next(now); next == 0 {
			to = ScheduleDone
		}
		if err := armSchedule(q, now, id, next); err != nil {
			return err
		}
	default:
		return fmt.Errorf("schedule %d is %s, so it can't be set %s", id, from, to)
	}
	res, err := q.Exec(`UPDATE schedules SET state = ?, next_at = ?, updated_at = ?,
		refusals = CASE WHEN ? = 'paused' THEN 0 ELSE refusals END WHERE id = ? AND state = ?`,
		to, next, now, from, id, from)
	return changedOne(res, err)
}

// changedOne is ErrScheduleStale when a compare-and-set update changed no
// row.
func changedOne(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		err = ErrScheduleStale
	}
	return err
}

// armSchedule arms the timer of schedule id's slot, if it has one. A timer
// for that slot cancelled by a pause is armed again, since a resume can land
// on the slot the pause cancelled and its key is taken.
func armSchedule(q Q, now, id, slot int64) error {
	if slot == 0 {
		return nil
	}
	_, err := q.Exec(`INSERT INTO timers (fire_at, type, payload, dedup_key, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(dedup_key) DO UPDATE SET cancelled_at = 0 WHERE fired_at = 0`,
		slot, ScheduleTimer, toJSON(map[string]int64{"schedule": id, "slot": slot}), ScheduleTimerKey(id, slot), now)
	return err
}

// RefuseLimit is how many slots in a row the kernel may refuse before it
// pauses their schedule.
const RefuseLimit = 3

// ScheduleRefused counts a refused slot of schedule id. At RefuseLimit in a
// row it pauses an active schedule, which cancels its next slot's timer, and
// reports paused. Run it in a transaction.
func ScheduleRefused(q Q, now, id int64) (paused bool, err error) {
	var n int
	var state string
	err = q.QueryRow(`UPDATE schedules SET refusals = refusals + 1, updated_at = ? WHERE id = ?
		RETURNING refusals, state`, now, id).Scan(&n, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil || n < RefuseLimit || state != ScheduleActive {
		return false, err
	}
	return true, SetScheduleState(q, now, id, SchedulePaused)
}

// ScheduleOpened ends schedule id's run of refused slots: a slot opened a
// lane.
func ScheduleOpened(q Q, id int64) error {
	_, err := q.Exec(`UPDATE schedules SET refusals = 0 WHERE id = ?`, id)
	return err
}

// LastScheduleAudits lists the newest n audit rows of action about schedule
// id, oldest first. Schedule rows keep the schedule's id in Before.
func LastScheduleAudits(q Q, action string, id int64, n int) ([]AuditRow, error) {
	rows, err := q.Query(`SELECT * FROM (SELECT `+auditCols+` FROM audit WHERE action = ? AND before = ?
		ORDER BY id DESC LIMIT ?) ORDER BY id`, action, fmt.Sprint(id), n)
	if err != nil {
		return nil, err
	}
	return scanAudit(rows)
}
