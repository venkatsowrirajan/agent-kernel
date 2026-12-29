package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// MaxCaptainSessions is how many captain sessions the store keeps.
const MaxCaptainSessions = 20

// CaptainStale is how long, in seconds, a captain session's row may go
// unseen before its workspace binding no longer holds. A bound captain MCP
// server touches its row more often than that while it runs.
const CaptainStale = 10 * 60

// CaptainSession is an assistant session that ran the captain MCP server.
// SessionID is empty when its harness gives the server no id. PID and
// PIDStart are the captain MCP server process. WorkspaceID is the workspace
// the session is bound to, 0 for none.
type CaptainSession struct {
	Harness     string `json:"harness"`
	SessionID   string `json:"harness_session_id,omitempty"`
	Cwd         string `json:"cwd"`
	PID         int    `json:"pid,omitempty"`
	PIDStart    string `json:"-"`
	WorkspaceID int64  `json:"workspace_id,omitempty"`
	BoundAt     int64  `json:"bound_at"`
	SeenAt      int64  `json:"seen_at"`
}

// match is the WHERE clause, and its args, that finds cs's row. A session
// with an id keeps one row across server restarts. One without gets a row
// per server process.
func (cs CaptainSession) match() (string, []any) {
	if cs.SessionID == "" {
		return `harness_session_id = '' AND pid = ? AND pid_start = ?`, []any{cs.PID, cs.PIDStart}
	}
	return `harness = ? AND harness_session_id = ?`, []any{cs.Harness, cs.SessionID}
}

// TouchCaptainSession records that cs was seen at now, adding its row on
// first sight, and drops all but the newest MaxCaptainSessions rows. It
// leaves the row's workspace binding as it was.
func TouchCaptainSession(q Q, cs CaptainSession, now int64) error {
	match, args := cs.match()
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

const captainCols = `harness, harness_session_id, cwd, pid, pid_start, COALESCE(workspace_id, 0), bound_at, seen_at`

func scanCaptain(row interface{ Scan(...any) error }) (*CaptainSession, error) {
	var cs CaptainSession
	err := row.Scan(&cs.Harness, &cs.SessionID, &cs.Cwd, &cs.PID, &cs.PIDStart, &cs.WorkspaceID, &cs.BoundAt, &cs.SeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &cs, nil
}

// LatestCaptainSession is the most recently seen captain session, or nil.
func LatestCaptainSession(q Q) (*CaptainSession, error) {
	return scanCaptain(q.QueryRow(`SELECT ` + captainCols + ` FROM captain_sessions ORDER BY seen_at DESC, id DESC LIMIT 1`))
}

// CaptainSessions are the stored captain sessions, most recently seen
// first.
func CaptainSessions(q Q) ([]CaptainSession, error) {
	rows, err := q.Query(`SELECT ` + captainCols + ` FROM captain_sessions ORDER BY seen_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CaptainSession
	for rows.Next() {
		cs, err := scanCaptain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *cs)
	}
	return out, rows.Err()
}

// GetCaptainSession is cs's own row, or nil when it has none yet.
func GetCaptainSession(q Q, cs CaptainSession) (*CaptainSession, error) {
	match, args := cs.match()
	return scanCaptain(q.QueryRow(`SELECT `+captainCols+` FROM captain_sessions WHERE `+match, args...))
}

// WorkspaceHolder is the session other than cs that holds workspace id at
// now, or nil. A row bound to id holds it while alive says its process
// (pid and pid_start) still runs and it was seen within CaptainStale.
func WorkspaceHolder(q Q, cs CaptainSession, id, now int64, alive func(pid int, start string) bool) (*CaptainSession, error) {
	match, args := cs.match()
	rows, err := q.Query(`SELECT `+captainCols+` FROM captain_sessions WHERE workspace_id = ? AND NOT (`+match+`)
		ORDER BY seen_at DESC, id DESC`, append([]any{id}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		h, err := scanCaptain(rows)
		if err != nil {
			return nil, err
		}
		if h.SeenAt >= now-CaptainStale && alive(h.PID, h.PIDStart) {
			return h, nil
		}
	}
	return nil, rows.Err()
}

// BindCaptainSession binds cs to workspace id (0 unbinds it) and records
// that it was seen at now. Another session that holds id (WorkspaceHolder)
// refuses the bind: it returns that holder and changes nothing. Otherwise the
// bindings to id of sessions that are gone are released. Run it in one
// transaction so two sessions can't both bind id.
func BindCaptainSession(q Q, cs CaptainSession, id, now int64, alive func(pid int, start string) bool) (*CaptainSession, error) {
	match, args := cs.match()
	if id != 0 {
		h, err := WorkspaceHolder(q, cs, id, now, alive)
		if err != nil || h != nil {
			return h, err
		}
		if _, err := q.Exec(`UPDATE captain_sessions SET workspace_id = NULL WHERE workspace_id = ? AND NOT (`+match+`)`,
			append([]any{id}, args...)...); err != nil {
			return nil, err
		}
	}
	if err := TouchCaptainSession(q, cs, now); err != nil {
		return nil, err
	}
	_, err := q.Exec(`UPDATE captain_sessions SET workspace_id = NULLIF(?, 0) WHERE `+match, append([]any{id}, args...)...)
	return nil, err
}

// CaptainSessionRow is the row id TouchCaptainSession keeps for cs, or 0
// when it has none yet.
func CaptainSessionRow(q Q, cs CaptainSession) (int64, error) {
	match, args := cs.match()
	var id int64
	err := q.QueryRow(`SELECT id FROM captain_sessions WHERE `+match+` ORDER BY id DESC LIMIT 1`, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// CaptainWatch is a watch a captain session runs: the `ak attention -wait`
// process and when it gives up.
type CaptainWatch struct {
	Session  int64 // the captain_sessions row
	PID      int
	PIDStart string
	Started  int64
	Deadline int64
	// Workspace is the workspace its session is bound to, 0 for none, as
	// CaptainWatches reads it.
	Workspace int64
}

// StartWatch records w while the watch waits, next to any other watch of
// its session, and drops the rows of watches whose deadline has passed.
func StartWatch(q Q, w CaptainWatch) error {
	if _, err := q.Exec(`DELETE FROM captain_watches WHERE deadline <= ?`, w.Started); err != nil {
		return err
	}
	_, err := q.Exec(`INSERT INTO captain_watches (session_id, pid, pid_start, started_at, deadline) VALUES (?,?,?,?,?)
		ON CONFLICT (session_id, pid, pid_start) DO UPDATE SET started_at = excluded.started_at,
		deadline = excluded.deadline`, w.Session, w.PID, w.PIDStart, w.Started, w.Deadline)
	return err
}

// EndWatch removes w's row when the watch ends. Other watches of its
// session keep theirs.
func EndWatch(q Q, w CaptainWatch) error {
	_, err := q.Exec(`DELETE FROM captain_watches WHERE session_id = ? AND pid = ? AND pid_start = ?`,
		w.Session, w.PID, w.PIDStart)
	return err
}

// CaptainWatches are the recorded watches whose deadline hasn't passed at
// now, newest first. Whether each process still runs is the caller's check.
func CaptainWatches(q Q, now int64) ([]CaptainWatch, error) {
	rows, err := q.Query(`SELECT w.session_id, w.pid, w.pid_start, w.started_at, w.deadline, COALESCE(s.workspace_id, 0)
		FROM captain_watches w LEFT JOIN captain_sessions s ON s.id = w.session_id
		WHERE w.deadline > ? ORDER BY w.started_at DESC, w.session_id DESC, w.pid DESC`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CaptainWatch
	for rows.Next() {
		var w CaptainWatch
		if err := rows.Scan(&w.Session, &w.PID, &w.PIDStart, &w.Started, &w.Deadline, &w.Workspace); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// MaxWhereWeWere is the most bytes of a captain session's where-we-were
// record.
const MaxWhereWeWere = 1536

// ErrWhereWeWereSize refuses a where-we-were record over MaxWhereWeWere.
var ErrWhereWeWereSize = fmt.Errorf("a where-we-were record holds at most %d bytes", MaxWhereWeWere)

// StowState is what the last stow of a captain session left: a short
// where-we-were record, when it was saved, and the stow mark, the transcript
// offset where that stow stopped reading. The next stow reads from the mark.
type StowState struct {
	WhereWeWere string `json:"where_we_were,omitempty"`
	SavedAt     int64  `json:"saved_at,omitempty"`
	Mark        int64  `json:"mark"`
}

// SetWhereWeWere replaces captain_sessions row session's where-we-were record
// with text, saved at now. It refuses text over MaxWhereWeWere, and
// ErrNotFound when the row is gone. It doesn't check the text:
// memory.SaveWhereWeWere does, for text from a model.
func SetWhereWeWere(q Q, session int64, text string, now int64) error {
	if len(text) > MaxWhereWeWere {
		return ErrWhereWeWereSize
	}
	return updateSession(q, session, `where_we_were = ?, where_we_were_at = ?`, text, now)
}

// SetStowMark records where in its transcript session's last stow stopped.
func SetStowMark(q Q, session, mark int64) error {
	return updateSession(q, session, `stow_mark = ?`, mark)
}

func updateSession(q Q, session int64, set string, args ...any) error {
	r, err := q.Exec(`UPDATE captain_sessions SET `+set+` WHERE id = ?`, append(args, session)...)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 1 {
		return err
	}
	return ErrNotFound
}

// GetStowState is row session's stow state, or ErrNotFound when the row is
// gone.
func GetStowState(q Q, session int64) (StowState, error) {
	var st StowState
	err := q.QueryRow(`SELECT where_we_were, where_we_were_at, stow_mark FROM captain_sessions WHERE id = ?`, session).
		Scan(&st.WhereWeWere, &st.SavedAt, &st.Mark)
	if errors.Is(err, sql.ErrNoRows) {
		return st, ErrNotFound
	}
	return st, err
}
