package devlane

import (
	"slices"
)

// HeadChecks is how CI stands at one head: CIPass, CIFail or CIPending, and
// the names of the checks that fail.
type HeadChecks struct {
	State   string
	Failing []string
}

// HeadCI reads CI at head from st, a read of the PR: every workflow run,
// check run and status on head, whichever PRs a run lists, since GitHub may
// list none on a fork's run. Any failure makes it CIFail. Else anything
// still running, or a required check that hasn't passed, makes it
// CIPending. Else it is CIPass, which a head with no checks at all is too.
// Skipped, cancelled and neutral results say nothing either way. When st
// couldn't read the base's required checks, only what reported counts. A
// read of another head or of a PR that isn't open says nothing yet, so it
// is CIPending.
//
// Unlike the follow poller's view (factsOf), this doesn't need a run that
// names the PR: it gates a review of someone else's PR, not a merge.
func HeadCI(st *PRStatus, head string) HeadChecks {
	if st.State != "OPEN" || head == "" || st.Head != head {
		return HeadChecks{State: CIPending}
	}
	var failing []string
	pending := false
	note := func(name, result string) {
		switch result {
		case CIFail:
			failing = append(failing, name)
		case CIPending:
			pending = true
		}
	}
	for _, r := range st.Runs {
		note(r.Name, r.Result)
	}
	passed := map[string][]CICheck{}
	for _, c := range st.Checks {
		if c.Result == CIPass {
			passed[c.Name] = append(passed[c.Name], c)
		}
		// A workflow run already counts its jobs' check runs.
		if c.App != ActionsApp {
			note(c.Name, c.Result)
		}
	}
	for _, r := range st.Required {
		if !slices.ContainsFunc(passed[r.Context], func(c CICheck) bool { return r.AppID <= 0 || c.AppID == r.AppID }) {
			pending = true
		}
	}
	switch {
	case len(failing) > 0:
		slices.Sort(failing)
		return HeadChecks{State: CIFail, Failing: slices.Compact(failing)}
	case pending:
		return HeadChecks{State: CIPending}
	}
	return HeadChecks{State: CIPass}
}
