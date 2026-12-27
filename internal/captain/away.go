package captain

import (
	"database/sql"
	"errors"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// ActingWorkspace is the one workspace whose away mandate covers an action:
// workspace by name (default included), or for "" the session's bound
// workspace, default for an unbound session. AllWorkspaces is refused.
func (c *Service) ActingWorkspace(workspace string) (int64, error) {
	switch workspace {
	case "":
		return c.sessionWorkspace(), nil
	case AllWorkspaces:
		return 0, errors.New("an away action is under one workspace's mandate; name the workspace, not " + AllWorkspaces)
	}
	return c.ScopeID(workspace)
}

// RecordAwayAction records an action under the away mandate of workspace, as
// ActingWorkspace reads it.
func (c *Service) RecordAwayAction(action, mandate, session, workspace string) (string, error) {
	ws, err := c.ActingWorkspace(workspace)
	if err != nil {
		return "", err
	}
	err = c.S.Tx(func(tx *sql.Tx) error {
		return store.RecordAwayAction(tx, c.now(), store.AwayAction{Workspace: ws, Action: action, Mandate: mandate,
			Session: session})
	})
	if err != nil {
		return "", err
	}
	return "away action recorded; the return brief will include it with its mandate quote.", nil
}
