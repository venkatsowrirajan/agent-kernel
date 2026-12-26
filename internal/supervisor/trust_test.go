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
	// failExits is how many Exit calls fail, before ending anything.
	failExits int
	// refuse is how many Retrust calls fail, as a store that won't verify.
	refuse int
	exited map[string]bool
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
	if a.exited[h.SessionName] {
		return fmt.Errorf("session %s was not prepared by this process", h.SessionName)
	}
	if dir != a.want {
		return fmt.Errorf("the dialog names %q, not the run's own %s", dir, a.want)
	}
	if a.refuse > 0 {
		a.refuse--
		return fmt.Errorf("trust for %s not recorded: the store changed under it", dir)
	}
	a.retrusts = append(a.retrusts, dir)
	return nil
}

func (a *trustStub) Exit(h adapter.Handle, timeout time.Duration) error {
	if a.onExit != nil {
		a.onExit(h)
	}
	// Like the claude adapter, any Exit forgets what Prepare trusted.
	a.mu.Lock()
	if a.exited == nil {
		a.exited = map[string]bool{}
	}
	a.exited[h.SessionName] = true
	fail := a.failExits > 0
	if fail {
		a.failExits--
	}
	a.mu.Unlock()
	if fail {
		return fmt.Errorf("session %s survived", h.SessionName)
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
		if free := fmt.Sprintf("without spending a relaunch (free %d of %d)", n, maxTrustStuck); !e.audited(id, AuditTrustRelaunch, free) {
			t.Fatalf("run %d: no row saying %q", n, free)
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
	spends := fmt.Sprintf("ending the run, which spends a relaunch: the last %d in a row were free", maxTrustStuck)
	if !e.audited(id, AuditTrustRelaunch, spends) || e.audited(id, AuditTrustRelaunch, fmt.Sprintf("free %d of", maxTrustStuck+1)) {
		t.Fatalf("the 4th row doesn't say it spends a relaunch")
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
			if len(ts.retrusted()) != 0 || e.auditCount(id, tc.action) != 1 || !alive(r1) {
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

func (e *env) auditCount(id, action string) int {
	rows, _ := store.AuditLog(e.sv.S.DB, id, 1000)
	n := 0
	for _, a := range rows {
		if a.Action == action {
			n++
		}
	}
	return n
}

// The audit row promises a free relaunch, and a retry keeps that promise
// after the first Exit fails, although the adapter no longer knows the run.
// So does a run whose process dies before the retry.
func TestTrustRelaunchAfterFailedExit(t *testing.T) {
	for name, dies := range map[string]bool{"retry": false, "process dies": true} {
		t.Run(name, func(t *testing.T) {
			parallelForgeTest(t)
			e, ts := newTrustEnv(t, 15)
			id := e.submit("task")
			e.tick()
			r1 := e.launches(1)
			ts.want, ts.failExits = r1.Spec.Worktree, 1
			e.ad.Screen = trustScreen(r1.Spec.Worktree)
			e.clk.Add(15)
			e.tick()
			e.launches(1)
			if dies {
				// Before the retry is due, so the exit path ends the run.
				crash(t, r1)
				e.tick() // poll notices
				e.tick()
				e.launches(2)
			}
			e.clk.Add(3)
			e.tick()
			e.launches(2)
			if l := e.want(id, "running"); l.Relaunches != 0 || alive(r1) ||
				e.auditCount(id, "trust_dialog_refused") != 0 || e.auditCount(id, AuditTrustRelaunch) != 1 ||
				len(ts.retrusted()) != 1 {
				t.Fatalf("lane %+v alive %v audit %v", l, alive(r1), e.auditCount(id, "trust_dialog_refused"))
			}
			if runs, _ := store.LaneRuns(e.sv.S.DB, id); !wasTrustStuck(&runs[0]) {
				t.Fatalf("run 1 ended %q", runs[0].EndCause)
			}
		})
	}
}

// A trust relaunch whose Exit keeps failing until launch grace still
// relaunches free when launch grace is what ends the run.
func TestTrustRelaunchThenGrace(t *testing.T) {
	parallelForgeTest(t)
	e, ts := newTrustEnv(t, 15)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	ts.want, ts.failExits = r1.Spec.Worktree, 4
	e.ad.Screen = trustScreen(r1.Spec.Worktree)
	e.clk.Add(15)
	e.tick()
	e.clk.Add(106) // launch grace
	for i := 0; i < 6 && len(e.ad.Launches()) == 1; i++ {
		e.tick()
		e.clk.Add(20)
	}
	e.launches(2)
	runs, _ := store.LaneRuns(e.sv.S.DB, id)
	if l := e.lane(id); l.Relaunches != 0 || !wasTrustStuck(&runs[0]) {
		t.Fatalf("lane %+v, run 1 ended %q", l, runs[0].EndCause)
	}
}

// The relaunch after a trust dialog resumes the conversation the run before
// it resumed, not a fresh one.
func TestTrustRelaunchResumes(t *testing.T) {
	parallelForgeTest(t)
	e, ts := newTrustEnv(t, 15)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	ts.want = r1.Spec.Worktree
	e.hook(r1, adapter.HookBusy)
	e.hook(r1, adapter.HookActivity)
	e.tick()
	crash(t, r1)
	e.tick() // poll notices
	e.tick()
	e.clk.Add(31)
	e.tick()
	r2 := e.launches(2)
	if !r2.Spec.Resume || r2.Spec.HarnessSessionID != r1.Spec.HarnessSessionID {
		t.Fatalf("run 2 resume %v %s", r2.Spec.Resume, r2.Spec.HarnessSessionID)
	}
	e.ad.Screen = trustScreen(r1.Spec.Worktree)
	e.clk.Add(15)
	e.tick()
	r3 := e.launches(3)
	if !r3.Spec.Resume || r3.Spec.HarnessSessionID != r1.Spec.HarnessSessionID || e.lane(id).Relaunches != 1 {
		t.Fatalf("run 3 resume %v %s, want %s", r3.Spec.Resume, r3.Spec.HarnessSessionID, r1.Spec.HarnessSessionID)
	}
}

// A look that finds no dialog looks again later, and so does one the
// adapter refused, with one audit row however often it refuses.
func TestTrustCheckLooksAgain(t *testing.T) {
	parallelForgeTest(t)
	e, ts := newTrustEnv(t, 15)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	ts.want, ts.refuse = r1.Spec.Worktree, 2
	e.clk.Add(15)
	e.tick()
	e.ad.Screen = trustScreen(r1.Spec.Worktree)
	for i := 0; i < 3; i++ {
		e.clk.Add(15)
		e.tick()
	}
	e.launches(2)
	if n := e.auditCount(id, "trust_dialog_refused"); n != 1 || len(ts.retrusted()) != 1 || e.lane(id).Relaunches != 0 {
		t.Fatalf("%d refused rows, retrusts %v", n, ts.retrusted())
	}
}

// Runs cut short by a restart don't break a row of trust dialog runs.
func TestTrustStuckInARow(t *testing.T) {
	stuck, cut, other := store.Run{EndCause: trustStuck}, store.Run{EndCause: cutShort}, store.Run{EndCause: "harness process exited"}
	runs := []store.Run{other, stuck, cut, stuck, stuck, {ID: 9}}
	for i := range runs[:5] {
		runs[i].ID = int64(i + 1)
	}
	if n := trustStuckInARow(runs, 9); n != 3 {
		t.Fatalf("%d in a row, want 3", n)
	}
	if n := trustStuckInARow(runs[:3], 9); n != 1 {
		t.Fatalf("%d in a row, want 1", n)
	}
}
