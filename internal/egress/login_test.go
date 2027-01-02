package egress

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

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
		Upstreams: []string{upstream.URL},
		InjectHeaders: map[string]string{
			"Authorization": injectedBearer,
			"x-api-key":     injectedAPIKey,
		},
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
	for _, secret := range []string{injectedBearer, injectedAPIKey, clientFakeAuth, clientFakeKey, "real-upstream-secret", "sk-ant-real", "/v1/stream"} {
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
		LaneID:        "lane-ssrf",
		Upstreams:     []string{"http://169.254.169.254"},
		InjectHeaders: map[string]string{"Authorization": "Bearer top-secret"},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy: %v", err)
	}
	defer lp.Close()

	resp, err := http.Get("http://" + lp.Addr() + "/latest/meta-data/")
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
		Upstreams: []string{upstream.URL + "/prefix/v2?api-version=2026"},
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, upURL.Host)
		},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy: %v", err)
	}
	defer lp.Close()

	resp, err := http.Get("http://" + lp.Addr() + "/chat?foo=bar")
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
		Upstreams: []string{
			"http://api.example.test:8081",
			"http://api.example.test:8082",
		},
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
		req, _ := http.NewRequest(http.MethodGet, "http://"+lp.Addr()+"/ping", nil)
		req.Host = tc.host
		resp, err := http.DefaultClient.Do(req)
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
	req, _ := http.NewRequest(http.MethodGet, "http://"+lp.Addr()+"/ping", nil)
	req.Host = "api.example.test:9999"
	resp, err := http.DefaultClient.Do(req)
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
		Upstreams: []string{upstream.URL},
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, upURL.Host)
		},
	})
	if err != nil {
		t.Fatalf("NewLoginProxy: %v", err)
	}

	resp, err := http.Get("http://" + lp.Addr() + "/stream")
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
		Upstreams: []string{"https://user:pass@api.example.com"},
	}); err == nil {
		t.Errorf("NewLoginProxy accepted upstream URL with userinfo, want error")
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "self-ok")
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	lp, err := NewLoginProxy(LoginConfig{
		Upstreams: []string{upstream.URL},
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
		allowByHost: map[string]*url.URL{
			"api.example.com:443": u,
		},
	}

	// Portless Host falls back to port 443 when an https entry exists.
	req, _ := http.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Host = "api.example.com"
	got, denied := lp.selectUpstream(req)
	if got != u || denied != "" {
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
