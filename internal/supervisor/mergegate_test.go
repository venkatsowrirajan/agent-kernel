package supervisor

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// gateRig is a store where every gate holds on lane ldev's PR 7 at head h1:
// an audited grant on, a followed lane the kernel delivered h1 for, a
// settled read of the open PR with green CI on base tip b1, a clean
// verdict on h1 from PR review lane lrev that saw b1, and the merge state
// and bypass reads clean. st is the read, edited before save.
type gateRig struct {
	q  store.Q
	in MergeInput
	st devlane.PRStatus
	v  store.PRVerdict
	// What gates saves: failures for the read, a head not settled, and no
	// verdict at all.
	failures  int
	unsettle  bool
	noVerdict bool
}

const gateOrigin = "git@github.com:o/r.git"

func newGateRig(t *testing.T) *gateRig {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	q := s.DB
	r := &store.Repo{Name: "r", Path: "/src/r", Origin: gateOrigin, Base: "main", CreatedAt: 1}
	if err := store.InsertRepo(q, r); err != nil {
		t.Fatal(err)
	}
	if err := store.AddGrant(q, &store.MergeGrant{Repo: "r", Origin: store.RepoKey(r), Mode: store.MergeOn,
		SetBy: "cli", At: 2}); err != nil {
		t.Fatal(err)
	}
	l := &store.Lane{ID: "ldev", Pack: lane.KindDev, Title: "dev", Repo: "/src/r", OriginURL: gateOrigin,
		Branch: "ak/ldev", BaseBranch: "main", PRURL: mergePR, Delivery: devlane.DeliverPR,
		State: string(lane.Following), CreatedAt: 1, UpdatedAt: 1}
	rev := &store.Lane{ID: "lrev", Pack: lane.KindReport, Title: "review", Repo: "/src/r", OriginURL: gateOrigin,
		PR: 7, PRReviewOf: "ldev", State: string(lane.Done), CreatedAt: 1, UpdatedAt: 1}
	for _, x := range []*store.Lane{l, rev} {
		if err := store.InsertLane(q, x); err != nil {
			t.Fatal(err)
		}
	}
	eff, err := store.EnsureEffect(q, 3, "ldev", "push", "push:h1")
	if err != nil || store.FinishEffect(q, 3, eff.ID, "done", "h1", "") != nil {
		t.Fatal(err)
	}
	yes := true
	g := &gateRig{q: q,
		st: devlane.PRStatus{State: "OPEN", Head: "h1", Branch: "ak/ldev", Base: "main", BaseSHA: "b1",
			Mergeable: &yes, RequiredKnown: true,
			Runs: []devlane.CIRun{{ID: 1, Name: "ci", Event: "push", Branch: "ak/ldev", Result: devlane.CIPass}}},
		v: store.PRVerdict{Schema: 1, HeadSHA: "h1", BaseSHA: "b1", Verdict: "approve", Intent: "stated",
			Risk: &store.PRRisk{Level: "low", Reason: "r"}, Findings: []store.PRFinding{},
			Coverage: &store.PRCoverage{Reviewed: []string{"x"}, Unreviewed: []string{}}},
		in: MergeInput{Lane: l, Now: 600, MaxAge: 900,
			State: &devlane.MergeState{State: "OPEN", Head: "h1", Base: "main", Status: "CLEAN",
				Mergeable: "MERGEABLE"},
			Bypass: &Bypass{Why: "1 ruleset(s) on main read current_user_can_bypass \"never\""}}}
	return g
}

// gates saves the rig's read and verdict, then evaluates.
func (g *gateRig) gates(t *testing.T) []MergeGate {
	t.Helper()
	b, err := json.Marshal(g.st)
	if err != nil {
		t.Fatal(err)
	}
	f := &store.ForgePR{LaneID: "ldev", PRURL: mergePR, Status: string(b), ReadAt: 500, StableHead: "h1",
		StableAt: 400, Failures: g.failures}
	if g.unsettle {
		f.StableHead = "h0"
	}
	if err := store.SaveForgePR(g.q, f); err != nil {
		t.Fatal(err)
	}
	if !g.noVerdict {
		if err := store.SavePRVerdict(g.q, "lrev", store.PRRepoKey(g.in.Lane), 7, "h1", g.v, 10); err != nil {
			t.Fatal(err)
		}
	}
	gs, err := MergeGates(g.q, g.in)
	if err != nil {
		t.Fatal(err)
	}
	return gs
}

// mergedCheck stores the lane's merged-tree check of head on base.
func (g *gateRig) mergedCheck(t *testing.T, head, base, status string) {
	t.Helper()
	if err := store.SaveMergedCheck(g.q, &store.MergedCheck{LaneID: "ldev", Head: head, Branch: "ak/ldev", Base: base,
		Status: status, StartedAt: 450, EndedAt: 460}); err != nil {
		t.Fatal(err)
	}
}

func (g *gateRig) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := g.q.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

var gateOrder = []string{GateGrant, GateLane, GatePR, GateHead, GateStacked, GateCI, GateReview, GateBase, GateChanges,
	GateThreads, GateGitHub, GateBypass, GateHoldPaths}

// TestMergeGates flips each gate alone and checks that exactly that gate
// fails, with words that say why. Unknowns fail too.
func TestMergeGates(t *testing.T) {
	t.Run("every gate holds", func(t *testing.T) {
		gs := newGateRig(t).gates(t)
		if len(gs) != len(gateOrder) {
			t.Fatalf("%d gates, want %d", len(gs), len(gateOrder))
		}
		for i, g := range gs {
			if g.Name != gateOrder[i] || !g.Holds || g.Value == "" {
				t.Errorf("gate %d: %+v", i, g)
			}
		}
		if g, held := FirstHeld(gs); held {
			t.Errorf("held by %+v", g)
		}
	})
	for _, c := range []struct {
		name   string
		gate   string
		edit   func(t *testing.T, g *gateRig)
		value  string // part of the failing gate's value
		kernel bool
	}{
		{"no grant", GateGrant, func(t *testing.T, g *gateRig) { g.exec(t, `DELETE FROM merge_grants`) },
			"merging is off for r", true},
		{"grant off", GateGrant, func(t *testing.T, g *gateRig) {
			if err := store.AddGrant(g.q, &store.MergeGrant{Repo: "r", Origin: "github.com/o/r", Mode: store.MergeOff,
				SetBy: "cli", At: 4}); err != nil {
				t.Fatal(err)
			}
		}, "merging is off for r", true},
		{"grant unaudited", GateGrant, func(t *testing.T, g *gateRig) {
			g.exec(t, `INSERT INTO merge_grants (repo, origin, mode, set_by, at) VALUES ('r', 'github.com/o/r', 'on', 'cli', 9)`)
		}, "isn't verified", true},
		{"paused", GateGrant, func(t *testing.T, g *gateRig) {
			if err := store.PauseMerges(g.q, 5, "cli"); err != nil {
				t.Fatal(err)
			}
		}, "ak merge pause holds every merge", true},
		{"open question", GateLane, func(t *testing.T, g *gateRig) {
			if err := store.InsertDecision(g.q, &store.Decision{LaneID: "ldev", Question: "which?", CreatedAt: 5}); err != nil {
				t.Fatal(err)
			}
		}, "open question", false},
		{"unread message", GateLane, func(t *testing.T, g *gateRig) {
			if err := store.InsertMessage(g.q, &store.Message{LaneID: "ldev", Text: "also fix x", CreatedAt: 5}); err != nil {
				t.Fatal(err)
			}
		}, "captain message", false},
		{"follow round", GateLane, func(t *testing.T, g *gateRig) { g.in.Lane.FollowRound = "ci" },
			"follow round is under way", false},
		{"size gate", GateLane, func(t *testing.T, g *gateRig) { g.in.Lane.SizeGate.Pending = true },
			"diff-size gate", false},
		{"adopted", GateLane, func(t *testing.T, g *gateRig) {
			g.in.Lane.FollowSeen = devlane.FollowSeen{Adopted: true}.Encode()
		}, "adopted PR", true},
		{"not followed", GateLane, func(t *testing.T, g *gateRig) { g.in.Lane.State = string(lane.Done) },
			"doesn't follow this PR", true},
		{"read failed", GatePR, func(t *testing.T, g *gateRig) { g.failures = 1 },
			"the last PR read failed", false},
		{"stale read", GatePR, func(t *testing.T, g *gateRig) { g.in.Now = 500 + 901 }, "stale", false},
		{"not delivered", GateHead, func(t *testing.T, g *gateRig) {
			eff, err := store.EnsureEffect(g.q, 4, "ldev", "push", "push:h2")
			if err != nil || store.FinishEffect(g.q, 4, eff.ID, "done", "h2", "") != nil {
				t.Fatal(err)
			}
		}, "not h2, the head the kernel delivered", false},
		{"not settled", GateHead, func(t *testing.T, g *gateRig) { g.unsettle = true }, "hasn't settled", false},
		{"stacked base", GateStacked, func(t *testing.T, g *gateRig) { g.exec(t, `UPDATE repos SET base = 'trunk'`) },
			"not the repo's base branch trunk", false},
		{"stacked on an open PR", GateStacked, func(t *testing.T, g *gateRig) {
			g.in.Lane.FollowSeen = devlane.FollowSeen{BasePRURL: "https://github.com/o/r/pull/6"}.Encode()
		}, "stacked on https://github.com/o/r/pull/6", false},
		{"CI fails", GateCI, func(t *testing.T, g *gateRig) { g.st.Runs[0].Result = devlane.CIFail },
			"CI fails on h1: ci", false},
		{"CI pending", GateCI, func(t *testing.T, g *gateRig) { g.st.Runs[0].Result = devlane.CIPending },
			"CI hasn't passed on h1", false},
		{"CI cancelled before it ran", GateCI, func(t *testing.T, g *gateRig) {
			g.st.Runs[0].Result, g.st.Runs[0].NotRun = devlane.CIFail, true
		}, "CI is pending on h1: ci had jobs cancelled before they ran", false},
		{"CI green on another head only", GateCI, func(t *testing.T, g *gateRig) {
			g.st.Runs = append(g.st.Runs, devlane.CIRun{ID: 2, Name: "lint", Event: "push", Branch: "ak/ldev",
				Result: devlane.CIFail})
		}, "CI fails on h1: lint", false},
		{"required checks unknown", GateCI, func(t *testing.T, g *gateRig) { g.st.RequiredKnown = false },
			"required checks couldn't be read", false},
		{"review not clean", GateReview, func(t *testing.T, g *gateRig) { g.v.Verdict = "request_changes" },
			"isn't clean", false},
		{"review from no PR review lane", GateReview, func(t *testing.T, g *gateRig) {
			g.exec(t, `UPDATE lanes SET pack = 'dev', pr = 0 WHERE id = 'lrev'`)
		}, "isn't from a PR review lane", false},
		{"judge sent the head on", GateReview, func(t *testing.T, g *gateRig) {
			v := &store.Verdict{LaneID: "ldev", Class: "review", Tier: "judge", SubjectHead: "h1", Action: "proceed",
				Status: store.VerdictApplied, CreatedAt: 5}
			if err := store.InsertVerdict(g.q, v); err != nil {
				t.Fatal(err)
			}
			g.in.Lane.ProceedVerdict = v.ID
		}, "a judge sent h1 on", false},
		{"base moved, no merged-tree check", GateBase, func(t *testing.T, g *gateRig) { g.v.BaseSHA = "b0" },
			"the base moved to b1 since the review", false},
		{"base moved, merged-tree check failed", GateBase, func(t *testing.T, g *gateRig) {
			g.v.BaseSHA = "b0"
			g.mergedCheck(t, "h1", "b1", store.MergedFailed)
		}, "merged-tree check failed", false},
		{"base moved, merged-tree check of another head", GateBase, func(t *testing.T, g *gateRig) {
			g.v.BaseSHA = "b0"
			g.mergedCheck(t, "h0", "b1", store.MergedPassed)
		}, "no merged-tree check ran on it", false},
		{"base tip unknown", GateBase, func(t *testing.T, g *gateRig) { g.st.BaseSHA = "" }, "no base tip", false},
		{"changes requested", GateChanges, func(t *testing.T, g *gateRig) {
			g.st.Reviews = []devlane.PRReview{{ID: 1, Author: "rev", State: "CHANGES_REQUESTED", CommitID: "h1"}}
		}, "asked for changes", false},
		{"review required", GateChanges, func(t *testing.T, g *gateRig) { g.in.State.ReviewDecision = "REVIEW_REQUIRED" },
			"waits for a required review", false},
		{"open threads", GateThreads, func(t *testing.T, g *gateRig) { g.in.State.UnresolvedThreads = 2 },
			"2 review threads", false},
		{"behind", GateGitHub, func(t *testing.T, g *gateRig) { g.in.State.Status = "BEHIND" }, "BEHIND", false},
		{"merge state unknown", GateGitHub, func(t *testing.T, g *gateRig) { g.in.State.Status = devlane.MergeUnknown },
			"UNKNOWN", false},
		{"mergeable unknown", GateGitHub, func(t *testing.T, g *gateRig) { g.in.State.Mergeable = devlane.MergeUnknown },
			"mergeable as UNKNOWN", false},
		{"draft", GateGitHub, func(t *testing.T, g *gateRig) { g.in.State.Draft = true }, "draft", false},
		{"merge queue", GateGitHub, func(t *testing.T, g *gateRig) { g.in.State.MergeQueue = true }, "merge queue", false},
		{"merge state of another head", GateGitHub, func(t *testing.T, g *gateRig) { g.in.State.Head = "h0" },
			"isn't of the open PR at h1", false},
		{"token can bypass", GateBypass, func(t *testing.T, g *gateRig) { g.in.Bypass = &Bypass{Can: true, Why: "admin"} },
			"could merge past", false},
		{"bypass not read", GateBypass, func(t *testing.T, g *gateRig) { g.in.Bypass = nil }, "isn't read yet", true},
		{"hold paths", GateHoldPaths, func(t *testing.T, g *gateRig) {
			g.exec(t, `UPDATE merge_grants SET hold_paths = '[".github/"]'`)
		}, "names hold paths (.github/)", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newGateRig(t)
			c.edit(t, g)
			gs := g.gates(t)
			var failed []string
			for _, x := range gs {
				if !x.Holds {
					failed = append(failed, x.Name)
				}
			}
			first, held := FirstHeld(gs)
			if len(failed) != 1 || !held || first.Name != c.gate || !strings.Contains(first.Value, c.value) ||
				first.Kernel != c.kernel {
				t.Fatalf("failed %v, first %+v; want only %s with %q, kernel %v", failed, first, c.gate, c.value, c.kernel)
			}
		})
	}
}

// TestMergeGatesUnread checks that the forge reads the kernel makes only
// before its own merge fail their gates while unread, and say so as the
// kernel's own hold, not the PR's.
func TestMergeGatesUnread(t *testing.T) {
	g := newGateRig(t)
	g.in.State, g.in.Bypass = nil, nil
	for _, x := range g.gates(t) {
		unread := x.Name == GateChanges || x.Name == GateThreads || x.Name == GateGitHub || x.Name == GateBypass
		if x.Holds == unread || x.Kernel != unread {
			t.Errorf("%+v", x)
		}
	}
	// The stored read still says what it knows: a conflict holds the PR.
	no := false
	g.st.Mergeable = &no
	for _, x := range g.gates(t) {
		if x.Name == GateGitHub && (x.Holds || x.Kernel || x.Value != "the PR has merge conflicts") {
			t.Errorf("conflict: %+v", x)
		}
	}
}

// TestMergeGatesNoVerdict: with no review of the head, the review gate is
// the first to fail, and the base gate fails too, having nothing to compare.
func TestMergeGatesNoVerdict(t *testing.T) {
	g := newGateRig(t)
	g.noVerdict = true
	first, held := FirstHeld(g.gates(t))
	if !held || first.Name != GateReview || first.Value != "no PR review of h1 yet" {
		t.Fatalf("%+v", first)
	}
}

// TestMergeGatesBaseMovedChecked: a base that moved since the review holds
// once a merged-tree check of the head passed on the new tip.
func TestMergeGatesBaseMovedChecked(t *testing.T) {
	g := newGateRig(t)
	g.v.BaseSHA = "b0"
	g.mergedCheck(t, "h1", "b1", store.MergedPassed)
	if first, held := FirstHeld(g.gates(t)); held {
		t.Fatalf("held by %+v", first)
	}
}
