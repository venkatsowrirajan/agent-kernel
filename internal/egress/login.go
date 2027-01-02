package egress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Upstream is one model API the login proxy may reach, with the credentials
// that go to it and nowhere else.
type Upstream struct {
	// URL is the upstream API base URL. It must use https.
	URL string
	// Headers are set on every request sent to this upstream. Any
	// client-supplied copy of these header names is stripped first.
	Headers map[string]string
}

// LoginConfig configures a credential-injecting reverse proxy for model APIs.
type LoginConfig struct {
	// LaneID is included in audit records.
	LaneID string
	// ListenAddr specifies the TCP address to bind. Defaults to "127.0.0.1:0".
	// Ignored when SocketPath is set. A TCP listener needs AuthToken.
	ListenAddr string
	// SocketPath binds a Unix domain socket instead of a TCP listener.
	SocketPath string
	// AuthToken, when non-empty, requires Proxy-Authorization with a matching
	// Bearer token or Basic password (compared in constant time). It is
	// required unless SocketPath is set, since any local process can reach a
	// TCP loopback port.
	AuthToken string
	// Upstreams is the explicit allowlist of upstream APIs. Credentials are
	// never sent to any host outside this list, and each upstream's Headers
	// go only to that upstream. Two upstreams may not share a host and port.
	Upstreams []Upstream
	// DefaultUpstream selects which allowlisted upstream URL is used when a
	// request arrives addressed to the proxy's own listener. Defaults to
	// Upstreams[0].
	DefaultUpstream string
	// Audit receives structured audit events.
	Audit func(AuditEvent)
	// AuditWriter receives one JSON line per audit event (optional).
	AuditWriter io.Writer
	// ReadHeaderTimeout sets http.Server.ReadHeaderTimeout (default 10s).
	ReadHeaderTimeout time.Duration
	// IdleTimeout sets http.Server.IdleTimeout (default 60s).
	IdleTimeout time.Duration

	// dialOverride replaces Policy.DialContext for in-process tests only.
	dialOverride func(ctx context.Context, network, addr string) (net.Conn, error)
	// allowHTTP lets in-process tests use plain http upstreams such as
	// httptest.NewServer. Production upstreams must use https, so injected
	// credentials never travel in cleartext.
	allowHTTP bool
}

// upstreamTarget is a parsed Upstream.
type upstreamTarget struct {
	url     *url.URL
	headers map[string]string
}

// LoginProxy is a credential-injecting reverse proxy that enforces an explicit
// upstream allowlist and SSRF guard, streams responses without buffering, and
// redacts secret header values from audit logs.
type LoginProxy struct {
	laneID        string
	audit         auditSink
	ln            net.Listener
	socketPath    string
	server        *http.Server
	transport     *http.Transport
	authToken     string
	defaultTarget *upstreamTarget
	allowByHost   map[string]*upstreamTarget
	cancelBase    context.CancelFunc

	mu        sync.Mutex
	closed    bool
	serveDone chan struct{}
}

// NewLoginProxy validates cfg and starts a LoginProxy.
func NewLoginProxy(cfg LoginConfig) (*LoginProxy, error) {
	if len(cfg.Upstreams) == 0 {
		return nil, errors.New("at least one upstream URL is required")
	}
	if cfg.SocketPath == "" && cfg.AuthToken == "" {
		return nil, errors.New("a TCP login proxy needs an AuthToken; set AuthToken or use SocketPath")
	}

	allowByHost := make(map[string]*upstreamTarget, len(cfg.Upstreams))
	allowHosts := make([]string, 0, len(cfg.Upstreams))
	var ports []uint16
	seenHosts := make(map[string]struct{}, len(cfg.Upstreams))
	seenPorts := make(map[uint16]struct{}, len(cfg.Upstreams))
	var first *upstreamTarget
	for _, up := range cfg.Upstreams {
		u, err := parseUpstreamURL(up.URL, cfg.allowHTTP)
		if err != nil {
			return nil, fmt.Errorf("invalid upstream %q: %w", up.URL, err)
		}
		normHost, portStr, key := normalizeHostPort(u.Host, defaultPortForScheme(u.Scheme))
		if _, dup := allowByHost[key]; dup {
			return nil, fmt.Errorf("invalid upstream %q: another upstream already uses %s", up.URL, key)
		}
		port, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || port == 0 {
			return nil, fmt.Errorf("invalid upstream %q: bad port %q", up.URL, portStr)
		}
		t := &upstreamTarget{url: u, headers: canonicalHeaders(up.Headers)}
		allowByHost[key] = t
		if _, ok := seenHosts[normHost]; !ok {
			seenHosts[normHost] = struct{}{}
			allowHosts = append(allowHosts, normHost)
		}
		if _, ok := seenPorts[uint16(port)]; !ok {
			seenPorts[uint16(port)] = struct{}{}
			ports = append(ports, uint16(port))
		}
		if first == nil {
			first = t
		}
	}

	defaultTarget := first
	if cfg.DefaultUpstream != "" {
		u, err := parseUpstreamURL(cfg.DefaultUpstream, cfg.allowHTTP)
		if err != nil {
			return nil, fmt.Errorf("invalid default upstream %q: %w", cfg.DefaultUpstream, err)
		}
		_, _, key := normalizeHostPort(u.Host, defaultPortForScheme(u.Scheme))
		t, ok := allowByHost[key]
		if !ok {
			return nil, fmt.Errorf("default upstream %q is not in Upstreams allowlist", cfg.DefaultUpstream)
		}
		defaultTarget = t
	}

	// The login transport dials only the listed upstreams, so the port
	// policy is exactly their ports.
	policy, err := NewPolicy(PolicyConfig{Allow: allowHosts, Ports: PortPolicy{Connect: ports}})
	if err != nil {
		return nil, err
	}

	ln, socketPath, err := listen(cfg.ListenAddr, cfg.SocketPath)
	if err != nil {
		return nil, err
	}

	dialCtx := policy.DialContext
	if cfg.dialOverride != nil {
		dialCtx = cfg.dialOverride
	}

	readHeaderTimeout := cfg.ReadHeaderTimeout
	if readHeaderTimeout <= 0 {
		readHeaderTimeout = 10 * time.Second
	}
	idleTimeout := cfg.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = 60 * time.Second
	}

	baseCtx, cancelBase := context.WithCancel(context.Background())

	lp := &LoginProxy{
		laneID:        cfg.LaneID,
		audit:         auditSink{fn: cfg.Audit, w: cfg.AuditWriter},
		ln:            ln,
		socketPath:    socketPath,
		authToken:     cfg.AuthToken,
		defaultTarget: defaultTarget,
		allowByHost:   allowByHost,
		cancelBase:    cancelBase,
		serveDone:     make(chan struct{}),
	}
	lp.transport = &http.Transport{
		Proxy:                 nil,
		DialContext:           dialCtx,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConnsPerHost:   4,
	}
	lp.server = &http.Server{
		Handler:           lp,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
	}

	go func() {
		defer close(lp.serveDone)
		_ = lp.server.Serve(ln)
	}()
	return lp, nil
}

// Addr returns the listener address (host:port for TCP, socket path for Unix).
func (lp *LoginProxy) Addr() string {
	return lp.ln.Addr().String()
}

// SocketPath returns the Unix socket path, or empty for a TCP listener.
func (lp *LoginProxy) SocketPath() string {
	return lp.socketPath
}

// Close shuts down the listener and removes any Unix socket file.
func (lp *LoginProxy) Close() error {
	lp.mu.Lock()
	if lp.closed {
		lp.mu.Unlock()
		return nil
	}
	lp.closed = true
	lp.mu.Unlock()

	lp.cancelBase()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := lp.server.Shutdown(ctx)
	if err != nil {
		_ = lp.server.Close()
	}
	lp.transport.CloseIdleConnections()
	<-lp.serveDone
	if lp.socketPath != "" {
		_ = os.Remove(lp.socketPath)
	}
	return err
}

func (lp *LoginProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	deny := func(target, reason string, code int) {
		http.Error(w, http.StatusText(code), code)
		lp.audit.emit(AuditEvent{
			Time:      time.Now().UTC(),
			LaneID:    lp.laneID,
			Component: "login",
			Method:    r.Method,
			Target:    target,
			Allowed:   false,
			Reason:    reason,
			Status:    code,
		})
	}
	// Model API clients never send Origin. A browser always does on a
	// cross-origin POST, so a web page can't spend the lane's credentials.
	if len(r.Header.Values("Origin")) > 0 {
		deny(r.Host, "origin_denied", http.StatusForbidden)
		return
	}
	if lp.authToken != "" && !checkProxyAuth(r.Header.Get("Proxy-Authorization"), lp.authToken) {
		deny(r.Host, "auth_required", http.StatusUnauthorized)
		return
	}

	up, deniedHost := lp.selectUpstream(r)
	if up == nil {
		deny(deniedHost, "host_denied", http.StatusForbidden)
		return
	}
	target := up.url

	host, port := hostAndPort(target.Host, defaultPortForScheme(target.Scheme))
	normTarget := net.JoinHostPort(host, port)

	var bytesIn, bytesOut atomic.Int64
	if r.Body != nil {
		r.Body = &countingReadCloser{rc: r.Body, n: &bytesIn}
	}

	var status atomic.Int32
	var emitted atomic.Bool
	emitOnce := func(allowed bool, reason string, code int) {
		if emitted.CompareAndSwap(false, true) {
			lp.audit.emit(AuditEvent{
				Time:      time.Now().UTC(),
				LaneID:    lp.laneID,
				Component: "login",
				Method:    r.Method,
				Target:    normTarget,
				Allowed:   allowed,
				Reason:    reason,
				Status:    code,
				BytesIn:   bytesIn.Load(),
				BytesOut:  bytesOut.Load(),
			})
		}
	}

	rp := &httputil.ReverseProxy{
		Transport:     lp.transport,
		FlushInterval: -1, // stream SSE/chunked responses without buffering
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = target.Scheme
			pr.Out.URL.Host = target.Host
			pr.Out.URL.Path, pr.Out.URL.RawPath = joinURLPath(target, pr.Out.URL)
			if target.RawQuery == "" || pr.Out.URL.RawQuery == "" {
				pr.Out.URL.RawQuery = target.RawQuery + pr.Out.URL.RawQuery
			} else {
				pr.Out.URL.RawQuery = target.RawQuery + "&" + pr.Out.URL.RawQuery
			}
			pr.Out.Host = target.Host
			stripHopByHopHeaders(pr.Out.Header)
			pr.Out.Header.Del("Proxy-Authorization")
			for k, v := range up.headers {
				pr.Out.Header.Del(k)
				pr.Out.Header.Set(k, v)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			status.Store(int32(resp.StatusCode))
			if resp.Body != nil {
				resp.Body = &onCloseReadCloser{
					rc:      &countingReadCloser{rc: resp.Body, n: &bytesOut},
					onClose: func() { emitOnce(true, "", int(status.Load())) },
				}
			}
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			code := http.StatusBadGateway
			if isPolicyError(err) {
				code = http.StatusForbidden
			}
			http.Error(rw, http.StatusText(code), code)
			emitOnce(false, denyReason(err), code)
		},
	}
	rp.ServeHTTP(w, r)
	if !emitted.Load() {
		code := int(status.Load())
		if code == 0 {
			code = http.StatusOK
		}
		emitOnce(true, "", code)
	}
}

func (lp *LoginProxy) selectUpstream(r *http.Request) (*upstreamTarget, string) {
	if r.URL != nil && r.URL.Host != "" {
		_, _, key := normalizeHostPort(r.URL.Host, defaultPortForScheme(r.URL.Scheme))
		if u, ok := lp.allowByHost[key]; ok {
			return u, ""
		}
		if lp.isSelfHost(r.URL.Host) {
			return lp.defaultTarget, ""
		}
		return nil, key
	}

	if r.Host == "" || lp.isSelfHost(r.Host) {
		return lp.defaultTarget, ""
	}
	_, _, key := normalizeHostPort(r.Host, "80")
	if u, ok := lp.allowByHost[key]; ok {
		return u, ""
	}
	if _, _, err := net.SplitHostPort(r.Host); err != nil {
		_, _, tlsKey := normalizeHostPort(r.Host, "443")
		if u, ok := lp.allowByHost[tlsKey]; ok && strings.EqualFold(u.url.Scheme, "https") {
			return u, ""
		}
	}
	return nil, key
}

func (lp *LoginProxy) isSelfHost(host string) bool {
	if lp.socketPath != "" {
		return strings.EqualFold(host, "localhost") || strings.EqualFold(host, "unix")
	}
	addr := lp.Addr()
	if strings.EqualFold(host, addr) {
		return true
	}
	lh, lpPort, err1 := net.SplitHostPort(addr)
	hh, hpPort, err2 := net.SplitHostPort(host)
	if err1 == nil && err2 == nil && lpPort == hpPort {
		if (lh == "127.0.0.1" || lh == "::1") && strings.EqualFold(hh, "localhost") {
			return true
		}
	}
	return false
}

func parseUpstreamURL(raw string, allowHTTP bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(u.Scheme, "https") && !(allowHTTP && strings.EqualFold(u.Scheme, "http")) {
		return nil, fmt.Errorf("unsupported scheme %q; upstreams must use https", u.Scheme)
	}
	if u.Host == "" {
		return nil, errors.New("missing host")
	}
	if u.User != nil {
		return nil, errors.New("userinfo not allowed in upstream URL")
	}
	return u, nil
}

func canonicalHeaders(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		if ck := http.CanonicalHeaderKey(strings.TrimSpace(k)); ck != "" {
			out[ck] = v
		}
	}
	return out
}

func normalizeHostPort(hostport, defaultPort string) (host, port, key string) {
	h, p := hostAndPort(hostport, defaultPort)
	host = strings.ToLower(strings.TrimSuffix(h, "."))
	return host, p, net.JoinHostPort(host, p)
}

func singleJoiningSlash(a, b string) string {
	aslash := strings.HasSuffix(a, "/")
	bslash := strings.HasPrefix(b, "/")
	switch {
	case aslash && bslash:
		return a + b[1:]
	case !aslash && !bslash:
		return a + "/" + b
	}
	return a + b
}

func joinURLPath(a, b *url.URL) (path, rawpath string) {
	if a.RawPath == "" && b.RawPath == "" {
		return singleJoiningSlash(a.Path, b.Path), ""
	}
	apath := a.EscapedPath()
	bpath := b.EscapedPath()

	aslash := strings.HasSuffix(apath, "/")
	bslash := strings.HasPrefix(bpath, "/")

	switch {
	case aslash && bslash:
		return a.Path + b.Path[1:], apath + bpath[1:]
	case !aslash && !bslash:
		return a.Path + "/" + b.Path, apath + "/" + bpath
	}
	return a.Path + b.Path, apath + bpath
}

func defaultPortForScheme(scheme string) string {
	if strings.EqualFold(scheme, "https") {
		return "443"
	}
	return "80"
}

type onCloseReadCloser struct {
	rc      io.ReadCloser
	onClose func()
}

func (o *onCloseReadCloser) Read(p []byte) (int, error) {
	return o.rc.Read(p)
}

func (o *onCloseReadCloser) Close() error {
	err := o.rc.Close()
	if o.onClose != nil {
		o.onClose()
	}
	return err
}
