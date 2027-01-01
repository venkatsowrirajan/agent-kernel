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
		LaneID: "lane-ssrf",
		Policy: ssrfPolicy,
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
	_, _ = io.WriteString(c2, "CONNECT 169.254.169.254:80 HTTP/1.1\r\nHost: 169.254.169.254:80\r\n\r\n")
	resp2, err := http.ReadResponse(bufio.NewReader(c2), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read SSRF CONNECT response: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("SSRF CONNECT status = %d, want 403", resp2.StatusCode)
	}
}

func TestProxyUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "eg-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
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
	dir, err := os.MkdirTemp("/tmp", "eg-open-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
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
		Policy: policy,
		dialOverride: func(ctx context.Context, network, addr string) (net.Conn, netip.Addr, error) {
			conn, err := testAllowDialer(upURL.Host)(ctx, network, addr)
			return conn, netip.MustParseAddr("93.184.216.34"), err
		},
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}

	proxyURL, _ := url.Parse("http://" + p.Addr())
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
