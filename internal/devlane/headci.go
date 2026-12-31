package devlane

import "slices"

// HeadChecks is how CI stands at one head: CIPass, CIFail or CIPending, and
// the names of the checks that fail.
type HeadChecks struct {
	State   string
	Failing []string
}

// HeadCI reads CI at head from st, a read of the PR: every workflow run,
// check run and status on head, whichever PRs a run lists, since GitHub may
// list none on a fork's run. Any failure makes it CIFail, except a run
// GitHub failed before any step ran (NotRun), which is CIPending. Else
// anything still running, or a required check that hasn't passed, makes it
// CIPending. Else it is CIPass, which a head with no checks at all is too.
// Skipped, cancelled and neutral results say nothing either way, except
// that a head where they are all that reported is CIPending, and so is one
// with a cancelled workflow run, or a cancelled check run from another CI
// app, unless a run of the same workflow or a check of the same name
// passed on it. Either way its tests never ran, and an unrelated pass, such
// as a docs workflow or a CLA status, can't stand for them. When st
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
	pending, passed, other := false, false, false
	note := func(name, result string) {
		switch result {
		case CIFail:
			failing = append(failing, name)
		case CIPending:
			pending = true
		case CIPass:
			passed = true
		case CIOther:
			other = true
		}
	}
	ranOK := map[string]bool{}
	for _, r := range st.Runs {
		if r.Result == CIFail && r.NotRun {
			// GitHub failed it before any step ran: nothing was tested yet,
			// as the merge gate counts it.
			pending = true
			continue
		}
		note(r.Name, r.Result)
		if r.Result == CIPass {
			ranOK[r.Name] = true
		}
	}
	for _, r := range st.Runs {
		if r.Cancelled && !ranOK[r.Name] {
			pending = true
		}
	}
	passes := map[string][]CICheck{}
	for _, c := range st.Checks {
		if c.Result == CIPass {
			passes[c.Name] = append(passes[c.Name], c)
		}
		// A workflow run already counts its jobs' check runs.
		if c.App != ActionsApp {
			note(c.Name, c.Result)
		}
	}
	// A cancelled check run from another CI app holds the head the same
	// way, unless a check of that name passed. An Actions job's is left to
	// its workflow run.
	for _, c := range st.Checks {
		if c.Cancelled && c.App != ActionsApp && len(passes[c.Name]) == 0 {
			pending = true
		}
	}
	for _, r := range st.Required {
		if !slices.ContainsFunc(passes[r.Context], func(c CICheck) bool { return r.AppID <= 0 || c.AppID == r.AppID }) {
			pending = true
		}
	}
	switch {
	case len(failing) > 0:
		slices.Sort(failing)
		return HeadChecks{State: CIFail, Failing: slices.Compact(failing)}
	case pending, other && !passed:
		return HeadChecks{State: CIPending}
	}
	return HeadChecks{State: CIPass}
}
