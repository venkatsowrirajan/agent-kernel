package supervisor

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

const steerStopped = "message queued; verification stopped and the worker is requeued to read it"

// A steer while a lane's checks run stops them and requeues the worker with
// the message. Nothing is delivered, and the stopped checks count for no
// head: the next complete runs them again, on the same head too.
func TestSteerStopsChecks(t *testing.T) {
	e := newEnv(t, hooked, nil)
	e.repoChecks(devlane.RepoConfig{Checks: []string{"sleep 30"}})
	id := e.submit("task")
	e.tick()
	r := e.launches(1)
	e.commit(r, "a.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete})
	e.tick()
	if l := e.want(id, "verifying"); l.VerifyStep != StepChecks || len(e.sv.checks) != 1 {
		t.Fatalf("lane %+v, %d checks", l, len(e.sv.checks))
	}
	if res := e.send(CmdSteer, id, Command{Text: "use v2"}); res != steerStopped {
		t.Fatalf("result %q", res)
	}
	if len(e.sv.checks) != 0 {
		t.Fatal("checks outlived the steer")
	}
	r2 := e.launches(2)
	if !strings.Contains(r2.Spec.Prompt, "use v2") || strings.Contains(r2.Spec.Prompt, "Returned by the kernel") {
		t.Fatalf("prompt:\n%s", r2.Spec.Prompt)
	}
	l := e.want(id, "running")
	if l.CheckedHead != "" || l.VerifyStep != "" || l.VerifyAttempts != 0 {
		t.Fatalf("lane %+v", l)
	}
	if !e.audited(id, "verify_reject", "captain steered") {
		t.Fatal("audit trail lacks the steer's stop")
	}
	evs, _ := store.ListEvents(e.sv.S.DB, "", id, 50)
	for _, ev := range evs {
		if ev.Type == "kernel.checked" {
			t.Fatalf("a stopped check posted a result: %+v", ev)
		}
	}
	if e.fg.opened() != 0 || git(t, e.origin, "branch", "--list", "ak/"+id) != "" {
		t.Fatal("the pre-steer head was delivered")
	}

	e.declare(r2, worker.Declaration{Kind: worker.Complete})
	e.tick()
	if l := e.want(id, "verifying"); l.VerifyStep != StepChecks {
		t.Fatalf("checks didn't run again: %+v", l)
	}
	e.send(CmdCancel, id, Command{})
}

// A steer while a lane is in review stops the review and requeues the worker
// with the message. The stopped reviewer's verdict counts for nothing, and
// the next head gets a review of its own.
func TestSteerStopsReview(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitReviewed("x")
	e.tick()
	r1 := e.launches(1)
	rv, rr := e.finish(id, r1, "a.txt")
	if res := e.send(CmdSteer, id, Command{Text: "use v2"}); res != steerStopped {
		t.Fatalf("result %q", res)
	}
	if c := e.want(rv.ID, "closed"); exists(c.Worktree) {
		t.Fatalf("review lane %+v", c)
	}
	r2 := e.launches(3)
	if r2.Spec.LaneID != id || !strings.Contains(r2.Spec.Prompt, "use v2") {
		t.Fatalf("rerun %s prompt:\n%s", r2.Spec.LaneID, r2.Spec.Prompt)
	}
	// A verdict arriving after the steer changes nothing.
	if _, err := worker.Declare(e.sv.S, e.clk.Now(), rr.Spec.Token, worker.Declaration{Kind: worker.Complete,
		Verdict: worker.VerdictApprove}); err == nil {
		e.tick()
	}
	if l := e.want(id, "running"); l.ReviewedHead != "" || l.VerifyStep != "" {
		t.Fatalf("lane %+v", l)
	}
	if e.fg.opened() != 0 {
		t.Fatal("the pre-steer head was delivered")
	}
	rv2, _ := e.finish(id, r2, "b.txt")
	if rv2.ID == rv.ID || rv2.StartAt == rv.StartAt {
		t.Fatalf("review lane %+v", rv2)
	}
}

// A steer that arrives once the delivery has begun pushing can't stop it. A
// lane that follows its PR after takes the message in a steer round. One that
// won't refuses it, saying why, so it isn't lost unread.
func TestSteerAfterDeliveryBegan(t *testing.T) {
	for _, follow := range []bool{false, true} {
		name := "no follow"
		if follow {
			name = "follow"
		}
		t.Run(name, func(t *testing.T) {
			parallelForgeTest(t)
			var e *env
			if follow {
				e, _ = newFollowEnv(t)
			} else {
				e = newEnv(t, hooked, nil)
			}
			id := e.submit("task")
			e.tick()
			e.stallAfterOpen(id)
			// One tick, as the stalled delivery holds e.tick.
			evID, err := Send(e.sv.S, e.clk.Now(), CmdSteer, id, Command{Text: "use v2"})
			if err != nil {
				t.Fatal(err)
			}
			e.tickOnce()
			ev, err := store.GetEvent(e.sv.S.DB, evID)
			if err != nil {
				t.Fatal(err)
			}
			ms, err := store.Messages(e.sv.S.DB, id, false)
			if err != nil {
				t.Fatal(err)
			}
			e.want(id, "verifying")
			if !follow {
				if !strings.Contains(ev.Result, "already begun delivering its head") || !strings.Contains(ev.Result, "isn't queued") ||
					len(ms) != 0 {
					t.Fatalf("result %q, messages %+v", ev.Result, ms)
				}
			} else if !strings.Contains(ev.Result, "steer round once the lane follows its PR") || len(ms) != 1 {
				t.Fatalf("result %q, messages %+v", ev.Result, ms)
			}

			// The delivery finishes on the next supervisor, once.
			e.reopen()
			e.fg.mu.Lock()
			e.fg.stallCreate = false
			e.fg.mu.Unlock()
			e.tick()
			if e.fg.opened() != 1 {
				t.Fatalf("%d PRs opened", e.fg.opened())
			}
			if !follow {
				e.want(id, "done")
				return
			}
			e.tick()
			r2 := e.launches(2)
			if !strings.Contains(r2.Spec.Prompt, "use v2") {
				t.Fatalf("prompt:\n%s", r2.Spec.Prompt)
			}
		})
	}
}
