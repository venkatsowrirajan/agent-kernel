package supervisor

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// reviewForge is the env's forge with a PR that takes reviews.
type reviewForge struct {
	*forge
	mu      sync.Mutex
	state   string
	head    string // the PR's head, "" for none
	ownPR   bool
	posted  []devlane.ReviewRequest
	reviews []devlane.PostedReview
	urls    []string
	// gate, when set, holds each PostReview until it closes. entered
	// counts the calls that reached it.
	gate    chan struct{}
	entered int
}

func (f *reviewForge) PRDescription(_ context.Context, _, url string) (*devlane.PR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.urls = append(f.urls, url)
	return &devlane.PR{URL: url, State: f.state, HeadRefOid: f.head, BaseRefOid: "0123456789abcdef0123456789abcdef01234567"}, nil
}

func (f *reviewForge) CompareDiff(context.Context, string, string, string, string) (string, error) {
	return "diff --git a/hello.txt b/hello.txt\n--- /dev/null\n+++ b/hello.txt\n@@ -0,0 +1 @@\n+hello\n", nil
}

func (f *reviewForge) PRReviews(context.Context, string, string) ([]devlane.PostedReview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reviews, nil
}

func (f *reviewForge) PostReview(_ context.Context, _, _ string, r devlane.ReviewRequest) (*devlane.PostedReview, error) {
	f.mu.Lock()
	f.entered++
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posted = append(f.posted, r)
	if f.ownPR && r.Event == devlane.EventRequestChanges {
		return nil, fmt.Errorf("%w: (HTTP 422)", devlane.ErrOwnPR)
	}
	p := devlane.PostedReview{ID: int64(len(f.posted)), Body: r.Body, Author: "me", Mine: true,
		URL: fmt.Sprintf("https://github.com/o/r/pull/1#pullrequestreview-%d", len(f.posted))}
	f.reviews = append(f.reviews, p)
	return &p, nil
}

// postReview sends post_review for lane id and ticks until it is acked,
// returning its result, or the error Send gave.
func (e *env) postReview(id string, c Command) (string, error) {
	e.t.Helper()
	ev, err := Send(e.sv.S, e.clk.Now(), CmdPostReview, id, c)
	if err != nil {
		return "", err
	}
	for range 500 {
		e.tick()
		got, err := store.GetEvent(e.sv.S.DB, ev)
		if err != nil {
			e.t.Fatal(err)
		}
		if got.Status == "done" || got.Status == "rejected" {
			return got.Status + ": " + got.Result, nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	last, _ := store.GetEvent(e.sv.S.DB, ev)
	e.t.Fatalf("post_review event %d never ended: %s %s", ev, last.Status, last.LastError)
	return "", nil
}

func verdictReport(head, sev string) string {
	return "Findings.\n\n```json review-verdict\n" + `{"schema":1,"head_sha":"` + head + `","base_sha":"` + head +
		`","verdict":"request_changes","intent":"stated","risk":{"level":"low","reason":"one file"},` +
		`"findings":[{"severity":"` + sev + `","where":"hello.txt:1","text":"Say hello louder.","confidence":90},` +
		`{"severity":"nit","where":"README.md:4","text":"Not in this diff.","confidence":90}],` +
		`"coverage":{"reviewed":["hello.txt"],"unreviewed":[]}}` + "\n```\n"
}

func TestPostReview(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	dev, head, _ := e.devPR()
	f := &reviewForge{forge: e.fg, state: "OPEN"}
	e.sv.cfg.Forge = f

	// A dev lane isn't a PR review, and a review without a typed verdict has
	// nothing to post.
	plain := e.reviewPR(1, e.tick, func(string) string { return "Looks fine, no verdict block." })
	for id, why := range map[string]string{dev.ID: "isn't a PR review", plain: "has no typed verdict"} {
		if got, err := e.postReview(id, Command{}); err != nil || !strings.Contains(got, "rejected: ") || !strings.Contains(got, why) {
			t.Fatalf("lane %s: %q %v, want %q", id, got, err, why)
		}
	}

	id := e.reviewPR(1, e.tick, func(h string) string { return verdictReport(h, "should_fix") })
	e.want(id, "done")
	// Outside away mode a mandate is refused.
	if _, err := e.postReview(id, Command{Mandate: "post reviews"}); err == nil || !strings.Contains(err.Error(), "away mode only") {
		t.Fatalf("mandate outside away: %v", err)
	}
	got, err := e.postReview(id, Command{})
	if err != nil || !strings.HasPrefix(got, "done: review posted: https://github.com/o/r/pull/1#pullrequestreview-1 (head "+head+
		", REQUEST_CHANGES, 1 on changed lines, 1 in the body)") {
		t.Fatalf("post: %q %v", got, err)
	}
	if len(f.posted) != 1 || f.posted[0].CommitID != head || len(f.posted[0].Comments) != 1 ||
		f.posted[0].Comments[0].Path != "hello.txt" || !strings.Contains(f.posted[0].Body, "`README.md:4`") {
		t.Fatalf("posted %+v", f.posted)
	}
	if !strings.HasSuffix(f.urls[len(f.urls)-1], "/pull/1") {
		t.Fatalf("PR URL %q", f.urls[len(f.urls)-1])
	}
	if url, err := PostedReview(e.sv.S.DB, id); err != nil || url != "https://github.com/o/r/pull/1#pullrequestreview-1" {
		t.Fatalf("posted review %q %v", url, err)
	}

	// The same lane and head again is refused and posts nothing.
	if got, err := e.postReview(id, Command{}); err != nil || !strings.Contains(got, "rejected: ") ||
		!strings.Contains(got, "already has this lane's review") || len(f.posted) != 1 {
		t.Fatalf("second post: %q %v, %d posts", got, err, len(f.posted))
	}

	// A post cut short by a restart is on the PR but not logged: the next
	// command records it and posts nothing.
	if _, err := e.sv.S.DB.Exec(`DELETE FROM audit WHERE lane_id = ? AND action = ?`, id, AuditReviewPosted); err != nil {
		t.Fatal(err)
	}
	if got, err := e.postReview(id, Command{}); err != nil || !strings.HasPrefix(got, "done: review already on the PR") || len(f.posted) != 1 {
		t.Fatalf("after a restart: %q %v, %d posts", got, err, len(f.posted))
	}
}

func TestPostReviewOwnPRAndClosed(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.devPR()
	f := &reviewForge{forge: e.fg, state: "OPEN", ownPR: true}
	e.sv.cfg.Forge = f
	id := e.reviewPR(1, e.tick, func(h string) string { return verdictReport(h, "blocking") })
	got, err := e.postReview(id, Command{})
	if err != nil || !strings.Contains(got, ", COMMENT, ") || !strings.Contains(got, "own PR, so it went as a comment") ||
		len(f.posted) != 2 || !e.audited(id, AuditReviewPosted, "own PR") {
		t.Fatalf("own PR: %q %v, %d posts", got, err, len(f.posted))
	}

	other := e.reviewPR(1, e.tick, func(h string) string { return verdictReport(h, "nit") })
	f.state = "CLOSED"
	if got, err := e.postReview(other, Command{}); err != nil || !strings.Contains(got, "rejected: ") ||
		!strings.Contains(got, "is closed") || len(f.posted) != 2 {
		t.Fatalf("closed PR: %q %v", got, err)
	}
}

// While away, the captain's post_review needs a mandate quote and records
// it. The user's own command needs none.
func TestPostReviewAway(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.devPR()
	f := &reviewForge{forge: e.fg, state: "OPEN"}
	e.sv.cfg.Forge = f
	id := e.reviewPR(1, e.tick, func(h string) string { return verdictReport(h, "nit") })
	words := "Post the reviews you finish."
	if err := store.SetPresence(e.sv.S.DB, store.Presence{Mode: store.Away, Since: 100, Instructions: words}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.postReview(id, Command{Session: "s1"}); err == nil || !strings.Contains(err.Error(), "needs the mandate sentence") {
		t.Fatalf("away without a mandate: %v", err)
	}
	got, err := e.postReview(id, Command{Mandate: words, Session: "s1"})
	if err != nil || !strings.Contains(got, "done: review posted") || len(f.posted) != 1 || f.posted[0].Event != devlane.EventComment {
		t.Fatalf("away with a mandate: %q %v", got, err)
	}
	acts, err := store.AwayActions(e.sv.S.DB, 0, 0, e.clk.Now()+1)
	if err != nil || len(acts) != 1 || acts[0].Action != CmdPostReview || acts[0].Mandate != words {
		t.Fatalf("away actions %+v %v", acts, err)
	}
	if l := e.lane(id); l.State != string(lane.Done) {
		t.Fatalf("lane is %s after posting", l.State)
	}
	// The user's own command, with no captain session, needs no quote.
	mine := e.reviewPR(1, e.tick, func(h string) string { return verdictReport(h, "nit") })
	if got, err := e.postReview(mine, Command{}); err != nil || !strings.Contains(got, "done: review posted") {
		t.Fatalf("away from the CLI: %q %v", got, err)
	}
}

// Two post_review commands for one lane never post twice: the second waits
// while the first is in flight, then finds its marker on the PR.
func TestPostReviewConcurrent(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.devPR()
	f := &reviewForge{forge: e.fg, state: "OPEN", gate: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(f.gate) }) }
	t.Cleanup(release) // so a failure never leaves a post held
	e.sv.cfg.Forge = f
	id := e.reviewPR(1, e.tick, func(h string) string { return verdictReport(h, "nit") })
	var evs []int64
	for range 2 {
		ev, err := Send(e.sv.S, e.clk.Now(), CmdPostReview, id, Command{})
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, ev)
	}
	entered := func() int { f.mu.Lock(); defer f.mu.Unlock(); return f.entered }
	// e.tick waits for every job to end, so while a post is held the
	// test ticks once at a time. Both events get their turns meanwhile.
	for i := 0; i < 200 && entered() == 0; i++ {
		e.tickOnce()
		time.Sleep(5 * time.Millisecond)
	}
	for range 20 {
		e.clk.Add(2)
		e.tickOnce()
		time.Sleep(5 * time.Millisecond)
	}
	if n := entered(); n != 1 {
		t.Fatalf("%d posts in flight at once, want 1", n)
	}
	release()
	results := map[string]int{}
	for i := 0; i < 500 && len(results) < 2; i++ {
		e.clk.Add(2)
		e.tick()
		results = map[string]int{}
		for _, ev := range evs {
			got, err := store.GetEvent(e.sv.S.DB, ev)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status == "done" || got.Status == "rejected" {
				results[got.Status+": "+got.Result]++
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(f.posted) != 1 || len(results) != 2 {
		t.Fatalf("%d posts, results %v", len(f.posted), results)
	}
	for r := range results {
		if !strings.HasPrefix(r, "done: review posted") && !strings.Contains(r, "already has this lane's review") {
			t.Fatalf("result %q", r)
		}
	}
}

// A review worker can repoint origin in the shared repo config. post_review
// then refuses, rather than post to whatever PR origin names now.
func TestPostReviewOriginMoved(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.devPR()
	f := &reviewForge{forge: e.fg, state: "OPEN"}
	e.sv.cfg.Forge = f
	id := e.reviewPR(1, e.tick, func(h string) string { return verdictReport(h, "should_fix") })
	e.want(id, "done")
	if e.lane(id).OriginURL == "" {
		t.Fatal("the review lane recorded no origin")
	}
	git(t, e.repo, "remote", "set-url", "origin", "https://github.com/someone/else.git")
	got, err := e.postReview(id, Command{})
	if err != nil || !strings.Contains(got, "rejected: ") || !strings.Contains(got, "changed after the lane was submitted") {
		t.Fatalf("post after origin moved: %q %v", got, err)
	}
	if len(f.posted) != 0 || len(f.urls) != 0 {
		t.Fatalf("sent %d reviews, read %v", len(f.posted), f.urls)
	}
}

// A lane that moves while its post is in flight, as a cleanup moves it, still
// records the post: the review is on the PR by then, and guard's "moved
// since you looked" held when the post started, not after.
func TestPostReviewLaneMovedMidPost(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.devPR()
	f := &reviewForge{forge: e.fg, state: "OPEN", gate: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(f.gate) }) }
	t.Cleanup(release)
	e.sv.cfg.Forge = f
	id := e.reviewPR(1, e.tick, func(h string) string { return verdictReport(h, "nit") })
	at, err := store.LastMove(e.sv.S.DB, id)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := Send(e.sv.S, e.clk.Now(), CmdPostReview, id, Command{AtMove: at})
	if err != nil {
		t.Fatal(err)
	}
	entered := func() int { f.mu.Lock(); defer f.mu.Unlock(); return f.entered }
	for i := 0; i < 200 && entered() == 0; i++ {
		e.tickOnce()
		time.Sleep(5 * time.Millisecond)
	}
	if entered() != 1 {
		t.Fatal("the post never started")
	}
	if _, err := Send(e.sv.S, e.clk.Now(), CmdCleanup, id, Command{}); err != nil {
		t.Fatal(err)
	}
	// The cleanup waits for the post to end, so the post ends inside the
	// cleanup's tick, and its result is taken after the lane moved.
	go func() { time.Sleep(50 * time.Millisecond); release() }()
	e.tickOnce()
	if s := e.lane(id).State; s != string(lane.Closed) {
		t.Fatalf("lane is %s, want closed", s)
	}
	for range 500 {
		e.tick()
		got, err := store.GetEvent(e.sv.S.DB, ev)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status == "done" || got.Status == "rejected" {
			if !strings.HasPrefix(got.Result, "review posted: ") || got.Status != "done" {
				t.Fatalf("post after the lane moved: %s: %s", got.Status, got.Result)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if url, err := PostedReview(e.sv.S.DB, id); err != nil || url != "https://github.com/o/r/pull/1#pullrequestreview-1" {
		t.Fatalf("posted review %q %v, %d posts", url, err, len(f.posted))
	}
}
