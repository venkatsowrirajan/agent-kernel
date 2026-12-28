package captain

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// A lane whose PR closed without merging is cleaned up after the grace
// period, and a refused cleanup gives its reason instead.
func TestNextStepClosedUnmerged(t *testing.T) {
	c := &Service{}
	v := supervisor.LaneView{Lane: store.Lane{ID: "l1", State: "done", Delivery: devlane.DeliverPR,
		FollowEnd: "closed", PRURL: "https://example.invalid/pull/1",
		OutcomeReason: "https://example.invalid/pull/1 closed without merging"}}
	if got := c.nextStep(v, true); !strings.Contains(got, "AK_UNMERGED_CLEANUP_DAYS") || !strings.Contains(got, "guards allow") {
		t.Fatalf("closed: %q", got)
	}
	v.OutcomeReason += "; cleanup refused: not landed: uncommitted changes"
	if got := c.nextStep(v, true); !strings.Contains(got, "cleanup refused: not landed: uncommitted changes") ||
		strings.Contains(got, "AK_UNMERGED_CLEANUP_DAYS") {
		t.Fatalf("refused: %q", got)
	}
}

func TestCatchUpClosedUnmerged(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	refused := "https://example.invalid/pull/2 closed without merging; cleanup refused: not landed: uncommitted changes"
	for _, l := range []*store.Lane{
		{ID: "waiting", Title: "waiting", State: "done", FollowEnd: "closed", PRURL: "https://example.invalid/pull/1"},
		{ID: "refused", Title: "refused", State: "done", FollowEnd: "closed", PRURL: "https://example.invalid/pull/2",
			OutcomeReason: refused},
	} {
		if err := store.InsertLane(s.DB, l); err != nil {
			t.Fatal(err)
		}
		if err := store.Audit(s.DB, store.AuditRow{LaneID: l.ID, At: 199999, Before: "following",
			After: "done", Action: "pr_closed"}); err != nil {
			t.Fatal(err)
		}
	}
	c := &Service{S: s, User: "test", Clock: func() int64 { return 200000 }}
	b, err := c.CatchUp("", true, "")
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	for _, it := range b.Stopped {
		texts[it.Lane] = it.Text
	}
	if w := texts["waiting"]; !strings.Contains(w, "AK_UNMERGED_CLEANUP_DAYS") || !strings.Contains(w, "pull/1") {
		t.Errorf("waiting: %q", w)
	}
	if r := texts["refused"]; r != refused {
		t.Errorf("refused: %q", r)
	}
}

// A lane an older ak delivered by a mode this one lacks isn't told it has a
// PR.
func TestNextStepRemovedDelivery(t *testing.T) {
	v := supervisor.LaneView{Lane: store.Lane{ID: "l1", State: "done", Delivery: "no-mistakes", Branch: "ak/l1"}}
	got := (&Service{}).nextStep(v, true)
	if !strings.Contains(got, "no longer has") || !strings.Contains(got, "ak/l1 is on origin") || strings.Contains(got, "PR") {
		t.Fatalf("got %q", got)
	}
}
