package supervisor

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// deadEndScreen ends the way Claude Code's screen does after an API error,
// as the stub's DeadEndScreen reads it.
const deadEndScreen = "work\nDEAD END\n\n  hint\n\n────\n❯\n────\n"

// freshAudit is the lane's fresh_session audit rows.
func (e *env) freshAudit(id string) []store.AuditRow {
	e.t.Helper()
	rows, err := store.AuditLog(e.sv.S.DB, id, 200)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []store.AuditRow
	for _, a := range rows {
		if a.Action == "fresh_session" {
			out = append(out, a)
		}
	}
	return out
}

// wantFresh checks r2 started a new conversation with a handoff, not a resume
// of r1's, and that the audit says why.
func (e *env) wantFresh(id string, r1, r2 *stub.Run) {
	e.t.Helper()
	if r2.Spec.Resume || r2.Spec.HarnessSessionID == r1.Spec.HarnessSessionID {
		e.t.Fatalf("run 2 resumed %s: %+v", r1.Spec.HarnessSessionID, r2.Spec)
	}
	l := e.lane(id)
	for _, want := range []string{"## Task\n\nfix the bug", "## Fresh session", "dead end on screen", "on branch " + l.Branch,
		"add a.txt", "Your last progress note:\n\n> tests written, fixing the parser"} {
		if !strings.Contains(r2.Spec.Prompt, want) {
			e.t.Errorf("prompt lacks %q:\n%s", want, r2.Spec.Prompt)
		}
	}
	rows := e.freshAudit(id)
	if len(rows) != 1 || rows[0].RunID != e.lane(id).CurrentRunID ||
		rows[0].Detail != "not resuming run 1's conversation, which ended on an error every resume meets again: dead end on screen" {
		e.t.Fatalf("fresh_session rows %+v", rows)
	}
}

// startDeadEnd launches a lane whose run commits, reports progress and then
// shows the dead-end error.
func startDeadEnd(e *env) (string, *stub.Run) {
	id := e.submit("fix the bug")
	e.tick()
	r1 := e.launches(1)
	e.hook(r1, adapter.HookBusy)
	e.commit(r1, "a.txt")
	e.declare(r1, worker.Declaration{Kind: worker.Progress, Note: "tests written, fixing the parser"})
	e.tick()
	e.ad.Screen = deadEndScreen
	return id, r1
}

// A run that dies on an error every resume meets again relaunches into a
// fresh conversation; the run after that resumes as usual.
func TestDeadEndRelaunchStartsFresh(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id, r1 := startDeadEnd(e)
	crash(t, r1)
	e.tick()
	e.tick()
	e.clk.Add(30)
	e.tick()
	r2 := e.launches(2)
	e.wantFresh(id, r1, r2)

	e.ad.Screen = ""
	e.hook(r2, adapter.HookBusy)
	crash(t, r2)
	e.tick()
	e.tick()
	e.clk.Add(60)
	e.tick()
	if r3 := e.launches(3); !r3.Spec.Resume || r3.Spec.HarnessSessionID != r2.Spec.HarnessSessionID ||
		strings.Contains(r3.Spec.Prompt, "## Fresh session") {
		t.Fatalf("run 3 doesn't resume run 2: %+v", r3.Spec)
	}
	if n := len(e.freshAudit(id)); n != 1 {
		t.Fatalf("%d fresh_session rows", n)
	}
}

// A retry after the captain cancels a lane stuck on the error starts fresh too.
func TestDeadEndRetryStartsFresh(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id, r1 := startDeadEnd(e)
	if res := e.send(CmdCancel, id, Command{}); !strings.HasPrefix(res, "cancelled") {
		t.Fatalf("cancel: %s", res)
	}
	e.ad.Screen = ""
	e.send(CmdRetry, id, Command{})
	e.tick()
	e.wantFresh(id, r1, e.launches(2))
}

// Every other end resumes the conversation: a crash, a rate limit that parks
// the worker, a cancel, and an error line that isn't the last thing on screen.
func TestOtherFailuresResume(t *testing.T) {
	parallelForgeTest(t)
	for _, c := range []struct {
		name, screen string
		end          func(e *env, id string, r *stub.Run)
	}{
		{"crash", "stub screen", func(e *env, id string, r *stub.Run) {
			crash(e.t, r)
			e.tick()
			e.tick()
			e.clk.Add(30)
			e.tick()
		}},
		{"crash after recovering", "DEAD END" + strings.Repeat("\nmore work", 20), func(e *env, id string, r *stub.Run) {
			crash(e.t, r)
			e.tick()
			e.tick()
			e.clk.Add(30)
			e.tick()
		}},
		{"rate limit park", "∷ API Error: 429 rate limited", func(e *env, id string, r *stub.Run) {
			for range 3 {
				e.hook(r, adapter.HookBusy)
				e.stop(r, "rate_limit")
				e.tick()
				e.clk.Add(61)
				e.tick()
			}
			e.want(id, "parked/stale")
			e.send(CmdResume, id, Command{})
			e.tick()
		}},
		{"cancel", "stub screen", func(e *env, id string, r *stub.Run) {
			e.send(CmdCancel, id, Command{})
			e.send(CmdRetry, id, Command{})
			e.tick()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, hooked, nil)
			id := e.submit("fix the bug")
			e.tick()
			r1 := e.launches(1)
			e.hook(r1, adapter.HookBusy)
			e.ad.Screen = c.screen
			c.end(e, id, r1)
			r2 := e.launches(2)
			if !r2.Spec.Resume || r2.Spec.HarnessSessionID != r1.Spec.HarnessSessionID ||
				strings.Contains(r2.Spec.Prompt, "## Fresh session") {
				t.Fatalf("run 2 doesn't resume run 1: %+v", r2.Spec)
			}
			if rows := e.freshAudit(id); len(rows) != 0 {
				t.Fatalf("fresh_session rows %+v", rows)
			}
		})
	}
}
