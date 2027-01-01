// Package egress implements a standalone egress allowlist proxy and
// credential-injecting login reverse proxy for sandboxed worker lanes.
package egress

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"
)

var (
	// ErrHostDenied is returned when a destination host is not permitted by the allowlist.
	ErrHostDenied = errors.New("host not allowed")
	// ErrHostInvalid is returned when a destination host is empty or malformed.
	ErrHostInvalid = errors.New("invalid host")
	// ErrSSRFBlocked is returned when a resolved IP address falls in a blocked range.
	ErrSSRFBlocked = errors.New("destination IP blocked by SSRF guard")
)

// PolicyConfig configures an egress allowlist Policy and SSRF-safe dialer.
type PolicyConfig struct {
	// Allow lists exact hostnames, "*.domain" wildcards, or explicit IP literals.
	Allow []string
	// AllowPublicWeb allows any valid non-IP hostname (still subject to the SSRF guard).
	AllowPublicWeb bool
	// LookupAddr overrides DNS resolution for tests. When nil, net.DefaultResolver is used.
	LookupAddr func(ctx context.Context, host string) ([]netip.Addr, error)
	// DialRaw overrides the underlying dialer for tests. When nil, a default net.Dialer is used.
	DialRaw func(ctx context.Context, network, addr string) (net.Conn, error)
	// DialTimeout sets the dial timeout when DialRaw is nil (default 10s).
	DialTimeout time.Duration
}

// Policy enforces hostname allowlisting and SSRF checks on outbound connections.
type Policy struct {
	exactHosts     map[string]struct{}
	exactIPs       map[netip.Addr]struct{}
	wildcards      []string // stored as ".domain" lowercase without trailing dot
	allowPublicWeb bool
	lookupAddr     func(ctx context.Context, host string) ([]netip.Addr, error)
	dialRaw        func(ctx context.Context, network, addr string) (net.Conn, error)
}

var blockedPrefixes = []netip.Prefix{
	// IPv4 unspecified, loopback, RFC1918, CGNAT, link-local (incl. 169.254.169.254).
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),

	// IPv6 unspecified, loopback, IPv4-compatible, IPv4-translated, NAT64, discard, Teredo, IANA special-use, documentation, 6to4, ULA (incl. fd00:ec2::254), link-local, multicast.
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("2001:20::/28"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("5f00::/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

// NewPolicy validates cfg and builds a Policy.
func NewPolicy(cfg PolicyConfig) (*Policy, error) {
	p := &Policy{
		exactHosts:     make(map[string]struct{}),
		exactIPs:       make(map[netip.Addr]struct{}),
		allowPublicWeb: cfg.AllowPublicWeb,
		lookupAddr:     cfg.LookupAddr,
		dialRaw:        cfg.DialRaw,
	}
	if p.lookupAddr == nil {
		p.lookupAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	if p.dialRaw == nil {
		timeout := cfg.DialTimeout
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
		p.dialRaw = d.DialContext
	}

	for _, raw := range cfg.Allow {
		if strings.HasPrefix(raw, "*.") {
			domain, err := normalizeHostname(strings.TrimPrefix(raw, "*."))
			if err != nil {
				return nil, fmt.Errorf("invalid wildcard pattern %q: %w", raw, err)
			}
			if _, err := netip.ParseAddr(domain); err == nil {
				return nil, fmt.Errorf("invalid wildcard pattern %q: IP literals cannot be wildcarded", raw)
			}
			p.wildcards = append(p.wildcards, "."+domain)
			continue
		}
		if addr, err := netip.ParseAddr(raw); err == nil {
			p.exactIPs[addr.Unmap()] = struct{}{}
			continue
		}
		host, err := normalizeHostname(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid allowlist host %q: %w", raw, err)
		}
		p.exactHosts[host] = struct{}{}
	}
	return p, nil
}

// CheckHost verifies host is well-formed and permitted by the allowlist.
func (p *Policy) CheckHost(raw string) error {
	if raw == "" {
		return ErrHostInvalid
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		if _, ok := p.exactIPs[addr.Unmap()]; ok {
			return nil
		}
		return fmt.Errorf("%w: IP literal %s", ErrHostDenied, addr.Unmap())
	}
	host, err := normalizeHostname(raw)
	if err != nil {
		return err
	}
	if p.allowPublicWeb {
		return nil
	}
	if _, ok := p.exactHosts[host]; ok {
		return nil
	}
	for _, suffix := range p.wildcards {
		if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrHostDenied, host)
}

// CheckAddr enforces the strict SSRF guard on a resolved IP address.
func CheckAddr(addr netip.Addr) error {
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid address", ErrSSRFBlocked)
	}
	if addr.Zone() != "" {
		return fmt.Errorf("%w: zoned address %s", ErrSSRFBlocked, addr)
	}
	addr = addr.Unmap()
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(addr) {
			return fmt.Errorf("%w: %s", ErrSSRFBlocked, addr)
		}
	}
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return fmt.Errorf("%w: %s", ErrSSRFBlocked, addr)
	}
	return nil
}

// DialContext matches http.Transport.DialContext, enforcing host allowlisting,
// DNS resolution, SSRF checks, and direct-IP dialing to prevent DNS rebinding.
func (p *Policy) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, _, err := p.DialAddr(ctx, network, addr)
	return conn, err
}

// DialAddr dials addr after enforcing allowlisting and SSRF checks and returns
// the resolved IP that was dialed.
func (p *Policy) DialAddr(ctx context.Context, network, addr string) (net.Conn, netip.Addr, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, netip.Addr{}, fmt.Errorf("%w: %v", ErrHostInvalid, err)
	}
	if err := p.CheckHost(host); err != nil {
		return nil, netip.Addr{}, err
	}

	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else {
		norm, err := normalizeHostname(host)
		if err != nil {
			return nil, netip.Addr{}, err
		}
		addrs, err = p.lookupAddr(ctx, norm)
		if err != nil {
			return nil, netip.Addr{}, fmt.Errorf("resolve %s: %w", norm, err)
		}
		if len(addrs) == 0 {
			return nil, netip.Addr{}, fmt.Errorf("resolve %s: no addresses returned", norm)
		}
	}

	for _, ip := range addrs {
		if err := CheckAddr(ip); err != nil {
			return nil, netip.Addr{}, err
		}
	}

	var lastErr error
	for _, ip := range addrs {
		target := net.JoinHostPort(ip.Unmap().String(), port)
		conn, err := p.dialRaw(ctx, network, target)
		if err == nil {
			return conn, ip.Unmap(), nil
		}
		lastErr = err
	}
	return nil, netip.Addr{}, lastErr
}

// normalizeHostname lowercases host, strips a single trailing dot, and rejects
// empty or malformed DNS hostnames.
func normalizeHostname(raw string) (string, error) {
	if raw == "" {
		return "", ErrHostInvalid
	}
	if strings.HasSuffix(raw, "..") {
		return "", fmt.Errorf("%w: multiple trailing dots in %q", ErrHostInvalid, raw)
	}
	h := strings.TrimSuffix(strings.ToLower(raw), ".")
	if h == "" || len(h) > 253 {
		return "", fmt.Errorf("%w: %q", ErrHostInvalid, raw)
	}
	if strings.HasPrefix(h, ".") {
		return "", fmt.Errorf("%w: leading dot in %q", ErrHostInvalid, raw)
	}
	labels := strings.Split(h, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return "", fmt.Errorf("%w: bad label in %q", ErrHostInvalid, raw)
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("%w: leading or trailing hyphen in %q", ErrHostInvalid, raw)
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return "", fmt.Errorf("%w: invalid character in %q", ErrHostInvalid, raw)
			}
		}
	}
	return h, nil
}
