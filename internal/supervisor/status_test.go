package supervisor

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A closed lane older than the newest closed ones in scope still shows its
// PR's red check while the poller reads that PR, as chat does.
func TestStatusOfKeepsOldClosedLaneWithReadPR(t *testing.T) {
	e, pf := newForgeEnv(t)
	var n int
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'events_lane'`).
		Scan(&n); err != nil || n != 1 {
		t.Fatalf("events_lane index: %d, %v", n, err)
	}
	e.forgeOn(true)
	l, head := e.delivered()
	st := green(l, head)
	st.Runs[0].Result = devlane.CIFail
	pf.set(l.PRURL, st)
	e.forgeTick()
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET state = 'closed', updated_at = 1 WHERE id = ?`, l.ID); err != nil {
		t.Fatal(err)
	}
	for i := range 60 {
		if err := store.InsertLane(e.sv.S.DB, &store.Lane{ID: fmt.Sprintf("old-%d", i), Pack: "dev", Title: "t",
			Task: "t", Repo: e.repo, BaseBranch: "main", Branch: "b", State: string(lane.Closed), CreatedAt: 2,
			UpdatedAt: int64(10 + i)}); err != nil {
			t.Fatal(err)
		}
	}
	now := e.clk.Now()
	want, _, err := Attention(e.sv.S, now, DefaultBusyStale)
	if err != nil {
		t.Fatal(err)
	}
	views, err := StatusOf(e.sv.S.DB, now, DefaultBusyStale, Scope{Closed: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 51 || views[50].ID != l.ID {
		t.Fatalf("%d views, last %s; want the 50 newest closed and %s", len(views), views[len(views)-1].ID, l.ID)
	}
	got, _, err := AttentionFrom(e.sv.S.DB, views, now, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(itemText(want)) == 0 || !reflect.DeepEqual(itemText(got), itemText(want)) {
		t.Fatalf("items %q, want %q", itemText(got), itemText(want))
	}
}
