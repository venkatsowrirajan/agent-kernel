package dash

import (
	"html/template"
	"io/fs"
	"strings"
)

// View is what the home page renders.
type View struct {
	Title  string
	Leader bool
}

func (s *Server) view() View {
	s.mu.Lock()
	defer s.mu.Unlock()
	return View{Title: "Home", Leader: s.leader}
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
