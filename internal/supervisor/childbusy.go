package supervisor

import (
	"errors"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// A worker waiting on a command it started, like a go test in the
// background or a build, is busy even when its harness says the turn ended.
// pollChild looks at the run's process tree and records that as hooks, as
// pollScreen does for a harness without them: a busy hook when a child uses
// CPU under an idle worker, activity now and then while it keeps on, and an
// idle hook once it exits or stops using CPU. The idle check, the nudges and
// busy-stale then work from those as from the harness's own hooks.
//
// Only processes that started after launch grace count, which leaves out
// the harness and the MCP servers it starts with it. A child that is alive
// but uses no CPU (a hung test) doesn't count, and neither does one that
// has kept the worker busy for longer than BusyStale, so a stuck child
// can't hide a stuck lane.

const (
	// ChildHook is the harness event of the hooks pollChild records for an
	// idle worker's busy child. Only those does it turn back to idle.
	ChildHook = "child"
	// childStaleHook is the event of the idle hook pollChild records when
	// a child has kept the worker busy for longer than BusyStale. It stays
	// the run's last hook until the harness sends one, and while it does no
	// child turns the worker busy, so a restart, which forgets since, doesn't
	// hide the worker again for the same child.
	childStaleHook = "child stale"
	// childActivityHook is the event of the activity it records under a
	// worker the harness says is busy.
	childActivityHook = "child activity"
	// childCPU is the CPU a child must use between two looks to count.
	childCPU = 50 * time.Millisecond
)

// childRead is what pollChild last saw below a run.
type childRead struct {
	at    int64
	cpu   map[proc.P]time.Duration
	since int64 // when a child last started keeping the worker busy, or 0
}

// treeCache reads the process table at most once a second, so one poll
// reads it once for all its runs.
type treeCache struct {
	at    time.Time
	table proc.Table
	ok    bool
}

func (c *treeCache) tree(pid int) ([]proc.Usage, bool) {
	if time.Since(c.at) > time.Second {
		c.table, c.ok = proc.ReadTable()
		c.at = time.Now()
	}
	if !c.ok {
		return nil, false
	}
	return c.table.Below(pid)
}

// childEvery is how often pollChild looks at one run: three looks per idle
// wait, so a child seen busy turns the worker busy before the idle check.
func (sv *Supervisor) childEvery() int64 { return max(1, sv.cfg.IdleAfter/3) }

func (sv *Supervisor) pollChild(r *store.Run, now int64) error {
	if r.Busy != adapter.HookIdle && r.Busy != adapter.HookBusy {
		return nil
	}
	last := sv.children[r.ID]
	if last != nil && now-last.at < sv.childEvery() {
		return nil
	}
	tree, ok := sv.tree(r.PID)
	if !ok {
		// Today's behavior where the tree can't be read, which hands back
		// a worker pollChild turned busy.
		delete(sv.children, r.ID)
		if r.Busy == adapter.HookBusy && r.LastHook == ChildHook {
			return sv.childHook(r, now, adapter.HookIdle, ChildHook)
		}
		return nil
	}
	cur := &childRead{at: now, cpu: map[proc.P]time.Duration{}}
	for _, u := range tree {
		if u.After >= time.Duration(sv.cfg.LaunchGrace)*time.Second {
			cur.cpu[u.P] = u.CPU
		}
	}
	if sv.children == nil {
		sv.children = map[int64]*childRead{}
	}
	sv.children[r.ID] = cur
	if last == nil {
		return nil // nothing to compare with yet
	}
	busy := childBusy(last.cpu, cur.cpu, last.since != 0)
	stale := r.LastHook == childStaleHook
	if busy {
		cur.since = last.since
		if cur.since == 0 {
			cur.since = now
		}
		stale = stale || now-cur.since > sv.cfg.BusyStale
		busy = !stale
	}
	var kind, event string
	switch {
	case busy && r.Busy == adapter.HookIdle:
		kind, event = adapter.HookBusy, ChildHook
	case busy && now-r.LastActivityAt >= screenActivityEvery:
		kind, event = adapter.HookActivity, childActivityHook
		if r.LastHook == ChildHook {
			event = ChildHook
		}
	case !busy && r.Busy == adapter.HookBusy && r.LastHook == ChildHook:
		kind, event = adapter.HookIdle, ChildHook
		if stale {
			event = childStaleHook
		}
	default:
		return nil
	}
	return sv.childHook(r, now, kind, event)
}

// childHook records a hook of kind for r, as from the harness's event.
func (sv *Supervisor) childHook(r *store.Run, now int64, kind, event string) error {
	if err := worker.Hook(sv.S, now, r.Token, kind, event, ""); !errors.Is(err, worker.ErrStale) {
		return err
	}
	return nil
}

// childBusy reports whether a child used CPU between two looks: one still
// there used childCPU or more, one new since used that much in all, or, when
// the last look was busy, one exited, having run until some time since. A
// child that used no CPU and then exited, like a short command ending with
// the turn, doesn't count.
func childBusy(last, cur map[proc.P]time.Duration, wasBusy bool) bool {
	for p, cpu := range cur {
		if cpu-last[p] >= childCPU {
			return true
		}
	}
	if !wasBusy {
		return false
	}
	for p := range last {
		if _, ok := cur[p]; !ok {
			return true
		}
	}
	return false
}
