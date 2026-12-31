package store

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// MetricsBy lists the lane fields Metrics can group by.
var MetricsBy = []string{"pack", "harness", "model", "effort"}

// Unset is the group of lanes whose grouping field is empty.
const Unset = "(unset)"

// staleAfter is how long a lane sits in one state, or a followed PR goes
// without a good read, before Metrics calls it stale.
const staleAfter = 24 * 60 * 60

// liveStates are the states a lane can sit in waiting on something, in the
// order Metrics reports them. The others end the lane until a captain acts.
var liveStates = []string{"queued", "running", "parked", "verifying", "following"}

// Metrics is how the kernel did between Since and Until, read from ak.db
// alone. Staleness is as of Until, whatever the window.
type Metrics struct {
	Since  int64          `json:"since"`
	Until  int64          `json:"until"`
	By     string         `json:"by,omitempty"`
	Groups []MetricsGroup `json:"groups"`
	// RunsWithoutStart counts the runs in the whole database with started_at
	// 0. No window or group can place them, so concurrency leaves them out.
	RunsWithoutStart int `json:"runs_without_start"`
	// Continuity is the whole kernel's, whatever the group or workspace.
	Continuity Continuity `json:"continuity"`
}

// Continuity counts the leader starts in the window by why the last leader
// went away. A restart in place and a clean stop are planned. RecordedSince
// is the first leader start recorded, 0 for none: before it, neither leader
// starts nor queue holds were recorded, so a window reaching back past it
// counts only part of them.
type Continuity struct {
	RecordedSince   int64   `json:"recorded_since"`
	PlannedRestarts int     `json:"planned_restarts"`
	Crashes         int     `json:"crashes"`
	Reboots         int     `json:"reboots"`
	DownMinutes     float64 `json:"down_minutes"` // no leader running, over those starts
}

// HoldWait times the holds of one class (see ActionLaunchHeld) that ended
// in the window, at their full length.
type HoldWait struct {
	Class string   `json:"class"`
	Holds int      `json:"holds_ended"`
	P50   *float64 `json:"p50_minutes"`
	P90   *float64 `json:"p90_minutes"`
}

// MetricsGroup is one group's numbers. Key is "all" when Metrics doesn't
// group. A duration is in minutes, and nil when there was nothing to measure.
type MetricsGroup struct {
	Key         string      `json:"key"`
	Velocity    Velocity    `json:"velocity"`
	States      []StateTime `json:"time_in_state"`
	Stale       Staleness   `json:"staleness"`
	Reliability Reliability `json:"reliability"`
	Flake       Flake       `json:"flake"`
	Concurrency Concurrency `json:"concurrency"`
	QueueWait   []HoldWait  `json:"queue_wait"`
	Usage       Usage       `json:"usage"`
}

// Velocity times lanes from creation to their PR opening (the first follow)
// and to its merge, for PRs that opened or merged in the window.
type Velocity struct {
	PRs            int      `json:"prs_opened"`
	ToPRP50        *float64 `json:"to_pr_p50_minutes"`
	ToPRP90        *float64 `json:"to_pr_p90_minutes"`
	Merged         int      `json:"merged"`
	ToMergeP50     *float64 `json:"to_merge_p50_minutes"`
	ToMergeP90     *float64 `json:"to_merge_p90_minutes"`
	Rounds         int      `json:"pr_rounds"` // follow-up rounds the merged PRs took
	RoundsPerMerge *float64 `json:"pr_rounds_per_merge"`
}

// StateTime is the time lanes spent in one state inside the window. P50 is
// over the visits that ended in the window, at their full length.
type StateTime struct {
	State        string   `json:"state"`
	TotalMinutes float64  `json:"total_minutes"`
	Visits       int      `json:"visits_ended"`
	P50          *float64 `json:"p50_minutes"`
}

// Staleness counts lanes that have sat in a live state over staleAfter, and
// followed PRs whose last good forge read is older than that.
type Staleness struct {
	Lanes     []StateCount `json:"lanes"`
	PRsUnread int          `json:"prs_unread"`
}

type StateCount struct {
	State string `json:"state"`
	Lanes int    `json:"lanes"`
}

// Reliability counts what went wrong in the window: lanes that failed, by
// the audit action that failed them, captain retries, runs the kernel found
// lost, and events that went dead.
type Reliability struct {
	Failed     int          `json:"failed"`
	FailedBy   []CauseCount `json:"failed_by"`
	Retries    int          `json:"retries"`
	LostRuns   int          `json:"lost_runs"`
	DeadEvents int          `json:"dead_events"`
}

type CauseCount struct {
	Cause string `json:"cause"`
	Lanes int    `json:"lanes"`
}

// Flake is a proxy: a kernel check run that failed in the window and later
// passed on the same head with the same commands. Nothing reruns a check to
// tell, so a worker that pushed nothing and was lucky counts too.
type Flake struct {
	FailedChecks int `json:"failed_checks"`
	Flaky        int `json:"flaky"`
	Lanes        int `json:"lanes"`
}

// Concurrency is over runs from started_at to ended_at, or to Until for one
// still going.
type Concurrency struct {
	Peak int     `json:"peak"`
	Avg  float64 `json:"avg"`
}

// UsageSource labels every Usage number: the harness wrote it in its
// transcript, and the kernel checks none of it.
const UsageSource = "reported by the agent's transcript, estimate"

// Usage sums what the runs that ended in the window used (run_usage), with
// Source saying where the numbers come from. NotRecorded counts the runs
// with no usage row: launched before usage was kept, on a harness with no
// transcript the kernel reads, or not read yet. Partial counts the rows a
// read couldn't take whole, missing files included.
type Usage struct {
	Source           string  `json:"source"`
	Runs             int     `json:"runs"`
	NotRecorded      int     `json:"not_recorded"`
	Partial          int     `json:"partial"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	CostEstUSD       float64 `json:"cost_est_usd"`
	NanoAIU          int64   `json:"nano_aiu"`
	PremiumRequests  float64 `json:"premium_requests"`
	ModelMismatches  int     `json:"model_mismatches"`
}

// LaneMetrics reads the metrics for the window from since to now, grouped by
// one of MetricsBy, or not at all when by is empty. It only reads.
func LaneMetrics(q Q, now, since int64, by string) (*Metrics, error) {
	return LaneMetricsIn(q, now, since, by, -1)
}

// LaneMetricsIn is LaneMetrics for the lanes of workspace ws, or of every
// workspace when ws is -1. Rows with no lane, like a lane-less dead event,
// count in every workspace, and RunsWithoutStart is the whole database's.
func LaneMetricsIn(q Q, now, since int64, by string, ws int64) (*Metrics, error) {
	m := &Metrics{Since: since, Until: now, By: by, Groups: []MetricsGroup{}}
	keys, err := laneKeys(q, by)
	if err != nil {
		return nil, err
	}
	acc := newMetricsAcc(by, keys)
	if ws >= 0 {
		if acc.in, err = workspaceLanes(q, ws); err != nil {
			return nil, err
		}
	}
	for _, f := range []func(Q, *Metrics, *metricsAcc) error{velocity, statesAndStaleness, unreadPRs, reliability, flake, concurrency, queueWait,
		continuity, usage} {
		if err := f(q, m, acc); err != nil {
			return nil, err
		}
	}
	m.Groups = acc.groups()
	return m, nil
}

// laneKeys maps each lane to its group. For model and effort, a lane's
// latest run with one set wins, since that is what actually ran, and a lane
// with none falls back to its own field.
func laneKeys(q Q, by string) (map[string]string, error) {
	col := ""
	switch by {
	case "":
		return nil, nil
	case "pack", "harness":
		col = "l." + by
	case "model", "effort":
		own := "l.model"
		if by == "effort" {
			own = "l.reasoning_effort"
		}
		col = fmt.Sprintf(`coalesce((SELECT r.%s FROM runs r WHERE r.lane_id = l.id AND r.%s != ''
			ORDER BY r.incarnation DESC LIMIT 1), %s)`, by, by, own)
	default:
		return nil, fmt.Errorf("can't group by %q; use one of %s", by, strings.Join(MetricsBy, ", "))
	}
	rows, err := q.Query(`SELECT l.id, ` + col + ` FROM lanes l`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := map[string]string{}
	for rows.Next() {
		var id, k string
		if err := rows.Scan(&id, &k); err != nil {
			return nil, err
		}
		keys[id] = k
	}
	return keys, rows.Err()
}

type groupAcc struct {
	toPR, toMerge []float64
	rounds        int
	stateTotal    map[string]int64
	stateVisits   map[string][]float64
	stale         map[string]int
	prsUnread     int
	rel           Reliability
	failedBy      map[string]int
	flake         Flake
	flakeLanes    map[string]bool
	intervals     [][2]int64
	concurrency   Concurrency
	holds         map[string][]float64
	usage         Usage
}

type metricsAcc struct {
	by   string
	keys map[string]string
	g    map[string]*groupAcc
	in   map[string]bool // the lanes counted, nil for every lane
}

// workspaceLanes is the set of lane ids in workspace ws.
func workspaceLanes(q Q, ws int64) (map[string]bool, error) {
	rows, err := q.Query(`SELECT id FROM lanes WHERE workspace_id = ?`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	in := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		in[id] = true
	}
	return in, rows.Err()
}

// skip says whether lane id is outside the workspace filter. A row with no
// lane is in every workspace.
func (a *metricsAcc) skip(id string) bool { return a.in != nil && id != "" && !a.in[id] }

func newMetricsAcc(by string, keys map[string]string) *metricsAcc {
	a := &metricsAcc{by: by, keys: keys, g: map[string]*groupAcc{}}
	if by == "" {
		a.lane("")
	}
	return a
}

// lane is the group lane id adds to, made on first use.
func (a *metricsAcc) lane(id string) *groupAcc {
	k := "all"
	if a.by != "" {
		if k = a.keys[id]; k == "" {
			k = Unset
		}
	}
	g := a.g[k]
	if g == nil {
		g = &groupAcc{stateTotal: map[string]int64{}, stateVisits: map[string][]float64{}, stale: map[string]int{},
			failedBy: map[string]int{}, flakeLanes: map[string]bool{}, holds: map[string][]float64{}}
		a.g[k] = g
	}
	return g
}

func (a *metricsAcc) groups() []MetricsGroup {
	keys := make([]string, 0, len(a.g))
	for k := range a.g {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if (keys[i] == Unset) != (keys[j] == Unset) {
			return keys[j] == Unset
		}
		return keys[i] < keys[j]
	})
	out := []MetricsGroup{}
	for _, k := range keys {
		out = append(out, a.g[k].group(k))
	}
	return out
}

func (g *groupAcc) group(key string) MetricsGroup {
	sort.Float64s(g.toPR)
	sort.Float64s(g.toMerge)
	v := Velocity{PRs: len(g.toPR), ToPRP50: percentile(g.toPR, 50), ToPRP90: percentile(g.toPR, 90),
		Merged: len(g.toMerge), ToMergeP50: percentile(g.toMerge, 50), ToMergeP90: percentile(g.toMerge, 90),
		Rounds: g.rounds, RoundsPerMerge: per(g.rounds, len(g.toMerge))}
	out := MetricsGroup{Key: key, Velocity: v, States: []StateTime{}, Stale: Staleness{Lanes: []StateCount{}, PRsUnread: g.prsUnread}}
	for _, s := range liveStates {
		vs := g.stateVisits[s]
		sort.Float64s(vs)
		out.States = append(out.States, StateTime{State: s, TotalMinutes: minutes(g.stateTotal[s]), Visits: len(vs),
			P50: percentile(vs, 50)})
		out.Stale.Lanes = append(out.Stale.Lanes, StateCount{State: s, Lanes: g.stale[s]})
	}
	out.Reliability = g.rel
	out.Reliability.FailedBy = []CauseCount{}
	for c, n := range g.failedBy {
		out.Reliability.FailedBy = append(out.Reliability.FailedBy, CauseCount{Cause: c, Lanes: n})
	}
	sort.Slice(out.Reliability.FailedBy, func(i, j int) bool {
		a, b := out.Reliability.FailedBy[i], out.Reliability.FailedBy[j]
		return a.Lanes > b.Lanes || a.Lanes == b.Lanes && a.Cause < b.Cause
	})
	out.Flake = g.flake
	out.Flake.Lanes = len(g.flakeLanes)
	out.Concurrency = g.concurrency
	out.QueueWait = []HoldWait{}
	for c, ws := range g.holds {
		sort.Float64s(ws)
		out.QueueWait = append(out.QueueWait, HoldWait{Class: c, Holds: len(ws), P50: percentile(ws, 50), P90: percentile(ws, 90)})
	}
	sort.Slice(out.QueueWait, func(i, j int) bool { return out.QueueWait[i].Class < out.QueueWait[j].Class })
	out.Usage = g.usage
	out.Usage.Source = UsageSource
	return out
}

func minutes(sec int64) float64 { return math.Round(float64(sec)/60*10) / 10 }

// percentile is the nearest-rank p-th percentile of sorted, or nil when it
// is empty.
func percentile(sorted []float64, p int) *float64 {
	if len(sorted) == 0 {
		return nil
	}
	i := (p*len(sorted)+99)/100 - 1
	v := sorted[max(i, 0)]
	return &v
}

// velocity times each lane whose PR opened or merged in the window. A lane
// may follow more than once (after a park), so its first follow is when its
// PR opened. A PR the kernel adopted rather than opened is left out: its
// lane was made when the PR already existed.
func velocity(q Q, m *Metrics, a *metricsAcc) error {
	rows, err := q.Query(`SELECT l.id, l.created_at,
		coalesce((SELECT min(at) FROM audit x WHERE x.lane_id = l.id AND x.action = 'follow'), 0),
		coalesce((SELECT min(at) FROM audit x WHERE x.lane_id = l.id AND x.action = 'pr_merged'), 0),
		(SELECT count(*) FROM audit x WHERE x.lane_id = l.id AND x.action = 'follow_up')
		FROM lanes l WHERE l.id IN (SELECT lane_id FROM audit WHERE action IN ('follow', 'pr_merged') AND at >= ? AND at <= ?)
			AND NOT EXISTS (SELECT 1 FROM audit x WHERE x.lane_id = l.id AND x.action = 'pr_adopted')`,
		m.Since, m.Until)
	if err != nil {
		return err
	}
	defer rows.Close()
	in := func(at int64) bool { return at != 0 && at >= m.Since && at <= m.Until }
	for rows.Next() {
		var id string
		var created, opened, merged int64
		var rounds int
		if err := rows.Scan(&id, &created, &opened, &merged, &rounds); err != nil {
			return err
		}
		if a.skip(id) {
			continue
		}
		g := a.lane(id)
		if in(opened) {
			g.toPR = append(g.toPR, minutes(opened-created))
		}
		if in(merged) {
			g.toMerge = append(g.toMerge, minutes(merged-created))
			g.rounds += rounds
		}
	}
	return rows.Err()
}

// statesAndStaleness walks the audit history of each lane active in the
// window or still live. A row's after is the state from its at until the
// next row's, and a run of rows with one after is one visit. A lane still in
// its last visit's state past staleAfter is stale.
func statesAndStaleness(q Q, m *Metrics, a *metricsAcc) error {
	rows, err := q.Query(`SELECT x.lane_id, x.at, x.after, l.state FROM audit x JOIN lanes l ON l.id = x.lane_id
		WHERE x.after != '' AND x.action != '`+ActionLaunchHeld+`' AND x.lane_id IN (SELECT lane_id FROM audit WHERE at >= ? AND lane_id != ''
			UNION SELECT id FROM lanes WHERE state IN ('queued', 'running', 'parked', 'verifying', 'following'))
		ORDER BY x.lane_id, x.id`, m.Since)
	if err != nil {
		return err
	}
	defer rows.Close()
	live := map[string]bool{}
	for _, s := range liveStates {
		live[s] = true
	}
	var lane, state, now string
	var from int64
	visit := func(to int64, ended bool) {
		if lane == "" || !live[state] || a.skip(lane) {
			return
		}
		g := a.lane(lane)
		if lo, hi := max(from, m.Since), min(to, m.Until); hi > lo {
			g.stateTotal[state] += hi - lo
		}
		if ended && to >= m.Since && to <= m.Until {
			g.stateVisits[state] = append(g.stateVisits[state], minutes(to-from))
		}
		if !ended && state == now && m.Until-from > staleAfter {
			g.stale[state]++
		}
	}
	for rows.Next() {
		var id, after, cur string
		var at int64
		if err := rows.Scan(&id, &at, &after, &cur); err != nil {
			return err
		}
		switch {
		case id != lane:
			visit(m.Until, false)
			lane, state, now, from = id, after, cur, at
		case after != state:
			visit(at, true)
			state, from = after, at
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	visit(m.Until, false)
	return nil
}

// unreadPRs counts followed PRs the poller still reads whose last good read
// is old. One it never read counts from when the poller first tried.
func unreadPRs(q Q, m *Metrics, a *metricsAcc) error {
	pr, err := q.Query(`SELECT f.lane_id FROM forge_prs f JOIN lanes l ON l.id = f.lane_id
		WHERE l.state = 'following' AND f.finished = 0 AND f.polled_at != 0
			AND (CASE WHEN f.read_at != 0 THEN f.read_at ELSE f.polled_at END) < ?`, m.Until-staleAfter)
	if err != nil {
		return err
	}
	defer pr.Close()
	for pr.Next() {
		var id string
		if err := pr.Scan(&id); err != nil {
			return err
		}
		if !a.skip(id) {
			a.lane(id).prsUnread++
		}
	}
	return pr.Err()
}

func reliability(q Q, m *Metrics, a *metricsAcc) error {
	rows, err := q.Query(`SELECT lane_id, action, after FROM audit WHERE at >= ? AND at <= ? AND lane_id != ''
		AND (action IN ('retry', 'run_lost') OR (after = 'failed' AND before != 'failed'))`, m.Since, m.Until)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, action, after string
		if err := rows.Scan(&id, &action, &after); err != nil {
			return err
		}
		if a.skip(id) {
			continue
		}
		g := a.lane(id)
		switch {
		case after == "failed":
			g.rel.Failed++
			g.failedBy[action]++
		case action == "retry":
			g.rel.Retries++
		case action == "run_lost":
			g.rel.LostRuns++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	dead, err := q.Query(`SELECT lane_id FROM events WHERE status = 'dead'
		AND (CASE WHEN done_at != 0 THEN done_at ELSE created_at END) BETWEEN ? AND ?`, m.Since, m.Until)
	if err != nil {
		return err
	}
	defer dead.Close()
	for dead.Next() {
		var id string
		if err := dead.Scan(&id); err != nil {
			return err
		}
		if !a.skip(id) {
			a.lane(id).rel.DeadEvents++
		}
	}
	return dead.Err()
}

// flake reads the kernel's check results. A failure counts only when a
// command ran and failed by itself: not when a program was missing or the
// checks could not run.
func flake(q Q, m *Metrics, a *metricsAcc) error {
	rows, err := q.Query(`WITH c AS (SELECT id, lane_id, created_at, json_extract(payload, '$.key') AS k,
			coalesce(json_extract(payload, '$.result.passed'), 0) AS passed,
			coalesce(json_extract(payload, '$.result.command'), '') != ''
				AND coalesce(json_extract(payload, '$.result.missing'), '') = ''
				AND coalesce(json_extract(payload, '$.error'), '') = '' AS failed_alone
		FROM events WHERE type = 'kernel.checked' AND json_valid(payload))
		SELECT f.lane_id, EXISTS (SELECT 1 FROM c p WHERE p.lane_id = f.lane_id AND p.k = f.k AND p.id > f.id AND p.passed)
		FROM c f WHERE NOT f.passed AND f.failed_alone AND f.created_at BETWEEN ? AND ?`, m.Since, m.Until)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var flaky bool
		if err := rows.Scan(&id, &flaky); err != nil {
			return err
		}
		if a.skip(id) {
			continue
		}
		g := a.lane(id)
		g.flake.FailedChecks++
		if flaky {
			g.flake.Flaky++
			g.flakeLanes[id] = true
		}
	}
	return rows.Err()
}

// concurrency sweeps run intervals clipped to the window. A run that ends
// at the second another starts doesn't overlap it.
func concurrency(q Q, m *Metrics, a *metricsAcc) error {
	if err := q.QueryRow(`SELECT count(*) FROM runs WHERE started_at = 0`).Scan(&m.RunsWithoutStart); err != nil {
		return err
	}
	rows, err := q.Query(`SELECT lane_id, started_at, CASE WHEN ended_at != 0 THEN ended_at ELSE ? END FROM runs
		WHERE started_at != 0 AND started_at <= ? AND (ended_at = 0 OR ended_at >= ?)`, m.Until, m.Until, m.Since)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var from, to int64
		if err := rows.Scan(&id, &from, &to); err != nil {
			return err
		}
		if from, to = max(from, m.Since), min(to, m.Until); to > from && !a.skip(id) {
			g := a.lane(id)
			g.intervals = append(g.intervals, [2]int64{from, to})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, g := range a.g {
		g.sweep(m.Until - m.Since)
	}
	return nil
}

func (g *groupAcc) sweep(window int64) {
	type edge struct {
		at int64
		d  int
	}
	var edges []edge
	var total int64
	for _, iv := range g.intervals {
		edges = append(edges, edge{iv[0], 1}, edge{iv[1], -1})
		total += iv[1] - iv[0]
	}
	sort.Slice(edges, func(i, j int) bool { // ends before starts at the same second
		return edges[i].at < edges[j].at || edges[i].at == edges[j].at && edges[i].d < edges[j].d
	})
	n := 0
	for _, e := range edges {
		n += e.d
		g.concurrency.Peak = max(g.concurrency.Peak, n)
	}
	if window > 0 {
		g.concurrency.Avg = math.Round(float64(total)/float64(window)*100) / 100
	}
}

// queueWait times each queue hold that ended in the window. A hold ends at
// the lane's next launch_held row or state move.
func queueWait(q Q, m *Metrics, a *metricsAcc) error {
	rows, err := q.Query(`SELECT h.lane_id, h.after, h.at, (SELECT x.at FROM audit x WHERE x.lane_id = h.lane_id
			AND x.id > h.id AND (x.action = ? OR x.before != x.after) ORDER BY x.id LIMIT 1)
		FROM audit h WHERE h.action = ? AND h.at <= ?`, ActionLaunchHeld, ActionLaunchHeld, m.Until)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, class string
		var at int64
		var end *int64
		if err := rows.Scan(&id, &class, &at, &end); err != nil {
			return err
		}
		if end == nil || *end < m.Since || *end > m.Until || a.skip(id) {
			continue
		}
		g := a.lane(id)
		g.holds[class] = append(g.holds[class], minutes(*end-at))
	}
	return rows.Err()
}

// continuity counts the leader starts in the window by the cause that
// starts each one's detail, and adds up their downtime.
func continuity(q Q, m *Metrics, _ *metricsAcc) error {
	if err := q.QueryRow(`SELECT coalesce(min(at), 0) FROM audit WHERE action = ?`, ActionLeaderAcquired).
		Scan(&m.Continuity.RecordedSince); err != nil {
		return err
	}
	rows, err := q.Query(`SELECT detail FROM audit WHERE action = ? AND at >= ? AND at <= ?`,
		ActionLeaderAcquired, m.Since, m.Until)
	if err != nil {
		return err
	}
	defer rows.Close()
	var down int64
	for rows.Next() {
		var detail string
		if err := rows.Scan(&detail); err != nil {
			return err
		}
		cause, rest, _ := strings.Cut(detail, ": ")
		switch cause {
		case "restart", "stop":
			m.Continuity.PlannedRestarts++
		case "crash":
			m.Continuity.Crashes++
		case "reboot":
			m.Continuity.Reboots++
		default:
			continue
		}
		var s int64
		if _, err := fmt.Sscanf(rest, "down %ds", &s); err == nil {
			down += s
		}
	}
	m.Continuity.DownMinutes = minutes(down)
	return rows.Err()
}

// usage sums the usage rows of runs that ended in the window, and counts the
// model_mismatch audit rows written in it.
func usage(q Q, m *Metrics, a *metricsAcc) error {
	rows, err := q.Query(`SELECT r.lane_id, u.run_id IS NOT NULL, coalesce(u.status, ''), coalesce(u.input_tokens, 0),
		coalesce(u.output_tokens, 0), coalesce(u.cache_read_tokens, 0), coalesce(u.cache_write_tokens, 0),
		coalesce(u.cost_est_usd, 0), coalesce(u.nano_aiu, 0), coalesce(u.premium_requests, 0)
		FROM runs r LEFT JOIN run_usage u ON u.run_id = r.id
		WHERE r.started_at != 0 AND r.ended_at BETWEEN ? AND ?`, m.Since, m.Until)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, status string
		var read bool
		var x Usage
		if err := rows.Scan(&id, &read, &status, &x.InputTokens, &x.OutputTokens, &x.CacheReadTokens,
			&x.CacheWriteTokens, &x.CostEstUSD, &x.NanoAIU, &x.PremiumRequests); err != nil {
			return err
		}
		if a.skip(id) {
			continue
		}
		u := &a.lane(id).usage
		if !read {
			u.NotRecorded++
			continue
		}
		u.Runs++
		if status != UsageOK {
			u.Partial++
		}
		u.InputTokens += x.InputTokens
		u.OutputTokens += x.OutputTokens
		u.CacheReadTokens += x.CacheReadTokens
		u.CacheWriteTokens += x.CacheWriteTokens
		u.CostEstUSD += x.CostEstUSD
		u.NanoAIU += x.NanoAIU
		u.PremiumRequests += x.PremiumRequests
	}
	if err := rows.Err(); err != nil {
		return err
	}
	mm, err := q.Query(`SELECT lane_id FROM audit WHERE action = 'model_mismatch' AND at BETWEEN ? AND ?`, m.Since, m.Until)
	if err != nil {
		return err
	}
	defer mm.Close()
	for mm.Next() {
		var id string
		if err := mm.Scan(&id); err != nil {
			return err
		}
		if !a.skip(id) {
			a.lane(id).usage.ModelMismatches++
		}
	}
	return mm.Err()
}

// SkillSource labels the skill counts: the worker can write every source
// run_skills reads from.
const SkillSource = "reported by the agent's transcript"

// SkillUse is the skill use of the runs that ended between Since and Until
// (run_skills). RunsRead counts those runs whose transcript the harvest
// read, whole or in part. Missing counts the runs whose transcript it
// couldn't open, and NotRecorded the runs it has no row for. A skill with
// no row may just be one nobody recorded.
type SkillUse struct {
	Since       int64        `json:"since"`
	Until       int64        `json:"until"`
	Source      string       `json:"source"`
	RunsRead    int          `json:"runs_read"`
	Missing     int          `json:"missing"`
	NotRecorded int          `json:"not_recorded"`
	Skills      []SkillCount `json:"skills"`
}

// SkillCount is one skill's uses on one lane kind and harness, invoked or
// read. Failed counts the calls whose result was an error, and Runs the runs
// with a use.
type SkillCount struct {
	Skill   string `json:"skill"`
	Kind    string `json:"lane_kind"`
	Harness string `json:"harness"`
	How     string `json:"how"`
	Uses    int    `json:"uses"`
	Failed  int    `json:"failed"`
	Runs    int    `json:"runs"`
}

// SkillMetrics reads the skill use of the runs that ended between since
// and now, most used first. It only reads.
func SkillMetrics(q Q, now, since int64) (*SkillUse, error) {
	m := &SkillUse{Since: since, Until: now, Source: SkillSource, Skills: []SkillCount{}}
	err := q.QueryRow(`SELECT count(CASE WHEN u.status != ? THEN 1 END), count(CASE WHEN u.status = ? THEN 1 END),
		count(*) - count(u.run_id) FROM runs r LEFT JOIN run_usage u ON u.run_id = r.id
		WHERE r.started_at != 0 AND r.ended_at BETWEEN ? AND ?`,
		UsageMissing, UsageMissing, since, now).Scan(&m.RunsRead, &m.Missing, &m.NotRecorded)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(`SELECT s.skill, l.pack, r.adapter, s.how, count(*), count(CASE WHEN s.ok = 0 THEN 1 END),
		count(DISTINCT s.run_id) FROM run_skills s JOIN runs r ON r.id = s.run_id JOIN lanes l ON l.id = r.lane_id
		WHERE r.started_at != 0 AND r.ended_at BETWEEN ? AND ?
		GROUP BY s.skill, l.pack, r.adapter, s.how
		ORDER BY count(*) DESC, s.skill, l.pack, r.adapter, s.how`, since, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c SkillCount
		if err := rows.Scan(&c.Skill, &c.Kind, &c.Harness, &c.How, &c.Uses, &c.Failed, &c.Runs); err != nil {
			return nil, err
		}
		m.Skills = append(m.Skills, c)
	}
	return m, rows.Err()
}
