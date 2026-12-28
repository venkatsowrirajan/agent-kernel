package supervisor

import (
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// packGraph is the skill graph in pack version (tag@sha). ok is false when
// version names no pack, or its pack has no graph the kernel can read. A
// graph it ignores, or can't read, is logged once per pack.
func (sv *Supervisor) packGraph(version string) (skills.Graph, bool) {
	tag, sha, ok := skills.ParseVersion(version)
	if !ok {
		return skills.Graph{}, false
	}
	g, ok, err := skills.ReadGraph(skills.Dir(sv.cfg.Home, skills.Pin{Tag: tag, SHA: sha}))
	switch {
	case err != nil:
		sv.logGraphOnce(version, "can't read the skill graph, so the kernel ignores it: %v", err)
	case !ok && g.Version != 0:
		sv.logGraphOnce(version, "ignoring skill graph version %d: this kernel reads version %d", g.Version, skills.GraphVersion)
	}
	return g, ok
}

// packCap is the loop cap in the graph of the pack l recorded at its first
// launch, or 0.
func (sv *Supervisor) packCap(l *store.Lane) int {
	g, ok := sv.packGraph(l.Skills)
	if !ok {
		return 0
	}
	limit, _, _ := g.Cap()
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
