package store

import "strings"

// ScoreRow is how the dev lanes on one skills version did. Skills is "none"
// for lanes that loaded no pack. A ratio is nil when what it divides by is 0.
type ScoreRow struct {
	Skills       string `json:"skills"`
	Lanes        int    `json:"lanes"`
	Checked      int    `json:"checked"`    // lanes whose checks ran
	FirstPass    int    `json:"first_pass"` // of those, lanes that passed the first time
	PRs          int    `json:"prs"`
	Blocking     int    `json:"blocking"` // blocking review findings on the lanes with a PR
	Merged       int    `json:"merged"`
	FollowRounds int    `json:"follow_rounds"` // fix rounds on the merged PRs
	Questions    int    `json:"questions"`     // asked on the lanes with a PR
	Rulings      int    `json:"rulings"`
	Undone       int    `json:"undone"`

	FirstPassRate  *float64 `json:"first_pass_rate"`
	BlockingPerPR  *float64 `json:"blocking_per_pr"`
	FollowPerMerge *float64 `json:"follow_rounds_per_merge"`
	QuestionsPerPR *float64 `json:"questions_per_pr"`
}

// scoreLanes is the dev lanes created at or after since, with their skills
// label, whether their PR merged, and their blocking review findings. A
// review without severities that asked for changes counts as one.
const scoreLanes = `WITH d AS (
	SELECT l.id, l.title, l.first_check, l.pr_url, l.follow_total, l.created_at,
		CASE WHEN l.skills = '' THEN 'none' ELSE l.skills END AS sk,
		(l.follow_end = 'merged' OR EXISTS (SELECT 1 FROM forge_prs f WHERE f.lane_id = l.id
			AND json_valid(f.status) AND json_extract(f.status, '$.state') = 'MERGED')) AS merged,
		(SELECT coalesce(sum(CASE WHEN r.verdict != 'changes' THEN 0
			WHEN r.severities THEN (SELECT count(*) FROM json_each(CASE WHEN json_valid(r.findings) THEN r.findings ELSE '[]' END) j
				WHERE json_extract(j.value, '$.severity') = 'blocking')
			ELSE 1 END), 0) FROM lanes r WHERE r.pack = 'review' AND r.review_of = l.id) AS blocking,
		(SELECT count(*) FROM decisions q WHERE q.lane_id = l.id) AS questions,
		(SELECT count(*) FROM rulings u WHERE u.lane_id = l.id) AS rulings,
		(SELECT count(*) FROM rulings u WHERE u.lane_id = l.id AND u.undone_at != 0) AS undone
	FROM lanes l WHERE l.pack = 'dev' AND l.created_at >= ?)`

// Scorecard scores the dev lanes created at or after since (0 is all of
// them) by the skills version they loaded, oldest version first. The per-PR
// counts take only lanes that reached a PR, as their ratios divide by those.
func Scorecard(q Q, since int64) ([]ScoreRow, error) {
	rows, err := q.Query(scoreLanes+` SELECT sk, count(*), sum(first_check != ''), sum(first_check = 'pass'),
		sum(pr_url != ''), sum(CASE WHEN pr_url != '' THEN blocking ELSE 0 END), sum(merged), sum(CASE WHEN merged THEN follow_total ELSE 0 END),
		sum(CASE WHEN pr_url != '' THEN questions ELSE 0 END), sum(rulings), sum(undone)
		FROM d GROUP BY sk ORDER BY min(created_at), sk`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ScoreRow
	for rows.Next() {
		var r ScoreRow
		if err := rows.Scan(&r.Skills, &r.Lanes, &r.Checked, &r.FirstPass, &r.PRs, &r.Blocking, &r.Merged, &r.FollowRounds,
			&r.Questions, &r.Rulings, &r.Undone); err != nil {
			return nil, err
		}
		r.FirstPassRate = per(r.FirstPass, r.Checked)
		r.BlockingPerPR = per(r.Blocking, r.PRs)
		r.FollowPerMerge = per(r.FollowRounds, r.Merged)
		r.QuestionsPerPR = per(r.Questions, r.PRs)
		out = append(out, r)
	}
	return out, rows.Err()
}

func per(n, d int) *float64 {
	if d == 0 {
		return nil
	}
	f := float64(n) / float64(d)
	return &f
}

// LaneSkills counts report and review lanes by kind and loaded version,
// without adding them to the dev metrics.
type LaneSkills struct {
	Kind   string `json:"kind"`
	Skills string `json:"skills"`
	Lanes  int    `json:"lanes"`
}

// ScoreLaneSkills groups report and review lanes with a recorded run by kind
// and version, oldest group first.
func ScoreLaneSkills(q Q, since int64) ([]LaneSkills, error) {
	rows, err := q.Query(`SELECT pack, CASE WHEN skills = '' THEN 'none' ELSE skills END AS sk, count(*)
		FROM lanes WHERE pack IN ('report', 'review') AND created_at >= ?
			AND EXISTS (SELECT 1 FROM runs WHERE runs.lane_id = lanes.id)
		GROUP BY pack, sk ORDER BY min(created_at), pack, sk`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LaneSkills
	for rows.Next() {
		var l LaneSkills
		if err := rows.Scan(&l.Kind, &l.Skills, &l.Lanes); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// LaneFailure is a scored lane that went wrong somewhere: its first check
// failed, a review blocked it, its worker asked a question, or the user undid
// one of its rulings. The texts are the workers'.
type LaneFailure struct {
	LaneID     string   `json:"lane"`
	Title      string   `json:"title"`
	Skills     string   `json:"skills"`
	FirstCheck string   `json:"first_check"`
	Blocking   []string `json:"blocking,omitempty"`
	Questions  []string `json:"questions,omitempty"`
	Undone     []Ruling `json:"undone_rulings,omitempty"`
}

// ScoreFailures lists the lanes Scorecard(since) scores that went wrong,
// oldest first.
func ScoreFailures(q Q, since int64) ([]LaneFailure, error) {
	rows, err := q.Query(scoreLanes+` SELECT id, title, sk, first_check FROM d
		WHERE first_check = 'fail' OR blocking > 0 OR questions > 0 OR undone > 0 ORDER BY created_at, id`, since)
	if err != nil {
		return nil, err
	}
	var out []LaneFailure
	for rows.Next() {
		var f LaneFailure
		if err := rows.Scan(&f.LaneID, &f.Title, &f.Skills, &f.FirstCheck); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		f := &out[i]
		if f.Blocking, err = blockingFindings(q, f.LaneID); err != nil {
			return nil, err
		}
		if f.Questions, err = strs(q, `SELECT question FROM decisions WHERE lane_id = ? ORDER BY id`, f.LaneID); err != nil {
			return nil, err
		}
		rs, err := LaneRulings(q, f.LaneID)
		if err != nil {
			return nil, err
		}
		for _, r := range rs {
			if r.UndoneAt != 0 {
				f.Undone = append(f.Undone, r)
			}
		}
	}
	return out, nil
}

// blockingFindings is the blocking findings of a dev lane's reviews, oldest
// review first: "where: text" each, or the findings of a review without
// severities that asked for changes.
func blockingFindings(q Q, laneID string) ([]string, error) {
	rows, err := q.Query(`SELECT `+laneCols+` FROM lanes WHERE pack = 'review' AND review_of = ? AND verdict = 'changes'
		ORDER BY created_at, id`, laneID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		r, err := scanLane(rows)
		if err != nil {
			return nil, err
		}
		if !r.Severities {
			out = append(out, r.Report)
			continue
		}
		for _, f := range r.Findings {
			if f.Severity == "blocking" {
				out = append(out, strings.TrimPrefix(f.Where+": "+f.Text, ": "))
			}
		}
	}
	return out, rows.Err()
}

func strs(q Q, query string, args ...any) ([]string, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Ratio is N out of D.
type Ratio struct {
	N int `json:"n"`
	D int `json:"d"`
}

// GroupWait is how long the items recorded in one attention group waited
// before they cleared, in seconds, by nearest rank.
type GroupWait struct {
	Group   string `json:"group"`
	Cleared int    `json:"cleared"`
	P50     int64  `json:"p50"`
	P90     int64  `json:"p90"`
}

// AttentionScore is how often the user's attention was overridden or
// stood in for, and how long items waited on it. Each count takes what was
// asked, decided or recorded at or after since.
type AttentionScore struct {
	ReviewLimit  Ratio       `json:"review_limit_ship_anyway"`        // review-limit questions answered ship anyway, of all asked
	DiffSize     Ratio       `json:"diff_size_deliver_anyway"`        // diff-size questions answered deliver anyway, of all asked
	NoChecks     Ratio       `json:"no_checks_deliver_without"`       // no-checks questions answered deliver without checks, of all asked
	JudgeAnswers Ratio       `json:"worker_questions_judge_answered"` // worker questions the judge answered, of all answered
	ModelProceed Ratio       `json:"judge_proceed_model_tier"`        // applied proceed verdicts from a model tier, of all applied
	DecideCalls  Ratio       `json:"away_decide_calls"`               // judgement calls under decide, of all away actions
	Waits        []GroupWait `json:"waits"`
	// ReviewMinutes is "not measured": the kernel can't see how long the
	// user spends reviewing a PR.
	ReviewMinutes string `json:"human_review_minutes_per_pr"`
}

// ScoreAttention counts AttentionScore's overrides and waits since then. A
// kernel question is told apart by its options. An item recorded before
// cleared_at existed has -1 there, and one still open 0, so neither is a
// wait.
func ScoreAttention(q Q, since int64) (AttentionScore, error) {
	a := AttentionScore{ReviewMinutes: "not measured"}
	err := q.QueryRow(`WITH k AS (
		SELECT json_extract(options, '$[0]') AS o0, json_extract(options, '$[1]') AS o1, trim(answer, ' ' || char(9, 10, 13)) AS ans, status
		FROM decisions WHERE asker = 'kernel' AND created_at >= ? AND json_valid(options))
		SELECT
			(SELECT count(*) FROM k WHERE o0 = 'ship anyway'),
			(SELECT count(*) FROM k WHERE o0 = 'ship anyway' AND status = 'answered' AND ans = 'ship anyway'),
			(SELECT count(*) FROM k WHERE o0 = 'deliver anyway' AND o1 IN ('split', 'revise')),
			(SELECT count(*) FROM k WHERE o0 = 'deliver anyway' AND o1 IN ('split', 'revise') AND status = 'answered'
				AND ans = 'deliver anyway'),
			(SELECT count(*) FROM k WHERE o1 = 'deliver without checks'),
			(SELECT count(*) FROM k WHERE o1 = 'deliver without checks' AND status = 'answered' AND ans = 'deliver without checks'),
			(SELECT count(*) FROM decisions WHERE asker = 'worker' AND status = 'answered' AND created_at >= ?),
			(SELECT count(*) FROM decisions WHERE asker = 'worker' AND status = 'answered' AND verdict_id != 0 AND created_at >= ?),
			(SELECT count(*) FROM verdicts WHERE action = 'proceed' AND status = 'applied' AND decided_at >= ?),
			(SELECT count(*) FROM verdicts WHERE action = 'proceed' AND status = 'applied' AND tier != 'rule' AND decided_at >= ?),
			(SELECT count(*) FROM away_actions WHERE at >= ?),
			(SELECT count(*) FROM away_actions WHERE question != '' AND at >= ?)`,
		since, since, since, since, since, since, since).Scan(
		&a.ReviewLimit.D, &a.ReviewLimit.N, &a.DiffSize.D, &a.DiffSize.N, &a.NoChecks.D, &a.NoChecks.N,
		&a.JudgeAnswers.D, &a.JudgeAnswers.N, &a.ModelProceed.D, &a.ModelProceed.N, &a.DecideCalls.D, &a.DecideCalls.N)
	if err != nil {
		return a, err
	}
	rows, err := q.Query(`SELECT grp, cleared_at - created_at FROM attention
		WHERE cleared_at > 0 AND created_at >= ? ORDER BY grp, 2`, since)
	if err != nil {
		return a, err
	}
	defer rows.Close()
	waits := map[string][]int64{}
	var groups []string
	for rows.Next() {
		var g string
		var w int64
		if err := rows.Scan(&g, &w); err != nil {
			return a, err
		}
		if waits[g] == nil {
			groups = append(groups, g)
		}
		waits[g] = append(waits[g], w)
	}
	for _, g := range groups {
		ws := waits[g]
		a.Waits = append(a.Waits, GroupWait{Group: g, Cleared: len(ws), P50: rank(ws, 50), P90: rank(ws, 90)})
	}
	return a, rows.Err()
}

// rank is the p-th percentile of sorted by nearest rank.
func rank(sorted []int64, p int) int64 {
	i := (p*len(sorted) + 99) / 100
	return sorted[max(i, 1)-1]
}
