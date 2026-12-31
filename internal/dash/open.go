package dash

import (
	"fmt"
	"html/template"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The redirect page is a file:// page, so its favicon is a data URI built
// from the embedded static/favicon.svg at init: one source, no drift.
var redirectPage = template.Must(template.New("open").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="refresh" content="0;url={{.}}"><title>Software Factory</title><link rel="icon" type="image/svg+xml" href="` + faviconDataURI() + `"></head>
<body><p><a href="{{.}}">Open the dashboard</a></p></body></html>
`))

func faviconDataURI() string {
	b, err := assets.ReadFile("static/favicon.svg")
	if err != nil {
		panic(err) // embedded at build time; a miss is a build error
	}
	return "data:image/svg+xml," + url.PathEscape(strings.TrimSpace(string(b)))
}

// Opener is a 0600 page under the ak home that redirects to the login URL,
// so a browser can open the dashboard without the token in any argv.
type Opener struct {
	Path string
	once sync.Once
}

// WriteOpener writes the redirect page under home/dash. Remove deletes it.
// It deletes itself after ttl. It first sweeps pages older than ttl that a
// killed ak dash left behind, since their tokens are spent or expired.
func WriteOpener(home, loginURL string, ttl time.Duration) (*Opener, error) {
	dir := filepath.Join(home, "dash")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	sweepOpeners(dir, time.Now().Add(-ttl))
	f, err := os.CreateTemp(dir, "open-*.html")
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	if err := redirectPage.Execute(f, loginURL); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return nil, err
	}
	o := &Opener{Path: f.Name()}
	time.AfterFunc(ttl, o.Remove)
	return o, nil
}

func sweepOpeners(dir string, before time.Time) {
	// ReadDir, not Glob: the ak home's path may hold glob characters.
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		n := e.Name()
		if !strings.HasPrefix(n, "open-") || !strings.HasSuffix(n, ".html") {
			continue
		}
		if st, err := e.Info(); err == nil && st.ModTime().Before(before) {
			os.Remove(filepath.Join(dir, n))
		}
	}
}

// Remove deletes the redirect page. It is safe to call more than once.
func (o *Opener) Remove() {
	o.once.Do(func() { os.Remove(o.Path) })
}

// BrowserArgv is the command that opens path in the user's browser.
func BrowserArgv(goos, path string) ([]string, error) {
	switch goos {
	case "darwin":
		return []string{"open", path}, nil
	case "linux", "freebsd", "openbsd", "netbsd":
		return []string{"xdg-open", path}, nil
	}
	return nil, fmt.Errorf("ak dash -open doesn't know how to open a browser on %s; open the printed address yourself", goos)
}
