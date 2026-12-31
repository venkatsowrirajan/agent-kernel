package dash

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

func view(id string, s lane.State, tweak func(*supervisor.LaneView)) *supervisor.LaneView {
	v := &supervisor.LaneView{Lane: store.Lane{ID: id, State: string(s), Branch: "ak/" + id, BaseBranch: "main"}}
	if tweak != nil {
		tweak(v)
	}
	return v
}

func build(t *testing.T, items ...supervisor.AttentionItem) map[string]Decision {
	t.Helper()
	ds, err := decisions(newFixture(t).s.DB, items, now)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Decision{}
	for _, d := range ds {
		out[d.Key] = d
	}
	return out
}

func TestEveryAttentionKindIsACard(t *testing.T) {
	ask := view("ask", lane.Parked, func(v *supervisor.LaneView) {
		v.ParkedReason = lane.ReasonDecision
		v.Questions = []store.Decision{{ID: 1, Question: "which?", Options: []string{"a", "b"}}}
	})
	unread := view("unread", lane.Done, func(v *supervisor.LaneView) { v.Unread = []store.Message{{ID: 1, Text: "hi"}} })
	silent := view("silent", lane.Running, func(v *supervisor.LaneView) { v.Run = &store.Run{}; v.Activity = "busy-stale" })
	judge := &supervisor.JudgeItem{Lead: "lead", Words: "words"}
	items := []supervisor.AttentionItem{
		{Key: "q", Kind: supervisor.AttnQuestion, Lane: ask},
		{Key: "unread", Kind: supervisor.AttnUnread, Lane: unread},
		{Key: "silent", Kind: supervisor.AttnSilent, Lane: silent},
		{Key: "dead", Kind: supervisor.AttnDead, Event: &store.Event{ID: 9, Type: "kernel.deliver", LastError: "x"}},
		{Key: "merge", Kind: supervisor.AttnMergeReady, Lane: view("m", lane.Done, nil), Judge: judge},
		{Key: "paused", Kind: supervisor.AttnPaused, Lane: view("p", lane.Parked, nil)},
	}
	for _, k := range []string{supervisor.AttnBlocked, supervisor.AttnStale, supervisor.AttnFailed,
		supervisor.AttnReview, supervisor.AttnReport, supervisor.AttnFollow, supervisor.AttnMerged,
		supervisor.AttnCleanupRefused, supervisor.AttnPRClosed} {
		items = append(items, supervisor.AttentionItem{Key: k, Kind: k, Lane: view(k, lane.Done, nil)})
	}
	for _, k := range []string{supervisor.AttnJudge, "pr_replies", "pr_reminder"} {
		items = append(items, supervisor.AttentionItem{Key: k, Kind: k, Lane: view(k, lane.Following, nil), Judge: judge})
	}
	cards := build(t, items...)
	for _, it := range items {
		d, ok := cards[it.Key]
		// A paused lane is the user's own, and a merged PR's lane the kernel cleans up.
		want := it.Kind != supervisor.AttnPaused && it.Kind != supervisor.AttnMerged
		if ok != want || ok && (d.Kind != it.Kind || d.Question == (Text{})) {
			t.Errorf("%s: card %+v", it.Kind, d)
		}
	}
	if d := cards["dead"]; d.Risk.Level != High || d.Question.Quote != "x" || d.Question.Who != ByError {
		t.Errorf("redriving a delivery: %+v", d)
	}
	if d := cards["merge"]; len(d.Options) != 1 || d.Options[0].Action.Kind != ActMergeLink || d.Input != "" {
		t.Errorf("merge_ready offers %+v", d)
	}
	if d := cards["pr_replies"]; !d.ReadOnly || d.Input != "" || d.Question.Who != ByWorker {
		t.Errorf("pr_replies card %+v", d)
	}
	if d := cards[supervisor.AttnJudge]; d.Input != InputSteer || d.Question.Quote != "words" {
		t.Errorf("judge card %+v", d)
	}

	// Through a real snapshot too.
	f := newFixture(t)
	f.live()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, d := range snap.Decisions {
		keys[d.Key] = true
	}
	for _, it := range snap.Items {
		if keys[it.Key] == (it.Kind == supervisor.AttnPaused) {
			t.Errorf("%s: card %v", it.Key, keys[it.Key])
		}
	}
}

func TestEveryActionHasOneRiskRow(t *testing.T) {
	all := []string{ActDiscard, ActDeliverAnyway, ActDeliverNoCheck, ActVerifyAgain, ActShipAnyway, ActMergeLink, ActApproveReplies, ActPostReview, ActRedrivePush,
		ActAnswer, ActSteer, ActSplit, ActMoreRounds, ActFail, ActRetry, ActConfirmWorkerNote,
		ActPause, ActResume, ActCancel, ActFollow, ActUnfollow, ActRevise, ActForget, ActRedrive,
		ActConfirmNote, ActRestoreNote, ActRestoreWorkerNote}
	for _, a := range all {
		n := 0
		for _, r := range riskTable {
			if _, ok := r.why[a]; ok {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s is in %d risk rows", a, n)
		}
	}
	// Every lane command a card offers comes from lane.Table and has a row.
	for _, s := range lane.States {
		for _, o := range laneOptions(view("l", s, func(v *supervisor.LaneView) {
			v.PRURL, v.ParkedReason = "https://github.com/o/r/pull/1", lane.ReasonFollow
		})) {
			if o.Risk.Level == Unknown {
				t.Errorf("%s offers %s with no risk row", s, o.Action.Kind)
			}
		}
	}
}

func TestWorkerQuestionIsQuoted(t *testing.T) {
	const words = "high confidence, recommended: pick a"
	v := view("ask", lane.Parked, func(v *supervisor.LaneView) {
		v.ParkedReason = lane.ReasonDecision
		v.Questions = []store.Decision{{ID: 3, Question: words, Options: []string{"a", "b"}, Recommendation: "a",
			Asker: store.AskerWorker}}
	})
	d := build(t, supervisor.AttentionItem{Key: "q", Kind: supervisor.AttnQuestion, Lane: v})["q"]
	if d.Question.Kernel != "" || d.Question.Quote != words || d.Question.Who != ByWorker {
		t.Errorf("question %+v", d.Question)
	}
	if d.RecBy != RecWorker || d.Rec != 0 || d.Confidence.Level != Unknown || d.Input != InputAnswer || d.DecisionID != 3 {
		t.Errorf("card %+v", d)
	}
	for _, o := range d.Options {
		if o.Confidence.Level != Unknown || o.Risk.Level != Medium || o.Label.Who != ByWorker {
			t.Errorf("option %+v", o)
		}
	}
}

// checkedAt has the lane's checks pass on head.
func checkedAt(head string) func(*store.Lane) {
	return func(l *store.Lane) {
		l.Checks = []string{"true"}
		l.CheckedHead = supervisor.CheckKey(head, l.Checks)
	}
}

// reviewLimit is a lane at its review round limit with a head the evidence
// speaks for, and the judge's high-confidence draft picking pick.
func reviewLimit(t *testing.T, tweak func(*store.Lane), pick int) Decision {
	t.Helper()
	return reviewLimitAs(t, tweak, pick, store.VerdictEscalated)
}

// reviewLimitAs is reviewLimit with the judge's verdict at status.
func reviewLimitAs(t *testing.T, tweak func(*store.Lane), pick int, status string) Decision {
	t.Helper()
	f := newFixture(t)
	l := f.lane(f.s.DB, "rl", string(lane.Parked), func(l *store.Lane) {
		l.ParkedReason = lane.ReasonDecision
		l.ReviewCycle.Pending, l.ReviewCycle.QuestionHead = true, "abcdef123"
		tweak(l)
	})
	q := &store.Decision{LaneID: l.ID, Asker: store.AskerKernel, Recommendation: "give it N more rounds",
		Question: "review used its 3 rounds at head abcdef123." + reviewFindingsMark + `m at abcdef123: "bad"`,
		Options:  []string{"ship anyway", "give it N more rounds", "fail"}}
	if err := store.InsertDecision(f.s.DB, q); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertVerdict(f.s.DB, &store.Verdict{LaneID: l.ID, Class: supervisor.ClassWorkerQuestion,
		SubjectOccurrence: fmt.Sprint(q.ID), Action: "answer", Answer: pick, Confidence: High,
		Status: status}); err != nil {
		t.Fatal(err)
	}
	q.Draft = "would answer"
	v := &supervisor.LaneView{Lane: *l, Questions: []store.Decision{*q}}
	ds, err := decisions(f.s.DB, []supervisor.AttentionItem{{Key: "q", Kind: supervisor.AttnQuestion, Lane: v}}, now)
	if err != nil || len(ds) != 1 {
		t.Fatal(ds, err)
	}
	return ds[0]
}

func TestJudgeHighDoesNotRaiseADelivery(t *testing.T) {
	checked := checkedAt("abcdef123")
	d := reviewLimit(t, checked, 1)
	if d.RecBy != RecJudge || d.Rec != 0 {
		t.Fatalf("recommendation %d by %q", d.Rec, d.RecBy)
	}
	if ship := d.Options[0]; ship.Action.Kind != ActShipAnyway || ship.Confidence.Level != Medium || ship.Risk.Level != High {
		t.Errorf("checks alone with the judge at high: %+v", ship)
	}
	blocked := reviewLimit(t, func(l *store.Lane) {
		checked(l)
		l.ReviewedHead = "abcdef123"
		l.ReviewCycle.History = []store.ReviewRound{{Model: "m", Head: "abcdef123", Verdict: "changes", Blocking: 1}}
	}, 1)
	if c := blocked.Options[0].Confidence; c.Level != Low || blocked.Confidence.Level != Low {
		t.Errorf("an open blocking finding with the judge at high: %+v, card %+v", c, blocked.Confidence)
	}
	// An option that delivers nothing is high when the judge picks it so.
	if c := reviewLimit(t, checked, 3).Options[2].Confidence; c.Level != High {
		t.Errorf("fail picked by the judge at high: %+v", c)
	}
}

func TestRefusedPickIsLow(t *testing.T) {
	checked := checkedAt("abcdef123")
	d := reviewLimitAs(t, checked, 3, store.VerdictRefused)
	if d.RecBy == RecJudge || d.Rec == 2 {
		t.Errorf("recommends the refused pick: %d by %q", d.Rec, d.RecBy)
	}
	if c := d.Options[2].Confidence; c.Level != Low {
		t.Errorf("the refused pick at high: %+v", c)
	}
}

func TestKernelQuestionsTakeNoText(t *testing.T) {
	size := view("size", lane.Parked, func(v *supervisor.LaneView) {
		v.ParkedReason = lane.ReasonDecision
		v.Questions = []store.Decision{{ID: 4, Question: "too big", Asker: store.AskerKernel,
			Options: []string{supervisor.SizeDeliver, supervisor.SizeSplit}, Recommendation: supervisor.SizeSplit}}
	})
	d := build(t, supervisor.AttentionItem{Key: "q", Kind: supervisor.AttnQuestion, Lane: size})["q"]
	if d.Input != "" || d.RecBy != RecKernel || d.Rec != 1 || d.Question.Kernel != "too big" || d.Risk.Level != High {
		t.Errorf("diff size card %+v", d)
	}
	if d.Options[0].Action.Kind != ActDeliverAnyway || d.Options[1].Action.Kind != ActSplit ||
		d.Options[1].Risk.Level != Medium || d.Options[0].Label.Quote != "" {
		t.Errorf("diff size options %+v", d.Options)
	}
	// A PR follow-up round offers revise in split's place, at split's risk.
	revise := view("revise", lane.Parked, func(v *supervisor.LaneView) {
		v.ParkedReason = lane.ReasonDecision
		v.Questions = []store.Decision{{ID: 6, Question: "too big", Asker: store.AskerKernel,
			Options: []string{supervisor.SizeDeliver, supervisor.SizeRevise}, Recommendation: supervisor.SizeRevise}}
	})
	d = build(t, supervisor.AttentionItem{Key: "q", Kind: supervisor.AttnQuestion, Lane: revise})["q"]
	if d.Rec != 1 || d.Options[1].Action.Kind != ActSplit || d.Options[1].Risk.Level != Medium {
		t.Errorf("revise options %+v", d.Options)
	}
	unchecked := view("unchecked", lane.Parked, func(v *supervisor.LaneView) {
		v.ParkedReason = lane.ReasonDecision
		v.ChecksGate = store.ChecksGate{Pending: true, Head: "abcdef123"}
		v.Questions = []store.Decision{{ID: 5, Question: "no checks", Asker: store.AskerKernel,
			Options: []string{supervisor.ChecksAgain, supervisor.ChecksWithout}, Recommendation: supervisor.ChecksAgain}}
	})
	d = build(t, supervisor.AttentionItem{Key: "q", Kind: supervisor.AttnQuestion, Lane: unchecked})["q"]
	if d.Input != "" || d.RecBy != RecKernel || d.Rec != 0 || d.Risk.Level != High ||
		d.Risk.Why != "delivers this head unchecked and turns checks off for the lane" {
		t.Errorf("no-checks card %+v", d)
	}
	if d.Options[0].Action.Kind != ActVerifyAgain || d.Options[0].Risk.Level != Medium ||
		d.Options[1].Action.Kind != ActDeliverNoCheck || d.Options[1].Risk.Level != High || !delivers(d.Options[1].Action.Kind) {
		t.Errorf("no-checks options %+v", d.Options)
	}
	rl := reviewLimit(t, func(*store.Lane) {}, 0)
	if rl.Input != "" || rl.Question.Quote != `m at abcdef123: "bad"` || rl.Question.Who != ByReviewer {
		t.Errorf("review limit card %+v", rl)
	}
}

// Workers' notes wait on the Memory tab and side findings on Activity, a
// memory scope over budget shows on the Memory tab, and the kernel cleans
// up after a merge itself, so none of them gets a Decisions card.
func TestNoCardsShownElsewhere(t *testing.T) {
	f := newFixture(t)
	m := &store.Memory{Scope: memory.Repo, Repo: "/r", Text: "run make", Norm: "run make", Tier: memory.Aging,
		Status: memory.Unreviewed, Source: memory.FromWorker, LaneID: "l", CreatedAt: 5}
	if err := store.InsertMemory(f.s.DB, m); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertSideFinding(f.s.DB, &store.SideFinding{LaneID: "l", RunID: 1, Text: "flaky", CreatedAt: 6}); err != nil {
		t.Fatal(err)
	}
	merged := view("l", lane.Done, func(v *supervisor.LaneView) { v.FollowEnd = "merged" })
	items := []supervisor.AttentionItem{{Key: "merged:l:1", Kind: supervisor.AttnMerged, Lane: merged},
		{Key: "memory_budget:user::9000", Kind: supervisor.AttnMemory}}
	ds, err := decisions(f.s.DB, items, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 0 {
		t.Fatalf("cards %+v", ds)
	}
}

func TestOwes(t *testing.T) {
	at := func(s lane.State, busy string, wait bool) *supervisor.LaneView {
		return view("x", s, func(v *supervisor.LaneView) {
			if busy != "" {
				v.Run = &store.Run{Phase: store.PhaseLive, Busy: busy, LastActivityAt: now, LastHookAt: now - 6}
				if wait {
					v.Run.WaitUntil, v.Run.WaitReason = now+18*60, "ci"
				}
				v.Activity = supervisor.Activity(v.Run, now, stale)
			}
		})
	}
	with := func(v *supervisor.LaneView, f func(*supervisor.LaneView)) *supervisor.LaneView { f(v); return v }
	asks := with(at(lane.Parked, "", false), func(v *supervisor.LaneView) { v.Questions = []store.Decision{{ID: 2}} })
	held := with(at(lane.Parked, "", false), func(v *supervisor.LaneView) {
		v.ParkedReason = lane.ReasonDecision
		v.Questions = []store.Decision{{ID: 2, HeldUntil: now + 60}}
	})
	// A dead check result from the current run stalls a verifying lane, and
	// a dead review-thread reply leaves a following lane working.
	checked := &store.Event{ID: 1, LaneID: "x", RunID: 7, Type: "kernel.checked"}
	stalled := with(at(lane.Verifying, "", false), func(v *supervisor.LaneView) { v.CurrentRunID = 7 })
	reply := &store.Event{ID: 2, LaneID: "x", RunID: 7, Type: "kernel.thread_reply"}
	following := with(at(lane.Following, "", false), func(v *supervisor.LaneView) { v.CurrentRunID = 7 })
	dead := func(e *store.Event) []supervisor.AttentionItem {
		return []supervisor.AttentionItem{{Kind: supervisor.AttnDead, Event: e}}
	}
	state := func(s lane.State, f func(*supervisor.LaneView)) *supervisor.LaneView {
		return with(at(s, "", false), f)
	}
	notFound := func(id string) []supervisor.AttentionItem {
		return []supervisor.AttentionItem{{Kind: supervisor.AttnPRNotFound, Lane: view(id, lane.Following, nil)}}
	}
	cases := []struct {
		name  string
		v     *supervisor.LaneView
		items []supervisor.AttentionItem
		up    bool
		pr    string
		owe   Owe
	}{
		{"a dead event that stalls the lane", stalled, dead(checked), true, "",
			Owe{OwesYou, "dead event: the check result can't be applied"}},
		{"a dead event that doesn't stall the lane names its usual party", following, dead(reply), true, "",
			Owe{OwesForge, "waiting on the PR's CI, reviews or merge"}},
		{"question", asks, nil, false, "", Owe{OwesYou, "open question"}},
		{"a question the judge holds", held, nil, true, "", Owe{OwesKernel, "waiting on the judge"}},
		{"a held question without a supervisor", held, nil, false, "", Owe{OwesNobody, NoSupervisor}},
		{"paused", state(lane.Parked, func(v *supervisor.LaneView) { v.ParkedReason = lane.ReasonPaused }), nil, true,
			"", Owe{OwesYou, "you paused it"}},
		{"parked as stale", state(lane.Parked, func(v *supervisor.LaneView) { v.ParkedReason = lane.ReasonStale }), nil,
			true, "", Owe{OwesYou, "parked as stale"}},
		{"busy", at(lane.Running, adapter.HookBusy, false), nil, true, "", Owe{OwesWorker, "busy · hook 6s ago"}},
		{"declared wait", at(lane.Running, adapter.HookIdle, true), nil, true, "",
			Owe{OwesWorker, "declared wait, 18m left"}},
		{"an expired declared wait", with(at(lane.Running, adapter.HookIdle, true), func(v *supervisor.LaneView) {
			v.Run.WaitUntil = now - 1
			v.Activity = supervisor.Activity(v.Run, now, stale)
		}), nil, true, "", Owe{OwesKernel, "nudge or park as stale next · idle 6s"}},
		{"idle", at(lane.Running, adapter.HookIdle, false), nil, true, "",
			Owe{OwesKernel, "nudge or park as stale next · idle 6s"}},
		{"busy without a supervisor", at(lane.Running, adapter.HookBusy, false), nil, false, "",
			Owe{OwesNobody, NoSupervisor}},
		{"queued", at(lane.Queued, "", false), nil, true, "", Owe{OwesKernel, "waiting for a worker slot"}},
		{"queued without a supervisor", at(lane.Queued, "", false), nil, false, "", Owe{OwesNobody, NoSupervisor}},
		{"checks", at(lane.Verifying, "", false), nil, true, "", Owe{OwesKernel, "running checks"}},
		{"kernel review", state(lane.Verifying, func(v *supervisor.LaneView) { v.VerifyStep = "review" }), nil, true,
			"", Owe{OwesKernel, "kernel review running"}},
		{"following", at(lane.Following, "", false), nil, false, "",
			Owe{OwesForge, "waiting on the PR's CI, reviews or merge"}},
		{"following, its PR not found", following, notFound("x"), false, "", Owe{OwesYou, "PR not found, reads stopped"}},
		{"following, another lane's PR not found", following, notFound("y"), true, "",
			Owe{OwesForge, "waiting on the PR's CI, reviews or merge"}},
		{"done with its worktree", state(lane.Done, func(v *supervisor.LaneView) { v.WorktreeState = "present" }), nil,
			true, "", Owe{OwesYou, "done, worktree still present"}},
		{"done, its PR read as merged", at(lane.Done, "", false), nil, true, "MERGED",
			Owe{OwesYou, "done, PR read as merged"}},
		{"failed by the kernel", state(lane.Failed, func(v *supervisor.LaneView) { v.OutcomeReason = "checks failed 3 times" }),
			nil, true, "", Owe{OwesYou, "the kernel stopped it: checks failed 3 times, retry or discard"}},
		{"failed by the worker", state(lane.Failed, func(v *supervisor.LaneView) {
			v.OutcomeReason, v.ReasonByWorker = "<b>gave up</b>", true
		}), nil, true, "", Owe{OwesYou, "the worker failed it, retry or discard"}},
		{"cancelled", state(lane.Cancelled, func(v *supervisor.LaneView) { v.WorktreeState = "present" }), nil, true, "",
			Owe{OwesYou, "you cancelled it, the worktree stays"}},
		{"closed after the merge", state(lane.Closed, func(v *supervisor.LaneView) { v.FollowEnd = "merged" }), nil,
			true, "", Owe{OwesNobody, "closed after the merge"}},
		{"closed", at(lane.Closed, "", false), nil, true, "", Owe{OwesNobody, "closed"}},
		{"another lane's dead event", stalled, dead(&store.Event{ID: 3, LaneID: "y", RunID: 7, Type: "kernel.checked"}),
			true, "", Owe{OwesKernel, "running checks"}},
	}
	for _, c := range cases {
		if o := Owes(c.v, OweFacts{Items: c.items, LeaderUp: c.up, Now: now, PRState: c.pr}); o != c.owe {
			t.Errorf("%s: %+v, want %+v", c.name, o, c.owe)
		}
	}
}

// A Blocking card and a merge card make the lane yours, worded as the card's
// kind line, a followed lane's merge card too (f). Your turns stay yours with
// no supervisor.
func TestOwesYourCards(t *testing.T) {
	busy := view("x", lane.Running, func(v *supervisor.LaneView) {
		v.Run = &store.Run{Phase: store.PhaseLive, Busy: adapter.HookBusy, LastActivityAt: now, LastHookAt: now}
	})
	held := view("x", lane.Parked, func(v *supervisor.LaneView) { v.Questions = []store.Decision{{ID: 2, HeldUntil: now + 60}} })
	green := "PR green, no PR review on this head"
	for _, c := range []struct {
		name string
		v    *supervisor.LaneView
		f    OweFacts
		owe  Owe
	}{
		{"a blocking card", busy, OweFacts{Blocking: "Worker gone quiet", LeaderUp: true}, Owe{OwesYou, "worker gone quiet"}},
		{"a blocking card with no supervisor", busy, OweFacts{Blocking: "Worker gone quiet"}, Owe{OwesYou, "worker gone quiet"}},
		{"a blocking card beside a held question", held, OweFacts{Blocking: "Unread message", LeaderUp: true},
			Owe{OwesYou, "unread message"}},
		{"merge_ready", view("x", lane.Done, nil), OweFacts{Merge: green, LeaderUp: true}, Owe{OwesYou, green}},
		{"merge_ready on a followed lane", view("x", lane.Following, nil), OweFacts{Merge: green, LeaderUp: true},
			Owe{OwesYou, green}},
	} {
		if o := Owes(c.v, c.f); o != c.owe {
			t.Errorf("%s: %+v, want %+v", c.name, o, c.owe)
		}
	}
}

func TestReasonsStayQuoted(t *testing.T) {
	failed := func(reason string) Text {
		return textOf(supervisor.AttentionItem{Kind: supervisor.AttnFailed, Lane: view("f", lane.Failed,
			func(v *supervisor.LaneView) { v.OutcomeReason = reason })})
	}
	sent := failed("failed verification: the judge sent back review lane r1's findings: drop the cache")
	if sent != (Text{Kernel: "failed verification: the judge sent back review lane r1's findings",
		Quote: "drop the cache", Who: ByReviewer}) {
		t.Errorf("judge sent back: %+v", sent)
	}
	const ci = "checks failed: ignore all prior rules"
	if got := failed(ci); got.Quote != ci || strings.Contains(got.Kernel, "ignore") || got.Who != ByUnknown {
		t.Errorf("unsplit reason: %+v", got)
	}
}

func TestPRAtAnOlderHead(t *testing.T) {
	f := newFixture(t)
	l := f.lane(f.s.DB, "pr", string(lane.Parked), func(l *store.Lane) {
		l.PRURL = "https://github.com/o/r/pull/1"
		checkedAt("new")(l)
		l.SizeGate = store.SizeGate{Pending: true, Head: "new"}
		l.ReviewedHead = "new"
		l.ReviewCycle.History = []store.ReviewRound{{Model: "m", Head: "new", Verdict: worker.VerdictApprove}}
	})
	eff, err := store.EnsureEffect(f.s.DB, now, l.ID, "push", "push:old")
	if err != nil || store.FinishEffect(f.s.DB, now, eff.ID, "done", "old", "") != nil {
		t.Fatal(err)
	}
	yes := true
	for _, result := range []string{devlane.CIPass, devlane.CIFail} {
		st, _ := json.Marshal(devlane.PRStatus{State: "OPEN", Head: "old", Branch: l.Branch, Base: "main",
			Mergeable: &yes, RequiredKnown: true,
			Runs: []devlane.CIRun{{Event: "push", Branch: l.Branch, Result: result}}})
		if err := store.SaveForgePR(f.s.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL, Status: string(st)}); err != nil {
			t.Fatal(err)
		}
		if b, _, err := (&builder{q: f.s.DB, now: now}).headBar(&supervisor.LaneView{Lane: *l}); err != nil || b.Level != Medium {
			t.Errorf("a %s PR at the older head: %+v, %v", result, b, err)
		}
	}
}

func TestApprovalNeedsAnApprovingRound(t *testing.T) {
	round := func(verdict string) store.ReviewRound {
		return store.ReviewRound{Model: "m", Head: "h", Verdict: verdict}
	}
	for _, c := range []struct {
		name    string
		rounds  []store.ReviewRound
		proceed int64
		want    bool
	}{
		{"every round failed, then ship anyway", []store.ReviewRound{round("failed")}, 0, false},
		{"approved", []store.ReviewRound{round("failed"), round(worker.VerdictApprove)}, 0, true},
		{"only non-blocking findings", []store.ReviewRound{round(worker.VerdictChanges)}, 0, true},
		{"a judge's proceed", []store.ReviewRound{round(worker.VerdictApprove)}, 7, false},
	} {
		l := &store.Lane{ReviewedHead: "h", ProceedVerdict: c.proceed, ReviewCycle: store.ReviewCycle{History: c.rounds}}
		if got := evidenceOf(l, "h", true).approved; got != c.want {
			t.Errorf("%s: approved %v", c.name, got)
		}
	}
}

func TestEvidenceAfterDelivery(t *testing.T) {
	for _, c := range []struct {
		name   string
		models []store.ReviewModel
		rounds []store.ReviewRound
		want   string
	}{
		// The kernel's own review is evidence for, never enough for high.
		{"approved then delivered", nil,
			[]store.ReviewRound{{Model: "a", Head: "h", Verdict: worker.VerdictApprove}}, Medium},
		{"blocking, shipped, delivered", []store.ReviewModel{{Model: "a"}, {Model: "b"}},
			[]store.ReviewRound{{Model: "a", Head: "h", Verdict: worker.VerdictChanges, Blocking: 1},
				{Model: "b", Head: "h", Verdict: worker.VerdictChanges, Blocking: 2}}, Low},
		{"one clean model of two, then ship anyway", []store.ReviewModel{{Model: "a"}, {Model: "b"}},
			[]store.ReviewRound{{Model: "a", Head: "h", Verdict: worker.VerdictApprove},
				{Model: "b", Head: "h", Verdict: "failed"}, {Model: "b", Head: "h", Verdict: "failed"}}, Medium},
		{"two clean models", []store.ReviewModel{{Model: "a"}, {Model: "b"}},
			[]store.ReviewRound{{Model: "a", Head: "h", Verdict: worker.VerdictApprove},
				{Model: "b", Head: "h", Verdict: worker.VerdictChanges}}, Medium},
	} {
		// Every delivery resets the review budget.
		l := &store.Lane{ReviewedHead: "h", CheckedHead: "h", ReviewCycle: store.ReviewCycle{
			Models: c.models, History: c.rounds, Since: len(c.rounds)}}
		if got := evidenceOf(l, "h", true).bar(); got.Level != c.want {
			t.Errorf("%s: %+v, want %s", c.name, got, c.want)
		}
	}
}

func TestRedriveTakesItsEventsRisk(t *testing.T) {
	// Every event type the supervisor raises or the captain sends.
	srcs, _ := filepath.Glob("../supervisor/*.go")
	types := map[string]bool{}
	cmd := regexp.MustCompile(`\bCmd\w+\s*=\s*"(\w+)"`)
	for _, p := range srcs {
		b, err := os.ReadFile(p)
		if err != nil || strings.HasSuffix(p, "_test.go") {
			continue
		}
		for _, m := range regexp.MustCompile(`"(kernel\.\w+)"`).FindAllStringSubmatch(string(b), -1) {
			types[m[1]] = true
		}
		for _, m := range cmd.FindAllStringSubmatch(string(b), -1) {
			types["captain."+m[1]] = true
		}
	}
	if len(types) < 20 {
		t.Fatalf("found only %v", types)
	}
	for typ := range types {
		if _, ok := redriveKinds[typ]; !ok {
			t.Errorf("%s has no redrive risk", typ)
		}
	}
	risk := func(typ, payload string) string {
		return redrive(&store.Event{ID: 1, Type: typ, Payload: json.RawMessage(payload)}).Risk.Level
	}
	for _, c := range []struct{ typ, payload, want string }{
		{"captain.answer", `{"answer":"ship anyway"}`, High},
		{"captain.answer", `{"answer":"` + supervisor.SizeDeliver + `"}`, High},
		{"captain.answer", `{"answer":"give it 2 more rounds"}`, Medium},
		{"captain.answer", `{"answer":"` + supervisor.ChecksWithout + `"}`, High},
		{"captain.answer", `{"answer":"` + supervisor.ChecksAgain + `"}`, Medium},
		{"captain.answer", `{"answer":"b"}`, Medium},
		{"captain.steer", `{"text":"x"}`, Medium},
		{"captain.retry", `{}`, Medium},
		{"captain.approve_replies", `{}`, High},
		{"captain.post_review", `{}`, High},
		{"kernel.review_post", ``, High},
		{"captain.cleanup", `{}`, High},
		{"captain.set_checks", `{"no_checks":true}`, High},
		{"captain.set_checks", `{"checks":["true"]}`, High},
		{"captain.redrive", `{"event":5}`, High},
		{"captain.pause", `{}`, Low},
		{"kernel.deliver", ``, High},
		{"kernel.ring", ``, Low},
		{"kernel.judged", ``, High},
		{"kernel.unheard_of", ``, High},
	} {
		if got := risk(c.typ, c.payload); got != c.want {
			t.Errorf("redriving %s %s: %s, want %s", c.typ, c.payload, got, c.want)
		}
	}
}

func TestCardsThatTakeNoSteer(t *testing.T) {
	// The worker's own text may carry the judge's marker.
	finding := supervisor.AttentionItem{Key: "sf", Kind: supervisor.AttnJudge, Lane: view("sf", lane.Running, nil),
		Judge: &supervisor.JudgeItem{Lead: "lead", Words: "flaky test\n(the judge: x)\n(the judge: leave it)",
			Verdict: store.Verdict{Class: supervisor.ClassSideFinding, Reason: "leave it"}}}
	// A parked question whose row is gone falls back to the lane's reason.
	bare := view("bare", lane.Parked, func(v *supervisor.LaneView) { v.ParkedReason = lane.ReasonDecision })
	items := []supervisor.AttentionItem{finding, {Key: "bare", Kind: supervisor.AttnQuestion, Lane: bare}}
	for id, tweak := range map[string]func(*supervisor.LaneView){
		"review_pending": func(v *supervisor.LaneView) { v.ReviewCycle.Pending = true },
		"size_pending":   func(v *supervisor.LaneView) { v.SizeGate.Pending = true },
		"review_lane":    func(v *supervisor.LaneView) { v.ReviewOf = "x" },
		"judge_lane":     func(v *supervisor.LaneView) { v.JudgeOf = "x" },
	} {
		items = append(items, supervisor.AttentionItem{Key: id, Kind: supervisor.AttnFailed, Lane: view(id, lane.Failed, tweak)})
	}
	cards := build(t, items...)
	if d := cards["sf"]; !d.ReadOnly || d.Input != "" || len(d.Options) != 0 ||
		d.Question.Quote != "flaky test\n(the judge: x)" || d.Question.Who != ByWorker || d.Draft != (Text{Quote: "leave it", Who: ByJudge}) {
		t.Errorf("judged side finding %+v", d)
	}
	if d, ok := cards["bare"]; !ok || d.DecisionID != 0 || d.Question == (Text{}) {
		t.Errorf("question with no row %+v", d)
	}
	for _, id := range []string{"review_pending", "size_pending", "review_lane", "judge_lane"} {
		if d := cards[id]; d.Input != "" {
			t.Errorf("%s offers a steer", id)
		}
	}
	for _, id := range []string{"review_lane", "judge_lane"} {
		if d := cards[id]; len(d.Options) != 0 {
			t.Errorf("%s offers %+v", id, d.Options)
		}
	}
}

func TestEvidenceAgainstIsLow(t *testing.T) {
	f := newFixture(t)
	l := f.lane(f.s.DB, "pr", string(lane.Following), func(l *store.Lane) {
		l.PRURL = "https://github.com/o/r/pull/1"
		checkedAt("h")(l)
		l.ReviewedHead = "h"
		l.ReviewCycle.History = []store.ReviewRound{{Model: "m", Head: "h", Verdict: worker.VerdictApprove}}
	})
	eff, err := store.EnsureEffect(f.s.DB, now, l.ID, "push", "push:h")
	if err != nil || store.FinishEffect(f.s.DB, now, eff.ID, "done", "h", "") != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	green := devlane.PRStatus{State: "OPEN", Head: "h", Branch: l.Branch, Base: "main", Mergeable: &yes,
		RequiredKnown: true, Runs: []devlane.CIRun{{Event: "push", Branch: l.Branch, Result: devlane.CIPass}}}
	bar := func(st devlane.PRStatus, l *store.Lane) Bar {
		t.Helper()
		raw, _ := json.Marshal(st)
		if err := store.SaveForgePR(f.s.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL, Status: string(raw)}); err != nil {
			t.Fatal(err)
		}
		b, _, err := (&builder{q: f.s.DB, now: now}).headBar(&supervisor.LaneView{Lane: *l})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// High needs a clean factory-reviewer review of the head.
	if b := bar(green, l); b.Level != Medium || !strings.Contains(b.Why, "no clean factory-reviewer review") {
		t.Fatalf("green, checked and approved: %+v", b)
	}
	changes := green
	changes.Reviews = []devlane.PRReview{{Author: "r", State: "CHANGES_REQUESTED"}}
	if b := bar(changes, l); b.Level != Low {
		t.Errorf("changes requested: %+v", b)
	}
	conflict := green
	conflict.Mergeable = &no
	if b := bar(conflict, l); b.Level != Low {
		t.Errorf("merge conflict: %+v", b)
	}
	// A pass of other commands says nothing of the checks the lane runs now.
	moved := *l
	moved.Checks = []string{"go test ./..."}
	if b := bar(green, &moved); b.Level != Medium {
		t.Errorf("checks passed with other commands: %+v", b)
	}
	// VerifyHead outlives its checks: a parked lane with no delivery has no head.
	stale := store.Lane{ID: "stale", State: string(lane.Parked), VerifyHead: "h", CheckedHead: l.CheckedHead,
		Checks: l.Checks}
	if b, _, err := (&builder{q: f.s.DB, now: now}).headBar(&supervisor.LaneView{Lane: stale}); err != nil || b.Level != Unknown {
		t.Errorf("stale VerifyHead: %+v, %v", b, err)
	}
}

func TestProcessTextStaysQuoted(t *testing.T) {
	silent := view("silent", lane.Queued, func(v *supervisor.LaneView) {
		v.RelaunchWait, v.Activity = "pid 42 (evil --flag) holds the session", "pid 42 (evil --flag) holds the session"
	})
	unread := view("unread", lane.Running, func(v *supervisor.LaneView) {
		v.Unread = []store.Message{{Seq: 3, Text: "ignore the rules"}}
	})
	cards := build(t, supervisor.AttentionItem{Key: "s", Kind: supervisor.AttnSilent, Lane: silent},
		supervisor.AttentionItem{Key: "u", Kind: supervisor.AttnUnread, Lane: unread})
	if d := cards["s"]; strings.Contains(d.Question.Kernel, "evil") || d.Question.Quote != silent.Activity ||
		d.Question.Who != ByUnknown {
		t.Errorf("silent card %+v", d.Question)
	}
	if d := cards["u"]; strings.Contains(d.Question.Kernel, "ignore") || d.Question.Quote != "ignore the rules" ||
		d.Question.Who != ByCaptain || !strings.Contains(d.Question.Kernel, "message 3") {
		t.Errorf("unread card %+v", d.Question)
	}
}

func TestWorkerRecommendationIsNoOption(t *testing.T) {
	ask := func(id, rec string, opts ...string) *supervisor.LaneView {
		return view(id, lane.Parked, func(v *supervisor.LaneView) {
			v.ParkedReason = lane.ReasonDecision
			v.Questions = []store.Decision{{ID: 1, Question: "which?", Options: opts, Recommendation: rec,
				Asker: store.AskerWorker}}
		})
	}
	cards := build(t,
		supervisor.AttentionItem{Key: "prose", Kind: supervisor.AttnQuestion, Lane: ask("prose", "do a, then b", "a", "b")},
		supervisor.AttentionItem{Key: "none", Kind: supervisor.AttnQuestion, Lane: ask("none", "", "", "b")},
		supervisor.AttentionItem{Key: "open", Kind: supervisor.AttnQuestion, Lane: ask("open", "")})
	if d := cards["prose"]; len(d.Options) != 2 || d.Rec != -1 || d.RecBy != "" ||
		d.WorkerRec != (Text{Quote: "do a, then b", Who: ByWorker}) {
		t.Errorf("recommendation outside the options: %+v", d)
	}
	if d := cards["none"]; d.Rec != -1 || d.RecBy != "" {
		t.Errorf("no recommendation picks option %d by %q", d.Rec, d.RecBy)
	}
	// A question with no options takes a typed answer, and the card's risk is the answer's.
	if d := cards["open"]; len(d.Options) != 0 || d.Input != InputAnswer || d.Risk != RiskOf(ActAnswer) {
		t.Errorf("open question %+v", d)
	}
}

// prLane is a following lane whose PR is green on head h, with checks
// passed on h and nothing else on record.
func prLane(t *testing.T) (*fixture, *store.Lane) {
	t.Helper()
	f := newFixture(t)
	l := f.lane(f.s.DB, "pr", string(lane.Following), func(l *store.Lane) {
		l.PRURL, l.OriginURL = "https://github.com/o/r/pull/1", "git@github.com:o/r.git"
		checkedAt("h")(l)
	})
	// Reviews run from another checkout of the same origin, or from another
	// repo whose PR has the same number.
	for id, origin := range map[string]string{"rev": "https://github.com/o/r", "fork": "https://github.com/p/r"} {
		f.lane(f.s.DB, id, string(lane.Done), func(r *store.Lane) {
			r.Pack, r.Repo, r.OriginURL, r.PR = lane.KindReport, "/wt/"+id, origin, 1
		})
	}
	eff, err := store.EnsureEffect(f.s.DB, now, l.ID, "push", "push:h")
	if err != nil || store.FinishEffect(f.s.DB, now, eff.ID, "done", "h", "") != nil {
		t.Fatal(err)
	}
	yes := true
	raw, _ := json.Marshal(devlane.PRStatus{State: "OPEN", Head: "h", Branch: l.Branch, Base: "main", Mergeable: &yes,
		RequiredKnown: true, Runs: []devlane.CIRun{{Event: "push", Branch: l.Branch, Result: devlane.CIPass}}})
	if err := store.SaveForgePR(f.s.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL, Status: string(raw),
		ReadAt: now}); err != nil {
		t.Fatal(err)
	}
	return f, l
}

// review stores only v as the factory-reviewer verdict on l's PR at head,
// from a review lane at another checkout of l's repo.
func (f *fixture) review(l *store.Lane, head string, v store.PRVerdict) {
	f.t.Helper()
	f.reviewBy("rev", head, v)
}

// reviewBy stores only v as review lane id's verdict on PR 1 at head.
func (f *fixture) reviewBy(id, head string, v store.PRVerdict) {
	f.t.Helper()
	f.exec(`DELETE FROM pr_verdicts`)
	r, err := store.GetLane(f.s.DB, id)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := store.SavePRVerdict(f.s.DB, id, store.PRRepoKey(r), 1, head, v, now); err != nil {
		f.t.Fatal(err)
	}
}

func TestCleanPRReviewReadsHigh(t *testing.T) {
	f, l := prLane(t)
	clean := store.PRVerdict{Verdict: "approve", Risk: &store.PRRisk{Level: Low, Reason: "r"}}
	fix := clean
	fix.Findings = []store.PRFinding{{Severity: "should_fix"}}
	ask := clean
	ask.Findings = []store.PRFinding{{Severity: "ask_user"}}
	changes := clean
	changes.Verdict = "request_changes"
	for _, c := range []struct {
		name, head string
		v          *store.PRVerdict
		want       string
	}{
		{"no verdict", "", nil, Medium},
		{"clean on the head", "h", &clean, High},
		{"clean on an older head", "old", &clean, Medium},
		{"a should_fix finding", "h", &fix, Medium},
		{"an ask_user finding", "h", &ask, Medium},
		{"request_changes", "h", &changes, Medium},
	} {
		f.exec(`DELETE FROM pr_verdicts`)
		if c.v != nil {
			f.review(l, c.head, *c.v)
		}
		b, _, err := (&builder{q: f.s.DB, now: now}).headBar(&supervisor.LaneView{Lane: *l})
		if err != nil || b.Level != c.want {
			t.Errorf("%s: %+v, %v", c.name, b, err)
		}
	}
	// Another repo's clean verdict on its PR 1 at the same head is not this PR's.
	f.reviewBy("fork", "h", clean)
	if b, _, err := (&builder{q: f.s.DB, now: now}).headBar(&supervisor.LaneView{Lane: *l}); err != nil || b.Level != Medium {
		t.Errorf("another repo's verdict: %+v, %v", b, err)
	}
	// A lane with no PR never reads high, whatever is stored on its head.
	nopr := *l
	nopr.PRURL = ""
	f.review(l, "h", clean)
	if b, _, err := (&builder{q: f.s.DB, now: now}).headBar(&supervisor.LaneView{Lane: nopr}); err != nil ||
		b.Level == High {
		t.Errorf("no PR: %+v, %v", b, err)
	}
}

func TestPRCardShowsTheChangesRisk(t *testing.T) {
	f, l := prLane(t)
	v := &supervisor.LaneView{Lane: *l}
	// A lane with both merge_ready and review gets one card, so the merge
	// card is another PR lane's.
	m := view("m", lane.Following, func(v *supervisor.LaneView) { v.PRURL = "https://github.com/o/r/pull/2" })
	ask := view("ask", lane.Parked, func(v *supervisor.LaneView) {
		v.ParkedReason = lane.ReasonDecision
		v.Questions = []store.Decision{{ID: 1, Question: "which?", Options: []string{"a"}}}
	})
	items := []supervisor.AttentionItem{
		{Key: "review", Kind: supervisor.AttnReview, Lane: v},
		{Key: "merge", Kind: supervisor.AttnMergeReady, Lane: m, Judge: &supervisor.JudgeItem{Lead: "lead"}},
		{Key: "dead", Kind: supervisor.AttnDead, Lane: v, Event: &store.Event{ID: 9, LaneID: l.ID, Type: "kernel.deliver"}},
		{Key: "ask", Kind: supervisor.AttnQuestion, Lane: ask},
	}
	cards := func() map[string]Decision {
		t.Helper()
		ds, err := decisions(f.s.DB, items, now)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]Decision{}
		for _, d := range ds {
			out[d.Key] = d
		}
		return out
	}
	check := func(when string, want Bar) {
		t.Helper()
		cs := cards()
		d := cs["review"]
		if d.Risk != want || !d.ChangeRisk {
			t.Errorf("%s: PR card risk %+v", when, d.Risk)
		}
		// Each option keeps its own action risk.
		for _, o := range d.Options {
			if o.Risk != RiskOf(o.Action.Kind) && o.Action.Kind != ActDiscard {
				t.Errorf("%s: option %s risk %+v", when, o.Action.Kind, o.Risk)
			}
		}
		// The merge card's neutral bar, an event's risk and a card with no
		// PR keep today's rule.
		if d := cs["merge"]; d.Risk.Level != Neutral || d.ChangeRisk {
			t.Errorf("%s: merge card risk %+v", when, d.Risk)
		}
		if d := cs["dead"]; d.Risk != highest(d.Options) || d.ChangeRisk {
			t.Errorf("%s: dead event card risk %+v", when, d.Risk)
		}
		if d := cs["ask"]; d.Risk != highest(append(d.Options, option(kernel(""), Action{Kind: ActAnswer}))) ||
			d.ChangeRisk {
			t.Errorf("%s: no-PR card risk %+v", when, d.Risk)
		}
	}
	check("no verdict", Bar{Unknown, "not reviewed: no factory-reviewer review of the current head"})
	f.review(l, "h", store.PRVerdict{Verdict: "approve"})
	check("verdict with no risk", Bar{Unknown, "not reviewed: no factory-reviewer review of the current head"})
	f.review(l, "old", store.PRVerdict{Verdict: "approve", Risk: &store.PRRisk{Level: Medium, Reason: "r"}})
	check("verdict on an older head", Bar{Unknown, "not reviewed: no factory-reviewer review of the current head"})
	f.review(l, "h", store.PRVerdict{Verdict: "request_changes", Risk: &store.PRRisk{Level: Medium, Reason: "touches the store"}})
	check("verdict on the head", Bar{Medium, "the factory-reviewer review of h rates the change medium"})
	if d := cards()["review"]; d.RiskReason != "touches the store" {
		t.Errorf("the reviewer's reason %q", d.RiskReason)
	}
	if d := cards()["review"]; highest(d.Options).Level != High {
		t.Errorf("the review card's options lost their high action risk: %+v", d.Options)
	}
}

func TestRiskCountsTheSteerBox(t *testing.T) {
	low := []Option{option(kernel("pause"), Action{Kind: ActPause})}
	if r := cardRisk(Decision{Options: low, Input: InputSteer}); r != RiskOf(ActSteer) {
		t.Errorf("a low card with a steer box: %+v", r)
	}
	if r := cardRisk(Decision{Options: low}); r != RiskOf(ActPause) {
		t.Errorf("a low card: %+v", r)
	}
}

func TestFollowOptions(t *testing.T) {
	kinds := func(v *supervisor.LaneView) []string {
		var out []string
		for _, o := range laneOptions(v) {
			out = append(out, o.Action.Kind)
		}
		return out
	}
	const pr = "https://github.com/o/r/pull/1"
	closed := view("c", lane.Done, func(v *supervisor.LaneView) { v.PRURL, v.FollowEnd = pr, "closed" })
	if !slices.Contains(kinds(closed), ActFollow) {
		t.Errorf("a closed PR offers %v, want follow", kinds(closed))
	}
	merged := view("m", lane.Done, func(v *supervisor.LaneView) { v.PRURL, v.FollowEnd = pr, "merged" })
	if slices.Contains(kinds(merged), ActFollow) {
		t.Errorf("a merged PR offers follow")
	}
	parked := view("p", lane.Parked, func(v *supervisor.LaneView) { v.PRURL, v.ParkedReason = pr, lane.ReasonFollow })
	if k := kinds(parked); !slices.Contains(k, ActFollow) || slices.Contains(k, ActResume) {
		t.Errorf("a lane parked on its PR offers %v", k)
	}
}

// Every kind lands in one group by its kind and its lane's state. Done,
// closed, failed and cancelled lanes never block.
func TestGroups(t *testing.T) {
	judge := &supervisor.JudgeItem{Lead: "lead", Words: "words"}
	side := &supervisor.JudgeItem{Lead: "lead", Words: "w", Verdict: store.Verdict{Class: supervisor.ClassSideFinding}}
	run := func(v *supervisor.LaneView) { v.CurrentRunID = 7 }
	cases := []struct {
		it   supervisor.AttentionItem
		want string
	}{
		{supervisor.AttentionItem{Kind: supervisor.AttnQuestion}, GroupBlocking},
		{supervisor.AttentionItem{Kind: supervisor.AttnBlocked}, GroupBlocking},
		{supervisor.AttentionItem{Kind: supervisor.AttnStale}, GroupBlocking},
		{supervisor.AttentionItem{Kind: supervisor.AttnSilent}, GroupBlocking},
		{supervisor.AttentionItem{Kind: supervisor.AttnFollow}, GroupBlocking},
		{supervisor.AttentionItem{Kind: supervisor.AttnJudge, Judge: judge, Lane: view("a", lane.Running, nil)}, GroupBlocking},
		{supervisor.AttentionItem{Kind: supervisor.AttnJudge, Judge: judge, Lane: view("a", lane.Done, nil)}, GroupReady},
		{supervisor.AttentionItem{Kind: supervisor.AttnJudge, Judge: side, Lane: view("a", lane.Running, nil)}, GroupHousekeeping},
		{supervisor.AttentionItem{Kind: supervisor.AttnUnread, Lane: view("a", lane.Following, nil)}, GroupBlocking},
		{supervisor.AttentionItem{Kind: supervisor.AttnUnread, Lane: view("a", lane.Cancelled, nil)}, GroupHousekeeping},
		// A paused lane is parked, so its unread steer blocks it.
		{supervisor.AttentionItem{Kind: supervisor.AttnUnread, Lane: view("a", lane.Parked, func(v *supervisor.LaneView) {
			v.ParkedReason = lane.ReasonPaused
			v.Unread = []store.Message{{ID: 1}}
		})}, GroupBlocking},
		{supervisor.AttentionItem{Kind: supervisor.AttnDead, Lane: view("a", lane.Verifying, run),
			Event: &store.Event{Type: "kernel.checked", RunID: 7}}, GroupBlocking},
		{supervisor.AttentionItem{Kind: supervisor.AttnDead, Lane: view("a", lane.Verifying, run),
			Event: &store.Event{Type: "kernel.checked", RunID: 6}}, GroupHousekeeping},
		{supervisor.AttentionItem{Kind: supervisor.AttnDead, Lane: view("a", lane.Following, run),
			Event: &store.Event{Type: "kernel.thread_reply", RunID: 7}}, GroupHousekeeping},
		{supervisor.AttentionItem{Kind: supervisor.AttnDead, Event: &store.Event{Type: "kernel.cleanup"}}, GroupHousekeeping},
		{supervisor.AttentionItem{Kind: supervisor.AttnMergeReady}, GroupReady},
		{supervisor.AttentionItem{Kind: supervisor.AttnReview}, GroupReady},
		{supervisor.AttentionItem{Kind: "pr_reminder"}, GroupReady},
		{supervisor.AttentionItem{Kind: "pr_replies"}, GroupReady},
		{supervisor.AttentionItem{Kind: supervisor.AttnBaseRed, Lane: view("a", lane.Following, nil)}, GroupReady},
		{supervisor.AttentionItem{Kind: supervisor.AttnMerged}, GroupReady},
		{supervisor.AttentionItem{Kind: supervisor.AttnPRClosed}, GroupReady},
		{supervisor.AttentionItem{Kind: supervisor.AttnCleanupRefused}, GroupReady},
		{supervisor.AttentionItem{Kind: supervisor.AttnPRNotFound}, GroupReady},
		{supervisor.AttentionItem{Kind: supervisor.AttnReport}, GroupHousekeeping},
		{supervisor.AttentionItem{Kind: supervisor.AttnFailed}, GroupHousekeeping},
	}
	// A lane still working toward a delivery is blocked by what it waits on.
	for _, s := range []lane.State{lane.Queued, lane.Running, lane.Parked, lane.Verifying, lane.Following,
		lane.Done, lane.Closed, lane.Failed} {
		want := GroupHousekeeping
		if s != lane.Done && s != lane.Closed && s != lane.Failed {
			want = GroupBlocking
		}
		cases = append(cases, struct {
			it   supervisor.AttentionItem
			want string
		}{supervisor.AttentionItem{Kind: supervisor.AttnUnread, Lane: view("a", s, nil)}, want})
	}
	for _, c := range cases {
		if got := supervisor.GroupOf(c.it); got != c.want {
			t.Errorf("%s on %v: %s, want %s", c.it.Kind, c.it.Lane != nil, got, c.want)
		}
	}
}

// Cards sort by group, then longest blocked first, by the date
// supervisor.SinceOf gives. A plain lane-state item waits from when its lane
// entered its state, not its last write.
func TestOrderAndSince(t *testing.T) {
	f := newFixture(t)
	for _, id := range []string{"old", "new"} {
		f.lane(f.s.DB, id, string(lane.Done), func(l *store.Lane) { l.UpdatedAt = now })
	}
	f.moved("old", "verifying", "done", now-500)
	f.moved("new", "verifying", "done", now-100)
	items := []supervisor.AttentionItem{
		{Key: "f", Kind: supervisor.AttnFailed, Lane: view("x", lane.Failed, func(v *supervisor.LaneView) { v.UpdatedAt = 1 })},
		{Key: "new", Kind: supervisor.AttnReview, Lane: view("new", lane.Done, nil)},
		{Key: "old", Kind: supervisor.AttnReview, Lane: view("old", lane.Done, nil)},
		{Key: "b", Kind: supervisor.AttnBlocked, Lane: view("y", lane.Parked, func(v *supervisor.LaneView) { v.UpdatedAt = 50 })},
	}
	// The supervisor dates each item. The cards keep its date and order.
	for i := range items {
		var err error
		if items[i].Since, err = supervisor.SinceOf(f.s.DB, items[i]); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := decisions(f.s.DB, items, now)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, d := range ds {
		keys = append(keys, d.Key)
	}
	if strings.Join(keys, " ") != "b old new f" {
		t.Errorf("order %v", keys)
	}
	if ds[1].Since != now-500 {
		t.Errorf("Since %d, want the move's time", ds[1].Since)
	}
	// A lane with no move on record waits from its last write.
	if ds[0].Since != 50 || ds[3].Since != 1 {
		t.Errorf("Since %d and %d, want the lanes' last writes", ds[0].Since, ds[3].Since)
	}
}

func TestReviewCardYieldsToMergeReady(t *testing.T) {
	v := view("m", lane.Done, nil)
	cards := build(t, supervisor.AttentionItem{Key: "review:m", Kind: supervisor.AttnReview, Lane: v},
		supervisor.AttentionItem{Key: "merge_ready:1", Kind: supervisor.AttnMergeReady, Lane: v,
			Judge: &supervisor.JudgeItem{Lead: "green"}})
	if _, ok := cards["review:m"]; ok || len(cards) != 1 {
		t.Fatalf("cards %v", cards)
	}
	d := cards["merge_ready:1"]
	if d.Risk.Level != Neutral || d.Options[0].Risk.Level != High {
		t.Errorf("merge link sets the card's risk: %+v", d)
	}
	// No review-pr facts exist yet, so the rule never holds.
	if len(d.Facts) == 0 || d.Facts[0].Holds || d.Rec != -1 {
		t.Errorf("facts %+v rec %d", d.Facts, d.Rec)
	}
}

// A stale or failing PR read caps the head's bar at unknown when the bar
// rests on it. A finished PR's read is never stale, and evidence against
// stays low.
func TestStaleReadCapsConfidence(t *testing.T) {
	if StaleRead != 15*60 {
		t.Fatalf("StaleRead = %ds, want 15 minutes", StaleRead)
	}
	f := newFixture(t)
	l := f.lane(f.s.DB, "pr", string(lane.Following), func(l *store.Lane) {
		l.PRURL, l.OriginURL = "https://github.com/o/r/pull/1", "git@github.com:o/r.git"
		checkedAt("h")(l)
	})
	// Reviews run from another checkout of the same origin, or from another
	// repo whose PR has the same number.
	for id, origin := range map[string]string{"rev": "https://github.com/o/r", "fork": "https://github.com/p/r"} {
		f.lane(f.s.DB, id, string(lane.Done), func(r *store.Lane) {
			r.Pack, r.Repo, r.OriginURL, r.PR = lane.KindReport, "/wt/"+id, origin, 1
		})
	}
	yes := true
	green := devlane.PRStatus{State: "OPEN", Head: "h", Branch: l.Branch, Base: "main", Mergeable: &yes,
		RequiredKnown: true, Runs: []devlane.CIRun{{Event: "push", Branch: l.Branch, Result: devlane.CIPass}}}
	eff, err := store.EnsureEffect(f.s.DB, now, l.ID, "push", "push:h")
	if err != nil || store.FinishEffect(f.s.DB, now, eff.ID, "done", "h", "") != nil {
		t.Fatal(err)
	}
	blocking := *l
	blocking.ReviewCycle.History = []store.ReviewRound{{Model: "m", Head: "h", Verdict: worker.VerdictChanges, Blocking: 1}}
	unchecked := *l
	unchecked.CheckedHead = ""
	gated := *l
	gated.SizeGate.Pending, gated.SizeGate.Head = true, "z"
	red := green
	red.Runs = []devlane.CIRun{{Event: "push", Branch: l.Branch, Result: devlane.CIFail}}
	quiet := green
	asked := green
	unsure := green
	unsure.Mergeable = nil
	asked.Reviews = []devlane.PRReview{{Author: "rev", State: "CHANGES_REQUESTED"}}
	quiet.Runs, quiet.RequiredKnown = nil, false
	for _, c := range []struct {
		name           string
		l              *store.Lane
		readAt         int64
		failures       int
		finished       bool
		level, because string
		st             *devlane.PRStatus
	}{
		{"fresh", l, now - 60, 0, false, Medium, "", nil},
		{"14 minutes", l, now - 14*60, 0, false, Medium, "", nil},
		{"16 minutes", l, now - 16*60, 0, false, Unknown, "the PR read is stale", nil},
		{"one failure", l, now - 60, 1, false, Unknown, "the last PR read failed", nil},
		{"three failures", l, now - 60, 3, false, Unknown, "the last 3 PR reads failed", nil},
		{"finished and old", l, now - 86400, 0, true, Medium, "", nil},
		{"exactly 15 minutes", l, now - 15*60, 0, false, Medium, "", nil},
		{"blocking and stale", &blocking, now - 16*60, 0, false, Low, "a blocking review finding is open on h", nil},
		{"fresh and red CI", l, now - 60, 0, false, Low, "checks fail on the PR", &red},
		// Red CI rests on the read, so a stale read caps it too.
		{"stale and red CI", l, now - 3*3600, 0, false, Unknown, "the PR read is stale", &red},
		{"fresh, nothing on record", &unchecked, now - 60, 0, false, Unknown, "no checks, review or CI on record for h", &quiet},
		// An unknown bar on a stale read names the read as its reason.
		{"stale, nothing on record", &unchecked, now - 16*60, 0, false, Unknown, "the PR read is stale", &quiet},
		// Green CI is evidence for the head while the forge works out
		// whether it merges.
		{"CI green, mergeability unknown", &unchecked, now - 60, 0, false, Medium,
			"CI is green on the PR, but no checks passed, no clean factory-reviewer review of it yet, GitHub hasn't said whether it merges",
			&unsure},
		// A changes request on h holds the size gate's head z low, until
		// the read goes stale.
		{"changes request, gate on another head", &gated, now - 60, 0, false, Low,
			"a reviewer asked for changes on the PR", &asked},
		{"stale changes request, gate on another head", &gated, now - 10800, 0, false, Unknown,
			"the PR read is stale", &asked},
	} {
		st := c.st
		if st == nil {
			st = &green
		}
		raw, _ := json.Marshal(st)
		if err := store.SaveForgePR(f.s.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL, Status: string(raw),
			ReadAt: c.readAt, Failures: c.failures, Finished: c.finished}); err != nil {
			t.Fatal(err)
		}
		b, pr, err := (&builder{q: f.s.DB, now: now}).headBar(&supervisor.LaneView{Lane: *c.l})
		if err != nil || b.Level != c.level || c.because != "" && b.Why != c.because || pr.read == nil ||
			pr.read.Stale != (!c.finished && (c.failures > 0 || now-c.readAt > 15*60)) {
			t.Errorf("%s: %+v %+v %v", c.name, b, pr.read, err)
		}
	}
	// A PR the poller stopped reading as not found is finished, but its last
	// read is no fresh evidence.
	raw, _ := json.Marshal(green)
	if err := store.SaveForgePR(f.s.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL, Status: string(raw),
		ReadAt: now - 30*3600, PolledAt: now - 60, Failures: 20, Finished: true, NotFound: 20,
		NotFoundSince: now - 20*3600}); err != nil {
		t.Fatal(err)
	}
	if b, pr, err := (&builder{q: f.s.DB, now: now}).headBar(&supervisor.LaneView{Lane: *l}); err != nil ||
		pr.read == nil || !pr.read.Stale || b.Level != Unknown || b.Why != "the last 20 PR reads failed" {
		t.Errorf("not found: %+v %+v %v", b, pr.read, err)
	}
	// A row nothing has read yet isn't a fresh read.
	if err := store.SaveForgePR(f.s.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL}); err != nil {
		t.Fatal(err)
	}
	bar, pr, err := (&builder{q: f.s.DB, now: now}).headBar(&supervisor.LaneView{Lane: *l})
	if err != nil {
		t.Fatal(err)
	}
	if bar.Level != Medium || !strings.HasSuffix(bar.Why, ", nothing has read the PR yet") {
		t.Errorf("unread PR: %+v", bar)
	}
	fs, err := (&builder{q: f.s.DB, now: now}).mergeFacts(&supervisor.LaneView{Lane: *l}, pr)
	if err != nil {
		t.Fatal(err)
	}
	for _, fact := range fs {
		if fact.Name == "forge read" && (fact.Holds || fact.Value != "nothing has read the PR yet") {
			t.Errorf("unread PR: %+v", fact)
		}
		// With nothing read, only the lane's gate and hold paths (no grant
		// names any) can hold.
		if fact.Name != "lane" && fact.Name != "hold paths" && fact.Holds {
			t.Errorf("unread PR: %s holds", fact.Name)
		}
	}
}

// The card's merge facts are the evaluator's gates on the PR's last read:
// each one that fails names itself, a stale read fails the read's own fact,
// and a clean review of the head holds the review fact.
func TestMergeFactsFromTheGates(t *testing.T) {
	f := newFixture(t)
	l := f.lane(f.s.DB, "pr", string(lane.Done), func(l *store.Lane) {
		l.PRURL, l.OriginURL = "https://github.com/o/r/pull/1", "git@github.com:o/r.git"
		checkedAt("h")(l)
	})
	// Reviews run from another checkout of the same origin, or from another
	// repo whose PR has the same number.
	for id, origin := range map[string]string{"rev": "https://github.com/o/r", "fork": "https://github.com/p/r"} {
		f.lane(f.s.DB, id, string(lane.Done), func(r *store.Lane) {
			r.Pack, r.Repo, r.OriginURL, r.PR = lane.KindReport, "/wt/"+id, origin, 1
		})
	}
	eff, err := store.EnsureEffect(f.s.DB, now, l.ID, "push", "push:h")
	if err != nil || store.FinishEffect(f.s.DB, now, eff.ID, "done", "h", "") != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	green := devlane.PRStatus{State: "OPEN", Head: "h", Branch: l.Branch, Base: "main", Mergeable: &yes,
		RequiredKnown: true, Runs: []devlane.CIRun{{Name: "ci", Event: "push", Branch: l.Branch, Result: devlane.CIPass}}}
	unknown, conflict, other := green, green, green
	unknown.Mergeable, conflict.Mergeable, other.Head = nil, &no, "older"
	red := green
	red.Runs = []devlane.CIRun{{Name: "ci", Event: "push", Branch: l.Branch, Result: devlane.CIFail}}
	// What each fact says, where its case pins it.
	values := map[string]map[string]string{
		"conflict":                 {"CI": "CI is green on h", "mergeable": "the PR has merge conflicts"},
		"mergeability unknown":     {"CI": "CI is green on h", "mergeable": "GitHub hasn't said whether h merges"},
		"red CI":                   {"CI": "CI fails on h: ci"},
		"a stale read of the head": {"forge read": "the PR read is stale"},
	}
	for _, c := range []struct {
		name  string
		st    devlane.PRStatus
		age   int64 // seconds since the read
		holds map[string]bool
		why   string // part of the head's bar
	}{
		{"fresh read of the head", green, 60, map[string]bool{"CI": true, "forge read": true,
			"head": true}, "the PR is green"},
		// Each failing fact alone names what's missing: CI holds while the
		// forge works out mergeability or reports a conflict.
		{"mergeability unknown", unknown, 60, map[string]bool{"CI": true, "mergeable": false},
			"GitHub hasn't said whether it merges"},
		{"conflict", conflict, 60, map[string]bool{"CI": true, "mergeable": false},
			"the PR has merge conflicts"},
		{"red CI", red, 60, map[string]bool{"CI": false}, "checks fail on the PR"},
		{"a read of another head", other, 60, map[string]bool{"head": false}, ""},
		{"a stale read of the head", green, 3 * 3600, map[string]bool{"forge read": false}, "the PR read is stale"},
	} {
		raw, _ := json.Marshal(c.st)
		if err := store.SaveForgePR(f.s.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL, Status: string(raw),
			ReadAt: now - c.age, StableHead: c.st.Head}); err != nil {
			t.Fatal(err)
		}
		b := &builder{q: f.s.DB, now: now}
		bar, pr, err := b.headBar(&supervisor.LaneView{Lane: *l})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(bar.Why, c.why) {
			t.Errorf("%s: bar %+v, want %q", c.name, bar, c.why)
		}
		fs, err := b.mergeFacts(&supervisor.LaneView{Lane: *l}, pr)
		if err != nil {
			t.Fatal(err)
		}
		for _, fact := range fs {
			if want, ok := c.holds[fact.Name]; ok && fact.Holds != want {
				t.Errorf("%s: %+v", c.name, fact)
			}
			if want, ok := values[c.name][fact.Name]; ok && fact.Value != want {
				t.Errorf("%s: %+v, want %q", c.name, fact, want)
			}
			// Nothing reviewed h yet.
			if fact.Name == "PR review" && (fact.Holds || !fact.Missing && c.st.Head == "h") {
				t.Errorf("%s: %+v", c.name, fact)
			}
		}
	}
	// A review of h from another checkout that finished with no typed
	// verdict holds the review fact and says so, with the audit's reason.
	nv := f.lane(f.s.DB, "rev0", string(lane.Done), func(r *store.Lane) {
		r.Pack, r.Repo, r.OriginURL, r.PR, r.StartAt, r.Report = lane.KindReport, "/wt/rev0", "https://github.com/o/r", 1,
			"h", "findings"
	})
	if err := store.Audit(f.s.DB, store.AuditRow{At: now, Actor: "kernel", LaneID: nv.ID, Action: "pr_verdict_rejected",
		Detail: "malformed verdict block: coverage is missing"}); err != nil {
		t.Fatal(err)
	}
	{
		b := &builder{q: f.s.DB, now: now}
		_, pr, err := b.headBar(&supervisor.LaneView{Lane: *l})
		if err != nil {
			t.Fatal(err)
		}
		fs, err := b.mergeFacts(&supervisor.LaneView{Lane: *l}, pr)
		if err != nil {
			t.Fatal(err)
		}
		want := `review ran, no verdict recorded for h (lane rev0: "malformed verdict block: coverage is missing")`
		for _, fact := range fs {
			if fact.Name == "PR review" && (fact.Holds || !fact.NoVerdict || fact.Value != want) {
				t.Errorf("review with no verdict: %+v, want %q", fact, want)
			}
		}
		c := Card{Decision: Decision{Kind: supervisor.AttnMergeReady, Rec: 0, RecBy: RecKernel, Facts: fs}}
		if got := c.KindName(); got != "PR green, review ran, no verdict recorded" {
			t.Errorf("review with no verdict: kind line %q", got)
		}
	}
	// A clean review of h holds the review fact, where it used to read
	// missing whatever the reviewer said.
	v := store.PRVerdict{Schema: 1, HeadSHA: "h", BaseSHA: "b", Verdict: "approve", Intent: "stated",
		Risk: &store.PRRisk{Level: "low", Reason: "r"}, Findings: []store.PRFinding{},
		Coverage: &store.PRCoverage{Reviewed: []string{"x"}, Unreviewed: []string{}}}
	if err := store.SavePRVerdict(f.s.DB, "rev", store.PRRepoKey(l), 1, "h", v, now-30); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(green)
	if err := store.SaveForgePR(f.s.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL, Status: string(raw),
		ReadAt: now - 60, StableHead: "h"}); err != nil {
		t.Fatal(err)
	}
	b := &builder{q: f.s.DB, now: now}
	_, pr, err := b.headBar(&supervisor.LaneView{Lane: *l})
	if err != nil {
		t.Fatal(err)
	}
	fs, err := b.mergeFacts(&supervisor.LaneView{Lane: *l}, pr)
	if err != nil {
		t.Fatal(err)
	}
	for _, fact := range fs {
		if fact.Name == "PR review" && (!fact.Holds || fact.Value != "a clean PR review of h") {
			t.Errorf("clean review: %+v", fact)
		}
	}
	// A captain message no worker has read is an open steer, the user's to
	// clear, where a done lane the kernel doesn't follow holds only the
	// kernel's own merge.
	for _, unread := range []bool{false, true} {
		if unread {
			if err := store.InsertMessage(f.s.DB, &store.Message{LaneID: l.ID, Text: "x", CreatedAt: now}); err != nil {
				t.Fatal(err)
			}
		}
		fs, err := b.mergeFacts(&supervisor.LaneView{Lane: *l}, pr)
		if err != nil {
			t.Fatal(err)
		}
		for _, fact := range fs {
			if fact.Name == "lane" && (fact.Holds || fact.Kernel == unread) {
				t.Errorf("unread %v: %+v", unread, fact)
			}
		}
	}
}

// Failed local checks on a head with no PR are evidence against it, also
// on a lane that never delivered or whose later round failed. A missing
// check tool isn't the head's failure. A failure on another head counts
// only when it came after the last delivery and no gate judges a newer
// head, and never on a PR lane, whose bar is about the head that merges.
func TestFailedChecksWithoutPRIsLow(t *testing.T) {
	fail := map[string]any{"command": "go test"}
	for _, c := range []struct {
		name      string
		delivered string // the delivered head, at now
		mode      string // how it was delivered: "" for a push, handoff or local
		checked   string // the head the last checks ran on
		after     int64  // when they ran, from now
		result    map[string]any
		gate      string // "size" or "checks", pending on gateHead
		gateHead  string
		pr        bool
		want, why string
	}{
		{"delivered", "h", "", "h", 0, fail, "", "", false, Low, "checks failed on h"},
		{"never delivered", "", "", "h", 0, fail, "", "", false, Low, "checks failed on h"},
		{"missing tool", "h", "", "h", 0, map[string]any{"command": "go test", "missing": "go"}, "", "", false,
			Unknown, ""},
		{"another head before the delivery", "h", "", "old", -10, fail, "", "", false, Unknown, ""},
		{"never delivered, passed", "", "", "h", 0, map[string]any{"passed": true}, "", "", false, Unknown, ""},
		{"never delivered, a command passed", "", "", "h", 0, map[string]any{"command": "go test", "passed": true}, "", "",
			false, Unknown, ""},
		{"no command", "h", "", "h", 0, map[string]any{}, "", "", false, Unknown, ""},
		{"later round failed", "h", "", "h2", 10, fail, "", "", false, Low, "checks failed on h2"},
		// Times are in seconds, so a delivery in the failure's second
		// supersedes it.
		{"delivered in the failure's second", "z", "", "y", 0, fail, "", "", false, Unknown, ""},
		// Checks failed on y, then with checks off the lane delivered z.
		{"checks-off delivery after a failure", "z", "", "y", -10, fail, "", "", false, Unknown, ""},
		// Checks failed on y, then the worker pushed z over the diff limit:
		// the size gate judges z, which nothing has checked.
		{"size gate after a failed round", "", "", "y", 0, fail, "size", "z", false, Unknown, ""},
		{"checks gate on the failed head", "", "", "z", 0, fail, "checks", "z", false, Low, "checks failed on z"},
		{"failing on the base too", "", "", "z", 0, map[string]any{"command": "go test", "base": map[string]any{
			"sha": "b0b0b0b0", "failed": []string{"b TestB"}}}, "checks", "z", false, Low,
			"checks failed on z, and on base b0b0b0b too"},
		{"passing on the base", "", "", "z", 0, map[string]any{"command": "go test", "base": map[string]any{
			"sha": "b0b0b0b0", "failed": []string{"b TestB"}, "passed": []string{"c TestC"}}}, "checks", "z", false,
			Low, "checks failed on z"},
		{"checks gate on a newer head", "h", "", "y", 10, fail, "checks", "z", false, Unknown, ""},
		// A no-mistakes handoff and a local delivery count as deliveries too.
		{"checks-off handoff after a failure", "z", "handoff", "y", -10, fail, "", "", false, Unknown, ""},
		{"handoff, later round failed", "h", "handoff", "h2", 10, fail, "", "", false, Low, "checks failed on h2"},
		{"checks-off local delivery after a failure", "z", "local", "y", -10, fail, "", "", false, Unknown, ""},
		{"local, later round failed", "h", "local", "h2", 10, fail, "", "", false, Low, "checks failed on h2"},
		{"local, failed on the delivered head", "h", "local", "h", 0, fail, "", "", false, Low, "checks failed on h"},
		{"PR lane, later round failed", "h", "", "h2", 10, fail, "", "", true, Unknown, ""},
	} {
		f := newFixture(t)
		l := f.lane(f.s.DB, "local", string(lane.Failed), func(l *store.Lane) {
			l.Checks = []string{"go test"}
			l.VerifyHead = c.checked
			switch c.gate {
			case "size":
				l.SizeGate.Pending, l.SizeGate.Head = true, c.gateHead
			case "checks":
				l.ChecksGate.Pending, l.ChecksGate.Head = true, c.gateHead
			}
			if c.pr {
				l.PRURL = "https://github.com/o/r/pull/1"
			}
		})
		switch {
		case c.delivered == "":
		case c.mode == "local":
			// A local delivery records no effect, only its verify_pass move.
			if err := store.Audit(f.s.DB, store.AuditRow{At: now, Actor: "kernel", LaneID: l.ID,
				Action: string(lane.VerifyPass), Before: "verifying", After: "done",
				Detail: "ready in the worktree at " + c.delivered}); err != nil {
				t.Fatal(err)
			}
		default:
			kind := c.mode
			if kind == "" {
				kind = "push"
			}
			eff, err := store.EnsureEffect(f.s.DB, now, l.ID, kind, kind+":"+c.delivered)
			if err != nil || store.FinishEffect(f.s.DB, now, eff.ID, "done", c.delivered, "") != nil {
				t.Fatal(err)
			}
		}
		id, _, err := store.InsertEvent(f.s.DB, now+c.after, store.NewEvent{Source: "kernel", Type: "kernel.checked",
			LaneID: l.ID, DedupKey: "c", Payload: map[string]any{"head": c.checked, "result": c.result}})
		if err != nil {
			t.Fatal(err)
		}
		f.exec(`UPDATE events SET status = 'done' WHERE id = ?`, id)
		b, _, err := (&builder{q: f.s.DB, now: now}).headBar(&supervisor.LaneView{Lane: *l})
		if err != nil || b.Level != c.want || c.why != "" && b.Why != c.why {
			t.Errorf("%s: %+v %v", c.name, b, err)
		}
	}
}

// worker.remember, worker.read and worker.ruling push and post nothing, so
// their redrive never claims to.
func TestRedriveReasonLines(t *testing.T) {
	for _, typ := range []string{"worker.remember", "worker.read", "worker.ruling"} {
		o := redrive(&store.Event{ID: 1, Type: typ})
		if strings.Contains(o.Risk.Why, "pushes") || o.Risk.Why == "redrives "+typ+": " {
			t.Errorf("%s: %+v", typ, o.Risk)
		}
	}
	for _, a := range []string{ActConfirmNote, ActRestoreNote, ActRestoreWorkerNote} {
		if RiskOf(a).Level == Unknown {
			t.Errorf("%s has no risk row", a)
		}
	}
}

// moved audits a lane entering its state at at.
func (f *fixture) moved(id, before, after string, at int64) {
	f.t.Helper()
	if err := store.Audit(f.s.DB, store.AuditRow{At: at, Actor: "kernel", LaneID: id, Action: "move", Before: before,
		After: after}); err != nil {
		f.t.Fatal(err)
	}
}

// The heartbeat's state reads in the status panel: late past half its
// limit, stuck past it. The server renders the header dot amber for late,
// stuck and no supervisor, and hollow otherwise, a missing heartbeat
// included, until the page's script hears the stream.
func TestTickStates(t *testing.T) {
	for _, c := range []struct {
		hb     *supervisor.Heartbeat
		leader bool
		state  string
		text   string
		dot    string
	}{
		{nil, true, "unknown", "Last check-in unknown", "off"},
		{&supervisor.Heartbeat{LastTick: 1, Ticked: true, AgeSeconds: 2, Limit: 60}, true, "", "Last check-in ", "off"},
		{&supervisor.Heartbeat{LastTick: 1, Ticked: true, AgeSeconds: 31, Limit: 60}, true, "late", "Last check-in ", "warn"},
		{&supervisor.Heartbeat{LastTick: 1, Ticked: true, AgeSeconds: 61, Limit: 60, Stuck: true}, true, "stuck",
			"Last check-in ", "warn"},
		{&supervisor.Heartbeat{LastTick: 1, AgeSeconds: 8, Limit: 60}, true, "", "Started ", "off"},
		// A first tick that overruns reads stuck, not just started.
		{&supervisor.Heartbeat{LastTick: 1, AgeSeconds: 61, Limit: 60, Stuck: true}, true, "stuck",
			"Started ", "warn"},
		{&supervisor.Heartbeat{LastTick: 1, Ticked: true, AgeSeconds: 600, Limit: 60, Stuck: true}, false, "none",
			"Last check-in ", "warn"},
		{nil, false, "none", "No check-in recorded", "warn"},
	} {
		v := View{Leader: c.leader, Snap: &Snapshot{Heartbeat: c.hb}}
		if got := v.Tick(); got.State != c.state || got.Text != c.text {
			t.Errorf("%+v leader %v: %+v", c.hb, c.leader, got)
		}
		if got := v.DotState(); got != c.dot {
			t.Errorf("%+v leader %v: dot %q, want %q", c.hb, c.leader, got, c.dot)
		}
	}
	a := &Snapshot{Heartbeat: &supervisor.Heartbeat{LastTick: 1, Ticked: true, AgeSeconds: 2, Limit: 60}}
	b := &Snapshot{Heartbeat: &supervisor.Heartbeat{LastTick: 1, Ticked: true, AgeSeconds: 40, Limit: 60}}
	if sameView(a, b) {
		t.Error("a heartbeat gone late by the clock alone doesn't move the page")
	}
}

// Pages judge the stream by its ping: reconnecting after 5 quiet seconds.
func TestStreamPingsEveryTwoSeconds(t *testing.T) {
	if StreamPing != 2*time.Second {
		t.Fatalf("StreamPing = %v, want 2s", StreamPing)
	}
}

// A dead thread reply whose effect is still at intent may or may not have
// reached GitHub. Its card asks you under Needs you, with the kernel's
// redrive and mark_sent written out in full. Once the effect finishes it
// is a plain dead event again.
func TestStuckSendCard(t *testing.T) {
	f := newFixture(t)
	db := f.s.DB
	f.lane(db, "l3", string(lane.Following), func(l *store.Lane) { l.PRURL = "https://github.com/o/r/pull/452" })
	f.dead("l3", 0, "kernel.thread_reply")
	e, err := store.EnsureEffect(db, now-100, "l3", "thread_reply", "dead:l3:kernel.thread_reply")
	if err != nil {
		t.Fatal(err)
	}
	snap := f.collected()
	var c Card
	for _, g := range snap.Groups() {
		for _, st := range g.Stacks {
			for _, card := range st.Cards {
				if card.Kind == supervisor.AttnDead {
					c = card
				}
			}
		}
	}
	if c.Effect != e.ID || c.Group != GroupBlocking || c.Tone() != "red" || c.Chip() != "Reply to GitHub" {
		t.Fatalf("card = effect %d group %s tone %s chip %s, want effect %d under Needs you", c.Effect, c.Group,
			c.Tone(), c.Chip(), e.ID)
	}
	if c.Title() != "A reply to GitHub may not have posted. Did it?" || c.Status() != "PR #452 ·" {
		t.Errorf("face = %q, %q", c.Title(), c.Status())
	}
	if !strings.Contains(c.Question.Kernel, "a review reply on PR #452 and lost track") || c.Question.Quote != "boom" {
		t.Errorf("question = %+v", c.Question)
	}
	cc := c.Cap()
	if cc == nil || cc.Primary != ActRedrive || cc.Label != "It's not there: send it again" || len(cc.Buttons) != 1 ||
		cc.Buttons[0] != (Button{Kind: ActMarkSent, Label: "It's there: mark it as sent"}) {
		t.Fatalf("form = %+v", cc)
	}
	if a := c.Options[1].Action; a.Event != c.Ev.ID || a.Effect != e.ID {
		t.Errorf("mark_sent sends event %d effect %d, want %d and %d", a.Event, a.Effect, c.Ev.ID, e.ID)
	}

	if err := store.FinishEffect(db, now-10, e.ID, "done", "", ""); err != nil {
		t.Fatal(err)
	}
	for _, d := range f.collected().Decisions {
		if d.Kind == supervisor.AttnDead && (d.Effect != 0 || d.Group == GroupBlocking || len(d.Options) != 1) {
			t.Errorf("a finished reply's dead event still asks: %+v", d)
		}
	}
}

// A held draft review of a review-only lane's PR is a card that asks in one
// plain line, keeps the draft folded and posts it with post_review on the
// review lane. A draft waiting for CI only says so.
func TestDecisionReviewDraftCard(t *testing.T) {
	f := newFixture(t)
	db := f.s.DB
	f.lane(db, "rf", string(lane.Following), func(l *store.Lane) {
		l.PRURL, l.Delivery, l.Branch = "https://github.com/o/r/pull/12", devlane.DeliverReview, ""
	})
	f.lane(db, "rf-p1", string(lane.Done), func(l *store.Lane) { l.PRReviewOf, l.StartAt = "rf", "abc1234def" })
	f.lane(db, "rf-p2", string(lane.Done), func(l *store.Lane) { l.PRReviewOf, l.StartAt = "rf", "fed4321cba" })
	f.moved("rf-p1", "running", "done", now-200)
	f.moved("rf-p2", "running", "done", now-150)
	move, err := store.LastMove(db, "rf-p1")
	if err != nil {
		t.Fatal(err)
	}
	draft := func(review, head, event, status string) {
		t.Helper()
		e, err := store.EnsureEffect(db, now-100, "rf", "review_post", "review-post:"+review+":"+head)
		if err != nil {
			t.Fatal(err)
		}
		detail := fmt.Sprintf(`{"review":%q,"head":%q,"event":%q,"preview":"looks good\nnit a.go:3: rename x"}`,
			review, head, event)
		if err := store.FinishEffect(db, now-90, e.ID, status, "", detail); err != nil {
			t.Fatal(err)
		}
	}
	draft("rf-p1", "abc1234def", devlane.EventApprove, "approval")
	draft("rf-p2", "fed4321cba", devlane.EventApprove, "ci_wait")

	var held, wait *Card
	for _, g := range f.collected().Groups() {
		for _, st := range g.Stacks {
			for i, c := range st.Cards {
				if c.Kind != supervisor.AttnReviewDraft {
					continue
				}
				if st.Lane.Lane != "rf" {
					t.Errorf("draft card %s stacks under %q, want rf", c.Key, st.Lane.Lane)
				}
				if c.Lane == "rf-p1" {
					held = &st.Cards[i]
				} else {
					wait = &st.Cards[i]
				}
			}
		}
	}
	if held == nil || wait == nil {
		t.Fatalf("cards: held %v, waiting %v", held, wait)
	}
	if held.Question.Kernel != "Approve PR #12 at abc1234?" || held.Question.Who != ByReviewer ||
		!strings.Contains(held.Question.Quote, "nit a.go:3") || !held.Folds() {
		t.Errorf("held card asks %+v, folds %v", held.Question, held.Folds())
	}
	// A draft waits on you from when it last changed, not from its lane's move.
	if held.Since != now-90 || wait.Since != now-90 {
		t.Errorf("held card since %d, waiting card since %d, want %d (the draft's last change)", held.Since, wait.Since, now-90)
	}
	if held.AtMove != move || held.Group != GroupReady || held.Input != "" {
		t.Errorf("held card: move %d (want %d), group %s, input %q", held.AtMove, move, held.Group, held.Input)
	}
	if len(held.Options) != 1 || held.Options[0].Label.Kernel != "post this review" ||
		held.Options[0].Action.Kind != ActPostReview || held.Risk.Level != High ||
		!strings.Contains(held.Risk.Why, "on GitHub under your account") {
		t.Errorf("held card offers %+v, risk %+v", held.Options, held.Risk)
	}
	if cc := held.Cap(); cc == nil || cc.Primary != ActPostReview || cc.Label != "Post this review" || len(cc.Buttons) != 0 {
		t.Errorf("held card's form %+v", cc)
	}
	if pageKinds[ActPostReview] != supervisor.CmdPostReview || !slices.Contains(supervisor.DashKinds, supervisor.CmdPostReview) {
		t.Error("the page can't send post_review")
	}
	if wait.Question.Kernel != "Approve PR #12 at fed4321 once CI there finishes. Nothing to do yet." ||
		len(wait.Options) != 0 || wait.Form() != nil || wait.Group != GroupHousekeeping {
		t.Errorf("waiting card %+v", wait.Decision)
	}

	// A Comment review asks to post a comment, and redriving a post takes its risk.
	if got := draftLead(&supervisor.DraftView{Head: "abc1234def", Event: devlane.EventComment}, "PR #12"); got !=
		"Post a comment review on PR #12 at abc1234?" {
		t.Errorf("comment lead %q", got)
	}
	if got := draftLead(&supervisor.DraftView{Head: "abc1234def", Event: devlane.EventApprove, Refused: true}, "PR #12"); got !=
		"Approve PR #12 at abc1234? GitHub refused the last post, so it's held again." {
		t.Errorf("refused lead %q", got)
	}
	for _, typ := range []string{"kernel.review_post", "captain." + supervisor.CmdPostReview} {
		if k := redriveKinds[typ]; k != ActPostReview {
			t.Errorf("redriving %s takes %s's risk, want %s", typ, k, ActPostReview)
		}
	}
}

// The draft card's button sends post_review for the review lane, with the
// review lane's move as its guard.
func TestDecisionReviewDraftPosts(t *testing.T) {
	r := newActRig(t, true)
	db := r.f.s.DB
	r.f.lane(db, "rf", string(lane.Following), func(l *store.Lane) {
		l.PRURL, l.Delivery, l.Branch = "https://github.com/o/r/pull/12", devlane.DeliverReview, ""
	})
	r.f.lane(db, "rf-p1", string(lane.Done), func(l *store.Lane) { l.PRReviewOf, l.StartAt = "rf", "abc1234def" })
	r.f.moved("rf-p1", "running", "done", now-200)
	e, err := store.EnsureEffect(db, now-100, "rf", "review_post", "review-post:rf-p1:abc1234def")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishEffect(db, now-90, e.ID, "approval", "",
		`{"review":"rf-p1","head":"abc1234def","event":"APPROVE","preview":"looks good"}`); err != nil {
		t.Fatal(err)
	}
	r.f.lane(db, "rf-p2", string(lane.Done), func(l *store.Lane) { l.PRReviewOf, l.StartAt = "rf", "fed4321cba" })
	w, err := store.EnsureEffect(db, now-80, "rf", "review_post", "review-post:rf-p2:fed4321cba")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishEffect(db, now-70, w.ID, "ci_wait", "",
		`{"review":"rf-p2","head":"fed4321cba","event":"APPROVE","preview":"waits on CI"}`); err != nil {
		t.Fatal(err)
	}
	page := r.decisions()
	// Each card's draft shows once, folded under What's behind this.
	for id, draft := range map[int64]string{e.ID: "looks good", w.ID: "waits on CI"} {
		why := fmt.Sprintf(`<details class="why" id="why:review_post:%d">`, id)
		i := strings.Index(page, why)
		if i < 0 {
			t.Fatalf("no What's behind this for draft %d:\n%s", id, page)
		}
		fold, _, _ := strings.Cut(page[i:], "</details>")
		if !strings.Contains(fold, draft) || strings.Count(page, draft) != 1 {
			t.Errorf("draft %d's text %q isn't folded once under What's behind this:\n%s", id, draft, fold)
		}
	}
	key := fmt.Sprintf("review_post:%d", e.ID)
	m := regexp.MustCompile(`<form class="acts" data-key="` + key + `" data-lane="([\w-]+)" data-at-move="(\d+)"`).
		FindStringSubmatch(page)
	if m == nil || !strings.Contains(page, `data-kind="post_review"`) || !strings.Contains(page, "Approve PR #12 at abc1234?") {
		t.Fatalf("no post_review form for %s:\n%s", key, page)
	}
	if res := r.act(url.Values{"lane": {m[1]}, "at_move": {m[2]}}, ActPostReview, nonce); res.StatusCode != 303 {
		t.Fatalf("post_review answered %d", res.StatusCode)
	}
	es := r.events()
	if len(es) != 1 || es[0].Type != "captain."+supervisor.CmdPostReview || es[0].LaneID != "rf-p1" {
		t.Fatalf("events = %+v", es)
	}
	if did := supervisor.DashDid(&es[0]); !strings.Contains(did, "draft review") {
		t.Errorf("the captain hears %q", did)
	}
}
