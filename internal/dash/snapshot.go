// Package dash is the local dashboard, `ak dash`: a second place to see the
// fleet's state. It reads through store.OpenReadOnly and never writes lane
// state.
package dash

import (
	"context"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// RecentClosed is how many other closed lanes a snapshot carries, newest
// first, beside those store.StatusLanes keeps because they may raise
// attention. Older ones page in outside it.
const RecentClosed = 50

// deadLimit is how many recent dead events the inbox lists beside each
// lane's own, as Attention does.
const deadLimit = 20

// Snapshot is the fleet as one read transaction saw it, so its panels agree
// with each other.
type Snapshot struct {
	Now   int64
	Lanes []supervisor.LaneView
	Items []supervisor.AttentionItem // Lane points into Lanes
	Busy  int                        // lanes that will move without the captain
	// Decisions are the cards of the Decisions page, by group, longest blocked first inside each.
	Decisions []Decision
	// Heartbeat is the recorded leader's last finished tick, nil when it
	// recorded none. Whether that leader still runs is the leader poll's.
	Heartbeat *supervisor.Heartbeat
	// Admin is the leader row, the outbox and dead thread replies' leads.
	Admin adminRead
	// PRs are the lanes' PR records, finished or not, by lane. The board
	// places a lane by its latest PR read.
	PRs map[string]*store.ForgePR
	// Closed is when each lane that closed within LandedWindow did, by
	// lane, for the board's Landed note.
	Closed map[string]int64
	Notes  *Notes // the Memory tab
}

// Collect reads a snapshot in one short transaction and ends it before it
// returns, so rendering never holds a WAL snapshot. r must be the handle
// from store.OpenReadOnly: its transactions start deferred and take no
// write lock.
func Collect(ctx context.Context, r *store.Store, now, busyStale int64) (*Snapshot, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// A newer ak may have upgraded ak.db since r opened it.
	if err := store.CheckSchemaGen(tx); err != nil {
		return nil, err
	}
	snap, err := collect(tx, now, busyStale)
	if err != nil {
		return nil, err
	}
	return snap, tx.Commit()
}

func collect(q store.Q, now, busyStale int64) (*Snapshot, error) {
	views, err := supervisor.StatusOf(q, now, busyStale, supervisor.Scope{Closed: RecentClosed})
	if err != nil {
		return nil, err
	}
	items, busy, err := supervisor.AttentionFrom(q, views, now, deadLimit)
	if err != nil {
		return nil, err
	}
	ds, err := decisions(q, items, now)
	if err != nil {
		return nil, err
	}
	hb, err := supervisor.ReadHeartbeat(q, now)
	if err != nil {
		return nil, err
	}
	ad, err := readAdmin(q, items)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(views))
	for i := range views {
		ids[i] = views[i].ID
	}
	prs, err := store.ForgePRsOf(q, ids)
	if err != nil {
		return nil, err
	}
	closed := map[string]int64{}
	for i := range views {
		// Closing updates the lane, so one updated before the window closed before it.
		if v := &views[i]; v.State == string(lane.Closed) && v.UpdatedAt >= now-LandedWindow {
			if closed[v.ID], err = store.EnteredState(q, v.ID, v.State); err != nil {
				return nil, err
			}
		}
	}
	notes, err := notesOf(q, now)
	if err != nil {
		return nil, err
	}
	return &Snapshot{Now: now, Lanes: views, Items: items, Busy: busy, Decisions: ds, Heartbeat: hb, Admin: ad,
		PRs: prs, Closed: closed, Notes: notes}, nil
}
