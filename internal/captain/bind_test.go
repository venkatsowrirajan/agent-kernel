package captain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// bindKit is a store with workspaces work and oss, each with a checkout dir,
// and a dir under neither.
func bindKit(t *testing.T) (s *store.Store, home, src, git, elsewhere string) {
	t.Helper()
	tmp := t.TempDir()
	home, src, git, elsewhere = filepath.Join(tmp, "home"), filepath.Join(tmp, "src"), filepath.Join(tmp, "git"),
		filepath.Join(tmp, "elsewhere")
	for _, d := range []string{home, src, git, elsewhere} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(filepath.Join(home, "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	svc := &Service{S: s, Home: home}
	for name, dir := range map[string]string{"work": src, "oss": git} {
		if _, err := svc.AddWorkspace(WorkspaceChange{Name: name, Dirs: []string{dir}}); err != nil {
			t.Fatal(err)
		}
	}
	return s, home, src, git, elsewhere
}

func boundTo(t *testing.T, s *store.Store, cs store.CaptainSession) string {
	t.Helper()
	row, err := store.GetCaptainSession(s.DB, cs)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || row.WorkspaceID == 0 {
		return ""
	}
	w, err := store.GetWorkspace(s.DB, row.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	return w.Name
}

// A session binds by AK_WORKSPACE, then by its directory, and outside every
// workspace's dirs it is unbound and writes nothing.
func TestBindAtStart(t *testing.T) {
	s, home, src, git, elsewhere := bindKit(t)
	unbound := connect(t, &Service{S: s, Home: home}).cs.InitializeResult().Instructions
	for i, tc := range []struct {
		name, cwd, env, want, from string
	}{
		{"env", elsewhere, "work", "work", "from AK_WORKSPACE"},
		{"env over dir", git, "work", "work", "from AK_WORKSPACE"},
		{"dir", filepath.Join(git, "app"), "", "oss", "from its directory " + filepath.Join(git, "app")},
		{"outside", elsewhere, "", "", ""},
		{"explicit default", src, "default", "", ""},
	} {
		cs := &store.CaptainSession{Harness: "claude-code", SessionID: "s" + tc.name[:3] + string(rune('a'+i)),
			Cwd: tc.cwd, PID: 100 + i, PIDStart: "x"}
		// Each case's session is the only live one.
		svc := &Service{S: s, Home: home, Captain: cs, Alive: func(pid int, _ string) bool { return pid == cs.PID }}
		env := map[string]string{"AK_WORKSPACE": tc.env}
		if err := svc.BindAtStart(WantFrom("", func(k string) string { return env[k] })); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		c := connect(t, svc)
		out := c.ok("whoami", nil, "captain session: claude-code "+cs.SessionID+" in "+tc.cwd)
		ins := c.cs.InitializeResult().Instructions
		if got := boundTo(t, s, *cs); got != tc.want {
			t.Errorf("%s: captain_sessions says %q, want %q", tc.name, got, tc.want)
		}
		if tc.want == "" {
			if !strings.Contains(out, "isn't bound to a workspace") || ins != unbound {
				t.Errorf("%s: unbound session reads differently:\n%s\n%s", tc.name, out, ins)
			}
			continue
		}
		if !strings.Contains(out, "serves workspace "+tc.want+" ("+tc.from+")") ||
			!strings.Contains(ins, "this session serves workspace "+tc.want) {
			t.Errorf("%s: whoami or instructions don't name %s:\n%s\n%s", tc.name, tc.want, out, ins)
		}
	}
	// An unbound session records itself only on its first tool call, as before.
	cs := &store.CaptainSession{Harness: "copilot", SessionID: "quiet", Cwd: elsewhere, PID: 9, PIDStart: "x"}
	if err := (&Service{S: s, Home: home, Captain: cs}).BindAtStart(Want{}); err != nil {
		t.Fatal(err)
	}
	if row, _ := store.GetCaptainSession(s.DB, *cs); row != nil {
		t.Fatalf("unbound start wrote a row: %+v", row)
	}
	// A name that isn't a workspace leaves the session unbound, saying why.
	cs = &store.CaptainSession{Harness: "copilot", SessionID: "typo", Cwd: src, PID: 10, PIDStart: "x"}
	svc := &Service{S: s, Home: home, Captain: cs}
	if err := svc.BindAtStart(Want{"mia", "AK_WORKSPACE"}); err != nil {
		t.Fatal(err)
	}
	c := connect(t, svc)
	c.ok("whoami", nil, "isn't bound", "AK_WORKSPACE names workspace mia, which doesn't exist")
	if ins := c.cs.InitializeResult().Instructions; !strings.Contains(ins, "Workspace: this session isn't bound. AK_WORKSPACE names") {
		t.Fatalf("instructions:\n%s", ins)
	}
}

// A server that -workspace keeps unbound, by naming default or a workspace
// that doesn't exist, writes its row unbound at start. So the status line,
// which reads the row and has no -workspace of its own, doesn't fall back to
// the session's directory before the first tool call.
func TestBindAtStartWantUnbound(t *testing.T) {
	s, home, src, _, _ := bindKit(t)
	for i, name := range []string{"default", "nope"} {
		cs := &store.CaptainSession{Harness: "claude-code", SessionID: fmt.Sprint("want-", i), Cwd: src, PID: 1, PIDStart: "a"}
		if err := (&Service{S: s, Home: home, Captain: cs}).BindAtStart(Want{name, "ak mcp-captain -workspace"}); err != nil {
			t.Fatal(err)
		}
		if w, err := ServedWorkspace(s.DB, *cs, Want{}); err != nil || w != nil {
			t.Errorf("-workspace %s: the session serves %v, %v", name, w, err)
		}
	}
}

// One live session serves a workspace. A second is refused, naming the
// holder, until the holder's process is gone. The same harness session
// coming back rebinds, and bind_workspace switches.
func TestBindWorkspaceHeld(t *testing.T) {
	s, home, src, _, elsewhere := bindKit(t)
	live := map[int]bool{1: true, 2: true, 3: true}
	alive := func(pid int, _ string) bool { return live[pid] }
	now := int64(1000)
	clock := func() int64 { return now }
	first := &store.CaptainSession{Harness: "claude-code", SessionID: "first", Cwd: src, PID: 1, PIDStart: "a"}
	one := &Service{S: s, Home: home, Captain: first, Alive: alive, Clock: clock}
	if err := one.BindAtStart(Want{}); err != nil || boundTo(t, s, *first) != "work" {
		t.Fatalf("first: %v %q", err, boundTo(t, s, *first))
	}
	now = 1060
	second := &store.CaptainSession{Harness: "copilot", SessionID: "second", Cwd: elsewhere, PID: 2, PIDStart: "b"}
	two := &Service{S: s, Home: home, Captain: second, Alive: alive, Clock: clock}
	if err := two.BindAtStart(Want{"work", "AK_WORKSPACE"}); err != nil {
		t.Fatal(err)
	}
	// Its row says it's unbound before its first tool call, so its status
	// line doesn't show work.
	if w, err := ServedWorkspace(s.DB, *second, Want{"work", "AK_WORKSPACE"}); err != nil || w != nil {
		t.Fatalf("the refused session serves %v, %v", w, err)
	}
	c2 := connect(t, two)
	c2.ok("whoami", nil, "isn't bound", "AK_WORKSPACE asked for workspace work, but workspace work is bound to another "+
		"live captain session: claude-code session first, pid 1, in "+src+", last seen 1m ago",
		"end that session or restart it bound elsewhere", "bind_workspace")
	if out, isErr := c2.call("bind_workspace", map[string]any{"name": "work"}); !isErr ||
		!strings.Contains(out, "not bound: workspace work is bound to another live captain session: claude-code session first") {
		t.Fatalf("bind_workspace not refused: %s", out)
	}
	if boundTo(t, s, *first) != "work" || boundTo(t, s, *second) != "" {
		t.Fatal("a refused bind changed a binding")
	}
	// bind_workspace switches the second session to oss, and to default unbinds.
	c2.ok("bind_workspace", map[string]any{"name": "oss"}, "serves workspace oss (from bind_workspace)")
	if boundTo(t, s, *second) != "oss" {
		t.Fatal("bind_workspace not recorded")
	}
	c2.ok("bind_workspace", map[string]any{"name": "default"}, "isn't bound to a workspace")
	if out, isErr := c2.call("bind_workspace", map[string]any{"name": "nope"}); !isErr ||
		!strings.Contains(out, "workspace nope doesn't exist") {
		t.Fatalf("unknown workspace: %s", out)
	}
	// The first session's process dies: a third binds with no manual step.
	live[1] = false
	third := &store.CaptainSession{Harness: "copilot", SessionID: "third", Cwd: src, PID: 3, PIDStart: "c"}
	if err := (&Service{S: s, Home: home, Captain: third, Alive: alive, Clock: clock}).BindAtStart(Want{}); err != nil ||
		boundTo(t, s, *third) != "work" || boundTo(t, s, *first) != "" {
		t.Fatalf("third: %v, third %q, first %q", err, boundTo(t, s, *third), boundTo(t, s, *first))
	}
	// The third session resumes in a new process outside every dir, and
	// rebinds to work rather than being refused by its own row.
	live[3], live[4] = false, true
	resumed := &store.CaptainSession{Harness: "copilot", SessionID: "third", Cwd: elsewhere, PID: 4, PIDStart: "d"}
	r := &Service{S: s, Home: home, Captain: resumed, Alive: alive, Clock: clock}
	if err := r.BindAtStart(Want{}); err != nil || boundTo(t, s, *resumed) != "work" {
		t.Fatalf("resume: %v %q", err, boundTo(t, s, *resumed))
	}
	connect(t, r).ok("whoami", nil, "serves workspace work (from this session's earlier binding)")
}

// A submit, adoption or mine fix lane from a bound session falls back to
// its workspace.
func TestBoundSessionSubmits(t *testing.T) {
	s, home, src, _, elsewhere := bindKit(t)
	cs := &store.CaptainSession{Harness: "copilot", SessionID: "sub", Cwd: src, PID: 1, PIDStart: "a"}
	svc := &Service{S: s, Home: home, Captain: cs, Alive: func(int, string) bool { return true }}
	var got []int64
	stop := errors.New("captured")
	svc.submit = func(_ *store.Store, _ int64, _ string, cmd supervisor.Command) (string, int64, error) {
		got = append(got, cmd.SessionWorkspace)
		return "", 0, stop
	}
	svc.adopt = func(_ *store.Store, _ int64, cmd supervisor.Command) (string, int64, error) {
		got = append(got, cmd.SessionWorkspace)
		return "", 0, stop
	}
	submit := func() {
		t.Helper()
		if _, err := svc.Submit(supervisor.Command{Repo: src, Task: "t"}); !errors.Is(err, stop) {
			t.Fatalf("submit: %v", err)
		}
		if _, err := svc.Adopt(src, 1, false); !errors.Is(err, stop) {
			t.Fatalf("adopt: %v", err)
		}
	}
	submit()
	if err := svc.BindAtStart(Want{}); err != nil {
		t.Fatal(err)
	}
	work, err := store.WorkspaceByName(s.DB, "work")
	if err != nil {
		t.Fatal(err)
	}
	submit()
	if len(got) != 4 || got[0] != 0 || got[1] != 0 || got[2] != work.ID || got[3] != work.ID {
		t.Fatalf("session workspaces %v, want unbound then %d", got, work.ID)
	}
	// Mine queues its fix lane on a skills repo homed in no workspace, so the
	// lane goes in the session's.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	skills := filepath.Join(elsewhere, "skills")
	if err := os.MkdirAll(filepath.Join(skills, legacyWorkerSkills, "implement"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(skills, legacyWorkerSkills, "implement", "SKILL.md"), []byte("implement\n"), 0o644)
	os.WriteFile(filepath.Join(skills, "registry.json"), []byte(`{"skills": [{"name": "implement", "plugin": "factory-worker"}],
  "roles": {"dev": {"skills": ["implement"]}}}`), 0o644)
	git(t, skills, "init", "-q", "-b", "main")
	git(t, skills, "add", ".")
	git(t, skills, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "init")
	addLane(t, s, store.Lane{ID: "a1", FirstCheck: "fail", CreatedAt: time.Now().Unix() - 3600})
	if _, err := svc.Mine(MineOptions{Repo: skills}); err != nil {
		t.Fatal(err)
	}
	if subs := submits(t, s); len(subs) != 1 || subs[0].WorkspaceID != work.ID {
		t.Fatalf("mine submits %+v, want one in workspace %d", subs, work.ID)
	}
}

// A bound server keeps its row fresh with no tool calls, so its binding holds;
// an unbound one leaves its row alone.
func TestBindHeartbeat(t *testing.T) {
	s, home, src, _, elsewhere := bindKit(t)
	var now atomic.Int64
	now.Store(1000)
	for _, tc := range []struct {
		cwd  string
		want int64
	}{{src, 2000}, {elsewhere, 0}} {
		cs := &store.CaptainSession{Harness: "copilot", SessionID: "hb" + filepath.Base(tc.cwd), Cwd: tc.cwd, PID: 1, PIDStart: "a"}
		svc := &Service{S: s, Home: home, Captain: cs, Clock: func() int64 { return now.Load() }}
		if err := svc.BindAtStart(Want{}); err != nil {
			t.Fatal(err)
		}
		now.Store(2000)
		seenAt := func() int64 {
			row, err := store.GetCaptainSession(s.DB, *cs)
			if err != nil {
				t.Fatal(err)
			}
			if row == nil {
				return 0
			}
			return row.SeenAt
		}
		if tc.want != 0 {
			beat(t, svc, 10*time.Second, func() bool { return seenAt() == tc.want })
		} else {
			// Nothing to wait for: give the unbound one some ticks to not touch it.
			beat(t, svc, 50*time.Millisecond, func() bool { return false })
		}
		seen := seenAt()
		if seen != tc.want {
			t.Errorf("%s: seen_at %d, want %d", tc.cwd, seen, tc.want)
		}
		now.Store(1000)
	}
}

// beat runs svc's heartbeat every millisecond until done holds or limit
// passes, then stops it and waits for it to return, so no heartbeat writes to
// the store after the test reads it or while its temp dirs are removed.
func beat(t *testing.T, svc *Service, limit time.Duration, done func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		heartbeat(ctx, svc, time.Millisecond)
	}()
	for end := time.Now().Add(limit); !done() && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-stopped
}

// A session whose row went stale loses its workspace to the next session
// that asks. When it runs again it drops the binding, saying who holds it,
// rather than send lanes there too. When the new holder is gone by then, it
// binds again.
func TestBindLostWhileStale(t *testing.T) {
	s, home, src, git, _ := bindKit(t)
	live := map[int]bool{1: true, 2: true, 3: true, 4: true}
	alive := func(pid int, _ string) bool { return live[pid] }
	var now atomic.Int64
	now.Store(1000)
	clock := func() int64 { return now.Load() }
	start := func(id, cwd string, pid int) *Service {
		t.Helper()
		cs := &store.CaptainSession{Harness: "copilot", SessionID: id, Cwd: cwd, PID: pid, PIDStart: "x"}
		svc := &Service{S: s, Home: home, Captain: cs, Alive: alive, Clock: clock}
		if err := svc.BindAtStart(Want{}); err != nil {
			t.Fatal(err)
		}
		return svc
	}
	first, lapsed := start("first", src, 1), start("lapsed", git, 3)
	now.Store(1000 + store.CaptainStale + 1)
	second, taker := start("second", src, 2), start("taker", git, 4)
	if second.sessionWorkspace() == 0 || taker.sessionWorkspace() == 0 {
		t.Fatal("a stale binding held the workspace")
	}
	// The first session runs again: its next submit goes to no workspace.
	if id := first.sessionWorkspace(); id != 0 {
		t.Fatalf("first still sends lanes to workspace %d", id)
	}
	connect(t, first).ok("whoami", nil, "isn't bound", "this session served workspace work until its row went stale, "+
		"and now workspace work is bound to another live captain session: copilot session second, pid 2")
	if boundTo(t, s, *second.Captain) != "work" || boundTo(t, s, *first.Captain) != "" {
		t.Fatal("dropping the binding changed the holder's")
	}
	// The taker is gone by the time the lapsed session's heartbeat runs: the
	// lapsed session binds oss again.
	live[4] = false
	beat(t, lapsed, 10*time.Second, func() bool {
		b := lapsed.Bound()
		return b.Workspace != nil && b.Workspace.Name == "oss" && boundTo(t, s, *lapsed.Captain) == "oss"
	})
	if b := lapsed.Bound(); b.Workspace == nil || b.Workspace.Name != "oss" || boundTo(t, s, *lapsed.Captain) != "oss" {
		t.Fatalf("lapsed session not bound again: %+v, row %q", b, boundTo(t, s, *lapsed.Captain))
	}
}

// A resumed session that was bound, started again with AK_WORKSPACE=default,
// is unbound, and so is its row.
func TestBindResumeThenDefault(t *testing.T) {
	s, home, src, _, _ := bindKit(t)
	alive := func(int, string) bool { return true }
	cs := &store.CaptainSession{Harness: "claude-code", SessionID: "back", Cwd: src, PID: 1, PIDStart: "a"}
	if err := (&Service{S: s, Home: home, Captain: cs, Alive: alive}).BindAtStart(Want{}); err != nil ||
		boundTo(t, s, *cs) != "work" {
		t.Fatalf("first start: %v %q", err, boundTo(t, s, *cs))
	}
	resumed := &store.CaptainSession{Harness: "claude-code", SessionID: "back", Cwd: src, PID: 2, PIDStart: "b"}
	svc := &Service{S: s, Home: home, Captain: resumed, Alive: alive}
	if err := svc.BindAtStart(Want{"default", "AK_WORKSPACE"}); err != nil {
		t.Fatal(err)
	}
	if got := boundTo(t, s, *resumed); got != "" || svc.sessionWorkspace() != 0 {
		t.Fatalf("resumed with default: row %q, session workspace %d", got, svc.sessionWorkspace())
	}
	connect(t, svc).ok("whoami", nil, "isn't bound to a workspace")
}

// A resumed session refused the workspace it asks for runs unbound, and its
// row no longer holds the workspace it had before, even after a tool call.
func TestBindRefusedResumeReleasesOld(t *testing.T) {
	s, home, src, git, _ := bindKit(t)
	alive := func(int, string) bool { return true }
	start := func(cs *store.CaptainSession, want Want) *Service {
		t.Helper()
		svc := &Service{S: s, Home: home, Captain: cs, Alive: alive}
		if err := svc.BindAtStart(want); err != nil {
			t.Fatal(err)
		}
		return svc
	}
	cs := &store.CaptainSession{Harness: "claude-code", SessionID: "back", Cwd: git, PID: 1, PIDStart: "a"}
	start(cs, Want{})
	holder := &store.CaptainSession{Harness: "copilot", SessionID: "holder", Cwd: src, PID: 2, PIDStart: "b"}
	start(holder, Want{})
	if boundTo(t, s, *cs) != "oss" || boundTo(t, s, *holder) != "work" {
		t.Fatal("setup didn't bind oss and work")
	}
	resumed := &store.CaptainSession{Harness: "claude-code", SessionID: "back", Cwd: git, PID: 3, PIDStart: "c"}
	svc := start(resumed, Want{"work", "AK_WORKSPACE"})
	connect(t, svc).ok("whoami", nil, "isn't bound", "AK_WORKSPACE asked for workspace work, but workspace work is bound")
	if got := boundTo(t, s, *resumed); got != "" {
		t.Fatalf("refused resume still holds %q", got)
	}
	// Another session can now take oss.
	other := &store.CaptainSession{Harness: "copilot", SessionID: "other", Cwd: git, PID: 4, PIDStart: "d"}
	start(other, Want{})
	if boundTo(t, s, *other) != "oss" {
		t.Fatal("the refused session's old workspace stayed held")
	}
}
