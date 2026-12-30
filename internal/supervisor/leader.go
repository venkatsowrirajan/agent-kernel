package supervisor

import (
	"errors"
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/lock"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The causes of a leader start. A restart and a stop are planned, a reboot
// and a crash are not.
const (
	CauseFirst   = "first"   // no leader before this one recorded its start
	CauseRestart = "restart" // the same process, restarted in place
	CauseStop    = "stop"    // the last leader stopped cleanly
	CauseReboot  = "reboot"  // the host rebooted under the last leader
	CauseCrash   = "crash"   // the last leader went away without a word
)

// lastLeader is what the database says about the leader before this one,
// read before this one bumps the epoch.
type lastLeader struct {
	l *store.Leader // nil when there was none
	// seen is when it was last known alive: its clean stop, else its last
	// heartbeat, else its start.
	seen     int64
	released bool
	// recorded: some leader recorded its start. One that ran a build from
	// before these rows recorded neither its start nor its stop.
	recorded bool
}

// readLastLeader reads the leader before this one. Call it before
// store.BumpEpoch.
func readLastLeader(q store.Q) (*lastLeader, error) {
	l, err := store.CurrentLeader(q)
	if errors.Is(err, store.ErrNotFound) {
		return &lastLeader{}, nil
	}
	if err != nil {
		return nil, err
	}
	last := &lastLeader{l: l, seen: l.AcquiredAt}
	if last.recorded, err = store.LeaderStartRecorded(q); err != nil {
		return nil, err
	}
	if h, _, known, err := store.LeaderHeartbeat(q); err != nil {
		return nil, err
	} else if known {
		last.seen = max(last.seen, h.At)
	}
	at, ok, err := store.LeaderReleased(q, l.Epoch)
	if err != nil {
		return nil, err
	}
	if ok {
		last.seen, last.released = at, true
	}
	return last, nil
}

// cause is why the leader before o went away.
func (last *lastLeader) cause(o lock.Owner) string {
	switch l := last.l; {
	case l == nil || !last.recorded:
		return CauseFirst
	case l.PID == o.PID && l.PIDStart == o.PIDStart && l.BootID == o.BootID:
		return CauseRestart
	case last.released:
		return CauseStop
	case l.BootID != o.BootID:
		return CauseReboot
	}
	return CauseCrash
}

// reconciled counts what reconcile did with the runs a leader left.
type reconciled struct {
	adopted, lost, orphaned int
}

// noteLeaderStart audits this leader's start: the epoch before it and its
// own, why the last one went away, how long no leader ran, and what
// reconcile did with its runs. Only metrics read it, so a failed write is
// logged and startup goes on.
func (sv *Supervisor) noteLeaderStart(last *lastLeader, rc reconciled) {
	var before, down int64
	if last.l != nil {
		before, down = last.l.Epoch, max(sv.now()-last.seen, 0)
	}
	detail := fmt.Sprintf("%s: down %ds, adopted %d, lost %d, orphaned %d", last.cause(sv.lock.Owner), down,
		rc.adopted, rc.lost, rc.orphaned)
	if err := store.Audit(sv.S.DB, store.AuditRow{At: sv.now(), Actor: "kernel", Action: store.ActionLeaderAcquired,
		Before: fmt.Sprint(before), After: fmt.Sprint(sv.epoch), Detail: detail}); err != nil {
		sv.logf("recording the leader start: %v", err)
	}
}
