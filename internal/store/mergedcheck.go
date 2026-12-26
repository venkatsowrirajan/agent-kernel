package store

import (
	"database/sql"
	"errors"
)

// Merged-tree check statuses.
const (
	MergedRunning  = "running"
	MergedPassed   = "passed"
	MergedFailed   = "failed"
	MergedConflict = "conflict"
	MergedError    = "error"
)

// MergedCheck is a followed PR's latest merged-tree check: Head merged onto
// Base, the tip of Branch.
type MergedCheck struct {
	LaneID    string
	Head      string
	Branch    string
	Base      string
	Status    string
	Log       string
	Detail    string
	StartedAt int64
	EndedAt   int64
}

// SaveMergedCheck records c as its lane's latest merged-tree check.
func SaveMergedCheck(q Q, c *MergedCheck) error {
	_, err := q.Exec(`INSERT INTO merged_checks (lane_id, head, branch, base, status, log, detail, started_at, ended_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (lane_id) DO UPDATE SET head = excluded.head,
		branch = excluded.branch, base = excluded.base, status = excluded.status, log = excluded.log,
		detail = excluded.detail, started_at = excluded.started_at, ended_at = excluded.ended_at`,
		c.LaneID, c.Head, c.Branch, c.Base, c.Status, c.Log, c.Detail, c.StartedAt, c.EndedAt)
	return err
}

// LaneMergedCheck is lane's latest merged-tree check, or ErrNotFound.
func LaneMergedCheck(q Q, lane string) (*MergedCheck, error) {
	var c MergedCheck
	err := q.QueryRow(`SELECT lane_id, head, branch, base, status, log, detail, started_at, ended_at
		FROM merged_checks WHERE lane_id = ?`, lane).Scan(&c.LaneID, &c.Head, &c.Branch, &c.Base, &c.Status, &c.Log,
		&c.Detail, &c.StartedAt, &c.EndedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}
