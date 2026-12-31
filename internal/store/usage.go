package store

import (
	"database/sql"
	"errors"
	"strings"
)

// Usage statuses, as transcript.ReadUsage gives them.
const (
	UsageOK      = "ok"
	UsagePartial = "partial"
	UsageMissing = "missing"
)

// RunUsage is a run_usage row: what a run used, read from its transcript.
// See the table in schema.sql.
type RunUsage struct {
	RunID            int64
	Status           string
	Detail           string
	Model            string
	Effort           string
	ModelChanges     []string // each "from -> to (source)"
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostEstUSD       float64
	NanoAIU          int64
	PremiumRequests  float64
	Compactions      int
	ReadAt           int64
}

// SaveRunUsage stores u unless its run already has a row, and reports
// whether it did. A run's usage is read once.
func SaveRunUsage(q Q, u *RunUsage) (bool, error) {
	res, err := q.Exec(`INSERT INTO run_usage (run_id, status, detail, model, effort, model_changes, model_change,
		input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_est_usd, nano_aiu, premium_requests,
		compactions, read_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id) DO NOTHING`,
		u.RunID, u.Status, u.Detail, u.Model, u.Effort, len(u.ModelChanges), strings.Join(u.ModelChanges, "; "),
		u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.CostEstUSD, u.NanoAIU,
		u.PremiumRequests, u.Compactions, u.ReadAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// GetRunUsage is run id's usage row, or ErrNotFound.
func GetRunUsage(q Q, id int64) (*RunUsage, error) {
	var u RunUsage
	var changes string
	var n int
	err := q.QueryRow(`SELECT run_id, status, detail, model, effort, model_changes, model_change, input_tokens,
		output_tokens, cache_read_tokens, cache_write_tokens, cost_est_usd, nano_aiu, premium_requests, compactions,
		read_at FROM run_usage WHERE run_id = ?`, id).Scan(&u.RunID, &u.Status, &u.Detail, &u.Model, &u.Effort, &n,
		&changes, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens, &u.CostEstUSD, &u.NanoAIU,
		&u.PremiumRequests, &u.Compactions, &u.ReadAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if changes != "" {
		u.ModelChanges = strings.Split(changes, "; ")
	}
	return &u, nil
}

// Harvest is a run whose usage is still to be read, and From, when the run
// before it on the same transcript or harness session ended (0 for none).
// Its window in the file is from From to its own EndedAt.
type Harvest struct {
	Run  Run
	From int64
}

// NextHarvest is the oldest ended run with a transcript and no usage row,
// or nil. A launch that never started has no window, so it is skipped.
func NextHarvest(q Q) (*Harvest, error) {
	r, err := scanRun(q.QueryRow(`SELECT ` + runCols + ` FROM runs r WHERE transcript != '' AND ended_at != 0
		AND started_at != 0 AND NOT EXISTS (SELECT 1 FROM run_usage u WHERE u.run_id = r.id) ORDER BY id LIMIT 1`))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	h := &Harvest{Run: *r}
	// An earlier run of the same harness session wrote the same file even
	// when it ran before transcripts were recorded, so it is matched by
	// session too.
	err = q.QueryRow(`SELECT COALESCE(MAX(ended_at), 0) FROM runs WHERE id < ? AND started_at != 0
		AND (transcript = ? OR (lane_id = ? AND harness_session_id != '' AND harness_session_id = ?))`,
		r.ID, r.Transcript, r.LaneID, r.HarnessSessionID).Scan(&h.From)
	return h, err
}
