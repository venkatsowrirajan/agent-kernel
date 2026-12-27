package supervisor

import (
	"errors"
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// ResolveWorkspace sets c.WorkspaceID for a new lane: the workspace
// c.Workspace names, else the one c.Repo is homed in, else
// c.SessionWorkspace, else default. Call it after ApplyRegistry. A name that
// isn't an active workspace is refused.
//
// A command the submit already resolved keeps its workspace: a named one in
// WorkspaceID, or default, which sets WorkspaceDefault. A queued command with
// neither came from a client older than workspaces, so the supervisor calls
// this too and resolves it from the repo's home.
func ResolveWorkspace(q store.Q, c *Command) error {
	switch c.Workspace {
	case "":
		if c.WorkspaceID != 0 || c.WorkspaceDefault {
			return nil
		}
	case store.DefaultWorkspace:
		c.WorkspaceID, c.WorkspaceDefault = 0, true
		return nil
	default:
		w, err := store.WorkspaceByName(q, c.Workspace)
		if errors.Is(err, store.ErrNotFound) || err == nil && w.Status != "active" {
			return fmt.Errorf("not submitted: workspace %s doesn't exist. ak workspace list shows the ones that do",
				c.Workspace)
		} else if err != nil {
			return err
		}
		c.WorkspaceID, c.WorkspaceDefault = w.ID, false
		return nil
	}
	root, err := devlane.RepoRoot(c.Repo)
	if err != nil {
		root = c.Repo // the submit reports an unreadable checkout
	}
	of, err := store.ResolveRepo(q, root)
	if err != nil {
		return err
	}
	c.WorkspaceID = c.SessionWorkspace
	if r := of.Owner(); r != nil && r.WorkspaceID != 0 {
		c.WorkspaceID = r.WorkspaceID
	}
	c.WorkspaceDefault = c.WorkspaceID == 0
	return nil
}

// WorkspaceLeader refuses while a live supervisor started by an ak from
// before workspaces leads: it would run a named workspace's lanes, and the
// review and judge lanes they start, as default's.
func WorkspaceLeader(q store.Q) error {
	l, err := store.CurrentLeader(q)
	if err != nil || !proc.Alive(l.PID, l.PIDStart) || l.Workspaces {
		return nil
	}
	return oldWorkspaceLeader(l)
}

func oldWorkspaceLeader(l *store.Leader) error {
	return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which ignores workspaces "+
		"and would run a named workspace's lanes as workspace %s's; ask the user before restarting it with this ak, "+
		"then try again", l.PID, store.DefaultWorkspace)
}

// laneWorkspace refuses a workspace a new lane can't go in: one that was
// removed, or never was.
func laneWorkspace(q store.Q, id int64) error {
	if id == 0 {
		return nil
	}
	w, err := store.GetWorkspace(q, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && w.Status == "removed" {
		return fmt.Errorf("workspace %d doesn't exist any more. ak workspace list shows the ones that do", id)
	}
	return err
}

// workspaceNote is " in workspace NAME" for a named workspace, and "" for
// default, so results for default read as they did before workspaces.
func workspaceNote(q store.Q, id int64) (string, error) {
	if id == 0 {
		return "", nil
	}
	w, err := store.GetWorkspace(q, id)
	if err != nil {
		return "", err
	}
	return " in workspace " + w.Name, nil
}
