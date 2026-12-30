package captain

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// crossKit is bindKit with a failed lane in work and one in oss, a session
// bound to work and an unbound one.
func crossKit(t *testing.T) (s *store.Store, work, plain *client) {
	t.Helper()
	s, home, src, _, _ := bindKit(t)
	for _, name := range []string{"work", "oss"} {
		w, err := store.WorkspaceByName(s.DB, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.InsertLane(s.DB, &store.Lane{ID: "l" + name, Pack: lane.KindDev, Title: name + " work",
			State: string(lane.Failed), Repo: "/r/" + name, WorkspaceID: w.ID}); err != nil {
			t.Fatal(err)
		}
	}
	clock := func() int64 { return fixtureNow }
	cs := &store.CaptainSession{Harness: "claude-code", SessionID: "work-session", Cwd: src, PID: 1, PIDStart: "x"}
	svc := &Service{S: s, Home: home, Captain: cs, Alive: func(int, string) bool { return true }, Clock: clock}
	if err := svc.BindAtStart(Want{}); err != nil {
		t.Fatal(err)
	}
	return s, connect(t, svc), connect(t, &Service{S: s, Home: home, Clock: clock})
}

// laneState is what a refused command must leave alone: the lane's row and
// the event table.
func laneState(t *testing.T, s *store.Store, id string) (*store.Lane, []store.Event) {
	t.Helper()
	l, err := store.GetLane(s.DB, id)
	if err != nil {
		t.Fatal(err)
	}
	evs, err := store.ListEvents(s.DB, "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	return l, evs
}

// A session bound to work refuses every lane command on an oss lane, saying
// where to make it instead, and changes nothing. The same command on its own
// lane, or from an unbound session, goes through.
func TestCrossWorkspaceWrites(t *testing.T) {
	s, work, plain := crossKit(t)
	ev, _, err := store.InsertEvent(s.DB, fixtureNow, store.NewEvent{Source: "kernel", Type: "kernel.ring", LaneID: "loss",
		DedupKey: "ring"})
	if err == nil {
		_, err = s.DB.Exec(`UPDATE events SET status = 'dead', last_error = 'boom' WHERE id = ?`, ev)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		tool, cli string
		args      map[string]any
	}{
		{"answer_question", "answer", map[string]any{"answer": "yes"}},
		{"steer_lane", "steer", map[string]any{"text": "go on"}},
		{"retry_lane", "retry", nil},
		{"resume_lane", "resume", nil},
		{"cancel_lane", "cancel", nil},
		{"discard_lane", "discard", nil},
		{"cleanup_lane", "cleanup", nil},
		{"pause_lane", "pause", nil},
		{"follow_lane", "follow", nil},
		{"set_lane_checks", "lane-checks", map[string]any{"skip_checks": true}},
		{"approve_pr_replies", "approve-replies", map[string]any{"reply_ids": []int{1}}},
		{"post_review", "post-review", nil},
	} {
		args := map[string]any{"lane": "loss"}
		for k, v := range tt.args {
			args[k] = v
		}
		l, evs := laneState(t, s, "loss")
		work.fails(tt.tool, args, "lane loss is in workspace oss and this session is bound to work: "+
			"ask in the oss captain session, or run `ak "+tt.cli+" loss` from a terminal")
		if l2, evs2 := laneState(t, s, "loss"); !reflect.DeepEqual(l, l2) || !reflect.DeepEqual(evs, evs2) {
			t.Fatalf("refused %s changed the lane or events", tt.tool)
		}
	}
	work.fails("redrive_event", map[string]any{"event": ev}, fmt.Sprintf("event %d's lane loss is in workspace oss", ev))

	// A default lane is another workspace too.
	if err := store.InsertLane(s.DB, &store.Lane{ID: "ldefault", Pack: lane.KindDev, State: string(lane.Failed)}); err != nil {
		t.Fatal(err)
	}
	work.fails("cancel_lane", map[string]any{"lane": "ldefault"}, "lane ldefault is in workspace default and this session is bound to work")

	work.ok("steer_lane", map[string]any{"lane": "lwork", "text": "go on"}, "queued as event")
	plain.ok("steer_lane", map[string]any{"lane": "loss", "text": "go on"}, "queued as event")
	plain.ok("redrive_event", map[string]any{"event": ev}, "queued as event")
}

// Todos added from a work session list only in work sessions and catch-ups,
// an unbound session lists every workspace's, and only work marks its own
// done.
func TestCrossWorkspaceTodo(t *testing.T) {
	s, work, plain := crossKit(t)
	work.ok("add_todo", map[string]any{"text": "work work"}, "saved todo #1")
	plain.ok("add_todo", map[string]any{"text": "default work"}, "saved todo #2")

	out := work.ok("list_todos", nil, "#1")
	if strings.Contains(out, "default work") {
		t.Fatalf("work lists another workspace's todo:\n%s", out)
	}
	work.ok("list_todos", map[string]any{"workspace": "all"}, "workspace work", "default work")
	plain.ok("list_todos", nil, "#1 ", "workspace work work work", "default work")
	if out := work.ok("catch_up", map[string]any{"keep_mark": true}, "work work"); strings.Contains(out, "default work") {
		t.Fatalf("work catch-up shows another workspace's todo:\n%s", out)
	}
	if out := plain.ok("catch_up", map[string]any{"keep_mark": true}, "default work"); !strings.Contains(out, "work work") {
		t.Fatalf("unbound catch-up misses the work todo:\n%s", out)
	}

	work.fails("done_todo", map[string]any{"id": 2}, "todo #2 is in workspace default and this session is bound to work: "+
		"ask in the default captain session, or run `ak todo done 2` from a terminal")
	if items, err := store.ListTodos(s.DB, "", -1, false); err != nil || len(items) != 2 {
		t.Fatalf("a refused done_todo changed the todos: %+v %v", items, err)
	}
	work.ok("done_todo", map[string]any{"id": 1}, "done todo #1")
}
