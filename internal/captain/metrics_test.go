package captain

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// metricsGolden is the seeded week below as the metrics tool prints it.
const metricsGolden = `metrics from 2026-12-01 00:00 to 2026-12-08 00:00

velocity
  PRs opened: 1, lane created to PR p50 1h30m, p90 1h30m
  PRs merged: 1, lane created to merge p50 1d00h, p90 1d00h
  follow-up rounds per merged PR: 0.0 (0/1)

time in state (p50 over visits that ended in the window)
  state      total   visits  p50
  queued     1m      1       1m
  running    1h00m   1       1h00m
  parked     0m      0       none
  verifying  30m     1       30m
  following  22h30m  1       22h30m

stale now (over 24h)
  lanes in one state: none
  followed PRs with no good forge read: 0

reliability
  failed lanes: 1 (verify_reject_final 1)
  retries 0, lost runs 0, dead events 0

flaky checks (a proxy: failed, then passed on the same head with no rerun)
  0 of 0 failed check runs, on 0 lane(s)

concurrent runs: peak 1, avg 0.01

queue wait by what held the lane (over holds that ended in the window)
  held by  holds  p50  p90
  cap      1      1m   1m

usage of runs that ended (reported by the agent's transcript, estimate)
  runs: 1 read (0 partial), 0 not recorded
  tokens: output 1500, input 12, cache read 40000, cache write 300
  cost: $0.42 (Claude Code), 0 nano-AIU and 0 premium requests (Copilot)
  model mismatches: 0

supervisor starts
  planned restarts 1, crashes 0, reboots 0, no leader for 2m
  starts and queue holds not recorded before 2026-12-01 00:01

data quality: 1 run(s) in the database have started_at=0 and are left out of concurrency.
`

// seedMetrics gives s a dev lane that opens a PR 90m after it was created
// and merges a day later, and a report lane whose checks failed for good.
func seedMetrics(t *testing.T, s *store.Store, since int64) {
	t.Helper()
	for _, l := range []store.Lane{
		{ID: "m1", Pack: "dev", Harness: "claude-code", State: "done", CreatedAt: since + 3600},
		{ID: "m2", Pack: "report", State: "failed", CreatedAt: since + 7200},
	} {
		l.Title, l.Repo = "t "+l.ID, "/r"
		if err := store.InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
	}
	at := since + 3600
	for _, a := range []store.AuditRow{
		{At: at, LaneID: "m1", Action: "submit", After: "queued"},
		// The cap held m1 for its 30s in the queue.
		{At: at, LaneID: "m1", Action: store.ActionLaunchHeld, Before: "cap", After: "cap"},
		{At: at + 30, LaneID: "m1", Action: "launch", Before: "queued", After: "running"},
		{At: at + 30 + 3600, LaneID: "m1", Action: "complete", Before: "running", After: "verifying"},
		{At: at + 5400, LaneID: "m1", Action: "follow", Before: "verifying", After: "following"},
		{At: at + 86400, LaneID: "m1", Action: "pr_merged", Before: "following", After: "done"},
		{At: at + 3600, LaneID: "m2", Action: "verify_reject_final", Before: "verifying", After: "failed"},
		// Leader starts were first recorded a minute into the window.
		{At: since + 60, Action: store.ActionLeaderAcquired, Before: "1", After: "2",
			Detail: "first: down 0s, adopted 0, lost 0, orphaned 0"},
		{At: since + 2*86400, Action: store.ActionLeaderAcquired, Before: "2", After: "3",
			Detail: "stop: down 120s, adopted 1, lost 0, orphaned 0"},
	} {
		a.Actor = "kernel"
		if err := store.Audit(s.DB, a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB.Exec(`INSERT INTO runs (lane_id, incarnation, token, adapter, started_at, ended_at)
		VALUES ('m1', 1, 'k1', 'fake', ?, ?), ('m2', 1, 'k2', 'fake', 0, 0)`, at+30, at+30+3600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveRunUsage(s.DB, &store.RunUsage{RunID: 1, Status: store.UsageOK, InputTokens: 12,
		OutputTokens: 1500, CacheReadTokens: 40000, CacheWriteTokens: 300, CostEstUSD: 0.42}); err != nil {
		t.Fatal(err)
	}
}

func TestMetricsTool(t *testing.T) {
	home, _, s := kernel(t)
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix()
	now := since + 7*86400
	svc := &Service{S: s, Home: home, Clock: func() int64 { return now }}
	c := connect(t, svc)
	empty := c.ok("metrics", nil, "PRs opened: 0, lane created to PR p50 none, p90 none\n",
		"follow-up rounds per merged PR: none\n", "lanes in one state: none\n", "failed lanes: 0 (none)\n",
		"concurrent runs: peak 0, avg 0.00\n")
	if strings.Contains(empty, "data quality") {
		t.Fatalf("empty db:\n%s", empty)
	}
	seedMetrics(t, s, since)
	if out := c.ok("metrics", nil); out != metricsGolden {
		t.Fatalf("got\n%s\nwant\n%s", out, metricsGolden)
	}
	out := c.ok("metrics", map[string]any{"since": "2026-12-01", "by": "harness", "json": true})
	var got store.Metrics
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	want, err := svc.Metrics("2026-12-01", "harness")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&got, want) || len(got.Groups) != 2 || got.Groups[0].Key != "claude-code" || got.Groups[1].Key != store.Unset ||
		got.Groups[1].Reliability.Failed != 1 {
		t.Fatalf("json %s\nwant %+v", out, want)
	}
	// JSON keeps every section, even an empty one.
	var shape struct {
		Groups []map[string]json.RawMessage `json:"groups"`
	}
	json.Unmarshal([]byte(out), &shape)
	for _, k := range []string{"key", "velocity", "time_in_state", "staleness", "reliability", "flake", "concurrency", "queue_wait", "usage"} {
		if _, ok := shape.Groups[0][k]; !ok {
			t.Errorf("group has no %s: %s", k, out)
		}
	}
	text := c.ok("metrics", map[string]any{"since": "1d"}, "PRs opened: 0", "failed lanes: 0 (none)")
	if !strings.Contains(text, "metrics from 2026-12-07 00:00") {
		t.Fatalf("since 1d:\n%s", text)
	}
	for _, args := range []map[string]any{{"since": "soon"}, {"by": "repo"}} {
		if out, isErr := c.call("metrics", args); !isErr {
			t.Errorf("%v: %s", args, out)
		}
	}
}
