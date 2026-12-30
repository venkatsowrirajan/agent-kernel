package dash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

const hostile = "<script>alert(1)</script> [x](javascript:alert(1)) \x1b[31mred"

// delivered records head as l's delivered head and a PR read of it.
func (f *fixture) delivered(l *store.Lane, head string, st devlane.PRStatus, readAt int64, failures int) {
	f.t.Helper()
	eff, err := store.EnsureEffect(f.s.DB, now, l.ID, "push", "push:"+head)
	if err != nil || store.FinishEffect(f.s.DB, now, eff.ID, "done", head, "") != nil {
		f.t.Fatal(err)
	}
	raw, _ := json.Marshal(st)
	if err := store.SaveForgePR(f.s.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL, Status: string(raw),
		ReadAt: readAt, Failures: failures}); err != nil {
		f.t.Fatal(err)
	}
}

// demo fills the store with one card of most kinds: a worker question and
// a dead check result that block a lane, a PR that's green, a done lane
// ready for review, and a failed lane, a dead thread reply on a following
// lane and a worker's note under housekeeping.
func (f *fixture) demo() {
	f.t.Helper()
	db := f.s.DB
	pr := func(n string) func(*store.Lane) {
		return func(l *store.Lane) { l.PRURL = "https://github.com/o/r/pull/" + n; l.Harness = "claude" }
	}
	asks := f.lane(db, "l532ed4", string(lane.Parked), func(l *store.Lane) {
		l.Title, l.Repo, l.ParkedReason = "Data Loader: rebase onto upstream ownership", "/src/data-pipelines",
			lane.ReasonDecision
		pr("12119")(l)
	})
	f.moved(asks.ID, "running", "parked", now-7200)
	if err := store.InsertDecision(db, &store.Decision{LaneID: asks.ID, Question: "Upstream changed the policy. " + hostile,
		Options:        []string{"Keep your ruling: exact submitter equality", "Take upstream's timestamp policy " + hostile},
		Recommendation: "Keep your ruling: exact submitter equality", CreatedAt: now - 7200}); err != nil {
		f.t.Fatal(err)
	}
	// Its PR's head has a factory-reviewer verdict whose reason is the reviewer's text.
	f.delivered(asks, "a1b2c3d", devlane.PRStatus{State: "OPEN", Head: "a1b2c3d", Branch: asks.Branch, Base: "main"},
		now-60, 0)
	if err := store.SavePRVerdict(db, "rev", asks.Repo, 12119, "a1b2c3d", store.PRVerdict{Verdict: "request_changes",
		Risk: &store.PRRisk{Level: "medium", Reason: "touches the store " + hostile}}, now-60); err != nil {
		f.t.Fatal(err)
	}

	verifying := f.lane(db, "l1b7c35", string(lane.Verifying), func(l *store.Lane) {
		l.Title, l.Repo, l.VerifyStep = "Move CheckCommand out of Send", "/src/agent-kernel", "checks"
	})
	f.dead(verifying.ID, f.run(verifying, adapter.HookIdle, now-900), "kernel.checked")

	head := "3f9c1e2a"
	merge := f.lane(db, "l493cdf", string(lane.Done), func(l *store.Lane) {
		l.Title, l.Repo, l.WorktreeState = "Record which captain session drives the kernel", "/src/agent-kernel",
			"present"
		pr("279")(l)
	})
	f.moved(merge.ID, "following", "done", now-720)
	yes := true
	green := devlane.PRStatus{State: "OPEN", Head: head, Branch: merge.Branch, Base: "main", Mergeable: &yes,
		RequiredKnown: true, Runs: []devlane.CIRun{{Event: "push", Branch: merge.Branch, Result: devlane.CIPass}}}
	f.delivered(merge, head, green, now-60, 0)
	if err := store.InsertVerdict(db, &store.Verdict{LaneID: merge.ID, Class: supervisor.ClassCIGreen,
		SubjectHead: head, SubjectOccurrence: head, Action: "recommend_merge", Status: store.VerdictApplied,
		CreatedAt: now - 700, DecidedAt: now - 700}); err != nil {
		f.t.Fatal(err)
	}

	review := f.lane(db, "l6b2d18", string(lane.Done), func(l *store.Lane) {
		l.Title, l.Repo, l.WorktreeState, l.Harness = "Document the board pane", "/src/agent-kernel", "present", "codex"
	})
	f.moved(review.ID, "verifying", "done", now-10800)

	following := f.lane(db, "l2bfefd", string(lane.Following), func(l *store.Lane) {
		l.Title, l.Repo = "Fix the flaky upload test", "/src/yolo"
		pr("418")(l)
	})
	f.moved(following.ID, "verifying", "following", now-86400)
	stale := green
	stale.Head, stale.Branch = "7d01a9e", following.Branch
	f.delivered(following, "7d01a9e", stale, now-1500, 3)
	f.dead(following.ID, 0, "kernel.thread_reply")

	failed := f.lane(db, "l2d6e7f", string(lane.Failed), func(l *store.Lane) {
		l.Title, l.Repo, l.OutcomeReason = "Migrate the loader to Arrow", "/src/data-pipelines",
			"checks failed 3 times"
	})
	f.moved(failed.ID, "verifying", "failed", now-2400)

	m := &store.Memory{Scope: "repo", Repo: "/src/agent-kernel", Text: "store.Open runs schema.sql in an IMMEDIATE " +
		"transaction. " + hostile, Norm: "n", Tier: "aging", Status: "unreviewed", Source: "worker",
		LaneID: "lec22aa", CreatedAt: now - 300}
	if err := store.InsertMemory(db, m); err != nil {
		f.t.Fatal(err)
	}
}

// demoRig serves the demo store's snapshot.
func demoRig(t *testing.T, leader bool) (*rig, *fixture) {
	t.Helper()
	f := newFixture(t)
	f.demo()
	r := newRig(t)
	r.leader.Store(leader)
	r.srv.Poll()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	return r, f
}

func TestDecisionsPage(t *testing.T) {
	r, _ := demoRig(t, true)
	body := r.page("/")

	// The three groups, with Running now before Tidy-up, in order, each
	// with its cards.
	groups := regexp.MustCompile(`<h2 id="g-(\w+)">`).FindAllStringSubmatch(body, -1)
	var order []string
	for _, g := range groups {
		order = append(order, g[1])
	}
	if strings.Join(order, " ") != "blocking ready running housekeeping" {
		t.Fatalf("groups %v", order)
	}
	section := func(id string) string {
		i := strings.Index(body, `<h2 id="g-`+id+`">`)
		j := strings.Index(body[i+1:], "<section")
		if j < 0 {
			return body[i:]
		}
		return body[i : i+1+j]
	}
	for id, keys := range map[string][]string{
		GroupBlocking:     {`id="question:`, `id="dead:`},
		GroupReady:        {`id="merge_ready:`, `id="review:l6b2d18`, `id="dead:`}, // l2bfefd's dead event stacks with its PR
		GroupHousekeeping: {`id="failed:l2d6e7f`},
	} {
		for _, k := range keys {
			if !strings.Contains(section(id), k) {
				t.Errorf("%s lacks %s", id, k)
			}
		}
	}
	// Longest blocked first: the question waited 2h, the dead check 40s.
	if b := section(GroupBlocking); strings.Index(b, `id="question:`) > strings.Index(b, `id="dead:`) {
		t.Error("the longest-blocked card isn't first")
	}
	// The merge card says the same as the lane's review card and more.
	if strings.Contains(body, `id="review:l493cdf`) {
		t.Error("a lane with merge_ready still has its review card")
	}
	// Red only for blocking: the tab's red count is the first group's size.
	if !strings.Contains(body, `<span class="count">2<span class="sr"> blocking a lane`) ||
		!strings.Contains(body, `<span class="count calm">5<span class="sr"> more waiting`) {
		t.Errorf("tab counts:\n%s", body[:strings.Index(body, "</nav>")])
	}
	if n := strings.Count(body, `<article class="card red"`); n != 2 {
		t.Errorf("%d red cards, want 2", n)
	}
	// Each group's section takes its tone, and red only for blocking.
	// Tidy-up starts folded.
	for _, want := range []string{`<section class="red" aria-labelledby="g-blocking">`,
		`<section class="green" aria-labelledby="g-ready">`, `<details class="fold" id="fold-housekeeping"><summary><h2 id="g-housekeeping">`,
		`Needs you <span class="count">2<span class="sr"> cards</span>`, `Ready for you <span class="count calm">3`,
		`Tidy-up <span class="count calm">1`,
		`<p class="small notes-link"><a href="/memory">1 worker's note waits for you on the Memory tab</a></p>`,
		`<p class="hello">Two cards hold a lane up. Clear those and the rest can wait.</p>`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}

	// Worker text is escaped and only ever inside a labelled quote, or as an
	// option's label under the worker's legend.
	for _, raw := range []string{"<script>alert", `href="javascript`, "\x1b"} {
		if strings.Contains(body, raw) {
			t.Errorf("hostile text rendered raw: %q", raw)
		}
	}
	esc := "&lt;script&gt;alert(1)&lt;/script&gt;"
	quotes := regexp.MustCompile(`(?s)<blockquote class="untrusted[^"]*" data-who="[^"]+">.*?</blockquote>`)
	outside := workerOpts.ReplaceAllString(quotes.ReplaceAllString(body, ""), "")
	if strings.Contains(outside, esc) || !strings.Contains(body, esc) {
		t.Errorf("hostile text outside a quote, or missing:\n%s", outside)
	}
	if !workerOpts.MatchString(body) || !strings.Contains(body, `<blockquote class="untrusted prose words nojs" data-who="The worker's options"><ol class="wopts">`) {
		t.Error("the worker's options aren't the form's labels, or their numbered list shows with scripts on")
	}
	if !strings.Contains(body, `<blockquote class="untrusted ask words" data-who="The worker asks">`) {
		t.Error("the worker question isn't labelled")
	}
	// The worker's pick shows, never pre-selected.
	if !strings.Contains(body, "<em>worker&#39;s pick</em>") || strings.Contains(body, " checked") {
		t.Error("worker's pick")
	}

	// The merge gates: with no review of the head, no recommendation. What
	// holds the merge shows, and the rest folds.
	for _, want := range []string{`<span class="no">✗</span><span>no PR review of 3f9c1e2a yet</span>`,
		`<span class="ok">✓</span><span>CI is green on 3f9c1e2a</span>`, "PR #279 is open",
		"more merge gates</summary>",
		"<dt>Risk</dt><dd>You merge on GitHub · outward-facing.</dd>",
		`<span class="chip-s">PR green</span>PR green, no PR review on this head · done <span class="age"`,
		`<a class="btn primary" href="https://github.com/o/r/pull/279" target="_blank" rel="noopener noreferrer">Open PR #279</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("merge card lacks %q", want)
		}
	}
	if strings.Contains(body, `class="rec">· recommended`) || strings.Contains(body, "ready to merge") {
		t.Error("a merge recommendation showed without its review facts")
	}
	// A PR lane's card shows the change's risk, labelled as such, and the
	// worker question's shared option bars don't hide it. The reviewer's
	// reason is its own labelled quote, never part of the kernel's reason.
	q := section(GroupBlocking)
	if !strings.Contains(q, `<dt>Change risk</dt><dd>Medium. The factory-reviewer review of a1b2c3d rates the change medium.</dd>`) ||
		!strings.Contains(q, `<blockquote class="untrusted" data-who="AI review verdict">touches the store &lt;script&gt;`) {
		t.Errorf("the PR question card lacks its change risk or the reviewer's reason:\n%s", q)
	}
	// A verifying lane names its step.
	if !strings.Contains(body, "verifying · checks running") {
		t.Error("the verifying lane doesn't name its step")
	}
	// PR read ages: a failing read is amber, with a dot on the face and in
	// the PR row, and caps confidence at unknown.
	for _, want := range []string{
		fmt.Sprintf(`<a href="https://github.com/o/r/pull/12119" target="_blank" rel="noopener noreferrer">PR #12119</a> · <span class="read">PR read <span class="age" data-at="%d">1m</span> ago</span></dd>`, now-60),
		`<span class="chip-s">PR read failing</span><b>Ready for review</b> <span class="small">following <span class="age"`,
		`<a href="https://github.com/o/r/pull/418" target="_blank" rel="noopener noreferrer">PR #418</a> · <span class="dot warn"></span><span class="read">last 3 PR reads failed</span></dd>`,
		"<dt>Confidence</dt><dd>Unknown. The last 3 PR reads failed.</dd>"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// Only the first blocking card starts open.
	if n := strings.Count(body, "<details open>"); n != 1 || !strings.Contains(body, `aria-labelledby="t-1">
<details open>`) {
		t.Errorf("%d cards start open, want only the first blocking one", n)
	}
	// The v2 facts table's Decisions rows and every fact the v1 page showed:
	// the read-only line, Expand and Collapse all (hidden until the script
	// shows them), each face's icon, chip, kind and age, and what's behind
	// each card, folded: the event that changed, the PR, the lane and its
	// state, linked to its lane on the board.
	for _, want := range []string{
		`<p class="small nojs">Actions need JavaScript. With scripts off this page is read-only.</p>`,
		// This server has no Send, so the lane buttons are off and say why.
		`<main id="main" data-live class="deck cap" data-act="off" data-docs="off">`,
		`<p class="small acts-off">Lane buttons are off. This ak dash can&#39;t act on lanes.</p>`,
		`<span class="aside" role="group" aria-label="Cards" hidden><button type="button" class="ghost" data-all="open">Expand all</button><button type="button" class="ghost" data-all="close">Collapse all</button></span>`,
		`<span class="tile"><svg class="i" aria-hidden="true"><use href="#i-help"/></svg></span>`,
		`<span class="t" id="t-1">Data Loader: rebase onto upstream ownership</span>`,
		fmt.Sprintf(`<span class="chip-s">Needs your answer</span>Worker question · blocked <span class="age" data-at="%d">2h</span>`, now-7200),
		`<dt>Lane</dt><dd><a href="/lanes#l532ed4" class="id">l532ed4</a> · data-pipelines · claude · parked</dd>`,
		`<details class="why" id="why:dead:1:99960">`,
		`<summary>What's behind this</summary><dl class="kv"><dt>What changed</dt><dd>event 1, kernel.checked, failed 5 times</dd><dt>Lane</dt><dd><a href="/lanes#l1b7c35" class="id">l1b7c35</a> · agent-kernel · verifying · checks running</dd>`,
		`<span class="chip-s">Stuck on you</span>Dead event · blocked`,
		// The following lane's review card and dead reply stack into one card
		// that shows the lane once, the dead reply a grey row of it.
		`<article class="card stack amber" id="lane:l2bfefd" data-version="4" aria-labelledby="t-3">`,
		`<span class="t" id="t-3">Fix the flaky upload test</span>
<span class="s"><span class="chip-s">PR read failing</span>2 items: Ready for review, Dead event</span></summary>`,
		`<dl class="kv"><dt>Lane</dt><dd><span class="id">l2bfefd</span> · yolo · <a href="https://github.com/o/r/pull/418" target="_blank" rel="noopener noreferrer">PR #418</a></dd><dt>Worker</dt><dd>claude · following</dd></dl>`,
		`<details class="item grey" id="dead:2:`,
		`<span class="chip-s">Lane keeps working</span><b>Dead event</b> <span class="small">following <span class="age"`,
		`<dl class="kv"><dt>What changed</dt><dd>event 2, kernel.thread_reply, failed 5 times</dd><dt>PR</dt>`,
		`<div class="act"><a class="btn" href="https://github.com/o/r/pull/418" target="_blank" rel="noopener noreferrer">Open PR #418</a></div>`,
		`<span class="chip-s">Failed</span>Failed lane · failed <span`,
		// Each option's risk, and its confidence when known, in words: in
		// the fold for a card with the Captain-style form.
		`<dt>Retry.</dt><dd>Risk: Medium. Starts another full run.</dd>`,
		`<span class="why">Risk: High. Merging on GitHub lands the change.</span><span class="why">Confidence: Medium. The PR is green,`,
		// A worker question's options share one read, said once in the fold.
		`<dl class="kv"><dt>Risk</dt><dd>Medium. The answer steers the worker&#39;s next run.</dd><dt>Confidence</dt><dd>Unknown. No evidence about this choice.</dd></dl>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// Every lane button ships off, and each action form hidden, until the
	// page's script turns them on: only Expand all, Collapse all and Later,
	// which send nothing, aren't.
	off := regexp.MustCompile(`<button[^>]* disabled>`).FindAllString(body, -1)
	if n, later := strings.Count(body, "<button"), strings.Count(body, "data-later>Later"); later == 0 || n-len(off) != 2+later {
		t.Errorf("%d buttons, %d of them off and %d Later, want only Expand all, Collapse all and Later on", n, len(off), later)
	}
	forms := regexp.MustCompile(`<form class="acts"[^>]*>`).FindAllString(body, -1)
	if len(forms) == 0 {
		t.Error("no card has an action form")
	}
	for _, f := range forms {
		if !strings.HasSuffix(f, " hidden>") {
			t.Errorf("action form shown before the script runs: %s", f)
		}
	}
	for _, want := range []string{`<li class="plain" id="sandbox">Workers run unsandboxed, as your OS user</li>`,
		`id="offline" hidden`, "<b>The factory is running.</b> Last check-in unknown"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "No supervisor runs") {
		t.Error("the no-supervisor banner shows with a supervisor")
	}
}

// TestMergeCardKindLine checks each wording of the merge card's kind line.
// Green CI alone never reads "ready to merge": only a recorded
// recommendation whose facts all still hold does.
func TestMergeCardKindLine(t *testing.T) {
	// facts are a merge card's facts, all holding apart from the ones fail changes.
	facts := func(fail func([]Fact)) []Fact {
		fs := []Fact{{Name: "PR review", Holds: true, Value: "PR review of 3f9c1e2 is clean"},
			{Name: "CI", Holds: true, Short: "CI not confirmed on this head"},
			{Name: "changes request", Holds: true, Short: "changes requested"},
			{Name: "forge read", Holds: true, Short: "PR read stale"},
			{Name: "mergeable", Holds: true, Short: "not known to merge cleanly"}}
		if fail != nil {
			fail(fs)
		}
		return fs
	}
	noReview := func(fs []Fact) { fs[0].Holds, fs[0].Missing = false, true }
	stale := func(fs []Fact) { fs[3].Holds = false }
	for _, tc := range []struct {
		name  string
		rec   int
		facts []Fact
		want  string
	}{
		{"recorded, every fact holds", 0, facts(nil), "PR ready to merge"},
		{"green CI, no review on the head", 0, facts(noReview), "PR green, no PR review on this head"},
		{"no review wins over a stale read", 0, facts(func(fs []Fact) { noReview(fs); stale(fs) }),
			"PR green, no PR review on this head"},
		{"no facts at all", 0, nil, "PR green, no PR review on this head"},
		{"review ran, not clean", 0, facts(func(fs []Fact) { fs[0].Holds = false }), "PR green, review not clean"},
		{"review ran, no verdict", 0, facts(func(fs []Fact) { noReview(fs); fs[0].NoVerdict = true }),
			"PR green, review ran, no verdict recorded"},
		{"lapsed row, stale read", 0, facts(func(fs []Fact) { stale(fs); fs[4].Holds = false }), "PR green, PR read stale"},
		{"lapsed row, changes requested", 0, facts(func(fs []Fact) { fs[2].Holds = false }), "PR green, changes requested"},
		{"every fact holds, no row yet", -1, facts(nil), "PR green"},
	} {
		c := Card{Decision: Decision{Kind: supervisor.AttnMergeReady, Rec: tc.rec, RecBy: RecKernel, Facts: tc.facts}}
		if got := c.KindName(); got != tc.want {
			t.Errorf("%s: kind line %q, want %q", tc.name, got, tc.want)
		}
	}
	// A gate only the kernel's own merge waits on, such as merging off for
	// the repo, doesn't hold the user's merge.
	fs := append(facts(nil), Fact{Name: "merge grant", Value: "merging is off for r", Short: "merging off", Kernel: true})
	c := Card{Decision: Decision{Kind: supervisor.AttnMergeReady, Rec: 0, RecBy: RecKernel, Facts: fs}}
	if got := c.KindName(); got != "PR ready to merge" {
		t.Errorf("with merging off: %q", got)
	}
}

// While the forge works out mergeability, the merge card's CI fact still
// holds and only the mergeable fact fails, saying the forge hasn't said.
func TestMergeCardMergeabilityUnknown(t *testing.T) {
	r, f := demoRig(t, true)
	l, err := store.GetLane(f.s.DB, "l493cdf")
	if err != nil {
		t.Fatal(err)
	}
	st := devlane.PRStatus{State: "OPEN", Head: "3f9c1e2a", Branch: l.Branch, Base: "main", RequiredKnown: true,
		Runs: []devlane.CIRun{{Event: "push", Branch: l.Branch, Result: devlane.CIPass}}}
	raw, _ := json.Marshal(st)
	if err := store.SaveForgePR(f.s.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL, Status: string(raw),
		ReadAt: now - 60, StableHead: st.Head}); err != nil {
		t.Fatal(err)
	}
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	body := r.page("/")
	for _, want := range []string{`<span class="ok">✓</span><span>CI is green on 3f9c1e2a</span>`,
		`<span class="no">✗</span><span>GitHub hasn't said whether 3f9c1e2a merges</span>`} {
		if !strings.Contains(html.UnescapeString(body), want) {
			t.Errorf("merge card lacks %q", want)
		}
	}
	if strings.Contains(body, "CI isn") {
		t.Error("the CI fact fails on a head whose CI is green")
	}
}

func TestDecisionsBanners(t *testing.T) {
	r, f := demoRig(t, false)
	epoch, err := store.BumpEpoch(f.s.DB, store.Leader{PID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetHeartbeat(f.s.DB, epoch, store.Heartbeat{At: now - 540, Ticked: true}); err != nil {
		t.Fatal(err)
	}
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	body := r.page("/")
	for _, want := range []string{`<div class="banner warn"><div class="wrap"><b>No supervisor runs.</b> You see the state it left`,
		`Lane actions queue until one starts. <a href="#status" data-open="status">How to restart it</a>`,
		`<li id="tick" data-live data-state="none" class="warn"><span class="dot warn"></span><span><b>The factory isn&#39;t running.</b> Last check-in <span`,
		`<span class="dot warn" id="dot">`} {
		if !strings.Contains(body, want) {
			t.Errorf("no supervisor: lacks %q", want)
		}
	}
	// Every page carries the banners.
	if body := r.page("/lanes"); !strings.Contains(body, "No supervisor runs") {
		t.Error("Lanes lacks the no-supervisor banner")
	}

	r.srv.setErr(&store.SchemaGenError{Have: 1, Want: store.SchemaGen})
	body = r.page("/")
	if !strings.Contains(body, `<div class="banner off"><div class="wrap"><b>Lane and memory buttons are off.</b> ak.db is from an older ak`) ||
		strings.Contains(body, `<p class="notice">`) {
		t.Errorf("schema banner:\n%s", body)
	}
	r.srv.setErr(errors.New("disk on fire"))
	if body := r.page("/"); strings.Contains(body, "Lane and memory buttons are off") ||
		!strings.Contains(body, `<p class="notice">disk on fire`) {
		t.Errorf("a read error isn't a schema banner:\n%s", body)
	}
}

func TestDecisionsEmpty(t *testing.T) {
	r := newRig(t)
	r.srv.live.snap = &Snapshot{Now: now}
	body := r.page("/")
	if !strings.Contains(body, "<p><b>All clear!</b> Nothing needs you right now.</p>") || strings.Contains(body, `aria-labelledby="g-`) ||
		strings.Contains(body, `<span class="count">`) || strings.Contains(body, `class="acts"`) {
		t.Errorf("empty page:\n%s", body)
	}
}

// The first blocking card starts open, so the page leads with its
// question, and only that one.
func TestOnlyBlockingCardStartsOpen(t *testing.T) {
	f := newFixture(t)
	asker(t, f.s, "one")
	asker(t, f.s, "two")
	r := newRig(t)
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	if body := r.page("/"); strings.Count(body, "<details open>") != 1 {
		t.Errorf("not just the first blocking card starts open:\n%s", body)
	}
}

// The status panel's workers line is live even before the first snapshot,
// so a refetch has an element to swap it into.
func TestWorkersBeforeFirstSnapshot(t *testing.T) {
	r := newRig(t)
	body := r.page("/")
	if !strings.Contains(body, `<li class="plain" id="workers" data-live></li>`) {
		t.Errorf("no empty workers element before the first snapshot:\n%s", body)
	}
	r.srv.live.snap = &Snapshot{Now: now, Workers: Workers{Live: 2, Busy: 1}}
	if body := r.page("/"); !strings.Contains(body, `id="workers" data-live>2 workers running, 1 of them busy right now</li>`) {
		t.Errorf("workers count:\n%s", body)
	}
}

func TestReadLineStale(t *testing.T) {
	for _, stale := range []bool{false, true} {
		c := Card{Decision: Decision{Read: &Read{At: now - 60, Stale: stale}}, now: now}
		if got := c.ReadLine(); got.Stale != stale || got.At != now-60 || got.Text != "PR read " || got.After != " ago" {
			t.Errorf("stale %v: %+v", stale, got)
		}
	}
}

// Risk and confidence read as words in the open card, not bars.
func TestBarWords(t *testing.T) {
	for _, tc := range []struct {
		b    Bar
		want string
	}{
		{Bar{Medium, "the answer steers the worker's next run"}, "Medium. The answer steers the worker's next run."},
		{Bar{Unknown, "nothing says whether a redrive will succeed"}, "Unknown. Nothing says whether a redrive will succeed."},
		{Bar{Neutral, "you merge on GitHub · outward-facing"}, "You merge on GitHub · outward-facing."},
		{Bar{High, "ends."}, "High. Ends."},
	} {
		if got := tc.b.Words(); got != tc.want {
			t.Errorf("%+v.Words() = %q, want %q", tc.b, got, tc.want)
		}
	}
}

// Each card takes its group's tone, amber for a stale or failing PR read
// on a card that blocks nothing. Each kind
// has its chip and icon.
func TestCardToneChipIcon(t *testing.T) {
	following := &supervisor.LaneView{}
	following.State = string(lane.Following)
	recorded := []Fact{{Name: "PR review", Holds: true}}
	for _, tc := range []struct {
		name             string
		d                Decision
		l                *supervisor.LaneView
		tone, chip, icon string
	}{
		{"worker question", Decision{Kind: supervisor.AttnQuestion, Group: GroupBlocking}, nil, "red", "Needs your answer", "help"},
		{"blocking dead event", Decision{Kind: supervisor.AttnDead, Group: GroupBlocking}, nil, "red", "Stuck on you", "bolt"},
		{"dead reply, lane works", Decision{Kind: supervisor.AttnDead, Group: GroupHousekeeping}, following, "grey",
			"Lane keeps working", "bolt"},
		{"dead event, no lane", Decision{Kind: supervisor.AttnDead, Group: GroupHousekeeping}, nil, "grey", "Dead event", "bolt"},
		{"blocked lane", Decision{Kind: supervisor.AttnBlocked, Group: GroupBlocking}, nil, "red", "Stuck on you", "pause"},
		{"merge, no review", Decision{Kind: supervisor.AttnMergeReady, Group: GroupReady, Rec: -1}, nil, "green", "PR green", "merge"},
		{"merge, recommended", Decision{Kind: supervisor.AttnMergeReady, Group: GroupReady, RecBy: RecKernel, Facts: recorded},
			nil, "green", "Ready to merge", "merge"},
		{"review, failing read", Decision{Kind: supervisor.AttnReview, Group: GroupReady, Read: &Read{At: now - 1500, Failures: 3}},
			nil, "amber", "PR read failing", "eye"},
		{"review, stale read", Decision{Kind: supervisor.AttnReview, Group: GroupReady, Read: &Read{At: now - 1500, Stale: true}},
			nil, "amber", "PR read stale", "eye"},
		{"review, fresh read", Decision{Kind: supervisor.AttnReview, Group: GroupReady, Read: &Read{At: now - 60}},
			nil, "green", "Ready for review", "eye"},
		{"dead reply, failing read", Decision{Kind: supervisor.AttnDead, Group: GroupHousekeeping, Read: &Read{Failures: 3}},
			following, "grey", "Lane keeps working", "bolt"},
		{"question, failing read", Decision{Kind: supervisor.AttnQuestion, Group: GroupBlocking, Read: &Read{Failures: 2}},
			nil, "red", "Needs your answer", "help"},
		{"failed lane", Decision{Kind: supervisor.AttnFailed, Group: GroupHousekeeping}, nil, "grey", "Failed", "x"},
		{"something new", Decision{Kind: "brand_new", Group: GroupHousekeeping}, nil, "grey", "brand_new", "alert"},
	} {
		c := Card{Decision: tc.d, L: tc.l, now: now}
		if got := [3]string{c.Tone(), c.Chip(), c.Icon()}; got != [3]string{tc.tone, tc.chip, tc.icon} {
			t.Errorf("%s: tone, chip, icon %q, want %q", tc.name, got, [3]string{tc.tone, tc.chip, tc.icon})
		}
	}
}

// The groups' headings and tones, and the hello line over them.
func TestGroupsAndHello(t *testing.T) {
	s := &Snapshot{Decisions: []Decision{{Key: "a:1", Group: GroupBlocking}, {Key: "a:2", Group: GroupBlocking},
		{Key: "b:1", Group: GroupReady}, {Key: "c:1", Group: GroupHousekeeping}}}
	var got []string
	for _, g := range s.Groups() {
		got = append(got, fmt.Sprintf("%s %s %s %d", g.Name, g.Tone, g.Icon, len(g.Stacks)))
	}
	if want := "[Needs you red alert 2 Ready for you green pr 1 Tidy-up grey inbox 1]"; fmt.Sprint(got) != want {
		t.Errorf("groups %v, want %s", got, want)
	}
	for _, tc := range []struct {
		blocking, rest int
		want           string
	}{
		{2, 5, "Two cards hold a lane up. Clear those and the rest can wait."},
		{2, 0, "Two cards hold a lane up. Clear those and you're done."},
		{1, 3, "One card holds a lane up. Clear it and the rest can wait."},
		{1, 0, "One card holds a lane up. Clear it and you're done."},
		{0, 1, "Nothing holds a lane up. One card waits for when you have a moment."},
		{0, 12, "Nothing holds a lane up. 12 cards wait for when you have a moment."},
	} {
		s := &Snapshot{}
		for range tc.blocking {
			s.Decisions = append(s.Decisions, Decision{Group: GroupBlocking})
		}
		for range tc.rest {
			s.Decisions = append(s.Decisions, Decision{Group: GroupReady})
		}
		if got := s.Hello(); got != tc.want {
			t.Errorf("%d blocking, %d more: %q, want %q", tc.blocking, tc.rest, got, tc.want)
		}
	}
}

// An open decision doc sits in Needs you, but the hello line counts it apart
// from the cards that hold a lane up.
func TestHelloCountsDocsApart(t *testing.T) {
	doc := func(k string) Decision { return Decision{Key: k, Kind: KindDoc, Group: GroupBlocking} }
	for _, tc := range []struct {
		name string
		ds   []Decision
		want string
	}{
		{"one doc", []Decision{doc("doc:1:1")}, "Nothing holds a lane up. One decision doc waits on your picks."},
		{"docs and a ready card", []Decision{doc("doc:1:1"), doc("doc:2:1"), {Key: "b:1", Group: GroupReady}},
			"Nothing holds a lane up. One card waits for when you have a moment. Two decision docs wait on your picks."},
		{"doc and a blocking card", []Decision{doc("doc:1:1"), {Key: "a:1", Group: GroupBlocking}},
			"One card holds a lane up. Clear it and the rest can wait. One decision doc waits on your picks."},
		{"ready doc", []Decision{{Key: "doc:1:1", Kind: KindDoc, Group: GroupReady}},
			"Nothing holds a lane up. One card waits for when you have a moment."},
	} {
		if got := (&Snapshot{Decisions: tc.ds}).Hello(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Only an https:// PR URL becomes a link.
func TestCardPROnlyHTTPS(t *testing.T) {
	for url, want := range map[string]string{
		"https://github.com/o/r/pull/7": "https://github.com/o/r/pull/7",
		"http://github.com/o/r/pull/7":  "", "javascript:alert(1)": "", "ftp://x/7": "", "": "",
	} {
		c := Card{L: &supervisor.LaneView{}}
		c.L.PRURL = url
		if got := c.PR(); got != want {
			t.Errorf("PR(%q) = %q, want %q", url, got, want)
		}
	}
}

// A dead event the lane doesn't wait on, on a working lane, says the lane keeps working.
func TestKeepsWorking(t *testing.T) {
	following := &supervisor.LaneView{}
	following.State = string(lane.Following)
	done := &supervisor.LaneView{}
	done.State = string(lane.Done)
	for _, tc := range []struct {
		name  string
		group string
		l     *supervisor.LaneView
		want  bool
	}{
		{"housekeeping on a following lane", GroupHousekeeping, following, true},
		{"blocking", GroupBlocking, following, false},
		{"done lane", GroupHousekeeping, done, false},
		{"no lane", GroupHousekeeping, nil, false},
	} {
		c := Card{Decision: Decision{Kind: supervisor.AttnDead, Group: tc.group}, L: tc.l}
		if got := c.KeepsWorking(); got != tc.want {
			t.Errorf("%s: KeepsWorking %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A lone card starts open only in Blocking a lane.
func TestLoneCardStartsOpenOnlyWhenBlocking(t *testing.T) {
	for _, g := range []string{GroupBlocking, GroupReady, GroupHousekeeping} {
		s := &Snapshot{Decisions: []Decision{{Key: "k:1", Group: g}}}
		groups := s.Groups()
		if len(groups) != 1 || len(groups[0].Stacks) != 1 {
			t.Fatalf("%s: groups %+v", g, groups)
		}
		if got := groups[0].Stacks[0].Cards[0].StartOpen; got != (g == GroupBlocking) {
			t.Errorf("%s: lone card StartOpen %v", g, got)
		}
	}
}

// A lane whose stack is the only card holding a lane up starts open, with
// its top row open, and renders so. The hello line counts that one card,
// not its items.
func TestLoneBlockingStackStartsOpen(t *testing.T) {
	s := &Snapshot{Now: now, Lanes: []supervisor.LaneView{*view("a", lane.Running, nil)},
		Decisions: []Decision{{Key: "question:1", Lane: "a", Group: GroupBlocking}, {Key: "blocked:a:2", Lane: "a", Group: GroupBlocking},
			{Key: "review:a:3", Lane: "a", Group: GroupReady}}}
	g := s.Groups()
	if len(g) != 1 || len(g[0].Stacks) != 1 || !g[0].Stacks[0].Cards[0].StartOpen || g[0].Stacks[0].Cards[1].StartOpen {
		t.Fatalf("groups %+v", g)
	}
	if got, want := s.Hello(), "One card holds a lane up. Clear it and you're done."; got != want {
		t.Errorf("hello %q, want %q", got, want)
	}
	r := newRig(t)
	r.srv.live.snap = s
	body := r.page("/")
	for _, want := range []string{`<article class="card stack red" id="lane:a" data-version="0" aria-labelledby="t-1">
<details open>`, `<details class="item red" id="question:1" open>`, `<details class="item red" id="blocked:a:2">`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// A refetch swaps out every live element, so a stylesheet, style or script
// inside one is removed and loaded again, and the page flashes unstyled
// meanwhile. Every page body carries data-now, which a refetch reads for the
// header's age and the clock skew.
func TestLiveRegionsHoldNoAssets(t *testing.T) {
	r := pageRig(t, snapOf(boardCases()))
	open := regexp.MustCompile(`<([a-z]+)\b[^>]*\bdata-live\b[^>]*>`)
	for _, tab := range pages {
		body := r.page(tab.Path)
		if !regexp.MustCompile(`<body [^>]*data-now="\d+"`).MatchString(body) {
			t.Errorf("%s: the body has no data-now", tab.Path)
		}
		for _, m := range open.FindAllStringSubmatchIndex(body, -1) {
			name, rest := body[m[2]:m[3]], body[m[1]:]
			inner := rest[:closeAt(rest, name)]
			for _, tag := range []string{"<link", "<style", "<script"} {
				if strings.Contains(inner, tag) {
					t.Errorf("%s: a live %s holds %s, which every refetch reloads", tab.Path, body[m[0]:m[1]], tag)
				}
			}
		}
	}
}

// closeAt returns where the element named name, whose content starts s,
// closes, counting nested elements of the same name.
func closeAt(s, name string) int {
	tag := regexp.MustCompile(`<(/?)` + name + `\b`)
	depth := 1
	for _, m := range tag.FindAllStringSubmatchIndex(s, -1) {
		if m[3] > m[2] {
			depth--
		} else {
			depth++
		}
		if depth == 0 {
			return m[0]
		}
	}
	return len(s)
}

// Every tab carries the v2 shell: the brand, the live dot whose panel holds
// the supervisor's check-in, the stream, the workers, the unsandboxed line
// and how to restart the supervisor, the tabs, and the footer with the host
// warning. The Captain rail and the Admin tab are gone, since Decisions and
// the panel hold what they did. The unsandboxed line sits in the panel
// only. No footer repeats the boundary line.
func TestShellOnEveryTab(t *testing.T) {
	r := pageRig(t, snapOf(boardCases()))
	r.leader.Store(true)
	r.srv.Poll()
	for _, tab := range pages {
		body := r.page(tab.Path)
		for _, want := range []string{"<title>Software Factory · ", `<body data-gen=`, `<svg class="sprite" aria-hidden="true"`, `<symbol id="i-chat"`,
			`<header class="top">`,
			`<span class="brand"><span class="logo" aria-hidden="true">SF</span><span class="name"><b>Software Factory</b><span class="tagline">Long-running coding work, without losing control of it.</span></span></span>`,
			`<details class="live" id="status"><summary><span class="dot off" id="dot"></span><span class="sr">Status. Open for details</span></summary>`,
			`<li id="stream"><span class="dot off"></span><span><span id="stream-w">Not live</span> · page updated `,
			`<li id="tick" data-live`, `<li class="plain" id="workers" data-live>`,
			`<li class="plain" id="sandbox">Workers run unsandboxed, as your OS user</li>` + "\n</ul>\n" +
				`<p class="restart">If it stops checking in, restart it from a terminal with <code>ak supervise -restart</code>.</p>` +
				"\n</div></details>",
			`<nav class="tabs" aria-label="Tabs" id="tabs" data-live>`,
			"<footer>\n<p>Serves only this machine. Don't run it on a shared host.</p>\n<p>Software Factory runs on agent-kernel.</p>\n</footer>",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q", tab.Path, want)
			}
		}
		if n := strings.Count(body, "Workers run unsandboxed"); n != 1 {
			t.Errorf("%s says workers run unsandboxed %d times, want 1", tab.Path, n)
		}
		if strings.Contains(body, `href="/admin`) || strings.Contains(body, ">Restart<") {
			t.Errorf("%s still links Admin or offers a Restart button", tab.Path)
		}
		if strings.Contains(body, "never merges") {
			t.Errorf("%s still has the boundary line", tab.Path)
		}
		if strings.Contains(body, `class="captain"`) || strings.Contains(body, "has-rail") || strings.Contains(body, `href="/captain"`) {
			t.Errorf("%s still has the Captain rail or tab", tab.Path)
		}
	}
	for _, p := range []string{"/login?t=x", "/nope-with-no-cookie"} {
		w := r.do(req{method: "GET", path: p, cookie: "-"})
		if body := w.Body.String(); !strings.Contains(body, "<footer>") || strings.Contains(body, `class="captain"`) {
			t.Errorf("GET %s: the footer, and no rail:\n%s", p, body)
		}
	}
}

// The dot panel says the supervisor's state in each tick state, with its
// uptime while it runs and checks in, and the workers running and busy. The
// server renders the header dot amber for late, stuck and no supervisor,
// and hollow otherwise, since the stream isn't live until dash.js hears it.
func TestDotPanel(t *testing.T) {
	hb := func(age int64, ticked, stuck bool) *supervisor.Heartbeat {
		return &supervisor.Heartbeat{LastTick: now - age, Ticked: ticked, AgeSeconds: age, Limit: 60, Stuck: stuck}
	}
	const up = `, up for <span class="age" data-at="88800">3h</span>.`
	for _, c := range []struct {
		name   string
		leader bool
		hb     *supervisor.Heartbeat
		tick   string
		dot    string
	}{
		{"in time", true, hb(2, true, false), `<li id="tick" data-live data-state=""><span class="dot"></span><span><b>The factory is running.</b> Last check-in <span class="age" data-at="99998">2s</span> ago` + up + `</span></li>`, "off"},
		{"late", true, hb(31, true, false), `<li id="tick" data-live data-state="late" class="warn"><span class="dot warn"></span><span><b>The factory is running.</b> Last check-in <span class="age" data-at="99969">31s</span> ago` + up + `</span></li>`, "warn"},
		{"stuck", true, hb(180, true, true), `<li id="tick" data-live data-state="stuck" class="warn"><span class="dot warn"></span><span><b>The factory is stuck.</b> Last check-in <span class="age" data-at="99820">3m</span> ago` + up + `</span></li>`, "warn"},
		{"first tick", true, hb(8, false, false), `<li id="tick" data-live data-state=""><span class="dot"></span><span><b>The factory is starting.</b> Started <span class="age" data-at="99992">8s</span> ago, no check-in yet.</span></li>`, "off"},
		{"no heartbeat", true, nil, `<li id="tick" data-live data-state="unknown"><span class="dot off"></span><span><b>The factory is running.</b> Last check-in unknown` + up + `</span></li>`, "off"},
		{"no supervisor", false, hb(540, true, true), `<li id="tick" data-live data-state="none" class="warn"><span class="dot warn"></span><span><b>The factory isn&#39;t running.</b> Last check-in <span class="age" data-at="99460">9m</span> ago.</span></li>`, "warn"},
	} {
		r := pageRig(t, &Snapshot{Now: now, Heartbeat: c.hb, Leader: &store.Leader{Epoch: 4, AcquiredAt: now - 3*3600 - 400},
			Workers: Workers{Live: 6, Busy: 2}})
		r.clock = time.Unix(now, 0)
		r.leader.Store(c.leader)
		r.srv.Poll()
		body := r.page("/")
		for _, want := range []string{c.tick, `<span class="dot ` + c.dot + `" id="dot">`,
			`<li class="plain" id="workers" data-live>6 workers running, 2 of them busy right now</li>`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the panel lacks %s", c.name, want)
			}
		}
	}
	for _, c := range []struct {
		w    Workers
		want string
	}{
		{Workers{}, "No workers running"}, {Workers{Live: 1}, "1 worker running, not busy right now"},
		{Workers{Live: 1, Busy: 1}, "1 worker running, busy right now"},
		{Workers{Live: 3, Busy: 3}, "3 workers running, all busy right now"},
		{Workers{Live: 3}, "3 workers running, none busy right now"},
	} {
		r := pageRig(t, &Snapshot{Now: now, Workers: c.w})
		if body := r.page("/"); !strings.Contains(body, `id="workers" data-live>`+c.want+`</li>`) {
			t.Errorf("%+v: the panel lacks %q", c.w, c.want)
		}
	}
}

// The Decisions tab shows its red count only with blocking cards and its
// grey count only with others.
func TestTabCountsOnlyWhenNonZero(t *testing.T) {
	d := func(g string) Decision { return Decision{Key: "k" + g, Group: g} }
	for _, c := range []struct {
		name string
		ds   []Decision
		tab  string
	}{
		{"none", nil, `<a href="/" aria-current="page">Decisions</a>`},
		{"blocking only", []Decision{d(GroupBlocking)},
			`<a href="/" aria-current="page">Decisions <span class="count">1<span class="sr"> blocking a lane</span></span></a>`},
		{"others only", []Decision{d(GroupReady), d(GroupHousekeeping)},
			`<a href="/" aria-current="page">Decisions <span class="count calm">2<span class="sr"> more waiting</span></span></a>`},
		{"both", []Decision{d(GroupBlocking), d(GroupHousekeeping)},
			`<a href="/" aria-current="page">Decisions <span class="count">1<span class="sr"> blocking a lane</span></span><span class="count calm">1<span class="sr"> more waiting</span></span></a>`},
	} {
		r := pageRig(t, &Snapshot{Now: now, Decisions: c.ds})
		if body := r.page("/"); !strings.Contains(body, c.tab) {
			t.Errorf("%s: tab reads\n%s", c.name, body[strings.Index(body, `<nav class="tabs"`):strings.Index(body, "</nav>")])
		}
	}
}

// A card's judge draft, a worker's recommendation that isn't an option and
// the recommended option render quoted and labelled where worker or judge
// words, hostile ones included, are involved, and the recommendation names
// who made it.
func TestCardQuotesAndRecommendation(t *testing.T) {
	r := newRig(t)
	r.srv.live.snap = &Snapshot{Now: now, Decisions: []Decision{
		{Key: "question:7", Kind: supervisor.AttnQuestion, Group: GroupBlocking, Since: now - 60, Rec: 1, RecBy: RecJudge,
			Question:  Text{Quote: "Which way? " + hostile, Who: ByWorker},
			WorkerRec: Text{Quote: "neither " + hostile, Who: ByWorker},
			Draft:     Text{Kernel: "the judge drafted an answer", Quote: "take two " + hostile, Who: ByJudge},
			Options: []Option{{Label: Text{Quote: "one", Who: ByWorker}, Risk: RiskOf(ActAnswer)},
				{Label: Text{Quote: "two " + hostile, Who: ByWorker}, Risk: RiskOf(ActAnswer), Confidence: Bar{High, "x"}}}},
		{Key: "report:l1:1", Kind: supervisor.AttnReport, Group: GroupHousekeeping, Rec: 0, RecBy: RecKernel,
			Question: Text{Kernel: "the lane ended with a report"},
			Options:  []Option{{Label: kernel("retry"), Risk: RiskOf(ActRetry), Confidence: Bar{Low, "checks failed"}}}},
	}}
	body := r.page("/")
	for _, want := range []string{
		`<li><b>2</b> <span>two &lt;script&gt;alert(1)&lt;/script&gt; [x](javascript:alert(1)) ␛[31mred</span> <span class="rec">· recommended by the judge&#39;s draft</span></li>`,
		`<blockquote class="untrusted prose words" data-who="worker's recommendation, not an option"><p>neither &lt;script&gt;`,
		`<p class="lead">the judge drafted an answer</p><blockquote class="untrusted" data-who="judge's draft">take two &lt;script&gt;`,
		// The lone blocking card starts open, and options whose read differs
		// show it under each one.
		`<details open>`,
		`<b>Retry.</b> <span class="rec">· recommended by the kernel rule</span>`,
		`<span class="why">Risk: Medium. Starts another full run.</span><span class="why">Confidence: Low. Checks failed.</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "worker's pick") {
		t.Error("a judge's pick reads as the worker's")
	}
	quotes := regexp.MustCompile(`(?s)<blockquote class="untrusted[^"]*" data-who="[^"]+">.*?</blockquote>`)
	if outside := quotes.ReplaceAllString(body, ""); strings.Contains(outside, "&lt;script") {
		t.Errorf("hostile text outside a quote:\n%s", outside)
	}
}

// When every option of a worker question has the same read, the card says
// it once, under the options, and drops its own Risk row. A PR lane's
// Change risk row stays in the fold below, since it comes from the
// reviewer, not the options.
func TestSameReadShowsRiskOnce(t *testing.T) {
	q := func(changeRisk bool) Decision {
		d := Decision{Key: "question:9", Kind: supervisor.AttnQuestion, Group: GroupBlocking, Rec: -1,
			Question: Text{Quote: "which?", Who: ByWorker}, Risk: RiskOf(ActAnswer), ChangeRisk: changeRisk,
			Options: []Option{{Label: Text{Quote: "a", Who: ByWorker}, Risk: RiskOf(ActAnswer)},
				{Label: Text{Quote: "b", Who: ByWorker}, Risk: RiskOf(ActAnswer)}}}
		if changeRisk {
			d.Risk = Bar{Medium, "the factory-reviewer review of a1b2c3d rates the change medium"}
		}
		return d
	}
	for _, tc := range []struct {
		changeRisk bool
		rows       string
	}{{false, "[Risk]"}, {true, "[Risk Change risk]"}} {
		r := newRig(t)
		r.srv.live.snap = &Snapshot{Now: now, Decisions: []Decision{q(tc.changeRisk)}}
		var rows []string
		for _, m := range regexp.MustCompile(`<dt>((?:Change )?[Rr]isk)</dt>`).FindAllStringSubmatch(r.page("/"), -1) {
			rows = append(rows, m[1])
		}
		if fmt.Sprint(rows) != tc.rows {
			t.Errorf("change risk %v: risk rows %v, want %s", tc.changeRisk, rows, tc.rows)
		}
	}
}

// A lane's items stack into one card in the group of its most urgent item,
// with the items of the review and judge lanes serving it, even one whose
// view is gone. A card with no lane stacks alone.
func TestStacksByLane(t *testing.T) {
	s := &Snapshot{
		Lanes: []supervisor.LaneView{
			*view("a", lane.Following, func(v *supervisor.LaneView) { v.Title = "Lane A" }),
			*view("a-p3", lane.Running, func(v *supervisor.LaneView) { v.PRReviewOf = "a" }),
			*view("a-r1", lane.Running, func(v *supervisor.LaneView) { v.ReviewOf = "a" }),
			*view("b", lane.Running, nil),
		},
		Decisions: []Decision{
			{Key: "question:1", Lane: "a-r1", Group: GroupBlocking, Since: 5},
			{Key: "question:2", Lane: "b", Group: GroupBlocking, Since: 6},
			{Key: "pr_replies:993", Lane: "a", Group: GroupReady, Since: 1},
			{Key: "pr_replies:1029", Lane: "a", Group: GroupReady, Since: 2},
			{Key: "memory:7", Lane: "a-p3", Group: GroupHousekeeping, Since: 3},
			{Key: "memory:8", Lane: "a-p9", Group: GroupHousekeeping, Since: 4}, // a closed review lane, no view
			{Key: "dead:9", Group: GroupHousekeeping, Since: 4},
		},
		Items: []supervisor.AttentionItem{{Key: "dead:9", Event: &store.Event{ID: 9}}},
	}
	var got []string
	for _, g := range s.Groups() {
		for _, st := range g.Stacks {
			keys := []string{}
			for _, c := range st.Cards {
				keys = append(keys, c.Key)
			}
			got = append(got, fmt.Sprintf("%s %s %s: %s", g.ID, st.Key, st.Title(), strings.Join(keys, " ")))
		}
	}
	want := []string{
		"blocking lane:a Lane A: question:1 pr_replies:993 pr_replies:1029 memory:7 memory:8",
		"blocking lane:b Lane b: question:2",
		"housekeeping dead:9 Event 9: dead:9",
	}
	if !slices.Equal(got, want) {
		t.Errorf("stacks:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Rows leave the lane to the stack, and a lone card keeps its own.
	g := s.Groups()
	if a, b := g[0].Stacks[0], g[0].Stacks[1]; a.Cards[4].In != "a" || b.Cards[0].In != "" || a.Merging() {
		t.Errorf("rows' lane %q, lone card's %q, merging %v", a.Cards[4].In, b.Cards[0].In, a.Merging())
	}
	if !(Stack{Cards: []Card{{}, {Decision: Decision{Kind: supervisor.AttnMergeReady}}}}).Merging() {
		t.Error("a stack with a merge card isn't merging")
	}
}

// A row in a lane's stack names its item: which PR reply or note, or the
// card's kind.
func TestItemName(t *testing.T) {
	for _, tc := range []struct {
		d    Decision
		want string
	}{
		{Decision{Key: "pr_replies:993", Kind: "pr_replies"}, "PR reply 993"},
		{Decision{Key: "follow:a:3", Kind: supervisor.AttnFollow}, "Follow round stopped"},
	} {
		if got := (Card{Decision: tc.d}).ItemName(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.d.Key, got, tc.want)
		}
	}
}
