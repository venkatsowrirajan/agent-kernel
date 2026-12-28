package captain

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// MaxReply bounds the captain's reply to a dashboard message.
const MaxReply = 4000

// ReplyDashboard records the captain's reply to a message the user sent
// from the dashboard. The page shows it, and the message's attention item
// closes.
func (c *Service) ReplyDashboard(id int64, reply string) (string, error) {
	reply = strings.TrimSpace(reply)
	switch {
	case id <= 0:
		return "", errors.New("message is the dashboard message's id, from its attention item")
	case reply == "":
		return "", errors.New("empty reply")
	case len(reply) > MaxReply:
		return "", fmt.Errorf("the reply is %d bytes; keep it under %d", len(reply), MaxReply)
	}
	err := c.S.Tx(func(tx *sql.Tx) error { return store.ReplyCaptainMessage(tx, id, reply, c.now()) })
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", fmt.Errorf("there is no dashboard message %d", id)
	case errors.Is(err, store.ErrReplied):
		return "", fmt.Errorf("dashboard message %d has a reply already; the page shows only the first", id)
	case err != nil:
		return "", err
	}
	return fmt.Sprintf("replied to dashboard message %d; the page shows the reply and the item is closed.", id), nil
}
