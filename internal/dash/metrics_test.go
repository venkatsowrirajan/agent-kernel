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

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

const day = int64(24 * 60 * 60)

// metricsDemo adds two weeks of lane history the Summary has numbers for.
// This week: three lanes whose PRs opened and merged, one of them after a
// question to you, one refused at launch, retried and lost a run, one
// running for 30 hours, a flaky check and overlapping runs. The week
// before: one PR that merged after two questions. The demo's own lanes
// last changed an hour ago, so only the 30-hour lane is stuck. Pages
// served from it read ak.db through the fixture's handle.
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
		if i == 0 {
			audit(id, at+600, "needs_decision", "running", "parked")
			audit(id, at+720, "answer", "parked", "running")
		}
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
	at := now - 10*day
	f.lane(db, "lm0006", "done", func(l *store.Lane) { l.Title, l.CreatedAt = "metrics last week", at })
	audit("lm0006", at, "submit", "", "queued")
	audit("lm0006", at+60, "launch", "queued", "running")
	for j := int64(0); j < 2; j++ {
		audit("lm0006", at+300+j*300, "needs_decision", "running", "parked")
		audit("lm0006", at+400+j*300, "answer", "parked", "running")
	}
	audit("lm0006", at+1800, "complete", "running", "verifying")
	audit("lm0006", at+2400, "follow", "verifying", "following")
	audit("lm0006", at+7200, "pr_merged", "following", "done")
	f.exec(`UPDATE lanes SET updated_at = ?`, now-3600)
	at = now - day
	fl := f.lane(db, "lm0004", "running", func(l *store.Lane) {
		l.Title, l.CreatedAt, l.UpdatedAt = "metrics refused", at, at+1260
	})
	audit(fl.ID, at, "submit", "", "queued")
	audit(fl.ID, at+300, "launch_refused", "queued", "failed")
	audit(fl.ID, at+900, "retry", "failed", "queued")
	audit(fl.ID, at+960, "launch", "queued", "running")
	audit(fl.ID, at+1200, "run_lost", "running", "queued")
	audit(fl.ID, at+1260, "launch", "queued", "running")
	at = now - 30*3600
	st := f.lane(db, "lm0005", "running", func(l *store.Lane) {
		l.Title, l.CreatedAt, l.UpdatedAt = "metrics stale", at, at+60
	})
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

// countReads counts the Summary's reads of store.LaneMetricsIn, two to a
// window: the window and the one before.
func countReads(r *rig) *int {
	n := new(int)
	r.srv.metrics.laneMetrics = func(q store.Q, now, since int64, by string, ws int64) (*store.Metrics, error) {
		*n++
		return store.LaneMetricsIn(q, now, since, by, ws)
	}
	return n
}

// Every number on the Summary is store.LaneMetricsIn's for the same
// window, or the window before's for a trend, worded for a person. The
// page has no form, no post and no button.
func TestSummaryPage(t *testing.T) {
	r, f := metricsRig(t)
	body := html.UnescapeString(r.page("/metrics"))
	m, err := store.LaneMetricsIn(f.s.DB, now, now-7*day, "", -1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.LaneMetricsIn(f.s.DB, now-7*day, now-14*day, "", -1)
	if err != nil {
		t.Fatal(err)
	}
	g, bg := m.Groups[0], b.Groups[0]
	v, rel, fk := g.Velocity, g.Reliability, g.Flake
	parked, wasParked := stateOf(g, "parked"), stateOf(bg, "parked")
	if v.PRs != 3 || v.Merged != 3 || bg.Velocity.Merged != 1 || bg.Velocity.PRs != 1 || rel.Failed != 2 ||
		fk.Flaky != 1 || parked.Visits != 1 || wasParked.Visits != 2 || rel.LostRuns != 1 {
		t.Fatalf("the seeded weeks read %+v and %+v", m, b)
	}
	review := *v.ToMergeP50 - *v.ToPRP50
	want := []string{
		`<a href="/metrics" aria-current="page">Activity</a>`,
		`<nav class="sub" aria-label="Activity views"><a href="/metrics" aria-current="page">Summary</a><a href="/lanes">Lanes</a></nav>`,
		`<p class="hello">This week the factory merged <b>3 PRs</b>, up from 1 the week before.</p>`,
		// Shipped.
		fmt.Sprintf(`<p class="stat"><b>%d</b><span>PRs opened</span><em>up from 1 the week before</em></p>`, v.PRs),
		fmt.Sprintf(`<p class="stat"><b>%.1f</b><span>fix rounds per PR</span></p>`, *v.RoundsPerMerge),
		`<p class="stat"><b>` + took(v.ToMergeP90) + `</b><span>slowest tenth to merge</span></p>`,
		// Where the time goes.
		`<p class="big"><b>` + took(v.ToMergeP50) + `</b><span>typical task, start to merge</span></p>`,
		`>Writing ` + took(v.ToPRP50) + `</span><span class="b">Review and fixes about ` + took(&review) + `</span>`,
		// Waiting on you.
		`<p class="stat"><b>1</b><span>times a task waited on you</span><em>down from 2 the week before</em></p>`,
		`<p class="stat"><b>` + took(parked.P50) + `</b><span>typical wait</span></p>`,
		// What went wrong: metricsDemo's refused lane, and the demo's that moved to failed.
		`<li><b>1</b><span>couldn't start a worker</span></li>`,
		`<li><b>1</b><span>failed for another reason</span></li>`,
		`<li><b>1</b><span>worker run died and restarted on its own</span></li>`,
		fmt.Sprintf(`<li><b>1</b><span>of %d check failures looks flaky<em>up from 0 the week before</em></span></li>`, fk.FailedChecks),
		// Stuck, from the snapshot.
		`<h2><span class="tile"><svg class="i" aria-hidden="true"><use href="#i-alert"/></svg></span>1 lane is stuck</h2>`,
		`<li><a href="/lanes#lm0005">metrics stale</a><span>running for 1d 5h</span></li>`,
		fmt.Sprintf(`Compared with the week before. Read <span class="age" data-at="%d">0s</span> ago.`, now),
	}
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("the page lacks %s", w)
		}
	}
	if g.Stale.Lanes[1].Lanes != 1 || g.Stale.Lanes[1].State != "running" {
		t.Errorf("ak metrics' stale count %+v, want the one running lane the page names", g.Stale.Lanes)
	}
	tabs := regexp.MustCompile(`<nav class="tabs"[^>]*>(.*?)</nav>`).FindStringSubmatch(body)
	names := regexp.MustCompile(`>(\w+)\s*(?:<|$)`).FindAllStringSubmatch(regexp.MustCompile(`<span class="count.*?</span></span>`).ReplaceAllString(tabs[1], ""), -1)
	var order []string
	for _, n := range names {
		order = append(order, n[1])
	}
	if strings.Join(order, " ") != "Decisions Memory Activity Admin" {
		t.Errorf("tabs %v", order)
	}
	main := body[strings.Index(body, `<main`):]
	for _, bad := range []string{"<form", `method="post"`, "<button", "p50", "p90", "verify_reject", "launch_refused",
		"Nothing is stuck", "<details"} {
		if strings.Contains(main, bad) {
			t.Errorf("the page holds %q", bad)
		}
	}
	// Each number shows once: the merged count and the typical time to
	// merge aren't repeated in a card.
	for _, once := range []string{"3 PRs", took(v.ToMergeP50)} {
		if n := strings.Count(main, once); n != 1 {
			t.Errorf("%s shows %d times", once, n)
		}
	}
}

// With nothing stuck, the stuck card is a green chip, and a quiet window
// says nothing merged and nothing went wrong.
func TestSummaryCalm(t *testing.T) {
	r, f := metricsRig(t)
	f.exec(`UPDATE lanes SET updated_at = ?`, now-3600)
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	body := html.UnescapeString(r.page("/metrics"))
	if !strings.Contains(body, `<span class="ok"><svg class="i" aria-hidden="true"><use href="#i-check"/></svg>Nothing is stuck</span>`) ||
		strings.Contains(body, `id="stuck"`) {
		t.Error("nothing stuck isn't the green chip")
	}
	r.clock = time.Unix(now+90*day, 0)
	body = html.UnescapeString(r.page("/metrics?since=24h"))
	for _, want := range []string{
		`<p class="hello">Today the factory merged <b>no PRs</b>.</p>`,
		`<p class="none">No PR merged in this window.</p>`,
		`<section class="card green" id="wrong">`,
		`<p class="none">Nothing went wrong.</p>`,
		`<p class="stat"><b>0</b><span>PRs opened</span><em>the same as the day before</em></p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("a quiet day lacks %s", want)
		}
	}
}

// summary words counts in the singular and plural, names every fail cause
// in words, lists five stuck lanes with a count of the rest, and doesn't
// call a paused lane stuck.
func TestSummaryWords(t *testing.T) {
	group := func(merged int) store.MetricsGroup {
		return store.MetricsGroup{Velocity: store.Velocity{Merged: merged, PRs: merged, ToPRP50: ptr(47),
			ToMergeP50: ptr(196), ToMergeP90: ptr(1351)}}
	}
	g := group(1)
	g.Reliability = store.Reliability{LostRuns: 2, DeadEvents: 1, FailedBy: []store.CauseCount{
		{Cause: "verify_reject_final", Lanes: 5}, {Cause: "fail", Lanes: 1}, {Cause: "run_lost_final", Lanes: 2}}}
	g.Flake = store.Flake{FailedChecks: 76, Flaky: 23}
	b := group(27)
	b.Flake = store.Flake{FailedChecks: 29, Flaky: 4}
	snap := &Snapshot{Now: 10 * day, PRs: map[string]*store.ForgePR{
		"f1": {LaneID: "f1", PolledAt: 10*day - 60, ReadAt: 8 * day},
	}}
	add := func(id, state, reason string, at int64) {
		var v supervisor.LaneView
		v.ID, v.Title, v.State, v.ParkedReason, v.UpdatedAt = id, "lane "+id, state, reason, at
		snap.Lanes = append(snap.Lanes, v)
	}
	add("f1", "following", "", 9*day)
	add("p1", "parked", lane.ReasonPaused, day)
	add("p2", "parked", lane.ReasonDecision, 7*day)
	add("q1", "queued", "", 6*day)
	add("v1", "verifying", "", 5*day)
	add("r1", "running", "", 4*day)
	add("r2", "running", "", 3*day)
	add("d1", "done", "", day)
	add("r3", "running", "", 10*day-3600)
	p := summary(metricsRead{m: &store.Metrics{Groups: []store.MetricsGroup{g}},
		before: &store.Metrics{Groups: []store.MetricsGroup{b}}, at: time.Unix(10*day, 0)}, windowOf("7d"), snap)
	if got := p.Hello; got != (Hello{"This week the factory merged ", "1 PR", ", down from 27 the week before."}) {
		t.Errorf("hello %+v", got)
	}
	if p.StuckHead != "6 lanes are stuck" || p.StuckMore != 1 || len(p.Stuck) != stuckList {
		t.Fatalf("stuck %q, %d more, %+v", p.StuckHead, p.StuckMore, p.Stuck)
	}
	var stuck []string
	for _, s := range p.Stuck {
		stuck = append(stuck, s.ID+": "+s.Why)
	}
	if got := strings.Join(stuck, "; "); got != "r2: running for 7d; r1: running for 6d; v1: in checks or review for 5d; "+
		"q1: queued for 4d; p2: waiting on you for 3d" {
		t.Errorf("stuck, oldest first: %s", got)
	}
	wrong := map[string]Wrong{}
	for _, w := range p.Wrong {
		wrong[w.Label] = w
	}
	for label, n := range map[string]int{
		"still failed their checks after the last fix attempt": 5,
		"was given up by its worker":                           1,
		"lost their workers too many times":                    2,
		"worker runs died and restarted on their own":          2,
		"event the factory gave up on":                         1,
		"of 76 check failures look flaky":                      23,
	} {
		if wrong[label].N != n {
			t.Errorf("%q: %+v, want %d", label, wrong[label], n)
		}
	}
	if d := wrong["of 76 check failures look flaky"].Delta; d != "up from 4 the week before" {
		t.Errorf("flaky delta %q", d)
	}
	if p.Time == nil || p.Time.Typical != "3h 16m" || p.Time.Writing != "47m" || p.Time.Review != "about 2h 29m" ||
		p.Time.Step != 5 {
		t.Errorf("time %+v", p.Time)
	}
	if p.Shipped[2].Value != "22h 31m" {
		t.Errorf("slowest tenth %+v", p.Shipped[2])
	}
	// A followed PR with no good read for two days is stuck on that.
	p = summary(metricsRead{m: &store.Metrics{Groups: []store.MetricsGroup{g}},
		before: &store.Metrics{Groups: []store.MetricsGroup{b}}}, windowOf("7d"), &Snapshot{Now: snap.Now, PRs: snap.PRs,
		Lanes: snap.Lanes[:1]})
	if len(p.Stuck) != 1 || p.Stuck[0].Why != "no GitHub read for 2d" {
		t.Errorf("unread PR: %+v", p.Stuck)
	}
}

// ?since= picks the window, and any other value is 7 days. Each window
// reads twice, itself and the window before.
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
		w := windowOf(c.on)
		if w.Seconds != c.days*day || !strings.Contains(body, `<p class="hello">`+w.Name+` the factory merged`) ||
			!strings.Contains(body, "Compared with "+w.Before+".") {
			t.Errorf("%s doesn't word the %s window", c.path, c.on)
		}
	}
	if *reads != 6 {
		t.Errorf("%d reads for three windows, the default twice, want two each", *reads)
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
	if *reads != 2 {
		t.Fatalf("%d reads for two pages inside the TTL", *reads)
	}
	if !strings.Contains(body, fmt.Sprintf(`Read <span class="age" data-at="%d">59s</span> ago`, now)) {
		t.Error("a cached read looks fresher than it is")
	}
	r.page("/metrics?workspace=mai")
	r.page("/metrics?since=30d")
	if *reads != 6 {
		t.Fatalf("%d reads, want two more each for a workspace and a window", *reads)
	}
	r.clock = r.clock.Add(time.Second)
	body = r.page("/metrics")
	if *reads != 8 {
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
	for _, want := range []string{`<nav class="tabs"`, `id="dot"`, `<footer>`, `aria-label="Window"`} {
		if !strings.Contains(body, want) {
			t.Errorf("a failed read loses %s", want)
		}
	}
	if strings.Contains(body, `<section`) || strings.Contains(body, `class="foot`) {
		t.Error("a failed read shows numbers")
	}
	if n != 2 {
		t.Errorf("%d reads, want the failure not cached", n)
	}
	// Before Run opens ak.db there's nothing to read and no error to show.
	r.srv.live.ro = nil
	if body := r.page("/metrics"); strings.Contains(body, "notice") || strings.Contains(body, "<section") {
		t.Error("no handle shows a notice or numbers")
	}
}

func TestTook(t *testing.T) {
	for _, c := range []struct {
		in   *float64
		want string
	}{
		{nil, "none"}, {ptr(0), "0m"}, {ptr(0.2), "<1m"}, {ptr(45), "45m"}, {ptr(185), "3h 5m"}, {ptr(120), "2h"},
		{ptr(24*60 + 4*60 + 29), "1d 4h"}, {ptr(2 * 24 * 60), "2d"},
	} {
		if got := took(c.in); got != c.want {
			t.Errorf("took(%v) = %s, want %s", c.in, got, c.want)
		}
	}
}

func ptr(v float64) *float64 { return &v }
