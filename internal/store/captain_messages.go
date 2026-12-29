package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// CaptainMessage is a message the user sent the captain from the
// dashboard, and the captain's reply once it gave one.
type CaptainMessage struct {
	ID        int64
	Text      string
	CreatedAt int64
	RepliedAt int64 // 0 while it waits for the captain
	Reply     string
	// WorkspaceID is the workspace the page's filter was on when the user
	// sent it, NoWorkspace for none. Only that workspace's captain, or a
	// session bound to none, hears a stamped message.
	WorkspaceID int64
}

// NoWorkspace stamps a message sent with no workspace filter on, which
// every captain session hears. The table stores it as NULL. It is a stamp,
// not a filter: supervisor.AnyWorkspace, the read of every workspace, has a
// different value so the two can't be taken for each other.
const NoWorkspace int64 = -1

// ErrReplied refuses a second reply to a message.
var ErrReplied = errors.New("already replied")

// AddCaptainMessage records a message from the dashboard, stamped with no
// workspace, and returns its id.
func AddCaptainMessage(q Q, text string, now int64) (int64, error) {
	return AddCaptainMessageIn(q, text, NoWorkspace, now)
}

// AddCaptainMessageIn is AddCaptainMessage stamped with workspace ws (0 is
// default), or NoWorkspace.
func AddCaptainMessageIn(q Q, text string, ws, now int64) (int64, error) {
	r, err := q.Exec(`INSERT INTO captain_messages (workspace_id, text, created_at) VALUES (NULLIF(?, -1), ?, ?)`,
		ws, text, now)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

// ReplyCaptainMessage records the captain's reply to message id, which
// closes its attention item. It returns ErrNotFound for no such message and
// ErrReplied when it has a reply already.
func ReplyCaptainMessage(q Q, id int64, reply string, now int64) error {
	r, err := q.Exec(`UPDATE captain_messages SET reply = ?, replied_at = ? WHERE id = ? AND replied_at = 0`,
		reply, now, id)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 1 {
		return err
	}
	var at int64
	err = q.QueryRow(`SELECT replied_at FROM captain_messages WHERE id = ?`, id).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("message %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("message %d: %w", id, ErrReplied)
}

// OpenCaptainMessages are the messages still waiting for a reply, oldest
// first.
func OpenCaptainMessages(q Q) ([]CaptainMessage, error) {
	return captainMessages(q, `WHERE replied_at = 0 ORDER BY id`)
}

// ShownCaptainMessages are the newest limit messages the user hasn't
// cleared, newest first.
func ShownCaptainMessages(q Q, limit int) ([]CaptainMessage, error) {
	return captainMessages(q, `WHERE cleared_at = 0 ORDER BY id DESC LIMIT ?`, limit)
}

// ClearCaptainMessages hides the messages ids from the dashboard's list,
// those the page showed with their reply. It skips any still waiting for a
// reply, so clearing never drops a question the captain hasn't answered,
// and any outside workspace ws's view: stamped ws or none, or every one
// when ws is NoWorkspace, the view with no workspace filter on. The rows
// stay: only the list hides them. It returns how many it cleared.
func ClearCaptainMessages(q Q, ws int64, ids []int64, now int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := []any{now, ws, ws}
	for _, id := range ids {
		args = append(args, id)
	}
	r, err := q.Exec(`UPDATE captain_messages SET cleared_at = ?
		WHERE cleared_at = 0 AND replied_at > 0 AND (? = -1 OR workspace_id IS NULL OR workspace_id = ?)
		AND id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`, args...)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// RecentCaptainMessages are the newest limit messages, newest first.
func RecentCaptainMessages(q Q, limit int) ([]CaptainMessage, error) {
	return captainMessages(q, `ORDER BY id DESC LIMIT ?`, limit)
}

func captainMessages(q Q, tail string, args ...any) ([]CaptainMessage, error) {
	rows, err := q.Query(`SELECT id, text, created_at, replied_at, reply, COALESCE(workspace_id, -1) FROM captain_messages `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CaptainMessage
	for rows.Next() {
		var m CaptainMessage
		if err := rows.Scan(&m.ID, &m.Text, &m.CreatedAt, &m.RepliedAt, &m.Reply, &m.WorkspaceID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
