package supervisor

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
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
	mai, oss := e.addWorkspace("mai"), e.addWorkspace("oss")

	plain, plainEv, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "plain", Repo: e.repo})
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "from a bound session", Repo: e.repo,
		SessionWorkspace: oss})
	if err != nil {
		t.Fatal(err)
	}
	e.homeRepo(mai)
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
	for id, want := range map[string]int64{plain: 0, session: oss, homed: mai, named: oss, dflt: 0} {
		if got := e.lane(id).WorkspaceID; got != want {
			t.Errorf("lane %s in workspace %d, want %d", id, got, want)
		}
	}
	if res := e.eventResult(homedEv); !strings.HasPrefix(res, "queued lane "+homed+" in workspace mai") {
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
	e.homeRepo(e.addWorkspace("mai"))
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
	e.homeRepo(e.addWorkspace("mai"))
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
	mai := e.addWorkspace("mai")
	e.homeRepo(mai)
	if n, _, err := store.MoveRepoWork(e.sv.S.DB, mai, e.repo); err != nil || n != 1 {
		t.Fatalf("moved %d lanes: %v", n, err)
	}
	e.hook(r, adapter.HookBusy)
	e.commit(r, "hello.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "added hello.txt"})
	e.tick()
	done := e.want(id, "done")
	if done.WorkspaceID != mai || done.Worktree != l.Worktree || done.PRURL == "" ||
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
	mai := e.addWorkspace("mai")
	e.homeRepo(mai)
	if _, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "captain",
		Type: "captain." + CmdSubmit, LaneID: "old1", DedupKey: "submit:old1",
		Payload: map[string]string{"task": "from an older client", "repo": e.repo}}); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if got := e.lane("old1").WorkspaceID; got != mai {
		t.Fatalf("lane in workspace %d, want %d", got, mai)
	}
}

// A queued submit whose workspace was removed before the supervisor took it
// is rejected, and no lane is made.
func TestWorkspaceRemovedBeforeSubmitRuns(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	mai := e.addWorkspace("mai")
	e.homeRepo(mai)
	id, ev, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "homed", Repo: e.repo})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.sv.S.DB.Exec(`UPDATE workspaces SET status = 'removed' WHERE id = ?`, mai); err != nil {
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
	mai := e.addWorkspace("mai")
	e.homeRepo(mai)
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
	if l := e.want(id, "following"); l.WorkspaceID != mai {
		t.Fatalf("adopted lane in workspace %d, want %d", l.WorkspaceID, mai)
	}
	if res := e.eventResult(ev); !strings.Contains(res, "lane "+id+" in workspace mai follows") {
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
	if l := e.want("old2", "following"); l.WorkspaceID != mai {
		t.Fatalf("lane adopted without an id in workspace %d, want %d", l.WorkspaceID, mai)
	}
}

// A judge lane is in the workspace of the lane it judges.
func TestWorkspaceJudgeLane(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, judgeCaps, nil)
	mai := e.addWorkspace("mai")
	e.homeRepo(mai)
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
	if j := e.lane(id + "-j1"); j.WorkspaceID != mai {
		t.Fatalf("judge lane in workspace %d, want %d", j.WorkspaceID, mai)
	}
}

// The kernel's review of a followed PR is in the followed lane's workspace.
func TestWorkspacePRReviewLane(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	mai := e.addWorkspace("mai")
	e.homeRepo(mai)
	e.prReviewOn(true)
	l, _, _ := e.following(ff)
	reports := e.prReports(l)
	if len(reports) != 1 || l.WorkspaceID != mai || reports[0].WorkspaceID != mai {
		t.Fatalf("followed lane in %d, reviews %+v, want workspace %d", l.WorkspaceID, reports, mai)
	}
}
