package supervisor

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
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

	e.clk.Add(1)
	e.tickOnce()
	h := readBeat(t, e)
	var last int64
	if err := e.sv.S.DB.QueryRow(`SELECT MAX(id) FROM events WHERE status = 'done'`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if h.At != e.clk.Now() || h.Event == 0 || h.Event > last {
		t.Fatalf("heartbeat did not advance: %+v, last acked event %d", h, last)
	}

	hb, err := ReadHeartbeat(e.sv.S.DB, h.At+HeartbeatStale+1)
	if err != nil || hb == nil || !hb.Stale || hb.Describe() != "last tick 1m1s ago" {
		t.Fatalf("stale heartbeat read as %+v %v", hb, err)
	}
	if hb, _ := ReadHeartbeat(e.sv.S.DB, h.At+HeartbeatStale); hb.Stale {
		t.Fatalf("heartbeat at the limit read as stale: %+v", hb)
	}

	// A handler error is no applied event: the event is released for a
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
	e.clk.Add(HeartbeatStale + 1)
	if err := e.sv.Tick(); err == nil {
		t.Fatal("tick did not fail")
	}
	hb, err := ReadHeartbeat(e.sv.S.DB, e.clk.Now())
	if err != nil || hb == nil || hb.Ticked || hb.LastTick != opened || !hb.Stale ||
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
