package captain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/schedule"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// ScheduleSetArg is set_schedule's input.
type ScheduleSetArg struct {
	ID     int64  `json:"id" jsonschema:"schedule id from list_schedules"`
	Action string `json:"action" jsonschema:"pause, resume or remove. Resume runs next at the first slot after now, with no catch-up for slots missed while paused. Remove keeps the row, so list_schedules with all still shows it"`
}

// ScheduleListArg is list_schedules' input.
type ScheduleListArg struct {
	All bool `json:"all,omitempty" jsonschema:"include removed schedules"`
}

// scheduleSpec turns submit's every or at into a schedule spec: every takes
// daily HH:MM, weekdays HH:MM, a day and a time, or a duration, and at a
// time.
func scheduleSpec(every, at string) (string, error) {
	every, at = strings.TrimSpace(every), strings.TrimSpace(at)
	switch {
	case every != "" && at != "":
		return "", errors.New("give every or at, not both")
	case at != "":
		return "at " + at, nil
	}
	head, _, _ := strings.Cut(strings.ToLower(every), " ")
	if _, err := time.ParseDuration(head); err == nil {
		return "every " + every, nil
	}
	return every, nil
}

// Schedule stores cmd to be submitted at each slot of every, or once at at,
// after submit's checks. The schedule is read in the user's zone. A key
// already stored makes nothing and returns that schedule.
func (c *Service) Schedule(cmd supervisor.Command, every, at, name, key string) (string, error) {
	spec, err := scheduleSpec(every, at)
	if err != nil {
		return "", err
	}
	// The CLI skips the setup preflight, as ak submit does.
	warn, err := c.checkSubmit(&cmd, !c.CLI)
	if err != nil {
		return "", err
	}
	note := c.supervisorNote() + warn
	tz, zoned := schedule.LocalZone()
	id, made, err := supervisor.AddSchedule(c.S, c.now(), c.gh(), cmd, store.NewSchedule{Key: strings.TrimSpace(key),
		Name: strings.TrimSpace(name), Spec: spec, TZ: tz, CreatedBy: c.actor()})
	if err != nil {
		return "", err
	}
	s, err := store.GetSchedule(c.S.DB, id)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if !made {
		fmt.Fprintf(&b, "a schedule with key %q already exists, so nothing new was made:\n", s.Key)
	}
	b.WriteString(scheduleLine(s) + "\n")
	if made && !zoned {
		b.WriteString("zone: UTC, since neither TZ nor /etc/localtime names a zone.\n")
	}
	fmt.Fprintf(&b, "%s\nnext: each run opens a lane with this task, skipped while the last one is still open. "+
		"%s shows it, %s pauses, resumes or removes it.", note, c.tool("list_schedules"), c.tool("set_schedule"))
	return b.String(), nil
}

// ListSchedules lists the schedules, removed ones too when all is set.
func (c *Service) ListSchedules(all bool) (string, error) {
	ss, err := store.ListSchedules(c.S.DB)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, s := range ss {
		if s.State == store.ScheduleRemoved && !all {
			continue
		}
		b.WriteString(scheduleLine(s) + "\n")
	}
	if b.Len() == 0 {
		return "no schedules.", nil
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// SetSchedule pauses, resumes or removes schedule id.
func (c *Service) SetSchedule(id int64, action string) (string, error) {
	s, err := store.GetSchedule(c.S.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		return "", fmt.Errorf("no schedule %d: %s shows them", id, c.tool("list_schedules"))
	}
	if err != nil {
		return "", err
	}
	if err := c.actsIn(s.WorkspaceID, fmt.Sprintf("schedule %d", id), fmt.Sprintf("schedule %s %d", action, id)); err != nil {
		return "", err
	}
	if s, err = supervisor.SetSchedule(c.S, c.now(), id, action, c.actor()); err != nil {
		return "", err
	}
	return scheduleLine(s), nil
}

// actor is who a schedule change is by, for its row and audit.
func (c *Service) actor() string {
	if c.CLI {
		return "cli"
	}
	return "captain"
}

// scheduleLine is one schedule for a list: id, name, when, zone, next run
// in the schedule's zone, last lane and state.
func scheduleLine(s store.Schedule) string {
	name := ""
	if s.Name != "" {
		name = fmt.Sprintf(" %q", s.Name)
	}
	next := "none"
	if s.State == store.ScheduleActive && s.NextAt != 0 {
		next = supervisor.SlotTime(s, s.NextAt)
	}
	last := "none yet"
	if s.LastLane != "" {
		last = s.LastLane
	}
	return fmt.Sprintf("schedule %d%s: %s, %s in %s, next run %s, last lane %s", s.ID, name, s.State, s.Spec, s.TZ,
		next, last)
}
