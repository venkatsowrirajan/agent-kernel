package dash

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const port = 18765

type rig struct {
	t      *testing.T
	srv    *Server
	leader atomic.Bool
	clock  time.Time
	logins int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, clock: time.Unix(100_000, 0)}
	srv, err := New(Config{Leader: r.leader.Load, Now: func() time.Time { return r.clock },
		OnLogin: func() { r.logins++ }}, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	r.srv = srv
	srv.Poll()
	return r
}

func (r *rig) token() string {
	u, err := url.Parse(r.srv.LoginURL())
	if err != nil {
		r.t.Fatal(err)
	}
	return u.Query().Get("t")
}

type req struct {
	name, method, path string
	host, origin       string // "" means the right one, "-" none
	cookie, secret     string // "" means the right one, "-" none
	form               url.Values
}

func (r *rig) do(q req) *httptest.ResponseRecorder {
	r.t.Helper()
	host := "127.0.0.1:" + strconv.Itoa(port)
	hr := httptest.NewRequest(q.method, "http://"+host+q.path, strings.NewReader(q.form.Encode()))
	if q.form != nil {
		hr.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if q.host != "" {
		hr.Host = q.host
	}
	switch q.origin {
	case "":
		hr.Header.Set("Origin", "http://"+hr.Host)
	case "-":
	default:
		hr.Header.Set("Origin", q.origin)
	}
	switch q.cookie {
	case "":
		hr.AddCookie(&http.Cookie{Name: r.srv.CookieName(), Value: r.srv.cookie})
	case "-":
	default:
		hr.AddCookie(&http.Cookie{Name: r.srv.CookieName(), Value: q.cookie})
	}
	switch q.secret {
	case "":
		hr.Header.Set(ActionHeader, r.srv.action)
	case "-":
	default:
		hr.Header.Set(ActionHeader, q.secret)
	}
	w := httptest.NewRecorder()
	r.srv.ServeHTTP(w, hr)
	return w
}

// Every request missing a credential, or with a wrong Host or Origin, gets
// 403. The server holds no database handle, so it can't insert anything,
// and actions are gated before routing. A server that has the cookie can
// read pages but can't act.
func TestSecurityRefusals(t *testing.T) {
	r := newRig(t)
	bad := []req{
		{name: "no cookie", method: "GET", path: "/", cookie: "-"},
		{name: "wrong cookie", method: "GET", path: "/", cookie: "nope"},
		{name: "no cookie on an asset path", method: "GET", path: "/nope", cookie: "-"},
		{name: "rebound host", method: "GET", path: "/", host: "evil.example:" + strconv.Itoa(port)},
		{name: "other port", method: "GET", path: "/", host: "127.0.0.1:1"},
		{name: "no port", method: "GET", path: "/", host: "127.0.0.1"},
		{name: "lan address", method: "GET", path: "/", host: "192.168.1.2:" + strconv.Itoa(port)},
		{name: "cookie but no secret", method: "POST", path: "/events", secret: "-"},
		{name: "cookie and wrong secret", method: "POST", path: "/events", secret: "nope"},
		{name: "secret but no cookie", method: "POST", path: "/events", cookie: "-"},
		{name: "no origin", method: "POST", path: "/events", origin: "-"},
		{name: "foreign origin", method: "POST", path: "/events", origin: "http://evil.example"},
		{name: "other port's origin", method: "POST", path: "/events", origin: "http://127.0.0.1:1"},
		{name: "rebound host on post", method: "POST", path: "/events", host: "evil.example:" + strconv.Itoa(port),
			origin: "http://evil.example:" + strconv.Itoa(port)},
		{name: "wrong token", method: "GET", path: "/login?t=nope", cookie: "-"},
		{name: "no token", method: "GET", path: "/login", cookie: "-"},
	}
	for _, q := range bad {
		if w := r.do(q); w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403", q.name, w.Code)
		} else if strings.Contains(w.Body.String(), r.srv.cookie) || strings.Contains(w.Body.String(), r.srv.action) {
			t.Errorf("%s: the 403 page leaks a secret", q.name)
		}
	}
	if r.logins != 0 {
		t.Fatalf("a refused request counted as a login")
	}

	// The cookie reads.
	if w := r.do(req{method: "GET", path: "/", secret: "-", origin: "-"}); w.Code != http.StatusOK {
		t.Errorf("GET / with the cookie: %d", w.Code)
	} else if strings.Contains(w.Body.String(), r.srv.action) {
		t.Errorf("GET / shows the action secret, which only the login page may")
	}
	for _, h := range []string{"localhost", "[::1]"} {
		if w := r.do(req{method: "GET", path: "/", host: h + ":" + strconv.Itoa(port)}); w.Code != http.StatusOK {
			t.Errorf("Host %s: %d", h, w.Code)
		}
	}
	// With every credential a POST passes the gate, and finds no action yet.
	if w := r.do(req{method: "POST", path: "/events"}); w.Code != http.StatusNotFound {
		t.Errorf("POST with every credential: %d, want 404 past the gate", w.Code)
	}
	if w := r.do(req{method: "PUT", path: "/"}); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d", w.Code)
	}
}

func TestLoginIsOneUseAndExpires(t *testing.T) {
	r := newRig(t)
	tok := r.token()
	w := r.do(req{method: "GET", path: "/login?t=" + tok, cookie: "-", origin: "-", secret: "-"})
	if w.Code != http.StatusOK {
		t.Fatalf("login: %d", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("login Cache-Control = %q", got)
	}
	var c *http.Cookie
	for _, k := range w.Result().Cookies() {
		if k.Name == "ak_dash_"+strconv.Itoa(port) {
			c = k
		}
	}
	if c == nil || c.Value != r.srv.cookie || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("login cookie = %+v", c)
	}
	if !strings.Contains(w.Body.String(), `data-secret="`+r.srv.action+`"`) {
		t.Fatal("login page doesn't hand dash.js the action secret")
	}
	if r.logins != 1 {
		t.Fatalf("OnLogin ran %d times", r.logins)
	}
	if w := r.do(req{method: "GET", path: "/login?t=" + tok, cookie: "-"}); w.Code != http.StatusForbidden {
		t.Fatalf("second login with the same token: %d", w.Code)
	}

	r2 := newRig(t)
	r2.clock = r2.clock.Add(TokenTTL + time.Second)
	if w := r2.do(req{method: "GET", path: "/login?t=" + r2.token(), cookie: "-"}); w.Code != http.StatusForbidden {
		t.Fatalf("login after the token expired: %d", w.Code)
	}
}

// NewLogin mints fresh one-use addresses without spending the others, and
// each still expires after TokenTTL.
func TestNewLogin(t *testing.T) {
	r := newRig(t)
	tok := func(u string) string {
		p, err := url.Parse(u)
		if err != nil {
			t.Fatal(err)
		}
		return p.Query().Get("t")
	}
	login := func(tk string) int {
		return r.do(req{method: "GET", path: "/login?t=" + tk, cookie: "-", origin: "-", secret: "-"}).Code
	}
	u1, err := r.srv.NewLogin()
	if err != nil {
		t.Fatal(err)
	}
	u2, _ := r.srv.NewLogin()
	if a, b := tok(u1), tok(u2); a == "" || a == b || a == r.token() || !strings.HasPrefix(u1, "http://127.0.0.1:") {
		t.Fatalf("minted %q and %q, start %q", u1, u2, r.srv.LoginURL())
	}
	if c := login(tok(u2)); c != http.StatusOK {
		t.Fatalf("second minted address: %d", c)
	}
	if c := login(tok(u2)); c != http.StatusForbidden {
		t.Fatalf("minted address used twice: %d", c)
	}
	if c := login(r.token()); c != http.StatusOK {
		t.Fatalf("start address after a mint: %d", c)
	}
	r.clock = r.clock.Add(TokenTTL + time.Second)
	if c := login(tok(u1)); c != http.StatusForbidden {
		t.Fatalf("minted address after it expired: %d", c)
	}
	u3, _ := r.srv.NewLogin()
	if c := login(tok(u3)); c != http.StatusOK || r.logins != 3 {
		t.Fatalf("fresh address after the clock moved: %d, %d logins", c, r.logins)
	}
}

func TestSecurityHeaders(t *testing.T) {
	r := newRig(t)
	for _, q := range []req{
		{method: "GET", path: "/"},
		{method: "GET", path: "/static/dash.js", cookie: "-"},
		{method: "GET", path: "/", cookie: "-"},
		{method: "GET", path: "/", host: "evil.example:1"},
	} {
		w := r.do(q)
		h := w.Header()
		if h.Get("Cache-Control") != "no-store" || w.Code == http.StatusForbidden && !strings.HasPrefix(h.Get("Content-Type"), "text/html") {
			t.Errorf("%s %s: Cache-Control %q, Content-Type %q", q.method, q.path, h.Get("Cache-Control"), h.Get("Content-Type"))
		}
		// Fonts come from 'self' too, and from nowhere else.
		if csp := h.Get("Content-Security-Policy"); csp != wantCSP {
			t.Errorf("%s %s: CSP %q, want %q", q.method, q.path, csp, wantCSP)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: missing nosniff or no-referrer: %v", q.path, h)
		}
	}
	if ct := r.do(req{method: "GET", path: "/static/dash.js", cookie: "-"}).Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("dash.js Content-Type = %q", ct)
	}
}

const wantCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; " +
	"font-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

// The fonts are served from the binary, without the cookie, as font/woff2,
// each with its licence beside it.
func TestFontsServed(t *testing.T) {
	// Go's built-in type table has no .woff2, so the server sets the type
	// itself. mime also reads /etc/mime.types, and on a host that maps
	// .woff2 there this check passes without the server's header too. It
	// still guards hosts without that entry.
	r := newRig(t)
	for _, f := range []string{"PlusJakartaSans", "JetBrainsMono"} {
		w := r.do(req{method: "GET", path: "/static/fonts/" + f + ".woff2", cookie: "-"})
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "font/woff2" || !strings.HasPrefix(w.Body.String(), "wOF2") {
			t.Errorf("%s.woff2: %d %q", f, w.Code, w.Header().Get("Content-Type"))
		}
		w = r.do(req{method: "GET", path: "/static/fonts/OFL-" + f + ".txt", cookie: "-"})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "SIL Open Font License, Version 1.1") {
			t.Errorf("OFL-%s.txt: %d", f, w.Code)
		}
	}
	css := r.do(req{method: "GET", path: "/static/dash.css", cookie: "-"}).Body.String()
	for _, want := range []string{`url("/static/fonts/PlusJakartaSans.woff2") format("woff2")`,
		`url("/static/fonts/JetBrainsMono.woff2") format("woff2")`} {
		if !strings.Contains(css, want) {
			t.Errorf("dash.css lacks %s", want)
		}
	}
}

func TestListenRefusesNonLoopback(t *testing.T) {
	for _, a := range []string{"0.0.0.0:0", ":0", "192.168.1.2:0", "example.com:0", "[::]:0", "127.0.0.1:80", "localhost:80",
		"127.0.0.1:080", "127.0.0.1:http"} {
		if ln, err := Listen(a); err == nil {
			ln.Close()
			t.Errorf("Listen(%q) succeeded", a)
		}
	}
	for _, a := range []string{"127.0.0.1:0", "localhost:0", "LocalHost:0"} {
		ln, err := Listen(a)
		if err != nil {
			t.Fatalf("Listen(%q): %v", a, err)
		}
		if h, _, _ := strings.Cut(ln.Addr().String(), ":"); h != "127.0.0.1" {
			t.Errorf("Listen(%q) bound %s", a, ln.Addr())
		}
		ln.Close()
	}
}

// The login URL names the address the server listens on, whichever loopback
// form -addr took, and it works there. A host without ::1 skips that form.
func TestLoginURLMatchesListener(t *testing.T) {
	for _, a := range []string{"127.0.0.1:0", "localhost:0", "127.0.0.2:0", "[::1]:0"} {
		ln, err := Listen(a)
		if err != nil {
			t.Logf("skipping %s: %v", a, err)
			continue
		}
		srv, _ := New(Config{}, ln.Addr().(*net.TCPAddr))
		hs := httptest.NewUnstartedServer(srv)
		hs.Listener.Close()
		hs.Listener = ln
		hs.Start()
		u, _ := url.Parse(srv.LoginURL())
		resp, err := http.Get(u.String())
		if err != nil || u.Host != ln.Addr().String() || resp.StatusCode != http.StatusOK {
			t.Errorf("%s: login URL %s on listener %s: %v %v", a, u, ln.Addr(), err, resp)
		}
		hs.Close()
	}
}

// Only GET spends the token: a HEAD or a POST to /login leaves it usable.
func TestLoginOnlyOnGet(t *testing.T) {
	r := newRig(t)
	tok := r.token()
	for _, m := range []string{"HEAD", "POST"} {
		w := r.do(req{method: m, path: "/login?t=" + tok, cookie: "-", secret: "-"})
		if w.Code != http.StatusMethodNotAllowed || len(w.Result().Cookies()) > 0 {
			t.Errorf("%s /login: %d, cookies %v", m, w.Code, w.Result().Cookies())
		}
	}
	if r.logins != 0 || r.token() != tok {
		t.Fatalf("a HEAD or POST spent the token (logins %d)", r.logins)
	}
	if w := r.do(req{method: "GET", path: "/login?t=" + tok, cookie: "-"}); w.Code != http.StatusOK {
		t.Fatalf("GET after HEAD: %d", w.Code)
	}
}

// /static/ serves files, never a directory listing.
func TestStaticListsNoDirectory(t *testing.T) {
	r := newRig(t)
	for _, p := range []string{"/static/", "/static//"} {
		if w := r.do(req{method: "GET", path: p, cookie: "-"}); w.Code != http.StatusNotFound ||
			strings.Contains(w.Body.String(), "dash.js") {
			t.Errorf("GET %s: %d\n%s", p, w.Code, w.Body.String())
		}
	}
}

func TestPageFollowsLeader(t *testing.T) {
	r := newRig(t)
	if body := r.do(req{method: "GET", path: "/"}).Body.String(); !strings.Contains(body, "No supervisor runs") {
		t.Fatalf("page without a leader:\n%s", body)
	}
	r.leader.Store(true)
	r.srv.Poll()
	if body := r.do(req{method: "GET", path: "/"}).Body.String(); !strings.Contains(body, "<b>The factory is running.</b> Last check-in unknown") ||
		strings.Contains(body, "no supervisor") || strings.Contains(body, "No supervisor") {
		t.Fatalf("page with a leader:\n%s", body)
	}
}

// The redirect page keeps the token out of argv, is 0600, and goes on
// Remove. A page a killed ak dash left behind goes at the next -open once
// it's older than the token's life, and a fresh one stays.
func TestOpener(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "dash")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale, fresh := filepath.Join(dir, "open-stale.html"), filepath.Join(dir, "open-fresh.html")
	for _, f := range []string{stale, fresh} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-TokenTTL - time.Minute)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	o, err := WriteOpener(home, "http://127.0.0.1:1/login?t=sekrit-token", TokenTTL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale page survived: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh page swept: %v", err)
	}
	for _, goos := range []string{"linux", "darwin"} {
		if argv, err := BrowserArgv(goos, o.Path); err != nil || strings.Contains(strings.Join(argv, " "), "sekrit") {
			t.Fatalf("argv %q, %v", argv, err)
		}
	}
	st, err := os.Stat(o.Path)
	if b, _ := os.ReadFile(o.Path); err != nil || st.Mode().Perm() != 0o600 || !strings.Contains(string(b), "sekrit-token") {
		t.Fatalf("opener %s: %v %v\n%s", o.Path, err, st.Mode(), b)
	}
	o.Remove()
	if _, err := os.Stat(o.Path); !os.IsNotExist(err) {
		t.Fatalf("opener still there after Remove: %v", err)
	}
}

// Every page links the favicon, and /favicon.ico serves it instead of
// 404ing, without the cookie (the login page needs it too).
func TestFaviconLinkedAndServed(t *testing.T) {
	r := newRig(t)
	for _, path := range []string{"/", "/lanes", "/memory", "/metrics"} {
		if body := r.page(path); !strings.Contains(body, `<link rel="icon" type="image/svg+xml" href="/static/favicon.svg">`) {
			t.Errorf("GET %s: no favicon link", path)
		}
	}
	// The denied page (no cookie) and the login page carry it too.
	if w := r.do(req{method: "GET", path: "/", cookie: "-"}); !strings.Contains(w.Body.String(), `rel="icon"`) {
		t.Errorf("denied page: no favicon link")
	}
	if w := r.do(req{method: "GET", path: "/login?t=" + r.token(), cookie: "-"}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `rel="icon"`) {
		t.Errorf("login page: %d, no favicon link", w.Code)
	}
	for _, path := range []string{"/static/favicon.svg", "/favicon.ico"} {
		w := r.do(req{method: "GET", path: path, cookie: "-"})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<svg") {
			t.Errorf("GET %s: %d, body %.80q", path, w.Code, w.Body.String())
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/svg+xml") {
			t.Errorf("GET %s: Content-Type %q, want image/svg+xml", path, ct)
		}
	}
	var buf strings.Builder
	if err := redirectPage.Execute(&buf, "http://127.0.0.1:1/login?t=x"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `rel="icon"`) {
		t.Errorf("redirect page: no favicon link")
	}
}
