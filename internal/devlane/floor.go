package devlane

import "fmt"

// FloorGap is one way a repo's settings fall below the quality floor: every
// dev lane reviewed, and checks that exist and can run. Fix says how to raise
// it, as an ak checks command where one does.
type FloorGap struct {
	Reason string `json:"reason"`
	Fix    string `json:"fix"`
}

// FloorGaps reports how the settings rc of the repo checked out at dir fall
// below the quality floor, judging a lane that has no settings of its own by
// what Resolve picks for it. Tools are looked up on this process's PATH.
//
// The kernel holds part of the floor: review is on unless turned off, a lane
// with no checks parks before it delivers, and a check whose tool is missing
// fails. Turning review or checks off for the repo still works, below it.
func FloorGaps(rc RepoConfig, dir string) []FloorGap {
	cmd := "ak checks -repo " + ShellQuote(dir)
	set := cmd + " -set CMD"
	var gaps []FloorGap
	p := Resolve(rc, LaneChecks{}, dir)
	if !p.Review {
		gaps = append(gaps, FloorGap{"review is turned off for this repo's lanes, where it is on by default", cmd + " -review on"})
	}
	switch {
	case rc.NoChecks:
		fix := set
		on := rc
		on.NoChecks = false
		if len(Resolve(on, LaneChecks{}, dir).Checks) > 0 {
			fix = cmd + " -auto"
		}
		gaps = append(gaps, FloorGap{"checks are turned off for this repo", fix})
	case len(p.Checks) == 0:
		gaps = append(gaps, FloorGap{"no checks are saved and none are detected in the checkout, so each lane parks to ask before it delivers", set})
	}
	// -set replaces the whole list, so it is offered for a missing tool only
	// when no other check would still run.
	pathFix := func(tool string, others bool) string {
		if others {
			return "put " + tool + " on the supervisor's PATH"
		}
		return "put " + tool + " on the supervisor's PATH, or " + set
	}
	missing := map[string]bool{}
	for _, m := range p.Missing {
		for _, c := range m.Commands {
			missing[c] = true
		}
	}
	for _, m := range p.Missing {
		gaps = append(gaps, FloorGap{m.Note(), pathFix(m.Tool, len(missing) < len(p.Checks))})
	}
	if !rc.NoChecks {
		missing := make([]string, len(rc.Checks))
		working := false
		for i, c := range rc.Checks {
			missing[i] = missingProgram(c)
			working = working || missing[i] == ""
		}
		for i, c := range rc.Checks {
			if t := missing[i]; t != "" {
				gaps = append(gaps, FloorGap{fmt.Sprintf("check `%s` can't run: %s is not on PATH, so the checks fail", c, t),
					pathFix(t, working)})
			}
		}
	}
	return gaps
}
