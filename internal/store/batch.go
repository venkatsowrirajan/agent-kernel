package store

import "encoding/json"

// Reads over a set of lanes, one query each however many lanes there are.
// The ids travel as one JSON array, so no set is too big for SQLite's
// limit on bound variables.

const inLanes = `IN (SELECT value FROM json_each(?))`

func laneSet(ids []string) string {
	b, _ := json.Marshal(ids)
	return string(b)
}

// StatusLanes lists, in submit order, every lane that isn't closed, every
// closed lane that may still raise attention, and the recent newest other
// closed lanes by updated_at. A closed lane may raise attention while its PR
// read is unfinished, or while it has a dead event, a PR reply awaiting
// approval or a reply reminder. For the PR read, the supervisor decides at
// read time whether its items show, since that depends on the repo's settings
// and the read's age.
func StatusLanes(q Q, recent int) ([]Lane, error) {
	// may_raise is the closed lanes kept in scope because they may raise
	// attention.
	return queryLanes(q, `WITH may_raise AS (SELECT l.id FROM lanes l WHERE l.state = 'closed' AND (
			EXISTS (SELECT 1 FROM forge_prs f WHERE f.lane_id = l.id AND f.pr_url = l.pr_url AND f.finished = 0)
			OR l.id IN (SELECT lane_id FROM events WHERE status = 'dead')
			OR l.id IN (SELECT lane_id FROM effects WHERE status = 'approval')
			OR l.follow_seen LIKE '%"reminder_at"%'))
		SELECT `+laneCols+` FROM lanes WHERE state != 'closed' OR id IN may_raise
			OR id IN (SELECT id FROM lanes WHERE state = 'closed' AND id NOT IN may_raise
				ORDER BY updated_at DESC, id DESC LIMIT ?)
		ORDER BY created_at, id`, recent)
}

// CurrentRuns returns the current run of each of the lanes that has one, by
// lane.
func CurrentRuns(q Q, ids []string) (map[string]*Run, error) {
	rs, err := queryRuns(q, `id IN (SELECT current_run_id FROM lanes WHERE id `+inLanes+`)`, laneSet(ids))
	out := map[string]*Run{}
	for i := range rs {
		out[rs[i].LaneID] = &rs[i]
	}
	return out, err
}

// OpenDecisionsOf lists the lanes' open decisions by lane, each lane's in
// order.
func OpenDecisionsOf(q Q, ids []string) (map[string][]Decision, error) {
	ds, err := queryDecisions(q, `WHERE status = 'open' AND lane_id `+inLanes+` ORDER BY id`, laneSet(ids))
	out := map[string][]Decision{}
	for _, d := range ds {
		out[d.LaneID] = append(out[d.LaneID], d)
	}
	return out, err
}

// UnackedMessagesOf lists the lanes' unacked messages by lane, each lane's
// in order.
func UnackedMessagesOf(q Q, ids []string) (map[string][]Message, error) {
	ms, err := queryMessages(q, `WHERE acked_at = 0 AND lane_id `+inLanes+` ORDER BY lane_id, seq`, laneSet(ids))
	out := map[string][]Message{}
	for _, m := range ms {
		out[m.LaneID] = append(out[m.LaneID], m)
	}
	return out, err
}

// DeadEventsOf lists each lane's newest limit dead events, newest first.
func DeadEventsOf(q Q, ids []string, limit int) (map[string][]Event, error) {
	rows, err := q.Query(`SELECT `+eventCols+` FROM (SELECT *,
			ROW_NUMBER() OVER (PARTITION BY lane_id ORDER BY id DESC) AS n
			FROM events WHERE status = 'dead' AND lane_id `+inLanes+`)
		WHERE n <= ? ORDER BY id DESC`, laneSet(ids), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Event{}
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out[e.LaneID] = append(out[e.LaneID], *e)
	}
	return out, rows.Err()
}

// OutcomeActors returns, for each of the lanes with an outcome reason, who
// made its newest move that carried that reason, as MoveActor does.
func OutcomeActors(q Q, ids []string) (map[string]string, error) {
	rows, err := q.Query(`SELECT l.id, COALESCE((SELECT a.actor FROM audit a
			WHERE a.lane_id = l.id AND a.detail = l.outcome_reason AND a.before != a.after
			ORDER BY a.id DESC LIMIT 1), '')
		FROM lanes l WHERE l.outcome_reason != '' AND l.id `+inLanes, laneSet(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, actor string
		if err := rows.Scan(&id, &actor); err != nil {
			return nil, err
		}
		out[id] = actor
	}
	return out, rows.Err()
}
