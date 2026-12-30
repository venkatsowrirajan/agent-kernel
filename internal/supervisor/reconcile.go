package supervisor

import (
	"database/sql"
	"fmt"
	"slices"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// reconcile compares unended runs with live sessions after a supervisor
// (re)start: adopt runs that are alive and current, end orphans, turn dead
// runs into run_exited events, and kill sessions no run owns.
func (sv *Supervisor) reconcile() (reconciled, error) {
	var rc reconciled
	var sessions []string
	for _, a := range append([]adapter.Adapter{sv.cfg.Adapter}, sv.cfg.Harnesses...) {
		names, err := a.Sessions()
		if err != nil {
			return rc, fmt.Errorf("list %s sessions: %w", a.Name(), err)
		}
		for _, n := range names {
			if !slices.Contains(sessions, n) {
				sessions = append(sessions, n)
			}
		}
	}
	runs, err := store.UnendedRuns(sv.S.DB)
	if err != nil {
		return rc, err
	}
	owned := map[string]bool{}
	now := sv.now()
	for i := range runs {
		r := &runs[i]
		owned[r.SessionName] = true
		l, err := store.GetLane(sv.S.DB, r.LaneID)
		if err != nil {
			return rc, err
		}
		current := l.State == string(lane.Running) && l.CurrentRunID == r.ID
		a := sv.adapterOf(r)
		switch {
		case r.PIDStart == "":
			// The last supervisor died between recording the run and seeing
			// it start, or the launch failed and its session survived.
			if err := a.Exit(adapter.Handle{Backend: r.Backend, SessionName: r.SessionName, Token: r.Token}, sv.cfg.ExitTimeout); err != nil {
				return rc, err
			}
			if err := sv.S.Tx(func(tx *sql.Tx) error {
				if stuckLaunch(r) {
					return sv.runLost(tx, l, r, 0, r.EndCause, "")
				}
				return sv.launchInterrupted(tx, l, r)
			}); err != nil {
				return rc, err
			}
		case !proc.Alive(r.PID, r.PIDStart):
			_, added, err := store.InsertEvent(sv.S.DB, now, store.NewEvent{Source: "kernel", Type: "kernel.run_exited",
				LaneID: r.LaneID, RunID: r.ID, DedupKey: fmt.Sprintf("exited:%d", r.ID)})
			if err != nil {
				return rc, err
			}
			if added {
				rc.lost++
			}
		case current:
			if err := sv.audit(sv.S.DB, l, r.ID, 0, "adopt", fmt.Sprintf("pid %d, session %s", r.PID, r.SessionName)); err != nil {
				return rc, err
			}
			rc.adopted++
			sv.logf("lane %s: adopted run %d (pid %d)", l.ID, r.ID, r.PID)
		default:
			sv.captureExit(r)
			if err := a.Exit(handleOf(r), sv.cfg.ExitTimeout); err != nil {
				return rc, err
			}
			if err := sv.S.Tx(func(tx *sql.Tx) error {
				if err := sv.endRun(tx, r, "orphan: lane "+l.State); err != nil {
					return err
				}
				return sv.audit(tx, l, r.ID, 0, "orphan_exit", "lane is "+l.State)
			}); err != nil {
				return rc, err
			}
			rc.orphaned++
		}
	}
	for _, name := range sessions {
		if owned[name] {
			continue
		}
		sv.logf("killing session %s: no unended run owns it", name)
		if err := sv.cfg.Adapter.Exit(adapter.Handle{SessionName: name}, sv.cfg.ExitTimeout); err != nil {
			return rc, err
		}
		if err := store.Audit(sv.S.DB, store.AuditRow{At: now, Actor: "kernel", Action: "stray_session",
			Detail: name}); err != nil {
			return rc, err
		}
	}
	return rc, nil
}
