package supervisor

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// addWorkspace adds a named workspace and returns its id.
func (e *env) addWorkspace(name string) int64 {
	e.t.Helper()
	w := &store.Workspace{Name: name, CreatedAt: 1}
	if err := store.AddWorkspace(e.sv.S.DB, e.cfg.Home, w); err != nil {
		e.t.Fatal(err)
	}
	return w.ID
}

// homeRepo homes the repo newEnv registered in workspace id.
func (e *env) homeRepo(id int64) {
	e.t.Helper()
	r, err := store.RepoAt(e.sv.S.DB, e.repo)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := store.SetRepoWorkspace(e.sv.S.DB, r.Name, id); err != nil {
		e.t.Fatal(err)
	}
}

// eventResult is the supervisor's result for event id.
func (e *env) eventResult(id int64) string {
	e.t.Helper()
	ev, err := store.GetEvent(e.sv.S.DB, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return ev.Result
}

// A submit lands in the workspace it names, else the repo's home, else the
// submitting session's, else default, and the result names a named one. A
// queued submit keeps the workspace it resolved at submit after its repo is
// homed elsewhere and the supervisor restarts. An unknown workspace is
// refused with nothing queued.
func TestWorkspaceSubmit(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	work, oss := e.addWorkspace("work"), e.addWorkspace("oss")

	plain, plainEv, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "plain", Repo: e.repo})
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "from a bound session", Repo: e.repo,
		SessionWorkspace: oss})
	if err != nil {
		t.Fatal(err)
	}
	e.homeRepo(work)
	homed, homedEv, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "homed", Repo: e.repo, SessionWorkspace: oss})
	if err != nil {
		t.Fatal(err)
	}
	named, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "named", Repo: e.repo, Workspace: "oss"})
	if err != nil {
		t.Fatal(err)
	}
	dflt, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "default", Repo: e.repo, Workspace: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "nope", Repo: e.repo, Workspace: "nope"}); err == nil ||
		!strings.Contains(err.Error(), "workspace nope doesn't exist") {
		t.Fatalf("unknown workspace: %v", err)
	}
	if _, subs, _ := store.RepoWork(e.sv.S.DB, e.repo); len(subs) != 5 {
		t.Fatalf("queued submits %v, want 5", subs)
	}

	// Homed elsewhere while queued, across a restart.
	e.homeRepo(oss)
	e.reopen()
	e.tick()
	for id, want := range map[string]int64{plain: 0, session: oss, homed: work, named: oss, dflt: 0} {
		if got := e.lane(id).WorkspaceID; got != want {
			t.Errorf("lane %s in workspace %d, want %d", id, got, want)
		}
	}
	if res := e.eventResult(homedEv); !strings.HasPrefix(res, "queued lane "+homed+" in workspace work") {
		t.Errorf("homed result %q", res)
	}
	if res := e.eventResult(plainEv); strings.Contains(res, "workspace") {
		t.Errorf("default result %q", res)
	}
}

// While a supervisor from before workspaces leads, a submit that would land
// in a named workspace is refused with nothing queued, and one in default
// still goes through.
func TestWorkspaceSubmitOldLeader(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.homeRepo(e.addWorkspace("work"))
	if _, err := e.sv.S.DB.Exec(`UPDATE leader SET workspace_epoch = 0`); err != nil {
		t.Fatal(err)
	}
	_, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "homed", Repo: e.repo})
	if err == nil || !strings.Contains(err.Error(), "older ak, which ignores workspaces") ||
		!strings.Contains(err.Error(), "ask the user before restarting it with this ak") {
		t.Fatalf("homed submit under an old leader: %v", err)
	}
	if _, subs, _ := store.RepoWork(e.sv.S.DB, e.repo); len(subs) != 0 {
		t.Fatalf("queued %v", subs)
	}
	if _, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "default", Repo: e.repo, Workspace: "default"}); err != nil {
		t.Fatalf("default submit: %v", err)
	}
}

// A review lane is in its parent's workspace.
func TestWorkspaceReviewLane(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.homeRepo(e.addWorkspace("work"))
	id := e.submitReviewed("add a greeting")
	e.tick()
	rv, _ := e.finish(id, e.launches(1), "a.txt")
	if p := e.lane(id); p.WorkspaceID == 0 || rv.WorkspaceID != p.WorkspaceID {
		t.Fatalf("review lane in workspace %d, parent in %d", rv.WorkspaceID, p.WorkspaceID)
	}
}

// A running lane moved into a workspace, as ak workspace adopt moves it,
// keeps its worktree and delivers from it.
func TestWorkspaceAdoptRunningLane(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submit("Add hello.txt")
	e.tick()
	l := e.want(id, "running")
	r := e.launches(1)
	work := e.addWorkspace("work")
	e.homeRepo(work)
	if n, _, err := store.MoveRepoWork(e.sv.S.DB, work, e.repo); err != nil || n != 1 {
		t.Fatalf("moved %d lanes: %v", n, err)
	}
	e.hook(r, adapter.HookBusy)
	e.commit(r, "hello.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "added hello.txt"})
	e.tick()
	done := e.want(id, "done")
	if done.WorkspaceID != work || done.Worktree != l.Worktree || done.PRURL == "" ||
		git(t, e.origin, "rev-parse", "refs/heads/"+done.Branch) != git(t, l.Worktree, "rev-parse", "HEAD") {
		t.Fatalf("lane %+v, worktree was %s", done, l.Worktree)
	}
}

// A submit queued with no workspace_id, as an older client queues one,
// lands in the workspace its repo is homed in when the supervisor takes it.
// One that named default stays in default (TestWorkspaceSubmit).
func TestWorkspaceSubmitWithoutID(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	work := e.addWorkspace("work")
	e.homeRepo(work)
	if _, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "captain",
		Type: "captain." + CmdSubmit, LaneID: "old1", DedupKey: "submit:old1",
		Payload: map[string]string{"task": "from an older client", "repo": e.repo}}); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if got := e.lane("old1").WorkspaceID; got != work {
		t.Fatalf("lane in workspace %d, want %d", got, work)
	}
}

// A queued submit whose workspace was removed before the supervisor took it
// is rejected, and no lane is made.
func TestWorkspaceRemovedBeforeSubmitRuns(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	work := e.addWorkspace("work")
	e.homeRepo(work)
	id, ev, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "homed", Repo: e.repo})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.sv.S.DB.Exec(`UPDATE workspaces SET status = 'removed' WHERE id = ?`, work); err != nil {
		t.Fatal(err)
	}
	e.tick()
	got, err := store.GetEvent(e.sv.S.DB, ev)
	if err != nil || !strings.HasPrefix(got.Result, "rejected: workspace") ||
		!strings.Contains(got.Result, "doesn't exist any more") {
		t.Fatalf("event %+v: %v", got, err)
	}
	if _, err := store.GetLane(e.sv.S.DB, id); err == nil {
		t.Fatal("lane made in a removed workspace")
	}
}

// An adopted PR's lane is in the workspace its repo is homed in, whether the
// adoption carried the workspace or was queued without one.
func TestWorkspaceAdoption(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	work := e.addWorkspace("work")
	e.homeRepo(work)
	git(t, e.repo, "checkout", "-b", "hand-opened")
	git(t, e.repo, "push", "origin", "hand-opened")
	head := git(t, e.repo, "rev-parse", "HEAD")
	git(t, e.repo, "checkout", "main")
	f := &adoptForge{threadForge: &threadForge{followForge: ff}, pr: devlane.ExistingPR{
		PR:    devlane.PR{Number: 81, URL: "https://github.com/o/r/pull/81", State: "OPEN", HeadRefOid: head},
		Title: "Hand opened", Body: "Keep it.", Branch: "hand-opened", Base: "main",
	}}
	e.sv.cfg.Forge = f
	e.cfg.Forge = f
	id, ev, err := Adopt(e.sv.S, e.clk.Now(), Command{Repo: e.repo, PR: 81})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	if l := e.want(id, "following"); l.WorkspaceID != work {
		t.Fatalf("adopted lane in workspace %d, want %d", l.WorkspaceID, work)
	}
	if res := e.eventResult(ev); !strings.Contains(res, "lane "+id+" in workspace work follows") {
		t.Fatalf("adopt result %q", res)
	}
	e.send(CmdDiscard, id, Command{})
	e.want(id, "closed")
	if _, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "captain",
		Type: "captain." + CmdAdopt, LaneID: "old2", DedupKey: "adopt:old2",
		Payload: map[string]any{"repo": e.repo, "pr": 81, "delivery": "pr", "follow": "on"}}); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if l := e.want("old2", "following"); l.WorkspaceID != work {
		t.Fatalf("lane adopted without an id in workspace %d, want %d", l.WorkspaceID, work)
	}
}

// A judge lane is in the workspace of the lane it judges.
func TestWorkspaceJudgeLane(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, judgeCaps, nil)
	work := e.addWorkspace("work")
	e.homeRepo(work)
	e.judgeTiers(map[string][]string{ClassReviewDone: {"rule", "cheap"}})
	id := e.submitReviewed("add a greeting")
	e.tick()
	_, rr := e.finish(id, e.launches(1), "a.txt")
	e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges, Findings: blockingAndNit()})
	e.tick()
	e.tick()
	if e.judgeRun(id+"-j1") == nil {
		t.Fatal("judge never launched")
	}
	if j := e.lane(id + "-j1"); j.WorkspaceID != work {
		t.Fatalf("judge lane in workspace %d, want %d", j.WorkspaceID, work)
	}
}

// The kernel's review of a followed PR is in the followed lane's workspace,
// and takes that workspace's defaults.
func TestWorkspacePRReviewLane(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.ad.Capability.PickModel = true
	work := e.addWorkspace("work")
	e.setWorkspace(work, func(w *store.Workspace) { w.Defaults.Model = "work-model" })
	e.homeRepo(work)
	e.prReviewOn(true)
	l, _, _ := e.following(ff)
	reports := e.prReports(l)
	if len(reports) != 1 || l.WorkspaceID != work || reports[0].WorkspaceID != work {
		t.Fatalf("followed lane in %d, reviews %+v, want workspace %d", l.WorkspaceID, reports, work)
	}
	if r := reports[0]; r.Model != "work-model" || r.ModelSource != store.SourceWorkspace {
		t.Fatalf("PR review lane model %q [%s], want work-model [workspace]", r.Model, r.ModelSource)
	}
}

// setWorkspace changes workspace id's config with set and saves it.
func (e *env) setWorkspace(id int64, set func(w *store.Workspace)) {
	e.t.Helper()
	w, err := store.GetWorkspace(e.sv.S.DB, id)
	if err != nil {
		e.t.Fatal(err)
	}
	set(w)
	if err := store.SetWorkspaceConfig(e.sv.S.DB, w); err != nil {
		e.t.Fatal(err)
	}
}

// A lane takes its workspace's model and effort over the environment's, and
// the repo's and its own over the workspace's. The run and its launch audit
// name the workspace as the source.
func TestWorkspaceDefaults(t *testing.T) {
	// TestMain clears AK_*.
	t.Setenv("AK_MODEL", "env-model")
	t.Setenv("AK_REASONING_EFFORT", "low")
	caps := hooked
	caps.PickModel, caps.PickReasoningEffort = true, true
	e := newEnv(t, caps, nil)
	work := e.addWorkspace("work")
	e.setWorkspace(work, func(w *store.Workspace) {
		w.Defaults = store.WorkspaceDefaults{Model: "work-model", ReasoningEffort: "high"}
	})
	e.homeRepo(work)
	launch := func(c Command, n int) string {
		t.Helper()
		c.Task, c.Repo = "task", e.repo
		id, _, err := Submit(e.sv.S, e.clk.Now(), "", c)
		if err != nil {
			t.Fatal(err)
		}
		e.tick()
		e.launches(n)
		return id
	}
	ws := launch(Command{}, 1)
	e.wantLaunch(ws, "work-model", store.SourceWorkspace, "high", store.SourceWorkspace)
	if !e.audited(ws, "launch", "model work-model [workspace], effort high [workspace]") {
		t.Fatal("launch audit lacks the workspace source")
	}
	dflt := launch(Command{Workspace: store.DefaultWorkspace}, 2)
	e.wantLaunch(dflt, "env-model", store.SourceEnv, "low", store.SourceEnv)
	e.repoChecks(devlane.RepoConfig{Model: "repo-model"})
	repo := launch(Command{}, 3)
	e.wantLaunch(repo, "repo-model", store.SourceRepo, "high", store.SourceWorkspace)
	own := launch(Command{Model: "lane-model"}, 4)
	e.wantLaunch(own, "lane-model", store.SourceLane, "high", store.SourceWorkspace)
}

// A reviewer takes the workspace's harness, model and effort between the
// repo's and the environment's.
func TestWorkspaceReviewDefaults(t *testing.T) {
	t.Parallel()
	d := launchDefaults{Harness: "copilot", Env: map[string]string{"AK_REVIEW_HARNESS": "claude-code",
		"AK_REVIEW_MODEL": "env-model", "AK_REVIEW_REASONING_EFFORT": "low"}}
	d.WS = store.WorkspaceDefaults{ReviewHarness: "copilot", ReviewModel: "ws-model", ReviewReasoningEffort: "high"}
	h, m, src := d.resolveReview("", "", devlane.RepoConfig{}, "claude-code")
	effort, esrc := d.resolveReviewEffort("", devlane.RepoConfig{}, h)
	if h != "copilot" || m != "ws-model" || src != store.SourceWorkspace || effort != "high" || esrc != store.SourceWorkspace {
		t.Fatalf("workspace reviewer %s %s [%s] %s [%s]", h, m, src, effort, esrc)
	}
	rc := devlane.RepoConfig{ReviewHarness: "claude-code", ReviewModel: "repo-model", ReviewReasoningEffort: "max"}
	h, m, src = d.resolveReview("", "", rc, "copilot")
	effort, esrc = d.resolveReviewEffort("", rc, h)
	if h != "claude-code" || m != "repo-model" || src != store.SourceRepo || effort != "max" || esrc != store.SourceRepo {
		t.Fatalf("repo reviewer %s %s [%s] %s [%s]", h, m, src, effort, esrc)
	}
	d.WS = store.WorkspaceDefaults{}
	h, m, src = d.resolveReview("", "", devlane.RepoConfig{}, "copilot")
	if h != "claude-code" || m != "env-model" || src != store.SourceEnv {
		t.Fatalf("env reviewer %s %s [%s]", h, m, src)
	}
}

// A workspace's max_live caps its live lanes under the global cap: with work
// capped at 2, a third work lane waits while an oss lane launches, and says
// why. It launches once the cap is lifted.
func TestWorkspaceMaxLive(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, func(c *Config) { c.MaxLive = 4 })
	work := e.addWorkspace("work")
	e.addWorkspace("oss")
	e.setWorkspace(work, func(w *store.Workspace) { w.MaxLive = 2 })
	e.homeRepo(work)
	ids := []string{e.submit("work 1"), e.submit("work 2"), e.submit("work 3")}
	oss, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "oss", Repo: e.repo, Workspace: "oss"})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.launches(3)
	e.want(oss, "running")
	// Lanes queued in the same second go in id order, so any one may wait.
	var waiting []string
	for _, id := range ids {
		if e.lane(id).State == "queued" {
			waiting = append(waiting, id)
		}
	}
	if len(waiting) != 1 {
		t.Fatalf("work lanes waiting %v, want one", waiting)
	}
	if h, _, _ := ReadLaunchHold(e.sv.S.DB); h.LaneText(waiting[0]) != "workspace work's cap reached (2/2 live)" {
		t.Fatalf("third work lane waits on %q", h.LaneText(waiting[0]))
	}
	// Under the global cap the pass doesn't reach the workspace's, so the
	// lane shows the global one.
	e.sv.cfg.MaxLive = 3
	e.tick()
	if h, _, _ := ReadLaunchHold(e.sv.S.DB); h.LaneText(waiting[0]) != "cap reached (3/3 live)" {
		t.Fatalf("at the global cap the lane waits on %q", h.LaneText(waiting[0]))
	}
	e.sv.cfg.MaxLive = 4

	e.setWorkspace(work, func(w *store.Workspace) { w.MaxLive = 0 })
	e.tick()
	e.launches(4)
	e.want(waiting[0], "running")
}

// A worktree still being made holds a slot in its lane's workspace on later
// passes too, so a second lane of a workspace capped at 1 waits behind it.
func TestWorkspaceMaxLivePrep(t *testing.T) {
	e := newEnv(t, hooked, func(c *Config) { c.MaxLive, c.PrepWait = 3, 10*time.Millisecond })
	work := e.addWorkspace("work")
	e.setWorkspace(work, func(w *store.Workspace) { w.MaxLive = 1 })
	e.homeRepo(work)
	release := e.release()
	e.sv.beforePrep = func(ctx context.Context, _ string) {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	ids := []string{e.submitQueued("a"), e.submitQueued("b")}
	// The first pass counts the prep it starts. The second counts it only
	// from the preps still running.
	for range 2 {
		if err := e.sv.Tick(); err != nil {
			t.Fatal(err)
		}
	}
	var waiting []string
	for _, id := range ids {
		if e.sv.preps[id] == nil {
			waiting = append(waiting, id)
		}
	}
	if len(waiting) != 1 {
		t.Fatalf("preps %v, want one of %v", e.sv.preps, ids)
	}
	if h, _, _ := ReadLaunchHold(e.sv.S.DB); h.LaneText(waiting[0]) != "workspace work's cap reached (1/1 live)" {
		t.Fatalf("second work lane waits on %q", h.LaneText(waiting[0]))
	}
	e.unblock(release)
	for _, j := range e.sv.preps {
		<-j.done
	}
}

// A kernel review of a lane in a workspace takes the workspace's review
// model, and records it as the workspace's.
func TestWorkspaceReviewLaneDefaults(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.ad.Capability.PickModel = true
	work := e.addWorkspace("work")
	e.setWorkspace(work, func(w *store.Workspace) { w.Defaults.ReviewModel = "work-review" })
	e.homeRepo(work)
	id := e.submitReviewed("add a greeting")
	e.tick()
	rv, _ := e.finish(id, e.launches(1), "a.txt")
	if rv.Model != "work-review" || rv.ModelSource != store.SourceWorkspace {
		t.Fatalf("review lane model %q [%s], want work-review [workspace]", rv.Model, rv.ModelSource)
	}
}

// Turning review on for a lane checks the reviewer its workspace names: a
// review harness the supervisor doesn't have is refused.
func TestWorkspaceReviewHarnessChecked(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	work := e.addWorkspace("work")
	e.setWorkspace(work, func(w *store.Workspace) { w.Defaults.ReviewHarness = "unconfigured" })
	e.homeRepo(work)
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo, Review: ReviewOff, NoChecks: true})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.launches(1)
	if res := e.send(CmdSetChecks, id, Command{Review: ReviewOn}); !strings.Contains(res,
		"review harness unconfigured is not configured") {
		t.Fatalf("review on with the workspace's missing harness: %s", res)
	}
}

// A lane in a workspace runs on the workspace's harness.
func TestWorkspaceHarness(t *testing.T) {
	e, sc := newScreenEnv(t, nil)
	work := e.addWorkspace("work")
	e.setWorkspace(work, func(w *store.Workspace) { w.Defaults.Harness = "screeny" })
	e.homeRepo(work)
	id := e.submit("task")
	e.tick()
	if l := e.lane(id); l.Harness != "screeny" || len(sc.Launches()) != 1 || len(e.ad.Launches()) != 0 {
		t.Fatalf("lane harness %q, screeny launches %d, stub launches %d", l.Harness, len(sc.Launches()),
			len(e.ad.Launches()))
	}
}

// A lane in a named workspace gets that workspace's notes in its brief, and
// none of another's. Its worker may save a workspace note, unreviewed, and
// relying on a note counts only for notes its brief showed. A lane in
// default can't save a workspace note.
func TestWorkspaceMemory(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	work, oss := e.addWorkspace("work"), e.addWorkspace("oss")
	m, err := memory.Add(e.sv.S.DB, e.clk.Now(), memory.Note{Scope: memory.Workspace, WorkspaceID: work, Text: "Use the work account."})
	if err != nil {
		t.Fatal(err)
	}
	o, err := memory.Add(e.sv.S.DB, e.clk.Now(), memory.Note{Scope: memory.Workspace, WorkspaceID: oss, Text: "Sign off commits."})
	if err != nil {
		t.Fatal(err)
	}
	dflt := e.submit("in default")
	e.tick()
	r := e.launches(1)
	if strings.Contains(r.Spec.Prompt, "## Memory") {
		t.Fatalf("default brief has memory:\n%s", r.Spec.Prompt)
	}
	if _, err := worker.Propose(e.sv.S, e.clk.Now(), r.Spec.Token,
		worker.Learning{Note: "x", Scope: memory.Workspace}); err == nil || !strings.Contains(err.Error(), "default workspace") {
		t.Fatalf("workspace note from default: %v", err)
	}
	e.commit(r, "d.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "did d.txt"})
	e.tick()
	e.want(dflt, "done")

	e.homeRepo(work)
	id := e.submit("in work")
	e.tick()
	r = e.launches(2)
	if p := r.Spec.Prompt; !strings.Contains(p, fmt.Sprintf("### About this workspace (work)\n\n- #%d Use the work account.", m.Note.ID)) ||
		strings.Contains(p, "Sign off") {
		t.Fatalf("work brief:\n%s", p)
	}
	if _, err := worker.Propose(e.sv.S, e.clk.Now(), r.Spec.Token,
		worker.Learning{Note: "Reviews need two approvals.", Scope: memory.Workspace}); err != nil {
		t.Fatal(err)
	}
	e.tick()
	ms, _ := store.ListMemory(e.sv.S.DB, store.MemoryFilter{LaneID: id})
	if len(ms) != 1 || ms[0].Scope != memory.Workspace || ms[0].WorkspaceID != work || ms[0].Status != memory.Unreviewed {
		t.Fatalf("notes %+v", ms)
	}
	e.clk.Add(86400)
	e.commit(r, "hello.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "added", MemoryUsed: []int64{m.Note.ID, o.Note.ID}})
	e.tick()
	e.want(id, "done")
	if got, _ := store.GetMemory(e.sv.S.DB, m.Note.ID); got.Reinforced != 1 {
		t.Fatalf("work note %+v", got)
	}
	if got, _ := store.GetMemory(e.sv.S.DB, o.Note.ID); got.Reinforced != 0 {
		t.Fatalf("oss note reinforced from work: %+v", got)
	}
}

// A read scoped to a workspace sees only its lanes' items and its own memory
// budget, a dead event follows its lane, and a laneless dead event shows in
// every scope. A wait scoped to work skips the oss question for good.
func TestAttentionWorkspace(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	work, oss := e.addWorkspace("work"), e.addWorkspace("oss")
	ids := map[int64]string{}
	for _, ws := range []string{"work", "oss"} {
		id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: ws + " task", Repo: e.repo, Workspace: ws})
		if err != nil {
			t.Fatal(err)
		}
		ids[map[string]int64{"work": work, "oss": oss}[ws]] = id
	}
	e.tick()
	e.launches(2)
	for _, r := range e.ad.Launches() {
		e.declare(r, worker.Declaration{Kind: worker.NeedsDecision, Question: "Which API for " + r.Spec.LaneID + "?"})
	}
	e.killEvent(ids[oss], 0, "oss-dead")
	e.killEvent("", 0, "laneless-dead")
	// oss's notes go over its budget, an item only oss's reads show.
	for i := 0; i < 5; i++ {
		if _, err := memory.Add(e.sv.S.DB, e.clk.Now(), memory.Note{Scope: memory.Workspace, WorkspaceID: oss,
			Text: strings.Repeat(string(rune('a'+i)), 900)}); err != nil {
			t.Fatal(err)
		}
	}
	e.tick()
	e.tick()

	got := func(ws int64) (keys []string, busy int) {
		items, busy, err := AttentionIn(e.sv.S, e.clk.Now(), DefaultBusyStale, ws)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			lane := "-"
			if it.Lane != nil {
				lane = it.Lane.ID
			}
			keys = append(keys, it.Kind+":"+lane)
		}
		// Lanes list in id order, and ids are random.
		sort.Strings(keys)
		return keys, busy
	}
	sorted := func(keys ...string) string {
		sort.Strings(keys)
		return strings.Join(keys, ",")
	}
	all, _ := got(AnyWorkspace)
	if strings.Join(all, ",") != sorted("question:"+ids[work], "question:"+ids[oss], "dead:-", "dead:"+ids[oss], AttnMemory+":-") {
		t.Fatalf("every workspace: %v", all)
	}
	if k, _ := got(work); strings.Join(k, ",") != sorted("question:"+ids[work], "dead:-") {
		t.Fatalf("work: %v", k)
	}
	if k, _ := got(oss); strings.Join(k, ",") != sorted("question:"+ids[oss], "dead:-", "dead:"+ids[oss], AttnMemory+":-") {
		t.Fatalf("oss: %v", k)
	}
	if k, _ := got(0); strings.Join(k, ",") != "dead:-" {
		t.Fatalf("default: %v", k)
	}

	items, next, err := NewAttention(e.sv.S, e.clk.Now(), DefaultBusyStale, 0, work)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.Lane != nil && it.Lane.ID != ids[work] {
			t.Fatalf("a work wait got %s of lane %s", it.Kind, it.Lane.ID)
		}
	}
	if more, _, _ := NewAttention(e.sv.S, e.clk.Now(), DefaultBusyStale, next, work); len(more) != 0 {
		t.Fatalf("a work wait came back with %s", kinds(more))
	}
}

// Turning review on for a muse lane is refused: its reviewer falls back to
// the muse harness, which can't review yet.
func TestMuseLaneReviewOnRefused(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, func(c *Config) {
		c.Harnesses = []adapter.Adapter{&screenStub{Adapter: &stub.Adapter{}, name: "muse"}}
	})
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo, Harness: "muse", Review: ReviewOff, NoChecks: true})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	if res := e.send(CmdSetChecks, id, Command{Review: ReviewOn}); !strings.Contains(res, "muse can't review yet") {
		t.Fatalf("review on for a muse lane: %s", res)
	}
}

// A muse lane submitted while its repo had review off, whose repo turns
// review on before it delivers, parks at review start with a question,
// rather than retrying its kernel.deliver until it goes dead. Verifying again
// is refused while the reviewer is still muse, and delivers once the lane's
// review is off.
func TestMuseLaneRepoReviewTurnedOn(t *testing.T) {
	parallelForgeTest(t)
	e, muse, id := museReviewParked(t)
	if res := e.send(CmdResume, id, Command{}); !strings.Contains(res, "answer the reviewer question") {
		t.Fatalf("resume: %s", res)
	}
	if res := e.send(CmdAnswer, id, Command{Answer: ReviewerAgain}); !strings.Contains(res, "still can't start") {
		t.Fatalf("verify again with a muse reviewer: %s", res)
	}
	e.send(CmdSetChecks, id, Command{Review: ReviewOff})
	if res := e.send(CmdAnswer, id, Command{Answer: ReviewerAgain}); !strings.Contains(res, "reviewer question answered") {
		t.Fatalf("verify again: %s", res)
	}
	e.tick()
	e.waitDeliveries()
	e.tick()
	if l := e.want(id, "done"); l.ReviewCycle.RefusedHead != "" || len(muse.Launches()) != 1 {
		t.Fatalf("lane %+v, %d launches", l, len(muse.Launches()))
	}
	if qs, _ := store.Decisions(e.sv.S.DB, id, true); len(qs) != 0 {
		t.Fatalf("open questions %+v", qs)
	}
}

// Answering fail to the reviewer question fails the lane.
func TestMuseLaneReviewerQuestionFail(t *testing.T) {
	parallelForgeTest(t)
	e, _, id := museReviewParked(t)
	e.send(CmdAnswer, id, Command{Answer: "fail"})
	if l := e.want(id, "failed"); l.ReviewCycle.RefusedHead != "" || !strings.Contains(l.OutcomeReason, "reviewer can't review") {
		t.Fatalf("lane %+v", l)
	}
}

// museReviewParked has a muse lane, submitted while its repo had review off,
// complete after the repo turned review on, and checks that it parked with
// the reviewer question.
func museReviewParked(t *testing.T) (*env, *screenStub, string) {
	t.Helper()
	muse := &screenStub{Adapter: &stub.Adapter{}, name: "muse"}
	e := newEnv(t, hooked, func(c *Config) { c.Harnesses = []adapter.Adapter{muse} })
	e.repoChecks(devlane.RepoConfig{})
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo, Harness: "muse"})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	r := muse.Launches()[0]
	e.repoChecks(devlane.RepoConfig{Review: true})
	e.commit(r, "a.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete})
	for range 8 {
		e.tick()
		e.waitDeliveries()
		e.clk.Add(3600)
	}
	if dead, _ := store.ListEvents(e.sv.S.DB, "dead", id, 10); len(dead) != 0 {
		t.Fatalf("dead events %+v", dead)
	}
	l := e.want(id, "parked/decision")
	head := git(t, r.Spec.Worktree, "rev-parse", "HEAD")
	if l.ReviewLane != "" || l.ReviewCycle.RefusedHead != head || !strings.Contains(l.OutcomeReason, "muse can't review yet") {
		t.Fatalf("lane %+v", l)
	}
	qs, err := store.Decisions(e.sv.S.DB, id, true)
	if err != nil || len(qs) != 1 || !strings.Contains(qs[0].Question, "muse can't review yet") ||
		!slices.Equal(qs[0].Options, []string{ReviewerAgain, "fail"}) {
		t.Fatalf("questions %+v, %v", qs, err)
	}
	return e, muse, id
}
