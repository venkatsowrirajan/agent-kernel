// Package sandbox builds OS-level sandbox invocations for Linux bubblewrap
// and macOS Seatbelt. It does not wire them into worker launches yet.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// ErrInvalidSpec reports a sandbox Spec or option that fails validation.
var ErrInvalidSpec = errors.New("invalid sandbox spec")

// ErrUnavailable reports that a sandbox backend is missing or failed its probe.
var ErrUnavailable = errors.New("sandbox backend unavailable")

// Mode selects how much of the workspace a sandboxed process may write.
type Mode string

const (
	// ModeOff disables sandboxing.
	ModeOff Mode = "off"
	// ModeReadOnly mounts the worktree read-only.
	ModeReadOnly Mode = "read-only"
	// ModeWorkspaceWrite mounts the worktree read-write.
	ModeWorkspaceWrite Mode = "workspace-write"
)

// ParseMode parses a sandbox mode string. It rejects empty and unknown values.
func ParseMode(s string) (Mode, error) {
	switch Mode(s) {
	case ModeOff:
		return ModeOff, nil
	case ModeReadOnly:
		return ModeReadOnly, nil
	case ModeWorkspaceWrite:
		return ModeWorkspaceWrite, nil
	default:
		return "", fmt.Errorf("%w: unknown mode %q (want %q, %q, or %q)", ErrInvalidSpec, s, ModeOff, ModeReadOnly, ModeWorkspaceWrite)
	}
}

// Valid reports whether m is a recognized sandbox mode.
func (m Mode) Valid() bool {
	return m == ModeOff || m == ModeReadOnly || m == ModeWorkspaceWrite
}

// String returns the mode name.
func (m Mode) String() string {
	return string(m)
}

// Network selects what network access a sandboxed process may use.
type Network string

const (
	// NetOn keeps host network access enabled.
	NetOn Network = "on"
	// NetProxyOnly restricts outbound traffic to configured proxy endpoints.
	NetProxyOnly Network = "proxy-only"
)

// ParseNetwork parses a sandbox network mode string. It rejects empty and unknown values.
func ParseNetwork(s string) (Network, error) {
	switch Network(s) {
	case NetOn:
		return NetOn, nil
	case NetProxyOnly:
		return NetProxyOnly, nil
	default:
		return "", fmt.Errorf("%w: unknown network %q (want %q or %q)", ErrInvalidSpec, s, NetOn, NetProxyOnly)
	}
}

// Valid reports whether n is a recognized network mode.
func (n Network) Valid() bool {
	return n == NetOn || n == NetProxyOnly
}

// String returns the network mode name.
func (n Network) String() string {
	return string(n)
}

// Spec describes the isolation boundaries for a single sandboxed command.
type Spec struct {
	Mode           Mode
	Network        Network
	Worktree       string
	RunDir         string
	AKHome         string
	AKSock         string
	AgentConfigDir string
	ScratchDir     string
	CacheDirs      []string
	Toolchains     []string
	MaskedPaths    []string
	// ProxyPorts lists localhost TCP ports allowed when Network is NetProxyOnly.
	// Applies to Seatbelt only; Linux bwrap uses ProxySockets with --unshare-net.
	ProxyPorts []int
	// ProxySockets lists Unix domain sockets allowed when Network is NetProxyOnly.
	ProxySockets []string
	EnvAllow     []string
	Command      []string
}

// Runner probes a sandbox backend and wraps a command to run inside it.
type Runner interface {
	Name() string
	Probe(ctx context.Context) error
	Wrap(cmd []string) ([]string, error)
}

// Validate checks that s is complete and safe to enforce. It refuses unknown
// modes, unknown network settings, relative paths, missing worktrees on
// non-off modes, paths that are not clean or are "/", writable grants that
// contain a read-only grant, invalid proxy ports, malformed env allowlist
// entries, and control characters in paths or arguments.
func (s Spec) Validate() error {
	if _, err := ParseMode(string(s.Mode)); err != nil {
		return err
	}
	if s.Mode == ModeOff {
		if s.Network != "" {
			if _, err := ParseNetwork(string(s.Network)); err != nil {
				return err
			}
		}
	} else {
		if _, err := ParseNetwork(string(s.Network)); err != nil {
			return err
		}
		if err := validateRequiredAbsPath("worktree", s.Worktree); err != nil {
			return err
		}
	}

	optionalPaths := []struct {
		field string
		value string
	}{
		{"worktree", s.Worktree},
		{"run_dir", s.RunDir},
		{"ak_home", s.AKHome},
		{"ak_sock", s.AKSock},
		{"agent_config_dir", s.AgentConfigDir},
		{"scratch_dir", s.ScratchDir},
	}
	for _, p := range optionalPaths {
		if p.value == "" {
			continue
		}
		if err := validateAbsPath(p.field, p.value); err != nil {
			return err
		}
	}

	slicePaths := []struct {
		field  string
		values []string
	}{
		{"cache_dirs", s.CacheDirs},
		{"toolchains", s.Toolchains},
		{"masked_paths", s.MaskedPaths},
		{"proxy_sockets", s.ProxySockets},
	}
	for _, sp := range slicePaths {
		for i, p := range sp.values {
			if err := validateRequiredAbsPath(fmt.Sprintf("%s[%d]", sp.field, i), p); err != nil {
				return err
			}
		}
	}

	if s.Mode != ModeOff {
		if err := s.validateGrantOverlap(); err != nil {
			return err
		}
	}

	for i, port := range s.ProxyPorts {
		if port < 1 || port > 65535 {
			return fmt.Errorf("%w: proxy_ports[%d]=%d out of range (1-65535)", ErrInvalidSpec, i, port)
		}
	}

	seenEnv := make(map[string]struct{}, len(s.EnvAllow))
	for i, entry := range s.EnvAllow {
		k, _, err := parseEnvEntry(entry)
		if err != nil {
			return fmt.Errorf("%w: env_allow[%d]: %v", ErrInvalidSpec, i, err)
		}
		if _, dup := seenEnv[k]; dup {
			return fmt.Errorf("%w: env_allow[%d]: duplicate key %q", ErrInvalidSpec, i, k)
		}
		seenEnv[k] = struct{}{}
	}

	if len(s.Command) > 0 && s.Command[0] == "" {
		return fmt.Errorf("%w: command[0] is empty", ErrInvalidSpec)
	}
	for i, arg := range s.Command {
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("%w: command[%d] contains NUL byte", ErrInvalidSpec, i)
		}
	}

	return nil
}

func validateRequiredAbsPath(field, p string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("%w: %s is required", ErrInvalidSpec, field)
	}
	return validateAbsPath(field, p)
}

func validateAbsPath(field, p string) error {
	if hasControlChar(p) {
		return fmt.Errorf("%w: %s contains control character", ErrInvalidSpec, field)
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("%w: %s must be absolute: %q", ErrInvalidSpec, field, p)
	}
	// A path with "..", "." or extra slashes can clean to a parent or to "/"
	// (for example "/usr/.." binds the whole root), so require the clean form.
	if filepath.Clean(p) != p {
		return fmt.Errorf("%w: %s must be a clean path: %q (clean form %q)", ErrInvalidSpec, field, p, filepath.Clean(p))
	}
	if p == "/" {
		return fmt.Errorf("%w: %s must not be the filesystem root", ErrInvalidSpec, field)
	}
	return nil
}

type grant struct {
	field string
	path  string
}

// validateGrantOverlap refuses a writable grant that equals or contains a
// read-only grant. bwrap would mount the writable parent over the read-only
// child, and Seatbelt allows add up, so the read-only grant would be writable
// on both backends. A writable grant inside a read-only one is fine.
func (s Spec) validateGrantOverlap() error {
	var rw, ro []grant
	if s.Mode == ModeWorkspaceWrite {
		rw = append(rw, grant{"worktree", s.Worktree})
	} else {
		ro = append(ro, grant{"worktree", s.Worktree})
	}
	if s.RunDir != "" {
		ro = append(ro, grant{"run_dir", s.RunDir})
	}
	for i, p := range s.Toolchains {
		ro = append(ro, grant{fmt.Sprintf("toolchains[%d]", i), p})
	}
	for _, g := range []grant{{"ak_sock", s.AKSock}, {"agent_config_dir", s.AgentConfigDir}, {"scratch_dir", s.ScratchDir}} {
		if g.path != "" {
			rw = append(rw, g)
		}
	}
	for i, p := range s.CacheDirs {
		rw = append(rw, grant{fmt.Sprintf("cache_dirs[%d]", i), p})
	}
	if s.Network == NetProxyOnly {
		for i, p := range s.ProxySockets {
			rw = append(rw, grant{fmt.Sprintf("proxy_sockets[%d]", i), p})
		}
	}
	for _, w := range rw {
		for _, r := range ro {
			if pathWithin(r.path, w.path) {
				return fmt.Errorf("%w: writable %s %q contains read-only %s %q", ErrInvalidSpec, w.field, w.path, r.field, r.path)
			}
		}
	}
	return nil
}

// pathWithin reports whether p equals dir or lies under it. Both are clean
// absolute paths.
func pathWithin(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+"/")
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func parseEnvEntry(entry string) (key, val string, err error) {
	key, val, ok := strings.Cut(entry, "=")
	if !ok {
		return "", "", fmt.Errorf("must be in K=V format")
	}
	if key == "" {
		return "", "", fmt.Errorf("empty key")
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isAlpha {
			return "", "", fmt.Errorf("invalid key %q", key)
		}
		if !isAlpha && !isDigit {
			return "", "", fmt.Errorf("invalid key %q", key)
		}
	}
	if strings.ContainsRune(val, 0) {
		return "", "", fmt.Errorf("value for %s contains NUL byte", key)
	}
	return key, val, nil
}

func sortedUniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		cleaned := filepath.Clean(s)
		if _, ok := seen[cleaned]; ok {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}
	sort.Strings(out)
	return out
}

func sortedUniqueInts(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[int]struct{}, len(in))
	out := make([]int, 0, len(in))
	for _, v := range in {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

func envValue(envAllow []string, name string) (string, bool) {
	for _, entry := range envAllow {
		k, v, err := parseEnvEntry(entry)
		if err == nil && k == name {
			return v, true
		}
	}
	return "", false
}
