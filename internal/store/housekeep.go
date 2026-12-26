package store

// EnteredState is when lane id last moved into state, or its last update
// when no move into it is on record.
func EnteredState(q Q, id, state string) (int64, error) {
	var at int64
	err := q.QueryRow(`SELECT COALESCE((SELECT MAX(a.at) FROM audit a WHERE a.lane_id = l.id AND a.after = ? AND a.before <> a.after),
		l.updated_at) FROM lanes l WHERE l.id = ?`, state, id).Scan(&at)
	return at, err
}
