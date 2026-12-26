package supervisor

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// prReviewOn turns the kernel's PR reviews back on for the test repo, which
// repoChecks turns off, with a factory-reviewer pack pinned for them to run
// unless the test keeps none.
func (e *env) prReviewOn(on bool) {
	e.t.Helper()
	if on && !e.noReviewPack {
		e.pinReviewPack()
	}
	rc, err := devlane.LoadRepoConfig(e.sv.S.DB, e.repo)
	if err != nil {
		e.t.Fatal(err)
	}
	rc.NoPRReview = !on
	e.saveRepoConfig(rc)
}

// prReports is the report lanes on lane l's PR.
func (e *env) prReports(l *store.Lane) []store.Lane {
	e.t.Helper()
	lanes, err := store.PRReportLanes(e.sv.S.DB)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []store.Lane
	for _, c := range lanes {
		if c.PR == prNumber(l.PRURL) && sameRepo(&c, l) {
			out = append(out, c)
		}
	}
	return out
}

// runsOf is the stub runs launched for lane id, in launch order.
func (e *env) runsOf(id string) []*stub.Run {
	var out []*stub.Run
	for _, r := range e.ad.Launches() {
		if r.Spec.LaneID == id {
			out = append(out, r)
		}
	}
	return out
}

// Each head a followed lane delivers gets one review lane at that head with
// no captain call, and a newer head closes the review of the older one.
func TestPRReviewEachHead(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.prReviewOn(true)
	l, head, _ := e.following(ff)
	n := prNumber(l.PRURL)

	reports := e.prReports(l)
	if len(reports) != 1 {
		t.Fatalf("%d report lanes on the PR, want 1: %+v", len(reports), reports)
	}
	p1 := reports[0]
	if p1.ID != l.ID+"-p1" || p1.Pack != lane.KindReport || p1.PR != n || p1.StartAt != head || p1.PRReviewOf != l.ID ||
		p1.Delivery != devlane.DeliverNone {
		t.Fatalf("review lane %+v", p1)
	}
	for _, w := range []string{"Review PR #", head, "review-pr", "first head of this PR"} {
		if !strings.Contains(p1.Task, w) {
			t.Errorf("task lacks %q: %s", w, p1.Task)
		}
	}
	// It launches as a captain's PR report does: at the head, with the PR's
	// context.
	e.tick()
	runs := e.runsOf(p1.ID)
	if len(runs) != 1 {
		t.Fatalf("%d runs of %s", len(runs), p1.ID)
	}
	for _, w := range []string{"## Pull request", "at the head of PR #"} {
		if !strings.Contains(runs[0].Spec.Prompt, w) {
			t.Errorf("review brief lacks %q:\n%s", w, runs[0].Spec.Prompt)
		}
	}
	if got := git(t, e.lane(p1.ID).Worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("review worktree at %s, want %s", got, head)
	}

	// Following again on the same head adds none.
	if err := e.sv.queuePRReview(e.sv.S.DB, e.lane(l.ID)); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if got := len(e.prReports(l)); got != 1 {
		t.Fatalf("%d report lanes after a second queue on the same head", got)
	}

	// A fix round pushes a new head: its review starts and the old one,
	// still running, closes without a verdict.
	st := green(l, head)
	st.Runs[0].Result = devlane.CIFail
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	dev := e.runsOf(l.ID)
	head2 := e.round(ff, l, dev[len(dev)-1], "fix.txt", "Fixed it.")
	e.tick()
	reports = e.prReports(l)
	if len(reports) != 2 {
		t.Fatalf("%d report lanes, want 2: %+v", len(reports), reports)
	}
	if old := e.lane(p1.ID); old.State != string(lane.Closed) || old.Verdict != "" {
		t.Fatalf("older review %s is %s (verdict %q), want closed", old.ID, old.State, old.Verdict)
	}
	p2 := reports[1]
	if p2.ID != l.ID+"-p2" || p2.StartAt != head2 || p2.PRReviewOf != l.ID || !strings.Contains(p2.Task, "first head") {
		t.Fatalf("new review lane %+v", p2)
	}

	// Once a review has reported, the next head's review says so.
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET state = 'done', report = 'Looks fine.' WHERE id = ?`, p2.ID); err != nil {
		t.Fatal(err)
	}
	st = green(l, head2)
	st.Runs[0].Result = devlane.CIFail
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	dev = e.runsOf(l.ID)
	head3 := e.round(ff, l, dev[len(dev)-1], "fix2.txt", "Fixed it again.")
	e.tick()
	p3 := e.lane(l.ID + "-p3")
	if p3.StartAt != head3 || !strings.Contains(p3.Task, "earlier head") {
		t.Fatalf("third review lane %+v", p3)
	}
}

// A head a report lane reviews already, from the captain or the kernel,
// gets no second review, and neither does a repo with PR review off or a PR
// no longer open.
func TestPRReviewSkips(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	if got := len(e.prReports(l)); got != 0 {
		t.Fatalf("PR review off, yet %d report lanes", got)
	}
	n := prNumber(l.PRURL)
	e.prReviewOn(true)

	queue := func(key string) {
		t.Helper()
		if _, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "kernel", Type: "kernel.pr_review",
			LaneID: l.ID, DedupKey: key, Payload: prReviewPayload{Head: head}}); err != nil {
			t.Fatal(err)
		}
		e.tick()
	}
	captain := &store.Lane{ID: "capt", Pack: lane.KindReport, Task: "review it", Repo: l.Repo, BaseBranch: l.BaseBranch,
		Branch: "ak/capt", State: string(lane.Done), Delivery: devlane.DeliverNone, PR: n, StartAt: head}
	if err := store.InsertLane(e.sv.S.DB, captain); err != nil {
		t.Fatal(err)
	}
	queue("t1")
	if got := len(e.prReports(l)); got != 1 {
		t.Fatalf("%d report lanes, want only the captain's", got)
	}
	if _, err := e.sv.S.DB.Exec(`DELETE FROM lanes WHERE id = 'capt'`); err != nil {
		t.Fatal(err)
	}

	e.prReviewOn(false)
	queue("t2")
	if got := len(e.prReports(l)); got != 0 {
		t.Fatalf("PR review off, yet %d report lanes", got)
	}
	e.prReviewOn(true)

	st := green(l, head)
	st.State = "CLOSED"
	b, _ := json.Marshal(st)
	if _, err := e.sv.S.DB.Exec(`UPDATE forge_prs SET status = ? WHERE lane_id = ?`, string(b), l.ID); err != nil {
		t.Fatal(err)
	}
	queue("t3")
	if got := len(e.prReports(l)); got != 0 {
		t.Fatalf("closed PR, yet %d report lanes", got)
	}

	skipped := 0
	for _, m := range e.moves(l.ID) {
		if strings.HasPrefix(m, "pr_review_skipped") {
			skipped++
		}
	}
	// The delivery, with PR review off, and the three above.
	if skipped != 4 {
		t.Fatalf("%d skips audited, want 4: %q", skipped, e.moves(l.ID))
	}
}

// prSkips is the pr_review_skipped audits on lane id.
func (e *env) prSkips(id string) []string {
	e.t.Helper()
	rows, err := store.AuditLog(e.sv.S.DB, id, 1000)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Action == "pr_review_skipped" {
			out = append(out, rows[i].Detail)
		}
	}
	return out
}

// queueHead queues the kernel's review of lane l's PR at head and ticks.
func (e *env) queueHead(l *store.Lane, key, head string) {
	e.t.Helper()
	if _, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "kernel", Type: "kernel.pr_review",
		LaneID: l.ID, DedupKey: key, Payload: prReviewPayload{Head: head}}); err != nil {
		e.t.Fatal(err)
	}
	e.tick()
}

// With no factory-reviewer pack to run, the kernel starts no PR review, and
// a review lane that lost its pack refuses to launch bare.
func TestPRReviewNeedsPack(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.noReviewPack = true
	e.prReviewOn(true)
	e.ad.Capability.LoadSkills = true
	l, head, _ := e.following(ff)
	if got := e.prReports(l); len(got) != 0 {
		t.Fatalf("no pack pinned, yet report lanes %+v", got)
	}
	if s := e.prSkips(l.ID); len(s) != 1 || !strings.Contains(s[0], "no skills pack with") {
		t.Fatalf("skips %q", s)
	}

	r := &store.Lane{ID: l.ID + "-p1", Pack: lane.KindReport, Task: "review it", Repo: l.Repo, BaseBranch: l.BaseBranch,
		Branch: "ak/" + l.ID + "-p1", Worktree: filepath.Join(e.cfg.Home, "worktrees", l.ID+"-p1"), WorktreeState: "none",
		Delivery: devlane.DeliverNone, OriginURL: l.OriginURL, PushURL: l.PushURL, Harness: l.Harness,
		PR: prNumber(l.PRURL), StartAt: head, PRReviewOf: l.ID}
	if err := store.InsertLane(e.sv.S.DB, r); err != nil {
		t.Fatal(err)
	}
	if err := e.sv.S.Tx(func(tx *sql.Tx) error { return e.sv.move(tx, r, lane.Submit, lane.Kernel, 0, 0, "test") }); err != nil {
		t.Fatal(err)
	}
	e.tick()
	for _, run := range e.ad.Launches() {
		if run.Spec.LaneID == r.ID {
			t.Fatalf("review lane launched with skills %q", run.Spec.Skills)
		}
	}
	if got := e.lane(r.ID); !strings.Contains(got.OutcomeReason, "no skills pack") {
		t.Fatalf("review lane %s: %q", got.State, got.OutcomeReason)
	}
}

// A queued review of a head the PR has moved past, of a PR a captain's
// report is about to fetch, or of a lane the kernel no longer follows starts
// no lane.
func TestPRReviewSkipsQueued(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.prReviewOn(true)
	l, head, _ := e.following(ff)
	if got := len(e.prReports(l)); got != 1 {
		t.Fatalf("%d report lanes, want 1", got)
	}
	skips := func(want int, why string) {
		t.Helper()
		s := e.prSkips(l.ID)
		if len(s) != want || !strings.Contains(s[want-1], why) {
			t.Fatalf("skips %q, want %d ending in %q", s, want, why)
		}
		if _, err := store.GetLane(e.sv.S.DB, l.ID+"-p2"); err == nil {
			t.Fatal("a second review started")
		}
	}

	e.queueHead(l, "stale", strings.Repeat("0", 40))
	skips(1, "the PR's head is "+short(head)+" now")

	// The kernel's own review at this head is not the dedup here: drop it.
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET start_at = 'x' WHERE id = ?`, l.ID+"-p1"); err != nil {
		t.Fatal(err)
	}
	capt := &store.Lane{ID: "capt", Pack: lane.KindReport, Task: "review it", Repo: l.Repo, BaseBranch: l.BaseBranch,
		Branch: "ak/capt", State: string(lane.Parked), Delivery: devlane.DeliverNone, PR: prNumber(l.PRURL)}
	if err := store.InsertLane(e.sv.S.DB, capt); err != nil {
		t.Fatal(err)
	}
	e.queueHead(l, "pending", head)
	skips(2, "lane capt reviews it")
	if _, err := e.sv.S.DB.Exec(`DELETE FROM lanes WHERE id = 'capt'`); err != nil {
		t.Fatal(err)
	}

	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET state = 'done', follow_round = '' WHERE id = ?`, l.ID); err != nil {
		t.Fatal(err)
	}
	e.queueHead(l, "gone", head)
	skips(3, "no longer follows")
}

// Adopting a PR reviews its head as a delivery would.
func TestPRReviewAdopted(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.prReviewOn(true)
	git(t, e.repo, "checkout", "-b", "hand-opened")
	git(t, e.repo, "commit", "--allow-empty", "-m", "by hand")
	git(t, e.repo, "push", "origin", "hand-opened")
	head := git(t, e.repo, "rev-parse", "HEAD")
	git(t, e.repo, "checkout", "main")
	f := &adoptForge{threadForge: &threadForge{followForge: ff}, pr: devlane.ExistingPR{
		PR:    devlane.PR{Number: 81, URL: "https://github.com/o/r/pull/81", State: "OPEN", HeadRefOid: head},
		Title: "Hand opened", Body: "Keep it.", Branch: "hand-opened", Base: "main",
	}}
	e.sv.cfg.Forge, e.cfg.Forge = f, f
	id, _, err := Adopt(e.sv.S, e.clk.Now(), Command{Repo: e.repo, PR: 81})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	l := e.want(id, "following")
	e.tick()
	reports := e.prReports(l)
	if len(reports) != 1 || reports[0].ID != id+"-p1" || reports[0].StartAt != head || reports[0].PR != 81 {
		t.Fatalf("report lanes %+v", reports)
	}
	if runs := e.runsOf(id + "-p1"); len(runs) != 1 || runs[0].Spec.Skills == "" {
		t.Fatalf("runs of %s: %+v", id+"-p1", runs)
	}
	if got := git(t, e.lane(id+"-p1").Worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("review worktree at %s, want %s", got, head)
	}
}
