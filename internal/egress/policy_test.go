package egress

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
)

func TestPolicyAllowlistMatching(t *testing.T) {
	p, err := NewPolicy(PolicyConfig{
		Allow: []string{
			"api.anthropic.com",
			"*.example.com",
			"UPPER.Case.Org.",
			"93.184.216.34",
		},
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}

	tests := []struct {
		host string
		want bool
	}{
		// Exact matches, case-insensitive, trailing dot stripped.
		{"api.anthropic.com", true},
		{"API.ANTHROPIC.COM", true},
		{"api.anthropic.com.", true},
		{"upper.case.org", true},
		{"UPPER.CASE.ORG.", true},

		// Wildcard matches.
		{"sub.example.com", true},
		{"a.b.example.com", true},
		{"SUB.EXAMPLE.COM.", true},

		// Wildcard must not match apex or spoofed siblings.
		{"example.com", false},
		{"evil-example.com", false},
		{"notexample.com", false},
		{"evil.example.com.attacker.com", false},

		// Unlisted hosts and IP literals.
		{"other.org", false},
		{"1.1.1.1", false},
		{"127.0.0.1", false},
		{"::1", false},
		{"93.184.216.34", true},
		{"::ffff:93.184.216.34", true},

		// Empty and malformed hosts.
		{"", false},
		{".", false},
		{"..", false},
		{"example.com..", false},
		{".example.com", false},
		{"bad..example.com", false},
		{"bad host.com", false},
		{"bad/path.com", false},
		{"user@example.com", false},
		{"example.com:443", false},
	}

	for _, tc := range tests {
		err := p.CheckHost(tc.host)
		got := err == nil
		if got != tc.want {
			t.Errorf("CheckHost(%q) allowed=%v (err=%v), want %v", tc.host, got, err, tc.want)
		}
	}
}

func TestPolicyAllowPublicWeb(t *testing.T) {
	p, err := NewPolicy(PolicyConfig{
		AllowPublicWeb: true,
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}

	tests := []struct {
		host string
		want bool
	}{
		{"example.com", true},
		{"docs.golang.org.", true},
		{"", false},
		{"bad..host", false},
		// IP literals are still rejected unless explicitly allowlisted.
		{"93.184.216.34", false},
		{"127.0.0.1", false},
		{"::1", false},
	}
	for _, tc := range tests {
		err := p.CheckHost(tc.host)
		if (err == nil) != tc.want {
			t.Errorf("CheckHost(%q) err=%v, want allowed=%v", tc.host, err, tc.want)
		}
	}
}

func TestNewPolicyRejectsBadPatterns(t *testing.T) {
	bad := []string{
		"",
		"*",
		"*.",
		"*example.com",
		"a.*.example.com",
		"bad host.com",
		"example.com:443",
		".example.com",
	}
	for _, pat := range bad {
		if _, err := NewPolicy(PolicyConfig{Allow: []string{pat}}); err == nil {
			t.Errorf("NewPolicy(%q) succeeded, want error", pat)
		}
	}
}

func TestCheckAddrSSRF(t *testing.T) {
	blocked := []string{
		// Loopback.
		"127.0.0.1",
		"127.255.255.254",
		"::1",
		"::ffff:127.0.0.1",

		// Unspecified.
		"0.0.0.0",
		"0.1.2.3",
		"::",
		"::ffff:0.0.0.0",

		// RFC1918 private.
		"10.0.0.1",
		"10.255.255.255",
		"172.16.0.1",
		"172.31.255.254",
		"192.168.0.1",
		"192.168.1.100",
		"::ffff:10.0.0.1",
		"::ffff:192.168.1.1",

		// IPv6 ULA (includes AWS fd00:ec2::254).
		"fc00::1",
		"fd12:3456::1",
		"fd00:ec2::254",

		// Link-local & cloud metadata.
		"169.254.0.1",
		"169.254.169.254",
		"::ffff:169.254.169.254",
		"fe80::1",
		"fe80::1%eth0",

		// Zoned addresses the prefix list can't see: netip.Prefix.Contains
		// never matches a zoned address, so only the zone check stops them.
		"64:ff9b::a9fe:a9fe%eth0",
		"2001:db8::1%eth0",

		// Deprecated site-local, which IsGlobalUnicast accepts.
		"fec0::1",

		// CGNAT / shared address space (includes Alibaba metadata).
		"100.64.0.1",
		"100.100.100.200",

		// Multicast & reserved / special-use.
		"224.0.0.1",
		"239.255.255.255",
		"ff02::1",
		"240.0.0.1",
		"255.255.255.255",
		"192.0.2.1",
		"198.18.0.1",
		"198.51.100.1",
		"203.0.113.1",
		"192.0.0.1",
		"100::1",
		"2001:db8::1",
		"64:ff9b::93b8:d822",
		"2002:7f00:0001::",
		"2001::1",
		"::127.0.0.1",
		"::169.254.169.254",
		"::10.0.0.1",
		"::ffff:0:127.0.0.1",
		"::ffff:0:169.254.169.254",
		"192.88.99.1",
		"2001:2::1",
		"2001:10::1",
		"2001:20::1",
		"3fff::1",
		"5f00::1",
	}

	for _, s := range blocked {
		addr, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatalf("ParseAddr(%q): %v", s, err)
		}
		err = CheckAddr(addr)
		if !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("CheckAddr(%q) = %v, want ErrSSRFBlocked", s, err)
		}
	}

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"2606:2800:220:1:248:1893:25c8:1946",
		"2606:4700:4700::1111",
	}
	for _, s := range allowed {
		addr, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatalf("ParseAddr(%q): %v", s, err)
		}
		if err := CheckAddr(addr); err != nil {
			t.Errorf("CheckAddr(%q) = %v, want nil", s, err)
		}
	}

	if err := CheckAddr(netip.Addr{}); !errors.Is(err, ErrSSRFBlocked) {
		t.Errorf("CheckAddr(zero) = %v, want ErrSSRFBlocked", err)
	}
}

func TestPolicyDialContextPreventsRebinding(t *testing.T) {
	publicAddr := netip.MustParseAddr("93.184.216.34")
	privateAddr := netip.MustParseAddr("169.254.169.254")

	t.Run("dials resolved IP directly", func(t *testing.T) {
		var lookups int
		var dialedAddr, lookedUp string
		p, err := NewPolicy(PolicyConfig{
			Allow: []string{"rebind.example.com"},
			LookupAddr: func(ctx context.Context, host string) ([]netip.Addr, error) {
				lookedUp = host
				lookups++
				if lookups > 1 {
					return []netip.Addr{privateAddr}, nil
				}
				return []netip.Addr{publicAddr}, nil
			},
			DialRaw: func(ctx context.Context, network, addr string) (net.Conn, error) {
				dialedAddr = addr
				c1, c2 := net.Pipe()
				_ = c2.Close()
				return c1, nil
			},
		})
		if err != nil {
			t.Fatalf("NewPolicy: %v", err)
		}
		conn, resolved, err := p.DialAddr(context.Background(), "tcp", "rebind.example.com:443")
		if err != nil {
			t.Fatalf("DialAddr: %v", err)
		}
		_ = conn.Close()
		if lookups != 1 {
			t.Errorf("lookups = %d, want 1", lookups)
		}
		// An absolute name keeps resolv.conf search domains out of the lookup.
		if lookedUp != "rebind.example.com." {
			t.Errorf("looked up %q, want rebind.example.com.", lookedUp)
		}
		if dialedAddr != "93.184.216.34:443" {
			t.Errorf("dialedAddr = %q, want 93.184.216.34:443", dialedAddr)
		}
		if resolved != publicAddr {
			t.Errorf("resolved = %v, want %v", resolved, publicAddr)
		}
	})

	t.Run("rejects private resolved IP", func(t *testing.T) {
		var dialed bool
		p, err := NewPolicy(PolicyConfig{
			Allow: []string{"evil.example.com"},
			LookupAddr: func(ctx context.Context, host string) ([]netip.Addr, error) {
				return []netip.Addr{publicAddr, privateAddr}, nil
			},
			DialRaw: func(ctx context.Context, network, addr string) (net.Conn, error) {
				dialed = true
				return nil, errors.New("should not dial")
			},
		})
		if err != nil {
			t.Fatalf("NewPolicy: %v", err)
		}
		_, _, err = p.DialAddr(context.Background(), "tcp", "evil.example.com:443")
		if !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("DialAddr err = %v, want ErrSSRFBlocked", err)
		}
		if dialed {
			t.Errorf("DialRaw was called despite SSRF-blocked IP")
		}
	})
}

func TestPolicyPortPolicy(t *testing.T) {
	newPolicy := func(t *testing.T, ports PortPolicy, dialed *[]string) *Policy {
		t.Helper()
		p, err := NewPolicy(PolicyConfig{
			Allow: []string{"github.com"},
			Ports: ports,
			LookupAddr: func(ctx context.Context, host string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
			},
			DialRaw: func(ctx context.Context, network, addr string) (net.Conn, error) {
				*dialed = append(*dialed, addr)
				c1, c2 := net.Pipe()
				_ = c2.Close()
				return c1, nil
			},
		})
		if err != nil {
			t.Fatalf("NewPolicy: %v", err)
		}
		return p
	}

	tests := []struct {
		name  string
		ports PortPolicy
		http  bool
		port  string
		want  bool
	}{
		{"connect 443", PortPolicy{}, false, "443", true},
		{"connect 80", PortPolicy{}, false, "80", false},
		{"connect ssh", PortPolicy{}, false, "22", false},
		{"connect smtp", PortPolicy{}, false, "25", false},
		{"connect redis", PortPolicy{}, false, "6379", false},
		{"http 80", PortPolicy{}, true, "80", true},
		{"http 443", PortPolicy{}, true, "443", true},
		{"http 8080", PortPolicy{}, true, "8080", false},
		{"http 22", PortPolicy{}, true, "22", false},
		{"custom connect", PortPolicy{Connect: []uint16{8443}}, false, "8443", true},
		{"custom connect drops default", PortPolicy{Connect: []uint16{8443}}, false, "443", false},
		{"custom http", PortPolicy{HTTP: []uint16{8080}}, true, "8080", true},
		{"custom http drops default", PortPolicy{HTTP: []uint16{8080}}, true, "80", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var dialed []string
			p := newPolicy(t, tc.ports, &dialed)
			ctx := context.Background()
			if tc.http {
				ctx = withHTTPDial(ctx)
			}
			conn, _, err := p.DialAddr(ctx, "tcp", net.JoinHostPort("github.com", tc.port))
			if conn != nil {
				_ = conn.Close()
			}
			if tc.want {
				if err != nil {
					t.Fatalf("DialAddr port %s: %v, want allowed", tc.port, err)
				}
				return
			}
			if !errors.Is(err, ErrPortDenied) {
				t.Errorf("DialAddr port %s err = %v, want ErrPortDenied", tc.port, err)
			}
			if len(dialed) != 0 {
				t.Errorf("DialRaw called for denied port: %v", dialed)
			}
		})
	}
}
