package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// dump reads cols of every row of table, in rowid order, as text.
func dump(t *testing.T, db *sql.DB, table string, cols []string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT ` + strings.Join(cols, ", ") + ` FROM ` + table + ` ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%q", vals))
	}
	return out
}

func columns(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

// A database from before workspaces gains them on open with every row as it
// was: its lanes, repos and notes in default, its runs in the legacy layout.
func TestOldDatabaseOpensUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ak.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := InsertRepo(s.DB, &Repo{Name: "r", Path: "/r", Account: "bob", Config: `{"review":true}`}); err != nil {
		t.Fatal(err)
	}
	l := &Lane{ID: "l1", Pack: "dev", Title: "t", Task: "do", Repo: "/r", BaseBranch: "main", Branch: "ak/l1",
		Worktree: "/home/worktrees/l1", WorktreeState: "present", State: "running", Delivery: "pr"}
	if err := InsertLane(s.DB, l); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO runs (lane_id, incarnation, token, adapter, started_at) VALUES ('l1', 1, 'tok', 'fake', 5);
		INSERT INTO memory (scope, repo, text, norm, tier, status, source, created_at, reinforced_at)
			VALUES ('repo', 'github.com/o/r', 'note', 'note', 'aging', 'active', 'worker', 1, 1);
		DROP TRIGGER leader_workspace; DROP TRIGGER leader_workspace_account; DROP TABLE workspaces; DROP TABLE artifacts`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"lanes.workspace_id", "repos.workspace_id", "memory.workspace_id", "memory.run_id",
		"memory.promoted_from", "runs.layout", "leader.workspace_epoch",
		"leader.workspace_account_epoch"} {
		table, column, _ := strings.Cut(c, ".")
		if _, err := s.DB.Exec(`ALTER TABLE ` + table + ` DROP COLUMN ` + column); err != nil {
			t.Fatal(err)
		}
	}
	// The leader an ak from before workspaces records.
	if _, err := s.DB.Exec(`INSERT INTO leader (id, epoch, pid, pid_start, boot_id, host, acquired_at, kinds_epoch,
		verify_epoch, judge_epoch, act_epoch, follow_epoch, account_epoch, skills_epoch, reviewer_epoch)
		VALUES (1, 1, 1, '', '', '', 0, 1, 1, 1, 1, 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	tables := []string{"lanes", "repos", "memory", "runs", "leader"}
	before := map[string][]string{}
	cols := map[string][]string{}
	for _, tb := range tables {
		cols[tb] = columns(t, s.DB, tb)
		before[tb] = dump(t, s.DB, tb, cols[tb])
	}
	s.Close()
	for i := range 2 { // a second open changes nothing either
		if s, err = Open(path); err != nil {
			t.Fatal(err)
		}
		for _, tb := range tables {
			if got := dump(t, s.DB, tb, cols[tb]); fmt.Sprint(got) != fmt.Sprint(before[tb]) {
				t.Errorf("%s:\n got %v\nwant %v", tb, got, before[tb])
			}
		}
		var nonzero int
		if err := s.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM lanes WHERE workspace_id != 0)
			+ (SELECT COUNT(*) FROM repos WHERE workspace_id != 0)
			+ (SELECT COUNT(*) FROM memory WHERE workspace_id != 0 OR run_id != 0 OR promoted_from != 0)
			+ (SELECT COUNT(*) FROM runs WHERE layout != '')`).Scan(&nonzero); err != nil || nonzero != 0 {
			t.Fatalf("%d rows not in default %v", nonzero, err)
		}
		ws, err := ListWorkspaces(s.DB)
		if err != nil || len(ws) != 1 || ws[0].ID != 0 || ws[0].Name != DefaultWorkspace || ws[0].Root != "" ||
			ws[0].Status != "active" || ws[0].Dir("/home") != "/home" {
			t.Fatalf("%+v %v", ws, err)
		}
		if i == 1 {
			if _, err := BumpEpoch(s.DB, Leader{PID: 2}); err != nil {
				t.Fatal(err)
			}
		}
		s.Close()
	}
}

func TestWorkspaceRoots(t *testing.T) {
	s := open(t)
	home := t.TempDir()
	add := func(name, root string) (*Workspace, error) {
		w := &Workspace{Name: name, Root: root, CreatedAt: 1}
		return w, AddWorkspace(s.DB, home, w)
	}
	w, err := add("billing", "")
	if err != nil || w.ID == 0 || w.Root != filepath.Join("workspaces", "billing") || w.Adopted ||
		w.Dir(home) != filepath.Join(home, "workspaces", "billing") {
		t.Fatalf("%+v %v", w, err)
	}
	if got, err := WorkspaceByName(s.DB, "billing"); err != nil || !reflect.DeepEqual(got, w) {
		t.Fatalf("%+v %v, want %+v", got, err, w)
	}
	out := t.TempDir()
	proj := filepath.Join(out, "proj")
	if w, err := add("proj", proj); err != nil || !w.Adopted || w.Root != filepath.Join(resolveDir(t, out), "proj") {
		t.Fatalf("%+v %v", w, err)
	}
	if err := os.MkdirAll(filepath.Join(home, "workspaces", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := add("empty", filepath.Join(home, "workspaces", "empty")); err != nil {
		t.Fatalf("explicit layout root, empty: %v", err)
	}

	repo, wtDir, full := t.TempDir(), t.TempDir(), t.TempDir()
	if err := InsertRepo(s.DB, &Repo{Name: "r", Path: repo}); err != nil {
		t.Fatal(err)
	}
	for id, st := range map[string]string{"open": "present", "gone": "removed"} {
		l := &Lane{ID: id, Pack: "dev", Title: "t", Task: "do", Repo: repo, BaseBranch: "main", Branch: "ak/" + id,
			Worktree: filepath.Join(wtDir, id, "wt"), WorktreeState: st, State: "running", Delivery: "pr"}
		if err := InsertLane(s.DB, l); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(full, "f"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE workspaces SET moving_to = ? WHERE name = 'proj'`, filepath.Join(out, "next")); err != nil {
		t.Fatal(err)
	}
	// billing's root isn't made yet, so links to it or into AK_HOME are broken.
	links := t.TempDir()
	toBilling, toHome := filepath.Join(links, "billing"), filepath.Join(links, "home")
	for link, target := range map[string]string{toBilling: filepath.Join(home, "workspaces", "billing"),
		toHome: filepath.Join(home, "worktrees", "x")} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	unborn := t.TempDir()
	for _, c := range []struct{ name, home, root, want string }{
		{"default", home, "", "bad workspace name"},
		{"all", home, "", "bad workspace name"},
		{"a/b", home, "", "bad workspace name"},
		{"billing", home, "", "already exists"},
		{"rel", home, "rel/x", "not an absolute path"},
		{"full", home, full, "not empty"},
		{"file", home, filepath.Join(full, "f"), "not a directory"},
		{"inhome", home, filepath.Join(home, "other"), "overlaps AK_HOME"},
		{"wrongname", home, filepath.Join(home, "workspaces", "billing2"), "overlaps AK_HOME"},
		{"hashome", filepath.Join(unborn, "home"), unborn, "overlaps AK_HOME"},
		{"inproj", home, filepath.Join(proj, "sub"), "root of workspace proj"},
		{"hasproj", home, out, "root of workspace proj"},
		{"intarget", home, filepath.Join(out, "next", "x"), "move target of workspace proj"},
		{"inrepo", home, filepath.Join(repo, "ws"), "repo r"},
		{"vialink", home, filepath.Join(link, "ws"), "repo r"},
		{"haswt", home, filepath.Join(wtDir, "open"), "worktree of lane open"},
		{"tobilling", home, toBilling, "broken symlink"},
		{"tohome", home, toHome, "broken symlink"},
		{"underlink", home, filepath.Join(toHome, "sub"), "broken symlink"},
	} {
		w := &Workspace{Name: c.name, Root: c.root, CreatedAt: 1}
		if err := AddWorkspace(s.DB, c.home, w); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s at %s: %v, want %q", c.name, c.root, err, c.want)
		}
	}
	if _, err := add("oldwt", filepath.Join(wtDir, "gone")); err != nil {
		t.Fatalf("a removed worktree's dir: %v", err)
	}
	// A move checks the target against every root but its own.
	p, _ := WorkspaceByName(s.DB, "proj")
	if _, _, err := CheckRoot(s.DB, home, p.ID, "proj", proj); err != nil {
		t.Fatalf("own root: %v", err)
	}
	if _, _, err := CheckRoot(s.DB, home, p.ID, "proj", filepath.Join(home, "workspaces", "billing", "x")); err == nil {
		t.Fatal("into billing's root")
	}
}

func resolveDir(t *testing.T, dir string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A removed workspace stays as a tombstone, and a new one with its name gets
// a new id, so it inherits none of the old one's lanes.
func TestReusedWorkspaceName(t *testing.T) {
	s := open(t)
	home := t.TempDir()
	old := &Workspace{Name: "billing", CreatedAt: 1}
	if err := AddWorkspace(s.DB, home, old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO workspaces (name, created_at) VALUES ('billing', 2)`); err == nil {
		t.Fatal("two live workspaces named billing")
	}
	l := &Lane{ID: "l1", Pack: "dev", Title: "t", Task: "do", Repo: "/r", BaseBranch: "main", Branch: "ak/l1",
		WorktreeState: "none", State: "closed", Delivery: "pr"}
	if err := InsertLane(s.DB, l); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE lanes SET workspace_id = ?1; UPDATE workspaces SET status = 'removed', removed_at = 3
		WHERE id = ?1`, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := WorkspaceByName(s.DB, "billing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed workspace found by name: %v", err)
	}
	w := &Workspace{Name: "billing", CreatedAt: 4}
	if err := AddWorkspace(s.DB, home, w); err != nil {
		t.Fatal(err)
	}
	if w.ID == old.ID {
		t.Fatalf("reused id %d", w.ID)
	}
	if got, err := WorkspaceByName(s.DB, "billing"); err != nil || got.ID != w.ID {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := GetWorkspace(s.DB, old.ID); err != nil || got.Status != "removed" || got.Root != old.Root {
		t.Fatalf("tombstone %+v %v", got, err)
	}
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM lanes WHERE workspace_id = ?`, w.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("new workspace has %d lanes %v", n, err)
	}
}

func TestRootWork(t *testing.T) {
	s := open(t)
	const root = "/ws/billing"
	for _, l := range []struct{ id, repo, wt, state string }{
		{"repo", root + "/repos/x", "", "running"},
		{"wt", "/elsewhere", root + "/worktrees/wt", "done"},
		{"closed", root + "/repos/x", root + "/worktrees/closed", "closed"},
		{"sibling", "/ws/billing2/repos/x", "/ws/billing2/worktrees/sibling", "running"},
	} {
		if err := InsertLane(s.DB, &Lane{ID: l.id, Pack: "dev", Title: "t", Task: "do", Repo: l.repo,
			BaseBranch: "main", Branch: "ak/" + l.id, Worktree: l.wt, WorktreeState: "none", State: l.state,
			Delivery: "pr"}); err != nil {
			t.Fatal(err)
		}
	}
	var want []int64
	for i, sub := range []struct {
		repo, status string
		found        bool
	}{{root, "pending", true}, {root + "/repos/x", "claimed", true}, {root + "/repos/y", "dead", true},
		{root + "/repos/z", "done", false}, {"/ws/billing2", "pending", false}} {
		id, _, err := InsertEvent(s.DB, 1, NewEvent{Source: "captain", Type: "captain.submit", DedupKey: fmt.Sprint(i),
			Payload: json.RawMessage(`{"task":"x","repo":"` + sub.repo + `"}`)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`UPDATE events SET status = ? WHERE id = ?`, sub.status, id); err != nil {
			t.Fatal(err)
		}
		if sub.found {
			want = append(want, id)
		}
	}
	lanes, submits, err := RootWork(s.DB, root+"/")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range lanes {
		ids = append(ids, l.ID)
	}
	if fmt.Sprint(ids) != "[repo wt]" || fmt.Sprint(submits) != fmt.Sprint(want) {
		t.Fatalf("lanes %v submits %v, want [repo wt] %v", ids, submits, want)
	}
}

// olderLeader is BumpEpoch from before workspaces: it claims every epoch
// but workspace_epoch. It may not lead while a named workspace has an open
// lane, a homed repo, or a queued or dead submit or adoption, and BumpEpoch,
// which claims workspace_epoch, always may.
func TestPreWorkspaceLeaderRefused(t *testing.T) {
	const olderLeader = `INSERT INTO leader (id, epoch, pid, pid_start, boot_id, host, acquired_at, kinds_epoch, verify_epoch,
		judge_epoch, act_epoch, follow_epoch, account_epoch, skills_epoch, reviewer_epoch)
		VALUES (1, 1, 9, 's', 'b', 'h', 1, 1, 1, 1, 1, 1, 1, 1, 1) ON CONFLICT(id) DO UPDATE SET epoch = epoch + 1, kinds_epoch = epoch + 1,
		verify_epoch = epoch + 1, judge_epoch = epoch + 1, act_epoch = epoch + 1, follow_epoch = epoch + 1,
		account_epoch = epoch + 1, skills_epoch = epoch + 1, reviewer_epoch = epoch + 1`
	s := open(t)
	check := func(what string, ok bool) {
		t.Helper()
		_, err := s.DB.Exec(olderLeader)
		if ok != (err == nil) || !ok && !strings.Contains(err.Error(), "named workspace") {
			t.Errorf("%s: %v", what, err)
		}
		if _, err := BumpEpoch(s.DB, Leader{PID: 1}); err != nil {
			t.Errorf("%s, this ak: %v", what, err)
		}
		if l, err := CurrentLeader(s.DB); err != nil || !l.Workspaces {
			t.Errorf("%s: leader %+v %v, want workspaces claimed", what, l, err)
		}
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	check("nothing named", true)
	l := &Lane{ID: "l1", Pack: "dev", Title: "t", Task: "do", Repo: "/r", BaseBranch: "main", Branch: "ak/l1",
		WorktreeState: "none", State: "running", Delivery: "pr"}
	if err := InsertLane(s.DB, l); err != nil {
		t.Fatal(err)
	}
	check("a default lane", true)
	exec(`UPDATE lanes SET workspace_id = 1`)
	for _, st := range []string{"queued", "running", "parked", "done", "following", "closed"} {
		exec(`UPDATE lanes SET state = ?`, st)
		check(st+" named lane", st == "closed")
	}
	// An older ak would stamp a homed repo's new lanes with default.
	exec(`INSERT INTO repos (name, path, created_at, workspace_id) VALUES ('r', '/r', 1, 1)`)
	check("a homed repo", false)
	exec(`UPDATE repos SET workspace_id = 0`)
	check("a repo without a home", true)
	for i, p := range []string{`{"task":"x"}`, `{"task":"x","workspace_id":0}`, `{"task":"x","workspace_id":2}`} {
		for _, typ := range []string{"captain.submit", "captain.adopt"} {
			key := fmt.Sprint(typ, i)
			if _, _, err := InsertEvent(s.DB, 1, NewEvent{Source: "captain", Type: typ, DedupKey: key,
				Payload: json.RawMessage(p)}); err != nil {
				t.Fatal(err)
			}
			for _, st := range []string{"pending", "claimed", "dead", "done"} {
				exec(`UPDATE events SET status = ? WHERE dedup_key = ?`, st, key)
				check(st+" "+typ+" "+p, i < 2 || st == "done")
			}
		}
	}
}

// MoveRepoWork moves a repo's open lanes and its queued and dead submits and
// adoptions into a workspace, by path prefix, and leaves closed lanes, other
// repos and handled events alone.
func TestMoveRepoWork(t *testing.T) {
	s := open(t)
	for _, l := range []struct{ id, repo, state string }{{"open", "/r", "running"}, {"follow", "/r", "following"},
		{"shut", "/r", "closed"}, {"other", "/rr", "running"}, {"moved", "/r", "queued"}} {
		if err := InsertLane(s.DB, &Lane{ID: l.id, Pack: "dev", Title: "t", Task: "do", Repo: l.repo, BaseBranch: "main",
			Branch: "ak/" + l.id, WorktreeState: "none", State: l.state, WorkspaceID: map[bool]int64{true: 3}[l.id == "moved"]}); err != nil {
			t.Fatal(err)
		}
	}
	for i, e := range []struct{ typ, repo, status string }{{"captain.submit", "/r/sub", "pending"},
		{"captain.adopt", "/r", "dead"}, {"captain.submit", "/r", "done"}, {"captain.submit", "/rr", "pending"},
		{"captain.answer", "/r", "pending"}} {
		if _, _, err := InsertEvent(s.DB, 1, NewEvent{Source: "captain", Type: e.typ, DedupKey: fmt.Sprint(i),
			Payload: map[string]string{"repo": e.repo}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`UPDATE events SET status = ? WHERE dedup_key = ?`, e.status, fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	lanes, submits, err := MoveRepoWork(s.DB, 3, "/r/")
	if err != nil || lanes != 2 || submits != 2 {
		t.Fatalf("moved %d lanes, %d submits, %v; want 2, 2", lanes, submits, err)
	}
	got := map[string]int64{}
	all, _ := ListLanes(s.DB, "")
	for _, l := range all {
		got[l.ID] = l.WorkspaceID
	}
	if want := map[string]int64{"open": 3, "follow": 3, "shut": 0, "other": 0, "moved": 3}; !reflect.DeepEqual(got, want) {
		t.Errorf("lane workspaces %v, want %v", got, want)
	}
	rows, err := s.DB.Query(`SELECT dedup_key, COALESCE(json_extract(payload, '$.workspace_id'), 0) FROM events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var evs []string
	for rows.Next() {
		var k string
		var ws int64
		rows.Scan(&k, &ws)
		evs = append(evs, fmt.Sprint(k, ":", ws))
	}
	if fmt.Sprint(evs) != "[0:3 1:3 2:0 3:0 4:0]" {
		t.Errorf("event workspaces %v", evs)
	}
}

// A workspace's dirs are stored resolved, and a dir that is relative or
// overlaps another workspace's, or another of its own, is refused at add and
// at set, leaving the rows as they were.
func TestWorkspaceDirs(t *testing.T) {
	s := open(t)
	home := t.TempDir()
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	src, git := filepath.Join(tmp, "src"), filepath.Join(tmp, "git")
	os.MkdirAll(src, 0o700)
	link := filepath.Join(tmp, "s")
	if err := os.Symlink(src, link); err != nil {
		t.Fatal(err)
	}
	work := &Workspace{Name: "work", CreatedAt: 1, Dirs: []string{link},
		Accounts: map[string]string{"github.com": "octocat_corp"},
		Defaults: WorkspaceDefaults{Model: "m"}, MaxLive: 3}
	if err := AddWorkspace(s.DB, home, work); err != nil {
		t.Fatal(err)
	}
	if got, err := GetWorkspace(s.DB, work.ID); err != nil || !reflect.DeepEqual(got.Dirs, []string{src}) ||
		got.Accounts["github.com"] != "octocat_corp" || got.Defaults.Model != "m" || got.MaxLive != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	for _, c := range []struct {
		dirs []string
		want string
	}{
		{[]string{"src"}, "not an absolute path"},
		{[]string{filepath.Join(src, "x")}, "overlaps " + src + ", a dir of workspace work"},
		{[]string{tmp}, "overlaps " + src},
		{[]string{git, filepath.Join(git, "y")}, "overlap: give only the outer one"},
	} {
		w := &Workspace{Name: "oss", CreatedAt: 2, Dirs: c.dirs}
		if err := AddWorkspace(s.DB, home, w); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("add %v: %v, want %q", c.dirs, err, c.want)
		}
	}
	if _, err := WorkspaceByName(s.DB, "oss"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("refused workspace added: %v", err)
	}
	oss := &Workspace{Name: "oss", CreatedAt: 2, Dirs: []string{git}}
	if err := AddWorkspace(s.DB, home, oss); err != nil {
		t.Fatal(err)
	}
	oss.Dirs = []string{filepath.Join(src, "deep")}
	if err := SetWorkspaceConfig(s.DB, oss); err == nil || !strings.Contains(err.Error(), "a dir of workspace work") {
		t.Fatalf("set overlapping: %v", err)
	}
	if got, _ := GetWorkspace(s.DB, oss.ID); !reflect.DeepEqual(got.Dirs, []string{git}) {
		t.Fatalf("refused set changed dirs: %v", got.Dirs)
	}
	// Its own dirs don't count against it.
	work.Dirs, work.MaxLive = []string{src, filepath.Join(tmp, "work")}, 0
	if err := SetWorkspaceConfig(s.DB, work); err != nil {
		t.Fatal(err)
	}

	for path, want := range map[string]string{filepath.Join(link, "app"): "work", filepath.Join(git, "a", "b"): "oss",
		git: "oss", tmp: "", filepath.Join(tmp, "gitx"): ""} {
		w, err := WorkspaceForDir(s.DB, path)
		switch {
		case want == "" && !errors.Is(err, ErrNotFound):
			t.Errorf("%s: %+v %v, want none", path, w, err)
		case want != "" && (err != nil || w.Name != want):
			t.Errorf("%s: %+v %v, want %s", path, w, err, want)
		}
	}
}

// An ak that claims workspace_epoch but not workspace_account_epoch runs a
// repo's GitHub calls as the repo's account or gh's active one. It may not
// lead while a repo with no account of its own, homed in a workspace that
// sets one, has an open lane or a queued submit or adoption.
func TestPreWorkspaceAccountLeaderRefused(t *testing.T) {
	const olderLeader = `INSERT INTO leader (id, epoch, pid, pid_start, boot_id, host, acquired_at, kinds_epoch, verify_epoch,
		judge_epoch, act_epoch, follow_epoch, account_epoch, skills_epoch, reviewer_epoch, workspace_epoch)
		VALUES (1, 1, 9, 's', 'b', 'h', 1, 1, 1, 1, 1, 1, 1, 1, 1, 1) ON CONFLICT(id) DO UPDATE SET epoch = epoch + 1,
		kinds_epoch = epoch + 1, verify_epoch = epoch + 1, judge_epoch = epoch + 1, act_epoch = epoch + 1,
		follow_epoch = epoch + 1, account_epoch = epoch + 1, skills_epoch = epoch + 1, reviewer_epoch = epoch + 1,
		workspace_epoch = epoch + 1`
	s := open(t)
	check := func(what string, ok bool) {
		t.Helper()
		_, err := s.DB.Exec(olderLeader)
		if ok != (err == nil) || !ok && !strings.Contains(err.Error(), "workspace sets a github account") {
			t.Errorf("%s: %v", what, err)
		}
		if _, err := BumpEpoch(s.DB, Leader{PID: 1}); err != nil {
			t.Errorf("%s, this ak: %v", what, err)
		}
		if l, err := CurrentLeader(s.DB); err != nil || !l.WorkspaceAccounts {
			t.Errorf("%s: leader %+v %v, want workspace accounts claimed", what, l, err)
		}
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	w := &Workspace{Name: "work"}
	if err := AddWorkspace(s.DB, t.TempDir(), w); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO repos (name, path, created_at, workspace_id) VALUES ('r', '/r', 1, ?)`, w.ID)
	l := &Lane{ID: "l1", Pack: "dev", Title: "t", Task: "do", Repo: "/r", BaseBranch: "main", Branch: "ak/l1",
		WorktreeState: "none", State: "running", Delivery: "pr", WorkspaceID: w.ID}
	if err := InsertLane(s.DB, l); err != nil {
		t.Fatal(err)
	}
	check("a workspace with no accounts", true)
	exec(`UPDATE workspaces SET accounts = '{"github.com":"mona"}' WHERE id = ?`, w.ID)
	check("a lane of a homed repo", false)
	exec(`UPDATE repos SET account = 'bob'`)
	check("a repo with its own account", true)
	exec(`UPDATE repos SET account = ''`)
	exec(`UPDATE lanes SET state = 'closed'`)
	check("a closed lane", true)
	for i, typ := range []string{"captain.submit", "captain.adopt"} {
		key := fmt.Sprint(typ, i)
		if _, _, err := InsertEvent(s.DB, 1, NewEvent{Source: "captain", Type: typ, DedupKey: key,
			Payload: json.RawMessage(`{"task":"x","repo":"/r"}`)}); err != nil {
			t.Fatal(err)
		}
		for _, st := range []string{"pending", "claimed", "dead", "done"} {
			exec(`UPDATE events SET status = ? WHERE dedup_key = ?`, st, key)
			check(st+" "+typ, st == "done")
		}
	}
	exec(`UPDATE events SET status = 'pending'`)
	exec(`UPDATE workspaces SET status = 'removed'`)
	check("a removed workspace", true)
}

// A workspace's attention budget caps round-trip at add and set, 0 clears
// them, and a negative cap is refused with the row left as it was.
func TestWorkspaceBudgetCaps(t *testing.T) {
	s := open(t)
	w := &Workspace{Name: "work", CreatedAt: 1, MaxOpenPRs: 15, MaxWait: 86400}
	if err := AddWorkspace(s.DB, t.TempDir(), w); err != nil {
		t.Fatal(err)
	}
	if got, err := GetWorkspace(s.DB, w.ID); err != nil || got.MaxOpenPRs != 15 || got.MaxWait != 86400 {
		t.Fatalf("%+v %v", got, err)
	}
	if def, err := GetWorkspace(s.DB, 0); err != nil || def.MaxOpenPRs != 0 || def.MaxWait != 0 {
		t.Fatalf("default starts with caps: %+v %v", def, err)
	}
	for _, c := range []struct {
		prs  int
		wait int64
		want string
	}{{-1, 0, "max_open_prs -1"}, {0, -5, "max_wait -5s"}} {
		bad := *w
		bad.MaxOpenPRs, bad.MaxWait = c.prs, c.wait
		if err := SetWorkspaceConfig(s.DB, &bad); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("set %d %d: %v, want %q", c.prs, c.wait, err, c.want)
		}
	}
	w.MaxOpenPRs, w.MaxWait = 0, 0
	if err := SetWorkspaceConfig(s.DB, w); err != nil {
		t.Fatal(err)
	}
	if got, _ := GetWorkspace(s.DB, w.ID); got.MaxOpenPRs != 0 || got.MaxWait != 0 {
		t.Fatalf("0 didn't clear the caps: %+v", got)
	}
}
