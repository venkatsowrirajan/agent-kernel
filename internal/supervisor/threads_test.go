package supervisor

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

type threadForge struct {
	*followForge
	threads       []devlane.PRThread
	resolved      []string
	order         []string
	remote        string
	resolveErr    error
	beforeReply   func()
	beforeRead    func(context.Context) error
	beforePost    func(context.Context) error
	beforeResolve func(context.Context) error
}

func (f *threadForge) ReviewThreads(ctx context.Context, _, _ string) ([]devlane.PRThread, error) {
	if f.beforeRead != nil {
		if err := f.beforeRead(ctx); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.threads)
	for i := range out {
		out[i].Comments = slices.Clone(out[i].Comments)
	}
	return out, nil
}

func (f *threadForge) ReviewThread(ctx context.Context, dir, url, id string) (devlane.PRThread, error) {
	threads, err := f.ReviewThreads(ctx, dir, url)
	if err != nil {
		return devlane.PRThread{}, err
	}
	for _, thread := range threads {
		if thread.ID == id {
			f.mu.Lock()
			if st := f.st[url]; st != nil {
				thread.PRState = st.State
			}
			f.mu.Unlock()
			return thread, nil
		}
	}
	return devlane.PRThread{}, fmt.Errorf("thread %s is absent", id)
}

func (f *threadForge) ReplyThread(ctx context.Context, dir, url, thread, body string) error {
	if f.beforePost != nil {
		if err := f.beforePost(ctx); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.postErr != nil {
		return f.postErr
	}
	if f.beforeReply != nil {
		f.beforeReply()
	}
	f.order = append(f.order, "reply")
	f.posted = append(f.posted, body)
	for i := range f.threads {
		if f.threads[i].ID == thread {
			f.threads[i].Comments = append(f.threads[i].Comments, devlane.ThreadComment{
				ID: "kernel-reply", Author: "kernel-bot", Body: body})
		}
	}
	return nil
}

func (f *threadForge) ResolveThread(ctx context.Context, dir, url, thread string) error {
	if f.beforeResolve != nil {
		if err := f.beforeResolve(ctx); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resolveErr != nil {
		return f.resolveErr
	}
	f.order = append(f.order, "resolve")
	f.resolved = append(f.resolved, thread)
	for i := range f.threads {
		if f.threads[i].ID == thread {
			f.threads[i].Resolved = true
		}
	}
	return nil
}

func newThreadEnv(t *testing.T) (*env, *threadForge, *store.Lane, string) {
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	l.PRURL = "https://github.com/o/r/pull/1"
	ff.forge.mu.Lock()
	ff.forge.prs[l.Branch].URL = l.PRURL
	ff.forge.mu.Unlock()
	if err := store.SaveLane(e.sv.S.DB, l, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	ff.set(l.PRURL, green(l, head))
	f := &threadForge{followForge: ff}
	e.sv.cfg.Forge = f
	e.cfg.Forge = f
	f.threads = []devlane.PRThread{{ID: "thread-1", Path: "hello.txt", Line: 1,
		Comments: []devlane.ThreadComment{{ID: "comment-1", Author: "reviewer", Body: "fix it"}}}}
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	return e, f, l, head
}

// declareFix commits a change and reports thread-1 fixed, so its reply
// resolves the thread. It returns the new head.
func (e *env) declareFix(r *stub.Run, f *threadForge, l *store.Lane, reply string) string {
	e.t.Helper()
	e.commit(r, "fixed.txt")
	head := git(e.t, l.Worktree, "rev-parse", "HEAD")
	f.set(l.PRURL, green(l, head))
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "Fixed it",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "fix", Reply: reply}}})
	return head
}

func TestCleanupWaitsForThreadWrites(t *testing.T) {
	parallelForgeTest(t)
	for _, command := range []string{CmdCleanup, CmdDiscard} {
		for _, phase := range []string{"reply", "resolve"} {
			t.Run(command+"/"+phase, func(t *testing.T) {
				e, f, l, _ := newThreadEnv(t)
				started, cancelled := make(chan struct{}), make(chan struct{})
				finish := e.release()
				block := func(ctx context.Context) error {
					close(started)
					select {
					case <-ctx.Done():
						close(cancelled)
						<-finish
						return ctx.Err()
					case <-finish:
						return context.Canceled
					}
				}
				if phase == "reply" {
					f.beforePost = block
				} else {
					f.beforeResolve = block
				}
				merge := func() {
					if command != CmdCleanup {
						return
					}
					git(t, e.repo, "merge", "--ff-only", l.Branch)
					git(t, e.repo, "push", "origin", "main")
					f.forge.mu.Lock()
					f.forge.prs[l.Branch].State = "MERGED"
					f.forge.mu.Unlock()
				}
				r := e.launches(2)
				e.hook(r, adapter.HookBusy)
				if phase == "reply" {
					merge()
					e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
						ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard exists."}}})
				} else {
					// Only a fix resolves. Its push lands before the merge.
					e.declareFix(r, f, l, "Added the guard.")
				}
				// A fix pushes first, which can outlast waitFor's 5s on a busy machine.
				for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
					select {
					case <-started:
					default:
						if time.Now().After(deadline) {
							t.Fatal("timed out waiting for a thread write after push verification")
						}
						e.tickOnce()
						continue
					}
					break
				}
				if phase == "resolve" {
					merge()
				}
				if _, err := Send(e.sv.S, e.clk.Now(), command, l.ID, Command{}); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- e.sv.Tick(); close(done) }()
				t.Cleanup(func() {
					e.unblock(finish)
					select {
					case <-done:
					case <-time.After(5 * time.Second):
						t.Error("cleanup tick did not finish")
					}
				})
				select {
				case <-cancelled:
				case err := <-done:
					t.Fatalf("cleanup returned without cancelling its thread write: %v", err)
				case <-time.After(5 * time.Second):
					t.Fatal("cleanup did not cancel its thread write")
				}
				if _, err := os.Stat(l.Worktree); err != nil {
					t.Fatalf("worktree removed before the cancelled write ended: %v", err)
				}
				select {
				case err := <-done:
					t.Fatalf("cleanup did not await the cancelled write: %v", err)
				default:
				}
				e.unblock(finish)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				e.tick()
				e.want(l.ID, "closed")
				effects, err := store.LaneEffects(e.sv.S.DB, l.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, effect := range effects {
					if effect.Kind == "thread_reply" && effect.Status != "skipped" {
						t.Fatalf("retired reply status was overwritten: %+v", effect)
					}
				}
				posts := 0
				if phase == "resolve" {
					posts = 1
				}
				if len(f.posts()) != posts || len(f.resolved) != 0 {
					t.Fatalf("write continued after cleanup: posts %q, resolved %v", f.posts(), f.resolved)
				}
			})
		}
	}
}

func (e *env) replySelection(id string) Command {
	e.t.Helper()
	effects, err := store.LaneEffects(e.sv.S.DB, id)
	if err != nil {
		e.t.Fatal(err)
	}
	var cmd Command
	for _, effect := range effects {
		if effect.Status == "approval" && (effect.Kind == "reply" || effect.Kind == "thread_reply") {
			cmd.ReplyIDs = append(cmd.ReplyIDs, effect.ID)
		}
	}
	return cmd
}

func TestThreadReplyRetiresWhenPREndsBeforeNextPoll(t *testing.T) {
	parallelForgeTest(t)
	for _, state := range []string{"CLOSED", "MERGED"} {
		for _, phase := range []string{"before_post", "before_resolve"} {
			t.Run(state+"/"+phase, func(t *testing.T) {
				e, f, l, _ := newThreadEnv(t)
				e.repoChecks(devlane.RepoConfig{PRReplies: "ask"})
				r := e.launches(2)
				e.hook(r, adapter.HookBusy)
				head := e.declareFix(r, f, l, "Added the guard.")
				e.tick()
				approval := e.replySelection(l.ID)
				if len(approval.ReplyIDs) != 1 {
					t.Fatalf("expected one queued thread reply: %+v", approval)
				}
				if pending, err := PendingReplies(e.sv.S.DB, e.lane(l.ID)); err != nil ||
					!strings.Contains(pending, "for thread thread-1 at head "+head+", then resolves it (") {
					t.Fatalf("fix reply preview: %q: %v", pending, err)
				}
				// The worker's report started a PR read. Let it see the open PR
				// and be taken, so no read can see the ended PR before the reply.
				e.waitForge()
				e.tick()
				if n := len(e.sv.forgeJobs); n != 0 {
					t.Fatalf("%d PR reads still running before the PR ends", n)
				}
				wantPosts := 0
				if phase == "before_post" {
					st := green(l, head)
					st.State = state
					f.set(l.PRURL, st)
				} else {
					wantPosts = 1
					f.beforeReply = func() { f.st[l.PRURL].State = state }
				}
				e.send(CmdApproveReplies, l.ID, approval)
				e.tick()
				if got := e.lane(l.ID); got.FollowEnd != "" {
					t.Fatal("test polled the ended PR before executing the approved reply")
				}
				if posts := f.posts(); len(posts) != wantPosts || len(f.resolved) != 0 {
					t.Fatalf("%s PR received a late write at %s: posts=%q resolutions=%v", state, phase, posts, f.resolved)
				}
				var status string
				if err := e.sv.S.DB.QueryRow(`SELECT status FROM effects WHERE lane_id = ? AND kind = 'thread_reply'`, l.ID).
					Scan(&status); err != nil || status != "skipped" {
					t.Fatalf("ended PR's reply was not durably retired: %q: %v", status, err)
				}
			})
		}
	}
}

func TestSlowThreadReplyDoesNotDropLaterDelivery(t *testing.T) {
	parallelForgeTest(t)
	e, f, l, head := newThreadEnv(t)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	var first sync.Once
	f.beforeRead = func(ctx context.Context) error {
		pause := false
		first.Do(func() { pause = true })
		if pause {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	p := threadReply{Thread: "thread-1", Token: f.threads[0].Token(), Head: head,
		Key:  "earlier-thread-reply:" + l.ID,
		Body: devlane.FollowReply(l.ID, 0, "Earlier round's reply.", "", nil)}
	if _, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{
		Source: "kernel", Type: "kernel.thread_reply", LaneID: l.ID, DedupKey: p.Key, Payload: p,
	}); err != nil {
		t.Fatal(err)
	}
	e.tickOnce()
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("earlier reply did not start")
	}
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	e.commit(r, "fixed.txt")
	nextHead := git(t, l.Worktree, "rev-parse", "HEAD")
	f.set(l.PRURL, green(l, nextHead))
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "Fixed the missing guard.",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "fix", Reply: "Fixed the guard."}}})
	for {
		e.tickOnce()
		var delivery *deliverJob
		for _, j := range e.sv.deliveries {
			if j.lane == l.ID && !j.forgeWrite {
				delivery = j
				break
			}
		}
		if delivery == nil {
			break
		}
		select {
		case <-delivery.done:
		case <-time.After(30 * time.Second):
			t.Fatal("later delivery waited on the unrelated reply job")
		}
	}
	e.want(l.ID, "following")
	if got := git(t, e.origin, "rev-parse", l.Branch); got != nextHead {
		t.Fatalf("later delivery was consumed without pushing: got %s, want %s", got, nextHead)
	}
	unblock()
	e.tick()
	e.want(l.ID, "following")
}

func TestThreadReplyScheduling(t *testing.T) {
	for _, mode := range []string{"budget", "rate_limit"} {
		t.Run(mode, func(t *testing.T) {
			e, f, l, head := newThreadEnv(t)
			count := 1
			if mode == "budget" {
				count = 5
				f.beforeRead = func(ctx context.Context) error {
					<-ctx.Done()
					return ctx.Err()
				}
			} else {
				f.postErr = devlane.ErrRateLimited
			}
			var ids []int64
			for i := range count {
				p := threadReply{Thread: "thread-1", Token: f.threads[0].Token(), Head: head,
					Key:  fmt.Sprintf("scheduled-reply:%s:%d", l.ID, i),
					Body: devlane.FollowReply(l.ID, i+1, "Already guarded.", "", nil)}
				id, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{
					Source: "kernel", Type: "kernel.thread_reply", LaneID: l.ID, DedupKey: p.Key, Payload: p})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
			if mode == "budget" {
				for range 4 {
					e.tickOnce()
					if got := len(e.sv.deliveries) + len(e.sv.forgeJobs); got != forgeParallel {
						t.Fatalf("forge jobs = %d, want %d", got, forgeParallel)
					}
					for _, id := range ids[forgeParallel:] {
						ev, err := store.GetEvent(e.sv.S.DB, id)
						if err != nil || ev.Status != "pending" || ev.Attempts != 0 {
							t.Fatalf("waiting consumed retry budget: %+v: %v", ev, err)
						}
					}
					e.clk.Add(1)
				}
				return
			}
			e.tick()
			if e.sv.forgeHold <= e.clk.Now() {
				t.Fatal("reply rate limit did not pause forge I/O")
			}
			f.mu.Lock()
			f.postErr = nil
			f.mu.Unlock()
			e.clk.Add(2)
			e.tick()
			ev, err := store.GetEvent(e.sv.S.DB, ids[0])
			if err != nil || ev.Status != "pending" || ev.Attempts != 1 || ev.AvailableAt < e.sv.forgeHold {
				t.Fatalf("rate-limited reply did not wait: %+v: %v", ev, err)
			}
			e.reopen()
			e.tick()
			if len(f.posts()) != 0 {
				t.Fatal("restart lost the durable rate-limit wait")
			}
			e.clk.Add(forgeHoldMin)
			e.tick()
			ev, err = store.GetEvent(e.sv.S.DB, ids[0])
			if err != nil || ev.Status != "done" || len(f.posts()) != 1 || len(f.resolved) != 1 {
				t.Fatalf("reply did not finish after the hold: %+v: %v", ev, err)
			}
		})
	}
}

func TestSteerDropsStalePendingThreads(t *testing.T) {
	parallelForgeTest(t)
	e, f, l, _ := newThreadEnv(t)
	e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOff})
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already guarded",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "Already guarded."}}})
	e.tick()
	e.want(l.ID, "done")
	e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOn})
	e.forgeTick()
	e.want(l.ID, "following")
	e.send(CmdSteer, l.ID, Command{Text: "Check the current guard."})
	r = e.launches(3)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "The guard is correct."})
	e.tick()
	e.want(l.ID, "following")
	if len(f.posts()) != 0 {
		t.Fatal("steer answered a baselined thread it did not show")
	}
}

func TestThreadBaselineUpgradeAndLateFollow(t *testing.T) {
	for _, mode := range []string{"upgrade", "late_follow"} {
		t.Run(mode, func(t *testing.T) {
			e, ff := newFollowEnv(t)
			l, _, _ := e.following(ff)
			l.FollowSeen = `{"reviews":[42]}`
			if mode == "late_follow" {
				l.FollowSeen = `{"threads_baselined":true}`
			}
			if err := store.SaveLane(e.sv.S.DB, l, e.clk.Now()); err != nil {
				t.Fatal(err)
			}
			if mode == "late_follow" {
				e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOff})
			}
			f := &threadForge{followForge: ff, threads: []devlane.PRThread{{
				ID: "old-thread", Comments: []devlane.ThreadComment{{ID: "old-comment", Author: "reviewer", Body: "Old feedback"}},
			}}}
			e.sv.cfg.Forge, e.cfg.Forge = f, f
			if mode == "late_follow" {
				e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOn})
			}
			e.clk.Add(e.sv.cfg.FollowEvery)
			e.forgeTick()
			e.want(l.ID, "following")
			e.launches(1)
			if len(f.posts()) != 0 || len(f.resolved) != 0 {
				t.Fatal("baseline wrote to the forge")
			}
			e.reopen()
			e.clk.Add(e.sv.cfg.FollowEvery)
			e.forgeTick()
			e.launches(1)
			f.mu.Lock()
			f.threads[0].Comments = append(f.threads[0].Comments, devlane.ThreadComment{
				ID: "new-comment", Author: "reviewer", Body: "New correction after enrollment"})
			f.mu.Unlock()
			e.clk.Add(e.sv.cfg.FollowEvery)
			e.forgeTick()
			if r := e.launches(2); !strings.Contains(r.Spec.Prompt, "New correction after enrollment") {
				t.Fatal("baseline hid a subsequent thread update")
			}
		})
	}
}

func TestThreadFixRequiresNewRoundCommit(t *testing.T) {
	for _, delivered := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged", true: "push_recorded_before_retry"}[delivered], func(t *testing.T) {
			e, f, l, head := newThreadEnv(t)
			r := e.launches(2)
			e.hook(r, adapter.HookBusy)
			if delivered {
				e.commit(r, "fixed.txt")
				candidate := git(t, l.Worktree, "rev-parse", "HEAD")
				f.set(l.PRURL, green(l, candidate))
				if _, err := devlane.DeliverHead(t.Context(), e.sv.S, e.clk.Now(), l, f, "Fix", candidate); err != nil {
					t.Fatal(err)
				}
			}
			e.reopen()
			e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "Fixed it",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "fix", Reply: "Fixed the guard."}}})
			e.tick()
			if delivered {
				e.want(l.ID, "following")
				if len(f.posts()) != 1 || len(f.resolved) != 1 {
					t.Fatal("delivery retry forgot the original round head")
				}
			} else {
				e.want(l.ID, "running")
				if len(f.posts()) != 0 || len(f.resolved) != 0 {
					t.Fatal("unchanged fix wrote to the forge")
				}
				if git(t, e.origin, "rev-parse", l.Branch) != head {
					t.Fatal("unchanged fix pushed")
				}
			}
		})
	}
}

func TestThreadReviewerUpdateStaysOpen(t *testing.T) {
	parallelForgeTest(t)
	for _, mode := range []string{"before_post", "edit_before_resolve_retry"} {
		t.Run(mode, func(t *testing.T) {
			e, f, _, _ := newThreadEnv(t)
			if mode == "before_post" {
				f.beforeReply = func() {
					f.threads[0].Comments = append(f.threads[0].Comments, devlane.ThreadComment{
						ID: "correction", Author: "reviewer", Body: "New correction to review"})
				}
			} else {
				f.resolveErr = errors.New("resolve temporarily unavailable")
			}
			r := e.launches(2)
			e.hook(r, adapter.HookBusy)
			e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard exists."}}})
			e.tick()
			if mode == "edit_before_resolve_retry" {
				f.mu.Lock()
				f.threads[0].Comments[0].Body = "New correction to review"
				f.threads[0].Comments[0].UpdatedAt = "2026-12-18T05:00:00Z"
				f.resolveErr = nil
				f.mu.Unlock()
				e.clk.Add(1000)
				e.tick()
			}
			if len(f.resolved) != 0 {
				t.Fatal("reviewer update was resolved without review")
			}
			e.clk.Add(e.sv.cfg.FollowEvery)
			e.forgeTick()
			next := e.launches(3)
			if !strings.Contains(next.Spec.Prompt, "New correction to review") {
				t.Fatal("changed conversation was not sent back to the worker")
			}
			if len(f.posts()) != 1 {
				t.Fatal("retry duplicated the old reply")
			}
		})
	}
}

func TestThreadFixPushThenReply(t *testing.T) {
	parallelForgeTest(t)
	e, f, l, _ := newThreadEnv(t)
	r := e.launches(2)
	if !strings.Contains(r.Spec.Prompt, "thread-1") {
		t.Fatal("thread missing from brief")
	}
	e.hook(r, adapter.HookBusy)
	e.commit(r, "fixed.txt")
	head := git(t, l.Worktree, "rev-parse", "HEAD")
	f.set(l.PRURL, green(l, head))
	e.sv.beforePush = func(context.Context, string) {
		if len(f.posts()) != 0 {
			t.Error("replied before push")
		}
	}
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "Fixed it", ThreadOutcomes: []store.ThreadOutcome{
		{Thread: "thread-1", Action: "fix", Reply: "Fixed the missing guard."},
	}})
	e.tick()
	e.want(l.ID, "following")
	e.tick()
	posts := f.posts()
	if len(posts) != 1 || !strings.Contains(posts[0], head) || len(f.resolved) != 1 {
		evs, _ := store.ListEvents(e.sv.S.DB, "", l.ID, 30)
		t.Fatalf("posts %q resolved %v events %+v", posts, f.resolved, evs)
	}
	if got := git(t, e.origin, "rev-parse", l.Branch); got != head {
		t.Fatalf("reply preceded pushed head: %s", got)
	}
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.launches(2)
	effects, err := store.LaneEffects(e.sv.S.DB, l.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, effect := range effects {
		if effect.Kind != "thread_reply" {
			continue
		}
		var reply threadReply
		if err := json.Unmarshal([]byte(effect.Detail), &reply); err != nil {
			t.Fatal(err)
		}
		l.Worktree = ""
		if err := e.sv.postThread(t.Context(), l, reply); err != nil {
			t.Fatalf("completed reply needed a worktree again: %v", err)
		}
		return
	}
	t.Fatal("no durable reply effect")
}

func TestThreadPostFailureIsDeadEvent(t *testing.T) {
	parallelForgeTest(t)
	e, f, l, _ := newThreadEnv(t)
	r := e.launches(2)
	f.postErr = errors.New("posting unavailable")
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard is already present."}}})
	e.tick()
	e.want(l.ID, "following")
	for range 10 {
		e.clk.Add(1000)
		e.tick()
	}

	var id int64
	if err := e.sv.S.DB.QueryRow(`SELECT id FROM events WHERE type = 'kernel.thread_reply' AND status = 'dead'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	audits, err := store.AuditSince(e.sv.S.DB, 0, AuditReplyFailed)
	if err != nil || len(audits) != 1 || audits[0].LaneID != l.ID ||
		!strings.HasPrefix(audits[0].Detail, "thread thread-1 not posted: ") || !strings.Contains(audits[0].Detail, "posting unavailable") {
		t.Fatalf("dead reply audit %+v: %v", audits, err)
	}
	f.postErr = nil
	if _, err := Send(e.sv.S, e.clk.Now(), CmdRedrive, "", Command{Event: id}); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if len(f.posts()) != 1 || len(f.resolved) != 0 {
		t.Fatalf("redrive: posts %q resolved %v", f.posts(), f.resolved)
	}
}

// A reply whose post went dead may or may not be on the thread. Marking it
// sent, on the user's word, finishes its effect and settles the dead event
// without posting, so nothing can send it again. A second mark, or a
// redrive of the settled event, is refused.
func TestMarkSentSettlesDeadReply(t *testing.T) {
	parallelForgeTest(t)
	e, f, l, _ := newThreadEnv(t)
	r := e.launches(2)
	f.postErr = errors.New("posting unavailable")
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard is already present."}}})
	e.tick()
	e.want(l.ID, "following")
	for range 10 {
		e.clk.Add(1000)
		e.tick()
	}
	var dead, effect int64
	if err := e.sv.S.DB.QueryRow(`SELECT id FROM events WHERE type = 'kernel.thread_reply' AND status = 'dead'`).Scan(&dead); err != nil {
		t.Fatal(err)
	}
	if err := e.sv.S.DB.QueryRow(`SELECT id FROM effects WHERE kind = 'thread_reply' AND status = 'intent'`).Scan(&effect); err != nil {
		t.Fatal(err)
	}
	f.postErr = nil
	if res := e.send(CmdMarkSent, "", Command{Event: dead + 1000, Effect: effect}); !strings.HasPrefix(res, "rejected:") {
		t.Fatalf("mark_sent with another event: %q", res)
	}
	if res := e.send(CmdMarkSent, "", Command{Event: dead, Effect: effect}); res != fmt.Sprintf("effect %d marked sent", effect) {
		t.Fatalf("mark_sent: %q", res)
	}
	var status, evStatus string
	if err := e.sv.S.DB.QueryRow(`SELECT status FROM effects WHERE id = ?`, effect).Scan(&status); err != nil || status != "done" {
		t.Fatalf("effect status %q: %v", status, err)
	}
	if err := e.sv.S.DB.QueryRow(`SELECT status FROM events WHERE id = ?`, dead).Scan(&evStatus); err != nil || evStatus != "done" {
		t.Fatalf("dead event status %q: %v", evStatus, err)
	}
	if res := e.send(CmdMarkSent, "", Command{Event: dead, Effect: effect}); !strings.HasPrefix(res, "rejected:") {
		t.Fatalf("a second mark_sent: %q", res)
	}
	if res := e.send(CmdRedrive, "", Command{Event: dead}); !strings.HasPrefix(res, "rejected:") {
		t.Fatalf("redrive after mark_sent: %q", res)
	}
	for range 3 {
		e.clk.Add(1000)
		e.tick()
	}
	if len(f.posts()) != 0 {
		t.Fatalf("marked sent, yet posted %q", f.posts())
	}
	audits, err := store.AuditSince(e.sv.S.DB, 0, "effect_marked_sent")
	if err != nil || len(audits) != 1 || audits[0].LaneID != l.ID {
		t.Fatalf("audit %+v: %v", audits, err)
	}
}

func TestThreadDecisionPostsNothing(t *testing.T) {
	parallelForgeTest(t)
	e, f, l, _ := newThreadEnv(t)
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.NeedsDecision, Question: "Expand the API?",
		Options: []string{"Keep scope", "Expand"}, Recommendation: "Keep scope",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "decision", Question: "Expand the API?",
			Options: []string{"Keep scope", "Expand"}, Recommendation: "Keep scope"}}})
	e.tick()
	e.want(l.ID, "parked/decision")
	if len(f.posts()) != 0 || len(f.resolved) != 0 {
		t.Fatal("a decision posted to the forge")
	}
	if got := e.send(CmdAnswer, l.ID, Command{Answer: "Keep scope"}); strings.Contains(got, "rejected") {
		t.Fatal(got)
	}
	r = e.launches(3)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Kept scope",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "Keeping the agreed API scope."}}})
	e.tick()
	e.want(l.ID, "following")
	if len(f.posts()) != 1 || len(f.resolved) != 0 {
		t.Fatal("captain answer did not finish the held thread, or resolved a no_change thread")
	}
}

func TestThreadResolveFailureRedrivesWithoutDuplicateReply(t *testing.T) {
	e, f, l, _ := newThreadEnv(t)
	f.resolveErr = errors.New("resolution unavailable")
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	e.declareFix(r, f, l, "Added the guard.")
	e.tick()
	e.want(l.ID, "following")
	e.reopen()
	for range 10 {
		e.clk.Add(1000)
		e.tick()
	}
	var id int64
	if err := e.sv.S.DB.QueryRow(`SELECT id FROM events WHERE type = 'kernel.thread_reply' AND status = 'dead'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	audits, err := store.AuditSince(e.sv.S.DB, 0, AuditReplyFailed)
	if err != nil || len(audits) != 1 || !strings.HasPrefix(audits[0].Detail, "thread thread-1 not resolved: ") {
		t.Fatalf("dead resolve audit %+v: %v", audits, err)
	}
	f.resolveErr = nil
	if _, err := Send(e.sv.S, e.clk.Now(), CmdRedrive, "", Command{Event: id}); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if len(f.posts()) != 1 || len(f.resolved) != 1 {
		t.Fatalf("redrive duplicated reply: posts %q resolved %v", f.posts(), f.resolved)
	}
}

func TestThreadResolveRecoveryAfterHeadAdvances(t *testing.T) {
	parallelForgeTest(t)
	e, f, l, _ := newThreadEnv(t)
	f.resolveErr = errors.New("resolution confirmation lost")
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard exists."}}})
	e.tick()
	e.want(l.ID, "following")
	f.mu.Lock()
	f.threads[0].Resolved = true
	f.mu.Unlock()
	e.commit(r, "later-round.txt")
	git(t, l.Worktree, "push", "origin", l.Branch)
	e.clk.Add(1000)
	e.tick()
	var status string
	if err := e.sv.S.DB.QueryRow(`SELECT status FROM events WHERE type = 'kernel.thread_reply'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "done" || len(f.posts()) != 1 {
		t.Fatalf("resolved reply could not recover after the head advanced: %s, posts %q", status, f.posts())
	}
}

func TestThreadReplyRefusesAnUnverifiedHead(t *testing.T) {
	parallelForgeTest(t)
	e, f, l, _ := newThreadEnv(t)
	e.repoChecks(devlane.RepoConfig{PRReplies: "ask"})
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard exists."}}})
	e.tick()
	e.commit(r, "outside-change.txt")
	git(t, l.Worktree, "push", "origin", l.Branch)
	e.send(CmdApproveReplies, l.ID, e.replySelection(l.ID))
	e.tick()
	e.want(l.ID, "following")
	if len(f.posts()) != 0 || len(f.resolved) != 0 {
		t.Fatal("unverified head allowed a reply or resolution")
	}
}

func TestThreadDelayedRepliesAfterLaterKernelPush(t *testing.T) {
	parallelForgeTest(t)
	for _, tc := range []struct {
		name, mode string
		rewrite    bool
	}{{"ask", "ask", false}, {"auto", "auto", false}, {"rewritten-head", "ask", true}} {
		t.Run(tc.name, func(t *testing.T) {
			mode := tc.mode
			e, f, l, _ := newThreadEnv(t)
			e.repoChecks(devlane.RepoConfig{PRReplies: mode})
			if mode == "auto" {
				f.postErr = errors.New("posting unavailable")
			}
			r := e.launches(2)
			e.hook(r, adapter.HookBusy)
			e.commit(r, "first-fix.txt")
			first := git(t, l.Worktree, "rev-parse", "HEAD")
			f.set(l.PRURL, green(l, first))
			e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "First fix",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "fix", Reply: "Fixed the first guard."}}})
			e.tick()
			e.want(l.ID, "following")
			var dead int64
			if mode == "auto" {
				for range 10 {
					e.clk.Add(1000)
					e.tick()
				}
				if err := e.sv.S.DB.QueryRow(`SELECT id FROM events WHERE type = 'kernel.thread_reply' AND status = 'dead'`).Scan(&dead); err != nil {
					t.Fatal(err)
				}
			}
			e.forgeTick()
			f.mu.Lock()
			f.threads = append(f.threads, devlane.PRThread{ID: "thread-2",
				Comments: []devlane.ThreadComment{{ID: "comment-2", Author: "reviewer", Body: "Fix the other guard."}}})
			f.mu.Unlock()
			e.clk.Add(e.sv.cfg.FollowEvery)
			e.forgeTick()
			r = e.launches(3)
			e.hook(r, adapter.HookBusy)
			if tc.rewrite {
				git(t, l.Worktree, "reset", "--soft", first+"^")
			}
			e.commit(r, "second-fix.txt")
			second := git(t, l.Worktree, "rev-parse", "HEAD")
			f.set(l.PRURL, green(l, second))
			e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "Second fix",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-2", Action: "fix", Reply: "Fixed the other guard."}}})
			e.tick()
			e.want(l.ID, "following")
			if got := git(t, e.origin, "rev-parse", l.Branch); got != second || len(f.posts()) != 0 {
				t.Fatalf("later push %s, want %s, with no replies yet: %q", got, second, f.posts())
			}
			if mode == "ask" {
				e.send(CmdApproveReplies, l.ID, e.replySelection(l.ID))
			} else {
				f.mu.Lock()
				f.postErr = nil
				f.mu.Unlock()
				e.send(CmdRedrive, "", Command{Event: dead})
			}
			e.tick()
			e.clk.Add(1000)
			e.tick()
			posts := f.posts()
			if tc.rewrite {
				if len(posts) != 1 || len(f.resolved) != 1 || !strings.Contains(posts[0], "Pushed "+second+".") {
					t.Fatalf("reply used a head that dropped its original commit: posts %q resolved %v", posts, f.resolved)
				}
				return
			}
			if len(posts) != 2 || len(f.resolved) != 2 {
				t.Fatalf("delayed replies: posts %q resolved %v", posts, f.resolved)
			}
			for _, head := range []string{first, second} {
				count := 0
				for _, body := range posts {
					if strings.Contains(body, "Pushed "+head+".") {
						count++
					}
				}
				if count != 1 {
					t.Fatalf("expected one reply citing its original push %s: %q", head, posts)
				}
			}
		})
	}
}

func TestReplyApprovalLeavesUnseenRepliesPending(t *testing.T) {
	parallelForgeTest(t)
	e, f, l, head := newThreadEnv(t)
	e.repoChecks(devlane.RepoConfig{PRReplies: "ask"})
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Reply A",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "Previewed reply A."}}})
	e.tick()
	e.forgeTick()
	preview, err := PendingReplies(e.sv.S.DB, l)
	if err != nil || !strings.Contains(preview, "Previewed reply A.") {
		t.Fatalf("preview %q: %v", preview, err)
	}
	var first int64
	if err := e.sv.S.DB.QueryRow(`SELECT id FROM effects WHERE lane_id = ? AND kind = 'thread_reply'`, l.ID).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preview, fmt.Sprintf("reply_id %d:", first)) {
		t.Fatal("preview omitted the selection ID")
	}
	for _, invalid := range []Command{{}, {ReplyIDs: []int64{first, first}}, {ReplyIDs: []int64{first, -1}}, {ReplyIDs: []int64{first, first + 100000}}} {
		if got := e.send(CmdApproveReplies, l.ID, invalid); !strings.Contains(got, "rejected") {
			t.Fatalf("invalid approval accepted: %s", got)
		}
		if len(f.posts()) != 0 {
			t.Fatal("invalid selection partially approved a reply")
		}
	}
	st := green(l, head)
	st.Comments = []devlane.PRNote{{ID: 77, Author: "reviewer", Body: "Another question"}}
	f.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.round(f.followForge, l, e.launches(3), "", "Unseen summary B.")
	e.send(CmdApproveReplies, l.ID, Command{ReplyIDs: []int64{first}})
	e.forgeTick()
	posts := f.posts()
	if len(posts) != 1 || !strings.Contains(posts[0], "Previewed reply A.") {
		t.Fatalf("approval posted an unseen reply: %q", posts)
	}
	pending, err := PendingReplies(e.sv.S.DB, l)
	if err != nil || !strings.Contains(pending, "Unseen summary B.") || strings.Contains(pending, "Previewed reply A.") {
		t.Fatalf("newer reply was not left pending: %q: %v", pending, err)
	}
}

func TestThreadReplyModes(t *testing.T) {
	parallelForgeTest(t)
	for _, mode := range []string{"ask", "off"} {
		t.Run(mode, func(t *testing.T) {
			e, f, l, _ := newThreadEnv(t)
			e.repoChecks(devlane.RepoConfig{PRReplies: mode})
			r := e.launches(2)
			e.hook(r, adapter.HookBusy)
			e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "Already guarded."}}})
			e.tick()
			e.want(l.ID, "following")
			if len(f.posts()) != 0 || len(f.resolved) != 0 {
				t.Fatal("posted without permission")
			}
			if mode == "ask" {
				pending, err := PendingReplies(e.sv.S.DB, l)
				if err != nil || !strings.Contains(pending, "Already guarded.") || !strings.Contains(pending, "leaves it open (no_change)") {
					t.Fatalf("captain cannot inspect queued reply: %q: %v", pending, err)
				}
				if got := attnKinds(e, l.ID); !strings.Contains(got, "pr_replies") {
					t.Fatalf("no approval attention: %s", got)
				}
				items, _, err := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale)
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range items {
					if item.Kind != "pr_replies" || item.Lane.ID != l.ID {
						continue
					}
					note := item.Note()
					if !note.WorkerWords || !strings.Contains(note.Text, "\n\nAlready guarded.\n\n") ||
						strings.Contains(note.Text, `{"thread":`) || !strings.Contains(item.Judge.Lead, "thread-1") {
						t.Fatalf("reply attention exposed its payload instead of its body: %+v", note)
					}
				}
				e.send(CmdApproveReplies, l.ID, e.replySelection(l.ID))
				e.tick()
				if len(f.posts()) != 1 || len(f.resolved) != 0 {
					t.Fatal("approved no_change reply was not posted, or resolved its thread")
				}
				e.send(CmdApproveReplies, l.ID, e.replySelection(l.ID))
				if len(f.posts()) != 1 {
					t.Fatal("approval duplicated reply")
				}
			}
		})
	}
}

// A no_change answer posts its reply and leaves the thread open for the
// reviewer, without starting another round. A fix resolves its thread.
func TestNoChangeThreadStaysOpen(t *testing.T) {
	parallelForgeTest(t)
	e, f, l, _ := newThreadEnv(t)
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard is already present."}}})
	e.tick()
	e.want(l.ID, "following")
	e.tick()
	if len(f.posts()) != 1 || len(f.resolved) != 0 {
		t.Fatalf("no_change: posts %q resolved %v", f.posts(), f.resolved)
	}
	effects, err := store.LaneEffects(e.sv.S.DB, l.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range effects {
		if x.Kind == "thread_reply" && x.Status != "done" {
			t.Fatalf("open thread's reply effect: %+v", x)
		}
	}
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.want(l.ID, "following")
	e.launches(2)
	if len(f.posts()) != 1 || len(f.resolved) != 0 {
		t.Fatalf("the open thread was answered again: posts %q resolved %v", f.posts(), f.resolved)
	}
}

// A crash after a no_change reply lands, before its effect is written,
// finds the reply on the thread: nothing posts again and nothing resolves.
// A write that fails once the reply is on the thread says it posted.
func TestNoChangeReplyRecoversAfterCrash(t *testing.T) {
	parallelForgeTest(t)
	for _, kind := range []string{"crash", "failure"} {
		t.Run(kind, func(t *testing.T) {
			e, f, l, _ := newThreadEnv(t)
			e.repoChecks(devlane.RepoConfig{PRReplies: "ask"})
			r := e.launches(2)
			e.hook(r, adapter.HookBusy)
			e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard exists."}}})
			e.tick()
			effects, err := store.LaneEffects(e.sv.S.DB, l.ID)
			if err != nil {
				t.Fatal(err)
			}
			var eff store.Effect
			for _, x := range effects {
				if x.Kind == "thread_reply" {
					eff = x
				}
			}
			var p threadReply
			if err := json.Unmarshal([]byte(eff.Detail), &p); err != nil || !p.KeepOpen {
				t.Fatalf("queued no_change reply %+v: %v", p, err)
			}
			// Approved, posted, then the supervisor stopped before its write.
			if err := store.FinishEffect(e.sv.S.DB, e.clk.Now(), eff.ID, "intent", "", eff.Detail); err != nil {
				t.Fatal(err)
			}
			if err := f.ReplyThread(t.Context(), "", l.PRURL, p.Thread, p.Body); err != nil {
				t.Fatal(err)
			}
			cur := e.lane(l.ID)
			if kind == "failure" {
				cur.OriginURL = "https://example.invalid/moved.git"
				err := e.sv.postThread(t.Context(), cur, p)
				if !errors.As(err, new(replyPostedError)) {
					t.Fatalf("write after the post landed: %v", err)
				}
				payload, _ := json.Marshal(p)
				ev := &store.Event{ID: 99, Type: "kernel.thread_reply", LaneID: l.ID, Payload: payload}
				for _, c := range []struct {
					err  error
					want string
				}{{err, "thread thread-1 reply posted, not recorded: "}, {errors.New("boom"), "thread thread-1 not posted: boom"}} {
					if err := e.sv.S.Tx(func(tx *sql.Tx) error { return e.sv.auditDead(tx, ev, "dead", c.err) }); err != nil {
						t.Fatal(err)
					}
					audits, err := store.AuditSince(e.sv.S.DB, 0, AuditReplyFailed)
					if err != nil || len(audits) == 0 || !strings.HasPrefix(audits[len(audits)-1].Detail, c.want) {
						t.Fatalf("audit %+v, want %q: %v", audits, c.want, err)
					}
				}
				return
			}
			if err := e.sv.postThread(t.Context(), cur, p); err != nil {
				t.Fatal(err)
			}
			got, err := store.EnsureEffect(e.sv.S.DB, e.clk.Now(), l.ID, "thread_reply", p.Key)
			if err != nil || got.Status != "done" || len(f.posts()) != 1 || len(f.resolved) != 0 {
				t.Fatalf("effect %+v, posts %q, resolved %v: %v", got, f.posts(), f.resolved, err)
			}
		})
	}
}
