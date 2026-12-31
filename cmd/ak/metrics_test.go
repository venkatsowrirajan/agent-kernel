package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

// TestMetricsCLI checks that ak metrics reads ak.db without writing it and
// prints the same numbers as the captain's metrics tool.
func TestMetricsCLI(t *testing.T) {
	h := testenv.NewHome(t)
	user := []string{h.Env(), "AK_TOKEN=", "TZ=UTC"}
	if out, stderr, code := ak(t, user, "", "metrics"); code != 0 || out != "metrics: there is no ak.db yet, so there is nothing to measure.\n" {
		t.Fatalf("no db: code %d %q %s", code, out, stderr)
	}
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	us, err := store.Open(h.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer us.Close()
	h.CheckDB(t, h.DBPath())
	if out, stderr, code := ak(t, user, "", "metrics"); code != 0 || !strings.Contains(out, "PRs opened: 0, lane created to PR p50 none, p90 none\n") ||
		!strings.Contains(out, "failed lanes: 0 (none)\n") || !strings.Contains(out, "concurrent runs: peak 0, avg 0.00\n") {
		t.Fatalf("empty db: code %d %s %s", code, out, stderr)
	}

	// A lane two days ago that opened its PR an hour in and failed later,
	// a run of 10m, and a run with no start.
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -2)
	at := day.Unix() + 3600
	if err := store.InsertLane(us.DB, &store.Lane{ID: "l1", Pack: "dev", Harness: "copilot", Repo: "/r", Title: "t",
		State: "failed", CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []store.AuditRow{
		{At: at, Action: "submit", After: "queued"},
		{At: at, Action: store.ActionLaunchHeld, Before: "cap", After: "cap"},
		{At: at + 60, Action: "launch", Before: "queued", After: "running"},
		{At: at + 660, Action: "complete", Before: "running", After: "verifying"},
		{At: at + 3600, Action: "follow", Before: "verifying", After: "following"},
		{At: at + 7200, Action: "verify_reject_final", Before: "following", After: "failed"},
	} {
		a.Actor, a.LaneID = "kernel", "l1"
		if err := store.Audit(us.DB, a); err != nil {
			t.Fatal(err)
		}
	}
	// A planned restart and a crash, apart.
	for i, cause := range []string{"first", "restart", "crash"} {
		if err := store.Audit(us.DB, store.AuditRow{At: at + int64(i)*100, Actor: "kernel", Action: store.ActionLeaderAcquired,
			Before: fmt.Sprint(i), After: fmt.Sprint(i + 1), Detail: cause + ": down 30s, adopted 0, lost 0, orphaned 0"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := us.DB.Exec(`INSERT INTO runs (lane_id, incarnation, token, adapter, started_at, ended_at, model)
		VALUES ('l1', 1, 'k1', 'fake', ?, ?, 'claude-opus-5-6'), ('l1', 2, 'k2', 'fake', 0, 0, '')`, at+60, at+660); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveRunUsage(us.DB, &store.RunUsage{RunID: 1, Status: store.UsageOK, InputTokens: 3,
		OutputTokens: 4200, CacheReadTokens: 9000, CacheWriteTokens: 800, CostEstUSD: 1.25, ReadAt: at + 700}); err != nil {
		t.Fatal(err)
	}

	since := day.Format("2006-01-02")
	text, stderr, code := ak(t, user, "", "metrics", "-since", since, "-by", "harness")
	if code != 0 {
		t.Fatalf("text: code %d %s", code, stderr)
	}
	for _, want := range []string{", by harness\n\nharness copilot\n", "PRs opened: 1, lane created to PR p50 1h00m, p90 1h00m\n",
		"running    10m    1       10m\n", "failed lanes: 1 (verify_reject_final 1)\n",
		"  cap      1      1m   1m\n", "planned restarts 1, crashes 1, reboots 0, no leader for 1m\n",
		"data quality: 1 run(s) in the database have started_at=0 and are left out of concurrency.\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text lacks %q:\n%s", want, text)
		}
	}
	// By model, each group shows what its runs used, labelled as the
	// harness's estimate, in the text and the JSON.
	text, stderr, code = ak(t, user, "", "metrics", "-since", since, "-by", "model")
	if code != 0 {
		t.Fatalf("by model: code %d %s", code, stderr)
	}
	for _, want := range []string{"\nmodel claude-opus-5-6\n",
		"usage of runs that ended (reported by the agent's transcript, estimate)\n",
		"runs: 1 read (0 partial), 0 not recorded\n", "tokens: output 4200, input 3, cache read 9000, cache write 800\n",
		"cost: $1.25 (Claude Code)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("by model text lacks %q:\n%s", want, text)
		}
	}
	byModel, stderr, code := ak(t, user, "", "metrics", "-since", since, "-by", "model", "-json")
	if code != 0 {
		t.Fatalf("by model json: code %d %s", code, stderr)
	}
	var bm store.Metrics
	if err := json.Unmarshal([]byte(byModel), &bm); err != nil {
		t.Fatalf("%v: %s", err, byModel)
	}
	if len(bm.Groups) != 1 || bm.Groups[0].Key != "claude-opus-5-6" || !reflect.DeepEqual(bm.Groups[0].Usage, store.Usage{
		Source: store.UsageSource, Runs: 1, InputTokens: 3, OutputTokens: 4200, CacheReadTokens: 9000,
		CacheWriteTokens: 800, CostEstUSD: 1.25}) {
		t.Fatalf("by model json: %s", byModel)
	}
	if !strings.Contains(byModel, `"cost_est_usd": 1.25`) || !strings.Contains(byModel, `"output_tokens": 4200`) {
		t.Fatalf("by model json fields: %s", byModel)
	}

	// -skills counts run 1's skill rows, in text and JSON alike.
	no := false
	if err := store.SaveRunSkills(us.DB, []store.RunSkill{
		{RunID: 1, Source: store.SkillsFromTranscript, Seq: 0, Skill: "implement", How: "invoked"},
		{RunID: 1, Source: store.SkillsFromTranscript, Seq: 1, Skill: "implement", How: "invoked", OK: &no},
	}); err != nil {
		t.Fatal(err)
	}
	skillsText, stderr, code := ak(t, user, "", "metrics", "-since", since, "-skills")
	if code != 0 {
		t.Fatalf("skills: code %d %s", code, stderr)
	}
	for _, want := range []string{"skills used by runs that ended", "(reported by the agent's transcript)\n",
		"runs: 1 read, 0 with no transcript, 0 not recorded\n", "implement  invoked  dev        fake     2     1       1\n"} {
		if !strings.Contains(skillsText, want) {
			t.Fatalf("skills text lacks %q:\n%s", want, skillsText)
		}
	}
	skillsJSON, stderr, code := ak(t, user, "", "metrics", "-since", since, "-skills", "-json")
	if code != 0 {
		t.Fatalf("skills json: code %d %s", code, stderr)
	}
	var su store.SkillUse
	if err := json.Unmarshal([]byte(skillsJSON), &su); err != nil {
		t.Fatalf("%v: %s", err, skillsJSON)
	}
	if su.RunsRead != 1 || !reflect.DeepEqual(su.Skills, []store.SkillCount{{Skill: "implement", Kind: "dev",
		Harness: "fake", How: "invoked", Uses: 2, Failed: 1, Runs: 1}}) || !strings.Contains(skillsJSON, `"lane_kind": "dev"`) {
		t.Fatalf("skills json: %s", skillsJSON)
	}

	text, stderr, code = ak(t, user, "", "metrics", "-since", since, "-by", "harness")
	if code != 0 {
		t.Fatalf("text: code %d %s", code, stderr)
	}
	js, stderr, code := ak(t, user, "", "metrics", "-since", since, "-by", "harness", "-json")
	if code != 0 {
		t.Fatalf("json: code %d %s", code, stderr)
	}

	// The same query through the captain's tool.
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	srv, err := captain.NewServer(&captain.Service{S: us, Home: h.Dir}, "test")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tool := func(args map[string]any) string {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "metrics", Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("metrics tool %v: %v %+v", args, err, res)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	// The window ends at now, which moves between the two calls, so the
	// header's end and the average can differ. Everything else must match.
	body := func(s string) string { _, b, _ := strings.Cut(s, "\n"); return b }
	if got := tool(map[string]any{"since": since, "by": "harness"}); body(got) != body(text) {
		t.Fatalf("tool text\n%s\nCLI text\n%s", got, text)
	}
	var cli, viaTool store.Metrics
	if err := json.Unmarshal([]byte(js), &cli); err != nil {
		t.Fatalf("%v: %s", err, js)
	}
	if err := json.Unmarshal([]byte(tool(map[string]any{"since": since, "by": "harness", "json": true})), &viaTool); err != nil {
		t.Fatal(err)
	}
	if c := cli.Continuity; c.PlannedRestarts != 1 || c.Crashes != 1 || c.RecordedSince != at {
		t.Fatalf("continuity %+v", c)
	}
	if w := cli.Groups[0].QueueWait; len(w) != 1 || w[0].Class != "cap" || w[0].Holds != 1 || *w[0].P50 != 1 || *w[0].P90 != 1 {
		t.Fatalf("queue wait %s", js)
	}
	cli.Until, viaTool.Until = 0, 0
	if !reflect.DeepEqual(cli, viaTool) || len(cli.Groups) != 1 || cli.Groups[0].Key != "copilot" || cli.RunsWithoutStart != 1 {
		t.Fatalf("CLI %+v\ntool %+v", cli, viaTool)
	}

	// Reading moved no catch-up mark.
	var seen int
	if err := us.DB.QueryRow(`SELECT count(*) FROM seen`).Scan(&seen); err != nil || seen != 0 {
		t.Fatalf("seen rows %d %v", seen, err)
	}
	for _, args := range [][]string{{"metrics", "-since", "never"}, {"metrics", "-by", "repo"}, {"metrics", "x"},
		{"metrics", "-skills", "-by", "harness"}} {
		if _, _, code := ak(t, user, "", args...); code == 0 {
			t.Fatalf("%v succeeded", args)
		}
	}
}
