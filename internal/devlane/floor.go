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
// Nothing is enforced: it is for reporting before the floor is.
func FloorGaps(rc RepoConfig, dir string) []FloorGap {
	cmd := "ak checks -repo " + ShellQuote(dir)
	set := cmd + " -set CMD"
	var gaps []FloorGap
	p := Resolve(rc, LaneChecks{}, dir)
	if !p.Review {
		gaps = append(gaps, FloorGap{"review is off for this repo's lanes", cmd + " -review on"})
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
		gaps = append(gaps, FloorGap{"no checks are saved and none are detected in the checkout", set})
	}
	for _, n := range p.Notes {
		gaps = append(gaps, FloorGap{n, "put the tool on the supervisor's PATH, or " + set})
	}
	if !rc.NoChecks {
		for _, c := range rc.Checks {
			if t := missingProgram(c); t != "" {
				gaps = append(gaps, FloorGap{fmt.Sprintf("check `%s` can't run: %s is not on PATH", c, t),
					"put " + t + " on the supervisor's PATH, or " + set})
			}
		}
	}
	return gaps
}
