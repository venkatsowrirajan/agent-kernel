package dash

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// ModeFunc sets the captain's presence mode as set_mode and ak mode do,
// through captain.Service.SetModeBrief with the session "dash". words is
// the away mandate, verbatim, and back the expected return in RFC 3339,
// both "" to keep what an away mode already has. workspace names the one
// workspace to set, "" for every active one. It returns the brief for
// the time away when it leaves away mode, nil otherwise. ak dash wires it
// to a Service with no Ensure, so setting a mode never starts a supervisor.
type ModeFunc func(mode, words, back, workspace string) (*captain.Brief, error)

// modeRead is the presence and, while away, what the captain recorded
// doing under the user's words.
type modeRead struct {
	P       store.Presence
	Handled []store.AwayAction
}

// readMode reads workspace ws's presence and what the captain did there
// while away. For supervisor.AnyWorkspace, the page with no workspace
// filter, it reads the default workspace's presence. The page then sets the mode as
// the unbound "dash" session, which sets every active workspace, as ak mode
// does, so the tray lists what the captain did in every workspace since,
// each named when they span more than one.
func readMode(q store.Q, ws, now int64) (modeRead, error) {
	p, err := store.GetPresence(q, max(ws, 0))
	if err != nil || p.Mode != store.Away {
		return modeRead{P: p}, err
	}
	h, err := store.AwayActions(q, ws, p.Since, now, p.AwayID)
	if err != nil {
		return modeRead{P: p}, err
	}
	if slices.ContainsFunc(h, func(a store.AwayAction) bool { return a.Workspace != h[0].Workspace }) {
		wss, err := store.ListWorkspaces(q)
		if err != nil {
			return modeRead{P: p}, err
		}
		names := map[int64]string{0: store.DefaultWorkspace}
		for _, w := range wss {
			names[w.ID] = w.Name
		}
		for i := range h {
			h[i].WorkspaceName = names[h[i].Workspace]
		}
	}
	return modeRead{P: p, Handled: h}, nil
}

// ModeView is the page header's mode control and, while away, its away box.
type ModeView struct {
	Mode    string // store.Present, store.Away or store.Quiet
	Since   int64  // when the mode was set; for away, when it started
	Words   string // the away mandate, verbatim
	Preset  string // the away preset's name, "" for none
	Back    string // the expected return on the server's clock, "" for none
	Handled []store.AwayAction
	On      bool // whether this page can set the mode
	// Workspace is the workspace filter on, the one workspace the control
	// sets, "" for every one.
	Workspace string
	now       int64
}

// Mode is the header's mode control, nil before the first read.
func (v View) Mode() *ModeView {
	if v.Snap == nil {
		return nil
	}
	p := v.Snap.Mode.P
	m := &ModeView{Mode: p.Mode, Since: p.Since, Words: p.Instructions, Preset: p.Preset, Handled: v.Snap.Mode.Handled,
		On: v.SetMode && v.Schema == "", Workspace: v.Workspace, now: v.Now}
	if t, err := time.Parse(time.RFC3339, p.ExpectedReturn); err == nil {
		m.Back = clock(v.Now, t.Unix())
	} else {
		m.Back = p.ExpectedReturn
	}
	return m
}

// ModeButton is one button of the mode control.
type ModeButton struct {
	Mode, Label string
	Pressed     bool
}

// Buttons are the mode control's buttons, the current mode pressed.
func (m ModeView) Buttons() []ModeButton {
	out := []ModeButton{{store.Present, "Present", false}, {store.Away, "Away", false}, {store.Quiet, "Quiet", false}}
	for i := range out {
		out[i].Pressed = out[i].Mode == m.Mode
	}
	return out
}

// Away reports whether the user is away.
func (m ModeView) Away() bool { return m.Mode == store.Away }

// SinceClock is when the mode was set, on the server's clock.
func (m ModeView) SinceClock() string { return clock(m.now, m.Since) }

// clock is at as the server's clock reads it: the time alone on the day of
// now, else the date too.
func clock(now, at int64) string {
	t, n := time.Unix(at, 0), time.Unix(now, 0)
	if t.Year() == n.Year() && t.YearDay() == n.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

// modeAction sets the mode through Config.SetMode. The POST checks (Host,
// Origin, cookie and action secret) ran in ServeHTTP. It answers 200 with
// the brief's fragment when the user came back from away, empty otherwise,
// and a refusal answers 409 with SetMode's own message. Nothing is changed
// on any refusal.
func (s *Server) modeAction(w http.ResponseWriter, r *http.Request) {
	if s.cfg.SetMode == nil {
		http.Error(w, "Not set: this ak dash can't set the mode.", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxActionBody)
	if err := r.ParseForm(); err != nil {
		http.Error(w, fmt.Sprintf("Not set: the form is unreadable or over %d KiB.", MaxActionBody>>10),
			http.StatusBadRequest)
		return
	}
	f := r.PostForm
	mode, words, back, ws := f.Get("mode"), f.Get("words"), f.Get("back"), f.Get("workspace")
	switch {
	case mode != store.Present && mode != store.Away && mode != store.Quiet:
		http.Error(w, "Not set: the mode is present, away or quiet.", http.StatusBadRequest)
		return
	case memory.HasSecret(words):
		// The words go into the captain's briefs, as a steer's do.
		refuse(w, "Not set: the words look like they hold a secret (a token or private key), and the kernel "+
			"keeps them in briefs and history. Name where the secret lives instead, such as an environment variable.")
		return
	}
	b, err := s.cfg.SetMode(mode, words, back, ws)
	if err != nil {
		refuse(w, "Not set: "+err.Error())
		return
	}
	s.wakeRun()
	if b == nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.pages["decisions"].ExecuteTemplate(w, "back", backView(b)); err != nil {
		fmt.Fprint(w, "\n<p>ak dash couldn't render the brief. Run catch_up in chat for it.</p>")
	}
}
