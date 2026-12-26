package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// PRVerdict is the typed verdict a PR review ends in (schema 1 of
// software-factory-skills' review and review-pr). The kernel stores it only
// once HeadSHA matches the head it fetched for the review.
type PRVerdict struct {
	Schema   int         `json:"schema"`
	HeadSHA  string      `json:"head_sha"`
	BaseSHA  string      `json:"base_sha"`
	Verdict  string      `json:"verdict"`
	Intent   string      `json:"intent"`
	Risk     *PRRisk     `json:"risk"`
	Findings []PRFinding `json:"findings"`
	Coverage *PRCoverage `json:"coverage"`
}

// PRRisk is the review's risk level, low, medium or high, and its one-line
// reason.
type PRRisk struct {
	Level  string `json:"level"`
	Reason string `json:"reason"`
}

// RiskLevel is the verdict's risk level, or "" if it has none.
func (v *PRVerdict) RiskLevel() string {
	if v.Risk == nil {
		return ""
	}
	return v.Risk.Level
}

// PRFinding is one finding of a PRVerdict.
type PRFinding struct {
	Severity   string `json:"severity"`
	Where      string `json:"where"`
	Text       string `json:"text"`
	Confidence *int   `json:"confidence"`
}

// PRCoverage is what the review read and what it left unread.
type PRCoverage struct {
	Reviewed   []string `json:"reviewed"`
	Unreviewed []string `json:"unreviewed"`
}

// Count is how many findings have severity sev.
func (v *PRVerdict) Count(sev string) int {
	n := 0
	for _, f := range v.Findings {
		if f.Severity == sev {
			n++
		}
	}
	return n
}

// Clean is an approve with no blocking, should_fix or ask_user finding and
// no path left unreviewed.
func (v *PRVerdict) Clean() bool {
	return v.Verdict == "approve" && v.Count("blocking")+v.Count("should_fix")+v.Count("ask_user") == 0 &&
		(v.Coverage == nil || len(v.Coverage.Unreviewed) == 0)
}

// Summary is the verdict in one line, such as
// "request_changes at abc1234, risk medium: 1 blocking, 0 should_fix, 0 ask_user, 2 nit".
func (v *PRVerdict) Summary() string {
	what := v.Verdict
	if v.Clean() {
		what = "approve (clean)"
	}
	return fmt.Sprintf("%s at %s, risk %s: %d blocking, %d should_fix, %d ask_user, %d nit", what,
		v.HeadSHA[:min(7, len(v.HeadSHA))], v.RiskLevel(), v.Count("blocking"), v.Count("should_fix"), v.Count("ask_user"),
		v.Count("nit"))
}

// actOrder ranks the severities a captain acts on, most severe first.
var actOrder = []string{"blocking", "should_fix", "ask_user"}

// ToAct lists the blocking, should_fix and ask_user findings, in that
// order, leaving out nits.
func (v *PRVerdict) ToAct() []PRFinding {
	var out []PRFinding
	for _, sev := range actOrder {
		for _, f := range v.Findings {
			if f.Severity == sev {
				out = append(out, f)
			}
		}
	}
	return out
}

// Line is the finding on one line: severity, where, then what.
func (f PRFinding) Line() string {
	return fmt.Sprintf("%s %s: %s", f.Severity, f.Where, f.Text)
}

// StoredPRVerdict is a PRVerdict as stored against its lane and PR head.
type StoredPRVerdict struct {
	Lane    string
	Repo    string
	PR      int
	Head    string
	At      int64
	Verdict PRVerdict
}

// SavePRVerdict records lane's verdict on PR pr at head, replacing any
// earlier one of that lane's.
func SavePRVerdict(q Q, lane, repo string, pr int, head string, v PRVerdict, at int64) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = q.Exec(`INSERT INTO pr_verdicts (lane_id, repo, pr, head, verdict, at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(lane_id) DO UPDATE SET repo = excluded.repo, pr = excluded.pr, head = excluded.head,
		verdict = excluded.verdict, at = excluded.at`, lane, repo, pr, head, string(b), at)
	return err
}

// ClearPRVerdict drops lane's verdict, as a later report without a valid one
// replaces it.
func ClearPRVerdict(q Q, lane string) error {
	_, err := q.Exec(`DELETE FROM pr_verdicts WHERE lane_id = ?`, lane)
	return err
}

// LanePRVerdict is lane's stored verdict, or ErrNotFound.
func LanePRVerdict(q Q, lane string) (*StoredPRVerdict, error) {
	return scanPRVerdict(q.QueryRow(`SELECT lane_id, repo, pr, head, verdict, at FROM pr_verdicts WHERE lane_id = ?`, lane))
}

// HeadPRVerdict is the newest verdict any lane stored on PR pr of repo at
// head, or ErrNotFound.
func HeadPRVerdict(q Q, repo string, pr int, head string) (*StoredPRVerdict, error) {
	return scanPRVerdict(q.QueryRow(`SELECT lane_id, repo, pr, head, verdict, at FROM pr_verdicts
		WHERE repo = ? AND pr = ? AND head = ? ORDER BY at DESC, lane_id DESC LIMIT 1`, repo, pr, head))
}

func scanPRVerdict(row *sql.Row) (*StoredPRVerdict, error) {
	var s StoredPRVerdict
	var v string
	err := row.Scan(&s.Lane, &s.Repo, &s.PR, &s.Head, &v, &s.At)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(v), &s.Verdict); err != nil {
		return nil, fmt.Errorf("lane %s: stored PR verdict: %w", s.Lane, err)
	}
	return &s, nil
}
