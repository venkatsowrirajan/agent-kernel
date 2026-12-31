package devlane

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestHeadCI(t *testing.T) {
	const head = revHead
	open := func(runs []CIRun, checks []CICheck, req ...RequiredCheck) *PRStatus {
		return &PRStatus{State: "OPEN", Head: head, Runs: runs, Checks: checks, Required: req, RequiredKnown: true}
	}
	for _, c := range []struct {
		name    string
		st      *PRStatus
		want    string
		failing []string
	}{
		{"no checks is green", open(nil, nil), CIPass, nil},
		{"passing run and status", open([]CIRun{{Name: "ci", Event: "pull_request", Result: CIPass}},
			[]CICheck{{Name: "lint", Result: CIPass}}), CIPass, nil},
		// GitHub may list no PR on a fork's run: it still counts.
		{"fork run with no PR listed fails", open([]CIRun{{Name: "ci", Event: "pull_request", Result: CIFail}}, nil),
			CIFail, []string{"ci"}},
		{"push run counts too", open([]CIRun{{Name: "build", Event: "push", Branch: "x", Result: CIPending}}, nil),
			CIPending, nil},
		{"pending status", open(nil, []CICheck{{Name: "ext", Result: CIPending}}), CIPending, nil},
		{"skipped and cancelled next to a pass say nothing", open([]CIRun{{Name: "docs", Result: CIOther}, {Name: "ci", Result: CIPass}},
			[]CICheck{{Name: "opt", App: "x", Result: CIOther}}), CIPass, nil},
		// Tests that never ran don't make a head green.
		{"only cancelled or skipped is pending", open([]CIRun{{Name: "ci", Result: CIOther}},
			[]CICheck{{Name: "opt", App: "x", Result: CIOther}, {Name: "test", App: ActionsApp, Result: CIOther}}), CIPending, nil},
		// An Actions job's check run is its workflow run's: the run decides.
		{"actions job check run left to its run", open([]CIRun{{Name: "ci", Result: CIPass}},
			[]CICheck{{Name: "test", App: ActionsApp, Result: CIFail}}), CIPass, nil},
		{"failure beats pending, names sorted once", open(
			[]CIRun{{Name: "zeta", Result: CIFail}, {Name: "ci", Result: CIPending}, {Name: "zeta", Result: CIFail}},
			[]CICheck{{Name: "alpha", Result: CIFail}}), CIFail, []string{"alpha", "zeta"}},
		// A cancelled test run holds the head whatever else passed, so a
		// docs workflow or a CLA status can't stand for the tests.
		{"cancelled run with an unrelated pass", open(
			[]CIRun{{Name: "ci", Result: CIOther, Cancelled: true}, {Name: "docs", Result: CIPass}},
			[]CICheck{{Name: "cla", Result: CIPass}}), CIPending, nil},
		{"cancelled run then a passing rerun of it", open(
			[]CIRun{{ID: 1, Name: "ci", Result: CIOther, Cancelled: true}, {ID: 2, Name: "ci", Result: CIPass}}, nil), CIPass, nil},
		// The same holds for a check run from another CI app.
		{"cancelled check run with an unrelated pass", open([]CIRun{{Name: "Docs", Result: CIPass}},
			[]CICheck{{Name: "buildkite/tests", App: "buildkite", Result: CIOther, Cancelled: true}}), CIPending, nil},
		{"cancelled check run then a passing one", open([]CIRun{{Name: "Docs", Result: CIPass}},
			[]CICheck{{Name: "buildkite/tests", App: "buildkite", Result: CIOther, Cancelled: true},
				{Name: "buildkite/tests", App: "buildkite", Result: CIPass}}), CIPass, nil},
		// An Actions job's cancelled check run is left to its workflow run.
		{"cancelled actions job next to its passing run", open([]CIRun{{Name: "ci", Result: CIPass}},
			[]CICheck{{Name: "test", App: ActionsApp, Result: CIOther, Cancelled: true}}), CIPass, nil},
		// A run GitHub failed before any step ran, such as on a lost
		// runner, hasn't tested anything: pending, as the merge gate counts it.
		{"run failed before any step ran", open([]CIRun{{Name: "ci", Result: CIFail, NotRun: true}}, nil), CIPending, nil},
		{"required check not yet reported", open(nil, nil, RequiredCheck{Context: "build"}), CIPending, nil},
		{"required check from the wrong app", open(nil, []CICheck{{Name: "build", AppID: 9, App: "x", Result: CIPass}},
			RequiredCheck{Context: "build", AppID: 7}), CIPending, nil},
		{"required check passed", open(nil, []CICheck{{Name: "build", AppID: 7, App: "x", Result: CIPass}},
			RequiredCheck{Context: "build", AppID: 7}), CIPass, nil},
		{"another head says nothing yet", &PRStatus{State: "OPEN", Head: revBase}, CIPending, nil},
		{"a closed PR says nothing yet", &PRStatus{State: "CLOSED", Head: head}, CIPending, nil},
	} {
		got := HeadCI(c.st, head)
		if got.State != c.want || !slices.Equal(got.Failing, c.failing) {
			t.Errorf("%s: %+v, want %s %v", c.name, got, c.want, c.failing)
		}
	}
}

// A fork run waiting for a maintainer's approval reads as pending, so the
// Approve it gates waits. A check run another app marks action_required
// stays other: it mustn't hold a head's CI green forever.
func TestActionRequired(t *testing.T) {
	each := func(body string) func(string, string, func(json.RawMessage) error) error {
		return func(_, _ string, add func(json.RawMessage) error) error { return add(json.RawMessage(body)) }
	}
	var runs []CIRun
	if err := workflowRuns(each(`{"id":1,"name":"ci","status":"completed","conclusion":"action_required"}`), "repos/o/r", revHead,
		func(r CIRun) { runs = append(runs, r) }); err != nil || len(runs) != 1 || runs[0].Result != CIPending {
		t.Fatalf("workflow run: %+v %v, want pending", runs, err)
	}
	runs = nil
	if err := workflowRuns(each(`{"id":2,"name":"ci","status":"completed","conclusion":"cancelled"}`), "repos/o/r", revHead,
		func(r CIRun) { runs = append(runs, r) }); err != nil || len(runs) != 1 || !runs[0].Cancelled || runs[0].Result != CIOther {
		t.Fatalf("cancelled workflow run: %+v %v", runs, err)
	}
	var checks []CICheck
	if err := checkRuns(each(`{"name":"vendor","status":"completed","conclusion":"action_required","app":"x"}`), "repos/o/r", revHead,
		func(c CICheck) { checks = append(checks, c) }); err != nil || len(checks) != 1 || checks[0].Result != CIOther {
		t.Fatalf("check run: %+v %v, want other", checks, err)
	}
	checks = nil
	if err := checkRuns(each(`{"name":"buildkite/tests","status":"completed","conclusion":"cancelled","app":"buildkite"}`), "repos/o/r", revHead,
		func(c CICheck) { checks = append(checks, c) }); err != nil || len(checks) != 1 || !checks[0].Cancelled || checks[0].Result != CIOther {
		t.Fatalf("cancelled check run: %+v %v", checks, err)
	}
}
