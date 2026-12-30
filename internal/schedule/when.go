// Package schedule reads and steps a schedule's When: a small grammar for
// when a scheduled lane runs, in the zone of the user who made it. It is pure
// arithmetic on a clock and a zone, with no store and no model call.
//
// The grammar is the one docs/design/kernel-app-split.md sketches under
// "Schedules", plus a one-shot form:
//
//	daily HH:MM      every day
//	weekdays HH:MM   Monday to Friday
//	mon HH:MM        one day a week (mon, tue, wed, thu, fri, sat, sun)
//	every <dur>      every so often after the schedule was made, 30m or more
//	at <time>        once: HH:MM (the next one), YYYY-MM-DD HH:MM, RFC 3339,
//	                 a duration from now (90m, 2d) or unix seconds
//
// A clock time that a DST change skips runs after the gap (02:30 on a
// spring-forward day runs at 03:30). One that happens twice runs once, at
// the first. Exact DST rules are a follow-up.
package schedule

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// MinEvery is the shortest interval an every schedule may have.
const MinEvery = 30 * time.Minute

// When is a parsed schedule. Its zero value has no slots.
type When struct {
	kind   string // daily, weekdays, day, every or at
	day    time.Weekday
	hour   int
	min    int
	every  int64 // seconds
	at     int64
	anchor int64
	loc    *time.Location
}

var days = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// Parse reads spec in the IANA zone tz. anchor is when the schedule was
// made: every's slots are anchor plus whole intervals, and at's relative
// forms count from it.
func Parse(spec, tz string, anchor int64) (When, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return When{}, fmt.Errorf("unknown time zone %q: %w", tz, err)
	}
	w := When{anchor: anchor, loc: loc}
	head, rest, _ := strings.Cut(strings.TrimSpace(spec), " ")
	head, rest = strings.ToLower(head), strings.TrimSpace(rest)
	day, isDay := days[head]
	switch {
	case head == "daily" || head == "weekdays" || isDay:
		w.kind = head
		if isDay {
			w.kind, w.day = "day", day
		}
		var ok bool
		if w.hour, w.min, ok = clock(rest); !ok {
			return When{}, unreadable(spec)
		}
	case head == "every":
		d, err := time.ParseDuration(rest)
		if err != nil {
			return When{}, unreadable(spec)
		}
		if d < MinEvery {
			return When{}, fmt.Errorf("every %s is too often: the shortest is every 30m", d)
		}
		w.kind, w.every = "every", int64(d/time.Second)
	case head == "at":
		at, ok := oneShot(rest, anchor, loc)
		if !ok {
			return When{}, unreadable(spec)
		}
		if at <= anchor {
			return When{}, fmt.Errorf("schedule %q is in the past", strings.TrimSpace(spec))
		}
		w.kind, w.at = "at", at
	default:
		return When{}, unreadable(spec)
	}
	return w, nil
}

func unreadable(spec string) error {
	return fmt.Errorf("can't read schedule %q: give daily HH:MM, weekdays HH:MM, a day and a time such as "+
		"mon 09:00, every and a duration of 30m or more, or at and a time such as 09:00, 2027-01-05 09:00 or 90m",
		strings.TrimSpace(spec))
}

// clock reads HH:MM.
func clock(s string) (hour, min int, ok bool) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, 0, false
	}
	return t.Hour(), t.Minute(), true
}

// oneShot reads at's time: unix seconds, a duration or days from now, a date
// and time, RFC 3339, or HH:MM (the first one after now).
func oneShot(s string, now int64, loc *time.Location) (int64, bool) {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, true
	}
	if d, found := strings.CutSuffix(s, "d"); found {
		if n, err := strconv.Atoi(d); err == nil && n > 0 {
			t := time.Unix(now, 0).In(loc)
			return wall(t, n, t.Hour(), t.Minute(), loc) + int64(t.Second()), true
		}
	}
	if d, err := time.ParseDuration(s); err == nil {
		return now + int64(d/time.Second), true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Unix(), true
	}
	// A local date and time is read as wall fields and placed in loc by wall,
	// so one a DST change skips runs after the gap, like a clock schedule.
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04"} {
		if t, err := time.Parse(layout, s); err == nil {
			return wall(t, 0, t.Hour(), t.Minute(), loc), true
		}
	}
	if h, m, ok := clock(s); ok {
		t := time.Unix(now, 0).In(loc)
		at := wall(t, 0, h, m, loc)
		if at <= now {
			at = wall(t, 1, h, m, loc)
		}
		return at, true
	}
	return 0, false
}

// Spec is w in the form Parse reads back to the same slots, given the same
// zone and anchor: an at schedule becomes at and unix seconds.
func (w When) Spec() string {
	switch w.kind {
	case "every":
		return "every " + (time.Duration(w.every) * time.Second).String()
	case "at":
		return "at " + strconv.FormatInt(w.at, 10)
	case "day":
		return fmt.Sprintf("%s %02d:%02d", strings.ToLower(w.day.String()[:3]), w.hour, w.min)
	}
	return fmt.Sprintf("%s %02d:%02d", w.kind, w.hour, w.min)
}

// Next is w's first slot strictly after after, or 0 when it has none left.
func (w When) Next(after int64) int64 {
	switch w.kind {
	case "at":
		if w.at > after {
			return w.at
		}
		return 0
	case "every":
		return w.anchor + (w.slotsTo(after)+1)*w.every
	case "":
		return 0
	}
	t := time.Unix(after, 0).In(w.loc)
	for i := 0; i <= 7; i++ {
		at := wall(t, i, w.hour, w.min, w.loc)
		if at > after && w.on(time.Unix(at, 0).In(w.loc).Weekday()) {
			return at
		}
	}
	return 0 // unreachable: every kind has a day within a week
}

// wall is hour:min on the day plus days after t's, in loc. A time a DST
// change skips moves forward by the gap, so 02:30 on a spring-forward day is
// 03:30. time.Date alone would make it 01:30, before the time asked for. A
// time that happens twice is the first one.
func wall(t time.Time, plus, hour, min int, loc *time.Location) int64 {
	at := time.Date(t.Year(), t.Month(), t.Day()+plus, hour, min, 0, 0, loc)
	if at.Hour() != hour || at.Minute() != min {
		_, before := at.Zone()
		_, after := at.Add(6 * time.Hour).Zone()
		at = at.Add(time.Duration(after-before) * time.Second)
	}
	return at.Unix()
}

func (w When) on(d time.Weekday) bool {
	switch w.kind {
	case "weekdays":
		return d != time.Saturday && d != time.Sunday
	case "day":
		return d == w.day
	}
	return true
}

// Missed counts w's slots strictly after from and at or before now: the
// slots that came due after from while nothing fired them.
func (w When) Missed(from, now int64) int {
	if w.kind == "every" {
		return int(w.slotsTo(now) - w.slotsTo(from))
	}
	n := 0
	for s := w.Next(from); s != 0 && s <= now; s = w.Next(s) {
		n++
	}
	return n
}

// slotsTo is how many every slots are at or before t. The slots are the
// anchor plus one or more intervals: the anchor itself is when the schedule
// was made, not a slot.
func (w When) slotsTo(t int64) int64 {
	if t < w.anchor {
		return 0
	}
	return (t - w.anchor) / w.every
}
