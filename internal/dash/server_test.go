package dash

import (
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
		OnLogin: func() { r.logins++ }}, port)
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
}

func (r *rig) do(q req) *httptest.ResponseRecorder {
	r.t.Helper()
	host := "127.0.0.1:" + strconv.Itoa(port)
	hr := httptest.NewRequest(q.method, "http://"+host+q.path, nil)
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
		{name: "post to login", method: "POST", path: "/login?t=" + r.token(), cookie: "-", secret: "-"},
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

func TestSecurityHeaders(t *testing.T) {
	r := newRig(t)
	for _, q := range []req{
		{method: "GET", path: "/"},
		{method: "GET", path: "/static/dash.js", cookie: "-"},
		{method: "GET", path: "/", cookie: "-"},
		{method: "GET", path: "/", host: "evil.example:1"},
	} {
		h := r.do(q).Header()
		csp := h.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "img-src 'self'",
			"frame-ancestors 'none'", "form-action 'self'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s %s: CSP %q lacks %q", q.method, q.path, csp, want)
			}
		}
		if strings.Contains(csp, "unsafe-inline") {
			t.Errorf("CSP allows inline code: %q", csp)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: missing nosniff or no-referrer: %v", q.path, h)
		}
	}
	if ct := r.do(req{method: "GET", path: "/static/dash.js", cookie: "-"}).Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("dash.js Content-Type = %q", ct)
	}
}

func TestListenRefusesNonLoopback(t *testing.T) {
	for _, a := range []string{"0.0.0.0:0", ":0", "192.168.1.2:0", "example.com:0", "[::]:0"} {
		if ln, err := Listen(a); err == nil {
			ln.Close()
			t.Errorf("Listen(%q) succeeded", a)
		}
	}
	for _, a := range []string{"127.0.0.1:0", "localhost:0"} {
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

func TestPageFollowsLeader(t *testing.T) {
	r := newRig(t)
	if body := r.do(req{method: "GET", path: "/"}).Body.String(); !strings.Contains(body, "no supervisor running") {
		t.Fatalf("page without a leader:\n%s", body)
	}
	r.leader.Store(true)
	r.srv.Poll()
	if body := r.do(req{method: "GET", path: "/"}).Body.String(); !strings.Contains(body, "supervisor running") ||
		strings.Contains(body, "no supervisor") {
		t.Fatalf("page with a leader:\n%s", body)
	}
}

func TestOpenerKeepsTokenOutOfArgv(t *testing.T) {
	home := t.TempDir()
	login := "http://127.0.0.1:1/login?t=sekrit-token"
	o, err := WriteOpener(home, login, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, goos := range []string{"linux", "darwin"} {
		argv, err := BrowserArgv(goos, o.Path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(argv, " "), "sekrit-token") {
			t.Fatalf("argv %q carries the token", argv)
		}
	}
	st, err := os.Stat(o.Path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 || filepath.Dir(o.Path) != filepath.Join(home, "dash") {
		t.Fatalf("opener %s mode %v", o.Path, st.Mode())
	}
	b, _ := os.ReadFile(o.Path)
	if !strings.Contains(string(b), "sekrit-token") || !strings.Contains(string(b), `name="viewport"`) {
		t.Fatalf("opener page:\n%s", b)
	}
	o.Remove()
	o.Remove()
	if _, err := os.Stat(o.Path); !os.IsNotExist(err) {
		t.Fatalf("opener still there after Remove: %v", err)
	}
	short, err := WriteOpener(home, login, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(short.Path); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("opener outlived its ttl")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
