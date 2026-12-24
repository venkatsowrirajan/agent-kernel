package store

import (
	"database/sql"
	"errors"
	"strconv"
)

// MineMark is the meta key holding when the last finished ak mine run
// started, as Unix seconds.
const MineMark = "mine_mark"

// Mined is one row of the mined table.
type Mined struct {
	Item   string
	Skill  string // "" for evidence a finished run mined
	LaneID string
	At     int64
}

// ListMined returns every mined row and the mark, 0 before the first
// finished run.
func ListMined(q Q) ([]Mined, int64, error) {
	var mark int64
	if v, ok, err := MetaValue(q, MineMark); err != nil {
		return nil, 0, err
	} else if ok {
		if mark, err = strconv.ParseInt(v, 10, 64); err != nil {
			return nil, 0, errors.New("bad " + MineMark + " in meta: " + v)
		}
	}
	rows, err := q.Query(`SELECT item, skill, lane_id, at FROM mined ORDER BY at, item, skill`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Mined
	for rows.Next() {
		var m Mined
		if err := rows.Scan(&m.Item, &m.Skill, &m.LaneID, &m.At); err != nil {
			return nil, 0, err
		}
		out = append(out, m)
	}
	return out, mark, rows.Err()
}

// ErrMinedTwice is AddMined finding an item already sent to the skill, as
// when two runs mine at once.
var ErrMinedTwice = errors.New("already sent to this skill by another run")

// AddMined records items as sent to skill's fix lane laneID.
func AddMined(q Q, skill, laneID string, items []string, at int64) error {
	for _, it := range items {
		r, err := q.Exec(`INSERT INTO mined (item, skill, lane_id, at) VALUES (?,?,?,?) ON CONFLICT DO NOTHING`,
			it, skill, laneID, at)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return ErrMinedTwice
		}
	}
	return nil
}

// DropMined forgets what was sent to laneID, for a submit the kernel refused.
func DropMined(q Q, laneID string) error {
	_, err := q.Exec(`DELETE FROM mined WHERE skill != '' AND lane_id = ?`, laneID)
	return err
}

// FinishMine ends a run that started at: it marks items mined at that time,
// forgets rows older than cut, and moves the mark to at.
func (s *Store) FinishMine(items []string, at, cut int64) error {
	return s.Tx(func(tx *sql.Tx) error {
		for _, it := range items {
			if _, err := tx.Exec(`INSERT INTO mined (item, skill, at) VALUES (?, '', ?)
				ON CONFLICT DO UPDATE SET at = max(at, excluded.at)`, it, at); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM mined WHERE at < ?`, cut); err != nil {
			return err
		}
		return SetMeta(tx, MineMark, strconv.FormatInt(at, 10))
	})
}

// ImportMined adds rows kept outside the store, such as an old .mine-mark,
// keeping any row already here, and moves the mark up to mark.
func (s *Store) ImportMined(rows []Mined, mark int64) error {
	return s.Tx(func(tx *sql.Tx) error {
		for _, m := range rows {
			if _, err := tx.Exec(`INSERT INTO mined (item, skill, lane_id, at) VALUES (?,?,?,?) ON CONFLICT DO NOTHING`,
				m.Item, m.Skill, m.LaneID, m.At); err != nil {
				return err
			}
		}
		_, cur, err := ListMined(tx)
		if err != nil || mark <= cur {
			return err
		}
		return SetMeta(tx, MineMark, strconv.FormatInt(mark, 10))
	})
}
