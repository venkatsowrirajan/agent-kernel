package sandbox

import (
	"errors"
	"testing"
)

func TestParseMode(t *testing.T) {
	valid := map[string]Mode{
		"off":             ModeOff,
		"read-only":       ModeReadOnly,
		"workspace-write": ModeWorkspaceWrite,
	}
	for raw, want := range valid {
		got, err := ParseMode(raw)
		if err != nil {
			t.Fatalf("ParseMode(%q) error = %v", raw, err)
		}
		if got != want {
			t.Fatalf("ParseMode(%q) = %q, want %q", raw, got, want)
		}
	}

	for _, bad := range []string{"", "auto", "ReadOnly", " workspace-write", "none"} {
		if _, err := ParseMode(bad); !errors.Is(err, ErrInvalidSpec) {
			t.Fatalf("ParseMode(%q) error = %v, want ErrInvalidSpec", bad, err)
		}
	}
}

func TestParseNetwork(t *testing.T) {
	valid := map[string]Network{
		"on":         NetOn,
		"proxy-only": NetProxyOnly,
	}
	for raw, want := range valid {
		got, err := ParseNetwork(raw)
		if err != nil {
			t.Fatalf("ParseNetwork(%q) error = %v", raw, err)
		}
		if got != want {
			t.Fatalf("ParseNetwork(%q) = %q, want %q", raw, got, want)
		}
	}

	for _, bad := range []string{"", "off", "host", "none", "ON"} {
		if _, err := ParseNetwork(bad); !errors.Is(err, ErrInvalidSpec) {
			t.Fatalf("ParseNetwork(%q) error = %v, want ErrInvalidSpec", bad, err)
		}
	}
}

func TestSpecValidate(t *testing.T) {
	base := func() Spec {
		return Spec{
			Mode:           ModeWorkspaceWrite,
			Network:        NetProxyOnly,
			Worktree:       "/work/repo",
			RunDir:         "/run/lane",
			AKHome:         "/home/user/.agent-kernel",
			AKSock:         "/run/lane/ak.sock",
			AgentConfigDir: "/run/lane/agent",
			ScratchDir:     "/run/lane/tmp",
			CacheDirs:      []string{"/run/lane/cache"},
			Toolchains:     []string{"/opt/go"},
			MaskedPaths:    []string{"/work/repo/.env"},
			ProxyPorts:     []int{8080, 9090},
			ProxySockets:   []string{"/run/lane/proxy.sock"},
			EnvAllow:       []string{"PATH=/usr/bin", "TERM=xterm-256color"},
			Command:        []string{"/usr/bin/true"},
		}
	}

	if err := base().Validate(); err != nil {
		t.Fatalf("valid spec failed: %v", err)
	}

	if err := (Spec{Mode: ModeOff}).Validate(); err != nil {
		t.Fatalf("ModeOff without worktree or network should validate: %v", err)
	}

	// A writable grant inside a read-only one is fine, as is a sibling that
	// shares a name prefix, and a proxy socket path only matters in proxy-only.
	for name, mutate := range map[string]func(*Spec){
		"writable under read-only": func(s *Spec) { s.Mode = ModeReadOnly; s.CacheDirs = []string{"/work/repo/.cache"} },
		"prefix sibling":           func(s *Spec) { s.CacheDirs = []string{"/opt/g"} },
		"proxy socket with net on": func(s *Spec) { s.Network = NetOn; s.ProxySockets = []string{"/opt"} },
	} {
		s := base()
		mutate(&s)
		if err := s.Validate(); err != nil {
			t.Fatalf("%s: Validate() error = %v", name, err)
		}
	}

	cases := []struct {
		name   string
		mutate func(*Spec)
	}{
		{"empty mode", func(s *Spec) { s.Mode = "" }},
		{"unknown mode", func(s *Spec) { s.Mode = "sandbox" }},
		{"unknown network on off", func(s *Spec) { s.Mode = ModeOff; s.Network = "bogus" }},
		{"empty network on enforced", func(s *Spec) { s.Network = "" }},
		{"unknown network on enforced", func(s *Spec) { s.Network = "none" }},
		{"missing worktree", func(s *Spec) { s.Worktree = "" }},
		{"relative worktree", func(s *Spec) { s.Worktree = "repo" }},
		{"relative run dir", func(s *Spec) { s.RunDir = "run/lane" }},
		{"relative ak home", func(s *Spec) { s.AKHome = ".agent-kernel" }},
		{"relative ak sock", func(s *Spec) { s.AKSock = "ak.sock" }},
		{"empty cache dir", func(s *Spec) { s.CacheDirs = []string{""} }},
		{"relative toolchain", func(s *Spec) { s.Toolchains = []string{"opt/go"} }},
		{"relative masked path", func(s *Spec) { s.MaskedPaths = []string{".env"} }},
		{"relative proxy socket", func(s *Spec) { s.ProxySockets = []string{"proxy.sock"} }},
		{"control char in path", func(s *Spec) { s.Worktree = "/work/\nrepo" }},
		{"nul in path", func(s *Spec) { s.Worktree = "/work/\x00repo" }},
		{"del char in path", func(s *Spec) { s.Toolchains = []string{"/opt/go\x7f"} }},
		{"dotdot to root", func(s *Spec) { s.CacheDirs = []string{"/usr/.."} }},
		{"dotdot to parent", func(s *Spec) { s.ScratchDir = "/run/lane/tmp/../.." }},
		{"trailing slash", func(s *Spec) { s.RunDir = "/run/lane/" }},
		{"root path", func(s *Spec) { s.MaskedPaths = []string{"/"} }},
		{"root worktree", func(s *Spec) { s.Worktree = "/" }},
		{"cache dir contains toolchain", func(s *Spec) { s.CacheDirs = []string{"/opt"} }},
		{"scratch dir contains run dir", func(s *Spec) { s.ScratchDir = "/run" }},
		{"agent config equals run dir", func(s *Spec) { s.AgentConfigDir = "/run/lane" }},
		{"writable worktree contains run dir", func(s *Spec) { s.RunDir = "/work/repo/.run" }},
		{"cache dir contains read-only worktree", func(s *Spec) { s.Mode = ModeReadOnly; s.CacheDirs = []string{"/work"} }},
		{"proxy socket dir contains toolchain", func(s *Spec) { s.ProxySockets = []string{"/opt"} }},
		{"port zero", func(s *Spec) { s.ProxyPorts = []int{0} }},
		{"port too high", func(s *Spec) { s.ProxyPorts = []int{70000} }},
		{"env missing equals", func(s *Spec) { s.EnvAllow = []string{"PATH"} }},
		{"env empty key", func(s *Spec) { s.EnvAllow = []string{"=val"} }},
		{"env bad key", func(s *Spec) { s.EnvAllow = []string{"1BAD=val"} }},
		{"env duplicate key", func(s *Spec) { s.EnvAllow = []string{"HOME=/safe", "HOME=/home/victim"} }},
		{"env nul value", func(s *Spec) { s.EnvAllow = []string{"FOO=a\x00b"} }},
		{"empty command[0]", func(s *Spec) { s.Command = []string{""} }},
		{"nul in command arg", func(s *Spec) { s.Command = []string{"echo", "a\x00b"} }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := base()
			tc.mutate(&s)
			if err := s.Validate(); !errors.Is(err, ErrInvalidSpec) {
				t.Fatalf("Validate() error = %v, want ErrInvalidSpec", err)
			}
		})
	}
}
