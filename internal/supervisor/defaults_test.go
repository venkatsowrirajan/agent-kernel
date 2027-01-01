package supervisor

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

func TestSubmitUsesSupervisorDefaults(t *testing.T) {
	t.Setenv("AK_MODEL", "supervisor-worker")
	t.Setenv("AK_REASONING_EFFORT", "low")
	t.Setenv("AK_REVIEW_HARNESS", "screeny")
	t.Setenv("AK_REVIEW_MODEL", "supervisor-review")
	t.Setenv("AK_REVIEW_REASONING_EFFORT", "high")
	e, sc := newScreenEnv(t, nil)
	e.ad.Capability.PickModel, e.ad.Capability.PickReasoningEffort = true, true
	sc.Capability = e.ad.Capability
	t.Setenv("AK_HARNESS", "agy")
	t.Setenv("AK_MODEL", "frontend-worker")
	t.Setenv("AK_REASONING_EFFORT", "frontend-effort")
	t.Setenv("AK_REVIEW_HARNESS", "frontend-unknown")
	t.Setenv("AK_REVIEW_MODEL", "frontend-review")
	t.Setenv("AK_REVIEW_REASONING_EFFORT", "frontend-review-effort")
	id, ev, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo, Review: ReviewOn, NoChecks: true})
	if err != nil {
		t.Fatal(err)
	}
	queued, err := store.GetEvent(e.sv.S.DB, ev)
	if err != nil {
		t.Fatal(err)
	}
	var cmd Command
	if err := json.Unmarshal(queued.Payload, &cmd); err != nil {
		t.Fatal(err)
	}
	if cmd.Harness != "" || cmd.Model != "" || cmd.ReasoningEffort != "" ||
		cmd.ReviewHarness != "" || cmd.ReviewModel != "" || cmd.ReviewReasoningEffort != "" {
		t.Fatalf("submit queued environment defaults: %+v", cmd)
	}
	e.tick()
	r := e.launches(1)
	if r.Spec.Model != "supervisor-worker" || r.Spec.ReasoningEffort != "low" ||
		e.lane(id).Harness != e.ad.Name() {
		t.Fatalf("worker used frontend defaults: %+v", r.Spec)
	}
	e.commit(r, "change.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "done"})
	e.tick()
	e.tick()
	reviews := sc.Launches()
	if len(reviews) != 1 || reviews[0].Spec.Model != "supervisor-review" || reviews[0].Spec.ReasoningEffort != "high" {
		t.Fatalf("review used frontend defaults: %+v", reviews)
	}
}

func TestSubmitValidatesRotationHarnesses(t *testing.T) {
	for _, source := range []string{"lane", "repo", "environment"} {
		for _, configured := range []bool{true, false} {
			t.Run(source+fmt.Sprint(configured), func(t *testing.T) {
				if source == "environment" {
					t.Setenv("AK_REVIEW_MODELS", "reviewer")
				}
				e := newEnv(t, hooked, nil)
				e.ad.Capability.PickModel = true
				harness := e.ad.Name()
				fallback := "unconfigured"
				if !configured {
					harness, fallback = "unconfigured", e.ad.Name()
				}
				models := []store.ReviewModel{{Model: "reviewer", Harness: harness}}
				if !configured && source != "environment" {
					models = append([]store.ReviewModel{{Model: "first", Harness: e.ad.Name()}}, models...)
				}
				rc := devlane.RepoConfig{ReviewHarness: fallback}
				c := Command{Task: "task", Repo: e.repo, Review: ReviewOn}
				switch source {
				case "lane":
					c.ReviewModels = models
				case "repo":
					rc.ReviewModels = models
				case "environment":
					rc.ReviewHarness = harness
				}
				e.repoChecks(rc)
				_, _, err := Submit(e.sv.S, e.clk.Now(), "", c)
				if (err == nil) != configured {
					t.Fatalf("frontend configured=%v: %v", configured, err)
				}
				ev := &store.Event{LaneID: "lrotation"}
				_, err = e.sv.submit(ev, c)
				if err == errDelivering {
					e.waitDeliveries()
					_, err = e.sv.submit(ev, c)
				}
				if (err == nil) != configured {
					t.Fatalf("supervisor configured=%v: %v", configured, err)
				}
				if !configured && len(e.ad.Launches()) != 0 {
					t.Fatal("invalid rotation launched a worker")
				}
			})
		}
	}
}

func TestSubmitRejectsRotationCapabilities(t *testing.T) {
	t.Parallel()
	// Review off at submit still checks explicit reviewers: the repo may turn review on later.
	for _, review := range []string{ReviewOn, ""} {
		e := newEnv(t, hooked, nil)
		c := Command{Task: "task", Repo: e.repo, Review: review,
			ReviewModels: []store.ReviewModel{{Model: "unsupported", Harness: e.ad.Name()}}}
		if _, err := e.sv.submit(&store.Event{LaneID: "lrefused"}, c); err == nil || errors.Is(err, errDelivering) {
			t.Fatalf("review %q: supervisor accepted a reviewer that cannot select a model", review)
		}
		if len(e.ad.Launches()) != 0 {
			t.Fatalf("review %q: unsupported reviewer launched a worker", review)
		}
	}
}

func TestSubmitRejectsReviewerWithReviewOff(t *testing.T) {
	t.Parallel()
	// The repo may turn review on later, so an explicit reviewer is checked now.
	for _, c := range []Command{{ReviewModel: "unsupported"}, {ReviewReasoningEffort: "high"}} {
		e := newEnv(t, hooked, nil)
		c.Task, c.Repo = "task", e.repo
		if _, err := e.sv.submit(&store.Event{LaneID: "lrefused"}, c); err == nil || errors.Is(err, errDelivering) {
			t.Errorf("supervisor accepted a reviewer the harness refuses: %+v", c)
		}
		if len(e.ad.Launches()) != 0 {
			t.Errorf("refused reviewer launched a worker: %+v", c)
		}
	}
}

func TestSubmitRejectsResolvedReviewHarness(t *testing.T) {
	for _, source := range []string{"repo", "environment"} {
		t.Run(source, func(t *testing.T) {
			if source == "environment" {
				t.Setenv("AK_REVIEW_HARNESS", "unconfigured")
			}
			e := newEnv(t, hooked, nil)
			if source == "repo" {
				e.repoChecks(devlane.RepoConfig{ReviewHarness: "unconfigured"})
			}
			t.Setenv("AK_REVIEW_HARNESS", e.ad.Name())
			c := Command{Task: "task", Repo: e.repo, Review: ReviewOn}
			if _, _, err := Submit(e.sv.S, e.clk.Now(), "", c); err == nil || !strings.Contains(err.Error(), "unconfigured") {
				t.Errorf("submit accepted %s review harness: %v", source, err)
			}
			if _, err := e.sv.submit(&store.Event{LaneID: "lrejected"}, c); err == nil ||
				!strings.Contains(err.Error(), "unconfigured") {
				t.Errorf("supervisor accepted %s review harness: %v", source, err)
			}
			events, err := store.ListEvents(e.sv.S.DB, "", "", 10)
			if err != nil || len(events) != 0 || len(e.ad.Launches()) != 0 {
				t.Fatalf("invalid review queued work: %+v, %v", events, err)
			}
		})
	}
}

func TestSubmitSkipsUnusedReviewHarness(t *testing.T) {
	for _, source := range []string{"repo", "environment"} {
		for _, tt := range []struct {
			name, kind, review, harness string
			repoReview, refused         bool
		}{
			{name: "default off"},
			{name: "lane off", repoReview: true, review: ReviewOff},
			{name: "report", kind: "report", repoReview: true},
			{name: "lane on", review: ReviewOn, refused: true},
			{name: "repo on", repoReview: true, refused: true},
			{name: "explicit unused", review: ReviewOff, harness: "unconfigured", refused: true},
			{name: "explicit configured", review: ReviewOff, harness: "stub"},
		} {
			t.Run(source+"/"+tt.name, func(t *testing.T) {
				if source == "environment" {
					t.Setenv("AK_REVIEW_HARNESS", "unconfigured")
				}
				e := newEnv(t, hooked, nil)
				rc := devlane.RepoConfig{Review: tt.repoReview}
				if source == "repo" {
					rc.ReviewHarness = "unconfigured"
				}
				e.repoChecks(rc)
				c := Command{Task: "task", Repo: e.repo, Kind: tt.kind, Review: tt.review, ReviewHarness: tt.harness}
				_, _, frontErr := Submit(e.sv.S, e.clk.Now(), "", c)
				ev := &store.Event{LaneID: "lprobe"}
				_, supervisorErr := e.sv.submit(ev, c)
				if supervisorErr == errDelivering {
					e.waitDeliveries()
					_, supervisorErr = e.sv.submit(ev, c)
				}
				for seam, err := range map[string]error{"submit": frontErr, "supervisor": supervisorErr} {
					if tt.refused {
						if err == nil || !strings.Contains(err.Error(), "unconfigured") {
							t.Errorf("%s accepted missing active or explicit reviewer: %v", seam, err)
						}
					} else if err != nil {
						t.Errorf("%s refused an unused inherited reviewer: %v", seam, err)
					}
				}
			})
		}
	}
}

func TestOldSupervisorAcceptsImplicitHarness(t *testing.T) {
	for _, source := range []string{"implicit", "lane", "repo"} {
		t.Run(source, func(t *testing.T) {
			e := newEnv(t, hooked, nil)
			for _, key := range []string{store.HarnessesMeta, store.LaunchDefaultsMeta, store.ModelsMeta, store.EffortMeta} {
				if err := store.ClearMeta(e.sv.S.DB, key); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("AK_HARNESS", "copilot")
			t.Setenv("AK_MODEL", "frontend-model")
			t.Setenv("AK_REASONING_EFFORT", "high")
			c := Command{Task: "task", Repo: e.repo}
			if source == "lane" {
				c.Harness = e.ad.Name()
			} else if source == "repo" {
				e.repoChecks(devlane.RepoConfig{Harness: e.ad.Name()})
			}
			_, _, err := Submit(e.sv.S, e.clk.Now(), "", c)
			if source == "implicit" {
				if err != nil {
					t.Fatalf("implicit default refused by older supervisor: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "older ak") {
				t.Fatalf("explicit %s harness accepted by older supervisor: %v", source, err)
			}
		})
	}
}

func TestOldSupervisorRefusesRepoReviewerDefaults(t *testing.T) {
	for _, setting := range []string{"harness", "model", "effort"} {
		t.Run(setting, func(t *testing.T) {
			e := newEnv(t, hooked, nil)
			rc := devlane.RepoConfig{}
			key := store.ModelsMeta
			switch setting {
			case "harness":
				rc.ReviewHarness = e.ad.Name()
			case "model":
				rc.ReviewModel = "repo-reviewer"
			case "effort":
				rc.ReviewReasoningEffort, key = "high", store.EffortMeta
			}
			e.repoChecks(rc)
			if err := store.ClearMeta(e.sv.S.DB, key); err != nil {
				t.Fatal(err)
			}
			if _, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo}); err == nil ||
				!strings.Contains(err.Error(), "older ak") {
				t.Fatalf("older supervisor accepted repo review %s: %v", setting, err)
			}
		})
	}
}

func TestSubmissionDefaultsIgnoreStaleEpoch(t *testing.T) {
	t.Setenv("AK_MODEL", "old-model")
	e := newEnv(t, hooked, nil)
	d := e.sv.defaults
	d.Epoch--
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetMeta(e.sv.S.DB, store.LaunchDefaultsMeta, string(b)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AK_MODEL", "frontend-model")
	got, err := submissionDefaults(e.sv.S.DB)
	if err != nil || got.Harness != e.ad.Name() || got.defaultModel(got.Harness) != "" {
		t.Fatalf("stale epoch imported defaults: %+v, %v", got, err)
	}
	if _, err := e.sv.S.DB.Exec("UPDATE leader SET pid = -1"); err != nil {
		t.Fatal(err)
	}
	got, err = submissionDefaults(e.sv.S.DB)
	if err != nil || got.defaultModel(got.Harness) != "frontend-model" {
		t.Fatalf("dead supervisor retained old defaults: %+v, %v", got, err)
	}
}

func TestLaunchDefaults(t *testing.T) {
	t.Setenv("AK_HARNESS", "copilot")
	t.Setenv("AK_MODEL", "global")
	t.Setenv("AK_CLAUDE_MODEL", "")
	t.Setenv("AK_COPILOT_MODEL", "gpt-6.3-astra")
	t.Setenv("AK_REVIEW_HARNESS", "")
	t.Setenv("AK_REVIEW_MODEL", "")
	c := Command{}
	environmentDefaults("").resolveLaunch(&c, devlane.RepoConfig{})
	if c.Harness != "copilot" || c.Model != "gpt-6.3-astra" {
		t.Fatalf("global defaults: %+v", c)
	}
	t.Setenv("AK_COPILOT_MODEL", "")
	c = Command{}
	environmentDefaults("").resolveLaunch(&c, devlane.RepoConfig{})
	if c.Model != "global" {
		t.Fatalf("AK_MODEL fallback: %+v", c)
	}
	c = Command{}
	environmentDefaults("claude-code").resolveLaunch(&c, devlane.RepoConfig{})
	if c.Harness != "claude-code" {
		t.Fatalf("supervisor override lost to AK_HARNESS: %+v", c)
	}

	c = Command{}
	environmentDefaults("").resolveLaunch(&c, devlane.RepoConfig{Harness: "claude-code", Model: "repo"})
	if c.Harness != "claude-code" || c.Model != "repo" {
		t.Fatalf("repo defaults: %+v", c)
	}
	c = Command{Harness: "copilot", Model: "lane"}
	environmentDefaults("").resolveLaunch(&c, devlane.RepoConfig{Harness: "claude-code", Model: "repo"})
	if c.Harness != "copilot" || c.Model != "lane" {
		t.Fatalf("lane defaults: %+v", c)
	}
	t.Setenv("AK_HARNESS", "")
	t.Setenv("AK_MODEL", "")
	c = Command{}
	environmentDefaults("").resolveLaunch(&c, devlane.RepoConfig{})
	if c.Harness != "claude-code" || c.Model != "" {
		t.Fatalf("kernel defaults: %+v", c)
	}
}

func TestReasoningEffortDefaults(t *testing.T) {
	t.Setenv("AK_REASONING_EFFORT", "medium")
	t.Setenv("AK_COPILOT_REASONING_EFFORT", "high")
	t.Setenv("AK_CLAUDE_REASONING_EFFORT", "low")
	t.Setenv("AK_AGY_REASONING_EFFORT", "xhigh")
	for _, tt := range []struct {
		name string
		cmd  Command
		repo devlane.RepoConfig
		want string
		src  string
	}{
		{"harness", Command{Harness: "copilot"}, devlane.RepoConfig{}, "high", "env"},
		{"claude", Command{Harness: "claude-code"}, devlane.RepoConfig{}, "low", "env"},
		{"repo", Command{Harness: "copilot"}, devlane.RepoConfig{ReasoningEffort: "xhigh"}, "xhigh", "repo"},
		{"lane", Command{Harness: "copilot", ReasoningEffort: "max"}, devlane.RepoConfig{ReasoningEffort: "low"}, "max", "lane"},
		{"agy env", Command{Harness: "agy"}, devlane.RepoConfig{}, "xhigh", "env"},
		{"agy", Command{Harness: "agy"}, devlane.RepoConfig{ReasoningEffort: "high"}, "high", "repo"},
		{"muse", Command{Harness: "muse"}, devlane.RepoConfig{ReasoningEffort: "high"}, "", "default"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			environmentDefaults("").resolveLaunch(&tt.cmd, tt.repo)
			if tt.cmd.ReasoningEffort != tt.want || tt.cmd.EffortSource != tt.src {
				t.Fatalf("effort %q from %q, want %q from %q", tt.cmd.ReasoningEffort, tt.cmd.EffortSource, tt.want, tt.src)
			}
		})
	}
	t.Setenv("AK_COPILOT_REASONING_EFFORT", "")
	c := Command{Harness: "copilot"}
	environmentDefaults("").resolveLaunch(&c, devlane.RepoConfig{})
	if c.ReasoningEffort != "medium" {
		t.Fatalf("global effort %q", c.ReasoningEffort)
	}
	t.Setenv("AK_REASONING_EFFORT", "")
	c = Command{Harness: "copilot"}
	environmentDefaults("").resolveLaunch(&c, devlane.RepoConfig{})
	if c.ReasoningEffort != "" || c.EffortSource != "default" {
		t.Fatalf("kernel effort %q from %q", c.ReasoningEffort, c.EffortSource)
	}
}

func TestLaneModelSurvivesRuns(t *testing.T) {
	caps := hooked
	caps.PickModel = true
	caps.PickReasoningEffort = true
	e := newEnv(t, caps, nil)
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo, Model: "gpt-6.3-astra", ReasoningEffort: "high"})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	if got := e.ad.Launches()[0].Spec.Model; got != "gpt-6.3-astra" {
		t.Fatalf("first model %q", got)
	}
	e.send(CmdPause, id, Command{})
	e.reopen()
	t.Setenv("AK_REASONING_EFFORT", "low")
	e.send(CmdResume, id, Command{})
	if got := e.ad.Launches()[1].Spec.Model; got != "gpt-6.3-astra" {
		t.Fatalf("relaunch model %q", got)
	}
	e.send(CmdCancel, id, Command{})
	e.send(CmdRetry, id, Command{})
	if got := e.ad.Launches()[2].Spec.Model; got != "gpt-6.3-astra" {
		t.Fatalf("retry model %q", got)
	}
	for _, r := range e.ad.Launches() {
		if r.Spec.ReasoningEffort != "high" {
			t.Fatalf("lost effort: %+v", r.Spec)
		}
	}
	if e.lane(id).ReasoningEffort != "high" {
		t.Fatal("effort not stored on lane")
	}
	if err := ValidateHarnessModel("agy", "model"); err != nil {
		t.Fatalf("agy refused a model: %v", err)
	}
	if err := ValidateHarnessEffort("agy", "high"); err != nil {
		t.Fatalf("agy refused an effort: %v", err)
	}
	if err := ValidateHarnessModel("muse", "model"); err == nil {
		t.Fatal("muse accepted a model")
	}
	if err := ValidateHarnessEffort("muse", "high"); err == nil {
		t.Fatal("muse accepted an effort")
	}
	if err := ValidateHarnessModel("muse", ""); err != nil {
		t.Fatalf("muse with no model refused: %v", err)
	}
	// A muse lane inherits no model or effort from repo or env defaults,
	// and a lane-set value survives resolveLaunch so validation refuses it.
	t.Setenv("AK_MODEL", "global")
	c := Command{Harness: "muse"}
	environmentDefaults("").resolveLaunch(&c, devlane.RepoConfig{Model: "repo", ReasoningEffort: "high"})
	if c.Model != "" || c.ReasoningEffort != "" {
		t.Fatalf("muse inherited defaults: %+v", c)
	}
	c = Command{Harness: "muse", Model: "lane"}
	environmentDefaults("").resolveLaunch(&c, devlane.RepoConfig{})
	if c.Model != "lane" {
		t.Fatalf("muse lane model dropped before validation: %+v", c)
	}
}

func TestReviewDefaults(t *testing.T) {
	t.Setenv("AK_MODEL", "")
	t.Setenv("AK_COPILOT_MODEL", "copilot-default")
	t.Setenv("AK_REVIEW_HARNESS", "")
	t.Setenv("AK_REVIEW_MODEL", "")
	rc := devlane.RepoConfig{}
	check := func(h, m, wantH, wantM, wantSrc string) {
		t.Helper()
		gotH, gotM, gotSrc := environmentDefaults("").resolveReview(h, m, rc, "copilot")
		if gotH != wantH || gotM != wantM || gotSrc != wantSrc {
			t.Fatalf("review = %q %q %q, want %q %q %q", gotH, gotM, gotSrc, wantH, wantM, wantSrc)
		}
	}
	check("", "", "copilot", "copilot-default", "env")
	t.Setenv("AK_REVIEW_HARNESS", "claude-code")
	t.Setenv("AK_REVIEW_MODEL", "global-review")
	check("", "", "claude-code", "global-review", "env")
	rc.ReviewHarness, rc.ReviewModel = "copilot", "repo-review"
	check("", "", "copilot", "repo-review", "repo")
	check("claude-code", "lane-review", "claude-code", "lane-review", "lane")
	t.Setenv("AK_REVIEW_HARNESS", "")
	t.Setenv("AK_REVIEW_MODEL", "")
	t.Setenv("AK_COPILOT_MODEL", "")
	t.Setenv("AK_MODEL", "global-model")
	rc = devlane.RepoConfig{}
	check("", "", "copilot", "global-model", "env")
	t.Setenv("AK_MODEL", "")
	check("", "", "copilot", "", "default")
	// Muse cannot review yet: refused up front, not at review launch.
	if err := ValidateReviewHarness("muse"); err == nil {
		t.Fatal("muse accepted as review harness")
	}
	for _, h := range []string{"", "copilot", "claude-code", "agy"} {
		if err := ValidateReviewHarness(h); err != nil {
			t.Fatalf("review harness %q refused: %v", h, err)
		}
	}
	if err := ValidateReviewOptions([]store.ReviewModel{{Harness: "muse", Model: "m"}}, 0); err == nil {
		t.Fatal("muse accepted in review rotation")
	}
	// A muse reviewer inherits no model from repo or env defaults.
	t.Setenv("AK_MODEL", "global-model")
	t.Setenv("AK_REVIEW_MODEL", "global-review")
	rc = devlane.RepoConfig{ReviewModel: "repo-review"}
	check("muse", "", "muse", "", "default")
	if err := ValidateHarnessModel("muse", "model"); err == nil {
		t.Fatal("muse accepted a model")
	}
	if err := ValidateHarnessEffort("muse", "high"); err == nil {
		t.Fatal("muse accepted an effort")
	}
}

func TestReviewUsesLaneHarnessAndModel(t *testing.T) {
	caps := hooked
	caps.PickModel = true
	caps.PickReasoningEffort = true
	e := newEnv(t, caps, nil)
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo,
		Model: "worker-model", ReasoningEffort: "low", Review: ReviewOn, ReviewModel: "review-model",
		ReviewReasoningEffort: "max", NoChecks: true})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	rv, rr := e.finish(id, e.launches(1), "a.txt")
	if rv.Harness != e.ad.Name() || rv.Model != "review-model" || rr.Spec.Model != "review-model" {
		t.Fatalf("review settings: %+v, spec model %q", rv, rr.Spec.Model)
	}
	if rv.ReasoningEffort != "max" || rr.Spec.ReasoningEffort != "max" {
		t.Fatalf("review effort: lane %q, spec %q", rv.ReasoningEffort, rr.Spec.ReasoningEffort)
	}
	e.wantLaunch(rv.ID, "review-model", store.SourceLane, "max", store.SourceLane)
	if !e.audited(id, "review_started", "model review-model [lane] harness "+e.ad.Name()+" effort max [lane]") {
		t.Fatal("review_started lacks the resolved reviewer")
	}
}

func TestReviewReasoningEffortDefaults(t *testing.T) {
	t.Setenv("AK_REASONING_EFFORT", "low")
	t.Setenv("AK_COPILOT_REASONING_EFFORT", "medium")
	t.Setenv("AK_REVIEW_REASONING_EFFORT", "")
	rc := devlane.RepoConfig{}
	check := func(effort, harness, want, wantSrc string) {
		t.Helper()
		got, src := environmentDefaults("").resolveReviewEffort(effort, rc, harness)
		if got != want || src != wantSrc {
			t.Fatalf("review effort %q from %q, want %q from %q", got, src, want, wantSrc)
		}
	}
	check("", "copilot", "medium", "env")
	t.Setenv("AK_COPILOT_REASONING_EFFORT", "")
	check("", "copilot", "low", "env")
	t.Setenv("AK_REVIEW_REASONING_EFFORT", "high")
	check("", "copilot", "high", "env")
	rc.ReviewReasoningEffort = "xhigh"
	check("", "copilot", "xhigh", "repo")
	check("none", "copilot", "none", "lane")
	check("", "agy", "xhigh", "repo")
	check("", "muse", "", "default")
	t.Setenv("AK_REVIEW_REASONING_EFFORT", "")
	t.Setenv("AK_REASONING_EFFORT", "")
	rc = devlane.RepoConfig{}
	check("", "copilot", "", "default")
}

func TestSubmitAcceptsAgyReasoningEffort(t *testing.T) {
	t.Setenv("AK_REVIEW_HARNESS", "agy")
	t.Setenv("AK_AGY_REASONING_EFFORT", "medium")
	e, agy := newScreenEnv(t, func(c *Config) {
		c.Harnesses[0].(*screenStub).name = "agy"
	})
	agy.Capability.PickModel = true
	agy.Capability.PickReasoningEffort = true
	for _, c := range []Command{
		{Harness: "agy", ReasoningEffort: "high"},
		{ReviewHarness: "agy", ReviewReasoningEffort: "high"},
		{ReviewReasoningEffort: "high"},
	} {
		c.Repo, c.Task = e.repo, "task"
		if _, _, err := Submit(e.sv.S, e.clk.Now(), "", c); err != nil {
			t.Fatalf("explicit agy effort refused: %+v, err %v", c, err)
		}
	}
}

func TestSubmitAcceptsAgyModel(t *testing.T) {
	t.Setenv("AK_MODEL", "global-model")
	t.Setenv("AK_AGY_MODEL", "agy-model")
	t.Setenv("AK_REVIEW_MODEL", "global-review-model")
	t.Setenv("AK_REVIEW_HARNESS", "agy")
	e, agy := newScreenEnv(t, func(c *Config) {
		c.Harnesses[0].(*screenStub).name = "agy"
	})
	agy.Capability.PickModel = true
	agy.Capability.PickReasoningEffort = true
	for _, c := range []Command{
		{Harness: "agy", Model: "gemini-3.8-flash"},
		{ReviewHarness: "agy", ReviewModel: "review-model"},
		{ReviewModel: "review-model"},
	} {
		c.Repo, c.Task = e.repo, "task"
		if _, _, err := Submit(e.sv.S, e.clk.Now(), "", c); err != nil {
			t.Fatalf("explicit agy model refused for %+v: %v", c, err)
		}
	}
}

func TestRepoLaunchDefaultsPersist(t *testing.T) {
	caps := hooked
	caps.PickModel = true
	caps.PickReasoningEffort = true
	e := newEnv(t, caps, nil)
	e.repoChecks(devlane.RepoConfig{Harness: e.ad.Name(), Model: "repo-model", ReasoningEffort: "high"})
	id := e.submit("task")
	e.tick()
	l := e.lane(id)
	if l.Harness != e.ad.Name() || l.Model != "repo-model" || e.launches(1).Spec.Model != "repo-model" ||
		l.ReasoningEffort != "high" || e.launches(1).Spec.ReasoningEffort != "high" {
		t.Fatalf("lane %+v", l)
	}
	e.repoChecks(devlane.RepoConfig{Model: "changed", ReasoningEffort: "low"})
	e.send(CmdPause, id, Command{})
	e.send(CmdResume, id, Command{})
	if e.launches(2).Spec.Model != "repo-model" || e.launches(2).Spec.ReasoningEffort != "high" {
		t.Fatal("repo change replaced the lane model or reasoning effort")
	}
}

func TestReviewDifferentHarness(t *testing.T) {
	e, sc := newScreenEnv(t, nil)
	sc.Capability = hooked
	sc.Capability.PickModel = true
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo,
		NoChecks: true, Review: ReviewOn, ReviewHarness: "screeny", ReviewModel: "different-model"})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	r := e.launches(1)
	e.commit(r, "change.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "private worker reasoning"})
	e.tick()
	e.tick()
	reviews := sc.Launches()
	if len(reviews) != 1 || reviews[0].Spec.Model != "different-model" {
		t.Fatalf("review launches %+v", reviews)
	}
	if e.lane(id).ReviewLane != reviews[0].Spec.LaneID {
		t.Fatal("review lane was not recorded on its worker lane")
	}
	if len(e.ad.Launches()) != 1 || strings.Contains(reviews[0].Spec.Prompt, "private worker reasoning") {
		t.Fatal("review used the worker harness or leaked its report")
	}
}

func TestOldSupervisorRefusesModels(t *testing.T) {
	e := newEnv(t, hooked, nil)
	if err := store.ClearMeta(e.sv.S.DB, store.ModelsMeta); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo, Model: "model"}); err == nil ||
		!strings.Contains(err.Error(), "older ak") {
		t.Fatalf("old supervisor accepted model: %v", err)
	}
}

func TestOldSupervisorRefusesReasoningEffort(t *testing.T) {
	e := newEnv(t, hooked, nil)
	if err := store.ClearMeta(e.sv.S.DB, store.EffortMeta); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Command{
		{ReasoningEffort: "high"},
		{ReviewReasoningEffort: "max"},
	} {
		c.Repo, c.Task = e.repo, "task"
		if _, _, err := Submit(e.sv.S, e.clk.Now(), "", c); err == nil || !strings.Contains(err.Error(), "older ak") {
			t.Fatalf("older supervisor accepted effort: %v", err)
		}
	}
	e.repoChecks(devlane.RepoConfig{ReviewReasoningEffort: "high"})
	if _, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Repo: e.repo, Task: "task"}); err == nil ||
		!strings.Contains(err.Error(), "older ak") {
		t.Fatalf("older supervisor accepted default reviewer effort: %v", err)
	}
	if _, err := Send(e.sv.S, e.clk.Now(), CmdSetChecks, "l1", Command{ReviewReasoningEffort: "high"}); err == nil ||
		!strings.Contains(err.Error(), "older ak") {
		t.Fatalf("older supervisor accepted changed reviewer effort: %v", err)
	}
}

func TestLeaderHarnessIgnoresDeadSupervisor(t *testing.T) {
	e := newEnv(t, hooked, nil)
	if h, err := LeaderHarness(e.sv.S.DB); err != nil || h != e.ad.Name() {
		t.Fatalf("live default %q %v", h, err)
	}
	if _, err := e.sv.S.DB.Exec("UPDATE leader SET pid = -1"); err != nil {
		t.Fatal(err)
	}
	if h, err := LeaderHarness(e.sv.S.DB); err != nil || h != "" {
		t.Fatalf("dead supervisor's default retained: %q %v", h, err)
	}
}

func TestEnablingReviewValidatesInheritedHarness(t *testing.T) {
	for _, source := range []string{"environment", "repo"} {
		for _, tt := range []struct {
			name, review, harness string
			repoReview, refused   bool
		}{
			{name: "on", review: ReviewOn, refused: true},
			{name: "repo on", review: ReviewRepo, repoReview: true, refused: true},
			{name: "repo off", review: ReviewRepo},
			{name: "configured override", review: ReviewOn, harness: "stub"},
		} {
			t.Run(source+"/"+tt.name, func(t *testing.T) {
				if source == "environment" {
					t.Setenv("AK_REVIEW_HARNESS", "unconfigured")
				}
				e := newEnv(t, hooked, nil)
				rc := devlane.RepoConfig{Review: tt.repoReview}
				if source == "repo" {
					rc.ReviewHarness = "unconfigured"
				}
				e.repoChecks(rc)
				id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo,
					Review: ReviewOff, NoChecks: true})
				if err != nil {
					t.Fatal(err)
				}
				e.tick()
				e.launches(1)
				before := e.lane(id)
				result := e.send(CmdSetChecks, id, Command{Review: tt.review, ReviewHarness: tt.harness})
				after := e.lane(id)
				if tt.refused {
					if !strings.Contains(result, "review harness unconfigured is not configured") {
						t.Fatalf("enabling review accepted missing inherited harness: %s", result)
					}
					if after.Review != before.Review || after.State != before.State ||
						after.ReviewHarness != before.ReviewHarness || len(e.ad.Launches()) != 1 {
						t.Fatalf("refused change affected the worker: before %+v, after %+v", before, after)
					}
				} else {
					want := tt.review
					if want == ReviewRepo {
						want = ""
					}
					if after.Review != want || after.ReviewHarness != tt.harness {
						t.Fatalf("valid change not applied: %s, %+v", result, after)
					}
				}
			})
		}
	}
}

func TestSetReviewerModelRestartsReview(t *testing.T) {
	caps := hooked
	caps.PickModel = true
	caps.PickReasoningEffort = true
	e := newEnv(t, caps, nil)
	id := e.submitReviewed("task")
	e.tick()
	old, _ := e.finish(id, e.launches(1), "change.txt")
	e.send(CmdSetChecks, id, Command{ReviewModel: "new-reviewer", ReviewReasoningEffort: "high"})
	e.tick()
	e.want(old.ID, "closed")
	r := e.launches(3)
	l := e.lane(id)
	if l.ReviewLane == old.ID || l.ReviewModel != "new-reviewer" ||
		r.Spec.LaneID != l.ReviewLane || r.Spec.Model != "new-reviewer" ||
		l.ReviewReasoningEffort != "high" || r.Spec.ReasoningEffort != "high" {
		t.Fatalf("review setting was not applied: lane %+v, spec %+v", l, r.Spec)
	}
}

func TestSetReviewerEffortRestartsReview(t *testing.T) {
	caps := hooked
	caps.PickReasoningEffort = true
	e := newEnv(t, caps, nil)
	id := e.submitReviewed("task")
	e.tick()
	old, _ := e.finish(id, e.launches(1), "change.txt")
	e.send(CmdSetChecks, id, Command{ReviewReasoningEffort: "xhigh"})
	e.tick()
	e.want(old.ID, "closed")
	r := e.launches(3)
	if e.lane(id).ReviewReasoningEffort != "xhigh" || r.Spec.ReasoningEffort != "xhigh" {
		t.Fatal("reviewer effort-only change was lost")
	}
}

func TestClearReviewerOverrides(t *testing.T) {
	for _, tt := range []struct {
		name, change, harness, model, effort string
	}{
		{"harness", `{"review_harness_set":true}`, "", "lane-reviewer", "high"},
		{"model", `{"review_model_set":true}`, "stub", "", "high"},
		{"effort", `{"review_reasoning_effort_set":true}`, "stub", "lane-reviewer", ""},
		{"all", `{"review_harness_set":true,"review_model_set":true,"review_reasoning_effort_set":true}`, "", "", ""},
		{"omitted", `{"review":"on"}`, "stub", "lane-reviewer", "high"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			caps := hooked
			caps.PickModel, caps.PickReasoningEffort = true, true
			e := newEnv(t, caps, nil)
			e.repoChecks(devlane.RepoConfig{ReviewHarness: "stub", ReviewModel: "repo-reviewer", ReviewReasoningEffort: "low"})
			id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "task", Repo: e.repo, NoChecks: true, Review: ReviewOn,
				ReviewHarness: "stub", ReviewModel: "lane-reviewer", ReviewReasoningEffort: "high"})
			if err != nil {
				t.Fatal(err)
			}
			e.tick()
			old, _ := e.finish(id, e.launches(1), "change.txt")
			var change Command
			if err := json.Unmarshal([]byte(tt.change), &change); err != nil {
				t.Fatal(err)
			}
			e.send(CmdSetChecks, id, change)
			e.tick()
			l := e.lane(id)
			if l.ReviewHarness != tt.harness || l.ReviewModel != tt.model || l.ReviewReasoningEffort != tt.effort {
				t.Fatalf("review overrides after %s: %+v", tt.change, l)
			}
			if tt.name == "omitted" {
				if l.ReviewLane != old.ID || len(e.ad.Launches()) != 2 {
					t.Fatal("omitted reviewer settings restarted the review")
				}
				return
			}
			e.want(old.ID, "closed")
			r := e.launches(3)
			if l.ReviewLane == old.ID || r.Spec.Model != firstOf(tt.model, "repo-reviewer") ||
				r.Spec.ReasoningEffort != firstOf(tt.effort, "low") {
				t.Fatalf("cleared overrides not replaced by repo defaults: %+v", r.Spec)
			}
		})
	}
}

func TestOldSupervisorRefusesClearingReviewerOverrides(t *testing.T) {
	e := newEnv(t, hooked, nil)
	if err := store.ClearMeta(e.sv.S.DB, store.ReviewOverridesMeta); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{
		`{"review_harness_set":true}`, `{"review_model_set":true}`, `{"review_reasoning_effort_set":true}`,
	} {
		var cmd Command
		if err := json.Unmarshal([]byte(change), &cmd); err != nil {
			t.Fatal(err)
		}
		if _, err := Send(e.sv.S, e.clk.Now(), CmdSetChecks, "l1", cmd); err == nil ||
			!strings.Contains(err.Error(), "older ak") {
			t.Errorf("older supervisor accepted clearing: %s, %v", change, err)
		}
	}
}

func TestAgyUsesModelAndEffortDefaults(t *testing.T) {
	for _, tt := range []struct {
		name         string
		model        string
		agyModel     string
		reviewModel  string
		agyEffort    string
		repo         devlane.RepoConfig
		cmd          Command
		workerModel  string
		workerEffort string
		reviewM      string
		reviewE      string
	}{
		{name: "worker global", model: "gpt-x", agyModel: "agy-default", agyEffort: "low",
			cmd: Command{Harness: "agy", Review: ReviewOff}, workerModel: "agy-default", workerEffort: "low"},
		{name: "worker fallback global", model: "gpt-x",
			cmd: Command{Harness: "agy", Review: ReviewOff}, workerModel: "gpt-x", workerEffort: "high"},
		{name: "worker repo", repo: devlane.RepoConfig{Harness: "stub", Model: "repo-worker", ReasoningEffort: "medium", ReviewModel: "repo-review", ReviewReasoningEffort: "xhigh"},
			cmd: Command{Harness: "agy", Review: ReviewOn}, workerModel: "repo-worker", workerEffort: "medium",
			reviewM: "repo-review", reviewE: "xhigh"},
		{name: "review global", model: "global-worker", reviewModel: "global-review",
			cmd: Command{ReviewHarness: "agy", Review: ReviewOn}, workerModel: "global-worker", workerEffort: "high",
			reviewM: "global-review", reviewE: "max"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("AK_MODEL", tt.model)
			t.Setenv("AK_AGY_MODEL", tt.agyModel)
			t.Setenv("AK_REVIEW_MODEL", tt.reviewModel)
			t.Setenv("AK_REASONING_EFFORT", "high")
			t.Setenv("AK_AGY_REASONING_EFFORT", tt.agyEffort)
			t.Setenv("AK_REVIEW_REASONING_EFFORT", "max")
			t.Setenv("AK_REVIEW_HARNESS", "")
			e, agy := newScreenEnv(t, func(c *Config) {
				c.Harnesses[0].(*screenStub).name = "agy"
			})
			e.ad.Capability.PickModel = true
			e.ad.Capability.PickReasoningEffort = true
			agy.Capability = hooked
			agy.Capability.PickModel = true
			agy.Capability.PickReasoningEffort = true
			e.repoChecks(tt.repo)
			c := tt.cmd
			c.Task, c.Repo, c.NoChecks = "task", e.repo, true
			id, _, err := Submit(e.sv.S, e.clk.Now(), "", c)
			if err != nil {
				t.Fatal(err)
			}
			e.tick()
			workerRuns := e.ad.Launches()
			if c.Harness == "agy" {
				workerRuns = agy.Launches()
			}
			if len(workerRuns) != 1 {
				t.Fatalf("worker launches %+v", workerRuns)
			}
			r := workerRuns[0]
			if r.Spec.Model != tt.workerModel || e.lane(id).Model != tt.workerModel {
				t.Fatalf("worker model: lane %q, spec %q, want %q", e.lane(id).Model, r.Spec.Model, tt.workerModel)
			}
			if r.Spec.ReasoningEffort != tt.workerEffort || e.lane(id).ReasoningEffort != tt.workerEffort {
				t.Fatalf("worker effort: lane %q, spec %q, want %q", e.lane(id).ReasoningEffort, r.Spec.ReasoningEffort, tt.workerEffort)
			}
			if c.Review == ReviewOff {
				return
			}
			e.commit(r, "change.txt")
			e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "done"})
			e.tick()
			e.tick()
			reviews := agy.Launches()
			want := 1
			if c.Harness == "agy" {
				want++
			}
			if len(reviews) != want {
				t.Fatalf("agy launches %+v", reviews)
			}
			rv := e.lane(e.lane(id).ReviewLane)
			if rv.Harness != "agy" || rv.Model != tt.reviewM || reviews[want-1].Spec.Model != tt.reviewM ||
				rv.ReasoningEffort != tt.reviewE || reviews[want-1].Spec.ReasoningEffort != tt.reviewE {
				t.Fatalf("agy review: lane %+v, spec %+v, want model %q effort %q", rv, reviews[want-1].Spec, tt.reviewM, tt.reviewE)
			}
		})
	}
}

// TestMuseLaneWithoutReview pins that the muse review refusal applies only
// where a review will run. The reviewer falls back to the worker harness, so
// a muse dev lane with review off, or a muse report lane, must still resolve.
func TestMuseLaneWithoutReview(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	d := e.sv.defaults
	resolve := func(c Command) error {
		c.Task, c.Repo = "task", e.repo
		_, err := d.resolveCommand(e.sv.S.DB, &c)
		return err
	}
	if err := resolve(Command{Harness: "muse", Review: ReviewOff}); err != nil {
		t.Fatalf("muse dev lane with review off refused: %v", err)
	}
	if err := resolve(Command{Harness: "muse", Kind: "report"}); err != nil {
		t.Fatalf("muse report lane refused: %v", err)
	}
	if err := resolve(Command{Harness: "muse", Review: ReviewOn}); err == nil {
		t.Fatal("muse dev lane with review on and a muse reviewer accepted")
	}
	if err := resolve(Command{Harness: "muse", Review: ReviewOn, ReviewHarness: "claude-code"}); err != nil {
		t.Fatalf("muse dev lane with a claude-code reviewer refused: %v", err)
	}
	d.Env = map[string]string{"AK_REVIEW_HARNESS": "muse"}
	if err := resolve(Command{Harness: "claude-code", Review: ReviewOff}); err != nil {
		t.Fatalf("AK_REVIEW_HARNESS=muse refused a review-off lane: %v", err)
	}
	if err := resolve(Command{Harness: "claude-code", Review: ReviewOn}); err == nil {
		t.Fatal("AK_REVIEW_HARNESS=muse accepted for a review-on lane")
	}
}
