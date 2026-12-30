package memory

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func clockAt(t *testing.T, s *store.Store, now int64, ms ...*store.Memory) *Clock {
	t.Helper()
	var list []store.Memory
	for _, m := range ms {
		list = append(list, *m)
	}
	c, err := NewClock(s.DB, now, list)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A lane-day is a day after the note was last confirmed or used on which
// a lane of its scope ran: any lane for a user note, its workspace's for a
// workspace note, its repo's for a repo note.
func TestLaneDaysCountTheScopesLanes(t *testing.T) {
	s := open(t)
	work := workspace(t, s, "work")
	u := add(t, s, 0, Note{Scope: User, Text: "user", Tier: Aging}).Note
	r := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "repo"}).Note
	w := add(t, s, 0, Note{Scope: Workspace, WorkspaceID: work, Text: "workspace"}).Note
	ran(t, s, 0, repo, 2*day, 2*day+60)                 // day 2, this repo
	ran(t, s, 0, repo, 2*day+100, 3*day+10)             // days 2 and 3, the same days again
	ran(t, s, work, "github.com/o/other", 5*day, 5*day) // day 5, another repo, in work
	ran(t, s, 0, "", 7*day, 9*day)                      // days 7 to 9, no repo
	ran(t, s, 0, repo, 20*day, 21*day)                  // after now
	c := clockAt(t, s, 10*day, &u, &r, &w)
	if got := c.LaneDays(&u); got != 6 {
		t.Fatalf("user note: %d lane-days, want 6 (days 2, 3, 5, 7, 8, 9)", got)
	}
	if got := c.LaneDays(&r); got != 2 {
		t.Fatalf("repo note: %d lane-days, want 2 (days 2 and 3)", got)
	}
	if got := c.LaneDays(&w); got != 1 {
		t.Fatalf("workspace note: %d lane-days, want 1 (day 5)", got)
	}
	// The day it was confirmed doesn't count, only the days after.
	r.ReinforcedAt = 2*day + 50
	if got := clockAt(t, s, 10*day, &r).LaneDays(&r); got != 1 {
		t.Fatalf("repo note confirmed on day 2: %d lane-days, want 1", got)
	}
}

// A run still live counts every day to now. One that exited without an end
// time counts to its last activity.
func TestLaneDaysOpenRuns(t *testing.T) {
	s := open(t)
	m := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "repo"}).Note
	ran(t, s, 0, repo, day, 0)
	if _, err := s.DB.Exec(`UPDATE runs SET phase = 'live'`); err != nil {
		t.Fatal(err)
	}
	if got := clockAt(t, s, 40*day, &m).LaneDays(&m); got != 40 {
		t.Fatalf("live run: %d lane-days, want 40", got)
	}
	if _, err := s.DB.Exec(`UPDATE runs SET phase = 'exited', last_activity_at = ?`, 4*day); err != nil {
		t.Fatal(err)
	}
	if got := clockAt(t, s, 40*day, &m).LaneDays(&m); got != 4 {
		t.Fatalf("exited run without an end: %d lane-days, want 4", got)
	}
}

// A run that never started, from a failed or pending launch, counts no
// lane-days, live or exited, so it can't age a repo's notes out.
func TestLaneDaysSkipUnstartedRuns(t *testing.T) {
	s := open(t)
	m := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "repo", Tier: Aging}).Note
	ran(t, s, 0, repo, 0, 0)
	for _, phase := range []string{"exited", "live"} {
		if _, err := s.DB.Exec(`UPDATE runs SET phase = ?, last_activity_at = ?`, phase, 40*day); err != nil {
			t.Fatal(err)
		}
		c := clockAt(t, s, 40*day, &m)
		if got := c.LaneDays(&m); got != 0 {
			t.Fatalf("%s run with no start: %d lane-days, want 0", phase, got)
		}
		if why := c.Expired(&m); why != "" {
			t.Fatalf("%s run with no start archived the note: %q", phase, why)
		}
	}
}

// A lane bound to a repo key at a verified rename counts for that key.
func TestLaneDaysBoundRepo(t *testing.T) {
	s := open(t)
	m := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "repo"}).Note
	ran(t, s, 0, "", day, 3*day)
	if _, err := s.DB.Exec(`INSERT INTO memory_lane_repos (lane_id, repo, github_id) SELECT id, ?, '1' FROM lanes`, repo); err != nil {
		t.Fatal(err)
	}
	if got := clockAt(t, s, 10*day, &m).LaneDays(&m); got != 3 {
		t.Fatalf("bound lane: %d lane-days, want 3", got)
	}
}

// Aging and unreviewed notes don't age while no lane runs in their scope,
// however long that is, and age only on the days one does. A perishable
// note keeps its calendar clock, and a pinned one is never archived but
// comes up for review.
func TestClocksCountLaneDays(t *testing.T) {
	s := open(t)
	aging := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "aging"}).Note
	un := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "unreviewed", Source: FromWorker, LaneID: "l1"}).Note
	per := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "perishable", Until: "PR 9 lands"}).Note
	pin := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "pinned", Tier: Pinned}).Note
	ran(t, s, 0, "github.com/o/other", 1, 400*day) // busy elsewhere
	if _, err := Curate(s.DB, 300*day); err != nil {
		t.Fatal(err)
	}
	if get(t, s, aging.ID).Status != Active || get(t, s, un.ID).Status != Unreviewed {
		t.Fatal("a note aged with no lane on its repo")
	}
	if m := get(t, s, per.ID); m.Status != Archived || m.ArchiveReason != "by the kernel: perishable, not reinforced in 7 days" {
		t.Fatalf("perishable: %+v", m)
	}
	if m := get(t, s, pin.ID); m.Status != Active || !Review(m, 300*day) || Review(m, PinnedReviewDays*day-1) {
		t.Fatalf("pinned: %+v, review %v", m, Review(m, 300*day))
	}
	// One lane every third day from day 301: the 14th lane-day is day 340,
	// and the 30th day 388.
	for d := int64(301); d < 400; d += 3 {
		ran(t, s, 0, repo, d*day+3600, d*day+7200)
	}
	if _, err := Curate(s.DB, 340*day-1); err != nil || get(t, s, un.ID).Status != Unreviewed {
		t.Fatalf("unreviewed archived after 13 lane-days: %v", err)
	}
	if _, err := Curate(s.DB, 340*day+7200); err != nil {
		t.Fatal(err)
	}
	if m := get(t, s, un.ID); m.Status != Archived || m.ArchiveReason != "by the kernel: unreviewed for 14 lane-days" {
		t.Fatalf("unreviewed: %+v", m)
	}
	if _, err := Curate(s.DB, 388*day+3599); err != nil || get(t, s, aging.ID).Status != Active {
		t.Fatalf("aging archived after 29 lane-days: %v", err)
	}
	if _, err := Curate(s.DB, 388*day+3600); err != nil {
		t.Fatal(err)
	}
	m := get(t, s, aging.ID)
	if m.Status != Archived || m.ArchiveReason != "by the kernel: not confirmed or used in 30 lane-days" {
		t.Fatalf("aging: %+v", m)
	}
	if get(t, s, pin.ID).Status != Active {
		t.Fatal("a pinned note was archived")
	}
	// The kernel's archive is restorable, and the copy starts a fresh clock.
	back, err := Restore(s.DB, 389*day, m.ID)
	if err != nil || back.Note.Status != Active || back.Note.Text != "aging" {
		t.Fatalf("restore: %+v %v", back.Note, err)
	}
	if why, err := Expired(s.DB, &back.Note, 389*day); err != nil || why != "" {
		t.Fatalf("restored note expired at once: %q %v", why, err)
	}
}

// A repo's unreviewed notes have 16000 bytes by default. Past that the
// least recently reinforced is archived by the kernel, saying why, and can
// be restored.
func TestUnreviewedOverflowRestores(t *testing.T) {
	s := open(t)
	big := func(i int) string { return strings.Repeat(string(rune('a'+i)), 950) }
	var first store.Memory
	var dropped []store.Memory
	for i := range 18 {
		r := add(t, s, int64(100+i), Note{Scope: Repo, Repo: repo, Text: big(i), Source: FromWorker, LaneID: "l1"})
		if i == 0 {
			first = r.Note
		}
		if i < 16 && len(r.Dropped) != 0 {
			t.Fatalf("note %d dropped %d under a 16000-byte budget", i, len(r.Dropped))
		}
		dropped = append(dropped, r.Dropped...)
	}
	if len(dropped) == 0 || dropped[0].ID != first.ID {
		t.Fatalf("dropped %+v, want #%d first", dropped, first.ID)
	}
	m := get(t, s, first.ID)
	if m.Status != Archived || !strings.HasPrefix(m.ArchiveReason, "by the kernel: unreviewed notes over their budget") {
		t.Fatalf("dropped note %+v", m)
	}
	back, err := Restore(s.DB, 300, first.ID)
	if err != nil || back.Note.Status != Unreviewed || back.Note.Text != first.Text {
		t.Fatalf("restore: %+v %v", back.Note, err)
	}
}

// A lane's origin resolves through a repo alias, and two lanes with the same
// relative origin in different checkouts are different repos.
func TestLaneDaysResolveOrigins(t *testing.T) {
	s := open(t)
	m := add(t, s, 0, Note{Scope: Repo, Repo: repo, Text: "repo"}).Note
	local := add(t, s, 0, Note{Scope: Repo, Repo: "/src/r", Text: "local"}).Note
	if _, err := s.DB.Exec(`INSERT INTO memory_repo_aliases (old_key, repo) VALUES (?, ?)`, "github.com/o/old", repo); err != nil {
		t.Fatal(err)
	}
	lane := func(id, origin, path string, d int64) {
		t.Helper()
		l := store.Lane{ID: id, Pack: "p", Title: "t", Task: "t", Repo: path, BaseBranch: "main", Branch: "b",
			State: "done", OriginURL: origin, CreatedAt: d * day, UpdatedAt: d * day}
		if err := store.InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
		r := store.Run{LaneID: id, Incarnation: 1, Token: id, Adapter: "fake", Phase: "exited", StartedAt: d * day}
		if err := store.InsertRun(s.DB, &r); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`UPDATE runs SET ended_at = ? WHERE id = ?`, d*day+60, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	lane("la", "https://github.com/o/old.git", "/src/old", 1)
	lane("lb", "git@github.com:o/old.git", "/src/old2", 2)
	lane("lc", "../r.git", "/src/a", 3)
	lane("ld", "../r.git", "/x/b", 4)
	lane("le", "../r.git", "/src/b", 5)
	c := clockAt(t, s, 10*day, &m, &local)
	if got := c.LaneDays(&m); got != 2 {
		t.Fatalf("aliased origin: %d lane-days, want 2 (days 1 and 2)", got)
	}
	if got := c.LaneDays(&local); got != 2 {
		t.Fatalf("relative origin: %d lane-days, want 2 (days 3 and 5, not 4)", got)
	}
}
