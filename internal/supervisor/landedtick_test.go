package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// hangSamePR is a forge whose PR rename check hangs until release closes,
// its caller gives up, or 20s pass, so a tick that waits on it fails
// quickTick rather than hanging the test.
type hangSamePR struct {
	renamedFollowForge
	called, release chan struct{}
	calls           *atomic.Int32
}

func (f hangSamePR) SamePR(ctx context.Context, dir, old, current string) (string, error) {
	if f.calls.Add(1) == 1 {
		close(f.called)
	}
	select {
	case <-f.release:
		return f.renamedFollowForge.SamePR(ctx, dir, old, current)
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(20 * time.Second):
		return "", errors.New("gave up")
	}
}

// hungCleanup sets up a done lane whose PR was renamed, so its cleanup
// checks the rename with the forge, and sends the cleanup. The check hangs
// until the test closes the forge's release.
func hungCleanup(t *testing.T) (*env, *store.Lane, hangSamePR, int64) {
	t.Helper()
	const old, current = "https://github.com/old/r/pull/7", "https://github.com/new/r/pull/7"
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	l.State, l.PRURL, l.Follow = "done", old, devlane.FollowOff
	if err := store.SaveLane(e.sv.S.DB, l, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	ff.forge.mu.Lock()
	ff.forge.prs[l.Branch].URL = current
	ff.forge.mu.Unlock()
	f := hangSamePR{renamedFollowForge: renamedFollowForge{followForge: ff, gh: prRenameGH(t)},
		called: make(chan struct{}), release: make(chan struct{}), calls: &atomic.Int32{}}
	e.sv.cfg.Forge = f
	ev, err := Send(e.sv.S, e.clk.Now(), CmdCleanup, l.ID, Command{})
	if err != nil {
		t.Fatal(err)
	}
	quickTick(t, e, "a cleanup's landed check")
	select {
	case <-f.called:
	case <-time.After(10 * time.Second):
		t.Fatal("the cleanup never checked the PR rename")
	}
	return e, l, f, ev
}

// A cleanup's PR check and landed check run off the tick: a hung forge holds
// up no tick, other lanes still launch, and one job runs however many ticks
// pass. Once the forge answers, the cleanup takes the rename and removes the
// worktree.
func TestCleanupLandedCheckOffTick(t *testing.T) {
	e, l, f, ev := hungCleanup(t)
	// Another lane launches while the check hangs. Launching does real
	// work, so rather than time these ticks, the check must still be
	// running once they're done.
	other := e.submit("another task")
	for i := 0; i < 50 && len(e.ad.Launches()) < 2; i++ {
		e.tickOnce()
		time.Sleep(20 * time.Millisecond)
	}
	e.launches(2)
	e.want(other, "running")
	if n, calls := len(e.sv.deliveries), f.calls.Load(); n != 1 || calls != 1 {
		t.Fatalf("%d jobs and %d rename checks, want one of each", n, calls)
	}
	if e.sv.deliveries[ev].ended() {
		t.Fatal("the check ended before the forge answered")
	}
	if got, err := store.GetEvent(e.sv.S.DB, ev); err != nil || got.Status != "claimed" {
		t.Fatalf("cleanup event %+v, %v: want it claimed while the check runs", got, err)
	}

	close(f.release)
	e.tick()
	got, err := store.GetEvent(e.sv.S.DB, ev)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Result, "worktree removed") {
		t.Fatalf("cleanup: %+v", got)
	}
	if l := e.lane(l.ID); l.PRURL != "https://github.com/new/r/pull/7" {
		t.Fatalf("rename not taken: %s", l.PRURL)
	}
	if exists(l.Worktree) {
		t.Fatal("worktree left")
	}
}

// A discard stops a cleanup's hung landed check rather than waiting it out.
func TestDiscardStopsCleanupLandedCheck(t *testing.T) {
	e, l, _, _ := hungCleanup(t)
	if _, err := Send(e.sv.S, e.clk.Now(), CmdDiscard, l.ID, Command{}); err != nil {
		t.Fatal(err)
	}
	quickTick(t, e, "a discarded lane's landed check")
	e.tick()
	if l := e.lane(l.ID); l.WorktreeState != "removed" {
		t.Fatalf("worktree %s after discard", l.WorktreeState)
	}
	if len(e.sv.deliveries) != 0 {
		t.Fatalf("%d jobs left", len(e.sv.deliveries))
	}
}

// A landed check stopped before it ended, as a shutdown stops it, fails its
// event rather than refusing the cleanup, and the retry checks again.
func TestStoppedLandedCheckRetries(t *testing.T) {
	e, l, f, ev := hungCleanup(t)
	for _, j := range e.sv.deliveries {
		j.cancel()
	}
	e.waitDeliveries()
	e.tick()
	got, err := store.GetEvent(e.sv.S.DB, ev)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "pending" || got.LastError != errLandedStopped.Error() {
		t.Fatalf("stopped cleanup: %+v", got)
	}

	close(f.release)
	e.clk.Add(3600)
	if got := cleanedEvent(t, e, ev); !strings.Contains(got.Result, "worktree removed") {
		t.Fatalf("retried cleanup: %+v", got)
	}
	if exists(l.Worktree) {
		t.Fatal("worktree left")
	}
}

// landedRead starts one check per event, after the origin read, and answers
// errDelivering until it ends, without starting another.
func TestLandedReadWaitsForItsJob(t *testing.T) {
	e, l, f, ev := hungCleanup(t)
	job := e.sv.deliveries[ev]
	if job == nil || job.check != "landed" {
		t.Fatalf("job %+v, want the landed check", job)
	}
	l = e.lane(l.ID)
	if _, err := e.sv.landedRead(ev, l); !errors.Is(err, errDelivering) || e.sv.deliveries[ev] != job {
		t.Fatalf("read in flight: %v, job replaced %v", err, e.sv.deliveries[ev] != job)
	}
	close(f.release)
	<-job.done
	res, err := e.sv.landedRead(ev, l)
	if err != nil || e.sv.deliveries[ev] != nil {
		t.Fatalf("ended read: %+v, %v, job kept %v", res, err, e.sv.deliveries[ev] != nil)
	}
	if l.PRURL != "https://github.com/new/r/pull/7" || f.calls.Load() != 1 {
		t.Fatalf("PR %s after %d rename checks", l.PRURL, f.calls.Load())
	}
}

// A landed check's result is about the run and HEAD it checked. If the lane
// ran again or committed after the check but before the tick took its
// result, the cleanup checks again rather than taking the old result and
// deleting the new commit. Either change alone is enough.
func TestStaleLandedCheckRetries(t *testing.T) {
	for _, c := range []struct {
		name        string
		commit, run bool
	}{
		{"run and HEAD", true, true},
		{"HEAD only", true, false},
		{"run only", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, l, ev, release := heldLandedCheck(t)
			// As a retry that ran and failed back to done would leave it: a
			// new run, a commit nothing has pushed, or both.
			if c.commit {
				os.WriteFile(filepath.Join(l.Worktree, "later.txt"), []byte("later\n"), 0o644)
				git(t, l.Worktree, "add", ".")
				git(t, l.Worktree, "commit", "-qm", "add later.txt")
			}
			head := git(t, l.Worktree, "rev-parse", "HEAD")
			if c.run {
				cur := e.lane(l.ID)
				run := &store.Run{LaneID: l.ID, Incarnation: 2, Token: "later", Adapter: "stub", Phase: store.PhaseExited,
					StartedAt: e.clk.Now()}
				if err := store.InsertRun(e.sv.S.DB, run); err != nil {
					t.Fatal(err)
				}
				cur.CurrentRunID = run.ID
				if err := store.SaveLane(e.sv.S.DB, cur, e.clk.Now()); err != nil {
					t.Fatal(err)
				}
			}

			release()
			got, err := store.GetEvent(e.sv.S.DB, ev)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != "pending" || got.LastError != errLandedStale.Error() {
				t.Fatalf("cleanup after the lane changed: %+v", got)
			}
			if !c.commit {
				return // nothing unpushed, so the retry may clean up
			}
			e.clk.Add(3600)
			if got := cleanedEvent(t, e, ev); !strings.Contains(got.Result, "not landed") {
				t.Fatalf("retried cleanup: %+v", got)
			}
			if !exists(l.Worktree) || git(t, l.Worktree, "rev-parse", "HEAD") != head {
				t.Fatal("the new commit is gone")
			}
		})
	}
}

// A HEAD that can't be read once the landed check ends fails the cleanup
// with git's error, not as a stale check.
func TestLandedCheckHeadFails(t *testing.T) {
	e, l, ev, release := heldLandedCheck(t)
	if err := os.WriteFile(filepath.Join(l.Worktree, ".git"), []byte("gitdir: /nonexistent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	release()
	got, err := store.GetEvent(e.sv.S.DB, ev)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "pending" || got.LastError == errLandedStale.Error() || got.LastError == "" {
		t.Fatalf("cleanup with an unreadable HEAD: %+v", got)
	}
}

// heldLandedCheck queues the cleanup of a done lane and holds its landed
// check once the check has run. release lets it end and ticks to take its
// result.
func heldLandedCheck(t *testing.T) (e *env, l *store.Lane, ev int64, release func()) {
	e, ff := newFollowEnv(t)
	l, _, _ = e.following(ff)
	l.State, l.Follow = "done", devlane.FollowOff
	if err := store.SaveLane(e.sv.S.DB, l, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	checked, hold := make(chan struct{}), make(chan struct{})
	e.sv.landedChecked = func(ctx context.Context, _ string) {
		close(checked)
		select {
		case <-hold:
		case <-ctx.Done():
		}
	}
	ev, err := Send(e.sv.S, e.clk.Now(), CmdCleanup, l.ID, Command{})
	if err != nil {
		t.Fatal(err)
	}
	quickTick(t, e, "a cleanup's landed check")
	select {
	case <-checked:
	case <-time.After(10 * time.Second):
		t.Fatal("the landed check never ended")
	}
	return e, l, ev, func() {
		close(hold)
		e.tick()
		e.sv.landedChecked = nil
	}
}
