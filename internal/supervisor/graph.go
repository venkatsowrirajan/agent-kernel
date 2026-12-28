package supervisor

import (
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// laneGraph is the skill graph in the pack l recorded at its first launch.
// ok is false when l has no pack, or its pack has no graph the kernel can
// read. A graph it ignores, or can't read, is logged once per pack.
func (sv *Supervisor) laneGraph(l *store.Lane) (skills.Graph, bool) {
	tag, sha, ok := skills.ParseVersion(l.Skills)
	if !ok {
		return skills.Graph{}, false
	}
	g, ok, err := skills.ReadGraph(skills.Dir(sv.cfg.Home, skills.Pin{Tag: tag, SHA: sha}))
	switch {
	case err != nil:
		sv.logGraphOnce(l.Skills, "can't read the skill graph, so the kernel ignores it: %v", err)
	case !ok && g.Version != 0:
		sv.logGraphOnce(l.Skills, "ignoring skill graph version %d: this kernel reads version %d", g.Version, skills.GraphVersion)
	}
	return g, ok
}

// packCap is the loop cap of l's pack graph, or 0.
func (sv *Supervisor) packCap(l *store.Lane) int {
	g, ok := sv.laneGraph(l)
	if !ok {
		return 0
	}
	limit, _, _ := g.Cap()
	return limit
}

// logGraphOnce logs a note about pack version's graph the first time it
// comes up.
func (sv *Supervisor) logGraphOnce(version, format string, args ...any) {
	sv.graphMu.Lock()
	seen := sv.graphLogged[version+"\x00"+format]
	sv.graphLogged[version+"\x00"+format] = true
	sv.graphMu.Unlock()
	if !seen {
		sv.logf("skills %s: "+format, append([]any{skills.Short(version)}, args...)...)
	}
}
