package dash

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

//go:embed templates static
var assets embed.FS

// TokenTTL is how long a login token is good for.
const TokenTTL = 2 * time.Minute

// ActionHeader carries the action secret on every POST.
const ActionHeader = "X-Ak-Dash"

// Config is what a Server reads from. Zero fields take the defaults New
// documents.
type Config struct {
	Leader  func() bool      // whether a supervisor holds the leader lock
	Now     func() time.Time // default: time.Now
	OnLogin func()           // runs after each login, once its token is used
	// DB is the ak.db to read. Empty reads nothing, for tests of the shell.
	DB        string
	BusyStale int64 // default: supervisor.DefaultBusyStale
	// How often Run checks data_version, and the leader and the clock.
	// Defaults: DataEvery and LeaderEvery.
	DataEvery, LeaderEvery time.Duration
	// Write runs f in one write transaction on ak.db, for the Memory tab's
	// actions. Nil leaves the page read-only.
	Write func(f func(tx *sql.Tx) error) error
	// Send queues a lane action, as supervisor.SendDash does. Nil turns the
	// lane buttons off.
	Send SendFunc
	// Submit queues a new lane from the New task form, as
	// captain.Service.SubmitDash does. Nil leaves the New task tile out.
	Submit SubmitFunc
	// SetMode sets the captain's presence mode, as set_mode does. Nil keeps
	// the mode read-only.
	SetMode ModeFunc
}

// Server is the dashboard's HTTP side and its live state. It never takes
// the leader lock or ticks, and its own handle only reads. A memory action
// writes through Config.Write, a lane action through Config.Send and a new
// task through Config.Submit.
type Server struct {
	cfg  Config
	addr *net.TCPAddr // where it listens
	port int

	cookie, action string // the read cookie's value and the action secret
	pages          map[string]*template.Template
	static         http.Handler

	mu     sync.Mutex
	first  string               // the start token, which LoginURL names
	tokens map[string]time.Time // unused login tokens and when each expires
	leader bool
	live   live
	wake   chan struct{} // one slot: a dash write committed, so Run reads now

	metrics metricsCache // the Metrics tab's reads, outside mu
}

// New makes a server for the address it listens on, with fresh secrets.
func New(cfg Config, addr *net.TCPAddr) (*Server, error) {
	if cfg.Leader == nil {
		cfg.Leader = func() bool { return false }
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.DataEvery == 0 {
		cfg.DataEvery = DataEvery
	}
	if cfg.LeaderEvery == 0 {
		cfg.LeaderEvery = LeaderEvery
	}
	if cfg.BusyStale == 0 {
		cfg.BusyStale = supervisor.DefaultBusyStale
	}
	pages, err := parsePages()
	if err != nil {
		return nil, err
	}
	sub, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, addr: addr, port: addr.Port, pages: pages, wake: make(chan struct{}, 1),
		static:  http.StripPrefix("/static/", http.FileServerFS(sub)),
		metrics: metricsCache{read: map[metricsKey]metricsRead{}, laneMetrics: store.LaneMetricsIn}}
	for _, p := range []*string{&s.first, &s.cookie, &s.action} {
		if *p, err = secret(); err != nil {
			return nil, err
		}
	}
	s.tokens = map[string]time.Time{s.first: cfg.Now().Add(TokenTTL)}
	return s, nil
}

func secret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// LoginURL is the one-use address ak dash prints or opens when it starts.
func (s *Server) LoginURL() string { return s.loginURL(s.first) }

// NewLogin mints another one-use login address, good for TokenTTL, for
// ak dash login. Earlier addresses stay good until used or expired.
func (s *Server) NewLogin() (string, error) {
	t, err := secret()
	if err != nil {
		return "", err
	}
	now := s.cfg.Now()
	s.mu.Lock()
	for k, end := range s.tokens {
		if !now.Before(end) {
			delete(s.tokens, k)
		}
	}
	s.tokens[t] = now.Add(TokenTTL)
	s.mu.Unlock()
	return s.loginURL(t), nil
}

func (s *Server) loginURL(token string) string {
	return "http://" + net.JoinHostPort(s.addr.IP.String(), strconv.Itoa(s.port)) + "/login?t=" + token
}

// CookieName is the read cookie's name. Cookies aren't scoped to a port, so
// the port is in the name.
func (s *Server) CookieName() string { return "ak_dash_" + strconv.Itoa(s.port) }

// Listen binds addr, which must be a loopback address. localhost means
// 127.0.0.1, so a resolver can't send it elsewhere. Port 80 is refused:
// browsers leave it out of Host and Origin, which the checks need.
func Listen(addr string) (net.Listener, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("-addr %q: %w", addr, err)
	}
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("-addr %q isn't a loopback address; ak dash serves only this machine (try 127.0.0.1:0)", addr)
	}
	refuse80 := fmt.Errorf("-addr %q: port 80 can't work, since browsers leave it out of Host and Origin; "+
		"pick another port, or 0 for a free one", addr)
	n, err := net.LookupPort("tcp", port) // 080 and "http" are 80 too
	if err != nil {
		return nil, fmt.Errorf("-addr %q: %w", addr, err)
	}
	if n == 80 {
		return nil, refuse80
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(n)))
	if err != nil {
		return nil, err
	}
	if ln.Addr().(*net.TCPAddr).Port == 80 {
		ln.Close()
		return nil, refuse80
	}
	return ln, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; "+
		"connect-src 'self'; font-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cache-Control", "no-store")

	if !s.hostOK(r.Host) {
		s.deny(w, "This address isn't the one ak dash serves. Open it as 127.0.0.1 or localhost with its port.")
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost:
		if r.Header.Get("Origin") != "http://"+r.Host {
			s.deny(w, "This request came from another page.")
			return
		}
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch {
	case r.URL.Path == "/login":
		// Only GET spends the token: a HEAD or a POST must not.
		if r.Method != http.MethodGet {
			h.Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		s.login(w, r)
		return
	case r.URL.Path == "/favicon.ico" && r.Method != http.MethodPost:
		// Browsers ask for /favicon.ico by name; serve the SVG mark so the
		// tab icon works and the request doesn't 404.
		r.URL.Path = "/static/favicon.svg"
		s.static.ServeHTTP(w, r)
		return
	case strings.HasPrefix(r.URL.Path, "/static/") && r.Method != http.MethodPost:
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r) // no directory listings
			return
		}
		if strings.HasSuffix(r.URL.Path, ".woff2") {
			h.Set("Content-Type", "font/woff2") // Go's own type table lacks it
		}
		s.static.ServeHTTP(w, r)
		return
	}
	if !s.cookieOK(r) {
		s.deny(w, "Open the address ak dash printed. Run ak dash login for a new one.")
		return
	}
	if r.Method == http.MethodPost {
		if !equal(r.Header.Get(ActionHeader), s.action) {
			s.deny(w, "Actions need the page's script and the secret it got at login. Reload from the address ak dash printed.")
			return
		}
		switch r.URL.Path {
		case "/memory/act":
			s.memoryAction(w, r)
		case "/lanes/act":
			s.laneAction(w, r)
		case "/tasks/new":
			s.newTask(w, r)
		case "/captain/message":
			s.captainMessage(w, r)
		case "/captain/clear":
			s.clearMessages(w, r)
		case "/docs/answer":
			s.docAnswer(w, r)
		case "/mode":
			s.modeAction(w, r)
		default:
			http.NotFound(w, r)
		}
		return
	}
	if r.URL.Path == "/stream" {
		s.stream(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/docs/") {
		s.docPage(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/events/") {
		s.event(w, r)
		return
	}
	if r.URL.Path == "/captain" || r.URL.Path == "/admin" {
		// The Captain tab merged into Decisions, and Admin's parts moved to
		// Decisions and the status panel. Old links and bookmarks land there.
		to := "/"
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusFound)
		return
	}
	t := tabAt(r.URL.Path)
	if t == nil {
		http.NotFound(w, r)
		return
	}
	switch t.Page {
	case "lanes":
		s.lanes(w, r, t)
		return
	case "metrics":
		s.metricsTab(w, r, t)
		return
	}
	s.render(w, t.Page, s.view(t, r))
}

// hostOK stops DNS rebinding: the Host must be a loopback name with our port.
func (s *Server) hostOK(host string) bool {
	h, p, err := net.SplitHostPort(host)
	if err != nil || p != strconv.Itoa(s.port) {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) cookieOK(r *http.Request) bool {
	c, err := r.Cookie(s.CookieName())
	return err == nil && equal(c.Value, s.cookie)
}

func equal(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	t := r.URL.Query().Get("t")
	s.mu.Lock()
	ok := false
	for k, end := range s.tokens {
		if equal(t, k) {
			ok = s.cfg.Now().Before(end)
			delete(s.tokens, k)
		}
	}
	s.mu.Unlock()
	if !ok {
		s.deny(w, "This login link was used already or is more than two minutes old. Run ak dash login for a new one.")
		return
	}
	if s.cfg.OnLogin != nil {
		s.cfg.OnLogin()
	}
	http.SetCookie(w, &http.Cookie{Name: s.CookieName(), Value: s.cookie, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode})
	s.render(w, "login", struct {
		Title  string
		Secret string
	}{"Signing in", s.action})
}

func (s *Server) deny(w http.ResponseWriter, why string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	s.render(w, "denied", struct{ Title, Why string }{"Not allowed", why})
}

func (s *Server) render(w http.ResponseWriter, name string, data any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	}
	if err := s.pages[name].ExecuteTemplate(w, "page", data); err != nil {
		fmt.Fprintf(w, "\n<p>ak dash couldn't render this page.</p>")
	}
}

// LeaderEvery is how often Run asks whether a supervisor runs, by default.
const LeaderEvery = 2 * time.Second
