package supervisor

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// DefaultHarness is the configured global default, before a repo override.
func DefaultHarness() string { return firstOf(os.Getenv("AK_HARNESS"), "claude-code") }

type launchDefaults struct {
	Epoch   int64             `json:"epoch"`
	Harness string            `json:"harness"`
	Env     map[string]string `json:"env"`
	// WS is the lane's workspace's defaults, between the repo's and Env.
	// inWorkspace sets it on a copy, so the supervisor's own has none.
	WS store.WorkspaceDefaults `json:"-"`
	// packCap is the review round cap of a lane's pinned pack, or 0. Only
	// the supervisor's own defaults have one.
	packCap func(*store.Lane) int
}

// inWorkspace is d with workspace id's defaults. A workspace that's gone
// has none.
func (d launchDefaults) inWorkspace(q store.Q, id int64) (launchDefaults, error) {
	w, err := store.GetWorkspace(q, id)
	if errors.Is(err, store.ErrNotFound) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	d.WS = w.Defaults
	return d, nil
}

func environmentDefaults(harness string) launchDefaults {
	d := launchDefaults{Harness: firstOf(harness, DefaultHarness()), Env: make(map[string]string)}
	for _, k := range []string{
		"AK_MODEL", "AK_COPILOT_MODEL", "AK_CLAUDE_MODEL",
		"AK_REASONING_EFFORT", "AK_COPILOT_REASONING_EFFORT", "AK_CLAUDE_REASONING_EFFORT",
		"AK_REVIEW_HARNESS", "AK_REVIEW_MODEL", "AK_REVIEW_REASONING_EFFORT",
		"AK_REVIEW_MODELS", "AK_REVIEW_ROUNDS",
	} {
		d.Env[k] = os.Getenv(k)
	}
	return d
}

// submissionDefaults never imports a front end's environment into a live
// supervisor. Older leaders may not publish defaults, so leave those unset.
func submissionDefaults(q store.Q) (launchDefaults, error) {
	l, err := store.CurrentLeader(q)
	if errors.Is(err, store.ErrNotFound) || err == nil && !proc.Alive(l.PID, l.PIDStart) {
		return environmentDefaults(""), nil
	}
	if err != nil {
		return launchDefaults{}, err
	}
	value, found, err := store.MetaValue(q, store.LaunchDefaultsMeta)
	if err != nil {
		return launchDefaults{}, err
	}
	if found {
		var d launchDefaults
		if err := json.Unmarshal([]byte(value), &d); err != nil {
			return launchDefaults{}, fmt.Errorf("supervisor launch defaults: %w", err)
		}
		if d.Epoch == l.Epoch {
			return d, nil
		}
	}
	harness, err := LeaderHarness(q)
	return launchDefaults{Harness: harness}, err
}

// LeaderHarness is the running supervisor's default, or "" without one.
func LeaderHarness(q store.Q) (string, error) {
	l, err := store.CurrentLeader(q)
	if errors.Is(err, store.ErrNotFound) || err == nil && !proc.Alive(l.PID, l.PIDStart) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	names, known, err := store.LeaderHarnesses(q)
	if err != nil || !known || len(names) == 0 {
		return "", err
	}
	return names[0], nil
}

func (d launchDefaults) defaultModel(harness string) string {
	m, _ := d.envModel(harness)
	return m
}

// envModel is the model the AK_* environment names for harness, and
// SourceEnv, or "" and SourceDefault when it names none.
func (d launchDefaults) envModel(harness string) (string, string) {
	if harness == "agy" || harness == "muse" {
		return "", store.SourceDefault
	}
	key := map[string]string{"copilot": "AK_COPILOT_MODEL", "claude-code": "AK_CLAUDE_MODEL"}[harness]
	return pick(layer{d.Env[key], store.SourceEnv}, layer{d.Env["AK_MODEL"], store.SourceEnv})
}

func (d launchDefaults) envEffort(harness string) (string, string) {
	if harness == "agy" || harness == "muse" {
		return "", store.SourceDefault
	}
	key := map[string]string{"copilot": "AK_COPILOT_REASONING_EFFORT", "claude-code": "AK_CLAUDE_REASONING_EFFORT"}[harness]
	return pick(layer{d.Env[key], store.SourceEnv}, layer{d.Env["AK_REASONING_EFFORT"], store.SourceEnv})
}

// LaunchValue shows a launch setting and where it came from: "opus [repo]",
// or "(harness default)" when the kernel passed none.
func LaunchValue(value, source string) string {
	if value == "" {
		return "(harness default)"
	}
	return value + " [" + firstOf(source, "unrecorded") + "]"
}

// runSource is where a run's value came from, given the source its lane
// recorded. A lane made before sources were recorded holds the value it
// launches with, so a set one counts as the lane's.
func runSource(value, laneSource string) string {
	switch {
	case laneSource != "":
		return laneSource
	case value == "":
		return store.SourceDefault
	}
	return store.SourceLane
}

// layer is one place a launch setting can be set, and its store.Source*.
type layer struct{ value, source string }

// pick is the first layer with a value, or "" and SourceDefault.
func pick(layers ...layer) (string, string) {
	for _, l := range layers {
		if l.value != "" {
			return l.value, l.source
		}
	}
	return "", store.SourceDefault
}

// resolveLaunch fills c's harness, model and effort from the repo, the
// workspace and the environment where c leaves them unset, and records where
// each came from.
func (d launchDefaults) resolveLaunch(c *Command, rc devlane.RepoConfig) {
	c.Harness = firstOf(c.Harness, firstOf(rc.Harness, firstOf(d.WS.Harness, d.Harness)))
	if c.Harness == "agy" || c.Harness == "muse" {
		// agy and muse pick their own, and a set value is refused later.
		_, c.ModelSource = pick(layer{c.Model, store.SourceLane})
		_, c.EffortSource = pick(layer{c.ReasoningEffort, store.SourceLane})
		return
	}
	model, modelSource := d.envModel(c.Harness)
	c.Model, c.ModelSource = pick(layer{c.Model, store.SourceLane}, layer{rc.Model, store.SourceRepo},
		layer{d.WS.Model, store.SourceWorkspace}, layer{model, modelSource})
	effort, effortSource := d.envEffort(c.Harness)
	c.ReasoningEffort, c.EffortSource = pick(layer{c.ReasoningEffort, store.SourceLane},
		layer{rc.ReasoningEffort, store.SourceRepo}, layer{d.WS.ReasoningEffort, store.SourceWorkspace},
		layer{effort, effortSource})
}

// resolveCommand also returns the active or explicitly selected reviewers.
// It takes c's workspace's defaults.
func (d launchDefaults) resolveCommand(q store.Q, c *Command) ([]store.ReviewModel, error) {
	d, err := d.inWorkspace(q, c.WorkspaceID)
	if err != nil {
		return nil, err
	}
	c.Harness = strings.TrimSpace(c.Harness)
	root, err := devlane.RepoRoot(c.Repo)
	if err != nil {
		root = c.Repo // the submit path reports an invalid checkout
	}
	rc, err := devlane.LoadRepoConfig(q, root)
	if err != nil {
		return nil, err
	}
	checkReview := hasReviewer(*c) || (c.Kind == "" || c.Kind == lane.KindDev) &&
		c.Review != ReviewOff && (c.Review == ReviewOn || rc.ReviewOn())
	d.resolveLaunch(c, rc)
	if err := ValidateHarnessModel(c.Harness, c.Model); err != nil {
		return nil, err
	}
	if err := ValidateHarnessEffort(c.Harness, c.ReasoningEffort); err != nil {
		return nil, err
	}
	c.ReviewHarness, c.ReviewModel, _ = d.resolveReview(c.ReviewHarness, c.ReviewModel, rc, c.Harness)
	c.ReviewReasoningEffort, _ = d.resolveReviewEffort(c.ReviewReasoningEffort, rc, c.ReviewHarness)
	models, _, _, err := d.reviewRotation(&store.Lane{ReviewHarness: c.ReviewHarness, ReviewModel: c.ReviewModel,
		ReviewReasoningEffort: c.ReviewReasoningEffort,
		ReviewCycle:           store.ReviewCycle{Models: c.ReviewModels, Rounds: c.ReviewRounds}}, rc, c.Harness)
	if err != nil || !checkReview {
		return nil, err
	}
	if err := validateReviewers(models); err != nil {
		return nil, err
	}
	return models, nil
}

// resolveReviewEffort is a reviewer's effort and where it came from.
func (d launchDefaults) resolveReviewEffort(effort string, rc devlane.RepoConfig, harness string) (string, string) {
	if effort != "" || harness == "agy" || harness == "muse" {
		return pick(layer{effort, store.SourceLane})
	}
	env, envSource := d.envEffort(harness)
	return pick(layer{rc.ReviewReasoningEffort, store.SourceRepo},
		layer{d.WS.ReviewReasoningEffort, store.SourceWorkspace},
		layer{d.Env["AK_REVIEW_REASONING_EFFORT"], store.SourceEnv}, layer{env, envSource})
}

// resolveReview is a reviewer's harness and model, and where the model came
// from.
func (d launchDefaults) resolveReview(harness, model string, rc devlane.RepoConfig, workerHarness string) (string, string, string) {
	harness = firstOf(harness, firstOf(rc.ReviewHarness, firstOf(d.WS.ReviewHarness,
		firstOf(d.Env["AK_REVIEW_HARNESS"], workerHarness))))
	if model != "" || harness == "agy" || harness == "muse" {
		model, source := pick(layer{model, store.SourceLane})
		return harness, model, source
	}
	env, envSource := d.envModel(harness)
	model, source := pick(layer{rc.ReviewModel, store.SourceRepo}, layer{d.WS.ReviewModel, store.SourceWorkspace},
		layer{d.Env["AK_REVIEW_MODEL"], store.SourceEnv}, layer{env, envSource})
	return harness, model, source
}

// ValidateReviewHarness refuses a reviewer harness that cannot load the
// factory skills pack, so review lanes are not refused later at launch.
func ValidateReviewHarness(harness string) error {
	if harness == "muse" {
		return fmt.Errorf("review_harness muse can't review yet (the muse harness can't load the factory skills pack); use copilot or claude-code, or turn review off")
	}
	return nil
}

// validateReviewers refuses a resolved rotation with a reviewer that can't
// review. Callers run it only where a review will actually start, because the
// reviewer falls back to the worker harness and a muse worker with review off
// must still launch.
func validateReviewers(models []store.ReviewModel) error {
	for _, m := range models {
		if err := ValidateReviewHarness(m.Harness); err != nil {
			return err
		}
	}
	return nil
}

// ValidateHarnessModel checks public harness settings without rewriting model IDs.
func ValidateHarnessModel(harness, model string) error {
	switch harness {
	case "", "claude-code", "copilot":
	case "agy", "muse":
		if model != "" {
			return fmt.Errorf("harness %s can't pick a model, so drop model %q or choose copilot or claude-code", harness, model)
		}
	default:
		if !harnessRe.MatchString(harness) {
			return fmt.Errorf("bad harness %q", harness)
		}
	}
	return nil
}

// ValidateHarnessEffort leaves supported harnesses to validate their own levels.
func ValidateHarnessEffort(harness, effort string) error {
	if (harness == "agy" || harness == "muse") && effort != "" {
		return fmt.Errorf("harness %s can't pick reasoning effort, so drop reasoning_effort %q or choose copilot or claude-code", harness, effort)
	}
	return nil
}
