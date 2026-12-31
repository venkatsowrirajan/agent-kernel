package captain

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// DefaultMetricsSince is the window metrics read when given none.
const DefaultMetricsSince = "7d"

// Metrics reads the kernel's metrics since a time in ParseSince's forms
// (default DefaultMetricsSince), grouped by one of store.MetricsBy or not at
// all. It only reads: no write transaction, no catch-up mark, no forge call.
func (c *Service) Metrics(since, by string) (*store.Metrics, error) {
	now, at, err := c.metricsWindow(since)
	if err != nil {
		return nil, err
	}
	return store.LaneMetrics(c.S.DB, now, at, strings.TrimSpace(by))
}

// metricsWindow is now and the start since names, DefaultMetricsSince when
// it is blank.
func (c *Service) metricsWindow(since string) (now, at int64, err error) {
	if strings.TrimSpace(since) == "" {
		since = DefaultMetricsSince
	}
	now = c.now()
	at, err = ParseSince(since, now)
	return now, at, err
}

// MetricsText is Metrics as text.
func (c *Service) MetricsText(since, by string) (string, error) {
	m, err := c.Metrics(since, by)
	if err != nil {
		return "", err
	}
	return FormatMetrics(m), nil
}

// MetricsJSON is Metrics as indented JSON, as ak metrics -json prints it.
func (c *Service) MetricsJSON(since, by string) (string, error) {
	m, err := c.Metrics(since, by)
	if err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	return string(b) + "\n", err
}

// SkillMetrics reads the skill use of the runs that ended since a time in
// ParseSince's forms (default DefaultMetricsSince). It only reads.
func (c *Service) SkillMetrics(since string) (*store.SkillUse, error) {
	now, at, err := c.metricsWindow(since)
	if err != nil {
		return nil, err
	}
	return store.SkillMetrics(c.S.DB, now, at)
}

// SkillMetricsText is SkillMetrics as text.
func (c *Service) SkillMetricsText(since string) (string, error) {
	m, err := c.SkillMetrics(since)
	if err != nil {
		return "", err
	}
	return FormatSkillMetrics(m), nil
}

// SkillMetricsJSON is SkillMetrics as indented JSON, as ak metrics -skills
// -json prints it.
func (c *Service) SkillMetricsJSON(since string) (string, error) {
	m, err := c.SkillMetrics(since)
	if err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	return string(b) + "\n", err
}

// FormatSkillMetrics writes m as text, one line per skill, lane kind,
// harness and how.
func FormatSkillMetrics(m *store.SkillUse) string {
	var b strings.Builder
	stamp := func(at int64) string { return time.Unix(at, 0).Format("2006-01-02 15:04") }
	fmt.Fprintf(&b, "skills used by runs that ended from %s to %s (%s)\n", stamp(m.Since), stamp(m.Until), m.Source)
	fmt.Fprintf(&b, "runs: %d read, %d with no transcript, %d not recorded\n", m.RunsRead, m.Missing, m.NotRecorded)
	if len(m.Skills) == 0 {
		b.WriteString("\nnone: no run that ended in this window has a skill recorded.\n")
		return b.String()
	}
	b.WriteString("\n")
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "skill\thow\tlane kind\tharness\tuses\tfailed\truns")
	for _, s := range m.Skills {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%d\t%d\n", s.Skill, s.How, s.Kind, s.Harness, s.Uses, s.Failed, s.Runs)
	}
	w.Flush()
	return b.String()
}

// FormatMetrics writes m as text, one block per group.
func FormatMetrics(m *store.Metrics) string {
	var b strings.Builder
	stamp := func(at int64) string { return time.Unix(at, 0).Format("2006-01-02 15:04") }
	fmt.Fprintf(&b, "metrics from %s to %s", stamp(m.Since), stamp(m.Until))
	if m.By != "" {
		fmt.Fprintf(&b, ", by %s", m.By)
	}
	b.WriteString("\n")
	if len(m.Groups) == 0 {
		b.WriteString("\nnone: no lane did anything in this window.\n")
	}
	// Leader starts and queue holds are recorded from the first leader start
	// of a build that records them, and the window may reach back past it.
	c := m.Continuity
	recorded := c.RecordedSince != 0 && c.RecordedSince <= m.Until
	for _, g := range m.Groups {
		indent := ""
		if m.By != "" {
			fmt.Fprintf(&b, "\n%s %s\n", m.By, g.Key)
			indent = "  "
		}
		writeGroup(&b, indent, g, recorded)
	}
	b.WriteString("\nsupervisor starts\n")
	if !recorded {
		b.WriteString("  not recorded\n")
	} else {
		down := c.DownMinutes
		fmt.Fprintf(&b, "  planned restarts %d, crashes %d, reboots %d, no leader for %s\n", c.PlannedRestarts, c.Crashes,
			c.Reboots, dur(&down))
		if c.RecordedSince > m.Since {
			fmt.Fprintf(&b, "  starts and queue holds not recorded before %s\n", stamp(c.RecordedSince))
		}
	}
	if m.RunsWithoutStart > 0 {
		fmt.Fprintf(&b, "\ndata quality: %d run(s) in the database have started_at=0 and are left out of concurrency.\n", m.RunsWithoutStart)
	}
	return b.String()
}

func writeGroup(b *strings.Builder, in string, g store.MetricsGroup, recorded bool) {
	v := g.Velocity
	fmt.Fprintf(b, "\n%svelocity\n", in)
	fmt.Fprintf(b, "%s  PRs opened: %d, lane created to PR p50 %s, p90 %s\n", in, v.PRs, dur(v.ToPRP50), dur(v.ToPRP90))
	fmt.Fprintf(b, "%s  PRs merged: %d, lane created to merge p50 %s, p90 %s\n", in, v.Merged, dur(v.ToMergeP50), dur(v.ToMergeP90))
	rounds := "none"
	if v.RoundsPerMerge != nil {
		rounds = ratioText(v.RoundsPerMerge, v.Rounds, v.Merged, false)
	}
	fmt.Fprintf(b, "%s  follow-up rounds per merged PR: %s\n", in, rounds)

	fmt.Fprintf(b, "\n%stime in state (p50 over visits that ended in the window)\n", in)
	w := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "%s  state\ttotal\tvisits\tp50\n", in)
	for _, s := range g.States {
		fmt.Fprintf(w, "%s  %s\t%s\t%d\t%s\n", in, s.State, dur(&s.TotalMinutes), s.Visits, dur(s.P50))
	}
	w.Flush()

	var stale []string
	for _, s := range g.Stale.Lanes {
		if s.Lanes > 0 {
			stale = append(stale, fmt.Sprintf("%s %d", s.State, s.Lanes))
		}
	}
	if len(stale) == 0 {
		stale = []string{"none"}
	}
	fmt.Fprintf(b, "\n%sstale now (over 24h)\n", in)
	fmt.Fprintf(b, "%s  lanes in one state: %s\n", in, strings.Join(stale, ", "))
	fmt.Fprintf(b, "%s  followed PRs with no good forge read: %d\n", in, g.Stale.PRsUnread)

	r := g.Reliability
	causes := "none"
	if len(r.FailedBy) > 0 {
		var cs []string
		for _, c := range r.FailedBy {
			cs = append(cs, fmt.Sprintf("%s %d", c.Cause, c.Lanes))
		}
		causes = strings.Join(cs, ", ")
	}
	fmt.Fprintf(b, "\n%sreliability\n", in)
	fmt.Fprintf(b, "%s  failed lanes: %d (%s)\n", in, r.Failed, causes)
	fmt.Fprintf(b, "%s  retries %d, lost runs %d, dead events %d\n", in, r.Retries, r.LostRuns, r.DeadEvents)

	f := g.Flake
	fmt.Fprintf(b, "\n%sflaky checks (a proxy: failed, then passed on the same head with no rerun)\n", in)
	fmt.Fprintf(b, "%s  %d of %d failed check runs, on %d lane(s)\n", in, f.Flaky, f.FailedChecks, f.Lanes)

	fmt.Fprintf(b, "\n%sconcurrent runs: peak %d, avg %.2f\n", in, g.Concurrency.Peak, g.Concurrency.Avg)

	fmt.Fprintf(b, "\n%squeue wait by what held the lane (over holds that ended in the window)\n", in)
	switch {
	case !recorded:
		fmt.Fprintf(b, "%s  not recorded\n", in)
	case len(g.QueueWait) == 0:
		fmt.Fprintf(b, "%s  none\n", in)
	default:
		w := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
		fmt.Fprintf(w, "%s  held by\tholds\tp50\tp90\n", in)
		for _, h := range g.QueueWait {
			fmt.Fprintf(w, "%s  %s\t%d\t%s\t%s\n", in, h.Class, h.Holds, dur(h.P50), dur(h.P90))
		}
		w.Flush()
	}
	u := g.Usage
	fmt.Fprintf(b, "\n%susage of runs that ended (%s)\n", in, u.Source)
	fmt.Fprintf(b, "%s  runs: %d read (%d partial), %d not recorded\n", in, u.Runs, u.Partial, u.NotRecorded)
	fmt.Fprintf(b, "%s  tokens: output %d, input %d, cache read %d, cache write %d\n", in, u.OutputTokens, u.InputTokens,
		u.CacheReadTokens, u.CacheWriteTokens)
	fmt.Fprintf(b, "%s  cost: $%.2f (Claude Code), %d nano-AIU and %g premium requests (Copilot)\n", in, u.CostEstUSD,
		u.NanoAIU, u.PremiumRequests)
	fmt.Fprintf(b, "%s  model mismatches: %d\n", in, u.ModelMismatches)
}

// dur writes minutes as 45m, 3h05m or 2d04h, and nil as none.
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
