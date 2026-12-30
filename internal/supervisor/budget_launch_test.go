package supervisor

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// budgetRows counts the attention_budget items recorded and their notes, and
// the notes the mode held back.
func (e *env) budgetRows() (items, notes, held int) {
	e.t.Helper()
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM attention WHERE kind = ?`, AttnBudget).Scan(&items); err != nil {
		e.t.Fatal(err)
	}
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*), COALESCE(SUM(state = ?), 0) FROM outbox WHERE kind = ?`,
		store.NoteHeld, AttnBudget).Scan(&notes, &held); err != nil {
		e.t.Fatal(err)
	}
	return items, notes, held
}

// wantBudget checks the attention_budget items and notes recorded so far,
// none of them held.
func (e *env) wantBudget(n int) {
	e.t.Helper()
	if items, notes, held := e.budgetRows(); items != n || notes != n || held != 0 {
		e.t.Fatalf("attention_budget items %d, notes %d (%d held), want %d sent", items, notes, held, n)
	}
}

// At its open PR cap, the default workspace holds a new dev lane and a new
// report before their first run, and says why. A kernel PR review and a lane
// that already ran still start. One attention_budget item is recorded and
// sent in away mode, and a restart sends no second one. Once a PR finishes,
// the held lanes start with no command. Going over again is a new item.
func TestBudgetLaunch(t *testing.T) {
	parallelForgeTest(t)
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.MaxLive = 10; c.NotifyCmd = "cat >> " + out })
	if err := store.SetPresence(e.sv.S.DB, store.Presence{Workspace: 0, Mode: store.Away,
		Since: e.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	ran := e.submit("ran before the cap")
	e.tick()
	e.launches(1)
	e.send(CmdPause, ran, Command{})
	prLane(t, e.sv.S.DB, "pr1", 0, lane.Done, false)
	e.setWorkspace(0, func(w *store.Workspace) { w.MaxOpenPRs = 1 })

	dev, report := e.submit("new work"), e.submitReport("look into it")
	review := e.submitReport("review a PR")
	if err := e.sv.drain(200); err != nil {
		t.Fatal(err)
	}
	if res, err := e.sv.S.DB.Exec(`UPDATE lanes SET pr_review_of = 'pr1' WHERE id = ?`, review); err != nil {
		t.Fatal(err)
	} else if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("review lane %s not made yet", review)
	}
	e.send(CmdResume, ran, Command{})
	e.tick()
	e.sendNotes()
	e.want(ran, "running")
	// It starts, and fails at once with no skills pack pinned here.
	if st := e.lane(review).State; st == string(lane.Queued) {
		t.Fatalf("the PR review is still queued")
	}
	const why = "attention budget: 1/1 open PRs in workspace default"
	for _, id := range []string{dev, report} {
		e.want(id, "queued")
		if h, _, _ := ReadLaunchHold(e.sv.S.DB); h.LaneText(id) != why {
			t.Fatalf("lane %s waits on %q", id, h.LaneText(id))
		}
	}
	e.wantBudget(1)
	items, _, err := AttentionIn(e.sv.S, e.clk.Now(), e.sv.cfg.BusyStale, 0)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(items, func(it AttentionItem) bool { return it.Kind == AttnBudget })
	if i < 0 || items[i].Note().Text != why+". The kernel holds new dev lanes and reports there before their "+
		"first run until the workspace is under every cap." || GroupOf(items[i]) != GroupHousekeeping {
		t.Fatalf("attention_budget item missing or wrong in %+v", items)
	}

	e.reopen()
	e.tick()
	e.sendNotes()
	e.want(dev, "queued")
	e.wantBudget(1)

	if _, err := store.FinishForgePR(e.sv.S.DB, "pr1", "https://github.com/o/r/pull/pr1"); err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.want(dev, "running")
	e.want(report, "running")

	prLane(t, e.sv.S.DB, "pr2", 0, lane.Done, false)
	next := e.submit("more work")
	e.tick()
	e.sendNotes()
	e.want(next, "queued")
	e.wantBudget(2)
}

// Only the factory's new work counts as intake: dev lanes and reports that
// review no PR. Reviews and judges drain the pile.
func TestBudgetIntake(t *testing.T) {
	f := &factory{}
	for _, c := range []struct {
		l    store.Lane
		want bool
	}{
		{store.Lane{Pack: lane.KindDev}, true},
		{store.Lane{Pack: lane.KindReport}, true},
		{store.Lane{Pack: lane.KindReport, PRReviewOf: "l1"}, false},
		{store.Lane{Pack: lane.KindReview}, false},
		{store.Lane{Pack: lane.KindJudge}, false},
	} {
		if got := f.Profile(&c.l).Intake; got != c.want {
			t.Errorf("%s (review of %q): intake %v, want %v", c.l.Pack, c.l.PRReviewOf, got, c.want)
		}
	}
}
