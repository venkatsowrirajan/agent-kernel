package dash

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// boardCase is one lane, with what the snapshot says beside it, and where
// it must land.
type boardCase struct {
	name  string
	v     *supervisor.LaneView
	items []supervisor.AttentionItem
	pr    string // the latest PR read's state, "" for no read
	col   string
	quiet bool // its badge is grey
}

func prRecord(id, state string) *store.ForgePR {
	return &store.ForgePR{LaneID: id, Status: fmt.Sprintf(`{"state":%q}`, state), ReadAt: now - 60, PolledAt: now - 60}
}

func boardCases() []boardCase {
	v := func(id string, s lane.State, f func(*supervisor.LaneView)) *supervisor.LaneView {
		return view(id, s, func(v *supervisor.LaneView) {
			v.Repo, v.Title, v.UpdatedAt, v.CurrentRunID = "r", "lane "+id, now-100, 7
			if f != nil {
				f(v)
			}
		})
	}
	stalled := v("lchk", lane.Verifying, nil)
	follows := v("lrep", lane.Following, nil)
	failed := v("lfail", lane.Failed, func(v *supervisor.LaneView) { v.OutcomeReason = "checks failed 3 times" })
	return []boardCase{
		{name: "a closed lane whose PR merged", v: v("lmrg", lane.Closed, func(v *supervisor.LaneView) { v.FollowEnd = "merged" }),
			col: ColMerged},
		{name: "a verifying lane with a dead kernel.checked", v: stalled, col: ColBlocked,
			items: []supervisor.AttentionItem{{Kind: supervisor.AttnDead, Lane: stalled,
				Event: &store.Event{ID: 1, LaneID: "lchk", RunID: 7, Type: "kernel.checked"}}}},
		{name: "a following lane with a dead review-thread reply", v: follows, col: ColPR, quiet: true,
			items: []supervisor.AttentionItem{{Kind: supervisor.AttnDead, Lane: follows,
				Event: &store.Event{ID: 2, LaneID: "lrep", RunID: 7, Type: "kernel.thread_reply"}}}},
		{name: "a lane you paused", v: v("lpau", lane.Parked, func(v *supervisor.LaneView) { v.ParkedReason = lane.ReasonPaused }),
			col: ColStopped},
		{name: "a failed lane", v: failed, col: ColStopped, quiet: true,
			items: []supervisor.AttentionItem{{Kind: supervisor.AttnFailed, Lane: failed}}},
		{name: "a cancelled lane", v: v("lcan", lane.Cancelled, nil), col: ColStopped},
		{name: "a lane whose question the judge holds", v: v("lheld", lane.Parked, func(v *supervisor.LaneView) {
			v.ParkedReason, v.Questions = lane.ReasonDecision, []store.Decision{{ID: 3, HeldUntil: now + 60}}
		}), col: ColReview},
		{name: "a verifying lane at its review step", v: v("lrev", lane.Verifying, func(v *supervisor.LaneView) { v.VerifyStep = "review" }),
			col: ColReview},
		{name: "a verifying lane at its checks", v: v("lck2", lane.Verifying, func(v *supervisor.LaneView) { v.VerifyStep = "checks" }),
			col: ColChecks},
		{name: "a running lane", v: v("lrun", lane.Running, nil), col: ColRunning},
		{name: "a queued lane", v: v("lque", lane.Queued, nil), col: ColQueued},
		// With follow off on a judge.forge repo, the PR read places a done lane.
		{name: "a done lane whose PR is open", v: v("lopen", lane.Done, func(v *supervisor.LaneView) { v.Follow = "off" }),
			pr: "OPEN", col: ColPR},
		{name: "a done lane whose PR read says merged", v: v("ldm", lane.Done, func(v *supervisor.LaneView) {
			v.Follow, v.WorktreeState = "off", "present"
		}), pr: "MERGED", col: ColMerged},
		// Without judge.forge nothing reads the PR, so the lane state places it.
		{name: "a done lane nobody reads, with its worktree", v: v("ldw", lane.Done, func(v *supervisor.LaneView) {
			v.Follow, v.WorktreeState, v.PRURL = "off", "present", "https://example.invalid/pr/1"
		}), col: ColStopped},
		{name: "a done lane nobody reads, without a worktree", v: v("ldn", lane.Done, func(v *supervisor.LaneView) {
			v.Follow, v.WorktreeState = "off", "removed"
		}), col: ""},
		{name: "another closed lane", v: v("lcls", lane.Closed, nil), col: ""},
	}
}

// snapOf makes a snapshot of the cases, with one decision card per item.
func snapOf(cs []boardCase) *Snapshot {
	snap := &Snapshot{Now: now, PRs: map[string]*store.ForgePR{}}
	for _, c := range cs {
		snap.Lanes = append(snap.Lanes, *c.v)
		snap.Items = append(snap.Items, c.items...)
		for _, it := range c.items {
			snap.Decisions = append(snap.Decisions, Decision{Key: it.Kind + ":" + c.v.ID, Kind: it.Kind, Lane: c.v.ID,
				Group: supervisor.GroupOf(it)})
		}
		if c.pr != "" {
			snap.PRs[c.v.ID] = prRecord(c.v.ID, c.pr)
		}
	}
	return snap
}

func TestBoardColumns(t *testing.T) {
	cs := boardCases()
	snap := snapOf(cs)
	for i, c := range cs {
		card := laneCard(snap, &snap.Lanes[i], nil, true)
		if card.Col != c.col {
			t.Errorf("%s: column %q, want %q", c.name, card.Col, c.col)
		}
		if len(c.items) > 0 && (card.Badge == nil || card.Badge.Blocking == c.quiet) {
			t.Errorf("%s: badge %+v, want quiet=%v", c.name, card.Badge, c.quiet)
		}
	}
}

// Every lane lands in exactly one column or the folded list, a review lane
// shows inside the card it serves, and Merged keeps the newest 20.
func TestBoardPlacesEveryLaneOnce(t *testing.T) {
	cs := boardCases()
	for i := range 25 {
		id := fmt.Sprintf("lm%02d", i)
		cs = append(cs, boardCase{v: view(id, lane.Closed, func(v *supervisor.LaneView) {
			v.FollowEnd, v.UpdatedAt = "merged", now-int64(i)
		})})
	}
	snap := snapOf(cs)
	snap.Lanes = append(snap.Lanes, *view("lrv", lane.Running, func(v *supervisor.LaneView) { v.ReviewOf = "lrev" }),
		*view("lrvc", lane.Closed, func(v *supervisor.LaneView) { v.ReviewOf = "lrev" }))
	b := board(snap, true, "", "")
	seen := map[string]int{}
	for _, col := range b.Columns {
		for _, c := range col.Cards {
			seen[c.V.ID]++
			if c.V.ID == "lrev" && (len(c.Serves) != 1 || c.Serves[0].ID != "lrv") {
				t.Errorf("the reviewed lane's card serves %v", c.Serves)
			}
		}
		if col.Key != ColMerged {
			continue
		}
		var ids []string
		for _, c := range col.Cards {
			ids = append(ids, c.V.ID)
		}
		var want []string
		for i := range MergedShown {
			want = append(want, fmt.Sprintf("lm%02d", i))
		}
		if !slices.Equal(ids, want) {
			t.Errorf("merged holds %v, want the newest %d first: %v", ids, MergedShown, want)
		}
	}
	for _, c := range b.Folded {
		seen[c.V.ID]++
	}
	for _, c := range cs {
		if seen[c.v.ID] != 1 {
			t.Errorf("lane %s shows %d times", c.v.ID, seen[c.v.ID])
		}
	}
	if seen["lrv"]+seen["lrvc"] != 0 {
		t.Error("a review lane has a card of its own")
	}
	if got := b.Columns[0].Key; got != ColBlocked {
		t.Errorf("the first column in reading order is %s", got)
	}
	if f := board(snap, true, "nope", ""); len(f.Folded) != 0 || len(f.Columns[1].Cards) != 0 {
		t.Error("the repo filter keeps another repo's lanes")
	}
	if f := board(snap, true, "", "nope"); len(f.Folded) != 0 || len(f.Columns[1].Cards) != 0 {
		t.Error("the agent filter keeps another agent's lanes")
	}
}

// A blocking card on a review or judge lane counts toward the card of the
// lane it serves, since the served lane has no card of its own.
func TestBoardCountsServedLanes(t *testing.T) {
	parent := view("lp", lane.Verifying, func(v *supervisor.LaneView) { v.VerifyStep = "review" })
	rev := view("lpr", lane.Running, func(v *supervisor.LaneView) { v.ReviewOf, v.CurrentRunID = "lp", 4 })
	snap := snapOf([]boardCase{{v: parent}, {v: rev, items: []supervisor.AttentionItem{{Kind: supervisor.AttnDead,
		Lane: rev, Event: &store.Event{ID: 9, LaneID: "lpr", RunID: 4, Type: "kernel.run_exited"}}}}})
	b := board(snap, true, "", "")
	blocked := b.Columns[0].Cards
	if len(blocked) != 1 || blocked[0].V.ID != "lp" || blocked[0].Badge == nil || !blocked[0].Badge.Blocking ||
		blocked[0].Badge.N != 1 {
		t.Fatalf("blocked on you holds %+v, want lane lp with a red badge", blocked)
	}
}

// Any card in the Blocking a lane group puts the lane under Blocked on you
// and makes it yours, with the supervisor up or down, so the column and the
// owes line never disagree.
func TestBlockedLanesOweYou(t *testing.T) {
	silent := view("lsil", lane.Running, func(v *supervisor.LaneView) {
		v.Run = &store.Run{Phase: store.PhaseLive, Busy: "busy", LastActivityAt: now - 2400, LastHookAt: now - 2400}
		v.Activity = supervisor.Activity(v.Run, now, stale)
	})
	relaunch := view("lrw", lane.Queued, func(v *supervisor.LaneView) {
		v.CurrentRunID, v.RelaunchWait, v.Activity = 3, "waiting for the usage limit", "waiting for the usage limit"
	})
	judged := view("ljv", lane.Verifying, func(v *supervisor.LaneView) { v.VerifyStep = "checks" })
	unread := view("lur", lane.Running, func(v *supervisor.LaneView) {
		v.Run = &store.Run{Phase: store.PhaseLive, Busy: "busy", LastActivityAt: now - 5, LastHookAt: now - 5}
		v.Unread = []store.Message{{Seq: 1, GaveUpAt: now - 60}}
	})
	cases := []struct {
		v    *supervisor.LaneView
		kind string
		why  string
	}{
		{silent, supervisor.AttnSilent, "worker gone quiet"},
		{relaunch, supervisor.AttnSilent, "worker gone quiet"},
		{judged, supervisor.AttnJudge, "judge verdict"},
		{unread, supervisor.AttnUnread, "unread message"},
	}
	for _, c := range cases {
		snap := snapOf([]boardCase{{v: c.v, items: []supervisor.AttentionItem{{Kind: c.kind, Lane: c.v}}}})
		for _, up := range []bool{true, false} {
			card := laneCard(snap, &snap.Lanes[0], nil, up)
			if card.Col != ColBlocked || card.Owe != (Owe{OwesYou, c.why}) {
				t.Errorf("%s (%s), supervisor up %v: column %q, owes %+v", c.v.ID, c.kind, up, card.Col, card.Owe)
			}
		}
	}
}

// A card's age is its state word and how long it's been there. With no
// supervisor, a running lane's age stops at the last tick.
func TestCardAge(t *testing.T) {
	paused := view("lpa", lane.Parked, func(v *supervisor.LaneView) { v.ParkedReason, v.UpdatedAt = lane.ReasonPaused, now-120 })
	run := view("lru", lane.Running, func(v *supervisor.LaneView) { v.UpdatedAt = now - 600 })
	snap := snapOf([]boardCase{{v: paused}, {v: run}})
	snap.Heartbeat = &supervisor.Heartbeat{LastTick: now - 300}
	if c := laneCard(snap, &snap.Lanes[0], nil, true); c.Age != "paused 2m" {
		t.Errorf("a paused lane's age reads %q", c.Age)
	}
	if c := laneCard(snap, &snap.Lanes[1], nil, false); c.Age != "running 5m" || !c.Frozen {
		t.Errorf("with no supervisor a running lane's age reads %q, frozen %v", c.Age, c.Frozen)
	}
	if c := laneCard(snap, &snap.Lanes[1], nil, true); c.Age != "running 10m" || c.Frozen {
		t.Errorf("a running lane's age reads %q, frozen %v", c.Age, c.Frozen)
	}
}

// The live refresh fetches the page with its query, so a filtered board
// stays filtered.
func TestLiveRefreshKeepsFilters(t *testing.T) {
	js, err := os.ReadFile("static/dash.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), "fetch(location.pathname + location.search,") {
		t.Error("dash.js refetches the page without its query, which drops the board's filters")
	}
	body := pageRig(t, snapOf(boardCases())).page("/lanes?repo=r&agent=nope")
	if !strings.Contains(body, `href="?repo=r&amp;agent=nope" aria-current="true">r</a>`) ||
		strings.Contains(body, "lane lque") {
		t.Errorf("the filtered board doesn't keep its filters:\n%s", body)
	}
}

func pageRig(t *testing.T, snap *Snapshot) *rig {
	t.Helper()
	r := newRig(t)
	r.srv.live.snap = snap
	return r
}

// The board renders every word a worker or repo wrote escaped. A badge
// link percent-encodes the colon in its anchor, which browsers decode
// before they look for the id.
func TestBoardPageEscapes(t *testing.T) {
	hostile := "<script>alert(1)</script>"
	cs := boardCases()
	cs[0].v.Title, cs[0].v.Repo, cs[0].v.Harness = hostile, hostile, hostile
	r := pageRig(t, snapOf(cs))
	body := r.page("/lanes")
	if strings.Contains(body, "<script>alert") || !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("worker text isn't escaped:\n%s", body)
	}
	for _, c := range boardCols {
		if !strings.Contains(body, `class="col c-`+c.Key+` `+c.Tone+`"`) {
			t.Errorf("the board lacks column %s", c.Key)
		}
	}
	if i, j := strings.Index(body, "c-blocked"), strings.Index(body, "c-queued"); i < 0 || i > j {
		t.Error("Blocked on you doesn't come first in reading order")
	}
	if !strings.Contains(body, `href="/#dead%3alchk"`) {
		t.Errorf("the blocked lane's badge doesn't link its card:\n%s", body)
	}
}

// The board wraps into a grid in reading order, two across from 641 px and
// four from 1000 px, and nothing in it scrolls sideways or places a column
// out of that order.
func TestLanesCSSKeepsThePageNarrow(t *testing.T) {
	css, err := os.ReadFile("static/lanes.css")
	if err != nil {
		t.Fatal(err)
	}
	s := string(css)
	for _, want := range []string{
		".board { display: grid; grid-template-columns: minmax(0, 1fr);",
		"@media (min-width: 641px) { .board { grid-template-columns: repeat(2, minmax(0, 1fr)); } }",
		"@media (min-width: 1000px) { .board { grid-template-columns: repeat(4, minmax(0, 1fr)); } }",
		"overflow-wrap: anywhere", "min-height: 44px",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("lanes.css lacks %q", want)
		}
	}
	for _, bad := range []string{`overflow-x`, `\.(col|c-[a-z]+)\b[^{]*\{[^}]*grid-(column|row)`, `[{;\s]order\s*:`} {
		if m := regexp.MustCompile(bad).FindString(s); m != "" {
			t.Errorf("lanes.css has %q, which scrolls the board or moves a column out of reading order", m)
		}
	}
}

// Every card has the stage, tone and icon its column and state give it.
func TestCardStageToneIcon(t *testing.T) {
	want := map[string]struct {
		stage      int
		tone, icon string
	}{
		"lmrg":  {6, "green", "spark"},
		"lchk":  {3, "red", "bolt"},
		"lrep":  {5, "violet", "pr"},
		"lpau":  {2, "grey", "pause"},
		"lfail": {2, "grey", "x"},
		"lcan":  {2, "grey", "x"},
		"lheld": {4, "purple", "eye"},
		"lrev":  {4, "purple", "eye"},
		"lck2":  {3, "teal", "shield"},
		"lrun":  {2, "blue", "play"},
		"lque":  {1, "grey", "clock"},
		"lopen": {5, "violet", "pr"},
		"ldm":   {6, "green", "spark"},
		"ldw":   {4, "grey", "check"},
		"ldn":   {4, "grey", "check"},
		"lcls":  {4, "grey", "check"},
		// More states than boardCases holds.
		"lask":  {2, "red", "help"},
		"lidle": {2, "amber", "pause"},
		"lwait": {2, "blue", "clock"},
		"lbad":  {5, "amber", "pr"},
		"lmr":   {5, "green", "merge"},
		"lfv":   {3, "grey", "x"},
	}
	cs := boardCases()
	ask := view("lask", lane.Parked, func(v *supervisor.LaneView) {
		v.ParkedReason, v.Questions = lane.ReasonDecision, []store.Decision{{ID: 4}}
	})
	merge := view("lmr", lane.Following, nil)
	cs = append(cs,
		boardCase{v: ask, items: []supervisor.AttentionItem{{Kind: supervisor.AttnQuestion, Lane: ask}}},
		boardCase{v: view("lidle", lane.Running, func(v *supervisor.LaneView) {
			v.Run = &store.Run{Phase: store.PhaseLive, Busy: "idle", LastHookAt: now - 720}
		})},
		boardCase{v: view("lwait", lane.Running, func(v *supervisor.LaneView) {
			v.Run = &store.Run{Phase: store.PhaseLive, Busy: "busy", WaitUntil: now + 600}
		})},
		boardCase{v: view("lbad", lane.Following, nil), pr: "OPEN"},
		boardCase{v: merge, items: []supervisor.AttentionItem{{Kind: supervisor.AttnMergeReady, Lane: merge}}},
		boardCase{v: view("lfv", lane.Failed, func(v *supervisor.LaneView) { v.VerifyAttempts = 3 })},
	)
	snap := snapOf(cs)
	snap.PRs["lbad"].LastError, snap.PRs["lbad"].PolledAt = "gh: 502", now-30
	for i := range snap.Lanes {
		c := laneCard(snap, &snap.Lanes[i], nil, true)
		w, ok := want[c.V.ID]
		if !ok {
			t.Errorf("no expectation for %s", c.V.ID)
			continue
		}
		if c.Stage() != w.stage || c.Tone() != w.tone || c.Icon() != w.icon {
			t.Errorf("%s in %q: stage %d, tone %s, icon %s; want %d, %s, %s", c.V.ID, c.Col, c.Stage(), c.Tone(), c.Icon(),
				w.stage, w.tone, w.icon)
		}
		if c.Chip() != c.Owe.Who {
			t.Errorf("%s: chip %q, owes %q", c.V.ID, c.Chip(), c.Owe.Who)
		}
		switch c.V.ID {
		case "lbad":
			if c.Status() != "PR read failed 30s ago" || !c.Warn() {
				t.Errorf("a failed PR read: status %q, warn %v", c.Status(), c.Warn())
			}
		case "lidle":
			if !c.Warn() || c.Status() != c.Owe.Why {
				t.Errorf("an idle lane: status %q, warn %v", c.Status(), c.Warn())
			}
		default:
			if c.Warn() || c.Status() != c.Owe.Why {
				t.Errorf("%s: status %q, warn %v", c.V.ID, c.Status(), c.Warn())
			}
		}
	}
	for _, col := range board(snap, true, "", "").Columns {
		for _, c := range boardCols {
			if c.Key == col.Key && (col.Tone != c.Tone || col.Icon != c.Icon || col.Empty == "") {
				t.Errorf("column %s: tone %s, icon %s, empty %q", col.Key, col.Tone, col.Icon, col.Empty)
			}
		}
	}
}

// The hello line counts the board's lanes, those that move without you
// and those blocked on you, and the filter button names the filters on.
func TestBoardHello(t *testing.T) {
	b := board(snapOf(boardCases()), true, "", "")
	// 14 on the board: lck2, lrun, lque, lrev and lheld move, and lchk,
	// lpau, lfail, lcan, ldm, ldw and lopen owe you.
	if got := b.Hello(); got != "14 lanes, 5 of them moving. 7 need you." {
		t.Errorf("hello %q", got)
	}
	if got := (&Board{}).Hello(); got != "No lanes on the board." {
		t.Errorf("empty hello %q", got)
	}
	one := board(snapOf([]boardCase{{v: view("lq", lane.Queued, nil)}}), true, "", "")
	if got := one.Hello(); got != "1 lane, 1 of them moving. Nothing needs you." {
		t.Errorf("one lane's hello %q", got)
	}
	for _, c := range []struct{ repo, agent, want string }{
		{"", "", "All repos · All agents"}, {"r", "", "r · All agents"}, {"", "codex", "All repos · codex"},
	} {
		if got := (&Board{Repo: c.repo, Agent: c.agent}).FilterName(); got != c.want {
			t.Errorf("filters %q %q read %q, want %q", c.repo, c.agent, got, c.want)
		}
	}
}

// The Landed note names the merged lane that closed last within the
// window, only if it's on the board.
func TestBoardLanded(t *testing.T) {
	merged := func(id string) *supervisor.LaneView {
		return view(id, lane.Closed, func(v *supervisor.LaneView) { v.FollowEnd, v.Title = "merged", "lane "+id })
	}
	snap := snapOf([]boardCase{{v: merged("lold")}, {v: merged("lnew")}, {v: merged("lgone")},
		{v: view("lshut", lane.Closed, nil)}})
	snap.Closed = map[string]int64{"lold": now - 7200, "lnew": now - 600, "lgone": now - LandedWindow - 1, "lshut": now}
	b := board(snap, true, "", "")
	if b.Landed == nil || b.Landed.Card.V.ID != "lnew" || b.Landed.At != now-600 {
		t.Fatalf("landed %+v, want lnew", b.Landed)
	}
	if b := board(snap, true, "", "nope"); b.Landed != nil {
		t.Errorf("a filtered-out lane landed: %+v", b.Landed)
	}
	delete(snap.Closed, "lnew")
	delete(snap.Closed, "lold")
	if b := board(snap, true, "", ""); b.Landed != nil {
		t.Errorf("a lane that closed a day ago landed: %+v", b.Landed)
	}
}

// board adds to the demo the lanes its board lacks: two running, one of
// them idle, a queued one, one in review with its judge, a paused one, a
// merged one that closed an hour ago and one that closed unmerged.
func (f *fixture) board() {
	f.t.Helper()
	db := f.s.DB
	at := func(title, repo, harness string, ago int64) func(*store.Lane) {
		return func(l *store.Lane) { l.Title, l.Repo, l.Harness, l.UpdatedAt = title, repo, harness, now-ago }
	}
	busy := f.lane(db, "l8be401", string(lane.Running), at("Show cost from Claude transcripts", "/src/agent-kernel", "claude", 1440))
	f.run(busy, "busy", now-6)
	idle := f.lane(db, "l9e0b2d", string(lane.Running), at("Trim the brief's memory section", "/src/agent-kernel", "copilot", 3120))
	f.run(idle, "idle", now-720)
	f.lane(db, "l5e09b1", string(lane.Queued), at("Accept a named tunnel host in ak dash", "/src/agent-kernel", "claude", 180))
	judged := f.lane(db, "l85e2a7", string(lane.Verifying), func(l *store.Lane) {
		at("Split the ingest job by region", "/src/data-pipelines", "codex", 360)(l)
		l.VerifyStep = "judge"
	})
	f.lane(db, "lb04e61", string(lane.Running), func(l *store.Lane) {
		at("Judge l85e2a7", "/src/data-pipelines", "claude", 120)(l)
		l.JudgeOf = judged.ID
	})
	f.lane(db, "l4f1a9c", string(lane.Parked), func(l *store.Lane) {
		at("Drop the legacy notifier", "/src/agent-kernel", "claude", 86400)(l)
		l.ParkedReason = lane.ReasonPaused
	})
	merged := f.lane(db, "l3e7c02", string(lane.Closed), func(l *store.Lane) {
		at("Give lane checks a short private TMPDIR", "/src/agent-kernel", "claude", 3600)(l)
		l.FollowEnd, l.PRURL = "merged", "https://github.com/o/r/pull/281"
	})
	f.moved(merged.ID, "done", "closed", now-3600)
	failing := f.lane(db, "l8a31f0", string(lane.Following), func(l *store.Lane) {
		at("Name tmux sockets per home", "/src/agent-kernel", "copilot", 7200)(l)
		l.PRURL = "https://github.com/o/r/pull/283"
	})
	if err := store.SaveForgePR(db, &store.ForgePR{LaneID: failing.ID, PRURL: failing.PRURL, Status: `{"state":"OPEN"}`,
		ReadAt: now - 3600, PolledAt: now - 1500, Failures: 2, LastError: "gh: HTTP 502"}); err != nil {
		f.t.Fatal(err)
	}
	f.lane(db, "l9c3e11", string(lane.Closed), func(l *store.Lane) {
		at("Check git-lfs before checkout", "/src/yolo", "copilot", 90000)(l)
		l.FollowEnd = "closed"
	})
	f.schedules()
}

// boardRig serves the demo store with the board's extra lanes.
func boardRig(t *testing.T, leader bool) *rig {
	t.Helper()
	f := newFixture(t)
	f.demo()
	f.board()
	r := newRig(t)
	r.leader.Store(leader)
	r.srv.Poll()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	return r
}

// The snapshot reads when each lane closed from its last move, only for
// lanes updated within the Landed window.
func TestSnapshotClosed(t *testing.T) {
	f := newFixture(t)
	f.board()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(snap.Closed); got != fmt.Sprintf("map[l3e7c02:%d]", now-3600) {
		t.Errorf("closed times %s", got)
	}
}

// laneCards cuts a Lanes page into its cards by id.
func laneCards(t *testing.T, body string) map[string]string {
	t.Helper()
	cards := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)<article class="card [^"]*" id="([^"]+)">.*?</article>`).FindAllStringSubmatch(body, -1) {
		cards[m[1]] = m[0]
	}
	return cards
}

// The Lanes page shows each fact the v2 facts table puts on it, and every
// fact the v1 page showed: the hello line, the filters behind a button
// named for them, column names and counts with warm empty lines, each
// card's face (tile, chip, status line, progress, amber dot) and its open
// rows (Lane, Repo, Agent, State, Next move, PR, Served by), the decision
// badge, the Landed note and the folded list with its ak show hint.
func TestLanesPage(t *testing.T) {
	r := boardRig(t, true)
	body := r.page("/lanes")
	for _, want := range []string{
		`<p class="hello">13 lanes, 4 of them moving. 6 need you.</p>`,
		`<details class="filters aside" id="filters"><summary class="btn calm">All repos · All agents</summary>`,
		`<a class="chip" href="?agent=" aria-current="true">All</a>`,
		`<a class="chip" href="?repo=%2fsrc%2fyolo&amp;agent=">/src/yolo</a>`,
		`<a class="chip" href="?repo=&amp;agent=codex">codex</a>`,
		`<section class="col c-blocked red" aria-labelledby="h-blocked"><h2 id="h-blocked"><svg class="i" aria-hidden="true"><use href="#i-alert"/></svg>Blocked on you <span class="count">2<span class="sr"> lanes</span></span></h2>`,
		`Checks <span class="count calm">0<span class="sr"> lanes</span></span>`,
		`<p class="empty"><svg class="i" aria-hidden="true"><use href="#i-check"/></svg>Nothing in checks right now.</p>`,
		`<div class="toast" id="landed" data-lane="l3e7c02">`,
		`<b>Landed!</b> PR #281, Give lane checks a short private TMPDIR, merged <span class="age" data-at="` + fmt.Sprint(now-3600) + `">1h</span> ago.`,
		`<details class="folded" id="folded"><summary>Other closed and done lanes (1)</summary>`,
		`<span class="id">l9c3e11</span><span>Check git-lfs before checkout</span><span class="small">/src/yolo · closed 25h · closed, PR closed unmerged</span>`,
		"Older closed lanes aren't listed here. <code>ak show</code> prints one by its id.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if n := strings.Count(body, `id="landed"`); n != 1 {
		t.Errorf("%d Landed notes", n)
	}
	cards := laneCards(t, body)
	for id, wants := range map[string][]string{
		"l532ed4": {`class="card red prog p2"`, `<use href="#i-help"/>`, `<span class="chip-s">you</span>open question</span>`,
			`<dt>Lane</dt><dd><span class="id">l532ed4</span></dd><dt>Repo</dt><dd>/src/data-pipelines</dd><dt>Agent</dt><dd>claude</dd>`,
			`<dt>State</dt><dd>parked `, `<dt>Next move</dt><dd>you: open question</dd>`,
			`<dt>PR</dt><dd><a href="https://github.com/o/r/pull/12119" target="_blank" rel="noopener noreferrer">PR #12119</a> OPEN · read 1m ago</dd>`,
			`<div class="act"><a class="btn you" href="/#question%3a`},
		"l1b7c35": {`class="card red prog p3"`, `<use href="#i-bolt"/>`,
			`<dt>Next move</dt><dd>you: dead event: the check result can&#39;t be applied</dd>`, `<dt>PR</dt><dd>none</dd>`},
		"l2bfefd": {`class="card violet prog p5"`, `<a class="btn calm" href="/#review%3al2bfefd%3a`, `>2 decisions</a>`},
		"l8a31f0": {`class="card amber prog p5"`, `<span class="dot warn"></span><span class="chip-s">GitHub</span>PR read failed 25m ago</span>`,
			`<dt>PR</dt><dd><a href="https://github.com/o/r/pull/283" target="_blank" rel="noopener noreferrer">PR #283</a> · <span class="warn"><span class="dot warn"></span>read failed 25m ago</span></dd>`},
		"l493cdf": {`class="card green prog p5"`, `<use href="#i-merge"/>`, `<span class="chip-s">you</span>`},
		"l9e0b2d": {`class="card amber prog p2"`, `<use href="#i-pause"/>`, `<span class="dot warn"></span><span class="chip-s">kernel</span>`,
			`<dt>State</dt><dd>running 52m · <span class="warn">idle 720s, nudged 1</span></dd>`},
		"l8be401": {`class="card blue prog p2"`, `<span class="chip-s">worker</span>busy · hook 6s ago</span>`},
		"l85e2a7": {`class="card purple prog p4"`, `<span class="chip-s">kernel</span>waiting on the judge</span>`,
			`<dt>Served by</dt><dd>Judge lane <span class="id">lb04e61</span> · running</dd>`},
		"l5e09b1": {`class="card grey prog p1"`, `<use href="#i-clock"/>`},
		"l4f1a9c": {`class="card grey prog p2"`, `<use href="#i-pause"/>`, `you: you paused it`},
		"l2d6e7f": {`class="card grey prog p2"`, `<use href="#i-x"/>`},
		"l6b2d18": {`class="card grey prog p4"`, `<use href="#i-check"/>`, `you: done, worktree still present`},
		"l3e7c02": {`class="card green prog p6"`, `<use href="#i-spark"/>`, `<span class="chip-s">nobody</span>closed after the merge`,
			`<a href="https://github.com/o/r/pull/281" target="_blank" rel="noopener noreferrer">PR #281</a>, no read yet`},
	} {
		c := cards[id]
		if c == "" {
			t.Errorf("no card for %s", id)
			continue
		}
		for _, want := range wants {
			if !strings.Contains(c, want) {
				t.Errorf("%s lacks %s:\n%s", id, want, c)
			}
		}
	}
	sched := body[strings.Index(body, `<h3 class="sched-h">`):]
	sched = sched[:strings.Index(sched, "</section>")]
	if want := `<h3 class="sched-h">Scheduled</h3>
<ul class="list sched"><li><span class="name">Morning digest</span> <span class="small">daily 08:00 · next Fri 2 Jan 08:00 EST</span></li>` +
		`<li><span class="name">schedule 2</span> <span class="small">mon 09:00 · paused</span></li></ul>`; sched != want {
		t.Errorf("the Scheduled list:\n%s\nwant:\n%s", sched, want)
	}
	if strings.Contains(r.page("/lanes?repo=/src/yolo"), `<h3 class="sched-h">`) {
		t.Error("another repo's filter lists the schedules")
	}
	if len(cards) != 13 {
		t.Errorf("%d cards, want 13", len(cards))
	}
	for id, c := range cards {
		for _, row := range []string{"Lane", "Repo", "Agent", "State", "Next move", "PR"} {
			if !strings.Contains(c, "<dt>"+row+"</dt>") {
				t.Errorf("%s has no %s row", id, row)
			}
		}
		if strings.Contains(c, "<button") {
			t.Errorf("%s has a button, which no lane action backs yet", id)
		}
	}

	// With no supervisor, a running lane's age stops at the last tick and says so.
	r = boardRig(t, false)
	r.srv.live.snap.Heartbeat = &supervisor.Heartbeat{LastTick: now - 300}
	if c := laneCards(t, r.page("/lanes"))["l8be401"]; !strings.Contains(c, " when the supervisor stopped</dd>") {
		t.Errorf("a running lane with no supervisor:\n%s", c)
	}
	if body := r.page("/lanes?repo=/src/yolo&agent=copilot"); !strings.Contains(body,
		`<summary class="btn calm">/src/yolo · copilot</summary>`) || strings.Contains(body, `id="landed"`) {
		t.Errorf("the filtered page's button or Landed note:\n%s", body)
	}
}

// Review follow-ups: the hello line counts every lane that owes you, a
// blocked card keeps its reason when its PR read fails too, a lane the
// kernel parked on its PR shows the PR stage, and a PR the kernel can't
// link still has its name in the PR row.
func TestCardFaceEdges(t *testing.T) {
	ask := view("lask", lane.Parked, func(v *supervisor.LaneView) {
		v.ParkedReason, v.Questions = lane.ReasonDecision, []store.Decision{{ID: 4}}
	})
	merge := view("lmr", lane.Following, nil)
	cs := []boardCase{
		{v: ask, items: []supervisor.AttentionItem{{Kind: supervisor.AttnQuestion, Lane: ask}}, pr: "OPEN"},
		{v: merge, items: []supervisor.AttentionItem{{Kind: supervisor.AttnMergeReady, Lane: merge}}},
		{v: view("lfail", lane.Failed, nil)},
		{v: view("lfol", lane.Parked, func(v *supervisor.LaneView) { v.ParkedReason = lane.ReasonFollow })},
		{v: view("lstl", lane.Parked, func(v *supervisor.LaneView) { v.ParkedReason, v.VerifyAttempts = lane.ReasonStale, 2 })},
		{v: view("lgit", lane.Done, func(v *supervisor.LaneView) {
			v.Follow, v.WorktreeState, v.PRURL = "off", "present", "git@example.invalid:o/r/pull/7"
		})},
	}
	snap := snapOf(cs)
	snap.PRs["lask"].LastError, snap.PRs["lask"].PolledAt = "gh: 502", now-30
	cards := map[string]LaneCard{}
	for i := range snap.Lanes {
		c := laneCard(snap, &snap.Lanes[i], nil, true)
		cards[c.V.ID] = c
	}
	if c := cards["lask"]; c.Col != ColBlocked || c.Tone() != "red" || c.Status() != "open question" || !c.Warn() {
		t.Errorf("a blocked lane with a failed PR read: column %s, tone %s, status %q, warn %v", c.Col, c.Tone(), c.Status(), c.Warn())
	}
	for id, want := range map[string]int{"lfol": 5, "lstl": 3, "lask": 2} {
		if got := cards[id].Stage(); got != want {
			t.Errorf("%s (parked %s): stage %d, want %d", id, cards[id].V.ParkedReason, got, want)
		}
	}
	b := board(snap, true, "", "")
	// The two parked lanes have no card here, so they fold. The other four
	// owe you, in three columns, and none moves without you.
	if got := b.Hello(); got != "4 lanes, 0 of them moving. 4 need you." {
		t.Errorf("hello %q", got)
	}
	body := pageRig(t, snap).page("/lanes")
	if c := laneCards(t, body)["lgit"]; !strings.Contains(c, "<dt>PR</dt><dd>PR #7, no read yet</dd>") {
		t.Errorf("a PR the page can't link:\n%s", c)
	}
}
