// Package dash is the local dashboard, `ak dash`: a second place to see the
// fleet's state. It reads through store.OpenReadOnly and never writes lane
// state.
package dash

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// RecentClosed is how many other closed lanes a snapshot carries, newest
// first, beside those store.StatusLanes keeps because they may raise
// attention. Older ones page in outside it.
const RecentClosed = 50

// deadLimit is how many recent dead events the inbox lists beside each
// lane's own, as Attention does.
const deadLimit = 20

// Snapshot is the fleet as one read transaction saw it, so its panels agree
// with each other.
type Snapshot struct {
	Now   int64
	Lanes []supervisor.LaneView
	Items []supervisor.AttentionItem // Lane points into Lanes
	// Decisions are the cards of the Decisions page, by group, longest blocked first inside each.
	Decisions []Decision
	// Budgets are each workspace's attention budget, removed ones left out.
	Budgets []supervisor.Budget
	// Heartbeat is the recorded leader's last finished tick, nil when it
	// recorded none. Whether that leader still runs is the leader poll's.
	Heartbeat *supervisor.Heartbeat
	// Leader is the leader row, nil when no supervisor ever ran. The status
	// panel counts the supervisor's uptime from it.
	Leader *store.Leader
	// Workers counts the live runs, and Busy those busy right now, for the
	// status panel.
	Workers Workers
	// PRs are the lanes' PR records, finished or not, by lane. The board
	// places a lane by its latest PR read.
	PRs map[string]*store.ForgePR
	// Closed is when each lane that closed within LandedWindow did, by
	// lane, for the board's Landed note.
	Closed map[string]int64
	Notes  *Notes // the Memory tab
	// Workspaces are every workspace by id, removed ones included, or nil
	// while default is the only one, so a kernel with no named workspace
	// shows no workspace at all.
	Workspaces []store.Workspace
	// Guards is why lane buttons are off because of the supervisor, "" when
	// the leader checks the dashboard's guards.
	Guards string
	Cap    captainRead // Running now and the New task repos
	Msg    msgRead     // the Message captain box
	Mode   modeRead    // the presence mode, for the header's control
	// Modes are each workspace's own mode by id, for a workspace's view of
	// the snapshot, nil while default is the only one.
	Modes map[int64]modeRead
	// Schedules are the active and paused schedules by id, for the Queued
	// column's Scheduled list.
	Schedules []store.Schedule
}

// Collect reads a snapshot in one short transaction and ends it before it
// returns, so rendering never holds a WAL snapshot. r must be the handle
// from store.OpenReadOnly: its transactions start deferred and take no
// write lock.
func Collect(ctx context.Context, r *store.Store, now, busyStale int64) (*Snapshot, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// A newer ak may have upgraded ak.db since r opened it.
	if err := store.CheckSchemaGen(tx); err != nil {
		return nil, err
	}
	snap, err := collect(tx, now, busyStale)
	if err != nil {
		return nil, err
	}
	return snap, tx.Commit()
}

func collect(q store.Q, now, busyStale int64) (*Snapshot, error) {
	views, err := supervisor.StatusOf(q, now, busyStale, supervisor.Scope{Closed: RecentClosed})
	if err != nil {
		return nil, err
	}
	items, _, err := supervisor.AttentionFrom(q, views, now, deadLimit)
	if err != nil {
		return nil, err
	}
	ds, err := decisions(q, items, now)
	if err != nil {
		return nil, err
	}
	budgets, err := supervisor.Budgets(q, items, supervisor.AnyWorkspace, now)
	if err != nil {
		return nil, err
	}
	hb, err := supervisor.ReadHeartbeat(q, now)
	if err != nil {
		return nil, err
	}
	ld, err := store.CurrentLeader(q)
	switch {
	case errors.Is(err, store.ErrNotFound):
		ld = nil
	case err != nil:
		return nil, err
	}
	ids := make([]string, len(views))
	for i := range views {
		ids[i] = views[i].ID
	}
	prs, err := store.ForgePRsOf(q, ids)
	if err != nil {
		return nil, err
	}
	closed := map[string]int64{}
	for i := range views {
		// Closing updates the lane, so one updated before the window closed before it.
		if v := &views[i]; v.State == string(lane.Closed) && v.UpdatedAt >= now-LandedWindow {
			if closed[v.ID], err = store.EnteredState(q, v.ID, v.State); err != nil {
				return nil, err
			}
		}
	}
	notes, err := notesOf(q, now)
	if err != nil {
		return nil, err
	}
	guards, err := guardsOff(q)
	if err != nil {
		return nil, err
	}
	ws, err := store.ListWorkspaces(q)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(ws, func(w store.Workspace) bool { return w.ID != 0 }) {
		ws = nil
	}
	cr, err := readCaptain(q, views)
	if err != nil {
		return nil, err
	}
	msg, err := readMessages(q, now)
	if err != nil {
		return nil, err
	}
	mode, err := readMode(q, supervisor.AnyWorkspace, now)
	if err != nil {
		return nil, err
	}
	scheds, err := store.ListSchedules(q)
	if err != nil {
		return nil, err
	}
	scheds = slices.DeleteFunc(scheds, func(s store.Schedule) bool { return !s.Live() })
	var modes map[int64]modeRead
	for _, w := range ws {
		if w.Status == "removed" {
			continue
		}
		if modes == nil {
			modes = map[int64]modeRead{}
		}
		if modes[w.ID], err = readMode(q, w.ID, now); err != nil {
			return nil, err
		}
	}
	return &Snapshot{Now: now, Lanes: views, Items: items, Decisions: ds, Budgets: budgets, Heartbeat: hb, Leader: ld,
		Workers: workersOf(views), PRs: prs, Closed: closed, Notes: notes, Workspaces: ws, Guards: guards, Cap: cr,
		Msg: msg, Mode: mode, Modes: modes, Schedules: scheds}, nil
}

// WorkspaceNames are the names the workspace filter offers: every workspace
// that isn't removed, default first. It is empty while default is the only
// one.
func (s *Snapshot) WorkspaceNames() []string {
	var names []string
	for _, w := range s.Workspaces {
		if w.Status != "removed" {
			names = append(names, w.Name)
		}
	}
	return names
}

// workspaceOf names lane v's workspace for its pill, or "" for no lane or
// while default is the only workspace.
func (s *Snapshot) workspaceOf(v *supervisor.LaneView) string {
	if v == nil || s.Workspaces == nil {
		return ""
	}
	for _, w := range s.Workspaces {
		if w.ID == v.WorkspaceID {
			return w.Name
		}
	}
	return fmt.Sprint("workspace ", v.WorkspaceID)
}

// workspaceID is the id of the workspace named name that isn't removed. A
// removed one stays as a tombstone that can share a live one's name.
func (s *Snapshot) workspaceID(name string) (int64, bool) {
	i := slices.IndexFunc(s.Workspaces, func(w store.Workspace) bool { return w.Name == name && w.Status != "removed" })
	if i < 0 {
		return 0, false
	}
	return s.Workspaces[i].ID, true
}

// In is the snapshot as a view of workspace name: its lanes, and the
// attention items and decision cards of its lanes, its memory scope and its
// decision docs, plus those with no lane in the snapshot and no other
// workspace's scope, which every workspace shows. Its message box and mode
// are the workspace's own. It shares what it keeps with s and changes
// nothing in s. ok is false when no workspace that isn't removed has the
// name, and s comes back as it is.
func (s *Snapshot) In(name string) (in *Snapshot, ok bool) {
	id, ok := s.workspaceID(name)
	if !ok {
		return s, false
	}
	cp := *s
	cp.Lanes = nil
	other := map[string]bool{}
	for _, v := range s.Lanes {
		if v.WorkspaceID == id {
			cp.Lanes = append(cp.Lanes, v)
		} else {
			other[v.ID] = true
		}
	}
	// A workspace's memory_budget or attention_budget item has no lane but
	// is that workspace's.
	cp.Items = slices.DeleteFunc(slices.Clone(s.Items), func(it supervisor.AttentionItem) bool {
		return it.Lane != nil && !supervisor.InWorkspace(&it.Lane.Lane, id) ||
			it.Memory != nil && it.Memory.Scope == memory.Workspace && it.Memory.WorkspaceID != id ||
			it.Outbox != nil && !supervisor.NoteIn(it.Outbox, id) ||
			it.Budget != nil && it.Budget.WorkspaceID != id ||
			it.Schedule != nil && it.Schedule.WorkspaceID != id
	})
	cp.Decisions = slices.DeleteFunc(slices.Clone(s.Decisions), func(d Decision) bool {
		return other[d.Lane] || d.Doc != nil && d.Doc.WorkspaceID != store.NoWorkspace && d.Doc.WorkspaceID != id ||
			d.Note != nil && !supervisor.NoteIn(d.Note, id)
	})
	cp.Budgets = slices.DeleteFunc(slices.Clone(s.Budgets), func(b supervisor.Budget) bool { return b.WorkspaceID != id })
	cp.Schedules = slices.DeleteFunc(slices.Clone(s.Schedules), func(sc store.Schedule) bool { return sc.WorkspaceID != id })
	cp.Msg = s.Msg.in(id)
	cp.Mode = s.Modes[id]
	return &cp, true
}

// Workers counts live runs for the status panel.
type Workers struct{ Live, Busy int }

// Line says it in the panel: "6 workers running, 2 of them busy right now".
func (w Workers) Line() string {
	switch {
	case w.Live == 0:
		return "No workers running"
	case w.Live == 1 && w.Busy == 1:
		return "1 worker running, busy right now"
	case w.Live == 1:
		return "1 worker running, not busy right now"
	case w.Busy == w.Live:
		return fmt.Sprintf("%d workers running, all busy right now", w.Live)
	case w.Busy == 0:
		return fmt.Sprintf("%d workers running, none busy right now", w.Live)
	}
	return fmt.Sprintf("%d workers running, %d of them busy right now", w.Live, w.Busy)
}

func workersOf(views []supervisor.LaneView) Workers {
	var w Workers
	for i := range views {
		if r := views[i].Run; r != nil && r.EndedAt == 0 {
			w.Live++
			if r.Busy == adapter.HookBusy || r.Busy == adapter.HookActivity {
				w.Busy++
			}
		}
	}
	return w
}
