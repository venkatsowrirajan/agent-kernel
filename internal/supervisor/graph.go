package supervisor

import (
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// packGraph is the skill graph in pack version (tag@sha). ok is false when
// version names no pack, or its pack has no graph the kernel can read. A
// graph it ignores, or can't read, is logged once per pack.
func (sv *Supervisor) packGraph(version string) (skills.Graph, bool) {
	g, ok, err := LaneGraph(sv.cfg.Home, version)
	switch {
	case err != nil:
		sv.logGraphOnce(version, "can't read the skill graph, so the kernel ignores it: %v", err)
	case !ok && g.Version != 0:
		sv.logGraphOnce(version, "ignoring skill graph version %d: this kernel reads version %d", g.Version, skills.GraphVersion)
	}
	return g, ok
}

// LaneGraph is the skill graph in pack version (tag@sha), the version a
// lane recorded at its first launch, read from its clone under home. ok is
// false when version names no pack, or its pack has no graph the kernel
// reads: none, or a version it doesn't know, which g.Version then names.
func LaneGraph(home, version string) (g skills.Graph, ok bool, err error) {
	tag, sha, ok := skills.ParseVersion(version)
	if !ok {
		return skills.Graph{}, false, nil
	}
	return skills.ReadGraph(skills.Dir(home, skills.Pin{Tag: tag, SHA: sha}))
}

// ReviewRoundCap is the review round cap the supervisor gives lane l, with
// the rounds the captain added, as reviewRoundLimit works it out from the
// running supervisor's published defaults.
func ReviewRoundCap(q store.Q, home string, l *store.Lane) (int, error) {
	d, err := submissionDefaults(q)
	if err != nil {
		return 0, err
	}
	rc, err := devlane.LoadRepoConfig(q, l.Repo)
	if err != nil {
		return 0, err
	}
	d.packCap = func(l *store.Lane) int {
		g, ok, _ := LaneGraph(home, l.Skills)
		if !ok {
			return 0
		}
		return ReviewLoopCap(g, ReviewState(l))
	}
	n, _, err := d.reviewRoundLimit(l, rc)
	return n, err
}

// packCap is the review round cap in the graph of the pack l recorded at
// its first launch, for l's state, or 0.
func (sv *Supervisor) packCap(l *store.Lane) int {
	g, ok := sv.packGraph(l.Skills)
	if !ok {
		return 0
	}
	return ReviewLoopCap(g, ReviewState(l))
}

// ReviewState is the lane state l's review rounds count against: delivered
// once l has a PR, else undelivered.
func ReviewState(l *store.Lane) skills.LaneState {
	if l.PRURL != "" {
		return skills.Delivered
	}
	return skills.Undelivered
}

// ReviewLoopCap is g's cap on review rounds in lane state st: the limit of
// review's changes move for st, else graph.limit, else 0. Findings rounds on
// a PR count against the delivered move's cap. follow_rounds still caps CI,
// conflict and human-comment rounds.
func ReviewLoopCap(g skills.Graph, st skills.LaneState) int {
	limit, _, _ := g.LoopCap("review", worker.VerdictChanges, st)
	return limit
}

// logGraphOnce logs a note about pack version's graph the first time it
// comes up.
func (sv *Supervisor) logGraphOnce(version, format string, args ...any) {
	msg := "skills " + skills.Short(version) + ": " + fmt.Sprintf(format, args...)
	sv.graphMu.Lock()
	seen := sv.graphLogged[msg]
	sv.graphLogged[msg] = true
	sv.graphMu.Unlock()
	if !seen {
		sv.logf("%s", msg)
	}
}

// checkGraphStart compares the skill a dev lane's run after a review starts
// with, from Starts, with the move pack version's graph takes when review
// asks for changes: implement before delivery, pr-fix in a follow round. A
// mismatch is logged once per pack and lane state. The kernel's Starts
// still picks the skill.
func (sv *Supervisor) checkGraphStart(version string, l *store.Lane, start string) {
	var st skills.LaneState
	switch skills.StartContext(l) {
	case skills.StartFollow:
		st = skills.Delivered
	case skills.StartDev:
		if len(l.ReviewCycle.History) == 0 {
			return
		}
		st = skills.Undelivered
	default:
		return
	}
	g, ok := sv.packGraph(version)
	if !ok {
		return
	}
	for _, m := range g.Next("review", worker.VerdictChanges, st) {
		if m.Default && m.To != start {
			sv.logGraphOnce(version, "the skill graph's default move for review changes when %s is %s, but the kernel starts the run with %s",
				st, m.To, start)
		}
	}
}
