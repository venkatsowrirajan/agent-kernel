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

// Heartbeat is the current leader's last finished tick as of Now. It says
// nothing about whether that leader still runs: the leader lock does.
type Heartbeat struct {
	LastTick   int64 `json:"last_tick"`
	AgeSeconds int64 `json:"age_seconds"`
	LastEvent  int64 `json:"last_event,omitempty"`
	Stale      bool  `json:"stale"`
}

// ReadHeartbeat returns the current leader's heartbeat at now, or nil when
// none is recorded, as for a supervisor built before heartbeats. nil means
// unknown, never stuck.
func ReadHeartbeat(q store.Q, now int64) (*Heartbeat, error) {
	h, known, err := store.LeaderHeartbeat(q)
	if err != nil || !known {
		return nil, err
	}
	age := max(now-h.At, 0)
	return &Heartbeat{LastTick: h.At, AgeSeconds: age, LastEvent: h.Event, Stale: age > HeartbeatStale}, nil
}

// Describe says "last tick 3s ago", or that none is recorded.
func (h *Heartbeat) Describe() string {
	if h == nil {
		return "no heartbeat recorded"
	}
	return fmt.Sprintf("last tick %s ago", time.Duration(h.AgeSeconds)*time.Second)
}

// beat records a finished tick, at most once every HeartbeatEvery. It is one
// statement on its own, outside any event's transaction.
func (sv *Supervisor) beat() error {
	now := sv.now()
	if sv.beatAt != 0 && now-sv.beatAt < HeartbeatEvery && now >= sv.beatAt {
		return nil
	}
	if err := store.SetHeartbeat(sv.S.DB, sv.epoch, store.Heartbeat{At: now, Event: sv.lastEvent}); err != nil {
		return err
	}
	sv.beatAt = now
	return nil
}
