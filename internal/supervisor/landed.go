package supervisor

import (
	"context"
	"errors"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// landedResult is what a cleanup's landed check off the tick found.
type landedResult struct {
	landed  devlane.Landed
	prURL   string // the lane's PR, which a verified rename updates
	err     error  // a reject for the cleanup
	stopped bool   // the job was cancelled first, as a cancel or discard does
}

// errLandedStopped is a landed check a discard or shutdown cut short. It says
// nothing about the lane's work, so the event fails and is retried.
var errLandedStopped = errors.New("the landed check was stopped before it ended")

// landedRead checks for cleanup event evID that lane l's work landed, so its
// worktree can go. It reads origin first, through originRead. Then
// reconcilePRAtBranch and devlane.CheckLanded run in a deliverJob under
// DeliverTimeout, since both call git and the forge, so a slow or hung call
// holds up only this event. stopDeliveries cuts the job short. Until the job
// ends landedRead returns errDelivering, and the event comes back here when
// it does. It then returns what the check found, or a reject.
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
			res := &landedResult{}
			if err := sv.reconcilePRAtBranch(ctx, &read); err != nil {
				res.err = reject("%v; fix that, or discard the lane", err)
			} else if res.landed, err = devlane.CheckLanded(ctx, devlane.LaneWorktree(&read), devlane.FetchURL(&read),
				read.BaseBranch, read.Branch, read.Delivery, sv.cfg.Forge); err != nil {
				res.err = reject("%v; fix that, or discard the lane to remove it anyway", err)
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
	l.PRURL = res.prURL
	return res.landed, nil
}
