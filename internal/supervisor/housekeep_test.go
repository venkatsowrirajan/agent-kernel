package supervisor

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/housekeep"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

const testDay = 24 * 60 * 60

// closedUnmerged runs a followed lane to a PR that closes without merging.
func closedUnmerged(t *testing.T) (*env, *followForge, *store.Lane) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	// Far past the test clock's start, so a grace counted from 0 rather
	// than from the close would already be over.
	e.clk.Add(30 * testDay)
	st := green(l, head)
	st.State = "CLOSED"
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.tick()
	v := e.want(l.ID, "done")
	if v.FollowEnd != "closed" || !HasWorktree(v) || !strings.Contains(v.OutcomeReason, "kept for 7 days") {
		t.Fatalf("lane %+v", v)
	}
	return e, ff, v
}

// A PR closed without merging keeps its worktree through the grace period,
// then the kernel cleans up through the guards.
func TestUnmergedCleanupAfterGrace(t *testing.T) {
	e, _, l := closedUnmerged(t)
	e.clk.Add(6 * testDay)
	e.tick()
	e.tick()
	if v := e.want(l.ID, "done"); !HasWorktree(v) {
		t.Fatal("cleaned up inside the grace period")
	}
	e.clk.Add(testDay + UnmergedEvery)
	e.tick()
	e.tick()
	v := e.want(l.ID, "closed")
	if v.WorktreeState != "removed" || HasWorktree(v) || !strings.Contains(v.OutcomeReason, "closed without merging; cleaned up") {
		t.Fatalf("lane %+v", v)
	}
	if _, err := os.Stat(housekeep.ScratchDir(e.cfg.Home, l.ID)); !os.IsNotExist(err) {
		t.Fatalf("scratch dir kept: %v", err)
	}
}

// A guard that refuses leaves the lane done with its worktree and says why,
// and the kernel doesn't try again.
func TestUnmergedCleanupRefused(t *testing.T) {
	e, _, l := closedUnmerged(t)
	if err := os.WriteFile(filepath.Join(l.Worktree, "wip.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.clk.Add(7*testDay + UnmergedEvery)
	e.tick()
	e.tick()
	v := e.want(l.ID, "done")
	if !HasWorktree(v) || !strings.Contains(v.OutcomeReason, "closed without merging; cleanup refused: not landed: uncommitted changes") {
		t.Fatalf("lane %+v", v)
	}
	if k := attnKinds(e, l.ID); k != AttnCleanupRefused {
		t.Fatalf("attention %q", k)
	}
	// Fixed by hand, it still waits for the user: one try per PR.
	os.Remove(filepath.Join(l.Worktree, "wip.txt"))
	e.clk.Add(testDay + UnmergedEvery)
	e.tick()
	e.tick()
	if v := e.want(l.ID, "done"); !HasWorktree(v) {
		t.Fatal("cleaned up on a second try")
	}
}

// A PR reopened after it closed stops the cleanup: the kernel no longer
// follows it, so nothing else would notice.
func TestUnmergedCleanupReopened(t *testing.T) {
	e, ff, l := closedUnmerged(t)
	head := git(t, l.Worktree, "rev-parse", "HEAD")
	ff.set(l.PRURL, green(l, head))
	e.clk.Add(7*testDay + UnmergedEvery)
	e.tick()
	e.tick()
	v := e.want(l.ID, "done")
	if !HasWorktree(v) || !strings.Contains(v.OutcomeReason, "cleanup refused: "+l.PRURL+" is open now") {
		t.Fatalf("lane %+v", v)
	}
}

// A worker gets a private tmp dir of its run's own as TMPDIR, and it goes
// when the run ends.
func TestRunTmpGoesWithRun(t *testing.T) {
	e := newEnv(t, adapter.Caps{}, nil)
	id := e.submit("Add hello.txt")
	e.tick()
	r := e.launches(1)
	d := r.Spec.Scratch
	if fi, err := os.Stat(d); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("run tmp dir %q: %v", d, err)
	}
	if strings.HasPrefix(d, e.cfg.Home+"/") {
		t.Fatalf("run tmp dir %s is inside the kernel home", d)
	}
	os.WriteFile(filepath.Join(d, "go-build1"), []byte("x"), 0o600)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "nothing to do"})
	e.tick()
	e.want(id, "done")
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatalf("run ended but its tmp dir is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.Spec.RunDir, housekeep.RunTmp)); !os.IsNotExist(err) {
		t.Fatalf("record kept: %v", err)
	}
}

// endRun leaves the tmp dir while its transaction is open, so removing a big
// tree doesn't hold the store's write lock, and the dir goes after.
func TestRunTmpGoesAfterTx(t *testing.T) {
	e := newEnv(t, adapter.Caps{}, nil)
	id := e.submit("Add hello.txt")
	e.tick()
	d := e.launches(1).Spec.Scratch
	r, err := store.GetRun(e.sv.S.DB, e.lane(id).CurrentRunID)
	if err != nil {
		t.Fatal(err)
	}
	err = e.sv.S.Tx(func(tx *sql.Tx) error {
		if err := e.sv.endRun(tx, r, "test"); err != nil {
			return err
		}
		if _, err := os.Stat(d); err != nil {
			t.Errorf("tmp dir removed inside the transaction: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatalf("run ended but its tmp dir is still there: %v", err)
	}
}

// Each run gets a fresh tmp dir, and a lost run's goes too.
func TestRunTmpPerRun(t *testing.T) {
	e := newEnv(t, hooked, nil)
	id := e.submit("Add hello.txt")
	e.tick()
	r1 := e.launches(1)
	crash(t, r1)
	e.tick()
	e.tick()
	e.want(id, "queued")
	e.clk.Add(e.sv.cfg.RelaunchBackoff)
	e.tick()
	r2 := e.launches(2)
	if r2.Spec.Scratch == "" || r2.Spec.Scratch == r1.Spec.Scratch {
		t.Fatalf("runs share tmp dir %q", r1.Spec.Scratch)
	}
	if _, err := os.Stat(r1.Spec.Scratch); !os.IsNotExist(err) {
		t.Fatalf("lost run's tmp dir kept: %v", err)
	}
	if _, err := os.Stat(r2.Spec.Scratch); err != nil {
		t.Fatal(err)
	}
}

// A launch that fails before its run is recorded removes the run's tmp dir.
func TestRunTmpGoesWithFailedLaunch(t *testing.T) {
	e := newEnv(t, adapter.Caps{}, nil)
	var d string
	e.ad.OnPrepare = func(s adapter.LaunchSpec) { d = s.Scratch }
	e.ad.PrepareErr = errors.New("trust store locked")
	id := e.submit("Add hello.txt")
	e.tick()
	e.want(id, "failed")
	if d == "" {
		t.Fatal("Prepare saw no tmp dir")
	}
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatalf("failed launch left its tmp dir: %v", err)
	}
}

// A supervisor that starts removes the tmp dirs recorded for runs that are no
// longer live, and nothing else.
func TestRunTmpSweptOnRestart(t *testing.T) {
	e := newEnv(t, adapter.Caps{}, nil)
	e.submit("Add hello.txt")
	e.tick()
	live := e.launches(1).Spec.Scratch
	gone := filepath.Join(e.cfg.Home, "runs", "lgone", "1")
	left, err := housekeep.MakeRunTmp(gone)
	if err != nil {
		t.Fatal(err)
	}
	// No run records this one, so only a sweep that globbed for run tmp dirs
	// by name, not by record, would take it.
	unrelated, err := os.MkdirTemp(filepath.Dir(left), "ak-run-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(unrelated) })
	e.reopen()
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Fatalf("leftover tmp dir kept: %v", err)
	}
	for _, d := range []string{live, unrelated} {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("restart removed %s: %v", d, err)
		}
	}
}

// A scratch dir a kernel before run tmp dirs made goes with the worktree on
// cleanup.
func TestScratchFollowsWorktree(t *testing.T) {
	e := newEnv(t, adapter.Caps{}, nil)
	id := e.submit("Add hello.txt")
	e.tick()
	r := e.launches(1)
	d := housekeep.ScratchDir(e.cfg.Home, id)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(d, "go-build1"), []byte("x"), 0o600)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "nothing to do"})
	e.tick()
	e.want(id, "done")
	e.send(CmdCleanup, id, Command{})
	e.want(id, "closed")
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatalf("scratch dir kept: %v", err)
	}
}

// A done lane whose PR didn't close, here one the captain stopped
// following, keeps its worktree past the grace period.
func TestUnmergedCleanupOnlyClosedPRs(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOff})
	e.want(l.ID, "done")
	e.clk.Add(8 * testDay)
	e.tick()
	e.tick()
	var n int
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE dedup_key LIKE 'unmerged-cleanup:%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d unmerged cleanups queued: %v", n, err)
	}
	if v := e.want(l.ID, "done"); !HasWorktree(v) {
		t.Fatal("worktree removed")
	}
}

// unmergedQueued counts the closed-unmerged cleanups queued for lane id.
func (e *env) unmergedQueued(id string) int {
	e.t.Helper()
	var n int
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE dedup_key LIKE ?`,
		"unmerged-cleanup:"+id+":%").Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// The grace period counts from the close, up to the second.
func TestUnmergedCleanupGraceBoundary(t *testing.T) {
	e, _, l := closedUnmerged(t)
	since, err := store.EnteredState(e.sv.S.DB, l.ID, "done")
	if err != nil {
		t.Fatal(err)
	}
	grace := int64(e.sv.cfg.Keep.UnmergedDays) * testDay
	if err := e.sv.queueUnmergedCleanups(since + grace - 1); err != nil || e.unmergedQueued(l.ID) != 0 {
		t.Fatalf("queued a second early: %v", err)
	}
	if err := e.sv.queueUnmergedCleanups(since + grace); err != nil || e.unmergedQueued(l.ID) != 1 {
		t.Fatalf("not queued once the grace was over: %v", err)
	}
}

// A PR the kernel can't read at cleanup time is a refusal, not a cleanup.
func TestUnmergedCleanupUnreadablePR(t *testing.T) {
	e, ff, l := closedUnmerged(t)
	ff.mu.Lock()
	ff.err = errors.New("gh: rate limited")
	ff.mu.Unlock()
	e.clk.Add(7*testDay + UnmergedEvery)
	e.tick()
	e.tick()
	v := e.want(l.ID, "done")
	if !HasWorktree(v) || !strings.Contains(v.OutcomeReason, "cleanup refused: cannot read "+l.PRURL) {
		t.Fatalf("lane %+v", v)
	}
}

// A PR that merged after the kernel stopped following it is cleaned up as
// a merge.
func TestUnmergedCleanupMergedAfterAll(t *testing.T) {
	e, ff, l := closedUnmerged(t)
	st := green(l, git(t, l.Worktree, "rev-parse", "HEAD"))
	st.State = "MERGED"
	ff.set(l.PRURL, st)
	e.clk.Add(7*testDay + UnmergedEvery)
	e.tick()
	e.tick()
	v := e.want(l.ID, "closed")
	if v.FollowEnd != "merged" || !strings.Contains(v.OutcomeReason, l.PRURL+" merged; cleaned up") {
		t.Fatalf("lane %+v", v)
	}
}

// A PR that merged after all but fails a guard is recorded as merged, so the
// reason and FollowEnd agree.
func TestUnmergedCleanupMergedRefused(t *testing.T) {
	e, ff, l := closedUnmerged(t)
	st := green(l, git(t, l.Worktree, "rev-parse", "HEAD"))
	st.State = "MERGED"
	ff.set(l.PRURL, st)
	if err := os.WriteFile(filepath.Join(l.Worktree, "wip.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.clk.Add(7*testDay + UnmergedEvery)
	e.tick()
	e.tick()
	v := e.want(l.ID, "done")
	if v.FollowEnd != "merged" || !HasWorktree(v) || !strings.Contains(v.OutcomeReason, l.PRURL+" merged; cleanup refused") {
		t.Fatalf("lane %+v", v)
	}
	if k := attnKinds(e, l.ID); k != AttnCleanupRefused {
		t.Fatalf("attention %q", k)
	}
}

// A commit made after the close and never pushed stops the cleanup.
func TestUnmergedCleanupUnpushedCommit(t *testing.T) {
	e, _, l := closedUnmerged(t)
	os.WriteFile(filepath.Join(l.Worktree, "later.txt"), []byte("later\n"), 0o644)
	git(t, l.Worktree, "add", "later.txt")
	git(t, l.Worktree, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "later")
	e.clk.Add(7*testDay + UnmergedEvery)
	e.tick()
	e.tick()
	v := e.want(l.ID, "done")
	if !HasWorktree(v) || !strings.Contains(v.OutcomeReason, "cleanup refused: not landed") {
		t.Fatalf("lane %+v", v)
	}
}

// A branch deleted from origin after the close leaves its commits only in
// the worktree, so the cleanup is refused.
func TestUnmergedCleanupOriginBranchDeleted(t *testing.T) {
	e, _, l := closedUnmerged(t)
	git(t, e.origin, "branch", "-D", l.Branch)
	e.clk.Add(7*testDay + UnmergedEvery)
	e.tick()
	e.tick()
	v := e.want(l.ID, "done")
	if !HasWorktree(v) || !strings.Contains(v.OutcomeReason, "cleanup refused: not landed") {
		t.Fatalf("lane %+v", v)
	}
}

// A cleanup event that isn't this close's is refused and changes nothing.
func TestUnmergedCleanupWrongEvent(t *testing.T) {
	e, _, l := closedUnmerged(t)
	if _, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "kernel", Type: "kernel.cleanup",
		LaneID: l.ID, DedupKey: "unmerged-cleanup:" + l.ID + ":" + l.PRURL + ":1"}); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if v := e.want(l.ID, "done"); !HasWorktree(v) || strings.Contains(v.OutcomeReason, "cleanup") && !strings.Contains(v.OutcomeReason, "kept for") {
		t.Fatalf("lane %+v", v)
	}
}

// After a refused try, following the lane again and a second close start a
// new grace period with a try of its own.
func TestUnmergedCleanupSecondClose(t *testing.T) {
	e, ff, l := closedUnmerged(t)
	head := git(t, l.Worktree, "rev-parse", "HEAD")
	ff.set(l.PRURL, green(l, head)) // reopened
	e.clk.Add(7*testDay + UnmergedEvery)
	e.tick()
	e.tick()
	if v := e.want(l.ID, "done"); !strings.Contains(v.OutcomeReason, "is open now") {
		t.Fatalf("lane %+v", v)
	}
	e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOn})
	e.want(l.ID, "following")
	st := green(l, head)
	st.State = "CLOSED"
	ff.set(l.PRURL, st)
	for i := 0; i < 5 && e.lane(l.ID).State != "done"; i++ {
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
		e.tick()
	}
	if v := e.want(l.ID, "done"); v.FollowEnd != "closed" || !strings.Contains(v.OutcomeReason, "kept for 7 days") {
		t.Fatalf("lane %+v", v)
	}
	e.clk.Add(7*testDay + UnmergedEvery)
	e.tick()
	e.tick()
	if v := e.want(l.ID, "closed"); !strings.Contains(v.OutcomeReason, "closed without merging; cleaned up") {
		t.Fatalf("lane %+v", v)
	}
}

// A judge run's tmp dir goes when the judge lane closes.
func TestJudgeScratchRemoved(t *testing.T) {
	parallelForgeTest(t)
	e, id, rv := reviewFindings(t, judgeCaps, map[string][]string{ClassReviewDone: {"rule", "cheap", "strong"}}, blockingAndNit())
	j := id + "-j1"
	r := e.judgeRun(j)
	if r == nil {
		t.Fatal("judge never launched")
	}
	d := r.Spec.Scratch
	if _, err := os.Stat(d); err != nil {
		t.Fatal(err)
	}
	e.answer(j, worker.Judgement{Action: "fix", Confidence: "high", Reason: "a real bug",
		Subject: worker.JudgeSubject{Head: rv.StartAt, Occurrence: rv.ID},
		Items: []store.VerdictItem{{Ref: 1, Disposition: "must_fix", Note: "check the error first"},
			{Ref: 2, Disposition: "nit"}}})
	e.want(j, "closed")
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatalf("judge lane closed but its tmp dir is still there: %v", err)
	}
}

// A grace set away from its default is part of the fingerprint, so a
// supervisor started with another value shows as stale.
func TestUnmergedGraceFingerprinted(t *testing.T) {
	for val, want := range map[string]string{"14": "14", "7": "", "": ""} {
		f := EnvFingerprint(func(k string) string {
			if k == housekeep.UnmergedEnv {
				return val
			}
			return ""
		}, t.TempDir(), "/ak")
		if got := f.Env[housekeep.UnmergedEnv]; got != want {
			t.Errorf("%q: fingerprint has %q, want %q", val, got, want)
		}
	}
}

// housekeep prunes old hook events at most once a PruneEvery, and not at
// all with KeepEvents set.
func TestHousekeepPrunesDaily(t *testing.T) {
	e := newEnv(t, hooked, nil)
	db := e.sv.S.DB
	if err := store.InsertLane(db, &store.Lane{ID: "lprune", Pack: "dev", State: "closed"}); err != nil {
		t.Fatal(err)
	}
	r := &store.Run{LaneID: "lprune", Incarnation: 1, Token: "prune-tok", Phase: store.PhaseExited}
	if err := store.InsertRun(db, r); err != nil {
		t.Fatal(err)
	}
	n := 0
	// hooks adds an old done hook event of the exited run, then a newer
	// event so the old one isn't the newest row, and returns the old one.
	hooks := func() int64 {
		t.Helper()
		var ids [2]int64
		for i := range ids {
			n++
			id, _, err := store.InsertEvent(db, 0, store.NewEvent{Source: "hook", Type: "hook.activity",
				LaneID: "lprune", RunID: r.ID, DedupKey: fmt.Sprint("hook:prune:", n)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE events SET status = 'done' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
			ids[i] = id
		}
		return ids[0]
	}
	there := func(id int64) bool {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE id = ?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	e.clk.Add(10 * testDay)
	first := hooks()
	// Two days old, inside the default three-day window.
	recent, _, err := store.InsertEvent(db, e.clk.Now()-2*testDay, store.NewEvent{Source: "hook", Type: "hook.activity",
		LaneID: "lprune", RunID: r.ID, DedupKey: "hook:prune:recent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE events SET status = 'done' WHERE id = ?`, recent); err != nil {
		t.Fatal(err)
	}
	hooks() // so recent isn't the newest row
	if err := e.sv.housekeep(); err != nil {
		t.Fatal(err)
	}
	if there(first) {
		t.Fatal("an old hook event of an exited run wasn't pruned")
	}
	if !there(recent) {
		t.Fatal("a hook event inside the window was pruned")
	}
	second := hooks()
	e.clk.Add(PruneEvery - 1)
	if err := e.sv.housekeep(); err != nil {
		t.Fatal(err)
	}
	if !there(second) {
		t.Fatal("pruned again within a day")
	}
	e.clk.Add(1)
	if err := e.sv.housekeep(); err != nil {
		t.Fatal(err)
	}
	if there(second) {
		t.Fatal("no prune a day later")
	}
	e.sv.cfg.Keep.KeepEvents = true
	third := hooks()
	e.clk.Add(PruneEvery)
	if err := e.sv.housekeep(); err != nil {
		t.Fatal(err)
	}
	if !there(third) {
		t.Fatal("pruned with KeepEvents set")
	}
}

// A prune that fails doesn't fail the tick, so the heartbeat goes on, and
// it's tried again after PruneRetry rather than on every tick.
func TestHousekeepPruneFailure(t *testing.T) {
	var logs bytes.Buffer
	e := newEnv(t, hooked, func(c *Config) { c.Log = log.New(&logs, "", 0) })
	db := e.sv.S.DB
	if _, err := db.Exec(`CREATE TRIGGER no_prune BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT, 'disk on fire'); END`); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertLane(db, &store.Lane{ID: "lprune", Pack: "dev", State: "closed"}); err != nil {
		t.Fatal(err)
	}
	r := &store.Run{LaneID: "lprune", Incarnation: 1, Token: "prune-tok", Phase: store.PhaseExited}
	if err := store.InsertRun(db, r); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		id, _, err := store.InsertEvent(db, 0, store.NewEvent{Source: "hook", Type: "hook.activity",
			LaneID: "lprune", RunID: r.ID, DedupKey: fmt.Sprint("hook:prune:", i)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE events SET status = 'done' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	e.clk.Add(10 * testDay)
	if err := e.sv.Tick(); err != nil {
		t.Fatalf("a failed prune failed the tick: %v", err)
	}
	if e.sv.beatAt != e.clk.Now() {
		t.Fatalf("the heartbeat is at %d, want %d", e.sv.beatAt, e.clk.Now())
	}
	if !strings.Contains(logs.String(), "pruning events: ") ||
		!strings.Contains(logs.String(), "pruned 0 hook events, 0 timers and 0 finished notes first") {
		t.Fatalf("the failure wasn't logged:\n%s", logs.String())
	}
	if e.sv.pruneNext != e.clk.Now()+PruneRetry {
		t.Fatalf("next prune at %d, want %d", e.sv.pruneNext, e.clk.Now()+PruneRetry)
	}
	if _, err := db.Exec(`DROP TRIGGER no_prune`); err != nil {
		t.Fatal(err)
	}
	e.clk.Add(PruneRetry)
	if err := e.sv.housekeep(); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE run_id = ?`, r.ID).Scan(&left); err != nil || left != 1 {
		t.Fatalf("%d events left after the retry, want the newest only: %v", left, err)
	}
}
