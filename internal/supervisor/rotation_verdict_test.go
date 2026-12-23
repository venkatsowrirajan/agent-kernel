package supervisor

import (
	"fmt"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

func TestRotationNonblockingDoesNotBounce(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, Review: true, ReviewRounds: 4})
	id := e.submit("x")
	e.tick()
	_, rr := e.finish(id, e.launches(1), "a.txt")
	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges,
		Findings: []store.Finding{{Text: "optional improvement", Severity: worker.SevShouldFix}}})
	e.tick()
	e.tick()
	l := e.want(id, "done")
	ms, err := store.Messages(e.sv.S.DB, id, true)
	if l.VerifyAttempts != 0 || len(l.ReviewCycle.History) != 1 || err != nil ||
		len(ms) != 0 || len(l.ReviewCycle.Optional) != 1 ||
		!strings.Contains(devlane.Brief(l, 2, nil, nil, ""), "Optional reviewer findings") {
		t.Fatalf("lane %+v messages %+v err %v", l, ms, err)
	}
}

func TestRotationReviewerChangeClearsPendingRetry(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		command Command
		model   string
		harness string
		effort  string
	}{
		{name: "rotation", command: Command{ReviewModels: []store.ReviewModel{{Model: "replacement"}}}, model: "replacement", harness: "stub"},
		{name: "model", command: Command{ReviewModel: "replacement"}, model: "replacement", harness: "stub"},
		{name: "harness", command: Command{ReviewHarness: "screeny"}, model: "original", harness: "screeny"},
		{name: "effort", command: Command{ReviewReasoningEffort: "high"}, model: "original", harness: "stub", effort: "high"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, sc := newScreenEnv(t, nil)
			e.ad.Capability.PickModel, e.ad.Capability.PickReasoningEffort = true, true
			sc.Capability = e.ad.Capability
			e.repoChecks(devlane.RepoConfig{NoChecks: true, Review: true, ReviewModel: "original", ReviewRounds: 4})
			id := e.submit("task")
			e.tick()
			_, rr := e.finish(id, e.launches(1), "change.txt")
			r, err := worker.CurrentRun(e.sv.S.DB, rr.Spec.Token)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "worker",
				Type: "worker.complete", LaneID: r.LaneID, RunID: r.ID, Token: r.Token,
				DedupKey: fmt.Sprintf("malformed:%d", r.ID),
				Payload:  map[string]any{"kind": "complete", "verdict": "INVALID"}}); err != nil {
				t.Fatal(err)
			}
			e.tick()
			e.tick()
			before := e.lane(id).ReviewCycle
			if !before.Retry || len(before.History) != 1 {
				t.Fatalf("no pending failed-round retry: %+v", before)
			}
			e.send(CmdSetChecks, id, tt.command)
			e.tick()
			l := e.lane(id)
			rv := e.lane(l.ReviewLane)
			if rv.Model != tt.model || rv.Harness != tt.harness || rv.ReasoningEffort != tt.effort || l.ReviewCycle.Retry {
				t.Fatalf("replacement ignored: reviewer %+v, cycle %+v", rv, l.ReviewCycle)
			}
			if len(l.ReviewCycle.History) != len(before.History) || l.ReviewCycle.Since != before.Since ||
				l.ReviewCycle.Extra != before.Extra || l.ReviewCycle.Rounds != before.Rounds {
				t.Fatalf("reviewer change reset the budget: before %+v, after %+v", before, l.ReviewCycle)
			}
		})
	}
}

func TestRotationMalformedVerdictRetriesOnce(t *testing.T) {
	t.Parallel()
	for _, payload := range []any{
		map[string]any{"kind": "complete", "verdict": "APPROVE"},
		map[string]any{"kind": "complete", "verdict": "approve", "findings": []store.Finding{{Text: "bad", Severity: "blocking"}}},
		map[string]any{"kind": "complete", "verdict": "approve", "extra": true},
		map[string]any{"kind": "complete", "verdict": "changes", "findings": []store.Finding{{Text: "bad", Severity: "maybe"}}},
	} {
		t.Run(fmt.Sprint(payload), func(t *testing.T) {
			e := newEnv(t, hooked, nil)
			e.repoChecks(devlane.RepoConfig{NoChecks: true, Review: true, ReviewRounds: 4})
			id := e.submit("x")
			e.tick()
			_, rr := e.finish(id, e.launches(1), "a.txt")
			for i := 0; i < 2; i++ {
				r, err := worker.CurrentRun(e.sv.S.DB, rr.Spec.Token)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "worker",
					Type: "worker.complete", LaneID: r.LaneID, RunID: r.ID, Token: r.Token,
					DedupKey: fmt.Sprintf("malformed:%d", r.ID), Payload: payload}); err != nil {
					t.Fatal(err)
				}
				e.tick()
				e.tick()
				if i == 0 {
					l := e.want(id, "verifying")
					if len(l.ReviewCycle.History) != 1 || l.ReviewCycle.History[0].Verdict != "failed" {
						t.Fatalf("malformed verdict not recorded: %+v", l)
					}
					rr = e.launches(3)
				}
			}
			l := e.want(id, "failed")
			if len(l.ReviewCycle.History) != 2 || !strings.Contains(l.OutcomeReason, "one retry") {
				t.Fatalf("malformed verdict not bounded: %+v", l)
			}
		})
	}
}
