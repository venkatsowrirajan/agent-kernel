package captain

import (
	"database/sql"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// RecordAwayAction records an action under the away mandate of the session's
// bound workspace, or of default for an unbound session.
func (c *Service) RecordAwayAction(action, mandate, session string) (string, error) {
	ws := c.sessionWorkspace()
	err := c.S.Tx(func(tx *sql.Tx) error {
		return store.RecordAwayAction(tx, c.now(), store.AwayAction{Workspace: ws, Action: action, Mandate: mandate,
			Session: session})
	})
	if err != nil {
		return "", err
	}
	return "away action recorded; the return brief will include it with its mandate quote.", nil
}
