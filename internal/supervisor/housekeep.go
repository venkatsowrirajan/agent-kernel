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

// housekeep queues the cleanup of lanes whose PR closed without merging
// long enough ago, when a look is due.
func (sv *Supervisor) housekeep() error {
	now := sv.now()
	if now < sv.unmergedNext {
		return nil
	}
	if err := sv.queueUnmergedCleanups(now); err != nil {
		return err
	}
	sv.unmergedNext = now + UnmergedEvery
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
