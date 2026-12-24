package supervisor

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A ticking supervisor records its heartbeat, at most once every
// HeartbeatEvery, with the last event it applied.
func TestHeartbeatAdvances(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, adapter.Caps{}, nil)
	read := func() store.Heartbeat {
		t.Helper()
		h, known, err := store.LeaderHeartbeat(e.sv.S.DB)
		if err != nil || !known {
			t.Fatalf("heartbeat: %+v known=%v %v", h, known, err)
		}
		return h
	}
	if h, known, err := store.LeaderHeartbeat(e.sv.S.DB); known || err != nil {
		t.Fatalf("heartbeat before the first tick: %+v %v", h, err)
	}
	if hb, err := ReadHeartbeat(e.sv.S.DB, e.clk.Now()); hb != nil || err != nil || hb.Describe() != "no heartbeat recorded" {
		t.Fatalf("unknown heartbeat read as %+v %v", hb, err)
	}

	e.tickOnce()
	first := read()
	if first.At != e.clk.Now() || first.Event != 0 {
		t.Fatalf("first heartbeat %+v at %d", first, e.clk.Now())
	}

	e.submit("x")
	e.clk.Add(HeartbeatEvery - 1)
	e.tickOnce()
	if h := read(); h != first {
		t.Fatalf("heartbeat written again within %ds: %+v, was %+v", HeartbeatEvery, h, first)
	}

	e.clk.Add(1)
	e.tickOnce()
	h := read()
	var last int64
	if err := e.sv.S.DB.QueryRow(`SELECT MAX(id) FROM events WHERE status = 'done'`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if h.At != e.clk.Now() || h.Event == 0 || h.Event > last {
		t.Fatalf("heartbeat did not advance: %+v, last acked event %d", h, last)
	}

	hb, err := ReadHeartbeat(e.sv.S.DB, h.At+HeartbeatStale+1)
	if err != nil || hb == nil || !hb.Stale || !strings.Contains(hb.Describe(), "last tick 1m1s ago") {
		t.Fatalf("stale heartbeat read as %+v %v", hb, err)
	}
	if hb, _ := ReadHeartbeat(e.sv.S.DB, h.At+HeartbeatStale); hb.Stale {
		t.Fatalf("heartbeat at the limit read as stale: %+v", hb)
	}

	// A newer leader that records nothing, as one built before heartbeats,
	// leaves this one's record unknown rather than stale.
	if _, err := store.BumpEpoch(e.sv.S.DB, store.Leader{PID: 1}); err != nil {
		t.Fatal(err)
	}
	if hb, err := ReadHeartbeat(e.sv.S.DB, h.At+3600); hb != nil || err != nil {
		t.Fatalf("an older epoch's heartbeat read as %+v %v", hb, err)
	}
}
