package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// draftCase is fork PR 81 enrolled review-only, with a forge that takes
// reviews.
type draftCase struct {
	e    *env
	p    *forkPR
	rf   *reviewForge
	l    *store.Lane
	head string
}

// newDraftCase enrolls the PR with the repo's review_post set to post (""
// for no setting), after read st of its head, which may set CI.
func newDraftCase(t *testing.T, post string, st func(*devlane.PRStatus)) *draftCase {
	t.Helper()
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.pinReviewPack()
	if post != "" {
		rc, err := devlane.LoadRepoConfig(e.sv.S.DB, e.repo)
		if err != nil {
			t.Fatal(err)
		}
		rc.ReviewPost = post
		e.saveRepoConfig(rc)
	}
	p := e.newForkPR(ff, 81)
	c := &draftCase{e: e, p: p, head: p.f.pr.HeadRefOid}
	c.rf = &reviewForge{forge: e.fg, state: "OPEN", head: c.head}
	f := &reviewOnlyForge{adoptForge: p.f, rf: c.rf}
	e.sv.cfg.Forge, e.cfg.Forge = f, f
	ff.set(p.f.pr.URL, c.status(st))
	c.l = p.adopt()
	return c
}

// status is a read of the PR at c's head, changed by st when it isn't nil.
func (c *draftCase) status(st func(*devlane.PRStatus)) devlane.PRStatus {
	s := c.p.status(c.head)
	if st != nil {
		st(&s)
	}
	return s
}

// finish ends the newest review with a verdict whose first finding has
// severity sev (and a nit), and returns that review lane. With sev nit the
// reviewer approves, so the verdict is clean.
func (c *draftCase) finish(sev string) *store.Lane {
	e := c.e
	e.t.Helper()
	reviews := e.prReports(c.l)
	if len(reviews) == 0 {
		e.t.Fatal("no review of the PR")
	}
	r := reviews[len(reviews)-1]
	runs := e.runsOf(r.ID)
	if len(runs) == 0 {
		e.t.Fatalf("review %s never ran: %s", r.ID, r.OutcomeReason)
	}
	report := verdictReport(r.StartAt, sev)
	if sev == "nit" {
		report = strings.Replace(report, `"verdict":"request_changes"`, `"verdict":"approve"`, 1)
	}
	e.hook(runs[len(runs)-1], adapter.HookBusy)
	e.declare(runs[len(runs)-1], worker.Declaration{Kind: worker.Complete,
		Note: report + "\n" + reviewEntry(r.StartAt, "Reviewed.")})
	e.tick()
	return e.want(r.ID, "done")
}

// draft is the PR lane's newest review draft.
func (c *draftCase) draft() (store.Effect, reviewDraft) {
	c.e.t.Helper()
	effs, err := store.LaneEffects(c.e.sv.S.DB, c.l.ID)
	if err != nil {
		c.e.t.Fatal(err)
	}
	for i := len(effs) - 1; i >= 0; i-- {
		if effs[i].Kind == effReviewPost {
			var d reviewDraft
			if err := json.Unmarshal([]byte(effs[i].Detail), &d); err != nil {
				c.e.t.Fatal(err)
			}
			return effs[i], d
		}
	}
	c.e.t.Fatal("no review draft")
	return store.Effect{}, reviewDraft{}
}

// settle ticks until no kernel.review_post is left to run.
func (c *draftCase) settle() {
	c.e.t.Helper()
	for range 500 {
		c.e.tick()
		var n int
		if err := c.e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE type = 'kernel.review_post'
			AND status NOT IN ('done', 'rejected', 'dead')`).Scan(&n); err != nil {
			c.e.t.Fatal(err)
		}
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.e.t.Fatal("kernel.review_post never finished")
}

// posted is the events of the reviews the forge took.
func (c *draftCase) posted() []string {
	c.rf.mu.Lock()
	defer c.rf.mu.Unlock()
	var out []string
	for _, r := range c.rf.posted {
		out = append(out, r.Event)
	}
	return out
}

// review_post decides whether a draft waits: ask and no setting hold it,
// auto posts it, and an ask_user finding holds it under auto too.
func TestReviewDraftSettings(t *testing.T) {
	for _, tc := range []struct {
		name, post, sev, status string
		posts                   int
	}{
		{"no setting holds", "", "blocking", "approval", 0},
		{"ask holds", devlane.ReviewPostAsk, "should_fix", "approval", 0},
		{"auto posts", devlane.ReviewPostAuto, "blocking", "posted", 1},
		{"auto holds an ask_user finding", devlane.ReviewPostAuto, "ask_user", "approval", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newDraftCase(t, tc.post, nil)
			c.finish(tc.sev)
			c.settle()
			e, d := c.draft()
			if e.Status != tc.status || d.Event != devlane.EventComment || len(c.posted()) != tc.posts {
				t.Fatalf("draft %s %+v, posts %v", e.Status, d, c.posted())
			}
			if tc.posts > 0 && c.posted()[0] != devlane.EventComment {
				t.Fatalf("posted %v", c.posted())
			}
		})
	}
}

// A clean verdict approves only once CI at its head is green: pending
// holds it, a later green read lets it go, failed CI turns it into a
// comment naming the failing checks, and no checks at all is green.
func TestReviewDraftCI(t *testing.T) {
	pending := func(s *devlane.PRStatus) { s.Runs = []devlane.CIRun{{Name: "ci", Result: devlane.CIPending}} }
	t.Run("pending then green", func(t *testing.T) {
		c := newDraftCase(t, devlane.ReviewPostAuto, pending)
		c.finish("nit")
		c.settle()
		if e, d := c.draft(); e.Status != "ci_wait" || d.Event != devlane.EventApprove || len(c.posted()) != 0 {
			t.Fatalf("draft %s %+v, posts %v", e.Status, d, c.posted())
		}
		// The captain can't post it early.
		if got := c.e.send(CmdPostReview, c.e.prReports(c.l)[0].ID, Command{}); !strings.Contains(got, "waits until CI") {
			t.Fatalf("early post: %q", got)
		}
		c.p.read(c.status(pending))
		if e, _ := c.draft(); e.Status != "ci_wait" {
			t.Fatalf("draft %s after a pending read", e.Status)
		}
		c.p.read(c.status(func(s *devlane.PRStatus) {
			s.Runs = []devlane.CIRun{{Name: "ci", Result: devlane.CIPass}}
		}))
		c.settle()
		if e, _ := c.draft(); e.Status != "posted" || strings.Join(c.posted(), ",") != devlane.EventApprove {
			t.Fatalf("draft %s, posts %v", e.Status, c.posted())
		}
	})
	t.Run("failed", func(t *testing.T) {
		c := newDraftCase(t, devlane.ReviewPostAsk, func(s *devlane.PRStatus) {
			s.Runs = []devlane.CIRun{{Name: "lint", Result: devlane.CIFail}}
		})
		c.finish("nit")
		if e, d := c.draft(); e.Status != "approval" || d.Event != devlane.EventComment || !strings.Contains(d.Note, "lint") {
			t.Fatalf("draft %s %+v", e.Status, d)
		}
	})
	t.Run("no checks", func(t *testing.T) {
		c := newDraftCase(t, devlane.ReviewPostAsk, nil)
		c.finish("nit")
		if e, d := c.draft(); e.Status != "approval" || d.Event != devlane.EventApprove {
			t.Fatalf("draft %s %+v", e.Status, d)
		}
	})
}

// A held draft shows in needs_attention and show_lane, and post_review on
// its review lane posts it once, at its head.
func TestReviewDraftPost(t *testing.T) {
	c := newDraftCase(t, "", nil)
	r := c.finish("blocking")
	shown, err := PendingReplies(c.e.sv.S.DB, c.l)
	if err != nil || !strings.Contains(shown, "post_review "+r.ID+" posts it") ||
		!strings.Contains(shown, "> blocking hello.txt:1: Say hello louder.") {
		t.Fatalf("show_lane %q %v", shown, err)
	}
	if it := c.attention(); it == nil || it.Kind != AttnReviewDraft {
		t.Fatalf("attention %+v", it)
	}
	if got, err := c.e.postReview(r.ID, Command{}); err != nil || !strings.HasPrefix(got, "done: review posted") {
		t.Fatalf("post: %q %v", got, err)
	}
	if e, _ := c.draft(); e.Status != "posted" || e.ExternalID == "" || strings.Join(c.posted(), ",") != devlane.EventComment {
		t.Fatalf("draft %+v, posts %v", e, c.posted())
	}
	if url, err := PostedReview(c.e.sv.S.DB, r.ID); err != nil || url != c.draftURL() {
		t.Fatalf("posted review %q %v", url, err)
	}
	if got, _ := c.e.postReview(r.ID, Command{}); !strings.Contains(got, "on the PR already") || len(c.posted()) != 1 {
		t.Fatalf("second post: %q, posts %v", got, c.posted())
	}
	if it := c.attention(); it != nil {
		t.Fatalf("attention after the post %+v", it)
	}
}

func (c *draftCase) draftURL() string {
	e, _ := c.draft()
	return e.ExternalID
}

// attention is the PR lane's draft item in needs_attention, or nil.
func (c *draftCase) attention() *AttentionItem {
	c.e.t.Helper()
	items, _, err := Attention(c.e.sv.S, c.e.clk.Now(), 0)
	if err != nil {
		c.e.t.Fatal(err)
	}
	for _, it := range items {
		if it.Kind == AttnReviewDraft && it.Lane != nil && it.Lane.ID == c.l.ID {
			return &it
		}
	}
	return nil
}

// A draft whose PR head moved by post time is retired, never posted.
func TestReviewDraftPostStale(t *testing.T) {
	c := newDraftCase(t, "", nil)
	r := c.finish("blocking")
	c.rf.mu.Lock()
	c.rf.head = strings.Repeat("3", 40)
	c.rf.mu.Unlock()
	if got, err := c.e.postReview(r.ID, Command{}); err != nil || !strings.Contains(got, "head moved") ||
		!strings.Contains(got, "retired") || len(c.posted()) != 0 {
		t.Fatalf("post: %q %v, posts %v", got, err, c.posted())
	}
	if e, _ := c.draft(); e.Status != "stale" {
		t.Fatalf("draft %s", e.Status)
	}
	if got, _ := c.e.postReview(r.ID, Command{}); !strings.Contains(got, "retired and never posts") || len(c.posted()) != 0 {
		t.Fatalf("second post: %q, posts %v", got, c.posted())
	}
}

// refusingForge refuses every review, counting the tries. before, when
// set, runs at each try before it refuses.
type refusingForge struct {
	*reviewOnlyForge
	tries  atomic.Int32
	before func()
}

func (f *refusingForge) PostReview(context.Context, string, string, devlane.ReviewRequest) (*devlane.PostedReview, error) {
	f.tries.Add(1)
	if f.before != nil {
		f.before()
	}
	return nil, errors.New("HTTP 422: Unprocessable Entity")
}

// A post that fails after a follow read retired its draft, as a merge
// does, leaves the draft retired: the failure doesn't hold it again.
func TestReviewDraftPostFailsAfterRetire(t *testing.T) {
	c := newDraftCase(t, "", nil)
	f := &refusingForge{reviewOnlyForge: c.e.sv.cfg.Forge.(*reviewOnlyForge)}
	c.e.sv.cfg.Forge, c.e.cfg.Forge = f, f
	r := c.finish("blocking")
	held, _ := c.draft()
	f.before = func() {
		if err := store.FinishEffect(c.e.sv.S.DB, c.e.clk.Now(), held.ID, "stale", "", held.Detail); err != nil {
			t.Error(err)
		}
	}
	if got, err := c.e.postReview(r.ID, Command{}); err != nil || !strings.Contains(got, "HTTP 422") ||
		strings.Contains(got, "held for you again") {
		t.Fatalf("post: %q %v", got, err)
	}
	if e, d := c.draft(); e.Status != "stale" || d.Error != "" || c.attention() != nil || f.tries.Load() != 1 {
		t.Fatalf("draft %s %+v, %d tries", e.Status, d, f.tries.Load())
	}
	if shown, _ := PendingReplies(c.e.sv.S.DB, c.l); shown != "" {
		t.Fatalf("show_lane %q", shown)
	}
}

// A post GitHub refuses holds the draft again with the error shown, and
// nothing tries it again until the next post_review.
func TestReviewDraftPostRefused(t *testing.T) {
	c := newDraftCase(t, devlane.ReviewPostAuto, nil)
	f := &refusingForge{reviewOnlyForge: c.e.sv.cfg.Forge.(*reviewOnlyForge)}
	c.e.sv.cfg.Forge, c.e.cfg.Forge = f, f
	r := c.finish("should_fix")
	c.settle()
	e, d := c.draft()
	if e.Status != "approval" || !strings.Contains(d.Error, "HTTP 422") || f.tries.Load() != 1 {
		t.Fatalf("draft %s %+v, %d tries", e.Status, d, f.tries.Load())
	}
	if it := c.attention(); it == nil || !strings.Contains(it.Judge.Lead, "GitHub refused the last post: HTTP 422") {
		t.Fatalf("attention %+v", it)
	}
	if shown, _ := PendingReplies(c.e.sv.S.DB, c.l); !strings.Contains(shown, "HTTP 422") {
		t.Fatalf("show_lane %q", shown)
	}
	for range 5 {
		c.e.clk.Add(3600)
		c.e.tick()
	}
	if f.tries.Load() != 1 {
		t.Fatalf("%d tries without an approval", f.tries.Load())
	}
	if got, _ := c.e.postReview(r.ID, Command{}); !strings.Contains(got, "held for you again") || f.tries.Load() != 2 {
		t.Fatalf("post: %q, %d tries", got, f.tries.Load())
	}
}

// On the user's own PR a clean verdict at green CI is shown, never
// approved, even under auto: post_review sends it as a comment.
func TestReviewDraftOwnPR(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.pinReviewPack()
	rc, err := devlane.LoadRepoConfig(e.sv.S.DB, e.repo)
	if err != nil {
		t.Fatal(err)
	}
	rc.ReviewPost = devlane.ReviewPostAuto
	e.saveRepoConfig(rc)
	p := e.newForkPR(ff, 81)
	p.f.pr.Author.Login = "kernel-bot"
	c := &draftCase{e: e, p: p, head: p.f.pr.HeadRefOid}
	c.rf = &reviewForge{forge: e.fg, state: "OPEN", head: c.head}
	f := &reviewOnlyForge{adoptForge: p.f, rf: c.rf}
	e.sv.cfg.Forge, e.cfg.Forge = f, f
	ff.set(p.f.pr.URL, c.status(nil))
	c.l = p.adopt()
	r := c.finish("nit")
	c.settle()
	if x, d := c.draft(); x.Status != "approval" || d.Event != devlane.EventComment || !strings.Contains(d.Why, "your own") ||
		len(c.posted()) != 0 {
		t.Fatalf("draft %s %+v, posts %v", x.Status, d, c.posted())
	}
	if got, err := c.e.postReview(r.ID, Command{}); err != nil || !strings.HasPrefix(got, "done: review posted") ||
		strings.Join(c.posted(), ",") != devlane.EventComment {
		t.Fatalf("post: %q %v, posts %v", got, err, c.posted())
	}
}

// A new head retires the drafts of the head before it, and the PR merging
// or closing retires the ones still held.
func TestReviewDraftRetire(t *testing.T) {
	t.Run("new head", func(t *testing.T) {
		c := newDraftCase(t, "", nil)
		c.finish("blocking")
		old, _ := c.draft()
		c.head = c.p.push("fork2.txt")
		c.p.read(c.status(nil))
		if e, err := store.GetEffect(c.e.sv.S.DB, old.ID); err != nil || e.Status != "stale" ||
			!strings.Contains(e.Detail, "head moved to "+short(c.head)) {
			t.Fatalf("old draft %+v %v", e, err)
		}
		c.finish("blocking")
		if e, d := c.draft(); e.ID == old.ID || e.Status != "approval" || d.Head != c.head {
			t.Fatalf("new draft %s %+v", e.Status, d)
		}
	})
	for _, state := range []string{"MERGED", "CLOSED"} {
		t.Run(state, func(t *testing.T) {
			c := newDraftCase(t, "", nil)
			c.finish("blocking")
			c.p.read(c.status(func(s *devlane.PRStatus) { s.State = state }))
			if e, _ := c.draft(); e.Status != "stale" || c.attention() != nil {
				t.Fatalf("draft after %s: %+v", state, e)
			}
		})
	}
}

// Unfollowing the PR retires its drafts, held or waiting for CI, so none
// posts or stays in needs_attention.
func TestReviewDraftRetireUnfollow(t *testing.T) {
	pending := func(s *devlane.PRStatus) { s.Runs = []devlane.CIRun{{Name: "ci", Result: devlane.CIPending}} }
	for _, tc := range []struct {
		name, sev, status string
		st                func(*devlane.PRStatus)
	}{
		{"held", "blocking", "approval", nil},
		{"ci_wait", "nit", "ci_wait", pending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newDraftCase(t, "", tc.st)
			r := c.finish(tc.sev)
			if e, _ := c.draft(); e.Status != tc.status {
				t.Fatalf("draft %s, want %s", e.Status, tc.status)
			}
			if got := c.e.send(CmdFollow, c.l.ID, Command{Follow: devlane.FollowOff}); !strings.Contains(got, "won't follow") {
				t.Fatalf("unfollow: %q", got)
			}
			if e, d := c.draft(); e.Status != "stale" || !strings.Contains(d.Why, "stopped following") || c.attention() != nil {
				t.Fatalf("draft after unfollow: %s %+v", e.Status, d)
			}
			if got, _ := c.e.postReview(r.ID, Command{}); !strings.Contains(got, "retired and never posts") || len(c.posted()) != 0 {
				t.Fatalf("post after unfollow: %q, posts %v", got, c.posted())
			}
		})
	}
}
