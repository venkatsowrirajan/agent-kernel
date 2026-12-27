package captain

import (
	"fmt"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lock"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// Two bound sessions on one ak.db each see only their own workspace's lanes
// in list_lanes, needs_attention, wait_attention, catch_up and bearings, and
// both see a dead event with no lane. workspace "all" shows every lane, and
// an unbound session sees every lane as before. A catch-up of a workspace
// moves its own mark, not the user's.
func TestScopedReads(t *testing.T) {
	s, home, src, git, _ := bindKit(t)
	l, err := lock.Acquire(supervisor.LockPath(home), fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Release() })
	ids := map[string]int64{"default": 0}
	for _, name := range []string{"mai", "oss"} {
		w, err := store.WorkspaceByName(s.DB, name)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = w.ID
	}
	for name, id := range ids {
		if err := store.InsertLane(s.DB, &store.Lane{ID: "l" + name, Pack: lane.KindDev, Title: name + " work",
			State: string(lane.Failed), OutcomeReason: name + " broke", Repo: "/r/" + name, WorkspaceID: id}); err != nil {
			t.Fatal(err)
		}
	}
	ev, _, err := store.InsertEvent(s.DB, fixtureNow, store.NewEvent{Source: "kernel", Type: "kernel.ring", DedupKey: "x"})
	if err == nil {
		_, err = s.DB.Exec(`UPDATE events SET status = 'dead', last_error = 'boom', done_at = ? WHERE id = ?`, fixtureNow, ev)
	}
	if err != nil {
		t.Fatal(err)
	}
	// record records the open items, as the supervisor does each tick.
	record := func() {
		t.Helper()
		items, _, err := supervisor.Attention(s, fixtureNow, supervisor.DefaultBusyStale)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			laneID := ""
			if it.Lane != nil {
				laneID = it.Lane.ID
			}
			if _, _, err := store.RecordAttention(s.DB, fixtureNow, it.Key, laneID, it.Kind); err != nil {
				t.Fatal(err)
			}
		}
	}
	record()

	alive := func(int, string) bool { return true }
	clock := func() int64 { return fixtureNow }
	session := func(name, dir string, pid int) (*Service, *client) {
		cs := &store.CaptainSession{Harness: "claude-code", SessionID: name, Cwd: dir, PID: pid, PIDStart: "x"}
		svc := &Service{S: s, Home: home, Captain: cs, Alive: alive, Clock: clock, User: "ann"}
		if err := svc.BindAtStart(Want{}); err != nil {
			t.Fatal(err)
		}
		return svc, connect(t, svc)
	}
	mai, maiC := session("mai-session", src, 1)
	_, ossC := session("oss-session", git, 2)
	plain := &Service{S: s, Home: home, Clock: clock, User: "ann"}
	plainC := connect(t, plain)
	dead := fmt.Sprintf("event %d", ev)

	sees := func(c *client, tool string, args map[string]any, want, hidden []string) {
		t.Helper()
		out := c.ok(tool, args, want...)
		for _, h := range hidden {
			if strings.Contains(out, h) {
				t.Errorf("%s %v shows %s:\n%s", tool, args, h, out)
			}
		}
	}
	for _, tool := range []string{"list_lanes", "needs_attention", "catch_up"} {
		keep := map[string]any{"keep_mark": true}
		if tool != "catch_up" {
			keep = nil
		}
		sees(maiC, tool, keep, []string{"lmai"}, []string{"loss", "ldefault"})
		sees(ossC, tool, keep, []string{"loss"}, []string{"lmai", "ldefault"})
		all := map[string]any{"workspace": "all"}
		for k, v := range keep {
			all[k] = v
		}
		sees(maiC, tool, all, []string{"lmai", "loss", "ldefault"}, nil)
		sees(plainC, tool, keep, []string{"lmai", "loss", "ldefault"}, nil)
	}
	for _, c := range []*client{maiC, ossC, plainC} {
		sees(c, "needs_attention", nil, []string{dead}, nil)
	}
	sees(maiC, "list_lanes", nil, []string{`(2 lanes in other workspaces hidden; workspace="all" lists them)`}, nil)
	sees(maiC, "needs_attention", nil, []string{"-workspace mai -since"}, nil)
	sees(maiC, "list_lanes", map[string]any{"workspace": "oss"}, []string{"loss"}, []string{"lmai"})
	if out, isErr := maiC.call("list_lanes", map[string]any{"workspace": "nope"}); !isErr ||
		!strings.Contains(out, "workspace nope doesn't exist") {
		t.Fatalf("unknown workspace: %v %s", isErr, out)
	}

	// The first wait returns what is open in the session's workspace, and an
	// oss item never wakes the mai wait.
	sees(maiC, "wait_attention", map[string]any{"timeout_seconds": 1}, []string{"lmai", dead}, []string{"loss", "ldefault"})
	if err := store.InsertLane(s.DB, &store.Lane{ID: "loss2", Pack: lane.KindDev, Title: "more oss work",
		State: string(lane.Failed), Repo: "/r/oss", WorkspaceID: ids["oss"]}); err != nil {
		t.Fatal(err)
	}
	record()
	sees(maiC, "wait_attention", map[string]any{"timeout_seconds": 1}, []string{"nothing new"}, []string{"loss"})
	sees(ossC, "wait_attention", map[string]any{"timeout_seconds": 1}, []string{"loss2"}, []string{"lmai"})

	b, err := mai.Bearings("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(b.YourCall) != 1 || b.YourCall[0].Lane != "lmai" {
		t.Errorf("mai bearings: %+v", b.YourCall)
	}

	// The mai catch-up moves the mai mark only.
	if _, err := mai.CatchUp("", false, ""); err != nil {
		t.Fatal(err)
	}
	if seen, _ := store.GetSeen(s.DB, "ann"); seen.At != 0 {
		t.Fatalf("a mai catch-up moved the user's mark to %d", seen.At)
	}
	if seen, _ := store.GetSeen(s.DB, seenUser("ann", scope{id: ids["mai"]})); seen.At != fixtureNow {
		t.Fatalf("mai mark at %d", seen.At)
	}
}
