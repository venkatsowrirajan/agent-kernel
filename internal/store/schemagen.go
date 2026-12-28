package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// StoredSchemaGen is the schema generation stamped in the database's meta,
// 0 when no ak stamped one. It reads only meta, so it works through
// OpenPeek on a database of any generation.
func StoredSchemaGen(q Q) (int, error) {
	var have int
	err := q.QueryRow(`SELECT CAST(value AS INTEGER) FROM meta WHERE key = ?`, SchemaGenMeta).Scan(&have)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return have, err
}

// SchemaState compares a database's stored schema generation (Have) with
// the one a build writes (Want).
type SchemaState struct{ Have, Want int }

// Newer reports a database a newer build stamped. This build must not run
// on it.
func (s SchemaState) Newer() bool { return s.Have > s.Want }

func (s SchemaState) String() string {
	switch {
	case s.Have == s.Want:
		return fmt.Sprintf("up to date (schema generation %d)", s.Have)
	case s.Have < s.Want:
		return fmt.Sprintf("migration needed (%d -> %d)", s.Have, s.Want)
	}
	return fmt.Sprintf("database is newer than this build (schema generation %d, the build writes %d)", s.Have, s.Want)
}

// BusyLanes lists the lanes a supervisor restart would interrupt, those
// running or verifying, as "id (state)". It reads only the lanes table's
// id and state, so it works on a database of any generation.
func BusyLanes(q Q) ([]string, error) {
	rows, err := q.Query(`SELECT id, state FROM lanes WHERE state IN ('running', 'verifying') ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return nil, err
		}
		out = append(out, id+" ("+state+")")
	}
	return out, rows.Err()
}
