package captain

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// settleKit is a store with no supervisor, where add puts a lane in and
// records its attention item as the supervisor would.
type settleKit struct {
	t   *testing.T
	s   *store.Store
	svc *Service
}

func newSettleKit(t *testing.T, settle time.Duration) *settleKit {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &settleKit{t: t, s: s, svc: &Service{S: s, Poll: 10 * time.Millisecond, Settle: settle,
		Clock: func() int64 { return fixtureNow }}}
}

// ready is a done dev lane whose branch waits for the captain: an item that
// settles.
func ready(id string) *store.Lane {
	return &store.Lane{ID: id, Pack: lane.KindDev, State: string(lane.Done), WorktreeState: "present", Repo: "/r"}
}

// add inserts l, with a question when it is parked on one, and records
// every open item not recorded yet. It returns the new items' ids.
func (k *settleKit) add(l *store.Lane) []int64 {
	k.t.Helper()
	if err := store.InsertLane(k.s.DB, l); err != nil {
		k.t.Fatal(err)
	}
	if l.ParkedReason == lane.ReasonDecision {
		if err := store.InsertDecision(k.s.DB, &store.Decision{LaneID: l.ID, Question: "which?",
			Options: []string{"a", "b"}, CreatedAt: 1}); err != nil {
			k.t.Fatal(err)
		}
	}
	items, _, err := supervisor.Attention(k.s, fixtureNow, supervisor.DefaultBusyStale)
	if err != nil {
		k.t.Fatal(err)
	}
	var ids []int64
	for _, it := range items {
		id, added, err := store.RecordAttention(k.s.DB, fixtureNow, it.Key, l.ID, it.Kind, "")
		if err != nil {
			k.t.Fatal(err)
		}
		if added {
			ids = append(ids, id)
		}
	}
	return ids
}

// cursor is the id of the newest recorded item.
func (k *settleKit) cursor() int64 {
	k.t.Helper()
	c, err := store.MaxAttention(k.s.DB)
	if err != nil {
		k.t.Fatal(err)
	}
	return c
}

type waitResult struct {
	lanes  []string
	cursor int64
	took   time.Duration
	err    error
}

// wait runs WaitNew from cursor in the background.
func (k *settleKit) wait(cursor int64, timeout time.Duration) <-chan waitResult {
	out := make(chan waitResult, 1)
	go func() {
		start := time.Now()
		items, next, err := k.svc.WaitNew(context.Background(), cursor, timeout, supervisor.AnyWorkspace)
		var lanes []string
		for _, it := range items {
			lanes = append(lanes, it.Lane.ID)
		}
		slices.Sort(lanes)
		out <- waitResult{lanes, next, time.Since(start), err}
	}()
	return out
}

// Items that land close together come back in one wake, after the settle
// window, and the cursor passes them all.
func TestWaitSettlesItems(t *testing.T) {
	k := newSettleKit(t, 500*time.Millisecond)
	k.add(ready("lbase"))
	from := k.cursor()
	done := k.wait(from, 10*time.Second)
	time.Sleep(50 * time.Millisecond)
	k.add(ready("lone"))
	time.Sleep(100 * time.Millisecond)
	k.add(ready("ltwo"))
	r := <-done
	if r.err != nil || !slices.Equal(r.lanes, []string{"lone", "ltwo"}) {
		t.Fatalf("got %v, %v; want both lanes", r.lanes, r.err)
	}
	if r.took < 500*time.Millisecond {
		t.Errorf("returned after %s, before the settle window", r.took)
	}
	if r.cursor != k.cursor() {
		t.Errorf("cursor %d, want %d", r.cursor, k.cursor())
	}
	// Nothing comes back twice.
	if r := <-k.wait(r.cursor, 100*time.Millisecond); r.err != nil || len(r.lanes) != 0 {
		t.Fatalf("next wait got %v, %v", r.lanes, r.err)
	}
}

// A steady trickle extends the window, but never past twice the settle
// from the first item.
func TestWaitSettleBounded(t *testing.T) {
	k := newSettleKit(t, 300*time.Millisecond)
	k.add(ready("lbase"))
	done := k.wait(k.cursor(), 10*time.Second)
	start := time.Now()
	for i := 0; ; i++ {
		select {
		case r := <-done:
			if r.err != nil || len(r.lanes) < 2 {
				t.Fatalf("got %v, %v", r.lanes, r.err)
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Fatalf("the window ran %s, past its bound", took)
			}
			return
		default:
		}
		k.add(ready("lt" + string(rune('a'+i))))
		time.Sleep(100 * time.Millisecond)
	}
}

// An urgent item returns at once, with what the window collected so far.
func TestWaitUrgentSkipsSettle(t *testing.T) {
	k := newSettleKit(t, time.Hour)
	k.add(ready("lbase"))
	from := k.cursor()
	done := k.wait(from, time.Hour)
	time.Sleep(50 * time.Millisecond)
	k.add(ready("lready"))
	time.Sleep(100 * time.Millisecond)
	k.add(&store.Lane{ID: "lasks", Pack: lane.KindDev, State: string(lane.Parked),
		ParkedReason: lane.ReasonDecision, Repo: "/r"})
	select {
	case r := <-done:
		if r.err != nil || !slices.Equal(r.lanes, []string{"lasks", "lready"}) {
			t.Fatalf("got %v, %v; want the question and the ready lane", r.lanes, r.err)
		}
		if r.cursor != k.cursor() {
			t.Errorf("cursor %d, want %d", r.cursor, k.cursor())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("an urgent item waited for the settle window")
	}

	// Alone, it doesn't wait either.
	from = k.cursor()
	done = k.wait(from, time.Hour)
	k.add(&store.Lane{ID: "lfail", Pack: lane.KindDev, State: string(lane.Failed), Repo: "/r"})
	select {
	case r := <-done:
		if r.err != nil || !slices.Equal(r.lanes, []string{"lfail"}) {
			t.Fatalf("got %v, %v; want the failed lane", r.lanes, r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a failed lane waited for the settle window")
	}
}

// A merged PR wakes nothing. A timeout leaves the cursor before it, so the
// next wake returns it with the item that wakes it.
func TestWaitInformationalWaits(t *testing.T) {
	k := newSettleKit(t, 0)
	k.add(ready("lbase"))
	from := k.cursor()
	merged := &store.Lane{ID: "lmerged", Pack: lane.KindDev, State: string(lane.Done), FollowEnd: "merged",
		PRURL: "https://example.invalid/pull/1", Repo: "/r"}
	ids := k.add(merged)
	r := <-k.wait(from, 300*time.Millisecond)
	if r.err != nil || len(r.lanes) != 0 {
		t.Fatalf("a merged PR woke the wait: %v, %v", r.lanes, r.err)
	}
	if len(ids) != 1 || r.cursor != ids[0]-1 {
		t.Fatalf("cursor %d, want just before the merged item %v", r.cursor, ids)
	}
	done := k.wait(r.cursor, 10*time.Second)
	time.Sleep(50 * time.Millisecond)
	k.add(ready("lnext"))
	r = <-done
	if r.err != nil || !slices.Equal(r.lanes, []string{"lmerged", "lnext"}) {
		t.Fatalf("got %v, %v; want the merged PR with the next item", r.lanes, r.err)
	}
	if r.cursor != k.cursor() {
		t.Errorf("cursor %d, want %d", r.cursor, k.cursor())
	}
}

// A lane back to following after a round is informational. Its first
// delivery isn't.
func TestInformationalRefollow(t *testing.T) {
	k := newSettleKit(t, 0)
	l := &store.Lane{ID: "lfollow", Pack: lane.KindDev, State: string(lane.Following),
		PRURL: "https://example.invalid/pull/2", Repo: "/r"}
	if err := store.InsertLane(k.s.DB, l); err != nil {
		t.Fatal(err)
	}
	it := supervisor.AttentionItem{Kind: supervisor.AttnReview, Lane: &supervisor.LaneView{Lane: *l}}
	move := func(before string) {
		if err := store.Audit(k.s.DB, store.AuditRow{LaneID: l.ID, Action: "m", Before: before,
			After: string(lane.Following)}); err != nil {
			t.Fatal(err)
		}
	}
	move(string(lane.Verifying))
	if info, err := supervisor.Informational(k.s.DB, it); err != nil || info {
		t.Fatalf("first delivery informational: %v %v", info, err)
	}
	move(string(lane.Running))
	if info, err := supervisor.Informational(k.s.DB, it); err != nil || !info {
		t.Fatalf("back to following not informational: %v %v", info, err)
	}
	for _, kind := range []string{supervisor.AttnMerged, supervisor.AttnReviewUnacted} {
		if info, _ := supervisor.Informational(k.s.DB, supervisor.AttentionItem{Kind: kind}); !info {
			t.Errorf("%s isn't informational", kind)
		}
	}
	if info, _ := supervisor.Informational(k.s.DB, supervisor.AttentionItem{Kind: supervisor.AttnQuestion}); info {
		t.Error("a question is informational")
	}
}

// A first read (cursor 0) returns whatever is open at once, even when it is
// only informational.
func TestWaitFirstReadInformational(t *testing.T) {
	k := newSettleKit(t, time.Hour)
	k.add(&store.Lane{ID: "lmerged", Pack: lane.KindDev, State: string(lane.Done), FollowEnd: "merged",
		PRURL: "https://example.invalid/pull/1", Repo: "/r"})
	select {
	case r := <-k.wait(0, time.Hour):
		if r.err != nil || !slices.Equal(r.lanes, []string{"lmerged"}) {
			t.Fatalf("got %v, %v; want the merged PR", r.lanes, r.err)
		}
		if r.cursor != k.cursor() {
			t.Errorf("cursor %d, want %d", r.cursor, k.cursor())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a first read with only a merged PR open waited")
	}
}
