package store

import (
	"database/sql"
	"errors"
	"strings"
)

// ForgePR is the forge poller's record of one lane's PR.
type ForgePR struct {
	LaneID    string
	PRURL     string
	Status    string // devlane.PRStatus as JSON, "" before the first good read
	ReadAt    int64
	PolledAt  int64
	NextAt    int64
	Failures  int
	LastError string
	Finished  bool
	// StableHead is the PR head two reads in a row have shown, or "", and
	// StableAt is when it settled. A head that differs from it has moved
	// since the read before.
	StableHead string
	StableAt   int64
	// NotFound counts the failed reads in a row that found no PR (HTTP 404),
	// the first at NotFoundSince.
	NotFound      int
	NotFoundSince int64
}

const forgeCols = `lane_id, pr_url, status, read_at, polled_at, next_at, failures, last_error, finished, stable_head, stable_at,
	not_found, not_found_since`

func scanForgePR(sc interface{ Scan(...any) error }) (*ForgePR, error) {
	var f ForgePR
	err := sc.Scan(&f.LaneID, &f.PRURL, &f.Status, &f.ReadAt, &f.PolledAt, &f.NextAt, &f.Failures, &f.LastError,
		&f.Finished, &f.StableHead, &f.StableAt, &f.NotFound, &f.NotFoundSince)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &f, err
}

func GetForgePR(q Q, laneID string) (*ForgePR, error) {
	return scanForgePR(q.QueryRow(`SELECT `+forgeCols+` FROM forge_prs WHERE lane_id = ?`, laneID))
}

func SaveForgePR(q Q, f *ForgePR) error {
	_, err := q.Exec(`INSERT INTO forge_prs (`+forgeCols+`)
		VALUES (?,`+stalePRURLSQL("?")+`,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (lane_id) DO UPDATE SET pr_url = excluded.pr_url, status = excluded.status,
		read_at = excluded.read_at, polled_at = excluded.polled_at, next_at = excluded.next_at,
		failures = excluded.failures, last_error = excluded.last_error, finished = excluded.finished,
		stable_head = excluded.stable_head, stable_at = excluded.stable_at,
		not_found = excluded.not_found, not_found_since = excluded.not_found_since`,
		f.LaneID, f.LaneID, f.PRURL, f.PRURL, f.Status, f.ReadAt, f.PolledAt, f.NextAt, f.Failures, f.LastError, f.Finished,
		f.StableHead, f.StableAt, f.NotFound, f.NotFoundSince)
	if err != nil {
		return err
	}
	f.PRURL, err = CanonicalLanePRURL(q, f.LaneID, f.PRURL)
	return err
}

// OpenForgePRs is every record whose PR the poller still watches, by lane.
func OpenForgePRs(q Q) (map[string]*ForgePR, error) {
	return queryForgePRs(q, `WHERE finished = 0`)
}

// ForgePRsOf is the records of the given lanes, finished or not, by lane.
func ForgePRsOf(q Q, laneIDs []string) (map[string]*ForgePR, error) {
	return queryForgePRs(q, `WHERE lane_id `+inLanes, laneSet(laneIDs))
}

func queryForgePRs(q Q, where string, args ...any) (map[string]*ForgePR, error) {
	rows, err := q.Query(`SELECT `+forgeCols+` FROM forge_prs `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*ForgePR{}
	for rows.Next() {
		f, err := scanForgePR(rows)
		if err != nil {
			return nil, err
		}
		out[f.LaneID] = f
	}
	return out, rows.Err()
}

// PRReportLanes lists the report lanes on a PR, oldest first, in every
// state, so a cleaned-up review still counts as one.
func PRReportLanes(q Q) ([]Lane, error) {
	return queryLanes(q, `SELECT `+laneCols+` FROM lanes WHERE pack = 'report' AND pr > 0 ORDER BY created_at, id`)
}

// ForgeDue lists the lanes whose PR is due a poll at now: delivered to a PR,
// done, closed or failed, or followed (following, or parked for its PR), and
// not yet seen merged or closed. A lane whose recorded PR changed since its
// last read is due at once.
func ForgeDue(q Q, now int64) ([]Lane, error) {
	rows, err := q.Query(`SELECT `+prefixed("l.", laneCols)+` FROM lanes l LEFT JOIN forge_prs f ON f.lane_id = l.id
		WHERE l.pr_url != '' AND (l.state IN ('done', 'closed', 'failed', 'following')
			OR (l.state = 'parked' AND (l.parked_reason = 'follow'
				OR (l.parked_reason = 'decision' AND l.follow_round != '' AND l.follow != 'off'))))
		AND (f.lane_id IS NULL OR f.pr_url != l.pr_url OR (f.finished = 0 AND f.next_at <= ?))
		ORDER BY COALESCE(f.next_at, 0), l.created_at, l.id`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Lane
	for rows.Next() {
		l, err := scanLane(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}

// ForgeVerdicts lists the forge poller's verdicts on lanes whose PR it still
// watches, oldest first.
func ForgeVerdicts(q Q) ([]Verdict, error) {
	return queryVerdicts(q, `WHERE lane_id IN (SELECT lane_id FROM forge_prs WHERE finished = 0)
		AND action IN ('escalate', 'recommend_merge')
		AND (class IN ('ci_red', 'ci_green', 'merge_conflict') OR (class = 'review_done' AND subject_occurrence LIKE 'forge:%'))
		ORDER BY id`)
}

// prefixed puts p before each column in cols.
func prefixed(p, cols string) string {
	parts := strings.Split(cols, ",")
	for i, c := range parts {
		parts[i] = p + strings.TrimSpace(c)
	}
	return strings.Join(parts, ", ")
}

// ReopenForgePR makes lane laneID's PR due a read at once, even one the
// poller saw merged or closed or stopped reading as not found, for a lane the
// captain starts following. Its failure counts start again.
func ReopenForgePR(q Q, laneID string) error {
	_, err := q.Exec(`UPDATE forge_prs SET finished = 0, next_at = 0, failures = 0, not_found = 0, not_found_since = 0
		WHERE lane_id = ?`, laneID)
	return err
}

// FinishForgePR stops the poller reading lane laneID's PR prURL. It reports
// whether a record was still open.
func FinishForgePR(q Q, laneID, prURL string) (bool, error) {
	r, err := q.Exec(`UPDATE forge_prs SET finished = 1 WHERE lane_id = ? AND pr_url = ? AND finished = 0`, laneID, prURL)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n > 0, err
}

// OpenPRCounts is how many PRs each workspace has open: records the poller
// still reads, of lanes that are done or follow their PR. A workspace with
// none is missing from the map.
func OpenPRCounts(q Q) (map[int64]int, error) {
	rows, err := q.Query(`SELECT l.workspace_id, COUNT(*) FROM forge_prs f JOIN lanes l ON l.id = f.lane_id
		WHERE f.finished = 0 AND l.state IN ('done', 'following') GROUP BY l.workspace_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var ws int64
		var n int
		if err := rows.Scan(&ws, &n); err != nil {
			return nil, err
		}
		out[ws] = n
	}
	return out, rows.Err()
}
