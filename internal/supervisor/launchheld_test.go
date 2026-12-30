package supervisor

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// held is lane id's launch_held rows, oldest first, as "class: detail".
func (e *env) held(id string) []string {
	e.t.Helper()
	rows, err := store.AuditSince(e.sv.S.DB, 0, store.ActionLaunchHeld)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		if r.LaneID != id {
			continue
		}
		if r.Before != r.After {
			e.t.Fatalf("launch_held reads as a state move: %+v", r)
		}
		out = append(out, r.After+": "+r.Detail)
	}
	return out
}

func (e *env) wantHeld(id string, want ...string) {
	e.t.Helper()
	if got := e.held(id); strings.Join(got, "\n") != strings.Join(want, "\n") {
		e.t.Fatalf("launch_held rows for %s:\n%s\nwant:\n%s", id, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A lane the cap holds over several passes is one episode, the gate holding
// it next is a second, and its launch adds none.
func TestLaunchHeld(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnv(t, 1, nil)
	a := e.submit("a")
	e.tick()
	e.launches(1)
	b := e.submit("b")
	for range 3 {
		e.settle()
		e.tick()
	}
	e.wantHeld(a)
	e.wantHeld(b, "cap: cap reached (1/1 live)")
	e.sv.cfg.MaxLive = 2
	res.set(40)
	for range 2 {
		e.settle()
		e.tick()
	}
	e.wantHeld(b, "cap: cap reached (1/1 live)", "host: load 40.0 > 2.0")
	res.set(1)
	e.settle()
	e.tick()
	e.launches(2)
	e.want(b, "running")
	e.settle()
	e.tick()
	e.wantHeld(b, "cap: cap reached (1/1 live)", "host: load 40.0 > 2.0")
}

// A lane backing off before a relaunch is held by its backoff.
func TestLaunchHeldBackoff(t *testing.T) {
	e := newEnv(t, hooked, nil)
	id := e.submitQueued("a")
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET not_before = ? WHERE id = ?`, e.clk.Now()+60, id); err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.tick()
	e.wantHeld(id, "backoff: relaunch in 60s")
	e.clk.Add(60)
	e.tick()
	e.want(id, "running")
	e.wantHeld(id, "backoff: relaunch in 60s")
}

// A lane whose workspace is at its own cap is held by the workspace.
func TestLaunchHeldWorkspace(t *testing.T) {
	e := newEnv(t, hooked, nil)
	work := e.addWorkspace("work")
	e.setWorkspace(work, func(w *store.Workspace) { w.MaxLive = 1 })
	e.homeRepo(work)
	e.submit("a")
	e.tick()
	e.launches(1)
	b := e.submit("b")
	e.tick()
	e.tick()
	e.wantHeld(b, "workspace: workspace work's cap reached (1/1 live)")
}

// A lane whose last run hasn't ended is held by that run.
func TestLaunchHeldRun(t *testing.T) {
	e := newEnv(t, hooked, nil)
	id := e.submitQueued("a")
	err := e.sv.S.Tx(func(tx *sql.Tx) error {
		l := e.lane(id)
		r := &store.Run{LaneID: id, Incarnation: 1, Token: "t", Phase: store.PhaseLaunching, StartedAt: e.clk.Now()}
		if err := store.InsertRun(tx, r); err != nil {
			return err
		}
		l.CurrentRunID = r.ID
		return store.SaveLane(tx, l, e.clk.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.tick()
	e.wantHeld(id, "run: waiting for its run #1 to end")
}

// A lane whose skills pack is cloning is held by its skills.
func TestLaunchHeldSkills(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, skilled, nil)
	ids, _ := e.lostClone(1)
	id := ids[0]
	release := e.release()
	e.sv.beforeClone = func(ctx context.Context) {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	if _, err := Send(e.sv.S, e.clk.Now(), CmdRetry, id, Command{}); err != nil {
		t.Fatal(err)
	}
	e.tickOnce()
	e.tickOnce()
	got := e.held(id)
	if len(got) != 1 || !strings.HasPrefix(got[0], "skills: waiting for its skills pack ") {
		t.Fatalf("launch_held rows %q, want one skills row", got)
	}
	e.unblock(release)
	e.waitClones()
	e.tick()
	e.want(id, "running")
	if again := e.held(id); len(again) != 1 {
		t.Fatalf("launch_held rows after the launch: %q", again)
	}
}

// A lane whose worktree is still being made is held by its prep.
func TestLaunchHeldPrep(t *testing.T) {
	e := newEnv(t, hooked, func(c *Config) { c.PrepWait = 10 * time.Millisecond })
	release := e.release()
	e.sv.beforePrep = func(ctx context.Context, _ string) {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	id := e.submitQueued("a")
	for range 2 {
		if err := e.sv.Tick(); err != nil {
			t.Fatal(err)
		}
	}
	e.wantHeld(id, "prep: preparing the worktree")
	e.unblock(release)
	<-e.sv.preps[id].done
	e.tick()
	e.want(id, "running")
	e.wantHeld(id, "prep: preparing the worktree")
}
