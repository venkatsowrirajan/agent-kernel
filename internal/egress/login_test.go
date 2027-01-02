package egress

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testLoginToken = "login-proxy-test-token"

// loginGet sends an authenticated GET to lp, with Host set to host when it
// isn't empty.
func loginGet(lp *LoginProxy, path, host string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, "http://"+lp.Addr()+path, nil)
	if err != nil {
		return nil, err
	}
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Proxy-Authorization", "Bearer "+testLoginToken)
	return http.DefaultClient.Do(req)
}

func TestLoginProxyInjectsAndStripsHeadersAndStreamsSSE(t *testing.T) {
	const (
		injectedBearer = "Bearer real-upstream-secret-token"
		injectedAPIKey = "sk-ant-real-secret-999"
		clientFakeAuth = "Bearer client-supplied-fake-token"
		clientFakeKey  = "sk-ant-fake-client-key"
	)

	var (
		gotAuth   string
		gotAPIKey string
		gotPath   string
		gotCount  int
	)
	chunk1Read := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("X-Api-Key")
		gotCount = len(r.Header.Values("Authorization"))
		gotPath = r.URL.Path

		if r.URL.Path == "/v1/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)
			fmt.Fprintf(w, "data: chunk-1\n\n")
			flusher.Flush()
			select {
			case <-chunk1Read:
			case <-time.After(5 * time.Second):
				t.Errorf("timed out waiting for client to read chunk-1")
				return
			}
			for i := 2; i <= 3; i++ {
				fmt.Fprintf(w, "data: chunk-%d\n\n", i)
				flusher.Flush()
			}
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	audit := &auditCollector{}
	lp, err := NewLoginProxy(LoginConfig{
		LaneID:    "lane-login-1",
		AuthToken: testLoginToken,
		Upstreams: []Upstream{{
			URL: upstream.URL,
			Headers: map[string]string{
				"Authorization": injectedBearer,
				"x-api-key":     injectedAPIKey,
			},
		}},
		allowHTTP:   true,
		Audit:       audit.record,
		AuditWriter: audit,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, upURL.Host)
		},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy: %v", err)
	}
	defer lp.Close()

	// 1. Streaming SSE request with spoofed client headers.
	req, _ := http.NewRequest(http.MethodPost, "http://"+lp.Addr()+"/v1/stream", strings.NewReader(`{"prompt":"hi"}`))
	req.Header.Set("Proxy-Authorization", "Bearer "+testLoginToken)
	req.Header.Set("Authorization", clientFakeAuth)
	req.Header.Add("x-api-key", clientFakeKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("stream request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	// Confirm headers were stripped and replaced cleanly.
	if gotAuth != injectedBearer || gotCount != 1 {
		t.Errorf("upstream Authorization = %q (count=%d), want %q (count=1)", gotAuth, gotCount, injectedBearer)
	}
	if gotAPIKey != injectedAPIKey {
		t.Errorf("upstream X-Api-Key = %q, want %q", gotAPIKey, injectedAPIKey)
	}
	if gotPath != "/v1/stream" {
		t.Errorf("upstream path = %q, want /v1/stream", gotPath)
	}

	// Confirm SSE chunks arrive incrementally without waiting for full body.
	scanner := bufio.NewScanner(resp.Body)
	var chunks []string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			chunks = append(chunks, line)
			if line == "data: chunk-1" {
				close(chunk1Read)
			}
		}
	}
	if len(chunks) != 3 {
		t.Fatalf("got %d SSE chunks %v, want 3", len(chunks), chunks)
	}

	// 2. Disallowed Host header must be rejected with 403 and never forward creds.
	badReq, _ := http.NewRequest(http.MethodGet, "http://"+lp.Addr()+"/v1/models", nil)
	badReq.Host = "evil.example.com"
	badReq.Header.Set("Proxy-Authorization", "Bearer "+testLoginToken)
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatalf("disallowed host request: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Errorf("disallowed host status = %d, want 403", badResp.StatusCode)
	}

	// 3. Audit log must never contain injected or client secret values.
	raw := audit.rawString()
	for _, secret := range []string{injectedBearer, injectedAPIKey, clientFakeAuth, clientFakeKey, testLoginToken, "real-upstream-secret", "sk-ant-real", "/v1/stream"} {
		if strings.Contains(raw, secret) {
			t.Errorf("login audit log leaked %q: %s", secret, raw)
		}
	}

	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) < 2 {
		t.Fatalf("got %d audit lines, want >= 2", len(lines))
	}
	var allowedOK, deniedOK bool
	for _, line := range lines {
		var ev AuditEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid JSON %q: %v", line, err)
		}
		if ev.Component != "login" {
			t.Errorf("component = %q, want login", ev.Component)
		}
		if ev.Allowed && ev.Status == http.StatusOK && ev.BytesOut > 0 {
			allowedOK = true
		}
		if !ev.Allowed && ev.Status == http.StatusForbidden && ev.Target == "evil.example.com:80" {
			deniedOK = true
		}
	}
	if !allowedOK || !deniedOK {
		t.Errorf("audit missing expected events (allowed=%v denied=%v): %s", allowedOK, deniedOK, raw)
	}
}

func TestLoginProxySSRFBlockedByDefault(t *testing.T) {
	lp, err := NewLoginProxy(LoginConfig{
		LaneID:    "lane-ssrf",
		AuthToken: testLoginToken,
		Upstreams: []Upstream{{
			URL:     "https://169.254.169.254",
			Headers: map[string]string{"Authorization": "Bearer top-secret"},
		}},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy: %v", err)
	}
	defer lp.Close()

	resp, err := loginGet(lp, "/latest/meta-data/", "")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

func TestLoginProxyJoinsBasePathAndQuery(t *testing.T) {
	var gotPath, gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	lp, err := NewLoginProxy(LoginConfig{
		AuthToken: testLoginToken,
		Upstreams: []Upstream{{URL: upstream.URL + "/prefix/v2?api-version=2026"}},
		allowHTTP: true,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, upURL.Host)
		},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy: %v", err)
	}
	defer lp.Close()

	resp, err := loginGet(lp, "/chat?foo=bar", "")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if gotPath != "/prefix/v2/chat" {
		t.Errorf("upstream path = %q, want /prefix/v2/chat", gotPath)
	}
	if gotQuery != "api-version=2026&foo=bar" {
		t.Errorf("upstream query = %q, want api-version=2026&foo=bar", gotQuery)
	}
}

func TestLoginProxySameHostDifferentPorts(t *testing.T) {
	up1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "from-up1")
	}))
	defer up1.Close()
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "from-up2")
	}))
	defer up2.Close()

	u1, _ := url.Parse(up1.URL)
	u2, _ := url.Parse(up2.URL)

	lp, err := NewLoginProxy(LoginConfig{
		AuthToken: testLoginToken,
		Upstreams: []Upstream{
			{URL: "http://api.example.test:8081"},
			{URL: "http://api.example.test:8082"},
		},
		allowHTTP: true,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			switch addr {
			case "api.example.test:8081":
				return d.DialContext(ctx, network, u1.Host)
			case "api.example.test:8082":
				return d.DialContext(ctx, network, u2.Host)
			default:
				return nil, fmt.Errorf("unexpected addr %s", addr)
			}
		},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy: %v", err)
	}
	defer lp.Close()

	for _, tc := range []struct {
		host string
		want string
	}{
		{"api.example.test:8081", "from-up1"},
		{"api.example.test:8082", "from-up2"},
	} {
		resp, err := loginGet(lp, "/ping", tc.host)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.host, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != tc.want {
			t.Errorf("host %s: status=%d body=%q, want 200 %q", tc.host, resp.StatusCode, string(body), tc.want)
		}
	}

	// Same host on an unlisted port must be denied.
	resp, err := loginGet(lp, "/ping", "api.example.test:9999")
	if err != nil {
		t.Fatalf("GET unlisted port: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("unlisted port status = %d, want 403", resp.StatusCode)
	}
}

func TestLoginProxyCloseWithOpenSSE(t *testing.T) {
	started := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		fmt.Fprintf(w, "data: open\n\n")
		flusher.Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	lp, err := NewLoginProxy(LoginConfig{
		AuthToken: testLoginToken,
		Upstreams: []Upstream{{URL: upstream.URL}},
		allowHTTP: true,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, upURL.Host)
		},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy: %v", err)
	}

	resp, err := loginGet(lp, "/stream", "")
	if err != nil {
		t.Fatalf("GET stream: %v", err)
	}
	defer resp.Body.Close()
	<-started

	closed := make(chan error, 1)
	go func() {
		closed <- lp.Close()
	}()
	select {
	case err := <-closed:
		if err != nil {
			t.Errorf("Close() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Close() hung with an open SSE stream")
	}
}

func TestLoginProxyRejectsUserinfoAndMatchesSelfHost(t *testing.T) {
	if _, err := NewLoginProxy(LoginConfig{
		AuthToken: testLoginToken,
		Upstreams: []Upstream{{URL: "https://user:pass@api.example.com"}},
	}); err == nil {
		t.Errorf("NewLoginProxy accepted upstream URL with userinfo, want error")
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "self-ok")
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	lp, err := NewLoginProxy(LoginConfig{
		AuthToken: testLoginToken,
		Upstreams: []Upstream{{URL: upstream.URL}},
		allowHTTP: true,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, upURL.Host)
		},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy: %v", err)
	}
	defer lp.Close()

	_, port, err := net.SplitHostPort(lp.Addr())
	if err != nil {
		t.Fatalf("SplitHostPort(%q): %v", lp.Addr(), err)
	}
	if !lp.isSelfHost("LOCALHOST:" + port) {
		t.Errorf("isSelfHost(LOCALHOST:%s) = false, want true", port)
	}
	unixLP := &LoginProxy{socketPath: "/tmp/test.sock"}
	if !unixLP.isSelfHost("LocalHost") || !unixLP.isSelfHost("UNIX") {
		t.Errorf("unix isSelfHost should match localhost and unix case-insensitively")
	}
}

func TestLoginProxySelectUpstreamPortlessHTTPSFallback(t *testing.T) {
	u, err := url.Parse("https://api.example.com")
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	lp := &LoginProxy{
		socketPath: "/tmp/test.sock",
		allowByHost: map[string]*upstreamTarget{
			"api.example.com:443": {url: u},
		},
	}

	// Portless Host falls back to port 443 when an https entry exists.
	req, _ := http.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Host = "api.example.com"
	got, denied := lp.selectUpstream(req)
	if got == nil || got.url != u || denied != "" {
		t.Errorf("portless Host: got=%v denied=%q, want %v \"\"", got, denied, u)
	}

	// Explicit port 80 does not fall back to 443.
	req80, _ := http.NewRequest(http.MethodGet, "/v1/models", nil)
	req80.Host = "api.example.com:80"
	got, denied = lp.selectUpstream(req80)
	if got != nil || denied != "api.example.com:80" {
		t.Errorf("explicit port 80: got=%v denied=%q, want nil api.example.com:80", got, denied)
	}

	// Unknown host is still denied.
	reqOther, _ := http.NewRequest(http.MethodGet, "/v1/models", nil)
	reqOther.Host = "other.example.com"
	got, denied = lp.selectUpstream(reqOther)
	if got != nil || denied != "other.example.com:80" {
		t.Errorf("unknown host: got=%v denied=%q, want nil other.example.com:80", got, denied)
	}
}

func TestLoginProxyHeadersGoOnlyToTheirUpstream(t *testing.T) {
	type seen struct{ auth, apiKey string }
	var mu sync.Mutex
	got := map[string]seen{}
	record := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got[name] = seen{r.Header.Get("Authorization"), r.Header.Get("X-Api-Key")}
			mu.Unlock()
		}
	}
	openai := httptest.NewServer(record("openai"))
	defer openai.Close()
	anthropic := httptest.NewServer(record("anthropic"))
	defer anthropic.Close()
	oURL, _ := url.Parse(openai.URL)
	aURL, _ := url.Parse(anthropic.URL)

	lp, err := NewLoginProxy(LoginConfig{
		AuthToken: testLoginToken,
		Upstreams: []Upstream{
			{URL: "http://api.openai.test", Headers: map[string]string{"Authorization": "Bearer OPENAI"}},
			{URL: "http://api.anthropic.test", Headers: map[string]string{"X-Api-Key": "ANTHROPIC"}},
		},
		allowHTTP: true,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			switch addr {
			case "api.openai.test:80":
				return d.DialContext(ctx, network, oURL.Host)
			case "api.anthropic.test:80":
				return d.DialContext(ctx, network, aURL.Host)
			}
			return nil, fmt.Errorf("unexpected addr %s", addr)
		},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy: %v", err)
	}
	defer lp.Close()

	for _, host := range []string{"api.openai.test", "api.anthropic.test"} {
		resp, err := loginGet(lp, "/v1/models", host)
		if err != nil {
			t.Fatalf("GET %s: %v", host, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d, want 200", host, resp.StatusCode)
		}
	}
	want := map[string]seen{
		"openai":    {auth: "Bearer OPENAI"},
		"anthropic": {apiKey: "ANTHROPIC"},
	}
	mu.Lock()
	defer mu.Unlock()
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s upstream got %+v, want %+v", name, got[name], w)
		}
	}
}

func TestLoginProxyClientAuth(t *testing.T) {
	if _, err := NewLoginProxy(LoginConfig{
		Upstreams: []Upstream{{URL: "https://api.example.com"}},
	}); err == nil {
		t.Errorf("NewLoginProxy accepted a TCP listener with no AuthToken, want error")
	}
	sock := filepath.Join(socketDir(t), "l.sock")
	unixLP, err := NewLoginProxy(LoginConfig{
		SocketPath: sock,
		Upstreams:  []Upstream{{URL: "https://api.example.com"}},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy on a socket with no AuthToken: %v", err)
	}
	unixLP.Close()

	var hits atomic.Int32
	var gotProxyAuth atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotProxyAuth.Store(r.Header.Get("Proxy-Authorization"))
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	audit := &auditCollector{}
	lp, err := NewLoginProxy(LoginConfig{
		AuthToken: testLoginToken,
		Upstreams: []Upstream{{URL: upstream.URL, Headers: map[string]string{"Authorization": "Bearer secret"}}},
		allowHTTP: true,
		Audit:     audit.record,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, upURL.Host)
		},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy: %v", err)
	}
	defer lp.Close()

	tests := []struct {
		name       string
		proxyAuth  string
		origin     string
		wantStatus int
		wantReason string
	}{
		{"no token", "", "", http.StatusUnauthorized, "auth_required"},
		{"wrong token", "Bearer nope", "", http.StatusUnauthorized, "auth_required"},
		{"browser origin", "Bearer " + testLoginToken, "https://evil.example", http.StatusForbidden, "origin_denied"},
		{"null origin", "Bearer " + testLoginToken, "null", http.StatusForbidden, "origin_denied"},
	}
	for _, tc := range tests {
		req, _ := http.NewRequest(http.MethodPost, "http://"+lp.Addr()+"/v1/messages", strings.NewReader("{}"))
		if tc.proxyAuth != "" {
			req.Header.Set("Proxy-Authorization", tc.proxyAuth)
		}
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.wantStatus {
			t.Errorf("%s: status %d, want %d", tc.name, resp.StatusCode, tc.wantStatus)
		}
		events := audit.snapshot()
		if last := events[len(events)-1]; last.Allowed || last.Reason != tc.wantReason {
			t.Errorf("%s: audit %+v, want denied %s", tc.name, last, tc.wantReason)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("upstream got %d requests from unauthenticated or browser clients, want 0", n)
	}

	resp, err := loginGet(lp, "/v1/models", "")
	if err != nil {
		t.Fatalf("authenticated GET: %v", err)
	}
	resp.Body.Close()
	if n := hits.Load(); resp.StatusCode != http.StatusOK || n != 1 {
		t.Errorf("authenticated GET: status %d hits %d, want 200 and 1", resp.StatusCode, n)
	}
	if got := gotProxyAuth.Load(); got != "" {
		t.Errorf("upstream got the proxy token in Proxy-Authorization %q", got)
	}
}

func TestNewLoginProxyRejectsBadUpstreams(t *testing.T) {
	tests := []struct {
		name string
		cfg  LoginConfig
	}{
		{"plain http upstream", LoginConfig{
			Upstreams: []Upstream{{URL: "http://api.example.com"}},
		}},
		{"plain http default", LoginConfig{
			Upstreams:       []Upstream{{URL: "https://api.example.com"}},
			DefaultUpstream: "http://api.example.com:443",
		}},
		{"duplicate host and port", LoginConfig{
			Upstreams: []Upstream{
				{URL: "https://api.example.com/v1", Headers: map[string]string{"X-Api-Key": "a"}},
				{URL: "https://API.example.com:443/v2", Headers: map[string]string{"X-Api-Key": "b"}},
			},
		}},
	}
	for _, tc := range tests {
		tc.cfg.AuthToken = testLoginToken
		lp, err := NewLoginProxy(tc.cfg)
		if err == nil {
			lp.Close()
			t.Errorf("%s: NewLoginProxy succeeded, want error", tc.name)
		}
	}

	// The same host on two ports is still two upstreams.
	lp, err := NewLoginProxy(LoginConfig{
		AuthToken: testLoginToken,
		Upstreams: []Upstream{{URL: "https://api.example.com"}, {URL: "https://api.example.com:8443"}},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy with one host on two ports: %v", err)
	}
	defer lp.Close()

	// The login dialer's port list is exactly the upstreams' ports. The port
	// check runs before DNS, so a cancelled context keeps this offline.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		port       string
		wantDenied bool
	}{{"443", false}, {"8443", false}, {"22", true}, {"80", true}} {
		_, err := lp.transport.DialContext(ctx, "tcp", "api.example.com:"+tc.port)
		if denied := errors.Is(err, ErrPortDenied); denied != tc.wantDenied {
			t.Errorf("dial port %s: err %v, want port denied %v", tc.port, err, tc.wantDenied)
		}
	}
}
