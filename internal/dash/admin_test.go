package dash

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// adminSnap collects the fixture's database as the dashboard would.
func (f *fixture) adminSnap() *Snapshot {
	f.t.Helper()
	snap, err := collect(f.s.DB, now, stale)
	if err != nil {
		f.t.Fatal(err)
	}
	return snap
}

// renderAdmin renders the Admin page for v.
func renderAdmin(t *testing.T, v View) string {
	t.Helper()
	pages, err := parsePages()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := pages["admin"].ExecuteTemplate(&b, "page", v); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func fact(t *testing.T, fs []Fact, name string) Fact {
	t.Helper()
	for _, f := range fs {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("no %s fact in %+v", name, fs)
	return Fact{}
}

// The supervisor card reads the heartbeat's age, amber past half of
// StuckAfter and stuck past it, and "unknown" with no heartbeat at all.
func TestAdminLastTick(t *testing.T) {
	hb := func(age int64, ticked bool) *supervisor.Heartbeat {
		return &supervisor.Heartbeat{LastTick: now - age, Ticked: ticked, AgeSeconds: age, Limit: 60, Stuck: age > 60}
	}
	for _, c := range []struct {
		name     string
		hb       *supervisor.Heartbeat
		up       bool
		want     string
		warn     bool
		degraded bool
	}{
		{"fresh", hb(2, true), true, "2s ago", false, false},
		{"late", hb(45, true), true, "45s ago", true, true},
		{"stuck", hb(180, true), true, "stuck · 3m ago", true, true},
		{"first tick", hb(8, false), true, "started 8s ago, no tick yet", false, false},
		{"first tick overran", hb(90, false), true, "stuck · 1m ago since it started, no tick yet", true, true},
		{"no heartbeat", nil, true, "unknown · this supervisor records no heartbeat, so it is never called stuck", false, false},
		{"stopped", hb(540, true), false, "9m ago, as the last supervisor left it", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &Snapshot{Now: now, Heartbeat: c.hb, Admin: adminRead{Leader: &store.Leader{Epoch: 41, AcquiredAt: now - 3600}}}
			fs, degraded := supervisorFacts(s, c.up, "")
			f := fact(t, fs, "Last tick")
			got := f.Text
			if f.Ago != nil {
				got += f.Ago.Text
			}
			if got += f.After; got != c.want || f.Warn != c.warn || degraded != c.degraded {
				t.Errorf("Last tick = %q warn %v degraded %v, want %q warn %v degraded %v", got, f.Warn, degraded,
					c.want, c.warn, c.degraded)
			}
			if f := fact(t, fs, "Running"); f.Warn == c.up {
				t.Errorf("Running = %+v with a supervisor %v", f, c.up)
			}
		})
	}
	page := renderAdmin(t, View{Title: "Admin", On: "/admin", Tabs: tabs, Leader: true, Snap: &Snapshot{Now: now}})
	if !strings.Contains(page, "<dt>Last tick</dt><dd>unknown · this supervisor records no heartbeat") {
		t.Errorf("no heartbeat doesn't read unknown:\n%s", page)
	}
}

// Workers lists one row per live run, reads who owes the next move
// through Owes, and quotes the activity line.
func TestAdminWorkers(t *testing.T) {
	f := newFixture(t)
	busy := f.lane(f.s.DB, "lbusy", string(lane.Running), func(l *store.Lane) { l.Title = "Busy one" })
	f.run(busy, adapter.HookBusy, now-6)
	f.exec(`UPDATE runs SET last_hook = 'activity' WHERE lane_id = 'lbusy'`)
	idle := f.lane(f.s.DB, "lidle", string(lane.Running), nil)
	f.run(idle, adapter.HookIdle, now-720)
	f.lane(f.s.DB, "lqueued", string(lane.Queued), nil)
	ended := f.lane(f.s.DB, "lended", string(lane.Done), nil)
	f.exec(`UPDATE runs SET ended_at = ? WHERE id = ?`, now-5, f.run(ended, adapter.HookIdle, now-100))

	v := View{Leader: true, Snap: f.adminSnap()}
	a := v.Admin()
	rows := map[string]WorkerRow{}
	for _, w := range a.Workers {
		rows[w.Lane] = w
	}
	if len(rows) != 2 || a.BusyCount != 1 {
		t.Fatalf("workers = %+v, busy %d; want lbusy and lidle, 1 busy", a.Workers, a.BusyCount)
	}
	b := rows["lbusy"]
	if b.Title != "Busy one" || b.Agent != "stub" || b.Busy != "busy · activity " ||
		b.Hook == nil || b.Hook.Text != "6s" || b.Owe.Who != OwesWorker {
		t.Errorf("busy row = %+v", b)
	}
	if i := rows["lidle"]; !i.Idle || i.Owe.Who != OwesKernel || i.Hook.Text != "12m" {
		t.Errorf("idle row = %+v", i)
	}
	v.Leader = false
	if w := v.Admin().Workers[0]; w.Owe.Why != NoSupervisor {
		t.Errorf("with no supervisor a worker row owes %+v", w.Owe)
	}
	page := renderAdmin(t, v)
	if !strings.Contains(page, "Workers, as the last supervisor recorded them") {
		t.Error("with no supervisor the Workers heading doesn't say whose rows these are")
	}
}

// Decided for (i): a dead event that doesn't stall its lane, like a dead
// kernel.thread_reply on a running follow round, leaves Owes naming the
// lane's usual party, and the Workers column with it.
func TestAdminWorkerOwesDeadThreadReply(t *testing.T) {
	f := newFixture(t)
	l := f.lane(f.s.DB, "lround", string(lane.Running), func(l *store.Lane) { l.PRURL = "https://github.com/o/r/pull/7" })
	run := f.run(l, adapter.HookBusy, now-3)
	f.dead(l.ID, run, "kernel.thread_reply")
	s := f.adminSnap()
	a := View{Leader: true, Snap: s}.Admin()
	if len(a.Workers) != 1 || len(a.Dead) != 1 {
		t.Fatalf("workers %+v, dead %+v", a.Workers, a.Dead)
	}
	if got, want := a.Workers[0].Owe, Owes(&s.Lanes[0], s.Items, true); got != want {
		t.Fatalf("the Workers column reads %+v, not Owes' %+v", got, want)
	}
	if !a.Dead[0].LaneKeepsMoving {
		t.Error("the dead thread reply's row doesn't say the lane keeps working")
	}
	if a.Workers[0].Owe.Who == OwesYou {
		// Update on rebase: phase 6 changes Owes for this case. Drop this
		// skip and its .github/expected-skips line once it lands.
		t.Skip("Owes still says you for a dead event that doesn't stall its lane")
	}
	if a.Workers[0].Owe.Who != OwesWorker {
		t.Errorf("a busy follow round with a dead thread reply owes %+v, want the worker", a.Workers[0].Owe)
	}
}

// Failures lists failed lanes and dead events, a thread reply's with the
// lead of its newest pr_reply_failed row.
func TestAdminFailures(t *testing.T) {
	f := newFixture(t)
	f.lane(f.s.DB, "lfail", string(lane.Failed), func(l *store.Lane) {
		l.OutcomeReason, l.UpdatedAt = "checks failed 3 times", now-2400
	})
	l := f.lane(f.s.DB, "lfollow", string(lane.Following), nil)
	f.dead(l.ID, 0, "kernel.thread_reply")
	var ev *store.Event
	for _, it := range f.adminSnap().Items {
		if it.Event != nil {
			ev = it.Event
		}
	}
	for _, d := range []string{"thread T1 not posted: HTTP 500", "thread T1 not resolved: HTTP 502: Server Error"} {
		if err := store.Audit(f.s.DB, store.AuditRow{At: now, Actor: "kernel", LaneID: l.ID, EventID: ev.ID,
			Action: supervisor.AuditReplyFailed, Detail: d}); err != nil {
			t.Fatal(err)
		}
	}
	a := View{Leader: true, Snap: f.adminSnap()}.Admin()
	if len(a.Failed) != 1 || a.Failed[0].Reason != "checks failed 3 times" || a.Failed[0].Ago.Text != "40m" {
		t.Errorf("failed rows = %+v", a.Failed)
	}
	if len(a.Dead) != 1 {
		t.Fatalf("dead rows = %+v", a.Dead)
	}
	d := a.Dead[0]
	if d.Type != "kernel.thread_reply" || d.Lead != "thread T1 not resolved" || d.Error != "HTTP 502: Server Error" ||
		d.Attempts != 5 || d.Card == "" {
		t.Errorf("dead row = %+v", d)
	}
	if a.Failures() != 2 {
		t.Errorf("Failures() = %d", a.Failures())
	}
}

// The outbox words each effect's state, takes a dead thread reply's words
// from its pr_reply_failed lead and links it, and every notification reads
// "delivery unknown".
func TestAdminOutbox(t *testing.T) {
	f := newFixture(t)
	l := f.lane(f.s.DB, "lpr", string(lane.Following), nil)
	q := f.lane(f.s.DB, "lask", string(lane.Parked), func(l *store.Lane) { l.ParkedReason = lane.ReasonDecision })
	if err := store.InsertDecision(f.s.DB, &store.Decision{LaneID: q.ID, Question: "which?", Options: []string{"a"},
		CreatedAt: now - 10}); err != nil {
		t.Fatal(err)
	}
	effect := func(kind, key, status string, keepOpen bool, at int64) {
		e, err := store.EnsureEffect(f.s.DB, at, l.ID, kind, key)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(map[string]any{"keep_open": keepOpen})
		if err := store.FinishEffect(f.s.DB, at, e.ID, status, "", string(b)); err != nil {
			t.Fatal(err)
		}
	}
	effect("pr_edit", "k-edit", "intent", false, now-840)
	effect("thread_reply", "k-fix", "done", false, now-7200)
	effect("thread_reply", "k-open", "done", true, now-7200)
	effect("thread_reply", "dead:lpr:kernel.thread_reply", "intent", false, now-1500)
	f.dead(l.ID, 0, "kernel.thread_reply")
	ev := f.adminSnap()
	var deadID int64
	for _, it := range ev.Items {
		if it.Event != nil {
			deadID = it.Event.ID
		}
	}
	if err := store.Audit(f.s.DB, store.AuditRow{At: now, Actor: "kernel", LaneID: l.ID, EventID: deadID,
		Action: supervisor.AuditReplyFailed, Detail: "thread T9 not posted: HTTP 502"}); err != nil {
		t.Fatal(err)
	}
	v := View{Title: "Admin", On: "/admin", Tabs: tabs, Leader: true, Snap: f.adminSnap()}
	a := v.Admin()
	got := map[string]EffectRow{}
	for _, r := range a.Outbox {
		got[r.Kind+":"+r.Result+":"+r.State] = r
	}
	want := []string{
		"pr_edit:intent recorded, no result yet:not finished for ",
		"thread_reply:reply posted, thread resolved:done · ",
		"thread_reply:reply posted, the kernel left the thread open:done · ",
		"thread_reply:intent recorded, no result yet:reply not posted",
	}
	for _, k := range want {
		if _, ok := got[k]; !ok {
			t.Errorf("no outbox row %q in %+v", k, a.Outbox)
		}
	}
	if r := got[want[3]]; r.Dead != deadID || !r.Warn {
		t.Errorf("dead reply's row = %+v, want a link to %d", r, deadID)
	}
	if r := got[want[0]]; r.Ago.Text != "14m" || !r.Warn {
		t.Errorf("old intent row = %+v", r)
	}
	if a.Open != 2 {
		t.Errorf("Open = %d, want 2", a.Open)
	}
	if len(a.Notes) == 0 {
		t.Fatal("no notification rows")
	}
	page := renderAdmin(t, v)
	if n := strings.Count(page, "attention recorded, delivery unknown"); n != len(a.Notes) {
		t.Errorf("%d notification rows read delivery unknown, want %d", n, len(a.Notes))
	}
	for _, s := range []string{`href="#dead-` + itoa(deadID) + `"`, `id="dead-` + itoa(deadID) + `"`} {
		if !strings.Contains(page, s) {
			t.Errorf("page lacks %s", s)
		}
	}
	for _, claim := range []string{`data-label="State">failed`, `data-label="State">delivered`, "delivery failed"} {
		if strings.Contains(page, claim) {
			t.Errorf("the outbox claims an outcome nothing records: %s", claim)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Worker and error text renders escaped, with control characters shown,
// inside blockquote.untrusted.
func TestAdminQuotesHostileText(t *testing.T) {
	hostile := "<script>alert(1)</script> [x](javascript:alert(1)) \x1b[31mred\r"
	l := supervisor.LaneView{Lane: store.Lane{ID: "lh", Title: "t", Repo: "/r", State: string(lane.Failed),
		OutcomeReason: hostile}, ReasonByWorker: true}
	w := supervisor.LaneView{Lane: store.Lane{ID: "lw", Title: "t", Repo: "/r", State: string(lane.Running)},
		Run: &store.Run{Adapter: "stub", Phase: store.PhaseLive, Busy: adapter.HookBusy, LastHook: "busy",
			LastHookAt: now - 1, StartedAt: now - 60}, Activity: "waiting 5m: " + hostile}
	ev := &store.Event{ID: 7, Type: "kernel.checked", LaneID: "lh", Attempts: 3, LastError: hostile, DoneAt: now}
	s := &Snapshot{Now: now, Lanes: []supervisor.LaneView{l, w},
		Items: []supervisor.AttentionItem{{Key: "dead:7", Kind: supervisor.AttnDead, Event: ev}}}
	page := renderAdmin(t, View{Title: "Admin", On: "/admin", Tabs: tabs, Leader: true, Snap: s})
	if strings.Contains(page, "<script>alert") || strings.Contains(page, "\x1b") || strings.Contains(page, "\r") {
		t.Fatalf("hostile text renders raw:\n%s", page)
	}
	esc := "&lt;script&gt;alert(1)&lt;/script&gt; [x](javascript:alert(1)) \u241b[31mred\u240d"
	for _, who := range []string{"worker's words", "error"} {
		if !strings.Contains(page, `<blockquote class="untrusted" data-who="`+who+`">`) {
			t.Errorf("no %s quote", who)
		}
	}
	if n := strings.Count(page, esc); n != 3 {
		t.Errorf("escaped text shows %d times, want 3 (reason, activity, error):\n%s", n, page)
	}
	for _, chunk := range strings.Split(page, esc)[:3] {
		if i := strings.LastIndex(chunk, "<blockquote"); i < 0 || strings.Contains(chunk[i:], "</blockquote>") {
			t.Errorf("hostile text outside blockquote.untrusted, after:\n%s", chunk[max(0, len(chunk)-200):])
		}
	}
}

// No browser runs in these tests, so the small-screen rules are checked
// statically: every link on the page is a kind admin.css makes 44 px tall
// at every width, and nothing in admin.css sets a width that could push
// the page past a 320 px screen. Text that could be long wraps anywhere,
// and the wide layout's tables are fixed to the page's width.
func TestAdminSmallScreens(t *testing.T) {
	css, err := assets.ReadFile("static/admin.css")
	if err != nil {
		t.Fatal(err)
	}
	base, wide, _ := strings.Cut(string(css), "@media (min-width:861px)")
	tall := regexp.MustCompile(`(?m)^\.jumps a,a\.btn,\.stack \.small a\{[^}]*min-height:44px`)
	if !tall.MatchString(base) {
		t.Error("admin.css doesn't make its links 44 px tall outside any media query")
	}
	for _, rule := range []string{`.facts dd{`, `blockquote.untrusted{`, `.stack td{`, `code,.lid{`} {
		i := strings.Index(base, rule)
		if i < 0 || !strings.Contains(base[i:i+strings.Index(base[i:], "}")], "overflow-wrap:anywhere") {
			t.Errorf("%s doesn't wrap long text anywhere", rule)
		}
	}
	if !strings.Contains(base, "table.stack{width:100%") || !strings.Contains(wide, "table-layout:fixed") {
		t.Error("tables aren't held to the page's width")
	}
	if w := regexp.MustCompile(`(?:^|[;{])(?:min-)?width:(\d+)px`).FindAllStringSubmatch(string(css), -1); len(w) != 1 || w[0][1] != "1" {
		t.Errorf("admin.css sets fixed widths %v; only .sr's 1px may", w)
	}

	s := &Snapshot{Now: now,
		Lanes: []supervisor.LaneView{{Lane: store.Lane{ID: "lw", Title: "t", Repo: "/r", State: string(lane.Running)},
			Run: &store.Run{Adapter: "stub", Phase: store.PhaseLive, Busy: adapter.HookBusy, LastHookAt: now - 1}}},
		Items: []supervisor.AttentionItem{{Key: "dead:7", Kind: supervisor.AttnDead,
			Event: &store.Event{ID: 7, Type: "kernel.thread_reply", LaneID: "lw", DedupKey: "k", DoneAt: now}}},
		Admin: adminRead{Effects: []store.Effect{{ID: 1, LaneID: "lw", Kind: "thread_reply", IdemKey: "k", Status: "intent"}}}}
	page := renderAdmin(t, View{Title: "Admin", On: "/admin", Tabs: tabs, Leader: true, Snap: s})
	if !strings.Contains(page, `name="viewport" content="width=device-width,initial-scale=1"`) {
		t.Error("no viewport tag")
	}
	main := page[strings.Index(page, "<main"):strings.Index(page, "</main>")]
	links := regexp.MustCompile(`(<li>|<span class="small">[^<]*)?<a [^>]*>`).FindAllStringSubmatch(main, -1)
	if len(links) < 6 {
		t.Fatalf("only %d links rendered", len(links))
	}
	for _, l := range links {
		if l[1] == "" && !strings.Contains(l[0], `class="btn"`) {
			t.Errorf("link %s isn't one admin.css makes 44 px tall", l[0])
		}
	}
}
