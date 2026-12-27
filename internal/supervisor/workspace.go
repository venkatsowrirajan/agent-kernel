package supervisor

import (
	"errors"
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// ResolveWorkspace sets c.WorkspaceID for a new lane: the workspace
// c.Workspace names, else the one c.Repo is homed in, else
// c.SessionWorkspace, else default. Call it after ApplyRegistry. A name that
// isn't an active workspace is refused.
func ResolveWorkspace(q store.Q, c *Command) error {
	switch c.Workspace {
	case "":
	case store.DefaultWorkspace:
		c.WorkspaceID = 0
		return nil
	default:
		w, err := store.WorkspaceByName(q, c.Workspace)
		if errors.Is(err, store.ErrNotFound) || err == nil && w.Status != "active" {
			return fmt.Errorf("not submitted: workspace %s doesn't exist. ak workspace list shows the ones that do",
				c.Workspace)
		} else if err != nil {
			return err
		}
		c.WorkspaceID = w.ID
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
	return nil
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
