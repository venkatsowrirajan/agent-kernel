package captain

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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
	for _, name := range []string{"work", "oss"} {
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
			if _, _, err := store.RecordAttention(s.DB, fixtureNow, it.Key, laneID, it.Kind, ""); err != nil {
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
	work, workC := session("work-session", src, 1)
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
		sees(workC, tool, keep, []string{"lwork"}, []string{"loss", "ldefault"})
		sees(ossC, tool, keep, []string{"loss"}, []string{"lwork", "ldefault"})
		all := map[string]any{"workspace": "all"}
		for k, v := range keep {
			all[k] = v
		}
		sees(workC, tool, all, []string{"lwork", "loss", "ldefault"}, nil)
		sees(plainC, tool, keep, []string{"lwork", "loss", "ldefault"}, nil)
	}
	for _, c := range []*client{workC, ossC, plainC} {
		sees(c, "needs_attention", nil, []string{dead}, nil)
	}
	sees(workC, "list_lanes", nil, []string{`(2 lanes in other workspaces hidden; workspace="all" lists them)`}, nil)
	sees(workC, "needs_attention", nil, []string{"-workspace work -since"}, nil)
	sees(workC, "list_lanes", map[string]any{"workspace": "oss"}, []string{"loss"}, []string{"lwork"})
	if out, isErr := workC.call("list_lanes", map[string]any{"workspace": "nope"}); !isErr ||
		!strings.Contains(out, "workspace nope doesn't exist") {
		t.Fatalf("unknown workspace: %v %s", isErr, out)
	}

	// The first wait returns what is open in the session's workspace, and an
	// oss item never wakes the work wait.
	sees(workC, "wait_attention", map[string]any{"timeout_seconds": 1}, []string{"lwork", dead}, []string{"loss", "ldefault"})
	if err := store.InsertLane(s.DB, &store.Lane{ID: "loss2", Pack: lane.KindDev, Title: "more oss work",
		State: string(lane.Failed), Repo: "/r/oss", WorkspaceID: ids["oss"]}); err != nil {
		t.Fatal(err)
	}
	record()
	sees(workC, "wait_attention", map[string]any{"timeout_seconds": 1}, []string{"nothing new"}, []string{"loss"})
	sees(ossC, "wait_attention", map[string]any{"timeout_seconds": 1}, []string{"loss2"}, []string{"lwork"})

	b, err := work.Bearings("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(b.YourCall) != 1 || b.YourCall[0].Lane != "lwork" {
		t.Errorf("work bearings: %+v", b.YourCall)
	}

	// The work catch-up moves the work mark only.
	if _, err := work.CatchUp("", false, ""); err != nil {
		t.Fatal(err)
	}
	if seen, _ := store.GetSeen(s.DB, "ann"); seen.At != 0 {
		t.Fatalf("a work catch-up moved the user's mark to %d", seen.At)
	}
	if seen, _ := store.GetSeen(s.DB, seenUser("ann", scope{id: ids["work"]})); seen.At != fixtureNow {
		t.Fatalf("work mark at %d", seen.At)
	}
}

// A catch-up of one workspace leaves out every section's items for lanes in
// another: moves, queued work, answered questions, the judge's decisions,
// side findings and dashboard commands. One of every workspace lists them.
func TestCatchUpScoped(t *testing.T) {
	s, home, src, _, _ := bindKit(t)
	ago := func(secs int64) int64 { return fixtureNow - secs }
	for _, name := range []string{"work", "oss"} {
		w, err := store.WorkspaceByName(s.DB, name)
		if err != nil {
			t.Fatal(err)
		}
		done, queued := "l"+name+"done", "l"+name+"queued"
		for _, l := range []store.Lane{
			{ID: done, State: string(lane.Done), Delivery: "local", Branch: "ak/" + done},
			{ID: queued, State: string(lane.Queued)},
		} {
			l.Pack, l.Title, l.Repo, l.WorkspaceID = lane.KindDev, name+" work", "/r/"+name, w.ID
			if err := store.InsertLane(s.DB, &l); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.Audit(s.DB, store.AuditRow{At: ago(60), Actor: "kernel", LaneID: done, Action: "complete",
			Before: string(lane.Verifying), After: string(lane.Done)}); err != nil {
			t.Fatal(err)
		}
		if err := store.Audit(s.DB, store.AuditRow{At: ago(50), Actor: "judge", LaneID: done, Action: "judge_verdict",
			Detail: name + " verdict"}); err != nil {
			t.Fatal(err)
		}
		run := &store.Run{LaneID: done, Incarnation: 1, Token: name + "-run", Adapter: "claude", Phase: store.PhaseExited,
			StartedAt: ago(100)}
		if err := store.InsertRun(s.DB, run); err != nil {
			t.Fatal(err)
		}
		if err := store.InsertSideFinding(s.DB, &store.SideFinding{LaneID: done, RunID: run.ID, Text: name + " finding",
			CreatedAt: ago(40)}); err != nil {
			t.Fatal(err)
		}
		d := &store.Decision{LaneID: done, RunID: run.ID, Question: name + " question?", CreatedAt: ago(90)}
		if err := store.InsertDecision(s.DB, d); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`UPDATE decisions SET status = 'answered', answer = 'yes', answered_at = ? WHERE id = ?`,
			ago(30), d.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.InsertEvent(s.DB, ago(20), store.NewEvent{Source: supervisor.SourceDash,
			Type: "captain." + supervisor.CmdSteer, LaneID: done, DedupKey: "dash:" + name,
			Payload: supervisor.Command{Text: "go on"}}); err != nil {
			t.Fatal(err)
		}
	}
	clock := func() int64 { return fixtureNow }
	cs := &store.CaptainSession{Harness: "claude-code", SessionID: "work-session", Cwd: src, PID: 1, PIDStart: "x"}
	work := &Service{S: s, Home: home, Captain: cs, Alive: func(int, string) bool { return true }, Clock: clock, User: "ann"}
	if err := work.BindAtStart(Want{}); err != nil {
		t.Fatal(err)
	}
	sections := func(b *Brief) map[string][]BriefItem {
		return map[string][]BriefItem{"landed": b.Landed, "running": b.Running, "answered": b.Answered,
			"judged": b.Judged, "side findings": b.SideFindings, "dashboard": b.Dashboard}
	}
	lanesIn := func(items []BriefItem) (ws map[string]bool) {
		ws = map[string]bool{}
		for _, it := range items {
			ws[strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(it.Lane, "l"), "done"), "queued")] = true
		}
		return ws
	}
	for _, workspace := range []string{"", AllWorkspaces} {
		b, err := work.CatchUp("1h", true, workspace)
		if err != nil {
			t.Fatal(err)
		}
		for name, items := range sections(b) {
			got := lanesIn(items)
			if !got["work"] || got["oss"] == (workspace == "") {
				t.Errorf("workspace %q, %s: %+v", workspace, name, items)
			}
		}
	}
}

// The watch line a bound session gets from submit_task, adopt_pr and
// retry_lane carries -workspace, and its log pushes skip other workspaces'
// items. An unbound session's watch line has no -workspace.
func TestBoundWatchLines(t *testing.T) {
	s, home, src, _, elsewhere := bindKit(t)
	l, err := lock.Acquire(supervisor.LockPath(home), fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Release() })
	ids := map[string]int64{}
	for _, name := range []string{"work", "oss"} {
		w, err := store.WorkspaceByName(s.DB, name)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = w.ID
	}
	pending := func(svc *Service) {
		hook := func() (string, int64, error) {
			ev, _, err := store.InsertEvent(s.DB, fixtureNow, store.NewEvent{Source: "captain", Type: "captain.test",
				DedupKey: fmt.Sprintf("test:%d", time.Now().UnixNano())})
			return "lnew", ev, err
		}
		svc.submit = func(*store.Store, int64, string, supervisor.Command) (string, int64, error) { return hook() }
		svc.adopt = func(*store.Store, int64, supervisor.Command) (string, int64, error) { return hook() }
	}
	if err := store.InsertLane(s.DB, &store.Lane{ID: "lfail", Pack: lane.KindDev, Title: "t", State: string(lane.Failed),
		Repo: src, WorkspaceID: ids["work"]}); err != nil {
		t.Fatal(err)
	}
	cs := &store.CaptainSession{Harness: "claude-code", SessionID: "work-session", Cwd: src, PID: 1, PIDStart: "x"}
	bound := &Service{S: s, Home: home, Captain: cs, Alive: func(int, string) bool { return true }, Wait: 50 * time.Millisecond}
	if err := bound.BindAtStart(Want{}); err != nil {
		t.Fatal(err)
	}
	plain := &Service{S: s, Home: home, Wait: 50 * time.Millisecond}
	for _, svc := range []*Service{bound, plain} {
		pending(svc)
		want := svc == bound
		for tool, out := range map[string]string{
			"submit_task": must(svc.Submit(supervisor.Command{Repo: elsewhere, Task: "t"})),
			"adopt_pr":    must(svc.Adopt(elsewhere, 1, false)),
			"retry_lane":  must(svc.Command(supervisor.CmdRetry, "lfail", supervisor.Command{})),
		} {
			if strings.Contains(out, "-workspace work -since") != want || !strings.Contains(out, "attention -wait -captain") {
				t.Errorf("%s, bound %v:\n%s", tool, want, out)
			}
		}
		// A submit the supervisor has already handled prints the watch line
		// after the lane's own text.
		lid := "lmade" + fmt.Sprint(want)
		svc.submit = func(*store.Store, int64, string, supervisor.Command) (string, int64, error) {
			if err := store.InsertLane(s.DB, &store.Lane{ID: lid, Pack: lane.KindDev, Title: "t", State: string(lane.Queued),
				Repo: src, WorkspaceID: ids["work"]}); err != nil {
				return "", 0, err
			}
			ev, _, err := store.InsertEvent(s.DB, fixtureNow, store.NewEvent{Source: "captain", Type: "captain.test",
				DedupKey: "test:" + lid})
			if err != nil {
				return "", 0, err
			}
			_, err = s.DB.Exec(`UPDATE events SET status = 'done', result = 'made' WHERE id = ?`, ev)
			return lid, ev, err
		}
		out := must(svc.Submit(supervisor.Command{Repo: elsewhere, Task: "t"}))
		if !strings.Contains(out, "lane "+lid+": ") || strings.Contains(out, "created when the supervisor handles") ||
			strings.Contains(out, "-workspace work -since") != want || !strings.Contains(out, "attention -wait -captain") {
			t.Errorf("handled submit_task, bound %v:\n%s", want, out)
		}
	}

	srv, err := NewServer(bound, "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go pushLogs(ctx, srv, bound, 20*time.Millisecond)
	got := make(chan *mcp.LoggingMessageParams, 4)
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, &mcp.ClientOptions{
		LoggingMessageHandler: func(_ context.Context, r *mcp.LoggingMessageRequest) { got <- r.Params },
	}).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetLoggingLevel(ctx, &mcp.SetLoggingLevelParams{Level: "info"}); err != nil {
		t.Fatal(err)
	}
	// Let pushLogs read its starting cursor before anything is recorded.
	time.Sleep(200 * time.Millisecond)
	fail := func(id, workspace string) {
		t.Helper()
		if err := store.InsertLane(s.DB, &store.Lane{ID: id, Pack: lane.KindDev, Title: "t", State: string(lane.Failed),
			OutcomeReason: "broke", Repo: src, WorkspaceID: ids[workspace]}); err != nil {
			t.Fatal(err)
		}
		items, _, err := supervisor.Attention(s, fixtureNow, supervisor.DefaultBusyStale)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.Lane != nil && it.Lane.ID == id {
				if _, _, err := store.RecordAttention(s.DB, fixtureNow, it.Key, id, it.Kind, ""); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	fail("lossnew", "oss")
	fail("lworknew", "work")
	select {
	case m := <-got:
		b, _ := json.Marshal(m.Data)
		if !strings.Contains(string(b), `"lane":"lworknew"`) {
			t.Fatalf("first log message %s, want lane lworknew's", b)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no log message for the work lane")
	}
	select {
	case m := <-got:
		b, _ := json.Marshal(m.Data)
		t.Fatalf("another log message: %s", b)
	case <-time.After(300 * time.Millisecond):
	}
}

// Away and quiet are per workspace: set_mode from a bound session sets its
// own workspace, an action there needs a quote from its own mandate, and its
// return brief covers it alone. An unbound set_mode sets every workspace.
func TestModePerWorkspace(t *testing.T) {
	s, home, src, git, _ := bindKit(t)
	l, err := lock.Acquire(supervisor.LockPath(home), fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Release() })
	ids := map[string]int64{"default": 0}
	for _, name := range []string{"work", "oss"} {
		w, err := store.WorkspaceByName(s.DB, name)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = w.ID
	}
	modes := func(want string) {
		t.Helper()
		for name, id := range ids {
			if p, err := store.GetPresence(s.DB, id); err != nil || p.Mode != want {
				t.Errorf("%s: %+v %v, want %s", name, p, err, want)
			}
		}
	}
	now := int64(fixtureNow)
	alive := func(int, string) bool { return true }
	clock := func() int64 { return now }
	session := func(name, dir string, pid int) *client {
		cs := &store.CaptainSession{Harness: "claude-code", SessionID: name, Cwd: dir, PID: pid, PIDStart: "x"}
		svc := &Service{S: s, Home: home, Captain: cs, Alive: alive, Clock: clock, User: "ann"}
		if err := svc.BindAtStart(Want{}); err != nil {
			t.Fatal(err)
		}
		return connect(t, svc)
	}
	work, oss := session("work-session", src, 1), session("oss-session", git, 2)
	plain := connect(t, &Service{S: s, Home: home, Clock: clock, User: "ann"})
	workWords, ossWords := "Retry failed work lanes once.", "Merge green oss PRs."

	work.ok("set_mode", map[string]any{"mode": "away", "instructions": workWords}, "away mode is on", workWords)
	oss.ok("set_mode", map[string]any{}, "mode: present")
	plain.ok("set_mode", map[string]any{}, "mode: present", "other workspaces: work is away")
	oss.ok("set_mode", map[string]any{"mode": "away", "instructions": ossWords}, "away mode is on", ossWords)

	// An action in work needs a quote from work's mandate, and one in oss from
	// oss's.
	work.fails("record_away_action", map[string]any{"action": "merged", "mandate": ossWords}, "must quote")
	now += 10
	work.ok("record_away_action", map[string]any{"action": "retried lwork", "mandate": workWords}, "recorded")
	oss.ok("record_away_action", map[string]any{"action": "merged #9", "mandate": ossWords}, "recorded")
	plain.fails("record_away_action", map[string]any{"action": "merged", "mandate": workWords}, "away mode only")

	// work's return brief has work's mandate and action alone, and oss stays away.
	now += 10
	out := work.ok("set_mode", map[string]any{"mode": "present"}, "away mode is off", workWords, "retried lwork")
	if strings.Contains(out, ossWords) || strings.Contains(out, "merged #9") {
		t.Errorf("work's return brief shows oss's time away:\n%s", out)
	}
	if p, _ := store.GetPresence(s.DB, ids["oss"]); p.Mode != store.Away || p.Instructions != ossWords {
		t.Errorf("oss after work came back: %+v", p)
	}

	// An unbound set_mode sets every workspace, and leaving away from it
	// briefs on each one that was away.
	now += 10
	plain.ok("set_mode", map[string]any{"mode": "quiet"}, "quiet mode is on", "away mode is off", ossWords)
	modes(store.Quiet)
	plain.ok("set_mode", map[string]any{"mode": "away", "instructions": workWords}, "away mode is on")
	modes(store.Away)
	oss.ok("record_away_action", map[string]any{"action": "retried loss", "mandate": workWords}, "recorded")
	now += 10
	out = plain.ok("set_mode", map[string]any{"mode": "present"}, "away mode is off",
		"status recorded, workspace oss\n    mandate: \"Retry failed work lanes once.\"\n",
		"workspace default, oss, work:\n    \"Retry failed work lanes once.\"")
	if n := strings.Count(out, `    "`+workWords+`"`); n != 1 {
		t.Errorf("the unbound return brief gives the shared mandate %d times:\n%s", n, out)
	}
	modes(store.Present)

	// An unbound catch-up names the workspace of a mandate while default is
	// present.
	work.ok("set_mode", map[string]any{"mode": "away", "instructions": workWords}, "away mode is on")
	plain.ok("catch_up", map[string]any{"keep_mark": true}, "workspace work:\n    \""+workWords+"\"")
}

// wait_attention holds a silent worker by its own workspace's mode, and
// marks a question as waiting for the return brief only in an away
// workspace.
func TestWaitModePerWorkspace(t *testing.T) {
	s, home, _, _, _ := bindKit(t)
	ids := map[string]int64{}
	for _, name := range []string{"work", "oss"} {
		w, err := store.WorkspaceByName(s.DB, name)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = w.ID
		// A worker busy with no hook since long ago is silent.
		silent := "lsilent" + name
		if err := store.InsertLane(s.DB, &store.Lane{ID: silent, Pack: lane.KindDev, State: string(lane.Running),
			Repo: "/r/" + name, WorkspaceID: w.ID}); err != nil {
			t.Fatal(err)
		}
		r := &store.Run{LaneID: silent, Incarnation: 1, Token: "t" + name, Phase: store.PhaseLive, StartedAt: 1}
		if err := store.InsertRun(s.DB, r); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`UPDATE runs SET busy = 'busy', last_activity_at = 1 WHERE id = ?`, r.ID); err == nil {
			_, err = s.DB.Exec(`UPDATE lanes SET current_run_id = ? WHERE id = ?`, r.ID, silent)
		}
		if err != nil {
			t.Fatal(err)
		}
		asks := "lasks" + name
		if err := store.InsertLane(s.DB, &store.Lane{ID: asks, Pack: lane.KindDev, State: string(lane.Parked),
			ParkedReason: lane.ReasonDecision, Repo: "/r/" + name, WorkspaceID: w.ID}); err != nil {
			t.Fatal(err)
		}
		if err := store.InsertDecision(s.DB, &store.Decision{LaneID: asks, Question: name + " asks which?",
			Options: []string{"a", "b"}, CreatedAt: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetPresence(s.DB, store.Presence{Workspace: ids["work"], Mode: store.Away, Since: 1}); err != nil {
		t.Fatal(err)
	}
	all, _, err := supervisor.Attention(s, fixtureNow, supervisor.DefaultBusyStale)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range all {
		laneID := ""
		if it.Lane != nil {
			laneID = it.Lane.ID
		}
		if _, _, err := store.RecordAttention(s.DB, fixtureNow, it.Key, laneID, it.Kind, ""); err != nil {
			t.Fatal(err)
		}
	}
	svc := &Service{S: s, Home: home, Clock: func() int64 { return fixtureNow }, User: "ann"}
	items, _, err := svc.WaitNew(context.Background(), 0, 0, supervisor.AnyWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		got = append(got, it.Kind+" "+it.Lane.ID)
	}
	slices.Sort(got)
	if want := []string{"question lasksoss", "question laskswork", "silent lsilentoss"}; !slices.Equal(got, want) {
		t.Fatalf("WaitNew returned %q, want %q", got, want)
	}
	out, err := svc.FormatNew(items, time.Second, false, supervisor.AnyWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	// Each question's next step comes after its text.
	work, oss := out[strings.Index(out, "work asks"):], out[strings.Index(out, "oss asks"):]
	away := "waits for the return brief"
	if i := strings.Index(work, away); i < 0 || strings.Contains(work[:i], "oss asks") {
		t.Errorf("work's question isn't marked to wait while away:\n%s", out)
	}
	if i := strings.Index(oss, "\n  next:"); i < 0 || strings.Contains(strings.SplitN(oss[i+1:], "\n", 2)[0], awayRule) {
		t.Errorf("oss's question is marked to wait though oss is present:\n%s", out)
	}
}
