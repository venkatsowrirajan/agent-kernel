package dash

import (
	"html/template"
	"io/fs"
	"strings"
)

// Tab is one tab in the header. Page names its template.
type Tab struct{ Name, Path, Page string }

// tabs are dashboard.md's tabs, in order. Lanes, Memory and Admin render a
// placeholder until their phases land. The mocks' Map tab isn't in the
// design, so it isn't here.
var tabs = []Tab{
	{"Decisions", "/", "decisions"},
	{"Lanes", "/lanes", "later"},
	{"Memory", "/memory", "later"},
	{"Admin", "/admin", "later"},
}

func tabAt(path string) *Tab {
	for i := range tabs {
		if tabs[i].Path == path {
			return &tabs[i]
		}
	}
	return nil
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
}

func (s *Server) view(t *Tab) View {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := View{Title: t.Name, On: t.Path, Tabs: tabs, Leader: s.leader, Gen: s.live.gen, Snap: s.live.snap}
	if s.live.err != nil {
		v.Err = s.live.err.Error()
	}
	return v
}

// parsePages parses each page with the shared layout. Every page defines
// "page".
func parsePages() (map[string]*template.Template, error) {
	base, err := template.ParseFS(assets, "templates/layout.html")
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
