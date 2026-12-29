package dash

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// MetricsTTL is how long Activity's Summary keeps a read for one window and
// workspace. store.LaneMetricsIn costs 60 to 190 ms on a busy ak.db, and
// the Summary reads it twice, for the window and the one before, so it
// reads on request, never in Collect, and a refetch within the TTL shows
// the cached read with its own age.
const MetricsTTL = time.Minute

// Window is one of the Summary's window chips.
type Window struct {
	Key, Name string // "7d" for ?since=, "This week" for the chip and the headline
	Before    string // the window before it, "the week before"
	Seconds   int64
}

// windows are the Summary's windows. Any other ?since= means the default,
// 7 days, as captain.DefaultMetricsSince does.
var windows = []Window{
	{"24h", "Today", "the day before", 24 * 60 * 60},
	{"7d", "This week", "the week before", 7 * 24 * 60 * 60},
	{"30d", "This month", "the month before", 30 * 24 * 60 * 60},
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

// metricsRead is one window's metrics and the window's before it.
type metricsRead struct {
	m, before *store.Metrics
	at        time.Time
}

// metricsCache holds the Summary's reads. Its mutex is held across a read, so
// pages that refetch together read once.
type metricsCache struct {
	mu   sync.Mutex
	read map[metricsKey]metricsRead
	// laneMetrics is store.LaneMetricsIn, swapped in tests to count reads.
	laneMetrics func(q store.Q, now, since int64, by string, ws int64) (*store.Metrics, error)
}

// errNoReader is a read with no ak.db handle open yet.
var errNoReader = errors.New("no ak.db handle")

// metricsFor is window w's metrics for workspace ws, from the cache while
// it's younger than MetricsTTL. The window before w is a second read in the
// same transaction. A failed read isn't cached.
func (s *Server) metricsFor(ctx context.Context, w Window, ws int64) (metricsRead, error) {
	c := &s.metrics
	c.mu.Lock()
	defer c.mu.Unlock()
	k := metricsKey{w.Key, ws}
	now := s.cfg.Now()
	if r, ok := c.read[k]; ok && now.Sub(r.at) < MetricsTTL {
		return r, nil
	}
	ro, _ := s.reader()
	if ro == nil {
		return metricsRead{}, errNoReader
	}
	tx, err := ro.DB.BeginTx(ctx, nil)
	if err != nil {
		return metricsRead{}, err
	}
	defer tx.Rollback()
	if err := store.CheckSchemaGen(tx); err != nil {
		return metricsRead{}, err
	}
	r := metricsRead{at: now}
	end := now.Unix()
	if r.m, err = c.laneMetrics(tx, end, end-w.Seconds, "", ws); err != nil {
		return metricsRead{}, err
	}
	// Only counts over the window matter in the earlier read. Its staleness
	// is as of its end, a window ago, so the page never shows it.
	if r.before, err = c.laneMetrics(tx, end-w.Seconds, end-2*w.Seconds, "", ws); err != nil {
		return metricsRead{}, err
	}
	if err := tx.Commit(); err != nil {
		return metricsRead{}, err
	}
	c.read[k] = r
	return r, nil
}

// MetricsView is the Summary's page data. Its page is still "metrics", at
// /metrics, which old links keep opening.
type MetricsView struct {
	View
	Window  Window
	Windows []Window
	ReadErr string // why the read failed, "" when it didn't
	Page    *Summary
}

// Summary is one read of the window and the one before, in plain words.
// Each number shows once. `ak metrics` keeps the raw ones: time in state,
// p90s, run counts and cause codes.
type Summary struct {
	Hello     Hello
	Stuck     []Stuck // lanes over a day in one step, oldest first
	StuckHead string  // how many lanes are stuck, in words
	StuckMore int     // stuck lanes past the ones listed
	Shipped   []Stat
	Time      *TimeSplit // nil when no PR merged in the window
	Waits     []Stat
	Wrong     []Wrong
	Before    string // the window before, for the footer
	ReadAt    int64
}

// Hello is the headline around its one bold number.
type Hello struct{ Pre, Bold, Post string }

// Stat is one number with its label, and how it compares with the window
// before, "" for no comparison.
type Stat struct{ Value, Label, Delta string }

// TimeSplit is where a typical task's time goes, from its start to its
// merge: writing up to the PR, then review and fixes. Step is writing's
// share of the bar in 5% steps, since the CSP allows no style attribute.
type TimeSplit struct {
	Typical, Writing, Review string
	Step                     int
}

// Wrong is one kind of thing that went wrong, as a count and its words.
type Wrong struct {
	N            int
	Label, Delta string
}

// Stuck is a lane that has sat in one step for over a day, by name.
type Stuck struct{ ID, Title, Why string }

// stuckAfter is how long a lane sits in one step, or a followed PR goes
// without a good GitHub read, before the Summary calls it stuck. It matches
// the store's staleAfter, which `ak metrics` counts with.
const stuckAfter = 24 * 60 * 60

// stuckList is how many stuck lanes the Summary names.
const stuckList = 5

func (s *Server) metricsTab(w http.ResponseWriter, r *http.Request, t *Tab) {
	v := MetricsView{View: s.view(t, r), Window: windowOf(r.URL.Query().Get("since")), Windows: windows}
	if v.Snap == nil || v.Schema != "" {
		s.render(w, "metrics", v) // the state line says why
		return
	}
	ws := int64(-1)
	if v.Workspace != "" {
		ws, _ = v.Snap.workspaceID(v.Workspace) // view found it
	}
	read, err := s.metricsFor(r.Context(), v.Window, ws)
	switch {
	case errors.Is(err, errNoReader):
		// Run hasn't opened ak.db yet, or dropped it after a failed read,
		// which the state line names.
	case err != nil:
		v.ReadErr = "ak dash couldn't read the metrics: " + err.Error()
	default:
		v.Page = summary(read, v.Window, v.Snap)
	}
	s.render(w, "metrics", v)
}

// summary words read for window w. Its stuck lanes come from snap, which
// is live, so they're named and linked. Both reads have one group, since
// the Summary doesn't group.
func summary(read metricsRead, w Window, snap *Snapshot) *Summary {
	g, b := read.m.Groups[0], read.before.Groups[0]
	v, bv := g.Velocity, b.Velocity
	p := &Summary{Before: w.Before, ReadAt: read.at.Unix()}

	p.Hello = Hello{Pre: w.Name + " the factory merged ", Bold: plural(v.Merged, "PR", "PRs"),
		Post: ", " + trend(v.Merged, bv.Merged, w) + "."}
	if v.Merged == 0 && bv.Merged == 0 {
		p.Hello = Hello{Pre: w.Name + " the factory merged ", Bold: "no PRs", Post: "."}
	}

	p.Stuck = stuckLanes(snap)
	n := len(p.Stuck)
	p.StuckHead = pick(n, "1 lane is stuck", fmt.Sprint(n, " lanes are stuck"))
	if n > stuckList {
		p.Stuck, p.StuckMore = p.Stuck[:stuckList], n-stuckList
	}

	rounds := "none"
	if v.RoundsPerMerge != nil {
		rounds = fmt.Sprintf("%.1f", *v.RoundsPerMerge)
	}
	p.Shipped = []Stat{
		{Value: fmt.Sprint(v.PRs), Label: "PRs opened", Delta: trend(v.PRs, bv.PRs, w)},
		{Value: rounds, Label: "fix rounds per PR"},
		{Value: took(v.ToMergeP90), Label: "slowest tenth to merge"},
	}

	if v.ToMergeP50 != nil {
		t := &TimeSplit{Typical: took(v.ToMergeP50)}
		if pr := v.ToPRP50; pr != nil && *pr < *v.ToMergeP50 {
			review := *v.ToMergeP50 - *pr
			t.Writing, t.Review = took(pr), "about "+took(&review)
			t.Step = min(max(int(math.Round(*pr / *v.ToMergeP50 * 20)), 1), 19)
		}
		p.Time = t
	}

	parked, before := stateOf(g, lane.Parked), stateOf(b, lane.Parked)
	p.Waits = []Stat{
		{Value: fmt.Sprint(parked.Visits), Label: "times a task waited on you", Delta: trend(parked.Visits, before.Visits, w)},
		{Value: took(parked.P50), Label: "typical wait"},
	}

	r, f, bf := g.Reliability, g.Flake, b.Flake
	for _, c := range r.FailedBy {
		p.Wrong = append(p.Wrong, Wrong{N: c.Lanes, Label: causeWords(c.Cause, c.Lanes)})
	}
	if r.LostRuns > 0 {
		p.Wrong = append(p.Wrong, Wrong{N: r.LostRuns, Label: pick(r.LostRuns,
			"worker run died and restarted on its own", "worker runs died and restarted on their own")})
	}
	if r.DeadEvents > 0 {
		p.Wrong = append(p.Wrong, Wrong{N: r.DeadEvents, Label: pick(r.DeadEvents,
			"event the factory gave up on", "events the factory gave up on")})
	}
	if f.Flaky > 0 {
		p.Wrong = append(p.Wrong, Wrong{N: f.Flaky, Label: fmt.Sprintf("of %d check failures %s flaky", f.FailedChecks,
			pick(f.Flaky, "looks", "look")), Delta: trend(f.Flaky, bf.Flaky, w)})
	}
	return p
}

// trend compares a count with the window before's.
func trend(n, before int, w Window) string {
	switch {
	case n > before:
		return fmt.Sprintf("up from %d %s", before, w.Before)
	case n < before:
		return fmt.Sprintf("down from %d %s", before, w.Before)
	}
	return "the same as " + w.Before
}

func stateOf(g store.MetricsGroup, s lane.State) store.StateTime {
	for _, st := range g.States {
		if st.State == string(s) {
			return st
		}
	}
	return store.StateTime{State: string(s)}
}

// failWords are the audit actions that fail a lane, in words, for one lane
// and for more.
var failWords = map[lane.Event][2]string{
	lane.VerifyRejectFinal: {"still failed its checks after the last fix attempt", "still failed their checks after the last fix attempt"},
	lane.LaunchRefused:     {"couldn't start a worker", "couldn't start a worker"},
	lane.Fail:              {"was given up by its worker", "were given up by their workers"},
	lane.RunLostFinal:      {"lost its worker too many times", "lost their workers too many times"},
	lane.HarnessFailed:     {"had a worker that wouldn't run", "had workers that wouldn't run"},
	lane.ReviewAbort:       {"was stopped in review", "were stopped in review"},
}

// causeWords is cause in words, for n lanes.
func causeWords(cause string, n int) string {
	w, ok := failWords[lane.Event(cause)]
	if !ok {
		w = [2]string{"failed for another reason", "failed for other reasons"}
	}
	return pick(n, w[0], w[1])
}

// stuckLanes are snap's lanes that have sat in one live step for over
// stuckAfter, or follow a PR with no good GitHub read for that long, oldest
// first. A paused lane waits on purpose, so it isn't stuck.
func stuckLanes(snap *Snapshot) []Stuck {
	type aged struct {
		Stuck
		since int64
	}
	var out []aged
	for i := range snap.Lanes {
		v := &snap.Lanes[i]
		since, why := v.UpdatedAt, ""
		switch lane.State(v.State) {
		case lane.Queued:
			why = "queued for "
		case lane.Running:
			why = "running for "
		case lane.Parked:
			if v.ParkedReason == lane.ReasonPaused {
				continue
			}
			why = "waiting on you for "
		case lane.Verifying:
			why = "in checks or review for "
		case lane.Following:
			why = "PR open for "
			if pr := snap.PRs[v.ID]; pr != nil && !pr.Finished && pr.PolledAt != 0 {
				read := pr.ReadAt
				if read == 0 {
					read = pr.PolledAt
				}
				if snap.Now-read > stuckAfter && read < since {
					since, why = read, "no GitHub read for "
				}
			}
		default:
			continue
		}
		if m := float64(snap.Now-since) / 60; snap.Now-since > stuckAfter {
			out = append(out, aged{Stuck{ID: v.ID, Title: v.Title, Why: why + took(&m)}, since})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].since < out[j].since })
	stuck := make([]Stuck, len(out))
	for i, a := range out {
		stuck[i] = a.Stuck
	}
	return stuck
}

func plural(n int, one, many string) string {
	return fmt.Sprint(n, " ", pick(n, one, many))
}

func pick(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// took writes minutes for a person: 45m, 3h 16m or 2d 4h, under a minute
// as <1m and nil as none.
func took(m *float64) string {
	if m == nil {
		return "none"
	}
	n := int64(math.Round(*m))
	switch {
	case *m > 0 && n == 0:
		return "<1m"
	case n < 60:
		return fmt.Sprintf("%dm", n)
	case n < 24*60 && n%60 == 0:
		return fmt.Sprintf("%dh", n/60)
	case n < 24*60:
		return fmt.Sprintf("%dh %dm", n/60, n%60)
	case n%(24*60)/60 == 0:
		return fmt.Sprintf("%dd", n/(24*60))
	}
	return fmt.Sprintf("%dd %dh", n/(24*60), n%(24*60)/60)
}
