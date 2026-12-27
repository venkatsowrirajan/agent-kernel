package dash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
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
		l.Title, l.Repo, l.ParkedReason = "Corpus Lens: rebase onto upstream ownership", "/src/mai-data-pipelines",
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
		l.Title, l.Repo, l.OutcomeReason = "Migrate the loader to Arrow", "/src/mai-data-pipelines",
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

	// The three groups, in order, each with its cards.
	groups := regexp.MustCompile(`<h2 id="g-(\w+)">`).FindAllStringSubmatch(body, -1)
	var order []string
	for _, g := range groups {
		order = append(order, g[1])
	}
	if strings.Join(order, " ") != "blocking ready housekeeping" {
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
		GroupReady:        {`id="merge_ready:`, `id="review:l6b2d18`},
		GroupHousekeeping: {`id="failed:l2d6e7f`, `id="dead:`, `id="memory:`},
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
		!strings.Contains(body, `<span class="count calm">6<span class="sr"> more waiting`) {
		t.Errorf("tab counts:\n%s", body[:strings.Index(body, "</nav>")])
	}
	if n := strings.Count(body, `class="card dc blocking"`); n != 2 {
		t.Errorf("%d red cards, want 2", n)
	}

	// Worker text is escaped and only ever inside a labelled quote.
	for _, raw := range []string{"<script>alert", `href="javascript`, "\x1b"} {
		if strings.Contains(body, raw) {
			t.Errorf("hostile text rendered raw: %q", raw)
		}
	}
	esc := "&lt;script&gt;alert(1)&lt;/script&gt;"
	quotes := regexp.MustCompile(`(?s)<blockquote class="untrusted" data-who="[^"]+">.*?</blockquote>`)
	outside := quotes.ReplaceAllString(body, "")
	if strings.Contains(outside, esc) || !strings.Contains(body, esc) {
		t.Errorf("hostile text outside a quote, or missing:\n%s", outside)
	}
	if !strings.Contains(body, `data-who="worker's question and options"`) {
		t.Error("the worker question isn't labelled")
	}
	// The worker's pick shows, never pre-selected.
	if !strings.Contains(body, "worker's pick: 1, not pre-selected") || strings.Contains(body, " checked") {
		t.Error("worker's pick")
	}

	// The merge rule's facts: no recommendation until review-pr reviews are recorded.
	for _, want := range []string{"PR review pending on 3f9c1e2", "CI is green on 3f9c1e2",
		`<span class="bar risk flat"><span class="lbl">Risk</span>you merge on GitHub</span>`,
		"PR green, no PR review on this head ·"} {
		if !strings.Contains(body, want) {
			t.Errorf("merge card lacks %q", want)
		}
	}
	if strings.Contains(body, `badge rec">recommended`) || strings.Contains(body, "ready to merge") {
		t.Error("a merge recommendation showed without its review facts")
	}
	// A PR lane's card shows the change's risk, labelled as such, and the
	// worker question's shared option bars don't hide it. The reviewer's
	// reason is its own labelled quote, never part of the kernel's reason.
	q := section(GroupBlocking)
	if !strings.Contains(q, `<span class="bar risk"><span class="lbl">Change risk</span>`) ||
		!strings.Contains(q, `<span class="lbl">Change risk</span><span class="seg md"><i></i><i></i><i></i></span><b>medium</b> the factory-reviewer review of a1b2c3d rates the change medium</span>`) ||
		!strings.Contains(q, `<blockquote class="untrusted" data-who="AI review verdict">touches the store &lt;script&gt;`) {
		t.Errorf("the PR question card lacks its change risk or the reviewer's reason:\n%s", q)
	}
	// A verifying lane names its step.
	if !strings.Contains(body, "verifying · checks running") {
		t.Error("the verifying lane doesn't name its step")
	}
	// PR read ages: a failing read is amber and caps confidence at unknown.
	for _, want := range []string{fmt.Sprintf(`<span class="read">PR read <span class="age" data-at="%d">1m</span> ago</span>`, now-60),
		`<span class="read stale">last 3 PR reads failed</span>`, "<b>unknown</b> the last 3 PR reads failed"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// The only blocking card starts open only when it's alone; here there are two.
	if strings.Contains(body, "data-start-open") {
		t.Error("a card starts open with two blocking cards")
	}
	for _, want := range []string{"Workers run unsandboxed, as your OS user with your credentials.",
		`id="offline" hidden`, "Supervisor · last tick unknown"} {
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
		{"lapsed row, stale read", 0, facts(func(fs []Fact) { stale(fs); fs[4].Holds = false }), "PR green, PR read stale"},
		{"lapsed row, changes requested", 0, facts(func(fs []Fact) { fs[2].Holds = false }), "PR green, changes requested"},
		{"every fact holds, no row yet", -1, facts(nil), "PR green"},
	} {
		c := Card{Decision: Decision{Kind: supervisor.AttnMergeReady, Rec: tc.rec, RecBy: RecKernel, Facts: tc.facts}}
		if got := c.KindName(); got != tc.want {
			t.Errorf("%s: kind line %q, want %q", tc.name, got, tc.want)
		}
	}
	// The real facts today: nothing records a PR review, so the line never says ready.
	fs := mergeFacts(&supervisor.LaneView{}, prRead{head: "3f9c1e2a"})
	c := Card{Decision: Decision{Kind: supervisor.AttnMergeReady, Rec: 0, RecBy: RecKernel, Facts: fs}}
	if got := c.KindName(); got != "PR green, no PR review on this head" {
		t.Errorf("today's merge facts read %q", got)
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
		ReadAt: now - 60}); err != nil {
		t.Fatal(err)
	}
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	body := r.page("/")
	for _, want := range []string{`<span class="ok">✓</span> CI is green on 3f9c1e2`,
		`<span class="no">✗</span> the forge hasn't said whether 3f9c1e2 merges`} {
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
		`Lane actions queue until one starts. <a href="/admin#supervisor">Supervisor</a>`,
		`<li id="tick" data-live data-state="none" class="warn"><span class="dot warn"></span><span>No supervisor · last tick <span`,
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
	if !strings.Contains(body, "Nothing waits on you.") || strings.Contains(body, `class="group"`) ||
		strings.Contains(body, `class="count`) {
		t.Errorf("empty page:\n%s", body)
	}
}

// One blocking card starts open, since it's the only thing holding a lane up.
func TestOnlyBlockingCardStartsOpen(t *testing.T) {
	f := newFixture(t)
	asker(t, f.s, "one")
	r := newRig(t)
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	if body := r.page("/"); strings.Count(body, "data-start-open") != 1 {
		t.Errorf("the only blocking card doesn't start open:\n%s", body)
	}
}

// The status panel's busy count is live even before the first snapshot, so
// a refetch has an element to swap it into.
func TestBusyBeforeFirstSnapshot(t *testing.T) {
	r := newRig(t)
	body := r.page("/")
	if !strings.Contains(body, `<li class="plain" id="busy" data-live></li>`) {
		t.Errorf("no empty busy element before the first snapshot:\n%s", body)
	}
	r.srv.live.snap = &Snapshot{Now: now, Busy: 2}
	if body := r.page("/"); !strings.Contains(body, `id="busy" data-live>2 lanes moving</li>`) {
		t.Errorf("busy count:\n%s", body)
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

func TestSegs(t *testing.T) {
	for _, tc := range []struct {
		b    Bar
		conf bool
		want string
	}{
		{Bar{Level: High}, false, "hi"}, {Bar{Level: High}, true, "c-hi"}, {Bar{Level: Low}, true, "c-lo"},
		{Bar{Level: Medium}, false, "md"}, {Bar{Level: Unknown}, true, "unk"},
	} {
		if got := segs(tc.b, tc.conf); got != tc.want {
			t.Errorf("segs(%v, %v) = %q, want %q", tc.b.Level, tc.conf, got, tc.want)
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
		if len(groups) != 1 || len(groups[0].Cards) != 1 {
			t.Fatalf("%s: groups %+v", g, groups)
		}
		if got := groups[0].Cards[0].StartOpen; got != (g == GroupBlocking) {
			t.Errorf("%s: lone card StartOpen %v", g, got)
		}
	}
}

// A memory scope over budget has no lane: its card names the kind and the
// scope, never "Lane " with nothing after it.
func TestMemoryBudgetCard(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 8; i++ {
		if _, err := memory.Add(f.s.DB, now, memory.Note{Scope: memory.User,
			Text: strings.Repeat(string(rune('a'+i)), 900)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 15; i++ {
		if _, err := memory.Add(f.s.DB, now, memory.Note{Scope: memory.Repo, Repo: "github.com/o/r",
			Text: strings.Repeat(string(rune('a'+i)), 900)}); err != nil {
			t.Fatal(err)
		}
	}
	r := newRig(t)
	r.leader.Store(true)
	r.srv.Poll()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	body := r.page("/")
	title := regexp.MustCompile(`<h3 class="title" id="t-\d+">([^<]*)<`)
	var titles []string
	for _, m := range title.FindAllStringSubmatch(body, -1) {
		titles = append(titles, m[1])
	}
	if strings.Join(titles, "|") != "Your notes|github.com/o/r" && strings.Join(titles, "|") != "github.com/o/r|Your notes" {
		t.Fatalf("card titles %q", titles)
	}
	if n := strings.Count(body, `<div class="kind">Memory over budget ·`); n != 2 {
		t.Fatalf("%d memory_budget kind lines:\n%s", n, body)
	}
	if strings.Contains(body, "memory_budget ·") {
		t.Fatal("a card shows the raw kind")
	}
}

// A refetch swaps out every live element, so a stylesheet, style or script
// inside one is removed and loaded again, and the page flashes unstyled
// meanwhile. Every page body carries data-now, which a refetch reads for the
// header's age and the clock skew.
func TestLiveRegionsHoldNoAssets(t *testing.T) {
	r := pageRig(t, snapOf(boardCases()))
	open := regexp.MustCompile(`<([a-z]+)\b[^>]*\bdata-live\b[^>]*>`)
	for _, tab := range tabs {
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
// the stream, the tick and the lanes moving, the tabs, the footer with the
// boundary line and the host warning, and the captain placeholder. The
// boundary line sits only in the footer.
func TestShellOnEveryTab(t *testing.T) {
	r := pageRig(t, snapOf(boardCases()))
	r.leader.Store(true)
	r.srv.Poll()
	for _, tab := range tabs {
		body := r.page(tab.Path)
		for _, want := range []string{`<body class="has-rail"`, `<svg class="sprite" aria-hidden="true"`, `<symbol id="i-chat"`,
			`<header class="top">`, `<span class="logo" aria-hidden="true">ak</span>agent-kernel</span>`,
			`<details class="live"><summary><span class="dot off" id="dot"></span><span class="sr">Status. Open for details</span></summary>`,
			`<li id="stream"><span class="dot off"></span><span><span id="stream-w">Not live</span> · updated `,
			`<li id="tick" data-live`, `<li class="plain" id="busy" data-live>`,
			`<nav class="tabs" aria-label="Tabs" id="tabs" data-live>`,
			"<footer>\n<p>Workers run unsandboxed, as your OS user with your credentials. The kernel never merges, closes PRs or deletes remote branches. No button here does.</p>\n" +
				"<p>ak dash serves only this machine, but anyone with an account on it can reach the port. Don't run it on a shared host.</p>\n</footer>",
			`<aside class="captain" aria-label="Captain panel, a placeholder"><span class="tile violet"><svg class="i" aria-hidden="true"><use href="#i-chat"/></svg></span><span>Captain · coming later</span></aside>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q", tab.Path, want)
			}
		}
		if n := strings.Count(body, "Workers run unsandboxed"); n != 1 {
			t.Errorf("%s says the boundary line %d times, want once in the footer", tab.Path, n)
		}
		// The rail is inert: no control inside it.
		rail := body[strings.Index(body, `<aside class="captain"`):]
		rail = rail[:strings.Index(rail, "</aside>")]
		for _, tag := range []string{"<a ", "<button", "<input", "<details"} {
			if strings.Contains(rail, tag) {
				t.Errorf("%s: the captain placeholder holds %s", tab.Path, tag)
			}
		}
	}
	for _, p := range []string{"/login?t=x", "/nope-with-no-cookie"} {
		w := r.do(req{method: "GET", path: p, cookie: "-"})
		if body := w.Body.String(); !strings.Contains(body, "<footer>") || strings.Contains(body, `class="captain"`) {
			t.Errorf("GET %s: the footer without the rail:\n%s", p, body)
		}
	}
}

// The dot panel says the supervisor's state in each tick state, and the
// server renders the header dot amber for late, stuck and no supervisor,
// and hollow otherwise, since the stream isn't live until dash.js hears it.
func TestDotPanel(t *testing.T) {
	hb := func(age int64, ticked, stuck bool) *supervisor.Heartbeat {
		return &supervisor.Heartbeat{LastTick: now - age, Ticked: ticked, AgeSeconds: age, Limit: 60, Stuck: stuck}
	}
	for _, c := range []struct {
		name   string
		leader bool
		hb     *supervisor.Heartbeat
		tick   string
		dot    string
	}{
		{"in time", true, hb(2, true, false), `<li id="tick" data-live data-state=""><span class="dot"></span><span>Supervisor · last tick <span class="age" data-at="99998">2s</span> ago</span></li>`, "off"},
		{"late", true, hb(31, true, false), `<li id="tick" data-live data-state="late" class="warn"><span class="dot warn"></span><span>Supervisor · last tick <span class="age" data-at="99969">31s</span> ago</span></li>`, "warn"},
		{"stuck", true, hb(180, true, true), `<li id="tick" data-live data-state="stuck" class="warn"><span class="dot warn"></span><span>Supervisor stuck · last tick <span class="age" data-at="99820">3m</span> ago</span></li>`, "warn"},
		{"first tick", true, hb(8, false, false), `<li id="tick" data-live data-state=""><span class="dot"></span><span>Supervisor · started <span class="age" data-at="99992">8s</span> ago, no tick yet</span></li>`, "off"},
		{"no heartbeat", true, nil, `<li id="tick" data-live data-state="unknown"><span class="dot off"></span><span>Supervisor · last tick unknown</span></li>`, "off"},
		{"no supervisor", false, hb(540, true, true), `<li id="tick" data-live data-state="none" class="warn"><span class="dot warn"></span><span>No supervisor · last tick <span class="age" data-at="99460">9m</span> ago</span></li>`, "warn"},
	} {
		r := pageRig(t, &Snapshot{Now: now, Heartbeat: c.hb, Busy: 3})
		r.clock = time.Unix(now, 0)
		r.leader.Store(c.leader)
		r.srv.Poll()
		body := r.page("/")
		for _, want := range []string{c.tick, `<span class="dot ` + c.dot + `" id="dot">`, `<li class="plain" id="busy" data-live>3 lanes moving</li>`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the panel lacks %s", c.name, want)
			}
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
