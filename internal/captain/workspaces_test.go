package captain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// Two workspaces add and list with their dirs and accounts, and dirs that
// are relative or overlap are refused at add and set.
func TestAddListWorkspaces(t *testing.T) {
	c, s, home, _, _ := repoKit(t)
	svc := &Service{S: s, Home: home}
	tmp := filepath.Dir(home)
	src, git := filepath.Join(tmp, "src"), filepath.Join(tmp, "git")
	c.ok("list_workspaces", nil, "workspace default\n  every repo not homed", "no named workspaces")
	c.ok("add_workspace", map[string]any{"name": "mai", "dirs": []string{src},
		"accounts": []string{"github.com=vsowrirajan_microsoft"}},
		"added workspace mai", "root: "+filepath.Join(home, "workspaces", "mai"), "dirs: "+src,
		"github accounts: github.com=vsowrirajan_microsoft", "run as its account for the origin's host", "Its defaults and max_live apply to its lanes")
	c.ok("add_workspace", map[string]any{"name": "oss", "dirs": []string{git},
		"accounts": []string{"github.com=venkatsowrirajan"}}, "added workspace oss")
	out := c.ok("list_workspaces", nil, "workspace mai", "dirs: "+src, "workspace oss", "dirs: "+git,
		"github.com=venkatsowrirajan")
	if strings.Contains(out, "no named") {
		t.Fatalf("list says none:\n%s", out)
	}
	for _, in := range []map[string]any{
		{"name": "x", "dirs": []string{filepath.Join(src, "deep")}},
		{"name": "x", "dirs": []string{tmp}},
		{"name": "x", "dirs": []string{"rel"}},
		{"name": "x", "accounts": []string{"vsowrirajan"}},
		{"name": "x", "accounts": []string{"github.com=bad login"}},
		{"name": "default"},
		{"name": "mai"},
	} {
		if out, isErr := c.call("add_workspace", in); !isErr {
			t.Errorf("%v added: %s", in, out)
		}
	}
	c.ok("list_workspaces", nil)
	if out, isErr := c.call("show_workspace", map[string]any{"name": "x"}); !isErr ||
		!strings.Contains(out, "workspace x doesn't exist") {
		t.Fatalf("%v %s", isErr, out)
	}
	if _, err := svc.SetWorkspace(WorkspaceChange{Name: "oss", Dirs: []string{src}}); err == nil ||
		!strings.Contains(err.Error(), "a dir of workspace mai") {
		t.Fatalf("set overlapping: %v", err)
	}
	maxLive, model := 2, "m"
	out, err := svc.SetWorkspace(WorkspaceChange{Name: "oss", Accounts: []string{"github.com=none", "ghe.io=octo"},
		MaxLive: &maxLive, Model: &model})
	if err != nil || !strings.Contains(out, "github accounts: ghe.io=octo\n") || !strings.Contains(out, "model: m") ||
		!strings.Contains(out, "max live lanes: 2") || !strings.Contains(out, "dirs: "+git) {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A checkout under a workspace's dirs is homed there, list_repos names the
// workspace, and an explicit workspace wins.
func TestRepoHomedByDirs(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	c.ok("add_repo", map[string]any{"path": repo}, "registered repo app.")
	if out := c.ok("list_repos", nil); strings.Contains(out, "workspace") {
		t.Fatalf("no workspace, yet:\n%s", out)
	}
	c.ok("add_workspace", map[string]any{"name": "mai", "dirs": []string{filepath.Dir(repo)}})
	c.ok("add_workspace", map[string]any{"name": "oss"})
	// Registering it again homes it by its path.
	c.ok("add_repo", map[string]any{"path": repo}, "updated repo app.", "  workspace: mai\n")
	c.ok("list_repos", nil, "app  "+repo+" (your checkout)\n  workspace: mai\n")
	c.ok("show_workspace", map[string]any{"name": "mai"}, "repos: app")
	c.ok("add_repo", map[string]any{"path": repo, "workspace": "oss"}, "workspace: oss")
	// It stays in the workspace it was put in.
	c.ok("add_repo", map[string]any{"path": repo}, "workspace: oss")
	if out, isErr := c.call("add_repo", map[string]any{"path": repo, "workspace": "nope"}); !isErr ||
		!strings.Contains(out, "workspace nope doesn't exist") {
		t.Fatalf("%v %s", isErr, out)
	}
	c.ok("add_repo", map[string]any{"path": repo, "workspace": "default"})
	if r, err := store.GetRepo(s.DB, "app"); err != nil || r.WorkspaceID != 0 {
		t.Fatalf("%+v %v", r, err)
	}
}

// An origin clone into a workspace goes under its first dir, one with no
// workspace under AK_HOME/repos, and an existing target is refused and left
// as it was.
func TestCloneIntoWorkspace(t *testing.T) {
	c, s, home, origin, _ := repoKit(t)
	src := filepath.Join(filepath.Dir(home), "src")
	c.ok("add_workspace", map[string]any{"name": "mai", "dirs": []string{src, filepath.Join(filepath.Dir(home), "w")}})

	c.ok("add_repo", map[string]any{"origin": origin, "workspace": "mai"}, "cloned and registered repo web.",
		"web  "+filepath.Join(src, "web")+" (a clone the kernel made)\n  workspace: mai\n")
	if _, err := os.Stat(filepath.Join(src, "web", ".git")); err != nil {
		t.Fatal(err)
	}
	r, err := store.GetRepo(s.DB, "web")
	if err != nil || !r.Managed || r.WorkspaceID == 0 {
		t.Fatalf("%+v %v", r, err)
	}
	c.ok("list_repos", nil, "web  "+filepath.Join(src, "web"))

	c.ok("add_repo", map[string]any{"origin": origin + "/", "name": "plain"}, "plain  "+ManagedDir(home, "plain"))

	// The user's own dir at the target survives a refused clone.
	mine := filepath.Join(src, "mine")
	os.MkdirAll(mine, 0o700)
	os.WriteFile(filepath.Join(mine, "keep"), []byte("x"), 0o600)
	if out, isErr := c.call("add_repo", map[string]any{"origin": origin + ".git", "name": "mine", "workspace": "mai"}); !isErr ||
		!strings.Contains(out, "not cloned: "+mine+" already exists") {
		t.Fatalf("%v %s", isErr, out)
	}
	if b, err := os.ReadFile(filepath.Join(mine, "keep")); err != nil || string(b) != "x" {
		t.Fatalf("existing dir touched: %q %v", b, err)
	}

	// A clone that fails leaves no dir it made behind.
	deep := filepath.Join(filepath.Dir(home), "deep", "er")
	c.ok("add_workspace", map[string]any{"name": "oss", "dirs": []string{deep}})
	if out, isErr := c.call("add_repo", map[string]any{"origin": filepath.Join(filepath.Dir(home), "missing.git"),
		"workspace": "oss"}); !isErr || !strings.Contains(out, "clone") {
		t.Fatalf("%v %s", isErr, out)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(home), "deep")); !os.IsNotExist(err) {
		t.Fatalf("failed clone left its dirs: %v", err)
	}
	if _, err := store.GetRepo(s.DB, "missing"); err == nil {
		t.Fatal("failed clone registered")
	}
}

// A clone whose registration fails is removed with the parent dirs it made,
// and what was in the workspace's dir before is left alone.
func TestCloneRegistrationFails(t *testing.T) {
	c, s, home, origin, _ := repoKit(t)
	tmp := filepath.Dir(home)
	src, made := filepath.Join(tmp, "src"), filepath.Join(tmp, "made")
	os.MkdirAll(src, 0o700)
	os.WriteFile(filepath.Join(src, "keep"), []byte("x"), 0o600)
	c.ok("add_workspace", map[string]any{"name": "mai", "dirs": []string{src}})
	c.ok("add_workspace", map[string]any{"name": "oss", "dirs": []string{filepath.Join(made, "deep")}})
	if _, err := s.DB.Exec(`CREATE TRIGGER no_repos BEFORE INSERT ON repos BEGIN SELECT RAISE(ABORT, 'no repos'); END`); err != nil {
		t.Fatal(err)
	}
	for _, ws := range []string{"mai", "oss"} {
		if out, isErr := c.call("add_repo", map[string]any{"origin": origin, "workspace": ws}); !isErr ||
			!strings.Contains(out, "no repos") {
			t.Fatalf("%s: %v %s", ws, isErr, out)
		}
	}
	if _, err := os.Lstat(made); !os.IsNotExist(err) {
		t.Fatalf("failed registration left the dirs it made: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(src, "web")); !os.IsNotExist(err) {
		t.Fatalf("failed registration left its clone: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(src, "keep")); err != nil || string(b) != "x" {
		t.Fatalf("existing contents touched: %q %v", b, err)
	}
}

// ak workspace adopt homes the repos under the workspace's dirs in it, with
// their open lanes and queued submits, and leaves closed lanes, worktrees and
// repos outside the dirs alone. A second run moves nothing new.
func TestAdoptWorkspace(t *testing.T) {
	c, s, home, _, repo := repoKit(t)
	svc := &Service{S: s, Home: home}
	c.ok("add_repo", map[string]any{"path": repo}, "registered repo app.")
	if _, err := svc.AdoptWorkspace("mai"); err == nil || !strings.Contains(err.Error(), "workspace mai doesn't exist") {
		t.Fatalf("unknown: %v", err)
	}
	c.ok("add_workspace", map[string]any{"name": "mai"})
	if _, err := svc.AdoptWorkspace("mai"); err == nil || !strings.Contains(err.Error(), "has no dirs") {
		t.Fatalf("no dirs: %v", err)
	}
	for _, l := range []struct{ id, state string }{{"run", "running"}, {"shut", "closed"}} {
		if err := store.InsertLane(s.DB, &store.Lane{ID: l.id, Pack: "dev", Title: "t", Task: "do", Repo: repo,
			BaseBranch: "main", Branch: "ak/" + l.id, Worktree: filepath.Join(home, "worktrees", l.id),
			WorktreeState: "present", State: l.state}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := store.InsertEvent(s.DB, 1, store.NewEvent{Source: "captain", Type: "captain.submit",
		LaneID: "q", DedupKey: "submit:q", Payload: map[string]string{"repo": repo, "task": "x"}}); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(home), "other")
	os.MkdirAll(other, 0o700)
	if _, err := svc.SetWorkspace(WorkspaceChange{Name: "mai", Dirs: []string{other}}); err != nil {
		t.Fatal(err)
	}
	if out, err := svc.AdoptWorkspace("mai"); err != nil || !strings.Contains(out, "no registered repo is under") {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := svc.SetWorkspace(WorkspaceChange{Name: "mai", Dirs: []string{filepath.Dir(repo)}}); err != nil {
		t.Fatal(err)
	}
	out, err := svc.AdoptWorkspace("mai")
	if err != nil || !strings.Contains(out, "workspace mai adopted repos app, with 1 open lanes and 1 queued submits") {
		t.Fatalf("%v %s", err, out)
	}
	w, _ := store.WorkspaceByName(s.DB, "mai")
	if r, _ := store.GetRepo(s.DB, "app"); r.WorkspaceID != w.ID {
		t.Fatalf("repo in %d", r.WorkspaceID)
	}
	for id, want := range map[string]int64{"run": w.ID, "shut": 0} {
		if l, _ := store.GetLane(s.DB, id); l.WorkspaceID != want || l.Worktree != filepath.Join(home, "worktrees", id) {
			t.Errorf("lane %+v, want workspace %d", l, want)
		}
	}
	var ws int64
	if err := s.DB.QueryRow(`SELECT json_extract(payload, '$.workspace_id') FROM events WHERE dedup_key = 'submit:q'`).
		Scan(&ws); err != nil || ws != w.ID {
		t.Fatalf("submit in %d: %v", ws, err)
	}
	if out, err := svc.AdoptWorkspace("mai"); err != nil || !strings.Contains(out, "with 0 open lanes and 0 queued") {
		t.Fatalf("again: %v %s", err, out)
	}
}

// submit_task's workspace reaches the submit, and the lane lands there.
func TestSubmitTaskWorkspace(t *testing.T) {
	home, repo, s := kernel(t)
	svc := &Service{S: s, Home: home, Wait: 10 * time.Second, Poll: 20 * time.Millisecond}
	var got supervisor.Command
	svc.submit = func(s *store.Store, now int64, gh string, cmd supervisor.Command) (string, int64, error) {
		got = cmd
		return supervisor.Submit(s, now, gh, cmd)
	}
	w := &store.Workspace{Name: "oss", CreatedAt: 1}
	if err := store.AddWorkspace(s.DB, home, w); err != nil {
		t.Fatal(err)
	}
	c := connect(t, svc)
	id := laneID(t, c.ok("submit_task", map[string]any{"repo": repo, "task": "HANG please", "workspace": "oss"},
		"in workspace oss"))
	if got.Workspace != "oss" {
		t.Fatalf("submit got workspace %q", got.Workspace)
	}
	if l, err := store.GetLane(s.DB, id); err != nil || l.WorkspaceID != w.ID {
		t.Fatalf("lane %+v: %v, want workspace %d", l, err, w.ID)
	}
}

// ak workspace adopt is refused while a supervisor from before workspaces
// leads, and changes nothing.
func TestAdoptWorkspaceOldLeader(t *testing.T) {
	c, s, home, _, repo := repoKit(t)
	svc := &Service{S: s, Home: home}
	c.ok("add_repo", map[string]any{"path": repo}, "registered repo app.")
	c.ok("add_workspace", map[string]any{"name": "mai", "dirs": []string{filepath.Dir(repo)}})
	if _, err := store.BumpEpoch(s.DB, store.Leader{PID: os.Getpid(), PIDStart: proc.StartTime(os.Getpid())}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE leader SET workspace_epoch = 0`); err != nil {
		t.Fatal(err)
	}
	_, err := svc.AdoptWorkspace("mai")
	if err == nil || !strings.Contains(err.Error(), "older ak, which ignores workspaces") ||
		!strings.Contains(err.Error(), "ask the user before restarting it with this ak") {
		t.Fatalf("adopt under an old leader: %v", err)
	}
	if r, _ := store.GetRepo(s.DB, "app"); r.WorkspaceID != 0 {
		t.Fatalf("repo homed in %d", r.WorkspaceID)
	}
	if _, err := s.DB.Exec(`UPDATE leader SET workspace_epoch = epoch`); err != nil {
		t.Fatal(err)
	}
	if out, err := svc.AdoptWorkspace("mai"); err != nil || !strings.Contains(out, "adopted repos app") {
		t.Fatalf("%v %s", err, out)
	}
}
