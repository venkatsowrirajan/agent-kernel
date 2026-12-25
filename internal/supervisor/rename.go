package supervisor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

var originCheckTimeout = 30 * time.Second

const originCheckEvery = 30

type originCheckKey struct {
	lane, oldFetch, oldPush, fetch, push, handoff, account string
}

type originCheck struct {
	at       int64
	githubID string
	ok       bool
}

// originMoved says how origin in l's repo moved since submit, as
// devlane.OriginMoved does, or "" if it hasn't or gh verifies the move as a
// rename of the same repo, which it saves. The gh check runs under ctx, so
// the caller's cancel or deadline cuts it short and isn't cached. It also
// runs under originCheckTimeout, and a check that timeout cuts off is cached.
func (sv *Supervisor) originMoved(ctx context.Context, l *store.Lane) string {
	why := devlane.OriginMoved(l)
	if why == "" {
		return ""
	}
	fetch, push, err := devlane.Remotes(l.Repo)
	if err != nil {
		return why
	}
	handoff, err := devlane.HandoffURL(l.Repo)
	if l.HandoffURL != "" && (err != nil || handoff != l.HandoffURL) {
		return why
	}
	of, err := store.ResolveRepo(sv.S.DB, l.Repo)
	if err != nil {
		return why
	}
	account := ""
	if r := of.Owner(); r != nil {
		account = r.Account
	}
	key := originCheckKey{l.ID, l.OriginURL, l.PushURL, fetch, push, handoff, account}
	sv.originMu.Lock()
	check, cached := sv.originChecks[key]
	sv.originMu.Unlock()
	gh, ok := sv.cfg.Forge.(devlane.GH)
	if !ok {
		gh = devlane.GH{Bin: devlane.AccountsGH()}
	}
	if !cached || sv.now()-check.at >= originCheckEvery {
		checkCtx, cancel := context.WithTimeout(ctx, min(originCheckTimeout, sv.cfg.DeliverTimeout))
		newFetch, newPush, id, verified := gh.OriginRename(checkCtx, l)
		cancel()
		// A caller that stopped waiting, by a cancel or its own deadline,
		// learned nothing about the origin, so nothing is cached. A later
		// check asks gh again. A check its own timeout cut off is cached like
		// any other failure.
		if ctx.Err() != nil {
			return why
		}
		check = originCheck{at: sv.now(), githubID: id, ok: verified && newFetch == fetch && newPush == push}
		sv.originMu.Lock()
		if sv.originChecks == nil {
			sv.originChecks = map[originCheckKey]originCheck{}
		}
		for k, v := range sv.originChecks {
			if k.lane == l.ID || sv.now()-v.at >= originCheckEvery {
				delete(sv.originChecks, k)
			}
		}
		sv.originChecks[key] = check
		sv.originMu.Unlock()
	}
	if !check.ok {
		return why
	}
	updated := *l
	updated.OriginURL, updated.PushURL = fetch, push
	err = sv.S.Tx(func(tx *sql.Tx) error {
		if err := memory.Rekey(tx, memory.OriginKey(l.OriginURL, l.Repo), memory.OriginKey(fetch, l.Repo), check.githubID); err != nil {
			return err
		}
		if err := store.SetLaneOrigin(tx, l.ID, fetch, push, sv.now()); err != nil {
			return err
		}
		from, to := l.OriginURL, fetch
		if from == to {
			from, to = l.PushURL, push
		}
		return sv.audit(tx, l, 0, 0, "repo_renamed", fmt.Sprintf("repo was renamed from %s to %s",
			from, to))
	})
	if err != nil {
		return fmt.Sprintf("cannot save verified repo rename in %s: %v", l.Repo, err)
	}
	*l = updated
	return ""
}

// originResult is what an origin check off the tick found: why origin moved,
// or "" with the lane's origin URLs, which a verified rename updates.
type originResult struct {
	why, fetch, push string
	stopped          bool // the job's context ended first, as a cancel does
}

// errOriginStopped is an origin check a cancel, discard or shutdown cut short.
// It says nothing about origin, so the event fails and is retried.
var errOriginStopped = errors.New("the origin check was stopped before it ended")

// originRead runs originMoved for event evID's lane l, keeping its gh check
// off the tick, so a slow or hung gh holds up only that event. An origin
// that hasn't moved answers at once: reading the remotes is local git, as
// the rest of a cleanup or no-change completion already runs on the tick.
// A moved one is checked in a deliverJob, which stopDeliveries cuts short,
// so a cancel or discard of the lane doesn't wait it out. Until the job ends
// originRead returns errDelivering, and the event comes back here when it
// does. It then returns why origin moved, as originMoved does, and sets l's
// origin to what a verified rename saved.
func (sv *Supervisor) originRead(evID int64, l *store.Lane) (string, error) {
	job := sv.deliveries[evID]
	if job == nil && devlane.OriginMoved(l) == "" {
		return "", nil
	}
	if job == nil {
		ctx, cancel := context.WithCancel(sv.runCtx())
		job = &deliverJob{lane: l.ID, originRead: true, cancel: cancel, done: make(chan struct{})}
		sv.deliveries[evID] = job
		read := *l
		go func() {
			defer close(job.done)
			defer cancel()
			why := sv.originMoved(ctx, &read)
			// A check that found origin unmoved, or verified its rename,
			// stands even if a cancel landed after it ended.
			job.res.origin = &originResult{why: why, fetch: read.OriginURL, push: read.PushURL,
				stopped: why != "" && ctx.Err() != nil}
		}()
		return "", errDelivering
	}
	if !job.ended() {
		return "", errDelivering
	}
	// A result counts once: if this event fails, its retry reads again.
	delete(sv.deliveries, evID)
	res := job.res.origin
	if res == nil {
		return "", fmt.Errorf("event %d's job for lane %s was not an origin check", evID, l.ID)
	}
	if res.stopped {
		return "", errOriginStopped
	}
	if res.why == "" {
		l.OriginURL, l.PushURL = res.fetch, res.push
	}
	return res.why, nil
}
