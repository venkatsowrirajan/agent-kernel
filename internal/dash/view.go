package dash

import (
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// Tab is one tab in the header, or one page a path serves. Page names its
// template.
type Tab struct{ Name, Path, Page string }

// tabs are usage.md's Dashboard tabs, in order. Activity opens on Summary, at
// /metrics, and its switch leads to the Lanes board. The supervisor's health
// lives in the header's status panel, so there is no Admin tab.
var tabs = []Tab{
	{"Decisions", "/", "decisions"},
	{"Memory", "/memory", "memory"},
	{"Activity", "/metrics", "metrics"},
}

// activity are the views behind the Activity tab's switch.
var activity = []Tab{{"Summary", "/metrics", "metrics"}, {"Lanes", "/lanes", "lanes"}}

// pages are every page a path serves: each header tab, with Activity's
// views in its place.
var pages = func() []Tab {
	var out []Tab
	for _, t := range tabs {
		if t.Page == "metrics" {
			out = append(out, activity...)
		} else {
			out = append(out, t)
		}
	}
	return out
}()

// ByWorkspace reports whether the tab takes the workspace filter. Memory
// shows the whole kernel, with no workspace chips.
func (t Tab) ByWorkspace() bool {
	return t.Page == "decisions" || t.Page == "lanes" || t.Page == "metrics"
}

func tabAt(path string) *Tab {
	for i := range pages {
		if pages[i].Path == path {
			return &pages[i]
		}
	}
	return nil
}

// Views are the Activity tab's views, for its switch.
func (View) Views() []Tab { return activity }

// Opens says whether header tab t is the open page's: its own page, or
// for Activity either of its views.
func (v View) Opens(t Tab) bool {
	if t.Page == "metrics" {
		return v.On == "/lanes" || v.On == "/metrics"
	}
	return t.Path == v.On
}

// View is what a tab renders: the shell's state and the snapshot.
type View struct {
	Title  string
	On     string // the open tab's path
	Tabs   []Tab
	Leader bool
	Gen    uint64    // the generation /stream compares against
	Snap   *Snapshot // nil until the first read
	Err    string    // why the page can't show fresh state, "" when it can
	// Schema is why ak.db's schema generation doesn't match this ak's, ""
	// when it does. Its banner turns lane and memory buttons off.
	Schema string
	Now    int64 // when the page rendered, the clock its ages count from
	Write  bool  // whether memory actions can write
	Send   bool  // whether lane actions can send
	Submit bool  // whether the New task form can submit
	// Workspace is the workspace filter on, from ?workspace=, "" for every
	// workspace. Snap is then that workspace's view of the snapshot.
	Workspace string
	// SetMode is whether the page header's mode control can set the mode.
	SetMode bool
}

// Captain is what Decisions shows beside the cards: Running now and the
// New task repos. Nil before the first read.
func (v View) Captain() *CaptainView {
	if v.Snap == nil {
		return nil
	}
	c := v.Snap.Captain()
	c.Workspace = v.Workspace
	return &c
}

// Tick is what the status panel says of the supervisor: Head in bold,
// then Text, the age from At and After, then how long it has been up when
// Up isn't 0.
type Tick struct {
	State string // "", "late", "stuck", "none" (no supervisor) or "unknown"
	Head  string // "The factory is running." and the like
	Text  string // before the age
	At    int64  // what the age counts from, 0 for no age
	After string // after the age
	Up    int64  // when the running supervisor started, 0 to leave it out
}

// Tick reads the leader poll and the heartbeat. A supervisor that records
// no heartbeat reads "last check-in unknown", never stuck.
func (v View) Tick() Tick {
	var hb *supervisor.Heartbeat
	var up int64
	if v.Snap != nil {
		hb = v.Snap.Heartbeat
		if v.Leader && v.Snap.Leader != nil {
			up = v.Snap.Leader.AcquiredAt
		}
	}
	const running, stopped, stuck = "The factory is running.", "The factory isn't running.", "The factory is stuck."
	switch st := tickState(hb); {
	case !v.Leader && hb == nil:
		return Tick{State: "none", Head: stopped, Text: "No check-in recorded"}
	case !v.Leader:
		return Tick{State: "none", Head: stopped, Text: "Last check-in ", At: hb.LastTick, After: " ago"}
	case hb == nil:
		return Tick{State: "unknown", Head: running, Text: "Last check-in unknown", Up: up}
	case st == "stuck" && !hb.Ticked:
		// A first tick that runs past the limit reads stuck too.
		return Tick{State: st, Head: stuck, Text: "Started ", At: hb.LastTick, After: " ago, no check-in yet"}
	case st == "stuck":
		return Tick{State: st, Head: stuck, Text: "Last check-in ", At: hb.LastTick, After: " ago", Up: up}
	case !hb.Ticked:
		return Tick{State: st, Head: "The factory is starting.", Text: "Started ", At: hb.LastTick,
			After: " ago, no check-in yet"}
	default:
		return Tick{State: st, Head: running, Text: "Last check-in ", At: hb.LastTick, After: " ago", Up: up}
	}
}

// DotState is the header dot's class as the server renders it: "warn" when
// the supervisor is late, stuck or not running, else "off", since nothing
// is live until the page's script hears the stream. The script then shows
// the worse of the tick and the stream, and pulses only while both are well.
func (v View) DotState() string {
	switch v.Tick().State {
	case "late", "stuck", "none":
		return "warn"
	}
	return "off"
}

// tickState is "" for a heartbeat in time, "late" past half of StuckAfter
// and "stuck" past it.
func tickState(hb *supervisor.Heartbeat) string {
	switch {
	case hb == nil:
		return ""
	case hb.Stuck:
		return "stuck"
	case hb.AgeSeconds > hb.Limit/2:
		return "late"
	}
	return ""
}

// view is tab t's page data for request r, filtered to the workspace its
// ?workspace= names when t takes the filter. A name no workspace has shows
// every workspace.
func (s *Server) view(t *Tab, r *http.Request) View {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := View{Title: t.Name, On: t.Path, Tabs: tabs, Leader: s.leader, Gen: s.live.gen, Snap: s.live.snap,
		Now: s.cfg.Now().Unix(), Write: s.cfg.Write != nil, Send: s.cfg.Send != nil,
		Submit: s.cfg.Submit != nil, SetMode: s.cfg.SetMode != nil}
	if name := r.URL.Query().Get("workspace"); name != "" && v.Snap != nil && t.ByWorkspace() {
		var ok bool
		if v.Snap, ok = v.Snap.In(name); ok {
			v.Workspace = name
		}
	}
	var se *store.SchemaGenError
	switch {
	case errors.As(s.live.err, &se):
		v.Schema = se.Error()
	case s.live.err != nil:
		v.Err = s.live.err.Error()
	}
	return v
}

// parsePages parses each page with the shared layout. Every page defines
// "page".
func parsePages() (map[string]*template.Template, error) {
	base, err := template.New("layout.html").Funcs(funcs).ParseFS(assets, "templates/layout.html")
	if err != nil {
		return nil, err
	}
	pages := map[string]*template.Template{}
	files, err := fs.Glob(assets, "templates/*.html")
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		name := strings.TrimSuffix(strings.TrimPrefix(f, "templates/"), ".html")
		if name == "layout" {
			continue
		}
		t, err := template.Must(base.Clone()).ParseFS(assets, f)
		if err != nil {
			return nil, err
		}
		pages[name] = t
	}
	return pages, nil
}

var funcs = template.FuncMap{
	"who":         whoLabel,
	"inc":         func(i int) int { return i + 1 },
	"ago":         ago,
	"vis":         visible,
	"sentence":    sentence,
	"prose":       prose,
	"markdown":    markdown,
	"presetwords": func(name string) string { return store.Presets[name] },
	"spans":       func(s string) []Span { return spans(visible(s)) },
	"bkind":       blockKind,
}

// visible shows control characters in quoted text as their Unicode
// pictures, so an ANSI escape or a carriage return can't hide or rewrite
// what's around it. Newlines and tabs stay.
func visible(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < 0x20:
			return 0x2400 + r
		case r == 0x7f:
			return 0x2421
		}
		return r
	}, s)
}
