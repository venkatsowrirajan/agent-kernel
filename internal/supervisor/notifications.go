package supervisor

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

const followSweepSeconds = 900

type notificationState struct {
	ETag     string
	Since    string
	At       int64
	Serial   int64
	Fallback bool
}

type notificationJob struct {
	cancel context.CancelFunc
	done   chan struct{}
	state  notificationState
	result devlane.PRNotifications
	err    error
}

// notificationPrefix starts the meta key of each account's feed cursor.
const notificationPrefix = "pr_notifications:"

// loginJob reads gh's active login on a host.
type loginJob struct {
	cancel context.CancelFunc
	done   chan struct{}
	login  string
	err    error
}

// notificationKey is the meta key of the feed lane l's PR notifications
// come from, its host, and whether l's repo names the account. A repo with
// no account reads the feed of gh's active login, so it shares the key of a
// repo that names that login. The key is "" while that login isn't known
// yet.
func (sv *Supervisor) notificationKey(l *store.Lane) (key, host string, named bool, err error) {
	host, _, _, err = devlane.ParsePRURL(l.PRURL)
	if err != nil {
		return "", "", false, err
	}
	a, _, err := devlane.AccountAt(sv.S.DB, l.Repo)
	if err != nil {
		return "", "", false, err
	}
	account := a.Login
	if _, ok := sv.cfg.Forge.(devlane.PRFollower); ok && account == "" {
		if account = sv.forgeLogins[host+"\x00"]; account == "" {
			return "", host, false, nil
		}
	}
	return notificationPrefix + host + ":" + account, host, a.Login != "", nil
}

func readNotificationState(q store.Q, key string) (notificationState, error) {
	raw, _, err := store.MetaValue(q, key)
	var state notificationState
	if err == nil && raw != "" {
		err = json.Unmarshal([]byte(raw), &state)
	}
	return state, err
}

// Each account has one conditional feed read. Only explicitly owned URLs
// turn into dirty marks, atomically with advancing that account's cursor.
func (sv *Supervisor) pollNotifications() error {
	reader, ok := sv.cfg.Forge.(devlane.NotificationReader)
	if !ok {
		return nil
	}
	sv.takeLogins()
	ls, err := store.ListLanes(sv.S.DB, "")
	if err != nil {
		return err
	}
	groups := map[string][]store.Lane{}
	hosts := map[string]string{}
	// The repo dir each group's feed is read in. One whose repo names the
	// account wins, so the read runs with that account's token even after
	// gh's active login changes.
	dirs, named := map[string]string{}, map[string]bool{}
	unknown := map[string]string{} // a repo dir to read each unknown login with, by host
	for _, l := range ls {
		if !watchingFollow(&l) && l.FollowRound == "" {
			continue
		}
		if _, _, _, err := devlane.ParsePRURL(l.PRURL); err != nil {
			key := "notifications:" + l.ID
			if sv.now() >= sv.forgeSkip[key] {
				sv.logf("lane %s: conditional notifications unavailable, using PR reads: %v", l.ID, err)
				sv.forgeSkip[key] = sv.now() + followSweepSeconds
			}
			continue
		}
		key, host, isNamed, err := sv.notificationKey(&l)
		if err != nil {
			return err
		}
		if key == "" {
			unknown[host] = l.Repo
			continue
		}
		groups[key] = append(groups[key], l)
		hosts[key] = host
		if _, ok := dirs[key]; !ok || isNamed && !named[key] {
			dirs[key], named[key] = l.Repo, isNamed
		}
	}
	if sv.notificationJobs == nil {
		sv.notificationJobs = map[string]*notificationJob{}
	}
	for key, j := range sv.notificationJobs {
		select {
		case <-j.done:
		default:
			continue
		}
		delete(sv.notificationJobs, key)
		if sv.runCtx().Err() != nil {
			continue
		}
		// A notification read answers 304 Not Modified far more often than a
		// PR read succeeds, so only its rate limit touches the shared backoff.
		if errors.Is(j.err, devlane.ErrRateLimited) {
			sv.forgeResult(j.err)
		}
		if j.err != nil {
			sv.logf("PR notifications unavailable, using full reads: %v", j.err)
		}
		err := sv.S.Tx(func(tx *sql.Tx) error {
			state := j.state
			state.At, state.Serial, state.Fallback = sv.now(), state.Serial+1, j.err != nil || j.result.Overflow
			if j.err == nil {
				state.ETag = j.result.ETag
				state.Since = j.result.Since
			}
			for _, l := range groups[key] {
				if j.err == nil && !j.result.Overflow && !slices.Contains(j.result.URLs, l.PRURL) {
					continue
				}
				if err := store.SetMeta(tx, "pr_dirty:"+l.ID, fmt.Sprint(state.Serial)); err != nil {
					return err
				}
			}
			b, err := json.Marshal(state)
			if err != nil {
				return err
			}
			return store.SetMeta(tx, key, string(b))
		})
		if err != nil {
			return err
		}
	}
	// A lane waiting on its login may belong to a group with no lanes yet,
	// so no key is dropped until every login is known.
	if len(unknown) == 0 {
		if err := sv.dropNotificationKeys(groups); err != nil {
			return err
		}
	}
	if sv.now() < sv.forgeHold || sv.runCtx().Err() != nil {
		return nil
	}
	sv.startLogins(unknown)
	for key := range groups {
		if len(sv.notificationJobs) >= forgeParallel {
			break
		}
		if sv.notificationJobs[key] != nil {
			continue
		}
		state, err := readNotificationState(sv.S.DB, key)
		if err != nil {
			return err
		}
		if state.At != 0 && sv.now() < state.At+sv.cfg.FollowEvery {
			continue
		}
		ctx, cancel := context.WithTimeout(sv.runCtx(), 10*time.Second)
		j := &notificationJob{cancel: cancel, done: make(chan struct{}), state: state}
		sv.notificationJobs[key] = j
		dir, host := dirs[key], hosts[key]
		go func() {
			defer close(j.done)
			defer cancel()
			j.result, j.err = reader.Notifications(ctx, dir, host, state.ETag, state.Since)
		}()
	}
	return nil
}

// startLogins reads gh's active login on each host in unknown, with the
// repo dir it maps to, unless a read is already running there or failed
// within the last sweep.
func (sv *Supervisor) startLogins(unknown map[string]string) {
	f, ok := sv.cfg.Forge.(devlane.PRFollower)
	if !ok {
		return
	}
	if sv.loginJobs == nil {
		sv.loginJobs = map[string]*loginJob{}
	}
	for host, dir := range unknown {
		if sv.loginJobs[host] != nil || sv.now() < sv.forgeSkip["login:"+host] {
			continue
		}
		ctx, cancel := context.WithTimeout(sv.runCtx(), 10*time.Second)
		j := &loginJob{cancel: cancel, done: make(chan struct{})}
		sv.loginJobs[host] = j
		go func() {
			defer close(j.done)
			defer cancel()
			j.login, j.err = f.Login(ctx, dir, host)
		}()
	}
}

// takeLogins caches the logins that startLogins' reads found. One that
// fails is read again after a sweep, or once the forge hold ends if it was
// rate limited. Until a read succeeds, its repos' lanes get no dirty marks,
// only the sweep's full PR reads.
func (sv *Supervisor) takeLogins() {
	for host, j := range sv.loginJobs {
		select {
		case <-j.done:
		default:
			continue
		}
		delete(sv.loginJobs, host)
		if j.err != nil {
			sv.logf("reading gh's login on %s for PR notifications: %v", host, j.err)
			if errors.Is(j.err, devlane.ErrRateLimited) {
				// The forge hold alone says when to read it again.
				sv.forgeResult(j.err)
			} else {
				sv.forgeSkip["login:"+host] = sv.now() + followSweepSeconds
			}
			continue
		}
		sv.forgeLogins[host+"\x00"] = j.login
	}
}

// dropNotificationKeys deletes each feed cursor that no group in groups
// uses, such as the key a repo had before its account changed. A read
// still in flight for such a key writes it back when it ends, and the
// sweep that takes that read's result drops it again.
func (sv *Supervisor) dropNotificationKeys(groups map[string][]store.Lane) error {
	keys, err := store.MetaKeys(sv.S.DB, notificationPrefix)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if groups[key] != nil {
			continue
		}
		if err := store.ClearMeta(sv.S.DB, key); err != nil {
			return err
		}
	}
	return nil
}

func (sv *Supervisor) notificationDue(l *store.Lane, now int64) (bool, error) {
	if _, ok := sv.cfg.Forge.(devlane.NotificationReader); !ok {
		return true, nil
	}
	f, err := store.GetForgePR(sv.S.DB, l.ID)
	if err == store.ErrNotFound {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if f.PRURL != l.PRURL || f.NextAt == 0 || f.LastError != "" || now-f.ReadAt >= followSweepSeconds {
		return true, nil
	}
	seen := devlane.DecodeFollowSeen(l.FollowSeen)
	if seen.Moved != "" {
		return true, nil
	}
	if st := DecodePRStatus(f.Status); st != nil {
		for _, r := range st.Runs {
			if r.Result == devlane.CIPending {
				return true, nil
			}
		}
		for _, c := range st.Checks {
			if c.Result == devlane.CIPending {
				return true, nil
			}
		}
	}
	var rerun bool
	if err := sv.S.DB.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM effects WHERE lane_id = ? AND kind = 'rerun' AND status = 'intent'
	)`, l.ID).Scan(&rerun); err != nil || rerun {
		return rerun, err
	}
	rc, err := devlane.LoadRepoConfig(sv.S.DB, l.Repo)
	if err != nil {
		return false, err
	}
	if rc.Replies() != "off" {
		var pending bool
		err := sv.S.DB.QueryRow(`SELECT EXISTS (
			SELECT 1 FROM effects WHERE lane_id = ? AND kind = 'reply' AND status IN ('intent', 'approved')
		)`, l.ID).Scan(&pending)
		if err != nil || pending {
			return pending, err
		}
	}
	if rc.ReplyAgeSeconds > 0 {
		for _, at := range seen.Raised {
			if now-at >= rc.ReplyAgeSeconds {
				return true, nil
			}
		}
	}
	dirty, err := store.Meta(sv.S.DB, "pr_dirty:"+l.ID)
	return dirty, err
}
