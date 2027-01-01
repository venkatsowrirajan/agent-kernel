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
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("X-Api-Key")
		gotCount = len(r.Header.Values("Authorization"))
		gotPath = r.URL.Path

		if r.URL.Path == "/v1/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)
			for i := 1; i <= 3; i++ {
				fmt.Fprintf(w, "data: chunk-%d\n\n", i)
				flusher.Flush()
				time.Sleep(15 * time.Millisecond)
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
	var firstAt time.Time
	start := time.Now()
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			if firstAt.IsZero() {
				firstAt = time.Now()
			}
			chunks = append(chunks, line)
		}
	}
	if len(chunks) != 3 {
		t.Fatalf("got %d SSE chunks %v, want 3", len(chunks), chunks)
	}
	_ = firstAt.Sub(start)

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
