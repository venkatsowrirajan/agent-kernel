package egress

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// AuditEvent records a single egress or login proxy decision without headers,
// credentials, URL paths, query strings, or payloads.
type AuditEvent struct {
	Time      time.Time `json:"time"`
	LaneID    string    `json:"lane_id,omitempty"`
	Component string    `json:"component"`
	Method    string    `json:"method"`
	Target    string    `json:"target"`
	Allowed   bool      `json:"allowed"`
	Reason    string    `json:"reason,omitempty"`
	Status    int       `json:"status"`
	BytesIn   int64     `json:"bytes_in,omitempty"`
	BytesOut  int64     `json:"bytes_out,omitempty"`
}

// Config configures an egress Proxy.
type Config struct {
	// LaneID is included in audit records.
	LaneID string
	// ListenAddr specifies the TCP address to bind. Defaults to "127.0.0.1:0".
	// Ignored when SocketPath is set. A TCP listener needs AuthToken.
	ListenAddr string
	// SocketPath binds a Unix domain socket instead of a TCP listener.
	SocketPath string
	// Policy enforces host allowlisting, port and SSRF checks. Required.
	Policy *Policy
	// AuthToken, when non-empty, requires Proxy-Authorization with a matching
	// Bearer token or Basic password (compared in constant time). It is
	// required unless SocketPath is set, since any local process can reach a
	// TCP loopback port and would be audited as this lane.
	AuthToken string
	// Audit receives structured audit events.
	Audit func(AuditEvent)
	// AuditWriter receives one JSON line per audit event (optional).
	AuditWriter io.Writer
	// ReadHeaderTimeout sets http.Server.ReadHeaderTimeout (default 10s).
	ReadHeaderTimeout time.Duration
	// IdleTimeout sets http.Server.IdleTimeout (default 60s).
	IdleTimeout time.Duration

	// dialOverride replaces Policy.DialAddr for in-process tests only.
	dialOverride func(ctx context.Context, network, addr string) (net.Conn, netip.Addr, error)
	// halfCloseIdle overrides defaultHalfCloseIdle for tests.
	halfCloseIdle time.Duration
}

// defaultHalfCloseIdle is how long a CONNECT tunnel may sit idle after one
// direction has ended before the proxy closes both sides.
const defaultHalfCloseIdle = 30 * time.Second

// Proxy is a pure-Go HTTP and plain CONNECT allowlist proxy with SSRF checks.
type Proxy struct {
	laneID     string
	policy     *Policy
	authToken  string
	audit      auditSink
	ln         net.Listener
	socketPath string
	server     *http.Server
	transport  *http.Transport
	dialAddr   func(ctx context.Context, network, addr string) (net.Conn, netip.Addr, error)
	halfIdle   time.Duration
	cancelBase context.CancelFunc

	mu        sync.Mutex
	closed    bool
	conns     map[net.Conn]struct{}
	wg        sync.WaitGroup
	serveDone chan struct{}
}

func listen(listenAddr, socketPath string) (net.Listener, string, error) {
	if socketPath != "" {
		dir := filepath.Dir(socketPath)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, "", err
			}
			info, err = os.Lstat(dir)
		}
		if err != nil {
			return nil, "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, "", fmt.Errorf("socket parent %q must not be a symlink", dir)
		}
		if !info.IsDir() {
			return nil, "", fmt.Errorf("socket parent %q is not a directory", dir)
		}
		if info.Mode().Perm()&0o077 != 0 {
			return nil, "", fmt.Errorf("socket parent %q has mode %04o; use a 0700 directory", dir, info.Mode().Perm())
		}
		// Replace only a stale socket, never a file someone else put there.
		if fi, err := os.Lstat(socketPath); err == nil {
			if fi.Mode()&os.ModeSocket == 0 {
				return nil, "", fmt.Errorf("socket path %q exists and is not a socket", socketPath)
			}
			if err := os.Remove(socketPath); err != nil {
				return nil, "", err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, "", err
		}
		ln, err := net.Listen("unix", socketPath)
		if err != nil {
			return nil, "", err
		}
		if err := os.Chmod(socketPath, 0o600); err != nil {
			_ = ln.Close()
			_ = os.Remove(socketPath)
			return nil, "", err
		}
		return ln, socketPath, nil
	}
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, "", err
	}
	return ln, "", nil
}

// NewProxy starts an egress Proxy listening on ListenAddr (default 127.0.0.1:0)
// or SocketPath.
func NewProxy(cfg Config) (*Proxy, error) {
	if cfg.Policy == nil {
		return nil, errors.New("egress policy is required")
	}
	if cfg.SocketPath == "" && cfg.AuthToken == "" {
		return nil, errors.New("a TCP egress proxy needs an AuthToken; set AuthToken or use SocketPath")
	}

	ln, socketPath, err := listen(cfg.ListenAddr, cfg.SocketPath)
	if err != nil {
		return nil, err
	}

	readHeaderTimeout := cfg.ReadHeaderTimeout
	if readHeaderTimeout <= 0 {
		readHeaderTimeout = 10 * time.Second
	}
	idleTimeout := cfg.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = 60 * time.Second
	}

	dialAddr := cfg.Policy.DialAddr
	if cfg.dialOverride != nil {
		dialAddr = cfg.dialOverride
	}
	halfIdle := cfg.halfCloseIdle
	if halfIdle <= 0 {
		halfIdle = defaultHalfCloseIdle
	}

	baseCtx, cancelBase := context.WithCancel(context.Background())

	p := &Proxy{
		laneID:     cfg.LaneID,
		policy:     cfg.Policy,
		authToken:  cfg.AuthToken,
		audit:      auditSink{fn: cfg.Audit, w: cfg.AuditWriter},
		ln:         ln,
		socketPath: socketPath,
		dialAddr:   dialAddr,
		halfIdle:   halfIdle,
		cancelBase: cancelBase,
		conns:      make(map[net.Conn]struct{}),
		serveDone:  make(chan struct{}),
	}
	p.transport = &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			// This transport only forwards plain HTTP, so it takes the HTTP port list.
			conn, _, err := p.dialAddr(withHTTPDial(ctx), network, addr)
			return conn, err
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConnsPerHost:   4,
	}
	p.server = &http.Server{
		Handler:           p,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
	}

	go func() {
		defer close(p.serveDone)
		_ = p.server.Serve(ln)
	}()
	return p, nil
}

// Addr returns the listener address (host:port for TCP, socket path for Unix).
func (p *Proxy) Addr() string {
	return p.ln.Addr().String()
}

// SocketPath returns the Unix socket path, or empty for a TCP listener.
func (p *Proxy) SocketPath() string {
	return p.socketPath
}

// Close shuts down the listener, closes active tunnels, and removes any Unix socket.
func (p *Proxy) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	active := make([]net.Conn, 0, len(p.conns))
	for c := range p.conns {
		active = append(active, c)
	}
	p.mu.Unlock()

	p.cancelBase()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := p.server.Shutdown(ctx)
	if err != nil {
		_ = p.server.Close()
	}
	for _, c := range active {
		_ = c.Close()
	}
	p.transport.CloseIdleConnections()
	<-p.serveDone
	p.wg.Wait()
	if p.socketPath != "" {
		_ = os.Remove(p.socketPath)
	}
	return err
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	target := requestTarget(r)
	if p.authToken != "" && !checkProxyAuth(r.Header.Get("Proxy-Authorization"), p.authToken) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="egress"`)
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		p.audit.emit(AuditEvent{
			Time:      time.Now().UTC(),
			LaneID:    p.laneID,
			Component: "egress",
			Method:    r.Method,
			Target:    target,
			Allowed:   false,
			Reason:    "auth_required",
			Status:    http.StatusProxyAuthRequired,
		})
		return
	}

	if r.Method == http.MethodConnect {
		p.handleConnect(w, r, target)
		return
	}
	p.handleHTTP(w, r, target)
}

func (p *Proxy) handleConnect(w http.ResponseWriter, r *http.Request, target string) {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || port == "" {
		http.Error(w, "invalid CONNECT target", http.StatusForbidden)
		p.audit.emit(AuditEvent{
			Time:      time.Now().UTC(),
			LaneID:    p.laneID,
			Component: "egress",
			Method:    r.Method,
			Target:    target,
			Allowed:   false,
			Reason:    "invalid_target",
			Status:    http.StatusForbidden,
		})
		return
	}
	if err := p.policy.CheckHost(host); err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		p.audit.emit(AuditEvent{
			Time:      time.Now().UTC(),
			LaneID:    p.laneID,
			Component: "egress",
			Method:    r.Method,
			Target:    net.JoinHostPort(host, port),
			Allowed:   false,
			Reason:    denyReason(err),
			Status:    http.StatusForbidden,
		})
		return
	}

	upstream, _, err := p.dialAddr(r.Context(), "tcp", net.JoinHostPort(host, port))
	if err != nil {
		status := http.StatusBadGateway
		if isPolicyError(err) {
			status = http.StatusForbidden
		}
		http.Error(w, http.StatusText(status), status)
		p.audit.emit(AuditEvent{
			Time:      time.Now().UTC(),
			LaneID:    p.laneID,
			Component: "egress",
			Method:    r.Method,
			Target:    net.JoinHostPort(host, port),
			Allowed:   false,
			Reason:    denyReason(err),
			Status:    status,
		})
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	clientConn, buf, err := hj.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	// Clear any server deadline so long-lived tunnels are not cut off.
	_ = clientConn.SetDeadline(time.Time{})

	// Audit the tunnel when it opens, so a long-lived tunnel, or one still
	// open when the proxy dies, is on record. Its close event adds the bytes.
	tunnelTarget := net.JoinHostPort(host, port)
	p.audit.emit(AuditEvent{
		Time:      time.Now().UTC(),
		LaneID:    p.laneID,
		Component: "egress",
		Method:    r.Method,
		Target:    tunnelTarget,
		Allowed:   true,
		Reason:    "tunnel_open",
		Status:    http.StatusOK,
	})

	if _, err := io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = clientConn.Close()
		_ = upstream.Close()
		return
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = clientConn.Close()
		_ = upstream.Close()
		return
	}
	p.conns[clientConn] = struct{}{}
	p.conns[upstream] = struct{}{}
	p.wg.Add(1)
	p.mu.Unlock()
	go func() {
		defer p.wg.Done()
		defer p.untrackConn(clientConn)
		defer p.untrackConn(upstream)
		defer clientConn.Close()
		defer upstream.Close()

		var clientReader io.Reader = clientConn
		if buf != nil && buf.Reader.Buffered() > 0 {
			clientReader = io.MultiReader(buf.Reader, clientConn)
		}
		bytesIn, bytesOut := relayBidirectional(clientConn, clientReader, upstream, p.halfIdle)
		p.audit.emit(AuditEvent{
			Time:      time.Now().UTC(),
			LaneID:    p.laneID,
			Component: "egress",
			Method:    r.Method,
			Target:    tunnelTarget,
			Allowed:   true,
			Reason:    "tunnel_closed",
			Status:    http.StatusOK,
			BytesIn:   bytesIn,
			BytesOut:  bytesOut,
		})
	}()
}

func (p *Proxy) handleHTTP(w http.ResponseWriter, r *http.Request, target string) {
	if r.URL == nil || !strings.EqualFold(r.URL.Scheme, "http") || r.URL.Host == "" {
		http.Error(w, "forbidden", http.StatusForbidden)
		p.audit.emit(AuditEvent{
			Time:      time.Now().UTC(),
			LaneID:    p.laneID,
			Component: "egress",
			Method:    r.Method,
			Target:    target,
			Allowed:   false,
			Reason:    "invalid_scheme",
			Status:    http.StatusForbidden,
		})
		return
	}

	host, port := hostAndPort(r.URL.Host, "80")
	normTarget := net.JoinHostPort(host, port)
	if err := p.policy.CheckHost(host); err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		p.audit.emit(AuditEvent{
			Time:      time.Now().UTC(),
			LaneID:    p.laneID,
			Component: "egress",
			Method:    r.Method,
			Target:    normTarget,
			Allowed:   false,
			Reason:    denyReason(err),
			Status:    http.StatusForbidden,
		})
		return
	}

	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	stripHopByHopHeaders(outReq.Header)
	outReq.Header.Del("Proxy-Authorization")

	var inCount atomic.Int64
	if outReq.Body != nil {
		outReq.Body = &countingReadCloser{rc: outReq.Body, n: &inCount}
	}

	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		status := http.StatusBadGateway
		if isPolicyError(err) {
			status = http.StatusForbidden
		}
		http.Error(w, http.StatusText(status), status)
		p.audit.emit(AuditEvent{
			Time:      time.Now().UTC(),
			LaneID:    p.laneID,
			Component: "egress",
			Method:    r.Method,
			Target:    normTarget,
			Allowed:   false,
			Reason:    denyReason(err),
			Status:    status,
			BytesIn:   inCount.Load(),
		})
		return
	}
	defer resp.Body.Close()

	stripHopByHopHeaders(resp.Header)
	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	bytesOut, _ := copyStreaming(w, resp.Body)

	p.audit.emit(AuditEvent{
		Time:      time.Now().UTC(),
		LaneID:    p.laneID,
		Component: "egress",
		Method:    r.Method,
		Target:    normTarget,
		Allowed:   true,
		Status:    resp.StatusCode,
		BytesIn:   inCount.Load(),
		BytesOut:  bytesOut,
	})
}

func (p *Proxy) untrackConn(c net.Conn) {
	p.mu.Lock()
	delete(p.conns, c)
	p.mu.Unlock()
}

type closeWriter interface {
	CloseWrite() error
}

// relayBidirectional copies both ways between the client and upstream. Once
// one direction ends, the other must see data at least every idle, or both
// sides are closed, so a half-closed tunnel can't hold goroutines and fds.
func relayBidirectional(clientConn net.Conn, clientReader io.Reader, upstream net.Conn, idle time.Duration) (bytesIn, bytesOut int64) {
	var halfClosed atomic.Bool
	var wg sync.WaitGroup
	relay := func(dst net.Conn, src io.Reader, srcConn, otherSrc net.Conn, n *int64) {
		defer wg.Done()
		buf := make([]byte, 32*1024)
		for {
			if halfClosed.Load() {
				_ = srcConn.SetReadDeadline(time.Now().Add(idle))
			}
			nr, rerr := src.Read(buf)
			if nr > 0 {
				nw, werr := dst.Write(buf[:nr])
				atomic.AddInt64(n, int64(nw))
				if werr != nil {
					break
				}
			}
			if rerr != nil {
				break
			}
		}
		if cw, ok := dst.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
		// The other direction may be blocked in Read with no deadline yet.
		if !halfClosed.Swap(true) {
			_ = otherSrc.SetReadDeadline(time.Now().Add(idle))
		}
	}
	wg.Add(2)
	go relay(upstream, clientReader, clientConn, upstream, &bytesIn)
	go relay(clientConn, upstream, upstream, clientConn, &bytesOut)
	wg.Wait()
	return atomic.LoadInt64(&bytesIn), atomic.LoadInt64(&bytesOut)
}

func checkProxyAuth(header, want string) bool {
	scheme, cred, ok := strings.Cut(header, " ")
	if !ok || cred == "" {
		return false
	}
	cred = strings.TrimSpace(cred)
	switch {
	case strings.EqualFold(scheme, "Bearer"):
		return subtle.ConstantTimeCompare([]byte(cred), []byte(want)) == 1
	case strings.EqualFold(scheme, "Basic"):
		decoded, err := base64.StdEncoding.DecodeString(cred)
		if err != nil {
			return false
		}
		_, pass, hasColon := strings.Cut(string(decoded), ":")
		if !hasColon {
			return false
		}
		return subtle.ConstantTimeCompare([]byte(pass), []byte(want)) == 1
	default:
		return false
	}
}

func isPolicyError(err error) bool {
	return errors.Is(err, ErrHostDenied) || errors.Is(err, ErrHostInvalid) || errors.Is(err, ErrSSRFBlocked) || errors.Is(err, ErrPortDenied)
}

func denyReason(err error) string {
	switch {
	case errors.Is(err, ErrSSRFBlocked):
		return "ssrf_blocked"
	case errors.Is(err, ErrHostDenied):
		return "host_denied"
	case errors.Is(err, ErrHostInvalid):
		return "invalid_host"
	case errors.Is(err, ErrPortDenied):
		return "port_denied"
	default:
		return "dial_failed"
	}
}

func hostAndPort(hostport, defaultPort string) (string, string) {
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		return h, p
	}
	return strings.Trim(hostport, "[]"), defaultPort
}

func requestTarget(r *http.Request) string {
	if r.Method == http.MethodConnect {
		h, p := hostAndPort(r.Host, "")
		if p != "" {
			return net.JoinHostPort(h, p)
		}
		return h
	}
	if r.URL != nil && r.URL.Host != "" {
		def := "80"
		if strings.EqualFold(r.URL.Scheme, "https") {
			def = "443"
		}
		h, p := hostAndPort(r.URL.Host, def)
		return net.JoinHostPort(h, p)
	}
	return r.Host
}

var hopByHopHeaders = []string{
	"Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Proxy-Connection",
	"Te",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

func stripHopByHopHeaders(h http.Header) {
	for _, f := range h.Values("Connection") {
		for _, sf := range strings.Split(f, ",") {
			if sf = strings.TrimSpace(sf); sf != "" {
				h.Del(sf)
			}
		}
	}
	for _, name := range hopByHopHeaders {
		h.Del(name)
	}
}

func copyStreaming(w http.ResponseWriter, r io.Reader) (int64, error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return io.Copy(w, r)
	}
	flusher.Flush()
	buf := make([]byte, 32*1024)
	var total int64
	for {
		nr, rerr := r.Read(buf)
		if nr > 0 {
			nw, werr := w.Write(buf[:nr])
			if nw > 0 {
				total += int64(nw)
				flusher.Flush()
			}
			if werr != nil {
				return total, werr
			}
			if nr != nw {
				return total, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return total, nil
			}
			return total, rerr
		}
	}
}

func copyHeaders(dst, src http.Header) {
	for k, vv := range src {
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

type countingReadCloser struct {
	rc io.ReadCloser
	n  *atomic.Int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	if n > 0 {
		c.n.Add(int64(n))
	}
	return n, err
}

func (c *countingReadCloser) Close() error {
	return c.rc.Close()
}

type auditSink struct {
	mu sync.Mutex
	fn func(AuditEvent)
	w  io.Writer
}

func (s *auditSink) emit(e AuditEvent) {
	if s.fn != nil {
		s.fn(e)
	}
	if s.w != nil {
		b, err := json.Marshal(e)
		if err != nil {
			return
		}
		b = append(b, '\n')
		s.mu.Lock()
		_, _ = s.w.Write(b)
		s.mu.Unlock()
	}
}
