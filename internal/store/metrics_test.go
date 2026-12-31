package store

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

const (
	mT0  = int64(1_000_000) // the window's start
	mMin = int64(60)
	mDay = int64(86400)
	mNow = mT0 + 7*mDay
)

// metricsDB seeds lanes with known intervals in the week from mT0 to mNow:
//
//   - a: dev on claude-code, model m1. Opens its PR at 60m, takes one
//     follow-up round and merges at 300m. One flaky check, one plain failure.
//   - b: dev on copilot, parked a day before the window and still parked.
//   - c: report with no harness. Refused at launch, retried, a run lost,
//     still running since day 1.
//   - d: dev on claude-code, model m1. Opens its PR on day 2 and is still
//     followed, with no good forge read for 25h.
//   - e: done before the window, so it counts nowhere.
func metricsDB(t *testing.T) *Store {
	t.Helper()
	s := open(t)
	for _, l := range []Lane{
		{ID: "a", Pack: "dev", Harness: "claude-code", Model: "m1", State: "done", CreatedAt: mT0},
		{ID: "b", Pack: "dev", Harness: "copilot", State: "parked", CreatedAt: mT0 - 3*mDay},
		{ID: "c", Pack: "report", State: "running", CreatedAt: mT0 + mDay},
		{ID: "d", Pack: "dev", Harness: "claude-code", Model: "m1", ReasoningEffort: "high", State: "following", CreatedAt: mT0 + 2*mDay},
		{ID: "e", Pack: "dev", Harness: "claude-code", State: "done", CreatedAt: mT0 - 10*mDay},
	} {
		l.Title, l.Repo = "t "+l.ID, "/r"
		if err := InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
	}
	type step struct {
		lane          string
		at            int64
		action        string
		before, after string
	}
	a, c, d := mT0, mT0+mDay, mT0+2*mDay
	for _, x := range []step{
		{"a", a, "submit", "", "queued"}, {"a", a + 10*mMin, "launch", "queued", "running"},
		{"a", a + 20*mMin, "progress", "running", "running"}, // same state: one visit
		{"a", a + 40*mMin, "complete", "running", "verifying"}, {"a", a + 60*mMin, "follow", "verifying", "following"},
		{"a", a + 120*mMin, "follow_up", "following", "queued"}, {"a", a + 130*mMin, "launch", "queued", "running"},
		{"a", a + 150*mMin, "complete", "running", "verifying"}, {"a", a + 160*mMin, "follow", "verifying", "following"},
		{"a", a + 300*mMin, "pr_merged", "following", "done"},
		{"b", mT0 - 3*mDay, "submit", "", "queued"}, {"b", mT0 - 3*mDay + 10*mMin, "launch", "queued", "running"},
		{"b", mT0 - mDay, "needs_decision", "running", "parked"},
		{"c", c, "submit", "", "queued"}, {"c", c + 5*mMin, "launch_refused", "queued", "failed"},
		{"c", c + 65*mMin, "retry", "failed", "queued"}, {"c", c + 70*mMin, "launch", "queued", "running"},
		{"c", c + 80*mMin, "run_lost", "running", "queued"}, {"c", c + 85*mMin, "launch", "queued", "running"},
		{"d", d, "submit", "", "queued"}, {"d", d + mMin, "launch", "queued", "running"},
		{"d", d + 11*mMin, "complete", "running", "verifying"}, {"d", d + 21*mMin, "follow", "verifying", "following"},
		{"e", mT0 - 10*mDay, "submit", "", "queued"}, {"e", mT0 - 10*mDay + mMin, "launch", "queued", "running"},
		{"e", mT0 - 9*mDay, "report", "running", "done"},
	} {
		if err := Audit(s.DB, AuditRow{At: x.at, Actor: "kernel", LaneID: x.lane, Action: x.action, Before: x.before, After: x.after}); err != nil {
			t.Fatal(err)
		}
	}
	for i, r := range []struct {
		lane       string
		start, end int64
	}{
		{"a", a + 10*mMin, a + 40*mMin}, {"a", a + 130*mMin, a + 150*mMin},
		{"b", mT0 - 3*mDay + 10*mMin, mT0 - mDay},
		{"c", c + 70*mMin, c + 80*mMin}, {"c", c + 85*mMin, 0},
		{"d", d + mMin, d + 11*mMin}, {"d", d + 5*mMin, d + 30*mMin},
		{"e", 0, 0}, // a run with no start: left out and counted
	} {
		if _, err := s.DB.Exec(`INSERT INTO runs (lane_id, incarnation, token, adapter, started_at, ended_at)
			VALUES (?, ?, ?, 'fake', ?, ?)`, r.lane, i+1, r.lane+string(rune('0'+i)), r.start, r.end); err != nil {
			t.Fatal(err)
		}
	}
	checked := func(lane string, at int64, key string, result map[string]any, errText string) {
		p := map[string]any{"key": key, "result": result}
		if errText != "" {
			p["error"] = errText
		}
		if _, _, err := InsertEvent(s.DB, at, NewEvent{Source: "kernel", Type: "kernel.checked", LaneID: lane,
			DedupKey: lane + key + string(rune(at)), Payload: p}); err != nil {
			t.Fatal(err)
		}
	}
	fail := map[string]any{"passed": false, "command": "go test ./...", "exit": 1}
	pass := map[string]any{"passed": true}
	checked("a", a+41*mMin, "h1 k", fail, "")
	checked("a", a+45*mMin, "h1 k", pass, "") // the same head and commands: flaky
	checked("a", a+151*mMin, "h2 k", fail, "")
	checked("a", a+155*mMin, "h3 k", pass, "") // a new head: a real fix
	checked("d", d+12*mMin, "h4 k", map[string]any{"passed": false, "command": "lint", "exit": 127, "missing": "lint"}, "")
	checked("d", d+13*mMin, "h4 k", map[string]any{"passed": false}, "worktree gone")
	checked("d", d+14*mMin, "h4 k", pass, "")
	for i, at := range []int64{a + 50*mMin, mT0 - mDay} { // the second is before the window
		id, _, err := InsertEvent(s.DB, at, NewEvent{Source: "kernel", Type: "kernel.deliver", LaneID: "a", DedupKey: string(rune('x' + i))})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`UPDATE events SET status = 'dead', done_at = ? WHERE id = ?`, at, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := SaveForgePR(s.DB, &ForgePR{LaneID: "d", PRURL: "u", ReadAt: mNow - 25*60*mMin, PolledAt: mNow - 60*mMin}); err != nil {
		t.Fatal(err)
	}
	return s
}

func f(v float64) *float64 { return &v }

func states(total [5]float64, visits [5]int, p50 [5]*float64) []StateTime {
	var out []StateTime
	for i, s := range liveStates {
		out = append(out, StateTime{State: s, TotalMinutes: total[i], Visits: visits[i], P50: p50[i]})
	}
	return out
}

func stale(n [5]int) []StateCount {
	var out []StateCount
	for i, s := range liveStates {
		out = append(out, StateCount{State: s, Lanes: n[i]})
	}
	return out
}

func TestLaneMetrics(t *testing.T) {
	s := metricsDB(t)
	m, err := LaneMetrics(s.DB, mNow, mT0, "")
	if err != nil {
		t.Fatal(err)
	}
	// c's open run and running visit go from day 1 + 85m to the end: 8555m.
	want := &Metrics{Since: mT0, Until: mNow, RunsWithoutStart: 1, Groups: []MetricsGroup{{
		Key: "all",
		Velocity: Velocity{PRs: 2, ToPRP50: f(21), ToPRP90: f(60), Merged: 1, ToMergeP50: f(300), ToMergeP90: f(300),
			Rounds: 1, RoundsPerMerge: f(1)},
		States: states([5]float64{36, 8625, 10080, 40, 7379}, [5]int{6, 4, 0, 3, 2},
			[5]*float64{f(5), f(10), nil, f(10), f(60)}),
		Stale: Staleness{Lanes: stale([5]int{0, 1, 1, 0, 1}), PRsUnread: 1},
		Reliability: Reliability{Failed: 1, FailedBy: []CauseCount{{"launch_refused", 1}}, Retries: 1, LostRuns: 1,
			DeadEvents: 1},
		Flake:       Flake{FailedChecks: 2, Flaky: 1, Lanes: 1},
		Concurrency: Concurrency{Peak: 3, Avg: 0.86}, // 519000s of runs over 604800s
		QueueWait:   []HoldWait{},
		// The five runs that ended in the window, none read.
		Usage: Usage{Source: UsageSource, NotRecorded: 5},
	}}}
	if !reflect.DeepEqual(m, want) {
		g, _ := json.MarshalIndent(m, "", " ")
		w, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("got\n%s\nwant\n%s", g, w)
	}
}

func TestLaneMetricsGroups(t *testing.T) {
	s := metricsDB(t)
	keys := func(by string) []string {
		t.Helper()
		m, err := LaneMetrics(s.DB, mNow, mT0, by)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range m.Groups {
			out = append(out, g.Key)
		}
		return out
	}
	for by, want := range map[string][]string{
		"pack":    {"dev", "report"},
		"harness": {"claude-code", "copilot", Unset},
		"model":   {"m1", Unset},
		"effort":  {"high", Unset},
	} {
		if got := keys(by); !reflect.DeepEqual(got, want) {
			t.Errorf("by %s: %q, want %q", by, got, want)
		}
	}
	m, err := LaneMetrics(s.DB, mNow, mT0, "harness")
	if err != nil {
		t.Fatal(err)
	}
	if cp := m.Groups[1]; cp.States[2].TotalMinutes != 10080 || cp.Stale.Lanes[2].Lanes != 1 || cp.Velocity.PRs != 0 {
		t.Errorf("copilot: %+v", cp)
	}
	if un := m.Groups[2]; un.Reliability.Failed != 1 || un.Concurrency.Peak != 1 {
		t.Errorf("unset: %+v", un)
	}
	// A run's own model wins over the lane's.
	if _, err := s.DB.Exec(`UPDATE runs SET model = 'm2' WHERE lane_id = 'c'`); err != nil {
		t.Fatal(err)
	}
	if got := keys("model"); !reflect.DeepEqual(got, []string{"m1", "m2", Unset}) {
		t.Errorf("by model with run models: %q", got)
	}
	if _, err := LaneMetrics(s.DB, mNow, mT0, "repo"); err == nil {
		t.Error("grouped by repo")
	}
}

func TestLaneMetricsEmpty(t *testing.T) {
	m, err := LaneMetrics(open(t).DB, mNow, mT0, "")
	if err != nil {
		t.Fatal(err)
	}
	want := &Metrics{Since: mT0, Until: mNow, Groups: []MetricsGroup{{Key: "all",
		States: states([5]float64{}, [5]int{}, [5]*float64{}), Stale: Staleness{Lanes: stale([5]int{})},
		Reliability: Reliability{FailedBy: []CauseCount{}}, QueueWait: []HoldWait{}, Usage: Usage{Source: UsageSource}}}}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("empty: %+v", m)
	}
	// A window with none of the seeded lanes' activity: only the still
	// parked, running and followed lanes, at their clipped time.
	m, err = LaneMetrics(metricsDB(t).DB, mNow+30*mDay, mNow+29*mDay, "")
	if err != nil {
		t.Fatal(err)
	}
	g := m.Groups[0]
	if g.Velocity.PRs != 0 || g.Velocity.ToPRP50 != nil || g.Reliability.Failed != 0 || g.Flake.FailedChecks != 0 ||
		g.States[2].TotalMinutes != 1440 || g.Concurrency.Peak != 1 || g.Concurrency.Avg != 1 {
		t.Fatalf("quiet window: %+v", g)
	}
}

// Usage sums the rows of runs that ended in the window, per group, and
// counts the ones not read and the model mismatches.
func TestLaneMetricsUsage(t *testing.T) {
	s := metricsDB(t)
	// a's two runs (1 and 2) were read, one of them partly; d's (6 and 7)
	// weren't. b's run 3 ended before the window, so its row doesn't count.
	for _, u := range []RunUsage{
		{RunID: 1, Status: UsageOK, InputTokens: 1, OutputTokens: 100, CacheReadTokens: 1000, CacheWriteTokens: 10, CostEstUSD: 0.5},
		{RunID: 2, Status: UsagePartial, OutputTokens: 50, CostEstUSD: 0.25, NanoAIU: 7, PremiumRequests: 2},
		{RunID: 3, Status: UsageOK, OutputTokens: 9999},
	} {
		if _, err := SaveRunUsage(s.DB, &u); err != nil {
			t.Fatal(err)
		}
	}
	if err := Audit(s.DB, AuditRow{At: mT0 + 50*mMin, Actor: "kernel", LaneID: "a", RunID: 1, Action: "model_mismatch",
		Detail: "asked for x, the transcript shows y"}); err != nil {
		t.Fatal(err)
	}
	m, err := LaneMetrics(s.DB, mNow, mT0, "model")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Usage{
		"m1": {Source: UsageSource, Runs: 2, Partial: 1, NotRecorded: 2, InputTokens: 1, OutputTokens: 150,
			CacheReadTokens: 1000, CacheWriteTokens: 10, CostEstUSD: 0.75, NanoAIU: 7, PremiumRequests: 2, ModelMismatches: 1},
		Unset: {Source: UsageSource, NotRecorded: 1},
	}
	for _, g := range m.Groups {
		if !reflect.DeepEqual(g.Usage, want[g.Key]) {
			t.Errorf("%s: got %+v, want %+v", g.Key, g.Usage, want[g.Key])
		}
	}
	// The state times don't change: a mismatch row moves no lane.
	all, err := LaneMetrics(s.DB, mNow, mT0, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := all.Groups[0].States[1].TotalMinutes; got != 8625 {
		t.Errorf("running total %v, want 8625", got)
	}
}

// TestLaneMetricsEdges pins the boundaries and filters the seeded week
// doesn't reach, one lane or row each, in a window from mT0 to mNow.
func TestLaneMetricsEdges(t *testing.T) {
	s := open(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	lane := func(id, state string) {
		t.Helper()
		if err := InsertLane(s.DB, &Lane{ID: id, Pack: "dev", Title: id, Repo: "/r", State: state, CreatedAt: mT0}); err != nil {
			t.Fatal(err)
		}
	}
	audit := func(id string, at int64, action, before, after string) {
		t.Helper()
		if err := Audit(s.DB, AuditRow{At: at, Actor: "kernel", LaneID: id, Action: action, Before: before, After: after}); err != nil {
			t.Fatal(err)
		}
	}
	run := func(id string, inc int, model string, start, end int64) {
		t.Helper()
		exec(`INSERT INTO runs (lane_id, incarnation, token, adapter, model, started_at, ended_at) VALUES (?, ?, ?, 'fake', ?, ?, ?)`,
			id, inc, fmt.Sprint(id, inc), model, start, end)
	}
	// Two runs back to back: one ends at the second the next starts.
	lane("seq", "done")
	run("seq", 2, "new", mT0+100, mT0+200)
	run("seq", 1, "old", mT0, mT0+100)
	// In one state for exactly staleAfter: not yet stale.
	lane("edge", "parked")
	audit("edge", mNow-staleAfter, "needs_decision", "running", "parked")
	// A finished PR whose last read is old: not unread.
	lane("fin", "following")
	if err := SaveForgePR(s.DB, &ForgePR{LaneID: "fin", PRURL: "u", ReadAt: mT0, PolledAt: mT0, Finished: true}); err != nil {
		t.Fatal(err)
	}
	// An event made before the window that went dead inside it.
	id, _, err := InsertEvent(s.DB, mT0-mDay, NewEvent{Source: "kernel", Type: "kernel.deliver", LaneID: "seq", DedupKey: "dead"})
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE events SET status = 'dead', done_at = ? WHERE id = ?`, mT0+mDay, id)
	// A check that ran a command but then couldn't finish: not a failure.
	if _, _, err := InsertEvent(s.DB, mT0+mMin, NewEvent{Source: "kernel", Type: "kernel.checked", LaneID: "seq", DedupKey: "chk",
		Payload: map[string]any{"key": "h k", "error": "worktree gone",
			"result": map[string]any{"passed": false, "command": "go test ./...", "exit": 1}}}); err != nil {
		t.Fatal(err)
	}
	// An adopted PR that merged: the kernel never opened it, so it isn't timed.
	lane("adopted", "done")
	audit("adopted", mT0, "pr_adopted", "following", "following")
	audit("adopted", mT0+mDay, "pr_merged", "following", "done")

	m, err := LaneMetrics(s.DB, mNow, mT0, "")
	if err != nil {
		t.Fatal(err)
	}
	g := m.Groups[0]
	if g.Concurrency.Peak != 1 {
		t.Errorf("back-to-back runs overlap: peak %d", g.Concurrency.Peak)
	}
	if g.Stale.Lanes[2].Lanes != 0 {
		t.Errorf("parked exactly %ds counts as stale", staleAfter)
	}
	if g.Stale.PRsUnread != 0 {
		t.Errorf("a finished PR counts as unread")
	}
	if g.Reliability.DeadEvents != 1 {
		t.Errorf("dead events %d, want the one that went dead in the window", g.Reliability.DeadEvents)
	}
	if g.Flake.FailedChecks != 0 {
		t.Errorf("checks that could not run count as failed: %+v", g.Flake)
	}
	if v := g.Velocity; v.Merged != 0 || v.ToMergeP50 != nil {
		t.Errorf("an adopted PR's merge is timed: %+v", v)
	}
	m, err = LaneMetrics(s.DB, mNow, mT0, "model")
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range m.Groups {
		if g.Key == "old" {
			t.Errorf("grouped by the first run's model, not the latest: %+v", m.Groups)
		}
	}
}

// TestLaneMetricsWorkspace puts a and c in workspace 1 and b, d and e in
// workspace 2, and adds a dead event with no lane, which every workspace
// counts.
func TestLaneMetricsWorkspace(t *testing.T) {
	s := metricsDB(t)
	all, err := LaneMetrics(s.DB, mNow, mT0, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := LaneMetricsIn(s.DB, mNow, mT0, "", -1); err != nil || !reflect.DeepEqual(got, all) {
		t.Fatalf("every workspace: %+v, %v, want LaneMetrics's %+v", got, err, all)
	}
	for _, q := range []string{
		`UPDATE lanes SET workspace_id = 1 WHERE id IN ('a', 'c')`,
		`UPDATE lanes SET workspace_id = 2 WHERE id IN ('b', 'd', 'e')`,
	} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	id, _, err := InsertEvent(s.DB, mT0+mDay, NewEvent{Source: "kernel", Type: "kernel.notify", DedupKey: "laneless"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE events SET status = 'dead', done_at = ? WHERE id = ?`, mT0+mDay, id); err != nil {
		t.Fatal(err)
	}
	in := func(ws int64) MetricsGroup {
		t.Helper()
		m, err := LaneMetricsIn(s.DB, mNow, mT0, "", ws)
		if err != nil {
			t.Fatal(err)
		}
		if m.RunsWithoutStart != 1 {
			t.Errorf("workspace %d: runs without start %d, want the whole database's 1", ws, m.RunsWithoutStart)
		}
		return m.Groups[0]
	}
	one, two := in(1), in(2)
	if v := one.Velocity; v.PRs != 1 || v.Merged != 1 || v.Rounds != 1 {
		t.Errorf("workspace 1 velocity: %+v, want a's PR only", v)
	}
	if v := two.Velocity; v.PRs != 1 || v.Merged != 0 || *v.ToPRP50 != 21 {
		t.Errorf("workspace 2 velocity: %+v, want d's PR only", v)
	}
	if got := one.Stale; !reflect.DeepEqual(got, Staleness{Lanes: stale([5]int{0, 1, 0, 0, 0})}) {
		t.Errorf("workspace 1 stale: %+v, want c running", got)
	}
	if got := two.Stale; !reflect.DeepEqual(got, Staleness{Lanes: stale([5]int{0, 0, 1, 0, 1}), PRsUnread: 1}) {
		t.Errorf("workspace 2 stale: %+v, want b parked and d followed", got)
	}
	if one.States[2].TotalMinutes != 0 || two.States[2].TotalMinutes != 10080 {
		t.Errorf("parked time: %v and %v, want b's week in workspace 2 only", one.States[2], two.States[2])
	}
	if r := one.Reliability; r.Failed != 1 || r.Retries != 1 || r.LostRuns != 1 || r.DeadEvents != 2 {
		t.Errorf("workspace 1 reliability: %+v, want c's failure and a's and the lane-less dead events", r)
	}
	if r := two.Reliability; r.Failed != 0 || r.Retries != 0 || r.LostRuns != 0 || r.DeadEvents != 1 {
		t.Errorf("workspace 2 reliability: %+v, want only the lane-less dead event", r)
	}
	if one.Flake != (Flake{FailedChecks: 2, Flaky: 1, Lanes: 1}) || two.Flake != (Flake{}) {
		t.Errorf("flake: %+v and %+v, want a's checks in workspace 1 only", one.Flake, two.Flake)
	}
	if one.Concurrency.Peak != 1 || two.Concurrency.Peak != 2 {
		t.Errorf("peak: %d and %d, want 1 (a, c) and 2 (d's two runs)", one.Concurrency.Peak, two.Concurrency.Peak)
	}
	if empty := in(3); empty.Velocity.PRs != 0 || empty.Concurrency.Peak != 0 || empty.Reliability.DeadEvents != 1 {
		t.Errorf("workspace with no lanes: %+v", empty)
	}
}

// TestLaneMetricsContinuity counts leader starts by cause and times queue
// holds by class, and launch_held rows leave time in state alone.
func TestLaneMetricsContinuity(t *testing.T) {
	s := open(t)
	for _, id := range []string{"q", "r", "s"} {
		if err := InsertLane(s.DB, &Lane{ID: id, Pack: "dev", Title: id, Repo: "/r", State: "queued", CreatedAt: mT0}); err != nil {
			t.Fatal(err)
		}
	}
	audit := func(id string, at int64, action, before, after, detail string) {
		t.Helper()
		if err := Audit(s.DB, AuditRow{At: at, Actor: "kernel", LaneID: id, Action: action, Before: before, After: after,
			Detail: detail}); err != nil {
			t.Fatal(err)
		}
	}
	held := func(id string, at int64, class string) { audit(id, at, ActionLaunchHeld, class, class, "") }
	leader := func(at int64, before, after int, detail string) {
		audit("", at, ActionLeaderAcquired, fmt.Sprint(before), fmt.Sprint(after), detail)
	}
	t1 := mT0 + mDay
	// q: the cap holds it 10m, then the host 20m, then it launches.
	audit("q", t1, "submit", "", "queued", "")
	held("q", t1+mMin, "cap")
	held("q", t1+11*mMin, "host")
	audit("q", t1+31*mMin, "launch", "queued", "running", "")
	// r: the cap holds it 30m, until a cancel.
	audit("r", t1, "submit", "", "queued", "")
	held("r", t1, "cap")
	audit("r", t1+30*mMin, "cancel", "queued", "cancelled", "")
	// s: a backoff still holding it, and a hold that ended before the window.
	held("s", mT0-mDay, "prep")
	audit("s", mT0-mDay+mMin, "launch", "queued", "running", "")
	held("s", mNow-mMin, "backoff")

	leader(mT0-2*mDay, 0, 1, "first: down 0s, adopted 0, lost 0, orphaned 0")
	leader(mT0-mDay, 1, 2, "crash: down 60s, adopted 0, lost 0, orphaned 0") // before the window
	leader(t1, 2, 3, "restart: down 2s, adopted 1, lost 0, orphaned 0")
	leader(t1+mDay, 3, 4, "stop: down 600s, adopted 0, lost 0, orphaned 0")
	leader(t1+2*mDay, 4, 5, "crash: down 120s, adopted 0, lost 1, orphaned 0")
	leader(t1+3*mDay, 5, 6, "reboot: down 3600s, adopted 0, lost 2, orphaned 1")

	m, err := LaneMetrics(s.DB, mNow, mT0, "")
	if err != nil {
		t.Fatal(err)
	}
	want := Continuity{RecordedSince: mT0 - 2*mDay, PlannedRestarts: 2, Crashes: 1, Reboots: 1, DownMinutes: 72}
	if m.Continuity != want {
		t.Errorf("continuity %+v, want %+v", m.Continuity, want)
	}
	g := m.Groups[0]
	wantWait := []HoldWait{{Class: "cap", Holds: 2, P50: f(10), P90: f(30)}, {Class: "host", Holds: 1, P50: f(20), P90: f(20)}}
	if !reflect.DeepEqual(g.QueueWait, wantWait) {
		gw, _ := json.Marshal(g.QueueWait)
		t.Errorf("queue wait %s", gw)
	}
	if q := g.States[0]; q.Visits != 2 || q.TotalMinutes != 61 {
		t.Errorf("queued %+v, want q's 31m and r's 30m as one visit each", q)
	}

	// Before any leader start was recorded, nothing was.
	empty := open(t)
	m, err = LaneMetrics(empty.DB, mNow, mT0, "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Continuity != (Continuity{}) || m.Groups[0].QueueWait == nil || len(m.Groups[0].QueueWait) != 0 {
		t.Errorf("empty db: %+v, %+v", m.Continuity, m.Groups[0].QueueWait)
	}
}

// Skill use counts the run_skills rows of runs that ended in the window,
// per skill, lane kind, harness and how.
func TestSkillMetrics(t *testing.T) {
	s := metricsDB(t)
	if _, err := s.DB.Exec(`UPDATE runs SET adapter = CASE lane_id WHEN 'c' THEN 'copilot' ELSE 'claude' END`); err != nil {
		t.Fatal(err)
	}
	// Runs 1, 4 and 6 ended in the window and were read. Run 7's transcript
	// couldn't be opened, so it wasn't read, and run 2 has no row yet. Run 3
	// ended before the window, so its row doesn't count.
	for _, id := range []int64{1, 3, 4, 6} {
		if _, err := SaveRunUsage(s.DB, &RunUsage{RunID: id, Status: UsageOK}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := SaveRunUsage(s.DB, &RunUsage{RunID: 7, Status: UsageMissing, Detail: "no such file"}); err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	var rows []RunSkill
	for _, r := range []struct {
		run        int64
		skill, how string
		ok         *bool
	}{
		{1, "implement", "invoked", &yes}, {1, "nope", "invoked", &no}, {1, "write-like-me", "invoked", nil},
		{6, "implement", "invoked", &yes}, {6, "implement", "invoked", &yes},
		{4, "review-pr", "invoked", &yes}, {4, "review-core", "read", &yes},
		{3, "implement", "invoked", &yes},
	} {
		rows = append(rows, RunSkill{RunID: r.run, Source: SkillsFromTranscript, Seq: len(rows), Skill: r.skill,
			How: r.how, OK: r.ok})
	}
	if err := SaveRunSkills(s.DB, rows); err != nil {
		t.Fatal(err)
	}
	m, err := SkillMetrics(s.DB, mNow, mT0)
	if err != nil {
		t.Fatal(err)
	}
	want := &SkillUse{Since: mT0, Until: mNow, Source: SkillSource, RunsRead: 3, Missing: 1, NotRecorded: 1, Skills: []SkillCount{
		{Skill: "implement", Kind: "dev", Harness: "claude", How: "invoked", Uses: 3, Runs: 2},
		{Skill: "nope", Kind: "dev", Harness: "claude", How: "invoked", Uses: 1, Failed: 1, Runs: 1},
		{Skill: "review-core", Kind: "report", Harness: "copilot", How: "read", Uses: 1, Runs: 1},
		{Skill: "review-pr", Kind: "report", Harness: "copilot", How: "invoked", Uses: 1, Runs: 1},
		{Skill: "write-like-me", Kind: "dev", Harness: "claude", How: "invoked", Uses: 1, Runs: 1},
	}}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("got %+v\nwant %+v", m, want)
	}
	empty, err := SkillMetrics(s.DB, mT0-2*mDay, mT0-3*mDay)
	if err != nil || empty.Skills == nil || len(empty.Skills) != 0 {
		t.Fatalf("empty window: %+v %v", empty, err)
	}
}
