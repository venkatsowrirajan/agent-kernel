package supervisor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Rank lists Blocking, then Ready, then Housekeeping, oldest first inside
// each, and SinceOf dates each item by its own clock: a question by when it
// was asked, a verdict by when it was written, a dead event by when it died,
// a lane-state item by its lane's last move, or its last write with no move.
func TestRank(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	v := func(id string, st lane.State, updated int64) *LaneView {
		return &LaneView{Lane: store.Lane{ID: id, State: string(st), UpdatedAt: updated}}
	}
	moved := func(id string, at int64) {
		if err := store.Audit(s.DB, store.AuditRow{At: at, LaneID: id, Action: "state", Before: "running",
			After: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	moved("rev-old", 100)
	moved("rev-new", 400)
	moved("asked", 900) // the question's own time wins over the move
	asked := v("asked", lane.Parked, 0)
	asked.Questions = []store.Decision{{ID: 1, CreatedAt: 300}}
	running := v("dead-lane", lane.Verifying, 0)
	running.CurrentRunID = 7
	items := []AttentionItem{
		{Key: "report", Kind: AttnReport, Lane: v("report", lane.Done, 50)},
		{Key: "rev-new", Kind: AttnReview, Lane: v("rev-new", lane.Done, 1)},
		{Key: "dead-old", Kind: AttnDead, Event: &store.Event{ID: 2, Type: "kernel.cleanup", DoneAt: 10}},
		{Key: "judge", Kind: AttnJudge, Lane: v("judged", lane.Done, 1),
			Judge: &JudgeItem{Verdict: store.Verdict{ID: 3, CreatedAt: 200}}},
		{Key: "asked", Kind: AttnQuestion, Lane: asked},
		{Key: "rev-old", Kind: AttnReview, Lane: v("rev-old", lane.Done, 1)},
		{Key: "stalled", Kind: AttnDead, Lane: running,
			Event: &store.Event{ID: 4, Type: "kernel.checked", RunID: 7, DoneAt: 500}},
		{Key: "blocked", Kind: AttnBlocked, Lane: v("blocked", lane.Parked, 600)},
	}
	for i := range items {
		if items[i].Since, err = SinceOf(s.DB, items[i]); err != nil {
			t.Fatal(err)
		}
	}
	Rank(items)
	var got []string
	for _, it := range items {
		got = append(got, it.Key)
	}
	want := "asked stalled blocked rev-old judge rev-new dead-old report"
	if strings.Join(got, " ") != want {
		t.Errorf("order %v, want %s", got, want)
	}
}
