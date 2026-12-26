package supervisor

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

func readBeat(t *testing.T, e *env) store.Heartbeat {
	t.Helper()
	h, pid, known, err := store.LeaderHeartbeat(e.sv.S.DB)
	if err != nil || !known || pid != e.sv.lock.Owner.PID {
		t.Fatalf("heartbeat: %+v pid %d known=%v %v", h, pid, known, err)
	}
	return h
}

// A ticking supervisor records its heartbeat, at most once every
// HeartbeatEvery, with the last event it applied.
func TestHeartbeatAdvances(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, adapter.Caps{}, nil)
	if h := readBeat(t, e); h.Ticked || h.At != e.clk.Now() {
		t.Fatalf("heartbeat at open: %+v", h)
	}

	e.tickOnce()
	first := readBeat(t, e)
	if !first.Ticked || first.At != e.clk.Now() || first.Event != 0 {
		t.Fatalf("first heartbeat %+v at %d", first, e.clk.Now())
	}

	e.submit("x")
	e.clk.Add(HeartbeatEvery - 1)
	e.tickOnce()
	if h := readBeat(t, e); h != first {
		t.Fatalf("heartbeat written again within %ds: %+v, was %+v", HeartbeatEvery, h, first)
	}

	// A pr lane's submit looks up the base PR off the tick, so its event
	// stays claimed until a tick after that lookup ends takes the result.
	e.waitDeliveries()
	e.clk.Add(1)
	e.tickOnce()
	h := readBeat(t, e)
	var last int64
	if err := e.sv.S.DB.QueryRow(`SELECT MAX(id) FROM events WHERE status = 'done'`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if h.At != e.clk.Now() || h.Event == 0 || h.Event != last {
		t.Fatalf("heartbeat did not advance: %+v, last acked event %d", h, last)
	}

	hb, err := ReadHeartbeat(e.sv.S.DB, h.At+HeartbeatStuck+1)
	if err != nil || hb == nil || !hb.Stuck || hb.Describe() != "last tick 1m1s ago" {
		t.Fatalf("stuck heartbeat read as %+v %v", hb, err)
	}
	if hb, _ := ReadHeartbeat(e.sv.S.DB, h.At+HeartbeatStuck); hb.Stuck {
		t.Fatalf("heartbeat at the limit read as stuck: %+v", hb)
	}

	// A handler error is no handled event: the event is released for a
	// retry and the heartbeat keeps the last event acked.
	bad, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "kernel", Type: "kernel.run_exited",
		RunID: 999999, DedupKey: "heartbeat-test-bad"})
	if err != nil {
		t.Fatal(err)
	}
	e.clk.Add(HeartbeatEvery)
	e.tickOnce()
	var status, lastErr string
	if err := e.sv.S.DB.QueryRow(`SELECT status, last_error FROM events WHERE id = ?`, bad).Scan(&status, &lastErr); err != nil {
		t.Fatal(err)
	}
	if status == "done" || lastErr == "" {
		t.Fatalf("bad event %d is %s (%q), want it failed", bad, status, lastErr)
	}
	if after := readBeat(t, e); after.At != e.clk.Now() || after.Event != h.Event {
		t.Fatalf("heartbeat after a handler error %+v, want event %d kept", after, h.Event)
	}

	// A newer leader that records nothing, as one built before heartbeats,
	// leaves this one's record unknown rather than stale.
	if _, err := store.BumpEpoch(e.sv.S.DB, store.Leader{PID: 1}); err != nil {
		t.Fatal(err)
	}
	if hb, err := ReadHeartbeat(e.sv.S.DB, h.At+3600); hb != nil || err != nil || hb.Describe() != "no heartbeat recorded" {
		t.Fatalf("an older epoch's heartbeat read as %+v %v", hb, err)
	}
}

// A leader whose ticks never finish ages from its start and goes stale,
// rather than reading as unknown forever.
func TestHeartbeatNoFinishedTick(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, adapter.Caps{}, nil)
	opened := e.clk.Now()
	if _, err := e.sv.S.DB.Exec(`ALTER TABLE timers RENAME TO timers_gone`); err != nil {
		t.Fatal(err)
	}
	if err := e.sv.Tick(); err == nil {
		t.Fatal("tick did not fail")
	}
	e.clk.Add(HeartbeatStuck + 1)
	if err := e.sv.Tick(); err == nil {
		t.Fatal("tick did not fail")
	}
	hb, err := ReadHeartbeat(e.sv.S.DB, e.clk.Now())
	if err != nil || hb == nil || hb.Ticked || hb.LastTick != opened || !hb.Stuck ||
		!strings.Contains(hb.Describe(), "started 1m1s ago, no finished tick yet") {
		t.Fatalf("heartbeat with no finished tick: %+v %v", hb, err)
	}

	if _, err := e.sv.S.DB.Exec(`ALTER TABLE timers_gone RENAME TO timers`); err != nil {
		t.Fatal(err)
	}
	e.tickOnce()
	if h := readBeat(t, e); !h.Ticked || h.At != e.clk.Now() {
		t.Fatalf("heartbeat after the first finished tick: %+v", h)
	}
}

// A clock that steps back writes the heartbeat at once, rather than leave it
// in the future until the clock catches up.
func TestHeartbeatClockBack(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, adapter.Caps{}, nil)
	e.tickOnce()
	e.clk.Add(-30)
	e.tickOnce()
	if h := readBeat(t, e); h.At != e.clk.Now() {
		t.Fatalf("heartbeat after the clock stepped back: %+v, now %d", h, e.clk.Now())
	}
}

// The stuck limit grows with a long tick interval, so a healthy supervisor
// run with -interval 90s doesn't read as stuck between ticks.
func TestHeartbeatInterval(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, adapter.Caps{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Run ticks once, then returns
	if err := e.sv.Run(ctx, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	h := readBeat(t, e)
	if h.Interval != 90 {
		t.Fatalf("heartbeat %+v, want interval 90", h)
	}
	if hb, _ := ReadHeartbeat(e.sv.S.DB, h.At+270); hb == nil || hb.Stuck || hb.Limit != 270 {
		t.Fatalf("three intervals in: %+v", hb)
	}
	if hb, _ := ReadHeartbeat(e.sv.S.DB, h.At+271); hb == nil || !hb.Stuck {
		t.Fatalf("past three intervals: %+v", hb)
	}
	if StuckAfter(2) != HeartbeatStuck || StuckAfter(0) != HeartbeatStuck {
		t.Fatal("a short interval must keep the HeartbeatStuck floor")
	}
}

// stalledDeliverTimeout bounds a stalled delivery in these tests. Its
// deadline starts before the stall, so it covers the stall and the push
// after release. 5s ran out on a loaded host, and the release ends the
// stall long before this.
const stalledDeliverTimeout = 2 * time.Minute

// stallDelivery leaves lane id's delivery claimed and stalled before its
// push, returning the kernel.deliver event and the release.
func stallDelivery(e *env) (laneID string, deliver int64, release func()) {
	e.t.Helper()
	id := e.submit("task")
	e.tick()
	r := e.runOf(id)
	release = e.holdPush(id)
	e.commit(r, "a.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete})
	e.tickOnce()
	if len(e.sv.deliveries) != 1 {
		e.t.Fatalf("%d deliveries running, want 1", len(e.sv.deliveries))
	}
	for deliver = range e.sv.deliveries {
	}
	return id, deliver, release
}

// A delivery's event can be acked after a later event: the heartbeat keeps
// the highest event handled.
func TestHeartbeatLastEventHighest(t *testing.T) {
	e := newEnv(t, hooked, func(c *Config) { c.DeliverTimeout = stalledDeliverTimeout })
	_, deliver, release := stallDelivery(e)
	later, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "nosuch", Type: "nosuch.event",
		DedupKey: "heartbeat-test-later"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.sv.drain(200); err != nil {
		t.Fatal(err)
	}
	if later <= deliver || e.sv.lastEvent != later {
		t.Fatalf("last event %d after handling %d (delivery %d)", e.sv.lastEvent, later, deliver)
	}
	release()
	e.waitDeliveries()
	if err := e.sv.finishDeliveries(); err != nil {
		t.Fatal(err)
	}
	if ev, err := store.GetEvent(e.sv.S.DB, deliver); err != nil || ev.Status != "done" {
		t.Fatalf("delivery event %d: %+v %v", deliver, ev, err)
	}
	if e.sv.lastEvent != later {
		t.Fatalf("last event %d after the delivery acked %d, want %d kept", e.sv.lastEvent, deliver, later)
	}
}

// An event whose ack fails to commit is released for a retry, not handled.
func TestHeartbeatCommitFailure(t *testing.T) {
	e := newEnv(t, hooked, func(c *Config) { c.DeliverTimeout = stalledDeliverTimeout })
	_, deliver, release := stallDelivery(e)
	before := e.sv.lastEvent
	if before >= deliver {
		t.Fatalf("last event %d at or past the delivery %d", before, deliver)
	}
	if _, err := e.sv.S.DB.Exec(fmt.Sprintf(`CREATE TRIGGER heartbeat_test_no_ack BEFORE UPDATE OF status ON events
		WHEN NEW.id = %d AND NEW.status = 'done' BEGIN SELECT RAISE(ABORT, 'no ack in this test'); END`, deliver)); err != nil {
		t.Fatal(err)
	}
	release()
	e.waitDeliveries()
	if err := e.sv.finishDeliveries(); err != nil {
		t.Fatal(err)
	}
	ev, err := store.GetEvent(e.sv.S.DB, deliver)
	if err != nil || ev.Status == "done" || !strings.Contains(ev.LastError, "no ack in this test") {
		t.Fatalf("delivery event %d: %+v %v", deliver, ev, err)
	}
	if e.sv.lastEvent != before {
		t.Fatalf("last event %d after a failed commit, want %d kept", e.sv.lastEvent, before)
	}
}
