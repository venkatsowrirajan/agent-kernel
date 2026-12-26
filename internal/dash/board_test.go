package dash

import (
	"fmt"
	"os"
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
				Group: groupOf(it)})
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
		if !strings.Contains(body, `class="col c-`+c.Key+`"`) {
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

// The board scrolls sideways within itself on wide screens and stacks on a
// phone, so the page itself never scrolls sideways.
func TestLanesCSSKeepsThePageNarrow(t *testing.T) {
	css, err := os.ReadFile("static/lanes.css")
	if err != nil {
		t.Fatal(err)
	}
	s := string(css)
	phone, wide, _ := strings.Cut(s, "@media (min-width:641px)")
	for _, want := range []string{".board{display:flex;flex-direction:column}", ".col{min-width:0}",
		"overflow-wrap:anywhere", "min-height:44px"} {
		if !strings.Contains(phone, want) {
			t.Errorf("phone rules lack %q", want)
		}
	}
	if !strings.Contains(wide, "overflow-x:auto") || !strings.Contains(wide, "repeat(8,minmax(150px,1fr))") {
		t.Error("the wide board doesn't scroll within itself")
	}
	for _, c := range boardCols {
		if !strings.Contains(wide, ".col.c-"+c.Key+"{grid-column:") {
			t.Errorf("column %s has no place on a wide screen", c.Key)
		}
	}
}
