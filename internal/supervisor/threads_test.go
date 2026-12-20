package supervisor

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/venkata91/agent-kernel/internal/adapter"
	"github.com/venkata91/agent-kernel/internal/adapter/stub"
	"github.com/venkata91/agent-kernel/internal/devlane"
	"github.com/venkata91/agent-kernel/internal/store"
	"github.com/venkata91/agent-kernel/internal/worker"
)

// threadRound starts a review round on two inline threads, 101 (with a
// follow-up comment 103) and 102, and returns its run.
func (e *env) threadRound(ff *followForge) (*store.Lane, string, *stub.Run) {
	e.t.Helper()
	l, head, _ := e.following(ff)
	st := green(l, head)
	rv := review(42, head, "")
	rv.Comments = []devlane.PRComment{
		{ID: 101, Author: "reviewer", Path: "hello.txt", Line: 1, Body: "rename this file"},
		{ID: 102, Author: "reviewer", Path: "hello.txt", Line: 2, Body: "why a file at all?"},
		{ID: 103, Author: "reviewer", ReplyTo: 101, Path: "hello.txt", Line: 1, Body: "to greeting.txt"},
	}
	st.Reviews = []devlane.PRReview{rv}
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	return l, head, r
}

func (e *env) threadState(ff *followForge) ([]devlane.PRComment, []int64) {
	ff.mu.Lock()
	defer ff.mu.Unlock()
	return append([]devlane.PRComment(nil), ff.threadPosts...), append([]int64(nil), ff.resolveRuns...)
}

// A review round's complete must answer every new thread, in plain words,
// and only then is the fix pushed and each reply posted in its thread. Only
// the threads the change addresses are resolved, a restart posts nothing
// twice, and no summary goes on the conversation.
func TestFollowThreadReplies(t *testing.T) {
	e, ff := newFollowEnv(t)
	l, _, r := e.threadRound(ff)
	for _, w := range []string{"thread_replies", "Thread 101, on hello.txt:1", "Thread 102, on hello.txt:2",
		"write-like-me", "resolve"} {
		if !strings.Contains(r.Spec.Prompt, w) {
			t.Errorf("prompt lacks %q:\n%s", w, r.Spec.Prompt)
		}
	}
	if strings.Contains(r.Spec.Prompt, "posted on the PR as a reply") {
		t.Errorf("a thread-only round promises a summary reply:\n%s", r.Spec.Prompt)
	}

	e.commit(r, "greeting.txt")
	head := git(t, l.Worktree, "rev-parse", "HEAD")
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "renamed", ThreadReplies: []store.ThreadReply{
		{ID: 101, Body: "Renamed it \u2014 see greeting.txt", Resolve: true},
		{ID: 999, Body: "Not a thread."},
	}})
	e.tick()
	v := e.want(l.ID, "running")
	for _, w := range []string{"em-dash", "id 999", "thread 102 has no reply"} {
		if !strings.Contains(v.Feedback, w) {
			t.Errorf("feedback lacks %q:\n%s", w, v.Feedback)
		}
	}
	if v.VerifyAttempts != 1 || git(t, e.origin, "rev-parse", l.Branch) == head {
		t.Fatalf("rejected replies were delivered: %+v", v)
	}
	if posts, _ := e.threadState(ff); len(posts) != 0 {
		t.Fatalf("posted before the push: %+v", posts)
	}

	r = e.launches(3)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "renamed", ThreadReplies: []store.ThreadReply{
		{ID: 103, Body: "Renamed it to greeting.txt.", Resolve: true},
		{ID: 102, Body: "The test reads it; nothing else does."},
	}})
	e.tick()
	if v := e.want(l.ID, "running"); !strings.Contains(v.Feedback, "semicolon") || strings.Contains(v.Feedback, "103") {
		t.Fatalf("feedback:\n%s", v.Feedback)
	}

	r = e.launches(4)
	e.hook(r, adapter.HookBusy)
	ff.mu.Lock()
	st := green(l, head)
	st.Reviews = ff.st[l.PRURL].Reviews
	ff.mu.Unlock()
	ff.set(l.PRURL, st)
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "renamed", ThreadReplies: []store.ThreadReply{
		{ID: 103, Body: "Renamed it to greeting.txt.", Resolve: true},
		{ID: 102, Body: "The test reads it. Nothing else does, so I kept it."},
	}})
	e.tick()
	e.waitForge()
	e.forgeTick()
	e.want(l.ID, "following")
	if got := git(t, e.origin, "rev-parse", l.Branch); got != head {
		t.Fatalf("origin has %s, want %s", got, head)
	}
	posts, resolves := e.threadState(ff)
	if len(posts) != 2 || len(ff.posts()) != 0 {
		t.Fatalf("thread posts %+v, summaries %q", posts, ff.posts())
	}
	byThread := map[int64]string{}
	for _, p := range posts {
		byThread[p.ReplyTo] = p.Body
	}
	if b := byThread[101]; !strings.Contains(b, "Automated reply from agent-kernel's AI worker") ||
		!strings.Contains(b, "Renamed it to greeting.txt.") {
		t.Fatalf("reply to 101: %q", b)
	}
	if b := byThread[102]; !strings.Contains(b, "Automated reply") || !strings.Contains(b, "The test reads it.") {
		t.Fatalf("reply to 102: %q", b)
	}
	if !slices.Equal(resolves, []int64{101}) {
		t.Fatalf("resolved %v, want only 101: 102 stays open", resolves)
	}

	// The kernel's own replies start no round, and a restart touches nothing
	// again.
	e.reopen()
	for range 2 {
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
	}
	e.launches(4)
	if p, rs := e.threadState(ff); len(p) != 2 || len(rs) != 1 {
		t.Fatalf("after restart: posts %+v, resolves %v", p, rs)
	}
	effs, err := store.LaneEffects(e.sv.S.DB, l.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, x := range effs {
		if x.Kind == effThreadReply || x.Kind == effThreadResolve {
			n++
			if x.Status != "done" {
				t.Fatalf("effect %+v", x)
			}
		}
	}
	if n != 3 {
		t.Fatalf("%d thread effects, want 3: %+v", n, effs)
	}
}

// A supervisor that dies after posting a thread reply, before recording it,
// sees the reply on the PR and doesn't post it again.
func TestFollowThreadCrashAfterPost(t *testing.T) {
	e, ff := newFollowEnv(t)
	l, head, r := e.threadRound(ff)
	ff.mu.Lock()
	st := green(l, head)
	st.Reviews = ff.st[l.PRURL].Reviews
	ff.mu.Unlock()
	ff.set(l.PRURL, st)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "nothing to change",
		ThreadReplies: []store.ThreadReply{
			{ID: 101, Body: "The name matches the task, so I left it."},
			{ID: 102, Body: "The test reads it.", Resolve: true},
		}})
	e.tick()
	e.waitForge()
	if p, rs := e.threadState(ff); len(p) != 2 || !slices.Equal(rs, []int64{102}) {
		t.Fatalf("posts %+v, resolves %v", p, rs)
	}
	e.reopen() // dies before the read's result records the posts
	for range 2 {
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
	}
	p, rs := e.threadState(ff)
	if len(p) != 2 {
		t.Fatalf("posted twice: %+v", p)
	}
	if len(rs) != 1 {
		t.Fatalf("resolved %v", rs)
	}
	e.want(l.ID, "following")
}

// A reply GitHub refuses is reported to the captain once and doesn't fail
// the lane, and its thread isn't resolved.
func TestFollowThreadReplyFails(t *testing.T) {
	e, ff := newFollowEnv(t)
	l, head, r := e.threadRound(ff)
	ff.mu.Lock()
	ff.replyErr = errors.New("HTTP 422: thread is locked")
	st := green(l, head)
	st.Reviews = ff.st[l.PRURL].Reviews
	ff.mu.Unlock()
	ff.set(l.PRURL, st)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "nothing to change",
		ThreadReplies: []store.ThreadReply{
			{ID: 101, Body: "Done.", Resolve: true},
			{ID: 102, Body: "The test reads it."},
		}})
	e.tick()
	e.waitForge()
	for range 2 {
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
	}
	e.want(l.ID, "following")
	if p, rs := e.threadState(ff); len(p) != 0 || len(rs) != 0 {
		t.Fatalf("posts %+v, resolves %v", p, rs)
	}
	audits, err := store.AuditSince(e.sv.S.DB, 0, AuditReplyFailed)
	if err != nil {
		t.Fatal(err)
	}
	if len(audits) != 3 || !strings.Contains(audits[0].Detail, "thread is locked") {
		t.Fatalf("audits %+v", audits)
	}
}

// A reviewer's follow-up in a thread while the round runs keeps that thread
// open, even if the worker marked it resolve: the worker hasn't read it yet,
// and the next round hands it over.
func TestFollowThreadFollowUpStaysOpen(t *testing.T) {
	e, ff := newFollowEnv(t)
	l, head, r := e.threadRound(ff)
	ff.mu.Lock()
	st := green(l, head)
	st.Reviews = append(ff.st[l.PRURL].Reviews, devlane.PRReview{ID: 43, Author: "reviewer", State: "COMMENTED",
		CommitID: head, Comments: []devlane.PRComment{{ID: 150, Author: "reviewer", ReplyTo: 101, Path: "hello.txt",
			Line: 1, Body: "and the test name too"}}})
	ff.mu.Unlock()
	ff.set(l.PRURL, st)
	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "nothing to change",
		ThreadReplies: []store.ThreadReply{
			{ID: 101, Body: "It already reads greeting.", Resolve: true},
			{ID: 102, Body: "The test reads it.", Resolve: true},
		}})
	e.tick()
	e.waitForge()
	e.forgeTick()
	posts, resolves := e.threadState(ff)
	if len(posts) != 2 || !slices.Equal(resolves, []int64{102}) {
		t.Fatalf("posts %+v, resolves %v: thread 101 has unread feedback", posts, resolves)
	}
	effs, err := store.LaneEffects(e.sv.S.DB, l.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range effs {
		if x.Kind == effThreadResolve && strings.HasSuffix(x.IdemKey, ":101") && x.Status != "skipped" {
			t.Fatalf("resolve of 101: %+v", x)
		}
	}
	if p := e.launches(3).Spec.Prompt; !strings.Contains(p, "> and the test name too") {
		t.Fatalf("follow-up not handed over:\n%s", p)
	}
	// The skipped resolve isn't retried once the next round has the comment.
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	if _, rs := e.threadState(ff); !slices.Equal(rs, []int64{102}) {
		t.Fatalf("resolves %v", rs)
	}
}
