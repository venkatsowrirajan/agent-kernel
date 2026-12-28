package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestTodoLaneLanding(t *testing.T) {
	for _, tt := range []struct {
		name, state, delivery, followEnd, before, action string
		ready                                            bool
	}{
		{"merged", "closed", "pr", "merged", "done", "cleanup", true},
		{"merged cleanup refused", "done", "pr", "merged", "", "", true},
		{"PR closed without merge", "closed", "pr", "closed", "done", "cleanup", false},
		{"PR delivered then cleaned", "closed", "pr", "", "done", "cleanup", false},
		{"discarded", "closed", "local", "", "done", "discard", false},
		{"failed then cleaned", "closed", "local", "", "failed", "cleanup", false},
		{"cancelled then cleaned", "closed", "push", "", "cancelled", "cleanup", false},
		{"push", "closed", "push", "", "done", "cleanup", true},
		{"local", "closed", "local", "", "done", "cleanup", true},
		{"no-mistakes", "closed", "no-mistakes", "", "done", "cleanup", true},
		{"report", "closed", "none", "", "done", "cleanup", true},
		{"still open", "done", "local", "", "", "", false},
		{"closed without delivery proof", "closed", "local", "", "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := open(t)
			l := &Lane{ID: "l1", State: tt.state, Delivery: tt.delivery, FollowEnd: tt.followEnd}
			if err := InsertLane(s.DB, l); err != nil {
				t.Fatal(err)
			}
			if tt.action != "" {
				if err := Audit(s.DB, AuditRow{At: 20, Actor: "captain", LaneID: l.ID, Action: tt.action,
					Before: tt.before, After: "closed"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := AddTodo(s.DB, "Follow up", "", l.ID, 0, 10); err != nil {
				t.Fatal(err)
			}
			items, err := ListTodos(s.DB, "", -1, false)
			if err != nil || len(items) != 1 || items[0].Ready != tt.ready {
				t.Fatalf("want ready %v: %+v %v", tt.ready, items, err)
			}
			if want := tt.state == "closed" && !tt.ready; items[0].EndedWithoutLanding != want {
				t.Fatalf("want ended without landing %v: %+v", want, items[0])
			}
		})
	}
}

func TestTodoLaneStoredPRLanding(t *testing.T) {
	const pr = "https://github.com/o/r/pull/7"
	for _, state := range []string{"done", "closed"} {
		for _, tt := range []struct {
			name, url, status string
			readAt            int64
			ready             bool
		}{
			{"merged", pr, `{"state":"MERGED"}`, 20, true},
			{"open", pr, `{"state":"OPEN"}`, 20, false},
			{"closed without merge", pr, `{"state":"CLOSED"}`, 20, false},
			{"unread", pr, `{"state":"MERGED"}`, 0, false},
			{"invalid snapshot", pr, `invalid`, 20, false},
			{"different PR", "https://github.com/o/r/pull/8", `{"state":"MERGED"}`, 20, false},
		} {
			t.Run(state+"/"+tt.name, func(t *testing.T) {
				s := open(t)
				if err := InsertLane(s.DB, &Lane{ID: "l1", State: state, Delivery: "pr", Follow: "off", PRURL: pr}); err != nil {
					t.Fatal(err)
				}
				if err := SaveForgePR(s.DB, &ForgePR{LaneID: "l1", PRURL: tt.url, Status: tt.status, ReadAt: tt.readAt}); err != nil {
					t.Fatal(err)
				}
				if _, err := AddTodo(s.DB, "Follow up after merge", "", "l1", 0, 10); err != nil {
					t.Fatal(err)
				}
				items, err := ListTodos(s.DB, "", -1, false)
				if err != nil || len(items) != 1 || items[0].Ready != tt.ready {
					t.Fatalf("want ready %v: %+v %v", tt.ready, items, err)
				}
				if want := state == "closed" && !tt.ready; items[0].EndedWithoutLanding != want {
					t.Fatalf("want ended without landing %v: %+v", want, items[0])
				}
			})
		}
	}
}

func TestTodoBlockerPRRename(t *testing.T) {
	s := open(t)
	const old, current = "https://github.com/old/r/pull/7", "https://github.com/new/r/pull/7"
	if err := InsertLane(s.DB, &Lane{ID: "l1", State: "done", PRURL: old}); err != nil {
		t.Fatal(err)
	}
	if err := SaveForgePR(s.DB, &ForgePR{LaneID: "l1", PRURL: old, ReadAt: 20, Status: `{"state":"MERGED"}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := AddTodo(s.DB, "After the PR", "", old, 0, 10); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(func(tx *sql.Tx) error { return RenamePRURL(tx, 30, old, current, "42") }); err != nil {
		t.Fatal(err)
	}
	items, err := ListTodos(s.DB, "", -1, false)
	if err != nil || len(items) != 1 || !items[0].Ready {
		t.Fatalf("renamed PR blocker: %+v %v", items, err)
	}
	if items[0].Blocker != current {
		t.Fatalf("blocker not moved with rename: %+v", items[0])
	}
	// A legacy writer may have saved an alias rather than the canonical URL.
	if _, err := s.DB.Exec(`INSERT INTO captain_todos (text, blocker, created_at) VALUES ('Legacy', ?, 10)`, old); err != nil {
		t.Fatal(err)
	}
	items, err = ListTodos(s.DB, "", -1, false)
	if err != nil || len(items) != 2 || !items[1].Ready {
		t.Fatalf("legacy alias did not resolve: %+v %v", items, err)
	}
	if err := ExpireRepoAliases(s.DB, "github.com/old/r", "99"); err != nil {
		t.Fatal(err)
	}
	items, err = ListTodos(s.DB, "", -1, false)
	if err != nil || len(items) != 2 || !items[0].Ready || items[1].Ready {
		t.Fatalf("name reuse changed renamed todo's identity: %+v %v", items, err)
	}
}

func TestTodos(t *testing.T) {
	s := open(t)
	id, err := AddTodo(s.DB, "Follow up", "github.com/o/r", "", 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	items, err := ListTodos(s.DB, "", -1, false)
	if err != nil || len(items) != 1 {
		t.Fatalf("list: %+v %v", items, err)
	}
	if got := items[0]; got.ID != id || got.Text != "Follow up" || got.Repo != "github.com/o/r" ||
		got.CreatedAt != 10 || got.DoneAt != 0 || !got.Ready {
		t.Fatalf("todo: %+v", got)
	}
	if items, err := ListTodos(s.DB, "other", -1, false); err != nil || len(items) != 0 {
		t.Fatalf("repo filter: %+v %v", items, err)
	}
	if err := DoneTodo(s.DB, id, 20); err != nil {
		t.Fatal(err)
	}
	if err := DoneTodo(s.DB, id, 30); err != nil {
		t.Fatal(err)
	}
	if items, err := ListTodos(s.DB, "", -1, false); err != nil || len(items) != 0 {
		t.Fatalf("open: %+v %v", items, err)
	}
	items, err = ListTodos(s.DB, "", -1, true)
	if err != nil || len(items) != 1 || items[0].DoneAt != 20 {
		t.Fatalf("done: %+v %v", items, err)
	}
	if err := DoneTodo(s.DB, id+1, 30); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestTodoBlockers(t *testing.T) {
	s := open(t)
	l := &Lane{ID: "l1", Pack: "dev", State: "done", Repo: "/r", Branch: "ak/l1", Delivery: "local"}
	if err := InsertLane(s.DB, l); err != nil {
		t.Fatal(err)
	}
	pr := "https://github.com/o/r/pull/1"
	for _, blocker := range []string{"l1", pr, "after the release", "unknown-lane"} {
		if _, err := AddTodo(s.DB, "Follow up", "", blocker, 0, 10); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want ...bool) {
		t.Helper()
		items, err := ListTodos(s.DB, "", -1, false)
		if err != nil || len(items) != len(want) {
			t.Fatalf("list: %+v %v", items, err)
		}
		for i, ready := range want {
			if items[i].Ready != ready {
				t.Fatalf("todo %+v: want ready %v", items[i], ready)
			}
		}
	}
	check(false, false, false, false)
	if _, err := s.DB.Exec(`UPDATE lanes SET state = 'closed' WHERE id = 'l1'`); err != nil {
		t.Fatal(err)
	}
	if err := Audit(s.DB, AuditRow{At: 20, LaneID: l.ID, Action: "cleanup", Before: "done", After: "closed"}); err != nil {
		t.Fatal(err)
	}
	check(true, false, false, false)
	f := &ForgePR{LaneID: "l1", PRURL: pr, ReadAt: 20}
	for _, status := range []string{"", `{"state":"OPEN"}`, `{"state":"CLOSED"}`, "bad json"} {
		f.Status = status
		if err := SaveForgePR(s.DB, f); err != nil {
			t.Fatal(err)
		}
		check(true, false, false, false)
	}
	f.Status = `{"state":"MERGED"}`
	if err := SaveForgePR(s.DB, f); err != nil {
		t.Fatal(err)
	}
	check(true, true, false, false)
}

func TestTodosSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ak.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := AddTodo(s.DB, "After the release", "", "release", 0, 10)
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	items, err := ListTodos(s.DB, "", -1, false)
	if err != nil || len(items) != 1 || items[0].ID != id || items[0].Blocker != "release" || items[0].Ready {
		t.Fatalf("reopened: %+v %v", items, err)
	}
}

// Todos list in the workspace they were added in, and a negative workspace
// lists every one, named.
func TestTodoWorkspace(t *testing.T) {
	s := open(t)
	oss := &Workspace{Name: "oss"}
	if err := AddWorkspace(s.DB, t.TempDir(), oss); err != nil {
		t.Fatal(err)
	}
	for _, ws := range []int64{0, oss.ID} {
		if _, err := AddTodo(s.DB, "work", "", "", ws, 10); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		ws   int64
		want []string
	}{{0, []string{""}}, {oss.ID, []string{"oss"}}, {-1, []string{"", "oss"}}} {
		items, err := ListTodos(s.DB, "", tt.ws, false)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, it := range items {
			got = append(got, it.Workspace)
		}
		if strings.Join(got, ",") != strings.Join(tt.want, ",") {
			t.Errorf("workspace %d lists %q, want %q", tt.ws, got, tt.want)
		}
	}
	if ws, text, err := GetTodo(s.DB, 2); err != nil || ws != oss.ID || text != "work" {
		t.Fatalf("todo 2's workspace and text: %d %q %v", ws, text, err)
	}
	if _, _, err := GetTodo(s.DB, 9); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing todo: %v", err)
	}
}

// A blocker that names another todo carries that todo's text, whatever
// its spelling, and any other blocker carries none. A bare "#1" could be an
// issue or PR, so it is left alone.
func TestTodoBlockerTodo(t *testing.T) {
	s := open(t)
	if _, err := AddTodo(s.DB, "Ship the release. Then tag it.", "", "", 0, 10); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"todo #1", "Todo 1", "captain todo #1", "CAPTAIN TODO 1", "#1", "todo #99", "after todo #1", "l1"} {
		if _, err := AddTodo(s.DB, "blocked by "+b, "", b, 0, 10); err != nil {
			t.Fatal(err)
		}
	}
	items, err := ListTodos(s.DB, "", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"todo #1": "Ship the release. Then tag it.", "Todo 1": "Ship the release. Then tag it.",
		"captain todo #1": "Ship the release. Then tag it.", "CAPTAIN TODO 1": "Ship the release. Then tag it."}
	for _, it := range items[1:] {
		if it.BlockerTodo != want[it.Blocker] {
			t.Errorf("blocker %q carries %q, want %q", it.Blocker, it.BlockerTodo, want[it.Blocker])
		}
	}
}
