package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// The states of an outbox row. A row starts pending or held. The dispatcher
// moves a due pending row to sending before it runs the command, then to
// sent, back to pending after a failure, to failed once the attempts run out,
// or to unknown when it can't tell whether the command delivered. A pending
// row whose attention item closed first is expired. Held rows go into a
// digest row and become digested.
const (
	NotePending  = "pending"
	NoteSending  = "sending"
	NoteSent     = "sent"
	NoteFailed   = "failed"
	NoteUnknown  = "unknown"
	NoteExpired  = "expired"
	NoteHeld     = "held"
	NoteDigested = "digested"
)

// NoteBackoff is the wait after a note's first failed attempt. Each further
// failure doubles it, up to the caller's cap.
const NoteBackoff = 30

// OutboxRow is one note to send through the notify command.
type OutboxRow struct {
	ID          int64
	Key         string
	Sink        string
	AttentionID int64
	WorkspaceID int64
	LaneID      string
	Kind        string
	Body        string
	State       string
	Attempts    int
	NextAt      int64
	LastError   string
	DigestID    int64
	CreatedAt   int64
	UpdatedAt   int64
}

const outboxCols = `id, key, sink, attention_id, workspace_id, lane_id, kind, body, state, attempts, next_at,
	last_error, digest_id, created_at, updated_at`

func scanNote(row interface{ Scan(...any) error }) (OutboxRow, error) {
	var r OutboxRow
	err := row.Scan(&r.ID, &r.Key, &r.Sink, &r.AttentionID, &r.WorkspaceID, &r.LaneID, &r.Kind, &r.Body, &r.State,
		&r.Attempts, &r.NextAt, &r.LastError, &r.DigestID, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

func queryNotes(q Q, query string, args ...any) ([]OutboxRow, error) {
	rows, err := q.Query(`SELECT `+outboxCols+` FROM outbox `+query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxRow
	for rows.Next() {
		r, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetNote returns the outbox row with id, or ErrNotFound.
func GetNote(q Q, id int64) (OutboxRow, error) {
	r, err := scanNote(q.QueryRow(`SELECT `+outboxCols+` FROM outbox WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("note %d: %w", id, ErrNotFound)
	}
	return r, err
}

// EnqueueNote adds r as a pending or held row unless a row with its key is
// already there, and returns the row's id and whether this call added it.
// It ignores r's id, attempts, error, digest and times.
func EnqueueNote(q Q, now int64, r OutboxRow) (int64, bool, error) {
	if r.State != NotePending && r.State != NoteHeld {
		return 0, false, fmt.Errorf("a new note is pending or held, not %q", r.State)
	}
	if r.Sink == "" {
		r.Sink = "notify"
	}
	res, err := q.Exec(`INSERT INTO outbox (key, sink, attention_id, workspace_id, lane_id, kind, body, state, next_at,
		created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (key) DO NOTHING`,
		r.Key, r.Sink, r.AttentionID, r.WorkspaceID, r.LaneID, r.Kind, r.Body, r.State, now, now, now)
	if err != nil {
		return 0, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var id int64
		err := q.QueryRow(`SELECT id FROM outbox WHERE key = ?`, r.Key).Scan(&id)
		return id, false, err
	}
	id, err := res.LastInsertId()
	return id, true, err
}

// NextDueNote returns the oldest pending row due by now, or nil.
func NextDueNote(q Q, now int64) (*OutboxRow, error) {
	r, err := scanNote(q.QueryRow(`SELECT `+outboxCols+` FROM outbox
		WHERE state = 'pending' AND next_at <= ? ORDER BY id LIMIT 1`, now))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// moveNote sets the row's state to to, with extra assignments in set, if its
// state is one of from. Otherwise it changes nothing and says what state the
// row is in.
func moveNote(q Q, id, now int64, to, set string, args []any, from ...string) error {
	marks := strings.TrimSuffix(strings.Repeat("?,", len(from)), ",")
	all := append([]any{to, now}, args...)
	all = append(all, id)
	for _, f := range from {
		all = append(all, f)
	}
	res, err := q.Exec(`UPDATE outbox SET state = ?, updated_at = ?`+set+` WHERE id = ? AND state IN (`+marks+`)`,
		all...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	r, err := GetNote(q, id)
	if err != nil {
		return err
	}
	return fmt.Errorf("note %d is %s, not %s", id, r.State, strings.Join(from, " or "))
}

// StartNote marks a pending row sending and counts the attempt. The caller
// commits this before it runs the command, so a send cut off by a crash is
// found at the next start (UnknownSending).
func StartNote(q Q, id, now int64) error {
	return moveNote(q, id, now, NoteSending, `, attempts = attempts + 1`, nil, NotePending)
}

// NoteResult is how a send ended. A command that exited 0 is Sent. One that
// exited non-zero failed and reported it, so the note is retried. One that
// timed out or was killed is Unknown: it may have delivered, so it isn't
// run again without the user.
type NoteResult struct {
	Sent    bool
	Unknown bool
	Err     string
}

// FinishNote records the result of a sending row's attempt and returns the
// row's new state. A failure retries after NoteBackoff seconds, doubling
// per attempt up to maxBackoff, and becomes failed at maxAttempts.
func FinishNote(q Q, id, now int64, res NoteResult, maxAttempts int, maxBackoff int64) (string, error) {
	r, err := GetNote(q, id)
	if err != nil {
		return "", err
	}
	switch {
	case res.Sent:
		return NoteSent, moveNote(q, id, now, NoteSent, `, last_error = ''`, nil, NoteSending)
	case res.Unknown:
		return NoteUnknown, moveNote(q, id, now, NoteUnknown, `, last_error = ?`, []any{res.Err}, NoteSending)
	case r.Attempts >= maxAttempts:
		return NoteFailed, moveNote(q, id, now, NoteFailed, `, last_error = ?`, []any{res.Err}, NoteSending)
	}
	wait := min(int64(NoteBackoff)<<min(max(r.Attempts-1, 0), 20), maxBackoff)
	return NotePending, moveNote(q, id, now, NotePending, `, last_error = ?, next_at = ?`, []any{res.Err, now + wait},
		NoteSending)
}

// UnknownSending marks every sending row unknown and returns how many it
// moved. The supervisor calls it at startup, before it sends anything: a row
// still sending then was cut off when the last leader stopped.
func UnknownSending(q Q, now int64) (int64, error) {
	res, err := q.Exec(`UPDATE outbox SET state = 'unknown', updated_at = ?,
		last_error = 'outcome unknown: the supervisor stopped during the send' WHERE state = 'sending'`, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ResendNote puts a failed or unknown row back to be sent now, with a fresh
// attempt budget.
func ResendNote(q Q, id, now int64) error {
	err := moveNote(q, id, now, NotePending, `, attempts = 0, next_at = ?`, []any{now}, NoteFailed, NoteUnknown)
	if err == nil || errors.Is(err, ErrNotFound) {
		return err
	}
	r, gerr := GetNote(q, id)
	if gerr != nil {
		return gerr
	}
	return fmt.Errorf("note %d is %s, only a failed or unknown note can be resent", id, r.State)
}

// ExpireNote marks a pending row expired: its attention item closed before
// its turn came, so it isn't news any more.
func ExpireNote(q Q, id, now int64) error {
	return moveNote(q, id, now, NoteExpired, ``, nil, NotePending)
}

// HeldNotes returns the workspace's held rows, oldest first.
func HeldNotes(q Q, workspaceID int64) ([]OutboxRow, error) {
	return queryNotes(q, `WHERE state = 'held' AND workspace_id = ? ORDER BY id`, workspaceID)
}

// Digest adds r as a pending digest row and marks each held row in ids
// digested with its id, in one transaction. It fails and changes nothing if
// one of ids isn't a held row of r's workspace.
func (s *Store) Digest(now int64, r OutboxRow, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, errors.New("a digest needs at least one held note")
	}
	var id int64
	err := s.Tx(func(tx *sql.Tx) error {
		r.State = NotePending
		var added bool
		var err error
		if id, added, err = EnqueueNote(tx, now, r); err != nil {
			return err
		}
		if !added {
			return fmt.Errorf("digest %s is already there as note %d", r.Key, id)
		}
		for _, h := range ids {
			if err := moveNote(tx, h, now, NoteDigested, `, digest_id = ?`, []any{id}, NoteHeld); err != nil {
				return err
			}
			var ws int64
			if err := tx.QueryRow(`SELECT workspace_id FROM outbox WHERE id = ?`, h).Scan(&ws); err != nil {
				return err
			}
			if ws != r.WorkspaceID {
				return fmt.Errorf("note %d is held for workspace %d, not %d", h, ws, r.WorkspaceID)
			}
		}
		return nil
	})
	return id, err
}

// NotifyProblems returns the failed and unknown rows, oldest first: the
// notes that need the captain to resend them.
func NotifyProblems(q Q) ([]OutboxRow, error) {
	return queryNotes(q, `WHERE state IN ('failed', 'unknown') ORDER BY id`)
}
