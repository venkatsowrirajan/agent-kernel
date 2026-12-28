package dash

import (
	"context"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

const day = int64(24 * 60 * 60)

// metricsDemo adds a week of lane history the Metrics tab has numbers for:
// three lanes whose PRs opened and merged, one refused at launch, retried
// and lost a run, one running for 30 hours, a flaky check and overlapping
// runs. Pages served from it read ak.db through the fixture's handle.
func (f *fixture) metricsDemo() {
	f.t.Helper()
	db := f.s.DB
	audit := func(id string, at int64, action, before, after string) {
		f.t.Helper()
		if err := store.Audit(db, store.AuditRow{At: at, Actor: "kernel", LaneID: id, Action: action, Before: before,
			After: after}); err != nil {
			f.t.Fatal(err)
		}
	}
	run := func(l *store.Lane, inc int, from, to int64) {
		f.t.Helper()
		if err := store.InsertRun(db, &store.Run{LaneID: l.ID, Incarnation: inc, Token: fmt.Sprint("m-", l.ID, inc),
			Adapter: "stub", Phase: store.PhaseLive, StartedAt: from, EndedAt: to}); err != nil {
			f.t.Fatal(err)
		}
	}
	for i, id := range []string{"lm0001", "lm0002", "lm0003"} {
		at := now - 2*day + int64(i)*600
		l := f.lane(db, id, "done", func(l *store.Lane) { l.Title, l.CreatedAt = "metrics "+id, at })
		audit(id, at, "submit", "", "queued")
		audit(id, at+60, "launch", "queued", "running")
		audit(id, at+1860, "complete", "running", "verifying")
		audit(id, at+2400, "follow", "verifying", "following")
		audit(id, at+3600, "follow_up", "following", "queued")
		audit(id, at+3660, "launch", "queued", "running")
		audit(id, at+4200, "complete", "running", "verifying")
		audit(id, at+4500, "follow", "verifying", "following")
		audit(id, at+int64(3+i)*3600+600, "pr_merged", "following", "done")
		run(l, 1, at+60, at+1860)
		run(l, 2, at+3660, at+4200)
	}
	at := now - day
	fl := f.lane(db, "lm0004", "running", func(l *store.Lane) { l.Title, l.CreatedAt = "metrics refused", at })
	audit(fl.ID, at, "submit", "", "queued")
	audit(fl.ID, at+300, "launch_refused", "queued", "failed")
	audit(fl.ID, at+900, "retry", "failed", "queued")
	audit(fl.ID, at+960, "launch", "queued", "running")
	audit(fl.ID, at+1200, "run_lost", "running", "queued")
	audit(fl.ID, at+1260, "launch", "queued", "running")
	at = now - 30*3600
	st := f.lane(db, "lm0005", "running", func(l *store.Lane) { l.Title, l.CreatedAt = "metrics stale", at })
	audit(st.ID, at, "submit", "", "queued")
	audit(st.ID, at+60, "launch", "queued", "running")
	run(st, 1, at+60, 0)
	for i, p := range []map[string]any{
		{"passed": false, "command": "go test ./...", "exit": 1},
		{"passed": true},
	} {
		if _, _, err := store.InsertEvent(db, now-2*day+1900+int64(i)*60, store.NewEvent{Source: "kernel",
			Type: "kernel.checked", LaneID: "lm0001", DedupKey: fmt.Sprint("mcheck", i),
			Payload: map[string]any{"key": "h1 k", "result": p}}); err != nil {
			f.t.Fatal(err)
		}
	}
	f.serveRO = true
}

// metricsRig serves the demo with metricsDemo's history, reading ak.db
// through a read-only handle as Run would.
func metricsRig(t *testing.T, more ...func(*fixture)) (*rig, *fixture) {
	t.Helper()
	f := newFixture(t)
	f.demo()
	f.metricsDemo()
	for _, m := range more {
		m(f)
	}
	r := newRig(t)
	r.leader.Store(true)
	r.srv.Poll()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap, r.srv.live.ro = snap, f.reader()
	return r, f
}

// countReads counts the tab's reads of store.LaneMetricsIn.
func countReads(r *rig) *int {
	n := new(int)
	r.srv.metrics.laneMetrics = func(q store.Q, now, since int64, by string, ws int64) (*store.Metrics, error) {
		*n++
		return store.LaneMetricsIn(q, now, since, by, ws)
	}
	return n
}

// Every number on the page is store.LaneMetricsIn's for the same window,
// worded as ak metrics words it. The page has no form, no post and no red.
func TestMetricsPage(t *testing.T) {
	r, f := metricsRig(t)
	body := html.UnescapeString(r.page("/metrics"))
	m, err := store.LaneMetricsIn(f.s.DB, now, now-7*day, "", -1)
	if err != nil {
		t.Fatal(err)
	}
	g := m.Groups[0]
	v, rel, fk, c := g.Velocity, g.Reliability, g.Flake, g.Concurrency
	if v.PRs != 3 || v.Merged != 3 || rel.Failed != 2 || fk.Flaky != 1 || c.Peak < 2 || m.RunsWithoutStart != 0 {
		t.Fatalf("the seeded week reads %+v", m)
	}
	stamp := func(at int64) string { return time.Unix(at, 0).Format("2 Jan 15:04") }
	want := []string{
		`<a href="/lanes" aria-current="page">Activity</a>`,
		`<nav class="sub" aria-label="Activity views"><a href="/lanes">Lanes</a><a href="/metrics" aria-current="page">Metrics</a></nav>`,
		fmt.Sprintf(`<p class="hello">Last 7 days: %d PRs opened, %d merged, %d lanes failed.</p>`, v.PRs, v.Merged, rel.Failed),
		fmt.Sprintf(`From %s to %s · read <span class="age" data-at="%d">0s</span> ago`, stamp(now-7*day), stamp(now), now),
		fmt.Sprintf(`<span class="t">%d PRs opened · %d merged</span>`, v.PRs, v.Merged),
		`<span class="chip-s">Velocity</span>to merge p50 ` + dur(v.ToMergeP50) + `</span>`,
		fmt.Sprintf(`<dt>PRs opened</dt><dd>%d · lane created to PR p50 %s, p90 %s</dd>`, v.PRs, dur(v.ToPRP50), dur(v.ToPRP90)),
		fmt.Sprintf(`<dt>PRs merged</dt><dd><span class="good">%d</span> · lane created to merge p50 %s, p90 %s</dd>`,
			v.Merged, dur(v.ToMergeP50), dur(v.ToMergeP90)),
		fmt.Sprintf(`<dt>Follow-up rounds</dt><dd>%.1f per merged PR (%d/%d)</dd>`, *v.RoundsPerMerge, v.Rounds, v.Merged),
		fmt.Sprintf(`<dt>Lanes over 24h in one state</dt><dd>running 1</dd><dt>Followed PRs with no good forge read</dt><dd>%d</dd>`,
			g.Stale.PRsUnread),
		`<span class="t">1 lane stale over 24h</span>`,
		fmt.Sprintf(`<span class="t">%d lanes failed</span>
<span class="s"><span class="chip-s">Failures</span>retries %d · lost runs %d · dead events %d</span>`, rel.Failed, rel.Retries, rel.LostRuns, rel.DeadEvents),
		// The demo's failed lane moved to failed, and metricsDemo's was refused.
		`<dt>Causes</dt><dd><code>launch_refused</code> 1 · <code>move</code> 1</dd>`,
		fmt.Sprintf(`<dt>Retries</dt><dd>%d</dd><dt>Lost runs</dt><dd>%d</dd><dt>Dead events</dt><dd>%d</dd>`,
			rel.Retries, rel.LostRuns, rel.DeadEvents),
		fmt.Sprintf(`<span class="t">%d of %d failed check runs looked flaky</span>`, fk.Flaky, fk.FailedChecks),
		fmt.Sprintf(`<span class="chip-s">Proxy</span>on %s</span>`, plural(fk.Lanes, "lane", "lanes")),
		fmt.Sprintf(`<span class="t">Peak %d runs at once</span>`, c.Peak),
		fmt.Sprintf(`<span class="chip-s">Runs</span>avg %.2f</span>`, c.Avg),
		fmt.Sprintf(`<a class="chip" href="#stale">Stale %d</a><a class="chip" href="#failures">Failures %d</a>`,
			1+g.Stale.PRsUnread, rel.Failed),
	}
	for _, st := range g.States {
		want = append(want, fmt.Sprintf(`<dt>%s</dt><dd>%s · %s · p50 %s<span class="meter %s">`, st.State,
			dur(&st.TotalMinutes), plural(st.Visits, "visit", "visits"), dur(st.P50), stateTone[st.State]))
	}
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("the page lacks %s", w)
		}
	}
	tabs := regexp.MustCompile(`<nav class="tabs"[^>]*>(.*?)</nav>`).FindStringSubmatch(body)
	names := regexp.MustCompile(`>(\w+)\s*(?:<|$)`).FindAllStringSubmatch(regexp.MustCompile(`<span class="count.*?</span></span>`).ReplaceAllString(tabs[1], ""), -1)
	var order []string
	for _, n := range names {
		order = append(order, n[1])
	}
	if strings.Join(order, " ") != "Decisions Memory Activity Admin Captain" {
		t.Errorf("tabs %v", order)
	}
	main := body[strings.Index(body, `<main`):]
	for _, bad := range []string{"<form", `method="post"`, "<button"} {
		if strings.Contains(main, bad) {
			t.Errorf("the page holds %q", bad)
		}
	}
	if red := regexp.MustCompile(`class="[^"]*\bred\b`).FindString(main); red != "" {
		t.Errorf("the page has a red tone: %s", red)
	}
	if n := strings.Count(body, `<article class="card `); n != 6 {
		t.Errorf("%d cards, want 6", n)
	}
	if !strings.Contains(body, `<article class="card amber" id="stale">`) || !strings.Contains(body, `<article class="card amber" id="failures">`) {
		t.Error("stale and failures aren't amber")
	}
	if strings.Contains(body, "sum-note") {
		t.Error("a data quality line with every run started")
	}
}

// The window chips keep the workspace, ?since= picks the window, and any
// other value is 7 days.
func TestMetricsWindow(t *testing.T) {
	r, _ := metricsRig(t)
	reads := countReads(r)
	for _, c := range []struct {
		path, on string
		days     int64
	}{
		{"/metrics", "7d", 7},
		{"/metrics?since=24h", "24h", 1},
		{"/metrics?since=30d", "30d", 30},
		{"/metrics?since=bogus", "7d", 7},
	} {
		body := r.page(c.path)
		marked := regexp.MustCompile(`<a class="chip" href="/metrics\?since=(\w+)" aria-current="true">`).FindAllStringSubmatch(body, -1)
		if len(marked) != 1 || marked[0][1] != c.on {
			t.Errorf("%s marks %v, want %s", c.path, marked, c.on)
		}
		from := "From " + time.Unix(now-c.days*day, 0).Format("2 Jan 15:04") + " to "
		if !strings.Contains(body, from) {
			t.Errorf("%s lacks %q", c.path, from)
		}
	}
	if *reads != 3 {
		t.Errorf("%d reads for three windows, the default twice", *reads)
	}
	// A quiet window: nothing moved in the 24 hours a month on.
	r.clock = time.Unix(now+30*day, 0)
	if body := r.page("/metrics?since=24h"); !strings.Contains(body, `<p class="hello">Nothing moved in the last 24 hours.</p>`) {
		t.Error("a quiet window says something moved")
	}
}

// A read is cached per window and workspace for MetricsTTL, and its age
// says when it was read, not when the page rendered.
func TestMetricsCache(t *testing.T) {
	r, _ := metricsRig(t, (*fixture).workspaces)
	reads := countReads(r)
	r.page("/metrics")
	r.clock = r.clock.Add(MetricsTTL - time.Second)
	body := r.page("/metrics")
	if *reads != 1 {
		t.Fatalf("%d reads for two pages inside the TTL", *reads)
	}
	if !strings.Contains(body, fmt.Sprintf(`read <span class="age" data-at="%d">59s</span> ago`, now)) {
		t.Error("a cached read looks fresher than it is")
	}
	r.page("/metrics?workspace=mai")
	r.page("/metrics?since=30d")
	if *reads != 3 {
		t.Fatalf("%d reads, want one more each for a workspace and a window", *reads)
	}
	r.clock = r.clock.Add(time.Second)
	body = r.page("/metrics")
	if *reads != 4 {
		t.Fatalf("%d reads, want a fresh one past the TTL", *reads)
	}
	if !strings.Contains(body, fmt.Sprintf(`data-at="%d">0s</span> ago`, now+60)) {
		t.Error("a fresh read's age isn't 0s")
	}
}

// A failed read says so in one line, keeps the shell, and isn't cached.
func TestMetricsReadError(t *testing.T) {
	r, _ := metricsRig(t)
	n := 0
	r.srv.metrics.laneMetrics = func(store.Q, int64, int64, string, int64) (*store.Metrics, error) {
		n++
		return nil, errors.New("disk on fire")
	}
	body := r.page("/metrics")
	r.page("/metrics")
	if !strings.Contains(body, `<p class="notice">ak dash couldn&#39;t read the metrics: disk on fire</p>`) {
		t.Error("no notice for a failed read")
	}
	for _, want := range []string{`<nav class="tabs"`, `id="dot"`, `<footer>`, `aria-labelledby="f-win"`} {
		if !strings.Contains(body, want) {
			t.Errorf("a failed read loses %s", want)
		}
	}
	if strings.Contains(body, `<article`) || strings.Contains(body, `class="readline"`) {
		t.Error("a failed read shows numbers")
	}
	if n != 2 {
		t.Errorf("%d reads, want the failure not cached", n)
	}
	// Before Run opens ak.db there's nothing to read and no error to show.
	r.srv.live.ro = nil
	if body := r.page("/metrics"); strings.Contains(body, "notice") || strings.Contains(body, "<article") {
		t.Error("no handle shows a notice or numbers")
	}
}

func TestDur(t *testing.T) {
	for _, c := range []struct {
		in   *float64
		want string
	}{
		{nil, "none"}, {ptr(0), "0m"}, {ptr(0.2), "<1m"}, {ptr(45), "45m"}, {ptr(185), "3h05m"},
		{ptr(24*60 + 4*60 + 29), "1d04h"}, {ptr(2*24*60 + 4*60), "2d04h"},
	} {
		if got := dur(c.in); got != c.want {
			t.Errorf("dur(%v) = %s, want %s", c.in, got, c.want)
		}
	}
}

func ptr(v float64) *float64 { return &v }
