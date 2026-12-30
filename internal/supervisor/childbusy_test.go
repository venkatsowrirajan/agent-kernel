package supervisor

import (
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
)

// childTree fakes the process tree below every run: one child, started
// after, that uses cpu more each time the tree is read while spin is set.
type childTree struct {
	after time.Duration
	cpu   time.Duration
	spin  bool
	gone  bool
	none  bool // the tree can't be read
}

func (c *childTree) read(int) ([]proc.Usage, bool) {
	if c.none {
		return nil, false
	}
	if c.gone {
		return nil, true
	}
	if c.spin {
		c.cpu += time.Second
	}
	return []proc.Usage{{P: proc.P{PID: 42, Start: "7", Cmd: "go"}, CPU: c.cpu, After: c.after}}, true
}

// childEnv starts a lane whose worker ends its turn with tree below it.
func childEnv(t *testing.T, tree *childTree) (*env, string, *stub.Run) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.sv.tree = tree.read
	id := e.submit("task")
	e.tick()
	r := e.launches(1)
	e.hook(r, adapter.HookBusy)
	e.hook(r, adapter.HookIdle)
	e.tick()
	return e, id, r
}

// step moves the clock by secs and ticks twice, so a hook pollChild records
// is handled as the next tick would.
func (e *env) step(secs int64) {
	e.clk.Add(secs)
	e.tick()
	e.tick()
}

func (e *env) activity(id string) string {
	e.t.Helper()
	vs, err := Status(e.sv.S, e.clk.Now(), e.sv.cfg.BusyStale)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, v := range vs {
		if v.ID == id {
			return v.Activity
		}
	}
	e.t.Fatalf("no lane %s", id)
	return ""
}

// A worker that ended its turn with a busy child is busy: no nudge while
// the child uses CPU, and today's idle wait from when it stops.
func TestBusyChildHoldsNudges(t *testing.T) {
	for _, stop := range []string{"exits", "stops using CPU"} {
		t.Run(stop, func(t *testing.T) {
			tree := &childTree{after: 10 * time.Minute, spin: true}
			e, id, r := childEnv(t, tree)
			for i := 0; i < 60; i++ { // 20 minutes, well past both nudges
				e.step(20)
			}
			if s := r.Sent(); len(s) != 0 {
				t.Fatalf("nudged a worker with a busy child: %q", s)
			}
			e.want(id, "running")
			if a := e.activity(id); a != ActivityChild {
				t.Fatalf("activity %q", a)
			}
			items, _, err := Attention(e.sv.S, e.clk.Now(), e.sv.cfg.BusyStale)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 0 {
				t.Fatalf("attention for a busy child: %+v", items)
			}

			if stop == "exits" {
				tree.gone = true
			} else {
				tree.spin = false
			}
			e.untilIdle(id, r, 60)
		})
	}
}

// untilIdle steps until pollChild turns the worker idle, within n seconds
// of now, then checks it gets its first nudge IdleAfter later, not before.
func (e *env) untilIdle(id string, r *stub.Run, n int64) {
	e.t.Helper()
	for end := e.clk.Now() + n; !strings.HasPrefix(e.activity(id), "idle"); e.step(20) {
		if e.clk.Now() > end {
			e.t.Fatalf("still %q", e.activity(id))
		}
	}
	e.step(59)
	if s := r.Sent(); len(s) != 0 {
		e.t.Fatalf("nudged before the idle wait from the child's stop: %q", s)
	}
	e.step(2)
	if s := r.Sent(); len(s) != 1 || s[0] != NudgeText {
		e.t.Fatalf("sent %q, want one nudge", s)
	}
}

// Without a busy child, the worker is nudged at today's time: a hung child,
// one the harness started with itself, no child, or no tree to read.
func TestIdleChildNudgesAsToday(t *testing.T) {
	for name, tree := range map[string]*childTree{
		"hung":       {after: 10 * time.Minute, cpu: time.Minute},
		"at launch":  {after: time.Second, spin: true},
		"no child":   {gone: true},
		"unreadable": {none: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, r := childEnv(t, tree)
			e.step(20)
			e.step(20)
			if s := r.Sent(); len(s) != 0 {
				t.Fatalf("sent %q before the idle wait", s)
			}
			e.step(21)
			if s := r.Sent(); len(s) != 1 || s[0] != NudgeText {
				t.Fatalf("sent %q, want one nudge", s)
			}
		})
	}
}

// A child that keeps spinning hides the worker for BusyStale at most.
func TestSpinningChildStopsHolding(t *testing.T) {
	tree := &childTree{after: 10 * time.Minute, spin: true}
	e, id, r := childEnv(t, tree)
	start := e.clk.Now()
	e.step(20)
	e.step(20)
	if a := e.activity(id); a != ActivityChild {
		t.Fatalf("activity %q with a spinning child", a)
	}
	e.untilIdle(id, r, DefaultBusyStale+60)
	if d := e.clk.Now() - start; d < DefaultBusyStale {
		t.Fatalf("nudged %ds after the child started spinning", d)
	}
}

// A worker in a long foreground command keeps out of busy-stale while the
// command's process uses CPU, and goes busy-stale once it stops.
func TestBusyChildKeepsBusyFresh(t *testing.T) {
	parallelForgeTest(t)
	tree := &childTree{after: 10 * time.Minute, spin: true}
	e := newEnv(t, hooked, nil)
	e.sv.tree = tree.read
	id := e.submit("task")
	e.tick()
	r := e.launches(1)
	e.hook(r, adapter.HookBusy)
	e.tick()
	for i := 0; i < 20*3; i++ { // 20 minutes
		e.step(20)
	}
	tree.spin = false
	for i := 0; i < 15*3; i++ { // 15 more, past BusyStale since the start
		e.step(20)
	}
	if a := e.activity(id); !strings.HasPrefix(a, "busy") || strings.HasPrefix(a, "busy-stale") {
		t.Fatalf("activity %q with a child busy until 15m ago", a)
	}
	for i := 0; i < 16*3; i++ {
		e.step(20)
	}
	if a := e.activity(id); !strings.HasPrefix(a, "busy-stale") {
		t.Fatalf("activity %q 31m after the child stopped", a)
	}
	if len(r.Sent()) != 0 {
		t.Fatalf("sent %q to a busy worker", r.Sent())
	}
}

// A worker the kernel turned busy for a child goes idle when the tree can't
// be read any more, and gets today's nudge from there.
func TestUnreadableTreeHandsBackIdle(t *testing.T) {
	tree := &childTree{after: 10 * time.Minute, spin: true}
	e, id, r := childEnv(t, tree)
	e.step(20)
	e.step(20)
	if a := e.activity(id); a != ActivityChild {
		t.Fatalf("activity %q with a spinning child", a)
	}
	tree.none = true
	e.untilIdle(id, r, 40)
}

// A child alive with no CPU that exits between two looks, like a short
// command that ends with the turn, leaves the worker idle and its nudge on
// time.
func TestQuietChildExitKeepsIdle(t *testing.T) {
	tree := &childTree{after: 10 * time.Minute}
	e, id, r := childEnv(t, tree)
	e.step(20)
	tree.gone = true
	e.step(20)
	if a := e.activity(id); !strings.HasPrefix(a, "idle") {
		t.Fatalf("activity %q after a quiet child exited", a)
	}
	e.step(21)
	if s := r.Sent(); len(s) != 1 || s[0] != NudgeText {
		t.Fatalf("sent %q, want one nudge", s)
	}
}

// A restart doesn't give a child that BusyStale already exposed another
// BusyStale to hide the worker.
func TestSpinningChildStaysExposedAfterRestart(t *testing.T) {
	tree := &childTree{after: 10 * time.Minute, spin: true}
	e, id, r := childEnv(t, tree)
	e.step(20)
	e.step(20)
	e.untilIdle(id, r, DefaultBusyStale+60)
	e.reopen()
	e.sv.tree = tree.read
	for i := 0; i < 3; i++ {
		e.step(20)
		if a := e.activity(id); !strings.HasPrefix(a, "idle") {
			t.Fatalf("activity %q after a restart with the same spinning child", a)
		}
	}
}
