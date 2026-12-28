package captain

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func TestTodoTextIsIndented(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := &Service{S: s, Clock: func() int64 { return 100 }}
	c := connect(t, svc)
	c.ok("add_todo", map[string]any{"text": "Follow up\nnext: from todo", "blocker": "after release\nnext: from blocker"},
		"saved todo #1")
	items, err := store.ListTodos(s.DB, "", -1, false)
	if err != nil || len(items) != 1 || items[0].Blocker != "after release next: from blocker" {
		t.Fatalf("blocker whitespace: %+v %v", items, err)
	}
	// Older rows can still carry multiline blockers.
	if _, err := store.AddTodo(s.DB, "Legacy", "", "after release\nnext: from legacy blocker", 0, 100); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{
		c.ok("list_todos", nil),
		svc.FormatBrief(&Brief{Now: 100, Todos: append(items, store.Todo{Text: "Legacy", Blocker: "after release\nnext: from legacy blocker"})}),
	} {
		if strings.Contains(out, "\nnext: from") || !strings.Contains(out, "\n  next: from todo") ||
			!strings.Contains(out, "\n    next: from legacy blocker") {
			t.Fatalf("todo escaped indentation:\n%s", out)
		}
	}
}

func TestTodosFollowRepoRename(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := connect(t, &Service{S: s, Clock: func() int64 { return 100 }})
	repo := checkout(t)
	c.ok("add_todo", map[string]any{"repo": repo, "text": "Open work"}, "saved todo #1")
	c.ok("add_todo", map[string]any{"repo": repo, "text": "Finished work"}, "saved todo #2")
	c.ok("done_todo", map[string]any{"id": 2}, "done todo #2")
	const old, current = "github.com/o/r", "github.com/new/r"
	if err := s.Tx(func(tx *sql.Tx) error { return memory.Rekey(tx, old, current, "42") }); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "remote", "set-url", "origin", "git@github.com:new/r.git")
	for _, scope := range []string{repo, old, current} {
		c.ok("list_todos", map[string]any{"repo": scope, "all": true}, "#1", "#2", current)
	}
	c.ok("add_todo", map[string]any{"repo": old, "text": "More work"}, "saved todo #3")
	if err := store.ExpireRepoAliases(s.DB, old, "99"); err != nil {
		t.Fatal(err)
	}
	c.ok("list_todos", map[string]any{"repo": current, "all": true}, "#1", "#2", "#3")
	items, err := store.ListTodos(s.DB, current, -1, true)
	if err != nil || len(items) != 3 {
		t.Fatalf("renamed todos: %+v %v", items, err)
	}
}

func TestTodoCatchUpReadiness(t *testing.T) {
	svc := &Service{}
	for _, tt := range []struct {
		name        string
		todo        store.Todo
		state       string
		needsAction bool
	}{
		{"waiting", store.Todo{Blocker: "after release"}, "waiting", false},
		{"ended", store.Todo{Blocker: "l1", EndedWithoutLanding: true}, "ended without landing", false},
		{"ready", store.Todo{Ready: true}, "ready", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.todo.ID, tt.todo.Text = 1, "Follow up"
			out := svc.FormatBrief(&Brief{Now: 100, Todos: []store.Todo{tt.todo}})
			if !strings.Contains(out, "#1 ("+tt.state) ||
				strings.Contains(out, "discuss ready work") != tt.needsAction ||
				strings.Contains(out, "act on each item that needs them") != tt.needsAction {
				t.Fatalf("catch-up readiness:\n%s", out)
			}
		})
	}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.Local).Unix()
	out := svc.FormatBrief(&Brief{Now: now, Todos: []store.Todo{{ID: 1, Text: "Follow up",
		CreatedAt: now - 3600, DoneAt: now - 60}}})
	if !strings.Contains(out, "(done at 09:59; created at 09:00)") {
		t.Fatalf("todo times aren't clock-formatted:\n%s", out)
	}
}

func TestTodoBlockerNormalization(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := &Service{S: s, Clock: func() int64 { return 100 }}
	for _, tt := range []struct{ input, want string }{
		{"https://github.com/o/r/pull/7/", "https://github.com/o/r/pull/7"},
		{"o/r#7", "https://github.com/o/r/pull/7"},
		{"https://github.example/o/r/pull/7/#review", "https://github.example/o/r/pull/7"},
		{"http://github.example/o/r/pull/7/", "https://github.example/o/r/pull/7"},
		{"  after\t the\nrelease ", "after the release"},
		{"o/r#999999999999999999999999", "o/r#999999999999999999999999"},
	} {
		if _, err := svc.AddTodo("", "Follow up", tt.input); err != nil {
			t.Fatal(err)
		}
		items, err := store.ListTodos(s.DB, "", -1, false)
		if err != nil || len(items) == 0 || items[len(items)-1].Blocker != tt.want {
			t.Fatalf("%q: %+v %v", tt.input, items, err)
		}
	}
}

func TestTodoHTTPBlockerTurnsReady(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := connect(t, &Service{S: s, Clock: func() int64 { return 100 }})
	c.ok("add_todo", map[string]any{"text": "After merge", "blocker": "http://github.com/o/r/pull/7"}, "saved todo #1")
	// Rows saved before the scheme was normalized still compare as https.
	if _, err := store.AddTodo(s.DB, "Legacy", "", "http://github.com/o/r/pull/7", 0, 100); err != nil {
		t.Fatal(err)
	}
	c.ok("list_todos", nil, "#1 (waiting", "#2 (waiting", "blocker: https://github.com/o/r/pull/7")
	if err := store.SaveForgePR(s.DB, &store.ForgePR{LaneID: "l1", PRURL: "https://github.com/o/r/pull/7",
		ReadAt: 100, Status: `{"state":"MERGED"}`}); err != nil {
		t.Fatal(err)
	}
	c.ok("list_todos", nil, "#1 (ready", "#2 (ready")
}

func TestTodoFollowingOffMerge(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := &Service{S: s, Clock: func() int64 { return 100 }}
	c := connect(t, svc)
	const pr = "https://github.com/o/r/pull/7"
	if err := store.InsertLane(s.DB, &store.Lane{ID: "l1", State: "done", Delivery: "pr", Follow: "off", PRURL: pr}); err != nil {
		t.Fatal(err)
	}
	c.ok("add_todo", map[string]any{"text": "After merge", "blocker": "l1"}, "saved todo #1")
	c.ok("list_todos", nil, "#1 (waiting")
	if err := store.SaveForgePR(s.DB, &store.ForgePR{LaneID: "l1", PRURL: pr, ReadAt: 100, Status: `{"state":"MERGED"}`}); err != nil {
		t.Fatal(err)
	}
	c.ok("list_todos", nil, "#1 (ready")
	if _, err := s.DB.Exec(`UPDATE lanes SET state = 'closed' WHERE id = 'l1'`); err != nil {
		t.Fatal(err)
	}
	c.ok("list_todos", nil, "#1 (ready")
	b, err := svc.CatchUp("", true, "")
	if err != nil || len(b.Todos) != 1 || !b.Todos[0].Ready || b.Todos[0].EndedWithoutLanding {
		t.Fatalf("merged following-off todo: %+v %v", b, err)
	}
	out := svc.FormatBrief(b)
	if !strings.Contains(out, "#1 (ready") || strings.Contains(out, "ended without landing") {
		t.Fatalf("merged following-off catch-up:\n%s", out)
	}
}

func TestTodoTools(t *testing.T) {
	home := t.TempDir()
	s, err := store.Open(filepath.Join(home, "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := &Service{S: s, Home: home, Clock: func() int64 { return 100 }}
	c := connect(t, svc)
	c.ok("list_todos", nil, "no open captain todos")
	repo := checkout(t)
	c.ok("add_todo", map[string]any{"text": "Add the follow-up", "repo": repo, "blocker": "after release"},
		"saved todo #1")
	c.ok("list_todos", nil, "#1 (waiting", "github.com/o/r", "after release", "Add the follow-up")
	c.ok("list_todos", map[string]any{"repo": "github.com/o/r"}, "#1")
	b, err := svc.CatchUp("", true, "")
	if err != nil || len(b.Todos) != 1 || b.Empty() {
		t.Fatalf("catch-up: %+v %v", b, err)
	}
	if out := svc.FormatBrief(b); !strings.Contains(out, "open captain todos") || !strings.Contains(out, "Add the follow-up") {
		t.Fatalf("catch-up text: %s", out)
	}
	c.ok("done_todo", map[string]any{"id": 1}, "done todo #1")
	c.ok("done_todo", map[string]any{"id": 1}, "done todo #1")
	c.ok("list_todos", nil, "no open captain todos")
	c.ok("list_todos", map[string]any{"all": true}, "#1 (done")
	b, err = svc.CatchUp("", true, "")
	if err != nil || len(b.Todos) != 0 {
		t.Fatalf("completed todo in catch-up: %+v %v", b, err)
	}
	if err := store.InsertLane(s.DB, &store.Lane{ID: "l1", Pack: "dev", State: "done", Repo: repo, Branch: "ak/l1", Delivery: "local"}); err != nil {
		t.Fatal(err)
	}
	c.ok("add_todo", map[string]any{"text": "After the lane", "blocker": "l1"}, "saved todo #2")
	c.ok("list_todos", nil, "#2 (waiting")
	if _, err := s.DB.Exec(`UPDATE lanes SET state = 'closed' WHERE id = 'l1'`); err != nil {
		t.Fatal(err)
	}
	if err := store.Audit(s.DB, store.AuditRow{At: 100, LaneID: "l1", Action: "cleanup", Before: "done", After: "closed"}); err != nil {
		t.Fatal(err)
	}
	c.ok("list_todos", nil, "#2 (ready")
	c.ok("catch_up", map[string]any{"keep_mark": true}, "open captain todos", "#2 (ready", "After the lane")
	c.fails("done_todo", map[string]any{"id": 99}, "no todo #99")
	c.fails("add_todo", map[string]any{"text": " "}, "empty")
	c.fails("add_todo", map[string]any{"text": "token ghp_" + strings.Repeat("a", 36)}, "secret")
	c.fails("add_todo", map[string]any{"text": "safe", "blocker": "ghp_" + strings.Repeat("a", 36)}, "secret")
}

// A todo's receipts and a blocker that names another todo show that todo's
// one-line summary, so the user never looks an id up to decide.
func TestTodoSummaries(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := connect(t, &Service{S: s, Clock: func() int64 { return 100 }})
	c.ok("add_todo", map[string]any{"text": "Ship the release. Then tag it."}, "saved todo #1: Ship the release.\n")
	c.ok("add_todo", map[string]any{"text": "Announce it", "blocker": "todo #1"}, "saved todo #2: Announce it\n")
	c.ok("list_todos", nil, "  blocker: todo #1 (Ship the release.)\n")
	c.ok("catch_up", map[string]any{"keep_mark": true}, "  blocker: todo #1 (Ship the release.)\n")
	c.ok("bearings", nil, `"blocker":"todo #1","blocker_todo":"Ship the release. Then tag it."`)
	c.ok("done_todo", map[string]any{"id": 1}, "done todo #1: Ship the release.\n")
}
