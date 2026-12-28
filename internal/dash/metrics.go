package dash

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// MetricsTTL is how long the Metrics tab keeps a read for one window and
// workspace. store.LaneMetricsIn costs 60 to 190 ms on a busy ak.db, so the
// tab reads it on request, never in Collect, and a refetch within the TTL
// shows the cached read with its own age.
const MetricsTTL = time.Minute

// Window is one of the Metrics tab's window chips.
type Window struct {
	Key, Name string // "7d" for ?since=, "7 days" for the chip
	Seconds   int64
}

// windows are the Metrics tab's windows. Any other ?since= means the
// default, 7 days, as captain.DefaultMetricsSince does.
var windows = []Window{
	{"24h", "24 hours", 24 * 60 * 60},
	{"7d", "7 days", 7 * 24 * 60 * 60},
	{"30d", "30 days", 30 * 24 * 60 * 60},
}

const defaultWindow = 1

func windowOf(since string) Window {
	if i := slices.IndexFunc(windows, func(w Window) bool { return w.Key == since }); i >= 0 {
		return windows[i]
	}
	return windows[defaultWindow]
}

type metricsKey struct {
	since string
	ws    int64 // -1 for every workspace
}

type metricsRead struct {
	m  *store.Metrics
	at time.Time
}

// metricsCache holds the tab's reads. Its mutex is held across a read, so
// pages that refetch together read once.
type metricsCache struct {
	mu   sync.Mutex
	read map[metricsKey]metricsRead
	// laneMetrics is store.LaneMetricsIn, swapped in tests to count reads.
	laneMetrics func(q store.Q, now, since int64, by string, ws int64) (*store.Metrics, error)
}

// errNoReader is a read with no ak.db handle open yet.
var errNoReader = errors.New("no ak.db handle")

// metricsFor is window w's metrics for workspace ws and when they were
// read, from the cache while it's younger than MetricsTTL. A failed read
// isn't cached.
func (s *Server) metricsFor(ctx context.Context, w Window, ws int64) (*store.Metrics, time.Time, error) {
	c := &s.metrics
	c.mu.Lock()
	defer c.mu.Unlock()
	k := metricsKey{w.Key, ws}
	now := s.cfg.Now()
	if r, ok := c.read[k]; ok && now.Sub(r.at) < MetricsTTL {
		return r.m, r.at, nil
	}
	ro, _ := s.reader()
	if ro == nil {
		return nil, now, errNoReader
	}
	tx, err := ro.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, now, err
	}
	defer tx.Rollback()
	if err := store.CheckSchemaGen(tx); err != nil {
		return nil, now, err
	}
	read := c.laneMetrics
	if read == nil {
		read = store.LaneMetricsIn
	}
	m, err := read(tx, now.Unix(), now.Unix()-w.Seconds, "", ws)
	if err != nil {
		return nil, now, err
	}
	if c.read == nil {
		c.read = map[metricsKey]metricsRead{}
	}
	c.read[k] = metricsRead{m, now}
	return m, now, tx.Commit()
}

// MetricsView is the Metrics tab's page data.
type MetricsView struct {
	View
	Window  Window
	Windows []Window
	ReadErr string // why the read failed, "" when it didn't
	Page    *MetricsPage
}

// MetricsPage is one read of store.LaneMetricsIn, worded for the page.
type MetricsPage struct {
	Hello            string
	From, To         string
	ReadAt           int64
	Stale, Failed    int // the jump chips' counts
	Cards            []MetricsCard
	RunsWithoutStart string // the data quality line, "" for none
}

// MetricsCard is one card: its face and the rows it opens to.
type MetricsCard struct {
	ID, Tone, Icon string
	Head, Chip     string
	Status         string
	Open           bool
	Rows           []MetricsRow
	Meters         bool   // rows carry a meter, a state's share of time
	Note           string // a line under the rows
}

// MetricsRow is one dt and dd. Good marks Value green, and Codes are
// audit action names with counts, which render in mono.
type MetricsRow struct {
	Name, Value string
	Good        bool
	After       string // after the green value
	Codes       []store.CauseCount
	Meter       string // the meter's tone, "" for none
	Step        int    // its fill, 0 to 20 in 5% steps
}

func (s *Server) metricsTab(w http.ResponseWriter, r *http.Request, t *Tab) {
	v := MetricsView{View: s.view(t, r), Window: windowOf(r.URL.Query().Get("since")), Windows: windows}
	if v.Snap == nil || v.Schema != "" {
		s.render(w, "metrics", v) // the state line says why
		return
	}
	ws := int64(-1)
	if v.Workspace != "" {
		i := slices.IndexFunc(v.Snap.Workspaces, func(w store.Workspace) bool { return w.Name == v.Workspace })
		ws = v.Snap.Workspaces[i].ID // view found it
	}
	m, at, err := s.metricsFor(r.Context(), v.Window, ws)
	switch {
	case errors.Is(err, errNoReader):
		// Run hasn't opened ak.db yet, or dropped it after a failed read,
		// which the state line names.
	case err != nil:
		v.ReadErr = "ak dash couldn't read the metrics: " + err.Error()
	default:
		v.Page = metricsPage(m, v.Window, at)
	}
	s.render(w, "metrics", v)
}

// metricsPage words m as `ak metrics` does (captain.FormatMetrics), as
// cards. m has one group, since the tab doesn't group.
func metricsPage(m *store.Metrics, w Window, at time.Time) *MetricsPage {
	g := m.Groups[0]
	stamp := func(at int64) string { return time.Unix(at, 0).Format("2 Jan 15:04") }
	p := &MetricsPage{From: stamp(m.Since), To: stamp(m.Until), ReadAt: at.Unix()}
	v, r, f := g.Velocity, g.Reliability, g.Flake

	var total float64
	running, moves := "none", 0
	for _, st := range g.States {
		total += st.TotalMinutes
		moves += st.Visits
		if st.State == "running" {
			running = dur(&st.TotalMinutes)
		}
	}
	// A lane moved when one of its visits to a state ended.
	if v.PRs+v.Merged+r.Failed+moves == 0 {
		p.Hello = fmt.Sprintf("Nothing moved in the last %s.", w.Name)
	} else {
		p.Hello = fmt.Sprintf("Last %s: %s opened, %d merged, %s failed.", w.Name, plural(v.PRs, "PR", "PRs"), v.Merged,
			plural(r.Failed, "lane", "lanes"))
	}

	rounds := "none"
	if v.RoundsPerMerge != nil {
		rounds = fmt.Sprintf("%.1f per merged PR (%d/%d)", *v.RoundsPerMerge, v.Rounds, v.Merged)
	}
	velocity := MetricsCard{ID: "velocity", Tone: "violet", Icon: "pr", Open: true, Chip: "Velocity",
		Head:   fmt.Sprintf("%s opened · %d merged", plural(v.PRs, "PR", "PRs"), v.Merged),
		Status: "to merge p50 " + dur(v.ToMergeP50),
		Rows: []MetricsRow{
			{Name: "PRs opened", Value: fmt.Sprintf("%d · lane created to PR p50 %s, p90 %s", v.PRs, dur(v.ToPRP50), dur(v.ToPRP90))},
			{Name: "PRs merged", Value: fmt.Sprint(v.Merged), Good: true,
				After: fmt.Sprintf(" · lane created to merge p50 %s, p90 %s", dur(v.ToMergeP50), dur(v.ToMergeP90))},
			{Name: "Follow-up rounds", Value: rounds},
		}}

	states := MetricsCard{ID: "states", Tone: "blue", Icon: "clock", Chip: "Time in state", Meters: true,
		Head:   fmt.Sprintf("Running %s of lane time", running),
		Status: "p50 over visits that ended in the window",
		Note:   "Each meter is that state's share of all time in a state, in 5% steps."}
	for _, st := range g.States {
		step := 0
		if total > 0 {
			step = int(math.Round(st.TotalMinutes / total * 20))
		}
		states.Rows = append(states.Rows, MetricsRow{Name: st.State, Meter: stateTone[st.State], Step: step,
			Value: fmt.Sprintf("%s · %s · p50 %s", dur(&st.TotalMinutes), plural(st.Visits, "visit", "visits"), dur(st.P50))})
	}

	var staleLanes []string
	n := 0
	for _, sc := range g.Stale.Lanes {
		if sc.Lanes > 0 {
			staleLanes = append(staleLanes, fmt.Sprintf("%s %d", sc.State, sc.Lanes))
			n += sc.Lanes
		}
	}
	p.Stale = n + g.Stale.PRsUnread
	stale := MetricsCard{ID: "stale", Tone: "green", Icon: "check", Chip: "Stale now", Head: "Nothing stale",
		Status: "as of now, whatever the window",
		Rows: []MetricsRow{
			{Name: "Lanes over 24h in one state", Value: orNone(strings.Join(staleLanes, ", "))},
			{Name: "Followed PRs with no good forge read", Value: fmt.Sprint(g.Stale.PRsUnread)},
		}}
	switch {
	case n > 0:
		stale.Tone, stale.Icon, stale.Head = "amber", "alert", plural(n, "lane", "lanes")+" stale over 24h"
	case g.Stale.PRsUnread > 0:
		stale.Tone, stale.Icon = "amber", "alert"
		stale.Head = plural(g.Stale.PRsUnread, "followed PR", "followed PRs") + " with no good forge read over 24h"
	}

	p.Failed = r.Failed
	failures := MetricsCard{ID: "failures", Tone: "grey", Icon: "x", Chip: "Failures",
		Head:   plural(r.Failed, "lane", "lanes") + " failed",
		Status: fmt.Sprintf("retries %d · lost runs %d · dead events %d", r.Retries, r.LostRuns, r.DeadEvents),
		Rows: []MetricsRow{
			{Name: "Failed lanes", Value: fmt.Sprint(r.Failed)},
			{Name: "Causes", Value: "none", Codes: r.FailedBy},
			{Name: "Retries", Value: fmt.Sprint(r.Retries)},
			{Name: "Lost runs", Value: fmt.Sprint(r.LostRuns)},
			{Name: "Dead events", Value: fmt.Sprint(r.DeadEvents)},
		}}
	if r.Failed+r.Retries+r.LostRuns+r.DeadEvents > 0 {
		failures.Tone = "amber"
	}

	checks := MetricsCard{ID: "checks", Tone: "teal", Icon: "shield", Chip: "Proxy",
		Head:   fmt.Sprintf("%d of %d failed check runs looked flaky", f.Flaky, f.FailedChecks),
		Status: "on " + plural(f.Lanes, "lane", "lanes"),
		Rows: []MetricsRow{
			{Name: "Looked flaky", Value: fmt.Sprintf("%d of %d failed check runs", f.Flaky, f.FailedChecks)},
			{Name: "Lanes", Value: fmt.Sprint(f.Lanes)},
		},
		Note: "A check counts as flaky when it failed and later passed on the same head with the same commands. " +
			"Nothing reruns a check to tell, so this is a proxy."}

	c := g.Concurrency
	runs := MetricsCard{ID: "runs", Tone: "blue", Icon: "cpu", Chip: "Runs",
		Head:   fmt.Sprintf("Peak %s at once", plural(c.Peak, "run", "runs")),
		Status: fmt.Sprintf("avg %.2f", c.Avg),
		Rows: []MetricsRow{
			{Name: "Peak", Value: plural(c.Peak, "run", "runs") + " at once"},
			{Name: "Average", Value: fmt.Sprintf("%.2f runs at once over the window", c.Avg)},
		}}

	p.Cards = []MetricsCard{velocity, states, stale, failures, checks, runs}
	switch n := m.RunsWithoutStart; {
	case n == 1:
		p.RunsWithoutStart = "1 run in the whole database has no start time and is left out of Runs."
	case n > 1:
		p.RunsWithoutStart = fmt.Sprintf("%d runs in the whole database have no start time and are left out of Runs.", n)
	}
	return p
}

// stateTone is each live state's meter tone, as the board colours its
// columns.
var stateTone = map[string]string{"queued": "grey", "running": "blue", "parked": "grey", "verifying": "teal",
	"following": "violet"}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// dur writes minutes as 45m, 3h05m or 2d04h, and nil as none, as `ak
// metrics` does (captain's dur). dash doesn't import captain.
func dur(m *float64) string {
	if m == nil {
		return "none"
	}
	n := int64(math.Round(*m))
	switch {
	case *m > 0 && n == 0:
		return "<1m"
	case n < 60:
		return fmt.Sprintf("%dm", n)
	case n < 24*60:
		return fmt.Sprintf("%dh%02dm", n/60, n%60)
	}
	return fmt.Sprintf("%dd%02dh", n/(24*60), n%(24*60)/60)
}
