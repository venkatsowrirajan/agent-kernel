package supervisor

import (
	"fmt"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// HeartbeatEvery is the least time between two heartbeat writes, so a busy
// supervisor writes meta once every few seconds rather than once a tick.
const HeartbeatEvery = 5 // seconds

// HeartbeatStale is how old the running supervisor's last finished tick can
// be before check_setup and ak doctor warn that its loop may be stuck. A
// healthy one ticks every couple of seconds and records it at most
// HeartbeatEvery later.
const HeartbeatStale = 60 // seconds

// Heartbeat is the current leader's last finished tick as of now, or when
// it started if no tick has finished yet. It says nothing about whether that
// leader still runs: the leader lock does.
type Heartbeat struct {
	// LastTick is when the last tick finished, or with Ticked false when the
	// leader opened.
	LastTick   int64 `json:"last_tick"`
	Ticked     bool  `json:"ticked"`
	AgeSeconds int64 `json:"age_seconds"`
	LastEvent  int64 `json:"last_event,omitempty"`
	PID        int   `json:"pid"` // the leader row's
	// Stale is AgeSeconds over HeartbeatStale, whether or not the process
	// still runs. It is left out of JSON: a stopped supervisor's heartbeat
	// just keeps aging, so only a reader that knows the process is alive,
	// like check_setup, can call it stuck.
	Stale bool `json:"-"`
}

// ReadHeartbeat returns the current leader's heartbeat at now, or nil when
// none is recorded, as for a supervisor built before heartbeats. nil means
// unknown, never stuck.
func ReadHeartbeat(q store.Q, now int64) (*Heartbeat, error) {
	h, pid, known, err := store.LeaderHeartbeat(q)
	if err != nil || !known {
		return nil, err
	}
	age := max(now-h.At, 0)
	return &Heartbeat{LastTick: h.At, Ticked: h.Ticked, AgeSeconds: age, LastEvent: h.Event, PID: pid,
		Stale: age > HeartbeatStale}, nil
}

// Describe says "last tick 3s ago", "started 3s ago, no finished tick yet",
// or that none is recorded.
func (h *Heartbeat) Describe() string {
	if h == nil {
		return "no heartbeat recorded"
	}
	age := time.Duration(h.AgeSeconds) * time.Second
	if !h.Ticked {
		return fmt.Sprintf("started %s ago, no finished tick yet", age)
	}
	return fmt.Sprintf("last tick %s ago", age)
}

// beat records a finished tick, at most once every HeartbeatEvery. It is one
// statement on its own, outside any event's transaction.
func (sv *Supervisor) beat() error {
	now := sv.now()
	if sv.beatAt != 0 && now-sv.beatAt < HeartbeatEvery && now >= sv.beatAt {
		return nil
	}
	if err := store.SetHeartbeat(sv.S.DB, sv.epoch, store.Heartbeat{At: now, Event: sv.lastEvent, Ticked: true}); err != nil {
		return err
	}
	sv.beatAt = now
	return nil
}
