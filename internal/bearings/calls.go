package bearings

import (
	"fmt"
	"sort"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// memoryScope is what a repo filter keeps of workspace notes, the workspace
// a scoped read is limited to, and the workspaces' names.
type memoryScope struct {
	names map[int64]string
	keep  map[int64]bool // workspaces the filtered repo is homed in or its lanes run in
	ws    *int64         // the workspace a scoped read is limited to, nil for every one
}

// keeps says whether a repo filter on repo keeps a note or memory_budget item
// of this scope: the user's, that repo's, or a kept workspace's.
func (s memoryScope) keeps(scope, noteRepo, repo string, ws int64) bool {
	switch scope {
	case memory.User:
		return true
	case memory.Workspace:
		return ws != 0 && s.keep[ws]
	}
	return noteRepo == repo
}

// shows says whether a read scoped to one workspace shows a note or
// memory_budget item of this scope: any but another workspace's.
func (s memoryScope) shows(scope string, ws int64) bool {
	return !s.scoped() || scope != memory.Workspace || ws == *s.ws
}

// scoped says the read is limited to the workspace s.ws.
func (s memoryScope) scoped() bool {
	return s.ws != nil && *s.ws != supervisor.AnyWorkspace
}

// projectMemory lists unreviewed notes. A read scoped to a workspace, whose
// lanes holds only that workspace's lanes, leaves out another workspace's
// notes and any other note from a lane outside it. A note with no lane and
// no workspace shows in every workspace.
func projectMemory(q store.Q, b *Report, lanes map[string]*store.Lane, repo string, scope memoryScope) error {
	notes, err := store.ListMemory(q, store.MemoryFilter{Statuses: []string{memory.Active, memory.Unreviewed}})
	if err != nil {
		return err
	}
	// Use the memory subsystem's exact normalization, not model guesses about
	// similar meanings. Active notes participate in duplicate detection too.
	type key struct {
		scope, repo, norm string
		ws                int64
	}
	duplicates := map[key][]int64{}
	noteRepos := map[string]bool{repo: true}
	for _, l := range lanes {
		noteRepos[repoKey(l)] = true
	}
	for _, m := range notes {
		k := key{m.Scope, m.Repo, memory.Normalize(m.Text), m.WorkspaceID}
		duplicates[k] = append(duplicates[k], m.ID)
	}
	for _, m := range notes {
		if m.Status != memory.Unreviewed {
			continue
		}
		if repo != "" && (m.Scope == memory.Workspace && !scope.keeps(m.Scope, m.Repo, repo, m.WorkspaceID) ||
			m.Scope != memory.Workspace && !noteRepos[m.Repo]) {
			continue
		}
		// A workspace note says its workspace. Any other note from a lane
		// follows that lane.
		if !scope.shows(m.Scope, m.WorkspaceID) ||
			scope.scoped() && m.Scope != memory.Workspace && m.LaneID != "" && lanes[m.LaneID] == nil {
			continue
		}
		it := Item{Lane: m.LaneID, Repo: m.Repo, Title: "Unreviewed memory note",
			RepoURL: repoURL(m.Repo), Kind: "memory", Text: m.Text, Note: m.ID, At: m.CreatedAt, WorkerWords: true}
		if l := lanes[m.LaneID]; l != nil {
			it = baseItem(l)
			it.Repo = m.Repo
			it.Kind, it.Text, it.Note, it.At, it.WorkerWords = "memory", m.Text, m.ID, m.CreatedAt, true
		}
		if m.Scope == memory.Workspace {
			it.Workspace = scope.names[m.WorkspaceID]
		}
		for _, id := range duplicates[key{m.Scope, m.Repo, memory.Normalize(m.Text), m.WorkspaceID}] {
			if id != m.ID {
				it.DuplicateOf = append(it.DuplicateOf, id)
			}
		}
		it.Options = []string{"confirm_memory", "forget_memory", "leave unreviewed"}
		it.Recommendation = "Review this note before keeping it for future workers."
		if len(it.DuplicateOf) > 0 {
			it.Recommendation = "Compare with the matching notes and keep only one."
		}
		b.YourCall = append(b.YourCall, it)
	}
	return nil
}

func projectLanded(q store.Q, b *Report, lanes map[string]*store.Lane) error {
	moves, err := store.MovesBetween(q, b.Since, b.Now)
	if err != nil {
		return err
	}
	landed := map[string]store.AuditRow{}
	for _, m := range moves {
		landed[m.LaneID] = m
	}
	ids := make([]string, 0, len(landed))
	for id := range landed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		l := lanes[id]
		if l == nil || supervisor.ClassifyMove(l, landed[id]) != supervisor.MoveLanded {
			continue
		}
		it := baseItem(l)
		it.Kind, it.At = "landed", landed[id].At
		it.Text = fmt.Sprintf("finished (%s)", landed[id].Action)
		if it.PR, _, err = prRead(q, l, b.Now); err != nil {
			return err
		}
		b.RecentlyLanded = append(b.RecentlyLanded, it)
	}
	return nil
}
