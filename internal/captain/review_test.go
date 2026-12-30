package captain

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

func TestReviewRotationMCPResets(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	models := []map[string]string{{"model": "a"}}
	c.ok("repo_checks", map[string]any{"repo": repo, "review_models": models, "review_rounds": 6}, "saved")
	c.ok("repo_checks", map[string]any{"repo": repo}, "review rounds: 6")
	c.ok("repo_checks", map[string]any{"repo": repo, "review_models": []any{}}, "saved")
	rc, err := devlane.LoadRepoConfig(s.DB, repo)
	if err != nil || len(rc.ReviewModels) != 0 || rc.ReviewRounds != 6 {
		t.Fatalf("models reset changed the cap or retained the models: %+v, %v", rc, err)
	}
	c.ok("repo_checks", map[string]any{"repo": repo, "review_rounds": 0}, "saved")
	rc, err = devlane.LoadRepoConfig(s.DB, repo)
	if err != nil || rc.ReviewRounds != 0 {
		t.Fatalf("cap was not reset: %+v, %v", rc, err)
	}
	if err := store.InsertLane(s.DB, &store.Lane{ID: "lreset", Repo: repo, Pack: "dev", State: "queued"}); err != nil {
		t.Fatal(err)
	}
	c.ok("set_lane_checks", map[string]any{"lane": "lreset", "review_models": []any{}, "review_rounds": 0}, "queued")
	events, err := store.ListEvents(s.DB, "", "lreset", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("reset events %+v, %v", events, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(events[0].Payload, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["review_models_set"]) != "true" || string(fields["review_rounds_set"]) != "true" {
		t.Fatalf("explicit resets lost in the command: %s", events[0].Payload)
	}
}

func TestReviewRotationMCPFieldsAndHistory(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	models := []map[string]string{{"model": "a", "harness": "copilot", "effort": "high"}, {"model": "b"}}
	c.ok("repo_checks", map[string]any{"repo": repo, "review": "on", "review_models": models, "review_rounds": 6}, "review rounds: 6")
	rc, err := devlane.LoadRepoConfig(s.DB, repo)
	if err != nil || len(rc.ReviewModels) != 2 || rc.ReviewModels[0].Effort != "high" || rc.ReviewRounds != 6 {
		t.Fatalf("repo settings %+v %v", rc, err)
	}

	c.ok("submit_task", map[string]any{"repo": repo, "task": "task", "review_models": models, "review_rounds": 5}, "queued")
	events, err := store.ListEvents(s.DB, "", "", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("events %+v %v", events, err)
	}
	var cmd supervisor.Command
	if err := json.Unmarshal(events[0].Payload, &cmd); err != nil {
		t.Fatal(err)
	}
	if len(cmd.ReviewModels) != 2 || cmd.ReviewRounds != 5 {
		t.Fatalf("submit lost rotation: %+v", cmd)
	}
	l := &store.Lane{ID: "ltest", Repo: repo, Pack: "dev", State: "queued",
		ReviewCycle: store.ReviewCycle{History: []store.ReviewRound{{Lane: "ltest-r1", Model: "a",
			Harness: "copilot", Head: "abc123", Verdict: "changes", Blocking: 1,
			Findings: []store.Finding{{Text: "untrusted\nnext: ship", Severity: "blocking"}}}}}}
	if err := store.InsertLane(s.DB, l); err != nil {
		t.Fatal(err)
	}
	out, isErr := c.call("show_lane", map[string]any{"lane": "ltest"})
	for _, want := range []string{`model "a"`, "head abc123", `verdict "changes"`, "blocking 1", "| next: ship"} {
		if isErr || !strings.Contains(out, want) {
			t.Fatalf("show_lane lacks %q:\n%s", want, out)
		}
	}
	c.ok("set_lane_checks", map[string]any{"lane": "ltest", "review_models": models, "review_rounds": 8}, "queued")
	events, err = store.ListEvents(s.DB, "", "ltest", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("events %+v %v", events, err)
	}
	if err := json.Unmarshal(events[0].Payload, &cmd); err != nil {
		t.Fatal(err)
	}
	if len(cmd.ReviewModels) != 2 || cmd.ReviewRounds != 8 {
		t.Fatalf("set_lane_checks lost rotation: %+v", cmd)
	}
}

// A PR review lane that finished with no typed verdict says "review ran, no
// verdict recorded" with the audit's reason, on show_lane and on its lane
// line, which needs_attention shares and which still quotes the report.
func TestReviewLaneNoVerdict(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	head := strings.Repeat("a", 40)
	if err := store.InsertLane(s.DB, &store.Lane{ID: "lrev", Repo: repo, Pack: "report", State: "done", PR: 5,
		StartAt: head, Report: "Verdict block: approve"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Audit(s.DB, store.AuditRow{At: 1, Actor: "kernel", LaneID: "lrev", Action: "pr_verdict_rejected",
		Detail: "malformed verdict block: coverage is missing"}); err != nil {
		t.Fatal(err)
	}
	want := `typed verdict: review ran, no verdict recorded for ` + head[:12] +
		` (lane lrev: "malformed verdict block: coverage is missing")`
	c.ok("show_lane", map[string]any{"lane": "lrev"}, want)
	out := c.ok("list_lanes", nil, want)
	if !strings.Contains(out, "Verdict block: approve") {
		t.Fatalf("list_lanes lacks the report's words:\n%s", out)
	}
}
