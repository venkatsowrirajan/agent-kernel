package store

import (
	"database/sql"
	"errors"
)

// MaxCaptainSessions is how many captain sessions the store keeps.
const MaxCaptainSessions = 20

// CaptainSession is an assistant session that ran the captain MCP server.
// SessionID is empty when its harness gives the server no id. PID and
// PIDStart are the captain MCP server process.
type CaptainSession struct {
	Harness   string `json:"harness"`
	SessionID string `json:"harness_session_id,omitempty"`
	Cwd       string `json:"cwd"`
	PID       int    `json:"pid,omitempty"`
	PIDStart  string `json:"-"`
	BoundAt   int64  `json:"bound_at"`
	SeenAt    int64  `json:"seen_at"`
}

// TouchCaptainSession records that cs was seen at now, adding its row on
// first sight, and drops all but the newest MaxCaptainSessions rows. A
// session with an id keeps one row across server restarts. One without gets
// a row per server process.
func TouchCaptainSession(q Q, cs CaptainSession, now int64) error {
	match, args := `harness = ? AND harness_session_id = ?`, []any{cs.Harness, cs.SessionID}
	if cs.SessionID == "" {
		match, args = `harness_session_id = '' AND pid = ? AND pid_start = ?`, []any{cs.PID, cs.PIDStart}
	}
	r, err := q.Exec(`UPDATE captain_sessions SET pid = ?, pid_start = ?, harness = ?, cwd = ?,
		seen_at = MAX(seen_at, ?) WHERE `+match,
		append([]any{cs.PID, cs.PIDStart, cs.Harness, cs.Cwd, now}, args...)...)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		if _, err := q.Exec(`INSERT INTO captain_sessions (pid, pid_start, harness, harness_session_id, cwd, bound_at, seen_at)
			VALUES (?,?,?,?,?,?,?)`, cs.PID, cs.PIDStart, cs.Harness, cs.SessionID, cs.Cwd, now, now); err != nil {
			return err
		}
	}
	_, err = q.Exec(`DELETE FROM captain_sessions WHERE id NOT IN (
		SELECT id FROM captain_sessions ORDER BY seen_at DESC, id DESC LIMIT ?)`, MaxCaptainSessions)
	return err
}

// LatestCaptainSession is the most recently seen captain session, or nil.
func LatestCaptainSession(q Q) (*CaptainSession, error) {
	var cs CaptainSession
	err := q.QueryRow(`SELECT harness, harness_session_id, cwd, pid, pid_start, bound_at, seen_at FROM captain_sessions
		ORDER BY seen_at DESC, id DESC LIMIT 1`).
		Scan(&cs.Harness, &cs.SessionID, &cs.Cwd, &cs.PID, &cs.PIDStart, &cs.BoundAt, &cs.SeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &cs, nil
}
