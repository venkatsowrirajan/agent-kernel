package supervisor

import (
	"context"
	"errors"
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// landedResult is what a cleanup's landed check off the tick found.
type landedResult struct {
	landed  devlane.Landed
	run     int64  // the lane's run when the check started
	head    string // HEAD when the check started
	prURL   string // the lane's PR, which a verified rename updates
	err     error  // a reject for the cleanup
	stopped bool   // the job was cancelled first, as a cancel or discard does
}

// errLandedStopped is a landed check a cancel cut short. It says
// nothing about the lane's work, so the event fails and is retried.
var errLandedStopped = errors.New("the landed check was stopped before it ended")

// errLandedStale is a landed check whose lane ran again or moved HEAD before
// its result was taken. The result is about work that may no longer be all
// of it, so the event fails and the retry checks again.
var errLandedStale = errors.New("the lane's run or HEAD changed while its landed check ran")

// landedRead checks for cleanup event evID that lane l's work landed, so its
// worktree can go. It reads origin first, through originRead. Then
// reconcilePRAtBranch and devlane.CheckLanded run in a deliverJob under
// DeliverTimeout, since both call git and the forge, so a slow or hung call
// holds up only this event. stopDeliveries cuts the job short. Until the job
// ends landedRead returns errDelivering, and the event comes back here when
// it does. It then returns what the check found, or a reject. A result whose
// lane has another run or HEAD by then is stale and fails the event, since
// removing the worktree on it could delete commits the check never saw.
func (sv *Supervisor) landedRead(evID int64, l *store.Lane) (devlane.Landed, error) {
	job := sv.deliveries[evID]
	if job == nil || job.check != "landed" {
		if why, err := sv.originRead(evID, l); err != nil {
			return devlane.Landed{}, err
		} else if why != "" {
			return devlane.Landed{}, reject("%s, then clean it up again; or discard the lane to remove it anyway", why)
		}
		ctx, cancel := context.WithTimeout(sv.runCtx(), sv.cfg.DeliverTimeout)
		job = &deliverJob{lane: l.ID, check: "landed", cancel: cancel, done: make(chan struct{})}
		sv.deliveries[evID] = job
		read := *l
		go func() {
			defer close(job.done)
			defer cancel()
			res := &landedResult{run: read.CurrentRunID}
			var err error
			if res.head, err = devlane.Head(devlane.LaneWorktree(&read)); err != nil {
				res.err = reject("%v; fix that, or discard the lane to remove it anyway", err)
			} else if err = sv.reconcilePRAtBranch(ctx, &read); err != nil {
				res.err = reject("%v; fix that, or discard the lane", err)
			} else if res.landed, err = devlane.CheckLanded(ctx, devlane.LaneWorktree(&read), devlane.FetchURL(&read),
				read.BaseBranch, read.Branch, read.Delivery, sv.cfg.Forge); err != nil {
				res.err = reject("%v; fix that, or discard the lane to remove it anyway", err)
			}
			if sv.landedChecked != nil {
				sv.landedChecked(ctx, read.ID)
			}
			// A deadline is the check's own timeout and rejects like any
			// other failure. A cancel learned nothing.
			res.stopped = errors.Is(ctx.Err(), context.Canceled)
			res.prURL = read.PRURL
			job.res.landed = res
		}()
		return devlane.Landed{}, errDelivering
	}
	if !job.ended() {
		return devlane.Landed{}, errDelivering
	}
	// A result counts once: if this event fails, its retry checks again.
	delete(sv.deliveries, evID)
	res := job.res.landed
	if res.stopped {
		return devlane.Landed{}, errLandedStopped
	}
	if res.err != nil {
		return devlane.Landed{}, res.err
	}
	head, err := devlane.Head(devlane.LaneWorktree(l))
	if err != nil {
		return devlane.Landed{}, fmt.Errorf("reading HEAD after the landed check: %w", err)
	}
	if head != res.head || l.CurrentRunID != res.run {
		return devlane.Landed{}, errLandedStale
	}
	l.PRURL = res.prURL
	return res.landed, nil
}
