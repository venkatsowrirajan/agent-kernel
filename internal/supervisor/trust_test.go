package supervisor

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
)

// trustStub shows a trust dialog when its screen has "Opened from", and
// answers only for want, as the claude adapter does for its own worktree.
type trustStub struct {
	*stub.Adapter
	mu      sync.Mutex
	want    string
	answers []string
}

func (a *trustStub) TrustDialog(screen string) (string, bool) {
	_, dir, ok := strings.Cut(screen, "Opened from ")
	return dir, ok
}

func (a *trustStub) AnswerTrust(h adapter.Handle, dir string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if dir != a.want {
		return fmt.Errorf("the dialog names %q, not the run's own %s", dir, a.want)
	}
	a.answers = append(a.answers, dir)
	return nil
}

func (a *trustStub) answered() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.answers...)
}

func newTrustEnv(t *testing.T) (*env, *trustStub) {
	var ts *trustStub
	e := newEnv(t, hooked, func(c *Config) {
		c.LaunchGrace, c.TrustCheck = 120, 15
		ts = &trustStub{Adapter: c.Adapter.(*stub.Adapter)}
		c.Adapter = ts
	})
	return e, ts
}

// The dialog shows although Prepare trusted the worktree. The kernel answers
// it once, audits that, and the run goes on.
func TestTrustDialogAnswered(t *testing.T) {
	parallelForgeTest(t)
	e, ts := newTrustEnv(t)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	ts.want = r1.Spec.Worktree
	e.ad.Screen = "Trust this repository?\n Opened from " + r1.Spec.Worktree
	e.clk.Add(15)
	e.tick()
	if got := ts.answered(); len(got) != 1 || got[0] != r1.Spec.Worktree {
		t.Fatalf("answers %v", got)
	}
	if !e.audited(id, "trust_dialog_answered", r1.Spec.Worktree) {
		t.Fatal("no trust_dialog_answered audit")
	}
	e.ad.Screen = ""
	e.clk.Add(15)
	e.tick()
	e.hook(r1, adapter.HookBusy)
	e.tick()
	e.clk.Add(100)
	e.tick()
	if l := e.want(id, "running"); l.Relaunches != 0 || len(ts.answered()) != 1 || !alive(r1) {
		t.Fatalf("lane %+v answers %v", l, ts.answered())
	}
}

// A dialog still there after the answer gets no second press, and launch
// grace ends the run as before.
func TestTrustDialogPersists(t *testing.T) {
	parallelForgeTest(t)
	e, ts := newTrustEnv(t)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	ts.want = r1.Spec.Worktree
	e.ad.Screen = "Trust this repository?\n Opened from " + r1.Spec.Worktree
	for i := 0; i < 8; i++ {
		e.clk.Add(15)
		e.tick()
	}
	if len(ts.answered()) != 1 || !e.audited(id, "trust_dialog_persists", "still on screen") {
		t.Fatalf("answers %v", ts.answered())
	}
	e.clk.Add(1)
	e.tick()
	if l := e.want(id, "queued"); alive(r1) || l.Relaunches != 1 {
		t.Fatalf("lane %+v alive=%v", l, alive(r1))
	}
}

// A dialog naming any directory but the run's own gets no keys.
func TestTrustDialogOtherDir(t *testing.T) {
	parallelForgeTest(t)
	e, ts := newTrustEnv(t)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	ts.want = r1.Spec.Worktree
	e.ad.Screen = "Trust this repository?\n Opened from " + e.repo
	for i := 0; i < 8; i++ {
		e.clk.Add(15)
		e.tick()
	}
	if len(ts.answered()) != 0 || !e.audited(id, "trust_dialog_refused", e.repo) {
		t.Fatalf("answers %v", ts.answered())
	}
	e.clk.Add(1)
	e.tick()
	if l := e.want(id, "queued"); alive(r1) || l.Relaunches != 1 {
		t.Fatalf("lane %+v alive=%v", l, alive(r1))
	}
}
