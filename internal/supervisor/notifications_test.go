package supervisor

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

type notificationForge struct {
	*threadForge
	nmu           sync.Mutex
	notifications devlane.PRNotifications
	cursors       []notificationState
	err           error
	gh            *devlane.GH
	dirs          []string // the repo dir of each read
	// login, when set, answers Login in place of the follow forge.
	login  func(ctx context.Context) (string, error)
	logins int
}

func (f *notificationForge) Login(ctx context.Context, dir, host string) (string, error) {
	f.nmu.Lock()
	login := f.login
	if login != nil {
		f.logins++
	}
	f.nmu.Unlock()
	if login == nil {
		return f.threadForge.Login(ctx, dir, host)
	}
	return login(ctx)
}

func (f *notificationForge) Notifications(ctx context.Context, dir, host, etag, since string) (devlane.PRNotifications, error) {
	f.nmu.Lock()
	defer f.nmu.Unlock()
	f.cursors = append(f.cursors, notificationState{ETag: etag, Since: since})
	f.dirs = append(f.dirs, dir)
	if f.gh != nil {
		return f.gh.Notifications(ctx, dir, host, etag, since)
	}
	return f.notifications, f.err
}

func (e *env) notificationTick() {
	e.t.Helper()
	e.tick()
	for _, j := range e.sv.loginJobs {
		<-j.done
	}
	for _, j := range e.sv.notificationJobs {
		<-j.done
	}
	e.forgeTick()
}

func TestNotificationsRespectForgeHold(t *testing.T) {
	parallelForgeTest(t)
	e, tf, l, _ := newThreadEnv(t)
	f := &notificationForge{threadForge: tf, notifications: devlane.PRNotifications{ETag: "completed"}}
	e.sv.cfg.Forge, e.cfg.Forge = f, f
	key, _, _, err := e.sv.notificationKey(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	<-e.sv.notificationJobs[key].done
	e.sv.forgeResult(devlane.ErrRateLimited)
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	state, err := readNotificationState(e.sv.S.DB, key)
	if err != nil || state.ETag != "completed" {
		t.Fatalf("hold discarded a completed read: %+v: %v", state, err)
	}
	e.clk.Add(e.sv.cfg.FollowEvery)
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	if len(e.sv.notificationJobs) != 0 {
		t.Fatal("notification read started during the shared forge hold")
	}
	e.clk.Add(forgeHoldMin)
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	if e.sv.notificationJobs[key] == nil {
		t.Fatal("notification read did not resume after the hold")
	}
}

func TestNotificationErrorsSetSharedForgeHold(t *testing.T) {
	parallelForgeTest(t)
	for _, limited := range []bool{true, false} {
		t.Run(map[bool]string{true: "rate limit", false: "ordinary error"}[limited], func(t *testing.T) {
			e, tf, l, _ := newThreadEnv(t)
			f := &notificationForge{threadForge: tf, err: errors.New("network unavailable")}
			if limited {
				f.err = devlane.ErrRateLimited
			}
			e.sv.cfg.Forge, e.cfg.Forge = f, f
			key, _, _, err := e.sv.notificationKey(l)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.SetMeta(e.sv.S.DB, key, `{"ETag":"saved","Since":"2026-01-01T00:00:00Z"}`); err != nil {
				t.Fatal(err)
			}
			if err := e.sv.pollNotifications(); err != nil {
				t.Fatal(err)
			}
			<-e.sv.notificationJobs[key].done
			if err := store.ReopenForgePR(e.sv.S.DB, l.ID); err != nil {
				t.Fatal(err)
			}
			if err := e.sv.pollForge(); err != nil {
				t.Fatal(err)
			}
			if limited && (e.sv.forgeHold != e.clk.Now()+forgeHoldMin || len(e.sv.forgeJobs) != 0) {
				t.Fatalf("notification limit did not stop PR reads: hold %d, jobs %d", e.sv.forgeHold, len(e.sv.forgeJobs))
			}
			if !limited && e.sv.forgeHold != 0 {
				t.Fatal("ordinary notification error paused the forge")
			}
			state, err := readNotificationState(e.sv.S.DB, key)
			if err != nil || state.ETag != "saved" || state.Since != "2026-01-01T00:00:00Z" || !state.Fallback {
				t.Fatalf("failed notification read lost its cursors or fallback: %+v: %v", state, err)
			}
		})
	}
}

// A notification read mostly answers 304 Not Modified. That success says
// nothing about the rate limit a PR read or thread write hit, so it must not
// reset the shared backoff's growth.
func TestNotificationSuccessKeepsForgeBackoff(t *testing.T) {
	parallelForgeTest(t)
	e, tf, l, _ := newThreadEnv(t)
	f := &notificationForge{threadForge: tf, notifications: devlane.PRNotifications{ETag: "unchanged"}}
	e.sv.cfg.Forge, e.cfg.Forge = f, f
	key, _, _, err := e.sv.notificationKey(l)
	if err != nil {
		t.Fatal(err)
	}
	e.sv.forgeResult(devlane.ErrRateLimited)
	e.clk.Add(forgeHoldMin)
	grown := e.sv.forgeHoldFor
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	<-e.sv.notificationJobs[key].done
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	if state, err := readNotificationState(e.sv.S.DB, key); err != nil || state.ETag != "unchanged" {
		t.Fatalf("notification read not recorded: %+v: %v", state, err)
	}
	if e.sv.forgeHoldFor != grown {
		t.Fatalf("a notification success reset the forge backoff from %d to %d", grown, e.sv.forgeHoldFor)
	}
	e.sv.forgeResult(devlane.ErrRateLimited)
	if e.sv.forgeHoldFor != 2*grown {
		t.Fatalf("the next rate limit held for %ds, want %ds", e.sv.forgeHoldFor, 2*grown)
	}
}

func TestNotificationsRetrySummaryOnFollowCadence(t *testing.T) {
	parallelForgeTest(t)
	for _, mode := range []string{"auto", "ask"} {
		t.Run(mode, func(t *testing.T) {
			e, ff := newFollowEnv(t)
			l, head, _ := e.following(ff)
			e.repoChecks(devlane.RepoConfig{PRReplies: mode})
			f := &notificationForge{threadForge: &threadForge{followForge: ff}}
			e.sv.cfg.Forge, e.cfg.Forge = f, f
			st := green(l, head)
			st.Comments = []devlane.PRNote{{ID: 5, Author: "reviewer", Body: "Is this guarded?"}}
			f.set(l.PRURL, st)
			if err := store.ReopenForgePR(e.sv.S.DB, l.ID); err != nil {
				t.Fatal(err)
			}
			e.notificationTick()
			f.mu.Lock()
			f.postErr = errors.New("HTTP 502")
			f.mu.Unlock()
			e.round(ff, l, e.launches(2), "", "Already guarded.")
			if mode == "ask" {
				e.send(CmdApproveReplies, l.ID, e.replySelection(l.ID))
				e.notificationTick()
			}
			var status string
			wantStatus := "intent"
			if mode == "ask" {
				wantStatus = "approved"
			}
			if err := e.sv.S.DB.QueryRow(`SELECT status FROM effects WHERE lane_id = ? AND kind = 'reply'`, l.ID).
				Scan(&status); err != nil || status != wantStatus {
				t.Fatalf("failed summary was not pending: %q: %v", status, err)
			}
			read, err := store.GetForgePR(e.sv.S.DB, l.ID)
			if err != nil || read.LastError != "" || read.NextAt <= e.clk.Now() {
				t.Fatalf("PR read did not succeed independently of the failed post: %+v: %v", read, err)
			}
			f.mu.Lock()
			f.postErr = nil
			f.mu.Unlock()
			before := f.count()
			e.clk.Add(e.sv.cfg.FollowEvery - 1)
			e.notificationTick()
			if f.count() != before || len(f.posts()) != 0 {
				t.Fatal("summary retried before the follow interval")
			}
			e.clk.Add(1)
			e.notificationTick()
			if posts := f.posts(); len(posts) != 1 || !strings.Contains(posts[0], "Already guarded.") {
				t.Fatalf("pending summary waited for the sweep with an unchanged feed: %q", posts)
			}
			before = f.count()
			e.clk.Add(e.sv.cfg.FollowEvery)
			e.notificationTick()
			if f.count() != before || len(f.posts()) != 1 {
				t.Fatal("completed summary kept forcing reads or duplicated its reply")
			}
		})
	}
}

func TestNotificationsKeepPendingCIAndMovedHeadsOnFollowCadence(t *testing.T) {
	parallelForgeTest(t)
	for _, mode := range []string{"run", "check", "moved"} {
		t.Run(mode, func(t *testing.T) {
			e, tf, l, head := newThreadEnv(t)
			e.declare(e.launches(2), worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "Already guarded."}}})
			e.forgeTick()
			f := &notificationForge{threadForge: tf}
			e.sv.cfg.Forge, e.cfg.Forge = f, f
			st := green(l, head)
			switch mode {
			case "run":
				st.Runs[0].Result = devlane.CIPending
			case "check":
				st.Checks = []devlane.CICheck{{Name: "external", Result: devlane.CIPending}}
			case "moved":
				st.Head = "outside-head"
			}
			f.set(l.PRURL, st)
			if err := store.ReopenForgePR(e.sv.S.DB, l.ID); err != nil {
				t.Fatal(err)
			}
			e.notificationTick()
			before := f.count()
			e.clk.Add(e.sv.cfg.FollowEvery)
			e.notificationTick()
			if f.count() <= before {
				t.Fatal("in-flight CI or a head confirmation waited for the 15-minute sweep")
			}
			if mode == "moved" {
				e.want(l.ID, "parked/follow")
			}
		})
	}
}

func TestNotificationsFullOldPageDoesNotDirtyOwnedPR(t *testing.T) {
	parallelForgeTest(t)
	e, tf, l, _ := newThreadEnv(t)
	r := e.launches(2)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "Already guarded."}}})
	e.tick()
	e.forgeTick()
	row := `{"updated_at":"2026-01-01T00:00:00Z","subject":{"type":"PullRequest","url":"https://api.github.com/repos/o/r/pulls/1"}}`
	body := "[" + strings.Repeat(row+",", 99) + row + "]"
	bin := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat <<'EOF'\nHTTP/2.0 200 OK\nETag: newer\n\n"+body+"\nEOF\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &notificationForge{threadForge: tf, gh: &devlane.GH{Bin: bin}}
	e.sv.cfg.Forge = f
	key, _, _, err := e.sv.notificationKey(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetMeta(e.sv.S.DB, key, `{"LastModified":"older","Since":"2026-01-02T00:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	before := f.count()
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.notificationTick()
	if dirty, err := store.Meta(e.sv.S.DB, "pr_dirty:"+l.ID); err != nil || dirty || f.count() != before {
		t.Fatalf("full old page dirtied an owned PR: dirty=%v reads=%d, want %d: %v", dirty, f.count(), before, err)
	}
}

func TestNotificationsSkipUnchangedAndSweep(t *testing.T) {
	e, tf, l, _ := newThreadEnv(t)
	r := e.launches(2)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "Already guarded."}}})
	e.tick()
	f := &notificationForge{threadForge: tf, notifications: devlane.PRNotifications{
		ETag: "cursor-1", Since: "2026-01-01T00:00:00Z",
	}}
	e.sv.cfg.Forge = f
	e.cfg.Forge = f
	key, _, _, err := e.sv.notificationKey(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetMeta(e.sv.S.DB, key, `{"LastModified":"legacy-date","Since":"2025-12-31T00:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	e.notificationTick()
	if first := f.cursors[0]; first.ETag != "" || first.Since != "2025-12-31T00:00:00Z" {
		t.Fatalf("legacy date was reused as an ETag or its since cursor was lost: %+v", first)
	}
	before := f.count()
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.notificationTick()
	if f.count() != before {
		t.Fatal("unchanged feed reread the PR")
	}
	f.nmu.Lock()
	f.notifications = devlane.PRNotifications{ETag: "cursor-2", Since: "2026-01-02T00:00:00Z", URLs: []string{
		"https://github.com/o/r/pull/999", // not enrolled
	}}
	f.nmu.Unlock()
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.notificationTick()
	if f.count() != before {
		t.Fatal("unowned notification caused a PR read")
	}
	f.nmu.Lock()
	f.notifications = devlane.PRNotifications{ETag: "cursor-3", Since: "2026-01-03T00:00:00Z", URLs: []string{l.PRURL}}
	f.nmu.Unlock()
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.notificationTick()
	if f.count() <= before {
		t.Fatal("owned notification was lost")
	}
	e.waitForge()
	before = f.count()
	f.nmu.Lock()
	f.notifications = devlane.PRNotifications{ETag: "cursor-3", Since: "2026-01-03T00:00:00Z"}
	f.nmu.Unlock()
	e.reopen()
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.notificationTick()
	last := f.cursors[len(f.cursors)-1]
	if last.ETag != "cursor-3" || last.Since != "2026-01-03T00:00:00Z" || f.count() != before {
		t.Fatalf("restart lost cursors or caused a full read: %+v, reads=%d want %d", last, f.count(), before)
	}
	e.clk.Add(901)
	e.notificationTick()
	if f.count() <= before {
		t.Fatal("full sweep did not read the PR")
	}
	if len(f.cursors) < 2 || f.cursors[1].ETag != "cursor-1" || f.cursors[1].Since != "2026-01-01T00:00:00Z" {
		t.Fatalf("conditional cursors %v", f.cursors)
	}
	f.nmu.Lock()
	f.err = errors.New("notifications unavailable")
	f.notifications = devlane.PRNotifications{ETag: "unrecorded", Since: "2099-01-01T00:00:00Z"}
	f.nmu.Unlock()
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.notificationTick()
	state, err := readNotificationState(e.sv.S.DB, key)
	if err != nil || state.ETag != "cursor-3" || state.Since != "2026-01-03T00:00:00Z" {
		t.Fatalf("failed read advanced cursors: %+v: %v", state, err)
	}
}

// A repo with no account reads gh's active login's feed, so it shares one
// key and one read with a repo that names that login. A key no group uses
// any more is deleted at the end of the sweep.
func TestNotificationsEmptyAccountSharesActiveLogin(t *testing.T) {
	parallelForgeTest(t)
	e, tf, l, _ := newThreadEnv(t)
	f := &notificationForge{threadForge: tf, notifications: devlane.PRNotifications{ETag: "shared"}}
	e.sv.cfg.Forge, e.cfg.Forge = f, f
	if got := e.sv.forgeLogins["github.com\x00"]; got != "kernel-bot" {
		t.Fatalf("the follow read cached active login %q, want kernel-bot", got)
	}
	// l's repo names the active login. A second lane is in a repo with no
	// account.
	if err := store.SetRepoAccount(e.sv.S.DB, l.Repo, "kernel-bot"); err != nil {
		t.Fatal(err)
	}
	other := *l
	// The empty-account lane is listed first, so a read from the first
	// lane's dir would run without the named account's token.
	other.ID, other.Repo, other.PRURL, other.CreatedAt = "lother1", t.TempDir(), "https://github.com/o/r2/pull/2", l.CreatedAt-1
	if err := store.InsertLane(e.sv.S.DB, &other); err != nil {
		t.Fatal(err)
	}
	if rc, err := devlane.LoadRepoConfig(e.sv.S.DB, other.Repo); err != nil || rc.Account != "" {
		t.Fatalf("second repo has account %q: %v", rc.Account, err)
	}
	const want = "pr_notifications:github.com:kernel-bot"
	stale := []string{"pr_notifications:github.com:", "pr_notifications:github.com:old-account"}
	for _, k := range stale {
		if err := store.SetMeta(e.sv.S.DB, k, `{"ETag":"old"}`); err != nil {
			t.Fatal(err)
		}
	}
	for _, x := range []*store.Lane{l, &other} {
		if key, _, _, err := e.sv.notificationKey(x); err != nil || key != want {
			t.Fatalf("lane %s: key %q, want %q: %v", x.ID, key, want, err)
		}
	}
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	if len(e.sv.notificationJobs) != 1 || e.sv.notificationJobs[want] == nil {
		t.Fatalf("notification reads started under %v, want one under %s", slices.Collect(maps.Keys(e.sv.notificationJobs)), want)
	}
	<-e.sv.notificationJobs[want].done
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	f.nmu.Lock()
	reads := len(f.cursors)
	f.nmu.Unlock()
	if reads != 1 {
		t.Fatalf("the feed was read %d times, want once", reads)
	}
	if f.dirs[0] != l.Repo {
		t.Fatalf("the feed was read in %s, want %s, whose repo names the account", f.dirs[0], l.Repo)
	}
	keys, err := store.MetaKeys(e.sv.S.DB, "pr_notifications:")
	if err != nil || !slices.Equal(keys, []string{want}) {
		t.Fatalf("notification keys %v, want only %s: %v", keys, want, err)
	}
	// After a restart the active login isn't known until it's read again.
	// With both repos on gh's active login, no lane has the shared key
	// meanwhile. It stays anyway, and the read puts both lanes back on it.
	if err := store.SetRepoAccount(e.sv.S.DB, l.Repo, ""); err != nil {
		t.Fatal(err)
	}
	delete(e.sv.forgeLogins, "github.com\x00")
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	if keys, err := store.MetaKeys(e.sv.S.DB, "pr_notifications:"); err != nil || !slices.Equal(keys, []string{want}) {
		t.Fatalf("waiting on the login dropped keys: %v: %v", keys, err)
	}
	j := e.sv.loginJobs["github.com"]
	if j == nil {
		t.Fatal("no login read started")
	}
	<-j.done
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	for _, x := range []*store.Lane{l, &other} {
		if key, _, _, err := e.sv.notificationKey(x); err != nil || key != want {
			t.Fatalf("lane %s after the login read: key %q, want %q: %v", x.ID, key, want, err)
		}
	}
}

// loginEnv is a followed lane in a repo with no account, with gh's active
// login not yet known, and a forge whose Login is login.
func loginEnv(t *testing.T, login func(ctx context.Context) (string, error)) (*env, *notificationForge) {
	t.Helper()
	parallelForgeTest(t)
	e, tf, _, _ := newThreadEnv(t)
	f := &notificationForge{threadForge: tf, notifications: devlane.PRNotifications{ETag: "e"}, login: login}
	e.sv.cfg.Forge, e.cfg.Forge = f, f
	delete(e.sv.forgeLogins, "github.com\x00")
	return e, f
}

// pollLogin polls, waits for the login read it started, and polls again to
// take its result.
func (e *env) pollLogin() {
	e.t.Helper()
	if err := e.sv.pollNotifications(); err != nil {
		e.t.Fatal(err)
	}
	j := e.sv.loginJobs["github.com"]
	if j == nil {
		e.t.Fatal("no login read started")
	}
	<-j.done
	if err := e.sv.pollNotifications(); err != nil {
		e.t.Fatal(err)
	}
}

// A login read that fails is tried again only after a sweep, and its
// lanes read no feed meanwhile. An ordinary failure leaves the forge alone.
func TestNotificationLoginFailure(t *testing.T) {
	e, f := loginEnv(t, func(context.Context) (string, error) { return "", errors.New("gh down") })
	e.pollLogin()
	if e.sv.forgeHold != 0 {
		t.Fatal("an ordinary login failure paused the forge")
	}
	if len(e.sv.loginJobs) != 0 || len(e.sv.notificationJobs) != 0 {
		t.Fatalf("read again at once: %d login, %d feed reads", len(e.sv.loginJobs), len(e.sv.notificationJobs))
	}
	e.clk.Add(followSweepSeconds - 1)
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	if len(e.sv.loginJobs) != 0 {
		t.Fatal("login read again within a sweep")
	}
	f.nmu.Lock()
	f.login = func(context.Context) (string, error) { return "kernel-bot", nil }
	f.nmu.Unlock()
	e.clk.Add(1)
	e.pollLogin()
	if got := e.sv.forgeLogins["github.com\x00"]; got != "kernel-bot" {
		t.Fatalf("login after the retry %q", got)
	}
	if e.sv.notificationJobs["pr_notifications:github.com:kernel-bot"] == nil {
		t.Fatal("no feed read once the login was known")
	}
}

// A rate-limited login read holds every forge read, as a PR read would, and
// is read again once that hold ends, not a whole sweep later.
func TestNotificationLoginRateLimited(t *testing.T) {
	e, _ := loginEnv(t, func(context.Context) (string, error) { return "", devlane.ErrRateLimited })
	e.pollLogin()
	if e.sv.forgeHold != e.clk.Now()+forgeHoldMin {
		t.Fatalf("forge hold %d, want %d", e.sv.forgeHold, e.clk.Now()+forgeHoldMin)
	}
	e.clk.Add(forgeHoldMin)
	if err := e.sv.pollNotifications(); err != nil {
		t.Fatal(err)
	}
	if e.sv.loginJobs["github.com"] == nil {
		t.Fatal("no login read once the forge hold ended")
	}
}

// A login read in flight isn't started again, and stopForge cancels it and
// waits for it to end.
func TestNotificationLoginInFlight(t *testing.T) {
	e, f := loginEnv(t, func(ctx context.Context) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	for range 3 {
		if err := e.sv.pollNotifications(); err != nil {
			t.Fatal(err)
		}
	}
	j := e.sv.loginJobs["github.com"]
	if j == nil {
		t.Fatal("no login read started")
	}
	// Login runs in the job's goroutine, so wait for it to have started.
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		f.nmu.Lock()
		n := f.logins
		f.nmu.Unlock()
		if n > 0 || time.Since(start) > 5*time.Second {
			break
		}
	}
	time.Sleep(50 * time.Millisecond) // time for a second read to start, were one started
	f.nmu.Lock()
	n := f.logins
	f.nmu.Unlock()
	if n != 1 {
		t.Fatalf("login read %d times, want once", n)
	}
	e.sv.stopForge()
	select {
	case <-j.done:
	default:
		t.Fatal("stopForge returned with a login read still running")
	}
}
