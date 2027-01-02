package captain

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

func TestRepoChecksValidatesSavedReviewHarness(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	c.ok("repo_checks", map[string]any{"repo": repo, "review_harness": "agy"}, "review harness: agy")
	c.ok("repo_checks", map[string]any{"repo": repo, "review_model": "gemini-3.8-flash", "review_reasoning_effort": "high"},
		"review harness: agy, model: gemini-3.8-flash, reasoning effort: high")
	rc, err := devlane.LoadRepoConfig(s.DB, repo)
	if err != nil || rc.ReviewHarness != "agy" || rc.ReviewModel != "gemini-3.8-flash" || rc.ReviewReasoningEffort != "high" {
		t.Fatalf("agy reviewer settings not saved: %+v %v", rc, err)
	}
}

func TestRepoChecksValidatesSavedReviewerSettings(t *testing.T) {
	for _, field := range []string{"review_model", "review_reasoning_effort"} {
		t.Run(field, func(t *testing.T) {
			c, s, _, _, repo := repoKit(t)
			c.ok("repo_checks", map[string]any{"repo": repo, field: "saved"}, "saved.")
			c.ok("repo_checks", map[string]any{"repo": repo, "review_harness": "agy"}, "review harness: agy")
			after, err := devlane.LoadRepoConfig(s.DB, repo)
			if err != nil || after.ReviewHarness != "agy" {
				t.Fatalf("agy review harness not saved with %s: %+v %v", field, after, err)
			}
		})
	}
}

func TestInvalidRepoReviewerDoesNotRegister(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	out, isErr := c.call("repo_checks", map[string]any{"repo": repo, "review_harness": "muse"})
	if !isErr || !strings.Contains(out, "can't review yet") {
		t.Fatalf("invalid reviewer accepted: %s", out)
	}
	if _, err := store.RepoAt(s.DB, repo); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("refused reviewer registered a repo: %v", err)
	}
}

func TestRepoDefaultsMCPClearAndOmit(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	c.ok("add_repo", map[string]any{"path": repo, "harness": "copilot", "model": "worker", "reasoning_effort": "high"})
	c.ok("repo_checks", map[string]any{"repo": repo, "review_harness": "claude-code", "review_model": "reviewer",
		"review_reasoning_effort": "max"})
	want, err := devlane.LoadRepoConfig(s.DB, repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		tool, field string
		clear       func(*devlane.RepoConfig)
	}{
		{"add_repo", "harness", func(c *devlane.RepoConfig) { c.Harness = "" }},
		{"add_repo", "model", func(c *devlane.RepoConfig) { c.Model = "" }},
		{"add_repo", "reasoning_effort", func(c *devlane.RepoConfig) { c.ReasoningEffort = "" }},
		{"repo_checks", "review_harness", func(c *devlane.RepoConfig) { c.ReviewHarness = "" }},
		{"repo_checks", "review_model", func(c *devlane.RepoConfig) { c.ReviewModel = "" }},
		{"repo_checks", "review_reasoning_effort", func(c *devlane.RepoConfig) { c.ReviewReasoningEffort = "" }},
	} {
		for _, clear := range []bool{false, true} {
			args := map[string]any{"repo": repo}
			if tt.tool == "add_repo" {
				args = map[string]any{"path": repo}
			}
			if clear {
				args[tt.field] = ""
				tt.clear(&want)
			}
			c.ok(tt.tool, args)
			got, err := devlane.LoadRepoConfig(s.DB, repo)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s, clear %v: got %+v, want %+v (%v)", tt.field, clear, got, want, err)
			}
		}
	}
}

func TestRepoDefaultsClearWhenSwitchingToMuse(t *testing.T) {
	c, _, _, _, repo := repoKit(t)
	c.ok("add_repo", map[string]any{"path": repo, "harness": "copilot", "model": "saved", "reasoning_effort": "high"})
	if out, isErr := c.call("add_repo", map[string]any{"path": repo, "harness": "muse"}); !isErr || !strings.Contains(out, "can't pick") {
		t.Fatalf("muse accepted saved model and effort: %s", out)
	}
	c.ok("add_repo", map[string]any{"path": repo, "harness": "muse", "model": "", "reasoning_effort": ""},
		"harness: muse, model: harness default, reasoning effort: harness default")
}

func TestLaneChecksMCPClearsReviewerOverrides(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	if err := store.InsertLane(s.DB, &store.Lane{ID: "lclear", Repo: repo, Pack: "dev", State: "queued"}); err != nil {
		t.Fatal(err)
	}
	c.ok("set_lane_checks", map[string]any{"lane": "lclear", "review_harness": "", "review_model": "",
		"review_reasoning_effort": ""}, "queued")
	events, err := store.ListEvents(s.DB, "pending", "lclear", 1)
	if err != nil || len(events) != 1 {
		t.Fatalf("clear events %+v %v", events, err)
	}
	var fields map[string]any
	if err := json.Unmarshal(events[0].Payload, &fields); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"review_harness_set", "review_model_set", "review_reasoning_effort_set"} {
		if fields[k] != true {
			t.Errorf("%s lost explicit empty value: %s", k, events[0].Payload)
		}
	}
}

func TestHarnessModelMCPFields(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	c.ok("add_repo", map[string]any{"path": repo, "harness": "copilot", "model": "gpt-6.3-astra", "reasoning_effort": "high"},
		"harness: copilot, model: gpt-6.3-astra, reasoning effort: high")
	c.ok("repo_checks", map[string]any{"repo": repo, "review": "on", "review_harness": "claude-code", "review_model": "reviewer",
		"review_reasoning_effort": "max"}, "review harness: claude-code, model: reviewer, reasoning effort: max")
	rc, err := devlane.LoadRepoConfig(s.DB, repo)
	if err != nil || rc.Harness != "copilot" || rc.Model != "gpt-6.3-astra" ||
		rc.ReviewHarness != "claude-code" || rc.ReviewModel != "reviewer" ||
		rc.ReasoningEffort != "high" || rc.ReviewReasoningEffort != "max" {
		t.Fatalf("repo settings %+v %v", rc, err)
	}

	c.ok("submit_task", map[string]any{"repo": repo, "task": "task", "model": "lane-model",
		"reasoning_effort": "low", "review_harness": "copilot", "review_model": "another-model", "review_reasoning_effort": "medium"}, "queued")
	events, err := store.ListEvents(s.DB, "", "", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("events %+v %v", events, err)
	}
	var cmd supervisor.Command
	if err := json.Unmarshal(events[0].Payload, &cmd); err != nil {
		t.Fatal(err)
	}
	if cmd.Harness != "copilot" || cmd.Model != "lane-model" || cmd.ReviewHarness != "copilot" || cmd.ReviewModel != "another-model" ||
		cmd.ReasoningEffort != "low" || cmd.ReviewReasoningEffort != "medium" {
		t.Fatalf("submit fields lost: %+v", cmd)
	}
	if err := store.InsertLane(s.DB, &store.Lane{ID: "ltest", Repo: repo, Pack: "dev", State: "queued",
		Harness: "copilot", Model: "gpt-6.3-astra", ReasoningEffort: "high"}); err != nil {
		t.Fatal(err)
	}
	c.ok("show_lane", map[string]any{"lane": "ltest"}, "harness: copilot, model: gpt-6.3-astra, reasoning effort: high")
	c.ok("list_lanes", nil, "harness: copilot, model: gpt-6.3-astra, reasoning effort: high")
	c.ok("set_lane_checks", map[string]any{"lane": "ltest", "review_harness": "copilot", "review_model": "new-reviewer",
		"review_reasoning_effort": "xhigh"}, "queued")
	events, err = store.ListEvents(s.DB, "", "ltest", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("set checks events %+v %v", events, err)
	}
	if err := json.Unmarshal(events[0].Payload, &cmd); err != nil {
		t.Fatal(err)
	}
	if cmd.ReviewHarness != "copilot" || cmd.ReviewModel != "new-reviewer" || cmd.ReviewReasoningEffort != "xhigh" {
		t.Fatalf("set_lane_checks lost reviewer fields: %+v", cmd)
	}
}

func TestRepoHarnessPreflight(t *testing.T) {
	c, s, home, _, repo := repoKit(t)
	c.ok("add_repo", map[string]any{"path": repo, "harness": "copilot"}, "harness: copilot")
	h := &skillsHarness{harness: harness{ver: "2.1.332", login: loggedIn}, skills: noLogin}
	c = connect(t, &Service{S: s, Home: home, Setup: &Setup{Home: home, Harness: h, Pinned: func() bool { return true }},
		Ensure: func() (int, error) { return 0, nil }})
	out, isErr := c.call("submit_task", map[string]any{"repo": repo, "task": "task"})
	if isErr || h.skillsCalls != 0 {
		t.Fatalf("repo's Copilot lane checked the Claude skills login: %s (%d calls)", out, h.skillsCalls)
	}
}

func TestRepoChecksDiffLimit(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	c.ok("repo_checks", map[string]any{"repo": repo}, "not counted (the default lockfiles): go.sum, go.work.sum, package-lock.json")
	c.ok("repo_checks", map[string]any{"repo": repo, "diff_limit": 300, "diff_exclude": []string{"go.sum", "vendor/**"}},
		"not counted: go.sum, vendor/**")
	if out, isErr := c.call("repo_checks", map[string]any{"repo": repo, "diff_limit": -1}); !isErr || !strings.Contains(out, "diff_limit") {
		t.Fatalf("negative limit accepted: %s", out)
	}
	c.ok("repo_checks", map[string]any{"repo": repo, "diff_exclude": []string{"default", "*.gen.go"}},
		"not counted: go.sum, go.work.sum, package-lock.json")
	c.ok("repo_checks", map[string]any{"repo": repo}, "flake.lock, *.gen.go")
	// Omitted fields keep their values; an empty list counts every path.
	c.ok("repo_checks", map[string]any{"repo": repo, "diff_exclude": []string{}}, "diff limit: 300 added lines")
	c.ok("repo_checks", map[string]any{"repo": repo}, "every path counts")
	rc, err := devlane.LoadRepoConfig(s.DB, repo)
	if err != nil || rc.DiffLines != 300 || rc.DiffExclude == nil || len(rc.DiffExcludes()) != 0 {
		t.Fatalf("settings %+v %v", rc, err)
	}
}

func TestRepoChecksDocsSkip(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	c.ok("repo_checks", map[string]any{"repo": repo}, "docs-only skip: off")
	c.ok("repo_checks", map[string]any{"repo": repo, "checks": []string{"go vet ./...", "go test ./..."},
		"docs_paths": []string{"docs/**", "*.md", "!internal/**"}, "test_checks": []string{"go test ./...", "make e2e"}},
		"docs-only skip: a lane whose every changed path matches docs/**, *.md, !internal/** skips go test ./...; make e2e")
	c.ok("repo_checks", map[string]any{"repo": repo}, `warning: test check "make e2e" is not one of the checks a new lane runs`)
	for _, bad := range []map[string]any{{"docs_paths": []string{"!//abs"}}, {"test_checks": []string{""}}} {
		bad["repo"] = repo
		if out, isErr := c.call("repo_checks", bad); !isErr {
			t.Fatalf("%v accepted: %s", bad, out)
		}
	}
	// An empty list turns the skip off.
	c.ok("repo_checks", map[string]any{"repo": repo, "docs_paths": []string{}}, "docs-only skip: off")
	rc, err := devlane.LoadRepoConfig(s.DB, repo)
	if err != nil || len(rc.DocsPaths) != 0 || len(rc.TestChecks) != 2 {
		t.Fatalf("settings %+v %v", rc, err)
	}
}

func TestRepoChecksEgressAllow(t *testing.T) {
	c, s, _, _, repo := repoKit(t)
	c.ok("repo_checks", map[string]any{"repo": repo}, "egress_allow: none")

	c.ok("repo_checks", map[string]any{"repo": repo, "egress_allow": []string{"proxy.golang.org", "*.npmjs.org", "93.184.216.34"}},
		"egress_allow: proxy.golang.org, *.npmjs.org, 93.184.216.34", "saved.")

	// Omitted field preserves existing allowlist.
	c.ok("repo_checks", map[string]any{"repo": repo, "timeout_minutes": 10},
		"egress_allow: proxy.golang.org, *.npmjs.org, 93.184.216.34", "time limit: 10m0s")

	// Invalid entries are rejected and preserve existing allowlist.
	for _, bad := range [][]string{{""}, {"*"}, {"*.com"}, {"*.co.uk"}, {"bad host.com"}, {"example.com:443"}, {".example.com"}, {"127.0.0.1"}, {"fe80::1%eth0"}} {
		if out, isErr := c.call("repo_checks", map[string]any{"repo": repo, "egress_allow": bad}); !isErr || !strings.Contains(out, "egress_allow") {
			t.Fatalf("egress_allow %v accepted: isErr=%v out=%s", bad, isErr, out)
		}
	}
	rc, err := devlane.LoadRepoConfig(s.DB, repo)
	if err != nil || len(rc.EgressAllow) != 3 {
		t.Fatalf("after invalid calls, got %+v %v", rc, err)
	}

	// Empty list clears it.
	c.ok("repo_checks", map[string]any{"repo": repo, "egress_allow": []string{}}, "egress_allow: none", "saved.")
	rc, err = devlane.LoadRepoConfig(s.DB, repo)
	if err != nil || len(rc.EgressAllow) != 0 {
		t.Fatalf("after clear, got %+v %v", rc, err)
	}
}
