package store

import (
	"database/sql"
	"errors"
	"strings"
)

// MemoryMatch is one row of memory_matches: what the kernel saw when a
// worker's remember matched a note in its scope. See schema.sql.
type MemoryMatch struct {
	ID      int64   `json:"id"`
	At      int64   `json:"at"`
	Kind    string  `json:"kind"`
	Matcher string  `json:"matcher"`
	Score   float64 `json:"score"`
	NoteID  int64   `json:"note_id"`
	SavedID int64   `json:"saved_id"`
	Outcome string  `json:"outcome"`
	LaneID  string  `json:"lane_id"`
	RunID   int64   `json:"run_id"`
	// UndoneAt is when someone set the record aside as wrong; 0 if not.
	UndoneAt int64 `json:"undone_at"`
}

// InsertMemoryMatch stores m and sets its ID, unless the same lane already
// logged the same match: then it reports false and stores nothing, so a
// worker retrying a remember doesn't count twice.
func InsertMemoryMatch(q Q, m *MemoryMatch) (bool, error) {
	err := q.QueryRow(`INSERT INTO memory_matches (at, kind, matcher, score, note_id, saved_id, outcome, lane_id, run_id)
		SELECT ?,?,?,?,?,?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM memory_matches
			WHERE kind = ? AND matcher = ? AND note_id = ? AND saved_id = ? AND lane_id = ?) RETURNING id`,
		m.At, m.Kind, m.Matcher, m.Score, m.NoteID, m.SavedID, m.Outcome, m.LaneID, m.RunID,
		m.Kind, m.Matcher, m.NoteID, m.SavedID, m.LaneID).Scan(&m.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

const memoryMatchCols = `id, at, kind, matcher, score, note_id, saved_id, outcome, lane_id, run_id, undone_at`

func scanMemoryMatch(sc interface{ Scan(...any) error }) (MemoryMatch, error) {
	var m MemoryMatch
	err := sc.Scan(&m.ID, &m.At, &m.Kind, &m.Matcher, &m.Score, &m.NoteID, &m.SavedID, &m.Outcome, &m.LaneID, &m.RunID,
		&m.UndoneAt)
	return m, err
}

// MemoryMatches lists the records of these kinds (all when none), oldest
// first. A note id matches either note_id or saved_id.
func MemoryMatches(q Q, noteID int64, kinds ...string) ([]MemoryMatch, error) {
	where, args := []string{"1 = 1"}, []any{}
	if noteID != 0 {
		where, args = append(where, "(note_id = ? OR saved_id = ?)"), append(args, noteID, noteID)
	}
	if len(kinds) > 0 {
		where = append(where, "kind IN (?"+strings.Repeat(",?", len(kinds)-1)+")")
		for _, k := range kinds {
			args = append(args, k)
		}
	}
	rows, err := q.Query(`SELECT `+memoryMatchCols+` FROM memory_matches WHERE `+strings.Join(where, " AND ")+
		` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MemoryMatch
	for rows.Next() {
		m, err := scanMemoryMatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// UndoMemoryMatch sets record id aside at now, so nothing counts it as
// evidence, and returns it. One set aside before is refused with ErrUndone.
func UndoMemoryMatch(q Q, now, id int64) (*MemoryMatch, error) {
	res, err := q.Exec(`UPDATE memory_matches SET undone_at = ? WHERE id = ? AND undone_at = 0`, now, id)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	m, err := scanMemoryMatch(q.QueryRow(`SELECT `+memoryMatchCols+` FROM memory_matches WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return &m, ErrUndone
	}
	return &m, nil
}
