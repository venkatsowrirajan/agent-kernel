package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type auditCollector struct {
	mu     sync.Mutex
	events []AuditEvent
	raw    bytes.Buffer
}

func (c *auditCollector) record(e AuditEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}

func (c *auditCollector) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.raw.Write(p)
}

func (c *auditCollector) snapshot() []AuditEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]AuditEvent, len(c.events))
	copy(out, c.events)
	return out
}

func (c *auditCollector) rawString() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.raw.String()
}

// testProxyDialer bypasses SSRF strictly inside tests so local httptest servers
// can be reached through the real Policy allowlist and proxy code path.
func testAllowDialer(targetAddr string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, targetAddr)
	}
}

func TestProxyHTTPForwardAllowedAndDenied(t *testing.T) {
	const secretToken = "super-secret-proxy-token-123"
	const reqSecretHeader = "Bearer super-secret-upstream-jwt"
	const payload = "hello from allowed upstream"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Errorf("upstream received Proxy-Authorization header")
		}
		_, _ = io.WriteString(w, payload)
	}))
	defer upstream.Close()

	upURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}

	audit := &auditCollector{}
	policy, err := NewPolicy(PolicyConfig{
		Allow: []string{"allowed.example.test"},
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}

	p, err := NewProxy(Config{
		LaneID:      "lane-test-1",
		Policy:      policy,
		AuthToken:   secretToken,
		Audit:       audit.record,
		AuditWriter: audit,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, netip.Addr, error) {
			conn, err := testAllowDialer(upURL.Host)(ctx, network, addr)
			return conn, netip.MustParseAddr("93.184.216.34"), err
		},
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer p.Close()

	proxyURL, err := url.Parse("http://" + p.Addr())
	if err != nil {
		t.Fatalf("parse proxy URL: %v", err)
	}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
		},
		Timeout: 5 * time.Second,
	}

	// 1. Missing auth -> 407.
	req, _ := http.NewRequest(http.MethodGet, "http://allowed.example.test/secret-path?key=abc", nil)
	req.Header.Set("Authorization", reqSecretHeader)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unauthenticated request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusProxyAuthRequired {
		t.Errorf("unauthenticated status = %d, want 407", resp.StatusCode)
	}

	// 2. Valid Bearer auth to allowed host -> 200.
	req, _ = http.NewRequest(http.MethodGet, "http://allowed.example.test/secret-path?key=abc", nil)
	req.Header.Set("Proxy-Authorization", "Bearer "+secretToken)
	req.Header.Set("Authorization", reqSecretHeader)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("allowed request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("allowed status = %d, want 200", resp.StatusCode)
	}
	if string(body) != payload {
		t.Errorf("body = %q, want %q", string(body), payload)
	}

	// 3. Valid Basic auth to disallowed host -> 403.
	req, _ = http.NewRequest(http.MethodGet, "http://denied.example.test/foo", nil)
	req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("lane:"+secretToken)))
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("denied request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("denied status = %d, want 403", resp.StatusCode)
	}

	// Verify audit events and zero secret leakage.
	events := audit.snapshot()
	if len(events) < 3 {
		t.Fatalf("got %d audit events, want at least 3", len(events))
	}
	raw := audit.rawString()
	for _, secret := range []string{secretToken, reqSecretHeader, "secret-path", "key=abc", payload} {
		if strings.Contains(raw, secret) {
			t.Errorf("audit log leaked %q: %s", secret, raw)
		}
	}

	// Ensure JSON lines are valid and carry lane_id and target.
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	var foundAllowed, foundDenied bool
	for _, line := range lines {
		var ev AuditEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid audit JSON %q: %v", line, err)
		}
		if ev.LaneID != "lane-test-1" {
			t.Errorf("audit lane_id = %q, want lane-test-1", ev.LaneID)
		}
		if ev.Target == "allowed.example.test:80" && ev.Allowed && ev.BytesOut >= int64(len(payload)) {
			foundAllowed = true
		}
		if ev.Target == "denied.example.test:80" && !ev.Allowed && ev.Status == http.StatusForbidden {
			foundDenied = true
		}
	}
	if !foundAllowed {
		t.Errorf("missing allowed audit event in %s", raw)
	}
	if !foundDenied {
		t.Errorf("missing denied audit event in %s", raw)
	}
}

func TestProxyCONNECTTunnelAndSSRF(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "tunneled-ok")
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	audit := &auditCollector{}
	policy, err := NewPolicy(PolicyConfig{
		Allow: []string{"secure.example.test"},
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}

	p, err := NewProxy(Config{
		LaneID:    "lane-connect",
		Policy:    policy,
		AuthToken: "tok-connect",
		Audit:     audit.record,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, netip.Addr, error) {
			if err := policy.CheckHost(strings.Split(addr, ":")[0]); err != nil {
				return nil, netip.Addr{}, err
			}
			conn, err := testAllowDialer(upURL.Host)(ctx, network, addr)
			return conn, netip.MustParseAddr("93.184.216.34"), err
		},
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer p.Close()

	// Dial through CONNECT tunnel manually so TLS verifies directly against upstream (no MITM).
	conn, err := net.DialTimeout("tcp", p.Addr(), 5*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()

	_, err = io.WriteString(conn, "CONNECT secure.example.test:443 HTTP/1.1\r\nHost: secure.example.test:443\r\nProxy-Authorization: Bearer tok-connect\r\n\r\n")
	if err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status = %d, want 200", resp.StatusCode)
	}

	tlsConn := tls.Client(conn, &tls.Config{
		InsecureSkipVerify: true, // httptest self-signed cert
		ServerName:         "127.0.0.1",
	})
	if err := tlsConn.Handshake(); err != nil {
		t.Fatalf("TLS handshake over tunnel: %v", err)
	}
	_, _ = io.WriteString(tlsConn, "GET / HTTP/1.1\r\nHost: secure.example.test\r\nConnection: close\r\n\r\n")
	rawResp, err := http.ReadResponse(bufio.NewReader(tlsConn), nil)
	if err != nil {
		_ = tlsConn.Close()
		t.Fatalf("read HTTP over TLS tunnel: %v", err)
	}
	b, _ := io.ReadAll(rawResp.Body)
	rawResp.Body.Close()
	_ = tlsConn.Close()
	if string(b) != "tunneled-ok" {
		t.Errorf("manual TLS tunnel body = %q, want tunneled-ok", string(b))
	}

	// Repeat with standard http.Client + ProxyURL over TLS to verify end-to-end.
	proxyURL, _ := url.Parse("http://lane:tok-connect@" + p.Addr())
	tlsClient := &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
		Timeout: 5 * time.Second,
	}
	r2, err := tlsClient.Get("https://secure.example.test/hello")
	if err != nil {
		t.Fatalf("HTTPS GET via CONNECT: %v", err)
	}
	got, _ := io.ReadAll(r2.Body)
	r2.Body.Close()
	if string(got) != "tunneled-ok" {
		t.Errorf("got %q, want tunneled-ok", string(got))
	}

	// SSRF-blocked CONNECT without dialOverride.
	ssrfPolicy, _ := NewPolicy(PolicyConfig{Allow: []string{"169.254.169.254"}})
	p2, err := NewProxy(Config{
		LaneID:    "lane-ssrf",
		Policy:    ssrfPolicy,
		AuthToken: "tok-ssrf",
	})
	if err != nil {
		t.Fatalf("NewProxy ssrf: %v", err)
	}
	defer p2.Close()

	c2, err := net.DialTimeout("tcp", p2.Addr(), 5*time.Second)
	if err != nil {
		t.Fatalf("dial p2: %v", err)
	}
	defer c2.Close()
	_, _ = io.WriteString(c2, "CONNECT 169.254.169.254:443 HTTP/1.1\r\nHost: 169.254.169.254:443\r\nProxy-Authorization: Bearer tok-ssrf\r\n\r\n")
	resp2, err := http.ReadResponse(bufio.NewReader(c2), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read SSRF CONNECT response: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("SSRF CONNECT status = %d, want 403", resp2.StatusCode)
	}
}

// socketDir returns a fresh 0700 dir for a Unix socket. It sits under /tmp
// rather than t.TempDir, because a socket path holds only about 104 bytes
// and a lane's TMPDIR can be long enough to break the bind.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "eg-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestProxyUnixSocket(t *testing.T) {
	dir := socketDir(t)
	sockPath := filepath.Join(dir, "e.sock")
	policy, err := NewPolicy(PolicyConfig{Allow: []string{"example.com"}})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	p, err := NewProxy(Config{
		LaneID:     "lane-unix",
		SocketPath: sockPath,
		Policy:     policy,
	})
	if err != nil {
		t.Fatalf("NewProxy unix: %v", err)
	}
	defer p.Close()

	if p.SocketPath() != sockPath {
		t.Fatalf("SocketPath = %q, want %q", p.SocketPath(), sockPath)
	}
	if dirInfo, err := os.Stat(dir); err != nil {
		t.Fatalf("stat socket dir: %v", err)
	} else if dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("socket dir mode = %o, want 0700", dirInfo.Mode().Perm())
	}
	if sockInfo, err := os.Stat(sockPath); err != nil {
		t.Fatalf("stat socket: %v", err)
	} else if sockInfo.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %o, want 0600", sockInfo.Mode().Perm())
	}

	conn, err := net.DialTimeout("unix", sockPath, 5*time.Second)
	if err != nil {
		t.Fatalf("dial unix socket: %v", err)
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "GET http://blocked.invalid/ HTTP/1.1\r\nHost: blocked.invalid\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read response over unix socket: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

func TestProxyUnixSocketRejectsOpenParentDir(t *testing.T) {
	dir := socketDir(t)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("Chmod: %v", err)
	}

	policy, err := NewPolicy(PolicyConfig{Allow: []string{"example.com"}})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	_, err = NewProxy(Config{
		SocketPath: filepath.Join(dir, "e.sock"),
		Policy:     policy,
	})
	if err == nil {
		t.Fatalf("NewProxy accepted 0755 socket parent dir, want error")
	}
	if !strings.Contains(err.Error(), "0700") {
		t.Errorf("error = %q, want mention of 0700 directory", err.Error())
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("dir mode changed to %o, want unchanged 0755", info.Mode().Perm())
	}

	// Symlink parent directory must also be rejected.
	linkDir := filepath.Join(dir, "link")
	realDir := filepath.Join(dir, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	_, err = NewProxy(Config{
		SocketPath: filepath.Join(linkDir, "e.sock"),
		Policy:     policy,
	})
	if err == nil {
		t.Fatalf("NewProxy accepted symlink socket parent dir, want error")
	}
}

func TestProxyCloseWithOpenHTTPStream(t *testing.T) {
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

	policy, err := NewPolicy(PolicyConfig{Allow: []string{"stream.example.test"}})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	p, err := NewProxy(Config{
		Policy:    policy,
		AuthToken: "tok-stream",
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, netip.Addr, error) {
			conn, err := testAllowDialer(upURL.Host)(ctx, network, addr)
			return conn, netip.MustParseAddr("93.184.216.34"), err
		},
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}

	proxyURL, _ := url.Parse("http://lane:tok-stream@" + p.Addr())
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
	}
	resp, err := client.Get("http://stream.example.test/stream")
	if err != nil {
		t.Fatalf("GET stream: %v", err)
	}
	defer resp.Body.Close()
	<-started

	closed := make(chan error, 1)
	go func() {
		closed <- p.Close()
	}()
	select {
	case err := <-closed:
		if err != nil {
			t.Errorf("Close() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Close() hung with an open HTTP stream")
	}
}

func TestNewProxyRequiresAuthOnTCP(t *testing.T) {
	policy, err := NewPolicy(PolicyConfig{Allow: []string{"example.com"}})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	if p, err := NewProxy(Config{Policy: policy}); err == nil {
		p.Close()
		t.Fatalf("NewProxy accepted a TCP listener with no AuthToken, want error")
	}
	p, err := NewProxy(Config{Policy: policy, SocketPath: filepath.Join(socketDir(t), "e.sock")})
	if err != nil {
		t.Fatalf("NewProxy on a socket with no AuthToken: %v", err)
	}
	p.Close()
}

func TestProxySocketPathReplacesOnlyStaleSockets(t *testing.T) {
	dir := socketDir(t)
	policy, err := NewPolicy(PolicyConfig{Allow: []string{"example.com"}})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}

	file := filepath.Join(dir, "file.sock")
	if err := os.WriteFile(file, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if p, err := NewProxy(Config{Policy: policy, SocketPath: file}); err == nil {
		p.Close()
		t.Errorf("NewProxy replaced a regular file at SocketPath, want error")
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "keep me" {
		t.Errorf("regular file at SocketPath = %q, %v, want it kept", b, err)
	}

	stale := filepath.Join(dir, "stale.sock")
	ln, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatalf("listen stale socket: %v", err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	p, err := NewProxy(Config{Policy: policy, SocketPath: stale})
	if err != nil {
		t.Fatalf("NewProxy over a stale socket: %v", err)
	}
	p.Close()
}

// connectVia sends CONNECT target through the proxy at addr and returns the
// open conn and the response status.
func connectVia(t *testing.T, addr, target, token string) (net.Conn, *bufio.Reader, int) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Bearer %s\r\n\r\n", target, target, token)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read CONNECT %s response: %v", target, err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
	}
	return conn, br, resp.StatusCode
}

func TestProxyPortPolicy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	var mu sync.Mutex
	var dialed []string
	policy, err := NewPolicy(PolicyConfig{
		Allow: []string{"github.com"},
		LookupAddr: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
		},
		DialRaw: func(ctx context.Context, network, addr string) (net.Conn, error) {
			mu.Lock()
			dialed = append(dialed, addr)
			mu.Unlock()
			var d net.Dialer
			return d.DialContext(ctx, network, upURL.Host)
		},
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	audit := &auditCollector{}
	p, err := NewProxy(Config{Policy: policy, AuthToken: "tok-ports", Audit: audit.record})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer p.Close()

	for _, port := range []string{"22", "25", "6379", "80"} {
		_, _, status := connectVia(t, p.Addr(), "github.com:"+port, "tok-ports")
		if status != http.StatusForbidden {
			t.Errorf("CONNECT github.com:%s status = %d, want 403", port, status)
		}
	}
	if _, _, status := connectVia(t, p.Addr(), "github.com:443", "tok-ports"); status != http.StatusOK {
		t.Errorf("CONNECT github.com:443 status = %d, want 200", status)
	}

	proxyURL, _ := url.Parse("http://lane:tok-ports@" + p.Addr())
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}, Timeout: 5 * time.Second}
	for _, tc := range []struct {
		url  string
		want int
	}{
		{"http://github.com/", http.StatusOK},
		{"http://github.com:443/", http.StatusOK},
		{"http://github.com:8080/", http.StatusForbidden},
		{"http://github.com:22/", http.StatusForbidden},
	} {
		resp, err := client.Get(tc.url)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.url, err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("GET %s status = %d, want %d", tc.url, resp.StatusCode, tc.want)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"140.82.112.3:443", "140.82.112.3:80", "140.82.112.3:443"}
	if strings.Join(dialed, " ") != strings.Join(want, " ") {
		t.Errorf("dialed %v, want only %v", dialed, want)
	}
	var portDenied int
	for _, ev := range audit.snapshot() {
		if ev.Reason == "port_denied" {
			portDenied++
		}
	}
	if portDenied != 6 {
		t.Errorf("got %d port_denied audit events, want 6", portDenied)
	}
}

func TestProxyCONNECTAuditsOpenAndClosesHalfClosedTunnel(t *testing.T) {
	// The upstream writes a greeting and closes. The client never writes or
	// closes, so only the half-close idle deadline can end the tunnel.
	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	defer upLn.Close()
	go func() {
		for {
			c, err := upLn.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, "hi")
			c.Close()
		}
	}()

	policy, err := NewPolicy(PolicyConfig{Allow: []string{"tunnel.example.test"}})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	audit := &auditCollector{}
	p, err := NewProxy(Config{
		Policy:        policy,
		AuthToken:     "tok-tunnel",
		Audit:         audit.record,
		halfCloseIdle: 50 * time.Millisecond,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, netip.Addr, error) {
			conn, err := testAllowDialer(upLn.Addr().String())(ctx, network, addr)
			return conn, netip.MustParseAddr("93.184.216.34"), err
		},
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer p.Close()

	reasons := func() []string {
		var out []string
		for _, ev := range audit.snapshot() {
			out = append(out, ev.Reason)
		}
		return out
	}

	_, br, status := connectVia(t, p.Addr(), "tunnel.example.test:443", "tok-tunnel")
	if status != http.StatusOK {
		t.Fatalf("CONNECT status = %d, want 200", status)
	}
	// The open event is emitted before the 200 is written.
	if got := reasons(); len(got) != 1 || got[0] != "tunnel_open" {
		t.Fatalf("audit reasons after CONNECT = %v, want [tunnel_open]", got)
	}
	if b, _ := io.ReadAll(br); string(b) != "hi" {
		t.Errorf("tunnel read %q, want hi", b)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := reasons(); len(got) == 2 {
			ev := audit.snapshot()[1]
			if ev.Reason != "tunnel_closed" || !ev.Allowed || ev.BytesOut != 2 {
				t.Errorf("close event = %+v, want allowed tunnel_closed with 2 bytes out", ev)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("half-closed tunnel still open after 5s, audit reasons %v", reasons())
}

func TestProxyCONNECTHalfClosedTunnelKeepsSlowStream(t *testing.T) {
	// The client half-closes right away. The upstream keeps streaming a chunk
	// every 40ms for well past the 100ms idle deadline, so each read has to
	// push the deadline out again or the tunnel is cut mid-stream.
	const chunks = 10
	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	defer upLn.Close()
	go func() {
		c, err := upLn.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		for i := 0; i < chunks; i++ {
			if _, err := fmt.Fprintf(c, "chunk-%d;", i); err != nil {
				return
			}
			time.Sleep(40 * time.Millisecond)
		}
	}()

	policy, err := NewPolicy(PolicyConfig{Allow: []string{"stream.example.test"}})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	p, err := NewProxy(Config{
		Policy:        policy,
		AuthToken:     "tok-slow",
		halfCloseIdle: 100 * time.Millisecond,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, netip.Addr, error) {
			conn, err := testAllowDialer(upLn.Addr().String())(ctx, network, addr)
			return conn, netip.MustParseAddr("93.184.216.34"), err
		},
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer p.Close()

	conn, br, status := connectVia(t, p.Addr(), "stream.example.test:443", "tok-slow")
	if status != http.StatusOK {
		t.Fatalf("CONNECT status = %d, want 200", status)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, _ := io.ReadAll(br)
	var want strings.Builder
	for i := 0; i < chunks; i++ {
		fmt.Fprintf(&want, "chunk-%d;", i)
	}
	if string(got) != want.String() {
		t.Errorf("half-closed tunnel delivered %q, want %q", got, want.String())
	}
}

func TestProxyCONNECTDuringCloseAuditsTunnelClosed(t *testing.T) {
	// Hold the upstream dial until Close has marked the proxy closed, so the
	// handler emits tunnel_open and then finds it can't track the tunnel.
	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	defer upLn.Close()

	dialing := make(chan struct{})
	release := make(chan struct{})
	policy, err := NewPolicy(PolicyConfig{Allow: []string{"late.example.test"}})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	audit := &auditCollector{}
	p, err := NewProxy(Config{
		Policy:    policy,
		AuthToken: "tok-late",
		Audit:     audit.record,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, netip.Addr, error) {
			close(dialing)
			<-release
			conn, err := testAllowDialer(upLn.Addr().String())(context.Background(), network, addr)
			return conn, netip.MustParseAddr("93.184.216.34"), err
		},
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}

	conn, err := net.DialTimeout("tcp", p.Addr(), 5*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT late.example.test:443 HTTP/1.1\r\nHost: late.example.test:443\r\nProxy-Authorization: Bearer tok-late\r\n\r\n")
	<-dialing

	closed := make(chan error, 1)
	go func() { closed <- p.Close() }()
	for deadline := time.Now().Add(5 * time.Second); ; {
		p.mu.Lock()
		isClosed := p.closed
		p.mu.Unlock()
		if isClosed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Close never marked the proxy closed")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatalf("Close hung")
	}

	var reasons []string
	for _, ev := range audit.snapshot() {
		reasons = append(reasons, ev.Reason)
	}
	if strings.Join(reasons, " ") != "tunnel_open tunnel_closed" {
		t.Errorf("audit reasons = %v, want [tunnel_open tunnel_closed]", reasons)
	}
}
