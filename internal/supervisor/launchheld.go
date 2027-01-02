package supervisor

import (
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The classes of what holds a queued lane back, in store.ActionLaunchHeld
// rows.
const (
	HoldBackoff   = "backoff"   // its relaunch backoff (NotBefore) hasn't passed
	HoldCap       = "cap"       // the supervisor's MaxLive
	HoldWorkspace = "workspace" // its workspace's own cap
	HoldBudget    = "budget"    // its workspace's attention budget
	HoldHost      = "host"      // the host gate
	HoldRun       = "run"       // its last run hasn't ended
	HoldSkills    = "skills"    // its skills pack is cloning
	HoldPrep      = "prep"      // its worktree is being made
	HoldAfter     = "after"     // the lane it was submitted to wait for isn't done
	// HoldApp is another wait an app gave, which none gives today.
	HoldApp = "app"
)

const prepHeld = "preparing the worktree"

// noteHeld audits launch_held when class differs from the class that last
// held lane l, so a lane held the same way over many passes is one row.
// Only metrics read it, so a failed write is logged and tried again on the
// next pass.
func (sv *Supervisor) noteHeld(l *store.Lane, class, detail string) {
	if sv.holds[l.ID] == class {
		return
	}
	if err := store.Audit(sv.S.DB, store.AuditRow{At: sv.now(), Actor: "kernel", LaneID: l.ID, RunID: l.CurrentRunID,
		Action: store.ActionLaunchHeld, Before: class, After: class, Detail: detail}); err != nil {
		sv.logf("lane %s: recording what holds its launch: %v", l.ID, err)
		return
	}
	if sv.holds == nil {
		sv.holds = map[string]string{}
	}
	sv.holds[l.ID] = class
}

// noteLaunchTried notes what held lane l after launch tried it: nothing
// once it left the queue, else its worktree, its own wait or a backoff
// launch set.
func (sv *Supervisor) noteLaunchTried(l *store.Lane, pf *preflight) {
	switch why := pf.waits[l.ID]; {
	case l.State != string(lane.Queued):
		delete(sv.holds, l.ID)
	case sv.preps[l.ID] != nil:
		sv.noteHeld(l, HoldPrep, prepHeld)
	case strings.HasPrefix(why, runWait):
		sv.noteHeld(l, HoldRun, why)
	case strings.HasPrefix(why, skillsWait):
		sv.noteHeld(l, HoldSkills, why)
	case why != "":
		sv.noteHeld(l, HoldApp, why)
	case l.NotBefore > sv.now():
		sv.noteHeld(l, HoldBackoff, "waiting for its earlier run's processes to end")
	}
}

// forgetHeld drops the classes of lanes no longer queued.
func (sv *Supervisor) forgetHeld(queued []store.Lane) {
	in := map[string]bool{}
	for i := range queued {
		if queued[i].State == string(lane.Queued) {
			in[queued[i].ID] = true
		}
	}
	for id := range sv.holds {
		if !in[id] {
			delete(sv.holds, id)
		}
	}
}
