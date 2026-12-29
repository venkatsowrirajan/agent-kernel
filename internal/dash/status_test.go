package dash

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// adminSnap collects the fixture's database as the dashboard would.
func (f *fixture) collected() *Snapshot {
	f.t.Helper()
	snap, err := collect(f.s.DB, now, stale)
	if err != nil {
		f.t.Fatal(err)
	}
	return snap
}

// workers adds live runs to the demo fixture for the status panel: a busy
// review lane serving another, a worker in a declared wait, an idle one and
// one launching.
func (f *fixture) workers() {
	f.t.Helper()
	db := f.s.DB
	busy := f.lane(db, "l8be401", string(lane.Running), func(l *store.Lane) {
		l.Title, l.Repo, l.Harness = "Show cost from Claude transcripts", "/src/agent-kernel", "claude"
	})
	f.run(busy, adapter.HookBusy, now-6)
	rev := f.lane(db, "l7f22e8", string(lane.Running), func(l *store.Lane) {
		l.Title, l.Repo, l.ReviewOf = "PR review of Name tmux sockets per home", "/src/agent-kernel", "l493cdf"
	})
	f.run(rev, adapter.HookActivity, now-11)
	waits := f.lane(db, "l61c3aa", string(lane.Running), func(l *store.Lane) {
		l.Title, l.Repo = "Backfill partition stats for March", "/src/mai-data-pipelines"
	})
	f.run(waits, adapter.HookIdle, now-120)
	f.exec(`UPDATE runs SET wait_until = ? WHERE lane_id = 'l61c3aa'`, now+1080)
	idle := f.lane(db, "l9e0b2d", string(lane.Running), func(l *store.Lane) {
		l.Title, l.Repo = "Trim the brief's memory section", "/src/agent-kernel"
	})
	f.run(idle, adapter.HookIdle, now-720)
	launching := f.lane(db, "l6ad0e1", string(lane.Running), func(l *store.Lane) {
		l.Title, l.Repo = "Page the lane timeline by 100 rows", "/src/agent-kernel"
	})
	f.run(launching, adapter.HookIdle, now-8)
	f.exec(`UPDATE runs SET last_hook_at = 0, phase = 'launching' WHERE lane_id = 'l6ad0e1'`)
}

// stuckReply leaves the demo's dead thread reply's effect at intent, so
// Decisions asks whether it reached GitHub.
func (f *fixture) stuckReply() {
	f.t.Helper()
	if _, err := store.EnsureEffect(f.s.DB, now-1500, "l2bfefd", "thread_reply", "dead:l2bfefd:kernel.thread_reply"); err != nil {
		f.t.Fatal(err)
	}
}

// The snapshot counts each live run once, and busy only for a run busy or
// showing activity. The demo's own runs count too.
func TestWorkersCounted(t *testing.T) {
	_, f := demoRig(t, true)
	base := f.collected().Workers
	f.workers()
	if got, want := f.collected().Workers, (Workers{Live: base.Live + 5, Busy: base.Busy + 2}); got != want {
		t.Errorf("workers = %+v, want %+v", got, want)
	}
}

// The demo's stuck reply is a Needs you card on Decisions, its question
// on the face and its answers in full, with its lane's Open PR button.
func TestStuckReplyOnDecisions(t *testing.T) {
	r, f := demoRig(t, true)
	f.stuckReply()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	body := r.page("/")
	i := strings.Index(body, "A reply to GitHub may not have posted. Did it?")
	if i < 0 || i > strings.Index(body, "Ready for you") {
		t.Fatal("no stuck reply under Needs you")
	}
	for _, want := range []string{
		`<span class="chip-s">Reply to GitHub</span>`,
		`<p class="lead">The factory tried to post a review reply on PR #418 and lost track of the result. Check the PR, then pick one. Nothing sends it again until you do.</p>`,
		`data-kind="redrive" disabled>It&#39;s not there: send it again</button>`,
		`data-kind="mark_sent" disabled>It&#39;s there: mark it as sent</button>`,
		`<blockquote class="untrusted" data-who="last error">boom</blockquote>`,
		`rel="noopener noreferrer">Open PR #418</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the stuck reply lacks %q", want)
		}
	}
}

// /admin, and any old link into it, lands on Decisions.
func TestAdminRedirects(t *testing.T) {
	r := pageRig(t, &Snapshot{Now: now})
	for path, to := range map[string]string{"/admin": "/", "/admin?x=1": "/?x=1"} {
		w := r.do(req{method: "GET", path: path})
		if w.Code != http.StatusFound || w.Header().Get("Location") != to {
			t.Errorf("GET %s = %d to %q, want 302 to %q", path, w.Code, w.Header().Get("Location"), to)
		}
	}
	for _, tab := range tabs {
		if tab.Page == "admin" {
			t.Error("the header still has an Admin tab")
		}
	}
}

// sameRuns ignores an activity's counters, and sameView the heartbeat's
// age. Both catch a change of activity, and sameView a change of the
// heartbeat's state, the workers' counts or the leader.
func TestSameRuns(t *testing.T) {
	base := func() *Snapshot {
		return &Snapshot{Now: now,
			Heartbeat: &supervisor.Heartbeat{LastTick: now - 2, Ticked: true, AgeSeconds: 2, Limit: 60},
			Leader:    &store.Leader{Epoch: 3, AcquiredAt: now - 60}, Workers: Workers{Live: 1},
			Lanes: []supervisor.LaneView{{Lane: store.Lane{ID: "l1"}, Activity: "idle 100s, nudged 1"}}}
	}
	later := base()
	later.Lanes[0].Activity, later.Heartbeat.AgeSeconds = "idle 101s, nudged 1", 3
	if !sameRuns(base(), later) || !sameView(base(), later) {
		t.Error("an idle worker's seconds counting up changes the view")
	}
	for name, change := range map[string]func(*Snapshot){
		"busy to stale": func(s *Snapshot) { s.Lanes[0].Activity = "busy-stale: no activity for 9m" },
		"lane":          func(s *Snapshot) { s.Lanes[0].ID = "l2" },
		"lanes":         func(s *Snapshot) { s.Lanes = nil },
		"tick":          func(s *Snapshot) { s.Heartbeat.LastTick++ },
		"late":          func(s *Snapshot) { s.Heartbeat.AgeSeconds = 31 },
		"stuck":         func(s *Snapshot) { s.Heartbeat.Stuck = true },
		"no heartbeat":  func(s *Snapshot) { s.Heartbeat = nil },
		"busy":          func(s *Snapshot) { s.Workers.Busy = 1 },
		"new leader":    func(s *Snapshot) { s.Leader = &store.Leader{Epoch: 4, AcquiredAt: now} },
	} {
		b := base()
		change(b)
		if sameView(base(), b) {
			t.Errorf("%s changed and the view missed it", name)
		}
	}
}

// An idle run collected a second apart renders the same view.
func TestIdleWorkerKeepsTheView(t *testing.T) {
	f := newFixture(t)
	f.run(f.lane(f.s.DB, "lidle", string(lane.Running), nil), adapter.HookIdle, now-100)
	a, err := collect(f.s.DB, now, stale)
	if err != nil {
		t.Fatal(err)
	}
	b, err := collect(f.s.DB, now+1, stale)
	if err != nil {
		t.Fatal(err)
	}
	if a.Lanes[0].Activity == b.Lanes[0].Activity {
		t.Fatalf("the activity %q didn't count up, so this tests nothing", a.Lanes[0].Activity)
	}
	if !sameView(a, b) {
		t.Error("an idle worker's age moving a second changes the view")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
