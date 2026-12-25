package supervisor

import (
	"context"
	"database/sql"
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
