package dash

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

// asker adds a lane parked on a worker question, one decision card each.
func asker(t *testing.T, w *store.Store, id string) {
	t.Helper()
	l := &store.Lane{ID: id, Pack: "dev", Title: id, Task: "t", Repo: "/r", BaseBranch: "main", Branch: "ak/" + id,
		WorktreeState: "none", State: string(lane.Parked), ParkedReason: lane.ReasonDecision, CreatedAt: 1, UpdatedAt: 1}
	if err := store.InsertLane(w.DB, l); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertDecision(w.DB, &store.Decision{LaneID: id, Question: "which?", Options: []string{"a", "b"},
		CreatedAt: 2}); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) page(path string) string {
	r.t.Helper()
	w := r.do(req{method: "GET", path: path})
	if w.Code != http.StatusOK {
		r.t.Fatalf("GET %s: %d\n%s", path, w.Code, w.Body.String())
	}
	return w.Body.String()
}

// The read path: a missing ak.db says so and is retried, a snapshot is
// taken only when data_version moves, and the page renders from it.
func TestReadPathFollowsDataVersion(t *testing.T) {
	h := testenv.NewHome(t)
	r := newRig(t)
	r.srv.cfg.DB = h.DBPath()
	h.CheckDB(t, r.srv.cfg.DB)
	ctx := t.Context()
	defer r.srv.close()

	r.srv.refresh(ctx, true)
	if body := r.page("/"); !strings.Contains(body, "there is no ak.db yet") {
		t.Fatalf("page with no ak.db:\n%s", body)
	}
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w, err := store.Open(h.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	asker(t, w, "one")

	r.srv.refresh(ctx, false) // not the reopen tick: still no handle
	if r.srv.snapshot() != nil {
		t.Fatal("opened ak.db on the data tick")
	}
	r.srv.refresh(ctx, true)
	first := r.srv.snapshot()
	if first == nil || len(first.Decisions) != 1 {
		t.Fatalf("snapshot = %+v, err %v", first, r.srv.live.err)
	}
	body := r.page("/")
	if !strings.Contains(body, `<span class="count">1<span class="sr"> blocking a lane`) || strings.Contains(body, "no ak.db") {
		t.Fatalf("page after ak.db appeared:\n%s", body)
	}

	gen := r.srv.live.gen
	r.srv.refresh(ctx, false)
	if r.srv.snapshot() != first || r.srv.live.gen != gen {
		t.Fatal("took a new snapshot although data_version didn't move")
	}
	asker(t, w, "two")
	r.srv.refresh(ctx, false)
	if s := r.srv.snapshot(); s == first || len(s.Decisions) != 2 || r.srv.live.gen == gen {
		t.Fatalf("a commit didn't bring a new snapshot: %+v", s)
	}
	if body := r.page("/"); !strings.Contains(body, `<span class="count">2<span class="sr"> blocking a lane`) {
		t.Fatalf("page after a commit:\n%s", body)
	}
}

// A read that fails drops the handles and shows why, and the last snapshot
// stays on the page. The next reopen tick recovers.
func TestReadFailureKeepsLastSnapshot(t *testing.T) {
	h := testenv.NewHome(t)
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w, err := store.Open(h.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	asker(t, w, "one")
	r := newRig(t)
	r.srv.cfg.DB = h.DBPath()
	defer r.srv.close()
	r.srv.refresh(t.Context(), true)

	r.srv.readFailed(t.Context(), errors.New("disk on fire"))
	if r.srv.live.ro != nil {
		t.Fatal("kept the handle after a failed read")
	}
	if body := r.page("/"); !strings.Contains(body, "disk on fire") || !strings.Contains(body, `<span class="count">1<span class="sr"> blocking a lane`) {
		t.Fatalf("page after a failed read:\n%s", body)
	}
	gen := r.srv.live.gen
	r.srv.refresh(t.Context(), true)
	if body := r.page("/"); strings.Contains(body, "disk on fire") {
		t.Fatalf("the reopen tick didn't recover:\n%s", body)
	}
	// The reopened connection reports the same data_version, and the page
	// still has to drop its error notice.
	if r.srv.live.gen == gen {
		t.Fatal("recovering didn't move the generation, so open pages keep the error")
	}

	// A read that fails because Run is stopping is no error to show.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	gen = r.srv.live.gen
	r.srv.readFailed(ctx, context.Canceled)
	if r.srv.live.err != nil || r.srv.live.ro == nil || r.srv.live.gen != gen {
		t.Fatalf("a read cut short by shutdown counted as a failure: %v", r.srv.live.err)
	}
}

func TestTabs(t *testing.T) {
	r := newRig(t)
	header := regexp.MustCompile(`(?s)<nav class="tabs".*?</nav>`)
	switcher := regexp.MustCompile(`(?s)<nav class="sub" aria-label="Activity views">.*?</nav>`)
	for _, tab := range pages {
		body := r.page(tab.Path)
		nav := header.FindString(body)
		// Summary and Lanes are the Activity tab's views, behind its switch.
		own, view := tab, switcher.FindString(body)
		if tab.Page == "lanes" || tab.Page == "metrics" {
			own = Tab{"Activity", "/metrics", "metrics"}
			if !strings.Contains(view, `<a href="`+tab.Path+`" aria-current="page">`+tab.Name+`</a>`) ||
				strings.Count(view, `aria-current`) != 1 {
				t.Errorf("%s's switch doesn't mark it alone: %s", tab.Path, view)
			}
		} else if view != "" {
			t.Errorf("%s has the Activity switch", tab.Path)
		}
		if !strings.Contains(nav, `<a href="`+own.Path+`" aria-current="page">`+own.Name) {
			t.Errorf("%s doesn't mark its own tab:\n%s", tab.Path, nav)
		}
		if strings.Count(nav, `aria-current="page"`) != 1 {
			t.Errorf("%s marks more than one tab", tab.Path)
		}
		for _, want := range []string{`name="viewport"`, `href="/static/dash.css"`, "Workers run unsandboxed",
			`id="main" data-live`, "No supervisor runs"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q", tab.Path, want)
			}
		}
	}
	if body := r.page("/"); strings.Contains(body, "Map") {
		t.Error("the header has a Map tab, which dashboard.md doesn't list")
	}
	for _, p := range []string{"/map", "/lanes/", "/nope"} {
		if w := r.do(req{method: "GET", path: p}); w.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d", p, w.Code)
		}
	}
	if ct := r.do(req{method: "GET", path: "/static/dash.css", cookie: "-"}).Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Errorf("dash.css Content-Type = %q", ct)
	}
}

// /stream sends the generation when it opens and again each time it moves,
// and needs the cookie like any page.
func TestStream(t *testing.T) {
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var up atomic.Bool
	srv, err := New(Config{Leader: up.Load}, ln.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewUnstartedServer(srv)
	hs.Listener.Close()
	hs.Listener = ln
	hs.Start()
	t.Cleanup(hs.Close) // after the stream's body closes

	get := func(cookie bool) *http.Response {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		t.Cleanup(cancel)
		hr, _ := http.NewRequestWithContext(ctx, "GET", "http://"+ln.Addr().String()+"/stream", nil)
		if cookie {
			hr.AddCookie(&http.Cookie{Name: srv.CookieName(), Value: srv.cookie})
		}
		resp, err := http.DefaultClient.Do(hr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	if resp := get(false); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("/stream without the cookie: %d", resp.StatusCode)
	}
	resp := get(true)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("/stream: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	lines := bufio.NewScanner(resp.Body)
	next := func() string {
		for lines.Scan() {
			if l := lines.Text(); strings.HasPrefix(l, "data: ") {
				return l
			}
		}
		t.Fatalf("stream ended: %v", lines.Err())
		return ""
	}
	if got := next(); got != "data: 0" {
		t.Fatalf("first event %q", got)
	}
	up.Store(true)
	srv.Poll()
	if got := next(); got != "data: 1" {
		t.Fatalf("event after the leader came up: %q", got)
	}
}

// openHome makes an isolated kernel home with an ak.db and its writer.
func openHome(t *testing.T) (*testenv.Home, *store.Store) {
	t.Helper()
	h := testenv.NewHome(t)
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w, err := store.Open(h.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	return h, w
}

// A busy worker that goes silent commits nothing, so data_version stays
// put. The slow tick still re-collects, and the silent card shows once the
// clock passes busy-stale. A tick that changes nothing a page shows doesn't
// move the generation.
func TestSlowTickFollowsTheClock(t *testing.T) {
	h, w := openHome(t)
	r := newRig(t)
	r.srv.cfg.DB = h.DBPath()
	defer r.srv.close()
	at := r.clock.Unix()
	l := &store.Lane{ID: "quiet", Pack: "dev", Title: "quiet", Task: "t", Repo: "/r", BaseBranch: "main",
		Branch: "ak/quiet", WorktreeState: "none", State: string(lane.Running), CreatedAt: at, UpdatedAt: at}
	if err := store.InsertLane(w.DB, l); err != nil {
		t.Fatal(err)
	}
	run := &store.Run{LaneID: l.ID, Incarnation: 1, Token: "tok", Adapter: "stub", Phase: store.PhaseLive, StartedAt: at}
	if err := store.InsertRun(w.DB, run); err != nil {
		t.Fatal(err)
	}
	if _, err := w.DB.Exec(`UPDATE runs SET busy = ?, last_hook_at = ?, last_activity_at = ? WHERE id = ?`,
		adapter.HookBusy, at, at, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.DB.Exec(`UPDATE lanes SET current_run_id = ? WHERE id = ?`, run.ID, l.ID); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	r.srv.refresh(ctx, true)
	if body := r.page("/"); !strings.Contains(body, "All clear!") {
		t.Fatalf("page with a busy worker:\n%s", body)
	}
	r.clock = r.clock.Add(2 * time.Hour)
	gen := r.srv.live.gen
	r.srv.refresh(ctx, false)
	if r.srv.live.gen != gen {
		t.Fatal("the data tick re-collected although nothing committed")
	}
	r.srv.refresh(ctx, true)
	if body := r.page("/"); !strings.Contains(body, `<span class="count">1<span class="sr"> blocking a lane`) || r.srv.live.gen == gen {
		t.Fatalf("the slow tick didn't see the worker go silent:\n%s", body)
	}
	gen = r.srv.live.gen
	r.clock = r.clock.Add(time.Second)
	r.srv.refresh(ctx, true)
	if r.srv.live.gen != gen {
		t.Fatal("a slow tick that changed nothing on the page moved the generation")
	}
}

// Only a change moves the generation: a new error, or the leader coming
// up or going down. The same error again, or the same leader, doesn't.
func TestGenerationMovesOnlyOnChange(t *testing.T) {
	r := newRig(t)
	gen := r.srv.live.gen
	r.srv.Poll()
	if r.srv.live.gen != gen {
		t.Fatal("Poll moved the generation with the same leader")
	}
	r.leader.Store(true)
	r.srv.Poll()
	if r.srv.live.gen != gen+1 {
		t.Fatalf("leader came up: gen %d, want %d", r.srv.live.gen, gen+1)
	}
	r.srv.setErr(errors.New("one"))
	if r.srv.live.gen != gen+2 {
		t.Fatalf("a new error: gen %d, want %d", r.srv.live.gen, gen+2)
	}
	r.srv.setErr(errors.New("one"))
	if r.srv.live.gen != gen+2 {
		t.Fatal("the same error moved the generation")
	}
	r.srv.setErr(errors.New("two"))
	if r.srv.live.gen != gen+3 {
		t.Fatal("another error didn't move the generation")
	}
}

// Run's leader tick opens an ak.db that appeared after it started, and
// Run closes its handles when it stops.
func TestRunOpensLateDatabase(t *testing.T) {
	h := testenv.NewHome(t)
	r := newRig(t)
	r.srv.cfg.DB, r.srv.cfg.DataEvery, r.srv.cfg.LeaderEvery = h.DBPath(), 5*time.Millisecond, 20*time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.srv.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitPage := func(want string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if strings.Contains(r.page("/"), want) {
				return
			}
		}
		t.Fatalf("the page never said %q:\n%s", want, r.page("/"))
	}
	waitPage("there is no ak.db yet")
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w, err := store.Open(h.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	asker(t, w, "one")
	waitPage(`<span class="count">1<span class="sr"> blocking a lane`)
	cancel()
	<-done
	if r.srv.live.ro != nil || r.srv.live.ver != nil {
		t.Fatal("Run left its handles open")
	}
}

// A newer ak that upgrades ak.db under a running dashboard is caught by the
// next read, and the page says to use the newer ak.
func TestSchemaGenChangeReachesPage(t *testing.T) {
	h, w := openHome(t)
	asker(t, w, "one")
	r := newRig(t)
	r.srv.cfg.DB = h.DBPath()
	defer r.srv.close()
	r.srv.refresh(t.Context(), true)
	if body := r.page("/"); !strings.Contains(body, `<span class="count">1<span class="sr"> blocking a lane`) {
		t.Fatalf("page before the upgrade:\n%s", body)
	}
	if _, err := w.DB.Exec(`UPDATE meta SET value = ? WHERE key = ?`, store.SchemaGen+1, store.SchemaGenMeta); err != nil {
		t.Fatal(err)
	}
	const want = "ak.db is from a newer ak"
	r.srv.refresh(t.Context(), false)
	if body := r.page("/"); !strings.Contains(body, want) {
		t.Fatalf("page after the upgrade:\n%s", body)
	}
	r.srv.refresh(t.Context(), true) // reopens, and OpenReadOnly refuses
	if body := r.page("/"); !strings.Contains(body, want) || r.srv.live.ro != nil {
		t.Fatalf("page after the reopen:\n%s", body)
	}
}

// A stream handler returns once its client goes away.
func TestStreamEndsOnDisconnect(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	hr := httptest.NewRequest("GET", "/stream", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() { r.srv.stream(httptest.NewRecorder(), hr); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream handler outlived its client")
	}
}

// sameView tells apart any two snapshots whose pages differ: in the
// workers' counts, an item's key or kind at the same count, or a decision.
func TestSameView(t *testing.T) {
	base := func() *Snapshot {
		return &Snapshot{Now: 1, Workers: Workers{Live: 3, Busy: 2},
			Items:     []supervisor.AttentionItem{{Key: "a", Kind: supervisor.AttnSilent}, {Key: "b", Kind: supervisor.AttnFailed}},
			Decisions: []Decision{{Key: "a", Kind: supervisor.AttnSilent}, {Key: "b", Kind: supervisor.AttnFailed}}}
	}
	later := base()
	later.Now = 99
	if !sameView(base(), later) {
		t.Fatal("snapshots that differ only in their time count as different")
	}
	for name, change := range map[string]func(*Snapshot){
		"busy":         func(s *Snapshot) { s.Workers.Busy++ },
		"item key":     func(s *Snapshot) { s.Items[1].Key = "c" },
		"item kind":    func(s *Snapshot) { s.Items[1].Kind = supervisor.AttnBlocked },
		"item count":   func(s *Snapshot) { s.Items = s.Items[:1] },
		"decision":     func(s *Snapshot) { s.Decisions[1] = Decision{Key: "c", Kind: supervisor.AttnFailed} },
		"decision cnt": func(s *Snapshot) { s.Decisions = s.Decisions[:1] },
		"message":      func(s *Snapshot) { s.Msg.Messages = []store.CaptainMessage{{ID: 1, Text: "hi"}} },
		"watching":     func(s *Snapshot) { s.Msg.Watches = []store.CaptainWatch{{Session: 1}} },
		"schedule":     func(s *Snapshot) { s.Schedules = []store.Schedule{{ID: 1, State: store.ScheduleActive}} },
	} {
		b := base()
		change(b)
		if sameView(base(), b) {
			t.Errorf("%s changed and sameView missed it", name)
		}
	}
}

// Run reads at once, before its first tick.
func TestRunReadsAtStart(t *testing.T) {
	h, w := openHome(t)
	asker(t, w, "one")
	r := newRig(t)
	r.leader.Store(true)
	r.srv.cfg.DB, r.srv.cfg.DataEvery, r.srv.cfg.LeaderEvery = h.DBPath(), time.Hour, time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.srv.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		body := r.page("/")
		if strings.Contains(body, `<span class="count">1<span class="sr"> blocking a lane`) && !strings.Contains(body, "No supervisor runs") {
			return
		}
	}
	t.Fatalf("Run didn't read before its first tick:\n%s", r.page("/"))
}

// A HEAD of /stream gets the headers and returns at once.
func TestStreamHead(t *testing.T) {
	r := newRig(t)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { r.srv.stream(rec, httptest.NewRequest("HEAD", "/stream", nil)); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("HEAD /stream kept the connection open")
	}
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD /stream: %d %q", rec.Code, rec.Body.String())
	}
}

// gen is the generation, read under the lock as a page would.
func (r *rig) gen() uint64 {
	r.srv.mu.Lock()
	defer r.srv.mu.Unlock()
	return r.srv.live.gen
}

// A dash write wakes Run, so the pages show it without waiting for the
// next data_version poll. Both tickers run hourly here, so only the wake
// can move the generation.
func TestDashWriteWakesRun(t *testing.T) {
	m := newMemRig(t)
	n := m.add(memory.Note{Scope: memory.User, Text: "a fact"})
	hash := hashOf(t, m.memPage(), n.ID)
	m.srv.cfg.DataEvery, m.srv.cfg.LeaderEvery = time.Hour, time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { m.srv.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	// Run's first read moves the generation once it has a snapshot.
	var gen uint64
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		m.srv.mu.Lock()
		snap := m.srv.live.snap
		m.srv.mu.Unlock()
		if snap != nil {
			gen = m.gen()
			break
		}
	}
	if code, body := m.act(VerbConfirm, n.ID, hash, ""); code != http.StatusOK {
		t.Fatalf("confirm: %d %s", code, body)
	}
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if m.gen() != gen {
			return
		}
	}
	t.Fatalf("the confirm didn't wake Run: the generation stayed %d", gen)
}

// A burst of dash writes leaves one wake waiting, and none of them blocks
// while Run is busy.
func TestDashWritesCoalesce(t *testing.T) {
	m := newMemRig(t)
	for i := range 5 {
		if err := m.srv.write(func(tx *sql.Tx) error {
			_, err := memory.Add(tx, m.now(), memory.Note{Scope: memory.User, Text: "note " + strconv.Itoa(i)})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(m.srv.wake); n != 1 {
		t.Fatalf("%d wakes wait after a burst, want 1", n)
	}
	// A refused write commits nothing and wakes nothing.
	<-m.srv.wake
	if err := m.srv.write(func(*sql.Tx) error { return errors.New("no") }); err == nil || len(m.srv.wake) != 0 {
		t.Fatalf("a refused write: %v, %d wakes", err, len(m.srv.wake))
	}
}
