package supervisor

import (
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// UnmergedEvery is seconds between looks for lanes whose PR closed without
// merging and whose grace period is over. The first look is on the
// supervisor's first tick.
const UnmergedEvery = 60 * 60

// PruneEvery is seconds between prunes of old events and timers. The first
// prune is on the supervisor's first tick.
const PruneEvery = 24 * 60 * 60

// PruneRetry is seconds before a prune that failed is tried again.
const PruneRetry = 60 * 60

// housekeep queues the cleanup of lanes whose PR closed without merging
// long enough ago, and prunes old events and timers, each when it's due.
func (sv *Supervisor) housekeep() error {
	now := sv.now()
	if now >= sv.unmergedNext {
		if err := sv.queueUnmergedCleanups(now); err != nil {
			return err
		}
		sv.unmergedNext = now + UnmergedEvery
	}
	if now >= sv.pruneNext && !sv.cfg.Keep.KeepEvents {
		// A prune that fails is tried again in an hour. It doesn't fail the
		// tick, since nothing else waits on it.
		sv.pruneNext = now + PruneEvery
		if err := sv.pruneRows(now); err != nil {
			sv.logf("pruning old events and timers, trying again in an hour: %v", err)
			sv.pruneNext = now + PruneRetry
		}
	}
	return nil
}

// pruneRows deletes the done hook events, finished timers and finished
// outbox notes older than Keep.EventRetentionDays that nothing reads any
// more (store.PruneRows).
func (sv *Supervisor) pruneRows(now int64) error {
	days := sv.cfg.Keep.EventRetentionDays
	p, err := sv.S.PruneRows(now-int64(days)*24*60*60, store.PruneBatch)
	if err != nil {
		return fmt.Errorf("%w (pruned %d hook events, %d timers and %d finished notes first)", err, p.Events, p.Timers, p.Notes)
	}
	sv.logf("pruned %d hook events, %d timers and %d finished notes older than %d days", p.Events, p.Timers, p.Notes, days)
	return nil
}

// queueUnmergedCleanups queues the kernel's cleanup, with the captain's
// guards, for each done lane that still holds its worktree after its
// followed PR closed without merging, once Keep.UnmergedDays have passed.
// Each close of a lane's PR gets one try: a guard that refuses leaves it to
// the user.
func (sv *Supervisor) queueUnmergedCleanups(now int64) error {
	done, err := store.ListLanes(sv.S.DB, string(lane.Done))
	if err != nil {
		return err
	}
	grace := int64(sv.cfg.Keep.UnmergedDays) * 24 * 60 * 60
	for i := range done {
		l := &done[i]
		if l.FollowEnd != "closed" || l.PRURL == "" || !HasWorktree(l) {
			continue
		}
		since, err := store.EnteredState(sv.S.DB, l.ID, string(lane.Done))
		if err != nil {
			return err
		}
		if now-since < grace {
			continue
		}
		if _, _, err := store.InsertEvent(sv.S.DB, now, store.NewEvent{Source: "kernel", Type: "kernel.cleanup",
			LaneID: l.ID, DedupKey: unmergedKey(l, since)}); err != nil {
			return err
		}
	}
	return nil
}

// unmergedKey is the cleanup event of lane l's PR closing at since, the time
// the lane went done.
func unmergedKey(l *store.Lane, since int64) string {
	return fmt.Sprintf("unmerged-cleanup:%s:%s:%d", l.ID, l.PRURL, since)
}
