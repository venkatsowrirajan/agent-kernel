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
	r.srv.cfg.SetMode = func(mode, words, back string) (*captain.Brief, error) {
		_, b, err := c.SetModeBrief(mode, words, captain.AwayOptions{ExpectedReturn: back, Session: "dash"})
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
	return r.page("/captain")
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
	page := r.captainPage()
	for _, want := range []string{
		`<h2 id="aw-h">Away since ` + clock(now, now) + ` · back by ` + clock(now, now+3600) + `</h2>`,
		`<blockquote class="mandate" data-who="your words">` + html.EscapeString(words) + `</blockquote>`,
		`>Held for you</h2>`, `Handled under your words · 0`,
		`data-set="away" aria-pressed="true"`, `<span class="mode" data-mode="away" data-on="on">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, ">Needs you</h2>") {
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
			"Not set: instructions are for away mode only"},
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
		"The captain did, under your words · 1", `data-who="the captain">retried l1a2b3c &lt;script&gt;`,
		"<q>Retry a lane once</q>", "You, from the dashboard · 1", "<b>Fix the upload test</b>",
		"paused the lane", "Still waiting for you · ", "data-gotit",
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
	if strings.Contains(page, `id="awaybox"`) || !strings.Contains(page, ">Needs you</h2>") ||
		!strings.Contains(page, `data-set="present" aria-pressed="true"`) {
		t.Errorf("page after coming back:\n%s", page)
	}
}
