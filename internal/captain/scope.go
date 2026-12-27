package captain

import (
	"errors"
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// AllWorkspaces is the workspace argument that widens a read to every
// workspace. No workspace can be named it.
const AllWorkspaces = store.AllWorkspaces

// scope is the workspace a read covers. id is what supervisor.InWorkspace
// takes, and name is "" for every workspace.
type scope struct {
	id   int64
	name string
}

// all reports whether the read covers every workspace.
func (s scope) all() bool { return s.id == supervisor.AnyWorkspace }

// scope resolves a read's workspace argument: AllWorkspaces, a workspace
// name (default included), or "" for the session's bound workspace, which
// is every workspace for an unbound session.
func (c *Service) scope(workspace string) (scope, error) {
	switch workspace {
	case AllWorkspaces:
		return scope{id: supervisor.AnyWorkspace}, nil
	case "":
		if w := c.Bound().Workspace; w != nil {
			return scope{w.ID, w.Name}, nil
		}
		return scope{id: supervisor.AnyWorkspace}, nil
	case store.DefaultWorkspace:
		return scope{0, workspace}, nil
	}
	w, err := store.WorkspaceByName(c.S.DB, workspace)
	if errors.Is(err, store.ErrNotFound) || err == nil && w.Status != "active" {
		return scope{}, fmt.Errorf("workspace %s doesn't exist. list_workspaces shows the ones that do, and %s reads every one",
			workspace, AllWorkspaces)
	}
	if err != nil {
		return scope{}, err
	}
	return scope{w.ID, w.Name}, nil
}

// ScopeID is the workspace id a read of workspace covers, as scope reads
// it, or supervisor.AnyWorkspace.
func (c *Service) ScopeID(workspace string) (int64, error) {
	sc, err := c.scope(workspace)
	return sc.id, err
}
