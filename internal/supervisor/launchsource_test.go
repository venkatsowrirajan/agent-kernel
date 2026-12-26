package supervisor

import (
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// wantLaunch checks the launch lane id's current run recorded.
func (e *env) wantLaunch(id, model, modelSource, effort, effortSource string) {
	e.t.Helper()
	r := e.run(e.lane(id).CurrentRunID)
	if r.Model != model || r.ModelSource != modelSource || r.Effort != effort || r.EffortSource != effortSource {
		e.t.Fatalf("lane %s run %d launched model %q [%s] effort %q [%s], want %q [%s] %q [%s]", id, r.ID,
			r.Model, r.ModelSource, r.Effort, r.EffortSource, model, modelSource, effort, effortSource)
	}
}

// Each run records the model and effort it launched with and the layer each
// came from: the lane, the repo, the environment, or nothing set.
func TestRunRecordsLaunchSource(t *testing.T) {
	// TestMain clears AK_*.
	t.Setenv("AK_MODEL", "env-model")
	t.Setenv("AK_REASONING_EFFORT", "low")
	caps := hooked
	caps.PickModel, caps.PickReasoningEffort = true, true
	e := newEnv(t, caps, nil)
	launch := func(c Command, n int) string {
		t.Helper()
		c.Task, c.Repo = "task", e.repo
		id, _, err := Submit(e.sv.S, e.clk.Now(), "", c)
		if err != nil {
			t.Fatal(err)
		}
		e.tick()
		e.launches(n)
		return id
	}
	env := launch(Command{}, 1)
	e.wantLaunch(env, "env-model", store.SourceEnv, "low", store.SourceEnv)
	if !e.audited(env, "launch", "model env-model [env], effort low [env]") {
		t.Fatal("launch audit lacks the resolved model and effort")
	}
	e.repoChecks(devlane.RepoConfig{Model: "repo-model"})
	repo := launch(Command{}, 2)
	e.wantLaunch(repo, "repo-model", store.SourceRepo, "low", store.SourceEnv)
	lane := launch(Command{Model: "lane-model", ReasoningEffort: "high"}, 3)
	e.wantLaunch(lane, "lane-model", store.SourceLane, "high", store.SourceLane)

	// A relaunch under another environment keeps what the lane recorded.
	t.Setenv("AK_REASONING_EFFORT", "max")
	e.reopen()
	e.send(CmdCancel, repo, Command{})
	e.send(CmdRetry, repo, Command{})
	e.launches(4)
	e.wantLaunch(repo, "repo-model", store.SourceRepo, "low", store.SourceEnv)
}

// With nothing set the harness picks, and the run says so rather than
// guessing a name.
func TestRunRecordsHarnessDefault(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	id := e.submit("task")
	e.tick()
	e.launches(1)
	e.wantLaunch(id, "", store.SourceDefault, "", store.SourceDefault)
	if !e.audited(id, "launch", "model (harness default), effort (harness default)") {
		t.Fatal("launch audit lacks the harness default")
	}
}

// A lane made before sources were recorded counts a set value as its own.
func TestRunSourceOfOlderLane(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ value, lane, want string }{
		{"", "", store.SourceDefault},
		{"m", "", store.SourceLane},
		{"m", store.SourceRepo, store.SourceRepo},
	} {
		if got := runSource(c.value, c.lane); got != c.want {
			t.Errorf("runSource(%q, %q) = %q, want %q", c.value, c.lane, got, c.want)
		}
	}
}

// A judge's model is the repo's judge config's when it names one, and else
// the kernel's own default, which it knows by name.
func TestJudgeModelSource(t *testing.T) {
	t.Parallel()
	j := &devlane.JudgeConfig{}
	if j.ModelFromRepo("review_done", devlane.TierCheap) {
		t.Fatal("the built-in default counted as the repo's")
	}
	j.Models.Strong = "repo-strong"
	if j.ModelFromRepo("review_done", devlane.TierCheap) || !j.ModelFromRepo("review_done", devlane.TierStrong) {
		t.Fatal("repo judge models misread")
	}
}
