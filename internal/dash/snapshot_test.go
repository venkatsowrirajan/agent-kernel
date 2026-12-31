package dash

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

const (
	now   = int64(100_000)
	stale = supervisor.DefaultBusyStale
)

type fixture struct {
	t    *testing.T
	s    *store.Store
	path string
	n    int // lanes made, for created_at
	// serveRO has demoServer read ak.db through the fixture's handle, as
	// the Metrics tab must.
	serveRO bool
}

func newFixture(t *testing.T) *fixture {
	path := filepath.Join(t.TempDir(), "ak.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &fixture{t: t, s: s, path: path}
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.s.DB.Exec(q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) lane(q store.Q, id, state string, tweak func(*store.Lane)) *store.Lane {
	f.t.Helper()
	f.n++
	l := &store.Lane{ID: id, Pack: "dev", Title: id, Task: "t", Repo: "/r", BaseBranch: "main", Branch: "ak/" + id,
		WorktreeState: "none", State: state, CreatedAt: int64(f.n), UpdatedAt: int64(f.n)}
	if tweak != nil {
		tweak(l)
	}
	if err := store.InsertLane(q, l); err != nil {
		f.t.Fatal(err)
	}
	return l
}

func (f *fixture) run(l *store.Lane, busy string, at int64) int64 {
	f.t.Helper()
	r := &store.Run{LaneID: l.ID, Incarnation: 1, Token: "tok-" + l.ID, Adapter: "stub", Phase: store.PhaseLive,
		StartedAt: at}
	if err := store.InsertRun(f.s.DB, r); err != nil {
		f.t.Fatal(err)
	}
	f.exec(`UPDATE runs SET busy = ?, last_hook_at = ?, last_activity_at = ?, nudges = 1 WHERE id = ?`, busy, at, at, r.ID)
	f.exec(`UPDATE lanes SET current_run_id = ? WHERE id = ?`, r.ID, l.ID)
	return r.ID
}

func (f *fixture) dead(laneID string, runID int64, typ string) {
	f.t.Helper()
	id, _, err := store.InsertEvent(f.s.DB, now-50, store.NewEvent{Source: "kernel", Type: typ, LaneID: laneID,
		RunID: runID, DedupKey: fmt.Sprintf("dead:%s:%s", laneID, typ)})
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`UPDATE events SET status = 'dead', attempts = 5, last_error = 'boom', done_at = ? WHERE id = ?`, now-40, id)
}

// live makes ten lanes that aren't closed, one of each kind of view, and a
// closed lane with a dead event.
func (f *fixture) live() {
	f.t.Helper()
	db := f.s.DB
	f.run(f.lane(db, "busy", string(lane.Running), nil), adapter.HookBusy, now-10)
	f.run(f.lane(db, "idle", string(lane.Running), nil), adapter.HookIdle, now-100)
	f.lane(db, "asks", string(lane.Parked), func(l *store.Lane) { l.ParkedReason = lane.ReasonDecision })
	if err := store.InsertDecision(db, &store.Decision{LaneID: "asks", Question: "which?",
		Options: []string{"a", "b"}, CreatedAt: now - 30}); err != nil {
		f.t.Fatal(err)
	}
	f.lane(db, "failed", string(lane.Failed), func(l *store.Lane) { l.OutcomeReason = "tests broke" })
	if err := store.Audit(db, store.AuditRow{At: now - 20, Actor: string(lane.Worker), LaneID: "failed",
		Action: "fail", Before: "running", After: "failed", Detail: "tests broke"}); err != nil {
		f.t.Fatal(err)
	}
	f.lane(db, "done", string(lane.Done), func(l *store.Lane) { l.WorktreeState = "present" })
	m := &store.Message{LaneID: "done", Text: "also fix X", CreatedAt: now - 15}
	if err := store.InsertMessage(db, m); err != nil {
		f.t.Fatal(err)
	}
	f.lane(db, "queued", string(lane.Queued), nil)
	f.lane(db, "verifying", string(lane.Verifying), func(l *store.Lane) { l.VerifyStep = "checks" })
	f.lane(db, "following", string(lane.Following), func(l *store.Lane) { l.PRURL = "https://github.com/o/r/pull/1" })
	stuck := f.lane(db, "stuck", string(lane.Running), nil)
	f.dead(stuck.ID, f.run(stuck, adapter.HookBusy, now-5), "kernel.run_exited")
	f.lane(db, "paused", string(lane.Parked), func(l *store.Lane) { l.ParkedReason = lane.ReasonPaused })
	f.lane(db, "old-dead", string(lane.Closed), nil)
	f.dead("old-dead", 0, "kernel.cleanup")
}

// closed makes n closed lanes with merged PRs in one transaction, each newer
// than the last.
func (f *fixture) closed(n int) {
	f.t.Helper()
	if err := f.s.Tx(func(tx *sql.Tx) error {
		for i := 0; i < n; i++ {
			f.lane(tx, fmt.Sprintf("closed-%d", f.n), string(lane.Closed), func(l *store.Lane) {
				l.UpdatedAt += 1000
				l.PRURL = fmt.Sprintf("https://github.com/o/r/pull/%d", f.n)
			})
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) reader() *store.Store {
	f.t.Helper()
	r, err := store.OpenReadOnly(f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { r.Close() })
	return r
}

// notes is what chat shows of each item.
func notes(items []supervisor.AttentionItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, fmt.Sprintf("%s %+v", it.Key, it.Note()))
	}
	return out
}

func TestSnapshotMatchesStatusAndAttention(t *testing.T) {
	f := newFixture(t)
	f.live()
	f.closed(RecentClosed - 10)
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	views, err := supervisor.Status(f.s, now, stale)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(snap.Lanes, views) {
		t.Fatalf("snapshot lanes differ from Status:\n%+v\nwant\n%+v", snap.Lanes, views)
	}
	items, _, err := supervisor.Attention(f.s, now, stale)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := notes(snap.Items), notes(items); !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot items:\n%q\nwant\n%q", got, want)
	}
	if len(items) < 6 {
		t.Fatalf("the fixture raised only %q", notes(items))
	}
	// Each view as the per-lane reads build it.
	for _, v := range views {
		var want supervisor.LaneView
		want.Lane = v.Lane
		if want.ReasonByWorker, err = supervisor.ReasonByWorker(f.s.DB, &v.Lane); err != nil {
			t.Fatal(err)
		}
		if v.CurrentRunID != 0 {
			if want.Run, err = store.GetRun(f.s.DB, v.CurrentRunID); err != nil {
				t.Fatal(err)
			}
		}
		if want.Questions, err = store.Decisions(f.s.DB, v.ID, true); err != nil {
			t.Fatal(err)
		}
		ms, err := store.Messages(f.s.DB, v.ID, true)
		if err != nil {
			t.Fatal(err)
		}
		want.Unread = supervisor.Unread(&v.Lane, ms)
		if want.Dead, err = store.ListEvents(f.s.DB, "dead", v.ID, 5); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(v.Run, want.Run) || !reflect.DeepEqual(v.Questions, want.Questions) ||
			!reflect.DeepEqual(v.Unread, want.Unread) || !reflect.DeepEqual(v.Dead, want.Dead) ||
			v.ReasonByWorker != want.ReasonByWorker {
			t.Fatalf("lane %s:\n%+v\nwant\n%+v", v.ID, v, want)
		}
	}
}

// countQ counts the statements run through it.
type countQ struct {
	store.Q
	n int
}

func (c *countQ) Exec(q string, args ...any) (sql.Result, error) { c.n++; return c.Q.Exec(q, args...) }
func (c *countQ) Query(q string, args ...any) (*sql.Rows, error) { c.n++; return c.Q.Query(q, args...) }
func (c *countQ) QueryRow(q string, args ...any) *sql.Row        { c.n++; return c.Q.QueryRow(q, args...) }

func (f *fixture) count(r *store.Store) (int, *Snapshot) {
	f.t.Helper()
	tx, err := r.DB.Begin()
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	q := &countQ{Q: tx}
	snap, err := collect(q, now, stale)
	if err != nil {
		f.t.Fatal(err)
	}
	return q.n, snap
}

func TestSnapshotQueriesDontGrowWithHistory(t *testing.T) {
	f := newFixture(t)
	f.live()
	f.closed(RecentClosed + 10)
	r := f.reader()
	before, _ := f.count(r)
	f.closed(5000 - RecentClosed - 10)
	after, snap := f.count(r)
	if after != before {
		t.Fatalf("%d queries with 5,000 closed lanes, %d with %d", after, before, RecentClosed+10)
	}
	if len(snap.Lanes) != 11+RecentClosed {
		t.Fatalf("snapshot has %d lanes, want the 11 that can raise attention and %d closed", len(snap.Lanes),
			RecentClosed)
	}
	// The old closed lane's dead event keeps its lane, as chat shows it.
	items, _, err := supervisor.Attention(f.s, now, stale)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := notes(snap.Items), notes(items); !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot items:\n%q\nwant\n%q", got, want)
	}
}

func TestSnapshotEndsItsTransaction(t *testing.T) {
	f := newFixture(t)
	f.live()
	r := f.reader()
	if _, err := Collect(context.Background(), r, now, stale); err != nil {
		t.Fatal(err)
	}
	if n := r.DB.Stats().InUse; n != 0 {
		t.Fatalf("%d connections still in use after the snapshot", n)
	}
	// A reader still in a transaction would pin the WAL, and the writer's
	// checkpoint couldn't truncate it.
	f.exec(`INSERT INTO meta (key, value) VALUES ('after', 'snapshot')`)
	c, err := f.s.DB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ExecContext(context.Background(), `PRAGMA busy_timeout = 100`); err != nil {
		t.Fatal(err)
	}
	var busy, frames, done int
	if err := c.QueryRowContext(context.Background(), `PRAGMA wal_checkpoint(TRUNCATE)`).
		Scan(&busy, &frames, &done); err != nil || busy != 0 {
		t.Fatalf("checkpoint busy %d (%v): a read transaction is still open", busy, err)
	}
}

// The snapshot carries the leader's heartbeat, nil when it recorded none.
func TestCollectHeartbeat(t *testing.T) {
	f := newFixture(t)
	epoch, err := store.BumpEpoch(f.s.DB, store.Leader{PID: 1})
	if err != nil {
		t.Fatal(err)
	}
	r := f.reader()
	snap, err := Collect(context.Background(), r, now, stale)
	if err != nil || snap.Heartbeat != nil {
		t.Fatalf("no heartbeat recorded: %+v %v", snap, err)
	}
	if err := store.SetHeartbeat(f.s.DB, epoch, store.Heartbeat{At: now - 4, Event: 3, Ticked: true}); err != nil {
		t.Fatal(err)
	}
	snap, err = Collect(context.Background(), r, now, stale)
	if err != nil {
		t.Fatal(err)
	}
	if want := (supervisor.Heartbeat{LastTick: now - 4, Ticked: true, AgeSeconds: 4, LastEvent: 3, PID: 1, Limit: supervisor.HeartbeatStuck}); snap.Heartbeat == nil || *snap.Heartbeat != want {
		t.Fatalf("heartbeat %+v, want %+v", snap.Heartbeat, want)
	}
}

// The snapshot reads a lane's PR record after the poller finished with it,
// which is what moves a done lane nobody follows to Merged.
func TestCollectReadsFinishedPRs(t *testing.T) {
	f := newFixture(t)
	f.lane(f.s.DB, "ldone", "done", func(l *store.Lane) {
		l.PRURL, l.Follow, l.Delivery = "https://example.invalid/o/r/pull/1", "off", "pr"
	})
	if err := store.SaveForgePR(f.s.DB, &store.ForgePR{LaneID: "ldone", PRURL: "https://example.invalid/o/r/pull/1",
		Status: `{"state":"MERGED"}`, ReadAt: now - 30, PolledAt: now - 30, Finished: true}); err != nil {
		t.Fatal(err)
	}
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	if pr := snap.PRs["ldone"]; pr == nil || !pr.Finished {
		t.Fatalf("the snapshot lacks the finished PR record: %+v", snap.PRs)
	}
	b := board(snap, true, "", "")
	for _, col := range b.Columns {
		for _, c := range col.Cards {
			if c.V.ID == "ldone" && col.Key != ColMerged {
				t.Errorf("a done lane whose PR read says merged sits under %s", col.Key)
			}
		}
	}
	if len(b.Columns[len(b.Columns)-1].Cards) != 1 {
		t.Error("the done lane whose PR merged isn't under Merged")
	}
}

// schedules adds four schedules. The lists show two of them, the active
// Morning digest and an unnamed paused one, and leave out the other two,
// Gone (removed) and Once (done).
func (f *fixture) schedules() {
	f.t.Helper()
	for _, n := range []struct{ name, spec, state string }{
		{"Morning digest", "daily 08:00", store.ScheduleActive}, {"", "mon 09:00", store.SchedulePaused},
		{"Gone", "daily 10:00", store.ScheduleRemoved}, {"Once", "daily 11:00", store.ScheduleDone},
	} {
		err := f.s.Tx(func(tx *sql.Tx) error {
			id, _, err := store.AddSchedule(tx, now, store.NewSchedule{Name: n.name, Spec: n.spec, TZ: "America/New_York",
				Command: `{"task":"x"}`, Repo: "/src/agent-kernel", WorkspaceID: 1})
			if err != nil || n.state == store.ScheduleActive {
				return err
			}
			_, err = tx.Exec(`UPDATE schedules SET state = ? WHERE id = ?`, n.state, id)
			return err
		})
		if err != nil {
			f.t.Fatal(err)
		}
	}
}

// The snapshot carries the active and paused schedules, and a workspace's
// view keeps only its own.
func TestSnapshotSchedules(t *testing.T) {
	f := newFixture(t)
	f.schedules()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range snap.Schedules {
		got = append(got, s.Spec+" "+s.State)
	}
	if strings.Join(got, ", ") != "daily 08:00 active, mon 09:00 paused" {
		t.Fatalf("snapshot schedules: %q", got)
	}
	snap.Workspaces = []store.Workspace{{ID: 0, Name: "default"}, {ID: 1, Name: "feeds"}}
	if in, _ := snap.In("feeds"); len(in.Schedules) != 2 {
		t.Errorf("feeds lists %d schedules, want 2", len(in.Schedules))
	}
	if in, _ := snap.In("default"); len(in.Schedules) != 0 {
		t.Errorf("default lists another workspace's schedules: %+v", in.Schedules)
	}
}
