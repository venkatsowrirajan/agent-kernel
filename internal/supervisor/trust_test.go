package supervisor

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// trustStub shows a trust dialog when its screen has "Trust", naming the
// path after "Opened from " if there is one, and retrusts only want, as the
// claude adapter does for its own worktree.
type trustStub struct {
	*stub.Adapter
	mu       sync.Mutex
	want     string
	retrusts []string
	onExit   func(adapter.Handle)
}

func (a *trustStub) TrustDialog(screen string) (string, bool) {
	if !strings.Contains(screen, "Trust") {
		return "", false
	}
	_, dir, _ := strings.Cut(screen, "Opened from ")
	return dir, true
}

func (a *trustStub) Retrust(h adapter.Handle, dir string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if dir != a.want {
		return fmt.Errorf("the dialog names %q, not the run's own %s", dir, a.want)
	}
	a.retrusts = append(a.retrusts, dir)
	return nil
}

func (a *trustStub) Exit(h adapter.Handle, timeout time.Duration) error {
	if a.onExit != nil {
		a.onExit(h)
	}
	return a.Adapter.Exit(h, timeout)
}

func (a *trustStub) retrusted() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.retrusts...)
}

func newTrustEnv(t *testing.T, check int64) (*env, *trustStub) {
	var ts *trustStub
	e := newEnv(t, hooked, func(c *Config) {
		c.LaunchGrace, c.TrustCheck = 120, check
		ts = &trustStub{Adapter: c.Adapter.(*stub.Adapter)}
		c.Adapter = ts
	})
	return e, ts
}

func trustScreen(dir string) string { return "Trust this repository?\n Opened from " + dir }

// The dialog shows for the run's own worktree although Prepare trusted it.
// The kernel records trust again, audits that before it ends the session,
// and relaunches at once without spending a relaunch. Nothing is typed into
// the session. Past maxTrustStuck in a row, a relaunch is spent.
func TestTrustDialogRelaunch(t *testing.T) {
	parallelForgeTest(t)
	e, ts := newTrustEnv(t, 15)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	ts.want = r1.Spec.Worktree
	auditedAtExit := map[string]bool{}
	ts.onExit = func(h adapter.Handle) {
		auditedAtExit[h.SessionName] = e.audited(id, AuditTrustRelaunch, r1.Spec.Worktree)
	}
	e.ad.Screen = trustScreen(r1.Spec.Worktree)
	for n := 1; n <= maxTrustStuck; n++ {
		e.clk.Add(15)
		e.tick()
		r := e.launches(n + 1)
		prev := e.ad.Launches()[n-1]
		if !auditedAtExit[prev.Spec.SessionName] || alive(prev) || len(prev.Sent()) != 0 {
			t.Fatalf("run %d: audited before exit %v, alive %v, sent %q", n, auditedAtExit, alive(prev), prev.Sent())
		}
		if l := e.want(id, "running"); l.Relaunches != 0 || r.Spec.Resume {
			t.Fatalf("run %d: lane %+v resume %v", n, l, r.Spec.Resume)
		}
	}
	if got := ts.retrusted(); len(got) != maxTrustStuck {
		t.Fatalf("retrusts %v", got)
	}
	// One more in a row spends the budget.
	e.clk.Add(15)
	e.tick()
	if l := e.lane(id); l.Relaunches != 1 {
		t.Fatalf("lane %+v", l)
	}
}

// A dialog naming another directory, or one the adapter doesn't recognise,
// gets nothing but an audit row, and launch grace ends the run as before.
func TestTrustDialogLeftAlone(t *testing.T) {
	for name, tc := range map[string]struct{ screen, action string }{
		"other dir":    {"", "trust_dialog_refused"},
		"unrecognised": {"Trust this folder?", "trust_dialog_unrecognised"},
	} {
		t.Run(name, func(t *testing.T) {
			parallelForgeTest(t)
			e, ts := newTrustEnv(t, 15)
			id := e.submit("task")
			e.tick()
			r1 := e.launches(1)
			ts.want = r1.Spec.Worktree
			e.ad.Screen = tc.screen
			if e.ad.Screen == "" {
				e.ad.Screen = trustScreen(e.repo)
			}
			for i := 0; i < 7; i++ {
				e.clk.Add(15)
				e.tick()
			}
			if len(ts.retrusted()) != 0 || !e.audited(id, tc.action, "launch grace ends the run") || !alive(r1) {
				t.Fatalf("retrusts %v alive %v", ts.retrusted(), alive(r1))
			}
			e.clk.Add(16)
			e.tick()
			if l := e.want(id, "queued"); alive(r1) || l.Relaunches != 1 {
				t.Fatalf("lane %+v alive=%v", l, alive(r1))
			}
		})
	}
}

// A run that has sent a hook is past the dialog, whatever its screen still
// shows.
func TestTrustDialogAfterHook(t *testing.T) {
	parallelForgeTest(t)
	e, ts := newTrustEnv(t, 15)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	ts.want = r1.Spec.Worktree
	e.ad.Screen = trustScreen(r1.Spec.Worktree)
	e.hook(r1, adapter.HookBusy)
	e.tick()
	e.clk.Add(15)
	e.tick()
	if l := e.want(id, "running"); len(ts.retrusted()) != 0 || !alive(r1) || len(e.ad.Launches()) != 1 || l.Relaunches != 0 {
		t.Fatalf("lane %+v retrusts %v", l, ts.retrusted())
	}
}

// Checks stop short of launch grace.
func TestTrustCheckBound(t *testing.T) {
	parallelForgeTest(t)
	e, _ := newTrustEnv(t, 60)
	id := e.submit("task")
	e.tick()
	e.launches(1)
	trustTimers := func() int {
		ts, _ := store.PendingTimers(e.sv.S.DB, id)
		n := 0
		for _, x := range ts {
			if x.Type == "trust_check" {
				n++
			}
		}
		return n
	}
	if n := trustTimers(); n != 1 {
		t.Fatalf("%d trust checks after launch", n)
	}
	e.clk.Add(60)
	e.tick()
	if n := trustTimers(); n != 0 {
		t.Fatalf("a trust check at launch grace: %d pending", n)
	}
}
