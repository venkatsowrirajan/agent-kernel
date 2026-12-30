package supervisor

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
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

	// Following again on the same head, later, queues nothing: the key
	// holds the head, not the time.
	e.clk.Add(60)
	if err := e.sv.queuePRReview(e.sv.S.DB, e.lane(l.ID)); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE type = 'kernel.pr_review' AND lane_id = ?`,
		l.ID).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("%d PR review events after a second queue on the same head, want 1: %v", queued, err)
	}
	e.tick()
	if got := len(e.prReports(l)); got != 1 {
		t.Fatalf("%d report lanes after a second queue on the same head", got)
	}

	// A fix round pushes a new head: its review starts and the old one,
	// still running, closes without a verdict.
	head2 := e.fixPush(ff, l, head, "fix.txt")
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

// fixPush runs a fix round on lane l's PR that pushes a new head, as a
// failing check at head starts one, and returns the new head.
func (e *env) fixPush(ff *followForge, l *store.Lane, head, file string) string {
	e.t.Helper()
	st := green(l, head)
	st.Runs[0].Result = devlane.CIFail
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	dev := e.runsOf(l.ID)
	head2 := e.round(ff, l, dev[len(dev)-1], file, "Fixed it.")
	e.tick()
	return head2
}

// A review of an older head that closed before it reported doesn't make the
// next head's review a re-review.
func TestPRReviewClosedUnreportedIsNotEarlier(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.prReviewOn(true)
	l, head, _ := e.following(ff)
	p1 := l.ID + "-p1"
	e.send(CmdCancel, p1, Command{})
	e.tick()
	e.send(CmdDiscard, p1, Command{})
	if got := e.lane(p1); got.State != string(lane.Closed) || got.Report != "" {
		t.Fatalf("%s is %s with report %q", p1, got.State, got.Report)
	}
	head2 := e.fixPush(ff, l, head, "fix.txt")
	if p2 := e.lane(l.ID + "-p2"); p2.StartAt != head2 || !strings.Contains(p2.Task, "first head") {
		t.Fatalf("review lane %+v", p2)
	}
}

// A newer head closes only the kernel's own unfinished reviews: a finished
// one and a captain's report on an older head stay.
func TestPRReviewKeepsOthersOnNewHead(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.prReviewOn(true)
	l, head, _ := e.following(ff)
	p1 := l.ID + "-p1"
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET state = 'done', report = 'Looks fine.' WHERE id = ?`, p1); err != nil {
		t.Fatal(err)
	}
	capt := &store.Lane{ID: "capt", Pack: lane.KindReport, Task: "review it", Repo: l.Repo, BaseBranch: l.BaseBranch,
		Branch: "ak/capt", State: string(lane.Parked), Delivery: devlane.DeliverNone, PR: prNumber(l.PRURL),
		StartAt: strings.Repeat("0", 40)}
	if err := store.InsertLane(e.sv.S.DB, capt); err != nil {
		t.Fatal(err)
	}
	head2 := e.fixPush(ff, l, head, "fix.txt")
	if got := e.lane(p1).State; got != string(lane.Done) {
		t.Fatalf("finished review %s is %s, want done", p1, got)
	}
	if got := e.lane("capt").State; got != string(lane.Parked) {
		t.Fatalf("captain's report is %s, want parked", got)
	}
	if p2 := e.lane(l.ID + "-p2"); p2.StartAt != head2 || !strings.Contains(p2.Task, "earlier head") {
		t.Fatalf("review lane %+v", p2)
	}
}

// The kernel skips the review when the pinned pack has no factory-reviewer
// or the harness can't load a pack.
func TestPRReviewSkipsWithoutSkills(t *testing.T) {
	for _, tc := range []struct {
		name, why string
		setup     func(e *env)
	}{
		{"no reviewer", "no skills pack with", func(e *env) {
			url, _ := skillstest.Repo(e.t)
			if _, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "good"); err != nil {
				e.t.Fatal(err)
			}
			e.ad.Capability.LoadSkills = true
		}},
		{"no load", "can't load a skills pack", func(e *env) {
			e.pinReviewPack()
			e.ad.Capability.LoadSkills = false
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parallelForgeTest(t)
			e, ff := newFollowEnv(t)
			e.noReviewPack = true
			e.prReviewOn(true)
			tc.setup(e)
			l, _, _ := e.following(ff)
			if got := e.prReports(l); len(got) != 0 {
				t.Fatalf("report lanes %+v", got)
			}
			if s := e.prSkips(l.ID); len(s) != 1 || !strings.Contains(s[0], tc.why) {
				t.Fatalf("skips %q, want one with %q", s, tc.why)
			}
		})
	}
}

// A kernel review still under way closes, with no verdict, once its PR
// merges.
func TestPRReviewEndsWithPR(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.prReviewOn(true)
	l, head, _ := e.following(ff)
	p1 := l.ID + "-p1"
	if got := e.lane(p1).State; lane.Terminal(lane.State(got)) {
		t.Fatalf("%s is %s before the merge", p1, got)
	}
	st := green(l, head)
	st.State = "MERGED"
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.tick()
	if got := e.lane(l.ID); !lane.Terminal(lane.State(got.State)) {
		t.Fatalf("lane %s is %s after the merge", l.ID, got.State)
	}
	if got := e.lane(p1); got.State != string(lane.Closed) || got.Verdict != "" {
		t.Fatalf("review %s is %s (verdict %q), want closed", p1, got.State, got.Verdict)
	}
}

// A kernel review loads the pack's review.pr role when the pack has one.
func TestPRReviewLoadsPRRole(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.noReviewPack = true
	e.prReviewOn(true)
	repo := t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	md := func(name string) string {
		return "---\nname: " + name + "\ndescription: " + name + " it\n---\nDo it.\n"
	}
	for path, text := range map[string]string{
		"registry.json": `{"schema": 1,
  "skills": [{"name": "implement", "plugin": "factory-worker"}, {"name": "review", "plugin": "factory-reviewer"},
    {"name": "review-pr", "plugin": "factory-reviewer"}],
  "roles": {"dev": {"skills": ["implement"], "entry": {"dev": "implement"}}, "review": {"skills": ["review"]},
    "review.pr": {"skills": ["review", "review-pr"]}}}`,
		"skills/implement/SKILL.md": md("implement"), "skills/review/SKILL.md": md("review"),
		"skills/review-pr/SKILL.md": md("review-pr"),
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, path), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "pack")
	git(t, repo, "tag", "v1")
	if _, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, "file://"+repo, "v1"); err != nil {
		t.Fatal(err)
	}
	e.ad.Capability.LoadSkills = true
	l, _, _ := e.following(ff)
	runs := e.runsOf(l.ID + "-p1")
	if len(runs) != 1 {
		p1 := e.lane(l.ID + "-p1")
		t.Fatalf("%d runs of the review: %s %q", len(runs), p1.State, p1.OutcomeReason)
	}
	if _, err := os.Stat(filepath.Join(runs[0].Spec.Skills, "skills", "review-pr", "SKILL.md")); err != nil {
		t.Fatalf("review run loads no review-pr skill: %v", err)
	}
}

// The PR ending closes only the kernel's unfinished reviews: a finished one
// and a captain's report on the PR stay.
func TestPRReviewEndKeepsFinished(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.prReviewOn(true)
	l, head, _ := e.following(ff)
	p1 := l.ID + "-p1"
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET state = 'done', report = 'Looks fine.' WHERE id = ?`, p1); err != nil {
		t.Fatal(err)
	}
	capt := &store.Lane{ID: "capt", Pack: lane.KindReport, Task: "review it", Repo: l.Repo, BaseBranch: l.BaseBranch,
		Branch: "ak/capt", State: string(lane.Parked), Delivery: devlane.DeliverNone, PR: prNumber(l.PRURL),
		StartAt: strings.Repeat("0", 40)}
	if err := store.InsertLane(e.sv.S.DB, capt); err != nil {
		t.Fatal(err)
	}
	head2 := e.fixPush(ff, l, head, "fix.txt")
	p2 := l.ID + "-p2"
	if got := e.lane(p2).State; lane.Terminal(lane.State(got)) {
		t.Fatalf("%s is %s before the merge", p2, got)
	}
	st := green(l, head2)
	st.State = "MERGED"
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.tick()
	if got := e.lane(p2); got.State != string(lane.Closed) || got.Verdict != "" {
		t.Fatalf("review %s is %s (verdict %q), want closed", p2, got.State, got.Verdict)
	}
	if got := e.lane(p1).State; got != string(lane.Done) {
		t.Fatalf("finished review %s is %s, want done", p1, got)
	}
	if got := e.lane("capt").State; got != string(lane.Parked) {
		t.Fatalf("captain's report is %s, want parked", got)
	}
}
