package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// PruneBatch is how many rows one PruneRows transaction deletes at most, so
// the write lock it holds stays short for other writers.
const PruneBatch = 2000

// Pruned counts the rows PruneRows deleted.
type Pruned struct {
	Events int
	Timers int
	Notes  int
}

// Each prune predicate keeps its table's MAX(id) row. No table here uses
// AUTOINCREMENT, so deleting the max row would let the next insert reuse its
// id. A reused timer id makes the new timer's "timer:<id>" event a dedup
// no-op, so the timer is stamped fired and never runs, and a reused event id
// would rebind away_actions, audit and the attention cursors. A reused
// outbox id would rebind the digested rows that name it as their digest.

// pruneEvents picks done hook events created before cutoff whose run has
// exited. Nothing reads them after that: queue work reads pending, claimed
// and dead rows, and every hook dedup key is scoped to its run.
const pruneEvents = `SELECT id FROM events e
	WHERE e.id > ? AND e.status = 'done' AND e.created_at < ? AND e.type LIKE 'hook.%'
	AND e.id < (SELECT MAX(id) FROM events)
	AND EXISTS (SELECT 1 FROM runs r WHERE r.id = e.run_id AND r.phase = 'exited')
	ORDER BY e.id LIMIT ?`

// pruneTimers picks fired or cancelled timers created before cutoff whose
// run has exited or whose lane has closed, or that fired a schedule's slot.
// A timer whose event isn't done yet stays, since handling or redriving that
// event looks the timer up.
const pruneTimers = `SELECT id FROM timers t
	WHERE t.id > ? AND (t.fired_at > 0 OR t.cancelled_at > 0) AND t.created_at < ?
	AND t.id < (SELECT MAX(id) FROM timers)
	AND (EXISTS (SELECT 1 FROM runs r WHERE r.id = t.run_id AND r.phase = 'exited')
		OR EXISTS (SELECT 1 FROM lanes l WHERE l.id = t.lane_id AND l.state = 'closed')
		OR (t.type = 'schedule_due' AND t.run_id = 0))
	AND NOT EXISTS (SELECT 1 FROM events e WHERE e.dedup_key = 'timer:' || t.id AND e.status != 'done')
	ORDER BY t.id LIMIT ?`

// pruneNotes picks outbox rows that finished before cutoff: sent, expired,
// or folded into a digest. Pending, sending, held, failed and unknown rows
// stay, since each still has a send or a captain's decision ahead of it.
const pruneNotes = `SELECT id FROM outbox
	WHERE id > ? AND state IN ('sent', 'expired', 'digested') AND updated_at < ?
	AND id < (SELECT MAX(id) FROM outbox)
	ORDER BY id LIMIT ?`

// PruneRows deletes the event, timer and outbox rows above that are older
// than cutoff, at most batch rows per transaction. It leaves every other
// table alone and doesn't VACUUM: SQLite reuses the freed pages.
func (s *Store) PruneRows(cutoff int64, batch int) (Pruned, error) {
	var p Pruned
	var err error
	if p.Events, err = s.pruneTable("events", pruneEvents, cutoff, batch); err != nil {
		return p, err
	}
	if p.Timers, err = s.pruneTable("timers", pruneTimers, cutoff, batch); err != nil {
		return p, err
	}
	p.Notes, err = s.pruneTable("outbox", pruneNotes, cutoff, batch)
	return p, err
}

// pruneTable deletes the rows pick selects, batch by batch, each batch in a
// transaction of its own. pick takes the last id seen, cutoff and batch.
func (s *Store) pruneTable(table, pick string, cutoff int64, batch int) (int, error) {
	n := 0
	var after int64
	for {
		var ids []any
		err := s.Tx(func(tx *sql.Tx) error {
			rows, err := tx.Query(pick, after, cutoff, batch)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return err
				}
				ids = append(ids, id)
				after = id
			}
			rows.Close()
			if err := rows.Err(); err != nil || len(ids) == 0 {
				return err
			}
			marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
			_, err = tx.Exec(fmt.Sprintf(`DELETE FROM %s WHERE id IN (%s)`, table, marks), ids...)
			return err
		})
		if err != nil {
			return n, fmt.Errorf("pruning %s: %w", table, err)
		}
		n += len(ids)
		if len(ids) < batch {
			return n, nil
		}
	}
}
