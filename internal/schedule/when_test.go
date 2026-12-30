package schedule

import (
	"strings"
	"testing"
	"time"
)

func at(t *testing.T, loc *time.Location, s string) int64 {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		t.Fatal(err)
	}
	return v.Unix()
}

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func show(loc *time.Location, v int64) string {
	if v == 0 {
		return "none"
	}
	return time.Unix(v, 0).In(loc).Format("2006-01-02 15:04 Mon MST")
}

// Each case parses a spec created at anchor and steps Next from after.
func TestNext(t *testing.T) {
	cases := []struct {
		name, spec, tz, anchor, after string
		want                          []string // successive Next results
	}{
		{"daily later today", "daily 08:00", "UTC", "2027-01-04 07:00", "2027-01-04 07:00",
			[]string{"2027-01-04 08:00 Mon UTC", "2027-01-05 08:00 Tue UTC", "2027-01-06 08:00 Wed UTC"}},
		{"daily strictly after", "daily 08:00", "UTC", "2027-01-04 07:00", "2027-01-04 08:00",
			[]string{"2027-01-05 08:00 Tue UTC"}},
		{"weekdays skip the weekend", "weekdays 09:30", "UTC", "2027-01-07 10:00", "2027-01-07 10:00",
			[]string{"2027-01-08 09:30 Fri UTC", "2027-01-11 09:30 Mon UTC", "2027-01-12 09:30 Tue UTC"}},
		{"one day a week", "Wed 18:00", "UTC", "2027-01-04 07:00", "2027-01-06 18:00",
			[]string{"2027-01-13 18:00 Wed UTC", "2027-01-20 18:00 Wed UTC"}},
		{"every from the anchor", "every 6h", "UTC", "2027-01-04 07:10", "2027-01-04 07:10",
			[]string{"2027-01-04 13:10 Mon UTC", "2027-01-04 19:10 Mon UTC", "2027-01-05 01:10 Tue UTC"}},
		{"every in the zone", "every 45m", "America/Los_Angeles", "2027-01-04 07:00", "2027-01-04 09:00",
			[]string{"2027-01-04 09:15 Mon PST", "2027-01-04 10:00 Mon PST"}},
		{"daily in the zone", "daily 08:00", "America/Los_Angeles", "2027-01-04 07:00", "2027-01-04 07:00",
			[]string{"2027-01-04 08:00 Mon PST", "2027-01-05 08:00 Tue PST"}},
		{"at a date and time", "at 2027-01-05 09:00", "UTC", "2027-01-04 07:00", "2027-01-04 07:00",
			[]string{"2027-01-05 09:00 Tue UTC", "none"}},
		{"at a time today", "at 09:00", "UTC", "2027-01-04 07:00", "2027-01-04 07:00",
			[]string{"2027-01-04 09:00 Mon UTC", "none"}},
		{"at a time tomorrow", "at 06:00", "UTC", "2027-01-04 07:00", "2027-01-04 07:00",
			[]string{"2027-01-05 06:00 Tue UTC", "none"}},
		{"at a duration", "at 90m", "UTC", "2027-01-04 07:00", "2027-01-04 07:00",
			[]string{"2027-01-04 08:30 Mon UTC", "none"}},
		{"at days", "at 2d", "UTC", "2027-01-04 07:00", "2027-01-04 07:00",
			[]string{"2027-01-06 07:00 Wed UTC", "none"}},
		{"at RFC 3339", "at 2027-01-05T09:00:00Z", "America/Los_Angeles", "2027-01-04 07:00", "2027-01-04 07:00",
			[]string{"2027-01-05 01:00 Tue PST", "none"}},
		// 02:30 doesn't exist on 2027-03-14 in Los Angeles: it runs at 03:30.
		{"DST skipped hour", "daily 02:30", "America/Los_Angeles", "2027-03-12 12:00", "2027-03-13 12:00",
			[]string{"2027-03-14 03:30 Sun PDT", "2027-03-15 02:30 Mon PDT"}},
		// A one-shot inside the 2027-03-14 gap in New York runs after it,
		// and isn't refused as past when made before the gap.
		{"at in the DST gap", "at 2027-03-14 02:30", "America/New_York", "2027-03-14 01:45", "2027-03-14 01:45",
			[]string{"2027-03-14 03:30 Sun EDT", "none"}},
		{"at T in the DST gap", "at 2027-03-14T02:30", "America/New_York", "2027-03-14 01:45", "2027-03-14 01:45",
			[]string{"2027-03-14 03:30 Sun EDT", "none"}},
		{"at days into the DST gap", "at 1d", "America/New_York", "2027-03-13 02:30", "2027-03-13 02:30",
			[]string{"2027-03-14 03:30 Sun EDT", "none"}},
		// A one-shot in the hour that happens twice runs at the first.
		{"at in the DST overlap", "at 2027-11-07 01:30", "America/New_York", "2027-11-06 12:00", "2027-11-06 12:00",
			[]string{"2027-11-07 01:30 Sun EDT", "none"}},
		// 01:30 happens twice on 2027-11-07 in Los Angeles: it runs once.
		{"DST repeated hour", "daily 01:30", "America/Los_Angeles", "2027-11-05 12:00", "2027-11-06 12:00",
			[]string{"2027-11-07 01:30 Sun PDT", "2027-11-08 01:30 Mon PST"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc := zone(t, tc.tz)
			w, err := Parse(tc.spec, tc.tz, at(t, loc, tc.anchor))
			if err != nil {
				t.Fatal(err)
			}
			after := at(t, loc, tc.after)
			for i, want := range tc.want {
				next := w.Next(after)
				if got := show(loc, next); got != want {
					t.Fatalf("Next #%d after %s = %s, want %s", i, show(loc, after), got, want)
				}
				if next != 0 && next <= after {
					t.Fatalf("Next(%d) = %d, not strictly after", after, next)
				}
				after = next
			}
		})
	}
}

// The stored spec parses back to the same schedule, so a row's spec is
// enough to step it after a restart.
func TestSpecRoundTrip(t *testing.T) {
	anchor := at(t, time.UTC, "2027-01-04 07:00")
	for spec, want := range map[string]string{
		"daily 08:00":         "daily 08:00",
		" Weekdays  9:05 ":    "weekdays 09:05",
		"MON 09:00":           "mon 09:00",
		"every 90m":           "every 1h30m0s",
		"at 09:00":            "at 1799053200",
		"at 2027-01-05 09:00": "at 1799139600",
	} {
		w, err := Parse(spec, "UTC", anchor)
		if err != nil {
			t.Fatalf("Parse(%q): %v", spec, err)
		}
		if w.Spec() != want {
			t.Fatalf("Parse(%q).Spec() = %q, want %q", spec, w.Spec(), want)
		}
		again, err := Parse(w.Spec(), "UTC", anchor)
		if err != nil {
			t.Fatalf("Parse(%q): %v", w.Spec(), err)
		}
		if again.Next(anchor) != w.Next(anchor) {
			t.Fatalf("%q steps to %d, its spec %q to %d", spec, w.Next(anchor), w.Spec(), again.Next(anchor))
		}
	}
}

func TestParseRefuses(t *testing.T) {
	anchor := at(t, time.UTC, "2027-01-04 07:00")
	for spec, want := range map[string]string{
		"":                    "can't read schedule",
		"hourly":              "can't read schedule",
		"daily":               "can't read schedule",
		"daily 25:00":         "can't read schedule",
		"daily 8am":           "can't read schedule",
		"fri":                 "can't read schedule",
		"funday 09:00":        "can't read schedule",
		"every 29m":           "every 29m0s is too often: the shortest is every 30m",
		"every -1h":           "every -1h0m0s is too often",
		"every soon":          "can't read schedule",
		"at":                  "can't read schedule",
		"at whenever":         "can't read schedule",
		"at 2027-01-01 09:00": "is in the past",
		"daily 08:00 extra":   "can't read schedule",
	} {
		_, err := Parse(spec, "UTC", anchor)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) = %v, want an error with %q", spec, err, want)
		}
	}
	if _, err := Parse("daily 08:00", "Mars/Olympus", anchor); err == nil || !strings.Contains(err.Error(), "Mars/Olympus") {
		t.Errorf("an unknown zone parsed: %v", err)
	}
}

func TestMissed(t *testing.T) {
	cases := []struct {
		spec, from, now string
		want            int
	}{
		{"daily 08:00", "2027-01-04 08:00", "2027-01-04 09:00", 0},
		{"daily 08:00", "2027-01-04 08:00", "2027-01-05 08:00", 1},
		{"daily 08:00", "2027-01-04 08:00", "2027-01-07 07:59", 2},
		{"weekdays 08:00", "2027-01-08 08:00", "2027-01-11 09:00", 1}, // Fri to Mon
		{"every 30m", "2027-01-04 08:00", "2027-01-04 09:45", 3},
		{"every 30m", "2027-01-04 08:00", "2027-01-04 08:29", 0},
		{"at 2027-01-04 08:00", "2027-01-04 08:00", "2027-01-09 08:00", 0},
	}
	anchor := at(t, time.UTC, "2027-01-04 07:00")
	for _, tc := range cases {
		w, err := Parse(tc.spec, "UTC", anchor)
		if err != nil {
			t.Fatal(err)
		}
		if got := w.Missed(at(t, time.UTC, tc.from), at(t, time.UTC, tc.now)); got != tc.want {
			t.Errorf("%s: Missed(%s, %s) = %d, want %d", tc.spec, tc.from, tc.now, got, tc.want)
		}
	}
}
