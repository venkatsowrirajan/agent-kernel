package supervisor

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func budgetStore(t testing.TB) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// prLane inserts a lane in workspace ws and state st with a PR record,
// finished or not.
func prLane(t testing.TB, q store.Q, id string, ws int64, st lane.State, finished bool) *LaneView {
	t.Helper()
	url := "https://github.com/o/r/pull/" + id
	l := store.Lane{ID: id, Pack: lane.KindDev, Title: id, Repo: "/src/r", State: string(st), PRURL: url,
		WorkspaceID: ws, CreatedAt: 1, UpdatedAt: 1}
	if err := store.InsertLane(q, &l); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveForgePR(q, &store.ForgePR{LaneID: id, PRURL: url}); err != nil {
		t.Fatal(err)
	}
	if finished {
		if _, err := store.FinishForgePR(q, id, url); err != nil {
			t.Fatal(err)
		}
	}
	return &LaneView{Lane: l}
}

// Open PRs are unfinished PR records of done and following lanes, per
// workspace. The oldest wait and the counts skip housekeeping, news of a
// merge or close, and a review that yields to its lane's merge_ready item.
// An item counts toward its own workspace, and a cap shows as n/cap.
func TestBudget(t *testing.T) {
	s := budgetStore(t)
	q := s.DB
	oss := &store.Workspace{Name: "oss", CreatedAt: 1, MaxOpenPRs: 15, MaxWait: 86400}
	if err := store.AddWorkspace(q, t.TempDir(), oss); err != nil {
		t.Fatal(err)
	}
	gone := &store.Workspace{Name: "gone", CreatedAt: 1}
	if err := store.AddWorkspace(q, t.TempDir(), gone); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Exec(`UPDATE workspaces SET status = 'removed' WHERE id = ?`, gone.ID); err != nil {
		t.Fatal(err)
	}
	following := prLane(t, q, "f", 0, lane.Following, false)
	prLane(t, q, "d", 0, lane.Done, false)
	prLane(t, q, "merged", 0, lane.Done, true)
	prLane(t, q, "failed", 0, lane.Failed, false)
	prLane(t, q, "o", oss.ID, lane.Following, false)
	asked := &LaneView{Lane: store.Lane{ID: "q", State: string(lane.Parked)}}
	inOSS := &LaneView{Lane: store.Lane{ID: "x", State: string(lane.Parked), WorkspaceID: oss.ID}}
	const now = 10_000
	items := []AttentionItem{
		{Kind: AttnQuestion, Lane: asked, Since: now - 600},
		{Kind: AttnBlocked, Lane: inOSS, Since: now - 7200},
		{Kind: AttnMergeReady, Lane: following, Since: now - 300},
		{Kind: AttnReview, Lane: following, Since: now - 5000}, // yields to merge_ready
		{Kind: AttnMerged, Lane: following, Since: now - 9000},
		{Kind: AttnReport, Lane: following, Since: now - 9500},
		{Kind: AttnDead, Event: &store.Event{ID: 1}, Since: now - 9800},
	}
	bs, err := Budgets(q, items, AnyWorkspace, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 2 {
		t.Fatalf("budgets %+v, want default and oss only", bs)
	}
	for i, want := range []string{
		"attention budget, workspace default: 1 question, 1 blocking, 1 ready, 2 open PRs, oldest wait 10m",
		"attention budget, workspace oss: 0 questions, 1 blocking, 0 ready, 1/15 open PRs, oldest wait 2h/24h",
	} {
		if got := bs[i].Line(); got != want {
			t.Errorf("line %d:\n got %s\nwant %s", i, got, want)
		}
	}
	one, err := Budgets(q, items, oss.ID, now)
	if err != nil || len(one) != 1 || one[0].Workspace != "oss" || one[0].Wait() != 7200 {
		t.Fatalf("oss alone: %+v %v", one, err)
	}
	empty, err := Budgets(q, nil, 0, now)
	if err != nil || empty[0].Line() != "attention budget, workspace default: 0 questions, 0 blocking, 0 ready, "+
		"2 open PRs, oldest wait none" {
		t.Fatalf("nothing waiting: %+v %v", empty, err)
	}
	// A wait under a minute shows in seconds, a fresh one as 0s.
	for _, c := range []struct {
		waited, cap int64
		want        string
	}{{0, 30, "oldest wait 0s/30s"}, {30, 45, "oldest wait 30s/45s"}, {45, 0, "oldest wait 45s"}} {
		b := Budget{Workspace: "default", Oldest: now - c.waited, Now: now, MaxWait: c.cap}
		if got := b.Line(); !strings.HasSuffix(got, c.want) {
			t.Errorf("waited %ds, cap %ds: %s, want it to end %q", c.waited, c.cap, got, c.want)
		}
	}
}

// age writes seconds the way the budget line shows them: minutes and hours
// rounded to the minute, and anything under a minute in seconds.
func TestBudgetAge(t *testing.T) {
	for sec, want := range map[int64]string{0: "0s", 30: "30s", 45: "45s", 60: "1m", 600: "10m", 3600: "1h",
		7290: "2h2m", 86400: "24h"} {
		if got := age(sec); got != want {
			t.Errorf("age(%d) = %q, want %q", sec, got, want)
		}
	}
}

// The budget read stays cheap on a store with 500 lanes, since the dash's
// Collect runs it on every change.
func BenchmarkBudgets(b *testing.B) {
	s := budgetStore(b)
	var items []AttentionItem
	for i := range 500 {
		v := prLane(b, s.DB, fmt.Sprintf("l%d", i), 0, lane.Following, i%3 == 0)
		items = append(items, AttentionItem{Kind: AttnReview, Lane: v, Since: int64(i)})
	}
	b.ResetTimer()
	for b.Loop() {
		if _, err := Budgets(s.DB, items, AnyWorkspace, 1000); err != nil {
			b.Fatal(err)
		}
	}
}
