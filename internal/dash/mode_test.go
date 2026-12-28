package dash

import (
	"database/sql"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// modeRig serves a real ak.db whose mode control goes through
// captain.Service.SetModeBrief with the session dash, as ak dash wires it.
type modeRig struct {
	*rig
	f     *fixture
	clock int64
}

func newModeRig(t *testing.T) *modeRig {
	t.Helper()
	f := newFixture(t)
	r := &modeRig{rig: newRig(t), f: f, clock: now}
	c := &captain.Service{S: f.s, Home: t.TempDir(), Clock: func() int64 { return r.clock }}
	r.srv.cfg.DB = f.path
	r.srv.cfg.SetMode = func(mode, words, back, ws string) (*captain.Brief, error) {
		_, b, err := c.SetModeBrief(mode, words, captain.AwayOptions{ExpectedReturn: back, Session: "dash", Workspace: ws})
		return b, err
	}
	r.srv.cfg.Send = func(now int64, kind, laneID, nonce string, c supervisor.Command) (int64, bool, error) {
		return supervisor.SendDash(f.s, now, kind, laneID, nonce, c)
	}
	t.Cleanup(r.srv.close)
	return r
}

func (r *modeRig) set(form ...string) *httptest.ResponseRecorder {
	r.t.Helper()
	v := url.Values{}
	for i := 0; i+1 < len(form); i += 2 {
		v.Set(form[i], form[i+1])
	}
	return r.do(req{method: "POST", path: "/mode", form: v})
}

// captainPage refreshes the snapshot, as Run would, and renders the tab.
func (r *modeRig) captainPage() string {
	r.t.Helper()
	r.rig.clock = time.Unix(r.clock, 0)
	r.srv.refresh(r.t.Context(), true)
	if err := r.srv.live.err; err != nil {
		r.t.Fatal(err)
	}
	return r.page("/")
}

func (r *modeRig) presence() store.Presence {
	r.t.Helper()
	p, err := store.GetPresence(r.f.s.DB, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

// Setting away from the page keeps the words exactly as typed, records the
// session dash, and the tab then shows them in the away box with Needs you
// read as held. Setting away again with new words keeps the start time.
func TestModeAwayVerbatim(t *testing.T) {
	r := newModeRig(t)
	words := "  Retry a lane once if it failed on a flaky test.\r\nHold everything else for me.\n"
	back := time.Unix(now+3600, 0).Format(time.RFC3339)
	if w := r.set("mode", "away", "words", words, "back", back); w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Fatalf("away: %d %q", w.Code, w.Body.String())
	}
	p := r.presence()
	if p.Mode != store.Away || p.Instructions != words || p.Session != "dash" || p.ExpectedReturn != back {
		t.Fatalf("presence: %+v", p)
	}
	// A question waiting on you reads as held for you.
	r.f.lane(r.f.s.DB, "l1", string(lane.Parked), func(l *store.Lane) { l.ParkedReason = lane.ReasonDecision })
	if err := store.InsertDecision(r.f.s.DB, &store.Decision{LaneID: "l1", Question: "Which API?", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	page := r.captainPage()
	for _, want := range []string{
		`<h2 id="aw-h">Away since ` + clock(now, now) + ` · back by ` + clock(now, now+3600) + `</h2>`,
		`<blockquote class="mandate" data-who="your words">` + html.EscapeString(words) + `</blockquote>`,
		`>Held for you <span class="count">`, `Handled under your words · 0`,
		`data-set="away" aria-pressed="true"`, `<span class="mode" data-mode="away" data-on="on">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, ">Needs you <span") {
		t.Error("Needs you while away")
	}

	since := p.Since
	r.clock = now + 600
	if w := r.set("mode", "away", "words", "Hold everything."); w.Code != http.StatusOK {
		t.Fatalf("change words: %d %q", w.Code, w.Body.String())
	}
	if p := r.presence(); p.Since != since || p.Instructions != "Hold everything." || p.ExpectedReturn != back {
		t.Fatalf("change words: %+v, want since %d", p, since)
	}
}

// Every refusal leaves the mode as it was: a bad time with SetMode's own
// message, words holding a secret, words outside away, an unknown mode, and
// a server that can't set the mode.
func TestModeRefusals(t *testing.T) {
	r := newModeRig(t)
	for _, c := range []struct {
		name string
		form []string
		code int
		want string
	}{
		{"bad time", []string{"mode", "away", "words", "Hold.", "back", "18:00"}, http.StatusConflict,
			"Not set: expected_return must be RFC 3339"},
		{"secret", []string{"mode", "away", "words", "Use ghp_" + strings.Repeat("a", 36)}, http.StatusConflict,
			"Not set: the words look like they hold a secret"},
		{"words outside away", []string{"mode", "quiet", "words", "Hold."}, http.StatusConflict,
			"Not set: instructions and presets are for away mode only"},
		{"unknown mode", []string{"mode", "gone"}, http.StatusBadRequest, "Not set: the mode is present, away or quiet."},
		{"no mode", nil, http.StatusBadRequest, "Not set: the mode is"},
	} {
		w := r.set(c.form...)
		if w.Code != c.code || !strings.HasPrefix(w.Body.String(), c.want) {
			t.Errorf("%s: %d %q, want %d %q", c.name, w.Code, w.Body.String(), c.code, c.want)
		}
		if p := r.presence(); p.Mode != store.Present || p.Since != 0 {
			t.Errorf("%s changed the mode: %+v", c.name, p)
		}
	}
	if w := r.do(req{method: "POST", path: "/mode", form: url.Values{"mode": {"away"}}, secret: "-"}); w.Code != http.StatusForbidden {
		t.Errorf("no secret: %d", w.Code)
	}
	if w := r.do(req{method: "POST", path: "/mode", form: url.Values{"mode": {"away"}}, origin: "http://evil.example"}); w.Code != http.StatusForbidden {
		t.Errorf("foreign origin: %d", w.Code)
	}
	r.srv.cfg.SetMode = nil
	if w := r.set("mode", "away"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("no SetMode: %d", w.Code)
	}
	if p := r.presence(); p.Mode != store.Present {
		t.Errorf("mode changed: %+v", p)
	}
	if page := r.captainPage(); strings.Contains(page, `data-on="on"`) || strings.Contains(page, `id="awayform"`) {
		t.Error("a page that can't set the mode offers to")
	}
}

// awayWithActions sets away from the page, then records a hostile action
// the captain took under the words and a pause sent from the page.
func (r *modeRig) awayWithActions() {
	r.t.Helper()
	if w := r.set("mode", "away", "words", "Retry a lane once if it failed on a flaky test."); w.Code != http.StatusOK {
		r.t.Fatalf("away: %d %q", w.Code, w.Body.String())
	}
	r.f.lane(r.f.s.DB, "l1a2b3c", string(lane.Running), func(l *store.Lane) { l.Title = "Fix the upload test" })
	r.clock = now + 60
	if err := r.f.s.Tx(func(tx *sql.Tx) error {
		return store.RecordAwayAction(tx, r.clock, store.AwayAction{Action: "retried l1a2b3c " + hostile,
			Mandate: "Retry a lane once", LaneID: "l1a2b3c"})
	}); err != nil {
		r.t.Fatal(err)
	}
	if _, _, err := supervisor.SendDash(r.f.s, r.clock, supervisor.CmdPause, "l1a2b3c", "0123456789abcdef",
		supervisor.Command{AtMove: 1}); err != nil {
		r.t.Fatal(err)
	}
}

// While away, the tray lists what the captain did with the mandate line it
// quoted, and the captain's own words render escaped inside a quote.
func TestModeHandledQuoted(t *testing.T) {
	r := newModeRig(t)
	r.awayWithActions()
	page := r.captainPage()
	if !strings.Contains(page, "Handled under your words · 1") ||
		!strings.Contains(page, `<blockquote class="untrusted" data-who="the captain">retried l1a2b3c &lt;script&gt;`) ||
		!strings.Contains(page, "<q>Retry a lane once</q> · recorded") {
		t.Errorf("tray:\n%s", page)
	}
	if strings.Contains(page, "<script>alert") {
		t.Error("hostile text unescaped")
	}
}

// "I'm back" answers with the brief from its fields: the captain's action
// with its quoted mandate line, the page's own pause, and the mode is
// present. A brief that fails leaves the mode away.
func TestModeBackBrief(t *testing.T) {
	r := newModeRig(t)
	r.awayWithActions()
	r.f.exec(`ALTER TABLE seen RENAME TO seen_gone`)
	r.clock = now + 3600
	if w := r.set("mode", "present"); w.Code != http.StatusConflict || !strings.HasPrefix(w.Body.String(), "Not set: ") {
		t.Fatalf("failed brief: %d %q", w.Code, w.Body.String())
	}
	if p := r.presence(); p.Mode != store.Away {
		t.Fatalf("a failed brief left away: %+v", p)
	}
	r.f.exec(`ALTER TABLE seen_gone RENAME TO seen`)

	w := r.set("mode", "present")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("back: %d %q", w.Code, w.Body.String())
	}
	b := w.Body.String()
	for _, want := range []string{
		`<section class="brief" id="brief"`, "Welcome back · away 1h",
		`<p class="bksum">1 done under your words, 1 running, 1 from the dashboard</p>`,
		"What waits on you · 0", `<summary><span>What the captain did under your words</span><span class="n">1</span>`,
		`data-who="the captain">retried l1a2b3c &lt;script&gt;`, "<q>Retry a lane once</q>",
		`<summary><span>You, from the dashboard</span><span class="n">1</span>`, "<b>Fix the upload test</b>",
		"paused the lane", `<summary><span>Your words</span><span class="n">1</span>`,
		`data-who="your words">Retry a lane once if it failed on a flaky test.</blockquote>`, "data-gotit",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("brief lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(b, "<script>alert") {
		t.Error("hostile text unescaped")
	}
	if p := r.presence(); p.Mode != store.Present {
		t.Fatalf("not back: %+v", p)
	}
	page := r.captainPage()
	if strings.Contains(page, `id="awaybox"`) || strings.Contains(page, "Held for you") ||
		!strings.Contains(page, `data-set="present" aria-pressed="true"`) {
		t.Errorf("page after coming back:\n%s", page)
	}
}

// fullBrief is a brief with one item, or more, in every section, each
// marked so a test can find it. The question and the PR reply wait on the
// user, so the brief also lists them under Questions and Replies, as
// captain does while away.
func fullBrief() *captain.Brief {
	item := func(mark string) captain.BriefItem {
		return captain.BriefItem{Lane: "l" + mark, Title: "Lane " + mark, Repo: "/src/repo", State: "done",
			Text: "text " + mark + " <script>alert(1)</script>", At: now + 600}
	}
	question := item("question")
	question.Kind, question.Options = supervisor.AttnQuestion, []string{"keep the cap [rec]", "drop the cap"}
	question.Recommendation, question.Draft, question.Refusal = "keep it, says the worker", "draft keep", "refusal rule 3"
	question.KernelNote, question.Next = "kernel note paused", "next answer it"
	question.UnreviewedMemory = []supervisor.MemoryNote{{ID: 9, Text: "memory note nine"}}
	reply := item("reply")
	landed := item("landed")
	landed.Text = "landed " + strings.Repeat("A long report from the worker. ", 20) + "\n\nThe tail of the landed text."
	landed.WorkerWords, landed.PRURL = true, "https://example.invalid/pr/1"
	return &captain.Brief{Now: now + 3600, Mode: store.Present,
		Mandates: []store.AwayMandate{{At: now, Words: "First words, replaced."},
			{At: now + 60, Words: "Retry a flaky lane once.", ExpectedReturn: "18:00", Workspaces: []string{"default", "oss"},
				Preset: store.PresetDecide}},
		AwayActions: []store.AwayAction{{At: now + 120, Action: "retried lflaky", Mandate: "Retry a flaky lane once.",
			Status: "done", LaneID: "lflaky", WorkspaceName: "oss", Result: "outcome retried"},
			{At: now + 180, Action: "answered lcall: keep", Mandate: "Retry a flaky lane once.", Status: "done",
				Question: "call question", Reason: "call reason"}},
		Waiting:      []captain.BriefItem{question, reply},
		Questions:    []captain.BriefItem{question},
		Replies:      []captain.BriefItem{reply},
		Landed:       []captain.BriefItem{landed},
		Stopped:      []captain.BriefItem{item("stopped")},
		Open:         []captain.BriefItem{item("open")},
		Running:      []captain.BriefItem{item("running")},
		Answered:     []captain.BriefItem{item("answered")},
		Judged:       []captain.BriefItem{item("judged")},
		SideFindings: []captain.BriefItem{item("side")},
		Dashboard:    []captain.BriefItem{item("page")},
		Todos:        []store.Todo{{ID: 4, Text: "todo four", Repo: "repo", Ready: true}},
	}
}

// Every section of a brief renders, folded with its count apart from what
// waits on the user, and every item's text is in it. What waits isn't
// shown twice.
func TestModeBackEverySection(t *testing.T) {
	r := newModeRig(t)
	r.srv.cfg.SetMode = func(mode, words, back, ws string) (*captain.Brief, error) { return fullBrief(), nil }
	w := r.set("mode", "present")
	b := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("back: %d %q", w.Code, b)
	}
	for _, want := range []string{
		`<p class="bksum">2 waiting on you, 1 done under your words, 1 judgement call, 1 landed, 1 stopped, 1 other open item, ` +
			`1 running, 1 answered, 1 judge decision, 1 from the dashboard, 1 side finding, 1 open todo</p>`,
		`<div class="bksec" id="bk-waiting"><h3>What waits on you · 2</h3>`,
		"text question &lt;script&gt;", "keep the cap <span class=\"rec\">[rec]</span>", "drop the cap",
		"keep it, says the worker", "draft keep", "refusal rule 3", "kernel note paused", "next answer it",
		"memory note nine", "text reply",
		`<details class="bksec" id="bk-did"><summary><span>What the captain did under your words</span><span class="n">1</span>`,
		`<details class="bksec" id="bk-calls"><summary><span>Judgement calls you delegated</span><span class="n">1</span>`,
		`data-who="the question it decided">call question</blockquote>`, `data-who="the captain">answered lcall: keep</blockquote>`,
		`data-who="the captain's reason">call reason</blockquote>`,
		`data-who="the decide preset you chose">` + html.EscapeString(store.Presets[store.PresetDecide]) + "</blockquote>",
		"retried lflaky", "<q>Retry a flaky lane once.</q> · done · oss · <span class=\"id\">lflaky</span>", "outcome retried",
		`id="bk-landed"`, "The tail of the landed text.", `data-who="may quote a worker"`, `href="https://example.invalid/pr/1"`,
		`id="bk-stopped"`, "text stopped", `id="bk-open"`, "text open", `id="bk-running"`, "text running",
		`id="bk-answered"`, "text answered", `id="bk-judged"`, "text judged", `id="bk-page"`, "text page",
		`id="bk-side"`, "text side", `id="bk-todos"`, "todo four",
		`<details class="bksec" id="bk-words"><summary><span>Your words</span><span class="n">2</span>`,
		">First words, replaced.</blockquote>", ">Retry a flaky lane once.</blockquote>", "back by 18:00 · default · oss",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("brief lacks %q", want)
		}
	}
	for _, gone := range []string{`id="bk-questions"`, `id="bk-replies"`, "<script>alert"} {
		if strings.Contains(b, gone) {
			t.Errorf("brief has %q:\n%s", gone, b)
		}
	}
	if n := strings.Count(b, "text question"); n != 1 {
		t.Errorf("the waiting question shows %d times", n)
	}
}

// Away from the page sets every workspace away, so the tray lists what the
// captain did in each, named by workspace.
func TestModeHandledEveryWorkspace(t *testing.T) {
	r := newModeRig(t)
	oss := &store.Workspace{Name: "oss", CreatedAt: now}
	if err := store.AddWorkspace(r.f.s.DB, t.TempDir(), oss); err != nil {
		t.Fatal(err)
	}
	r.awayWithActions()
	if p, err := store.GetPresence(r.f.s.DB, oss.ID); err != nil || p.Mode != store.Away {
		t.Fatalf("oss: %+v %v", p, err)
	}
	if err := r.f.s.Tx(func(tx *sql.Tx) error {
		return store.RecordAwayAction(tx, r.clock, store.AwayAction{Workspace: oss.ID, Action: "answered the oss question",
			Mandate: "Retry a lane once"})
	}); err != nil {
		t.Fatal(err)
	}
	page := r.captainPage()
	for _, want := range []string{"Handled under your words · 2",
		"<q>Retry a lane once</q> · recorded · default · <span class=\"id\">l1a2b3c</span>",
		`data-who="the captain">answered the oss question</blockquote>`, "<q>Retry a lane once</q> · recorded · oss</small>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("tray lacks %q:\n%s", want, page)
		}
	}
}

// Away with a preset set from ak mode, the away box shows the preset's
// words as the kernel keeps them, not "you left no words", and the tray
// shows a judgement call's question and reason. Changing the words from the
// page keeps the preset.
func TestModeAwayPreset(t *testing.T) {
	r := newModeRig(t)
	c := &captain.Service{S: r.f.s, Home: t.TempDir(), Clock: func() int64 { return r.clock }}
	if _, err := c.SetMode("away", "", captain.AwayOptions{Session: "cli", Preset: store.PresetDecide}); err != nil {
		t.Fatal(err)
	}
	r.f.lane(r.f.s.DB, "l1a2b3c", string(lane.Running), nil)
	if err := r.f.s.Tx(func(tx *sql.Tx) error {
		return store.RecordAwayAction(tx, r.clock, store.AwayAction{Action: "answered l1a2b3c: keep",
			Mandate: "worker questions", LaneID: "l1a2b3c", Question: "Keep the cap?", Reason: "the tests need it"})
	}); err != nil {
		t.Fatal(err)
	}
	page := r.captainPage()
	for _, want := range []string{
		`data-who="the decide preset you chose">` + html.EscapeString(store.Presets[store.PresetDecide]) + "</blockquote>",
		`data-who="the question it decided">Keep the cap?</blockquote>`, `data-who="the captain's reason">the tests need it</blockquote>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "You left no words") {
		t.Error("a preset reads as no words")
	}
	if w := r.set("mode", "away", "words", "Hold the rest."); w.Code != http.StatusOK {
		t.Fatalf("change words: %d %q", w.Code, w.Body.String())
	}
	if p := r.presence(); p.Preset != store.PresetDecide || p.Instructions != "Hold the rest." {
		t.Errorf("presence: %+v", p)
	}
}
