package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const defaultSeatbeltBin = "/usr/bin/sandbox-exec"

// BuildSeatbeltProfile constructs a strict macOS Seatbelt (SBPL) profile for
// spec. It starts with (deny default), hides $HOME and $AK_HOME unless specific
// subpaths are granted, applies MaskedPaths last so they override allowed
// prefixes, and limits outbound network in proxy-only mode to ProxyPorts and
// ProxySockets (plus AKSock when set).
func BuildSeatbeltProfile(spec Spec) (string, error) {
	if err := spec.Validate(); err != nil {
		return "", err
	}
	if spec.Mode == ModeOff {
		return "", fmt.Errorf("%w: cannot build seatbelt profile for mode %q", ErrInvalidSpec, ModeOff)
	}

	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(deny default)\n\n")

	// Basic process execution, self-signals, sysctl reads, and Mach lookups.
	b.WriteString("(allow process-fork)\n")
	b.WriteString("(allow process-exec)\n")
	b.WriteString("(allow signal (target self))\n")
	b.WriteString("(allow sysctl-read)\n")
	b.WriteString("(allow mach-lookup)\n\n")

	// Standard device nodes needed by shells and language runtimes.
	b.WriteString("(allow file-read* file-write*\n")
	b.WriteString("    (literal \"/dev/null\")\n")
	b.WriteString("    (literal \"/dev/zero\")\n")
	b.WriteString("    (literal \"/dev/random\")\n")
	b.WriteString("    (literal \"/dev/urandom\")\n")
	b.WriteString("    (literal \"/dev/tty\")\n")
	b.WriteString("    (literal \"/dev/dtracehelper\"))\n\n")

	// Read-only system libraries, frameworks, and runtime metadata.
	// Modern macOS dyld/libSystem requires file-read* on "/" itself (not just metadata).
	b.WriteString("(allow file-read* (literal \"/\"))\n")
	b.WriteString("(allow file-read*\n")
	for _, p := range []string{
		"/System",
		"/usr",
		"/bin",
		"/sbin",
		"/Library",
		"/private/etc",
		"/private/var/db/dyld",
		"/dev",
	} {
		q, err := sbplString(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "    (subpath %s)\n", q)
	}
	b.WriteString(")\n\n")

	// Deny $HOME and $AK_HOME before granting specific subpaths back.
	var denyPrefixes []string
	if home, ok := envValue(spec.EnvAllow, "HOME"); ok && filepath.IsAbs(home) {
		denyPrefixes = append(denyPrefixes, home)
	}
	if spec.AKHome != "" {
		denyPrefixes = append(denyPrefixes, spec.AKHome)
	}
	for _, p := range sortedUniqueStrings(denyPrefixes) {
		q, err := sbplString(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(deny file-read* file-write* (subpath %s))\n", q)
	}
	if len(denyPrefixes) > 0 {
		b.WriteByte('\n')
	}

	// Toolchains are read-only.
	for _, p := range sortedUniqueStrings(spec.Toolchains) {
		q, err := sbplString(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(allow file-read* (subpath %s))\n", q)
	}

	// Worktree: read-write in workspace-write mode, read-only in read-only mode.
	wt, err := sbplString(filepath.Clean(spec.Worktree))
	if err != nil {
		return "", err
	}
	if spec.Mode == ModeWorkspaceWrite {
		fmt.Fprintf(&b, "(allow file-read* file-write* (subpath %s))\n", wt)
	} else {
		fmt.Fprintf(&b, "(allow file-read* (subpath %s))\n", wt)
	}

	if spec.RunDir != "" {
		q, err := sbplString(filepath.Clean(spec.RunDir))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(allow file-read* (subpath %s))\n", q)
	}
	if spec.AKSock != "" {
		q, err := sbplString(filepath.Clean(spec.AKSock))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(allow file-read* file-write* (literal %s))\n", q)
	}
	if spec.AgentConfigDir != "" {
		q, err := sbplString(filepath.Clean(spec.AgentConfigDir))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(allow file-read* file-write* (subpath %s))\n", q)
	}
	if spec.ScratchDir != "" {
		q, err := sbplString(filepath.Clean(spec.ScratchDir))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(allow file-read* file-write* (subpath %s))\n", q)
	}
	for _, p := range sortedUniqueStrings(spec.CacheDirs) {
		q, err := sbplString(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(allow file-read* file-write* (subpath %s))\n", q)
	}

	b.WriteByte('\n')

	// Network policy.
	switch spec.Network {
	case NetOn:
		b.WriteString("(allow network-outbound)\n")
		b.WriteString("(allow network-inbound (local ip \"localhost:*\"))\n")
		b.WriteString("(allow network-bind (local ip \"localhost:*\"))\n")
	case NetProxyOnly:
		b.WriteString("(deny network*)\n")
		for _, port := range sortedUniqueInts(spec.ProxyPorts) {
			fmt.Fprintf(&b, "(allow network-outbound (remote tcp \"localhost:%d\"))\n", port)
		}
		var sockets []string
		sockets = append(sockets, spec.ProxySockets...)
		if spec.AKSock != "" {
			sockets = append(sockets, spec.AKSock)
		}
		for _, sock := range sortedUniqueStrings(sockets) {
			q, err := sbplString(sock)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "(allow network-outbound (remote unix-socket (path-literal %s)))\n", q)
		}
	}

	// Emit MaskedPaths last because Seatbelt applies the last matching rule.
	masked := sortedUniqueStrings(spec.MaskedPaths)
	if len(masked) > 0 {
		b.WriteByte('\n')
		for _, p := range masked {
			q, err := sbplString(p)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "(deny file-read* file-write* (subpath %s))\n", q)
		}
	}

	return b.String(), nil
}

// sbplString quotes s as an SBPL string literal. It rejects NUL and ASCII
// control characters and escapes backslashes and double quotes.
func sbplString(s string) (string, error) {
	if hasControlChar(s) {
		return "", fmt.Errorf("%w: SBPL string contains control character", ErrInvalidSpec)
	}
	escaped := strings.ReplaceAll(s, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`, nil
}

// WriteSeatbeltProfile builds the SBPL profile for spec and writes it with
// mode 0600 inside spec.RunDir (or os.TempDir when RunDir is empty).
func WriteSeatbeltProfile(spec Spec) (string, error) {
	profile, err := BuildSeatbeltProfile(spec)
	if err != nil {
		return "", err
	}
	dir := spec.RunDir
	if dir == "" {
		dir = os.TempDir()
	}
	f, err := os.CreateTemp(dir, "ak-seatbelt-*.sb")
	if err != nil {
		return "", fmt.Errorf("create seatbelt profile in %s: %w", dir, err)
	}
	path := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("chmod seatbelt profile %s: %w", path, err)
	}
	if _, err := f.WriteString(profile); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("write seatbelt profile %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close seatbelt profile %s: %w", path, err)
	}
	return path, nil
}

// BuildSeatbeltArgs builds the sandbox-exec arguments to run cmd with profilePath.
func BuildSeatbeltArgs(profilePath string, cmd []string) ([]string, error) {
	if strings.TrimSpace(profilePath) == "" {
		return nil, fmt.Errorf("%w: seatbelt profile path is empty", ErrInvalidSpec)
	}
	if len(cmd) == 0 {
		return nil, fmt.Errorf("%w: command is empty", ErrInvalidSpec)
	}
	args := make([]string, 0, len(cmd)+3)
	args = append(args, "-f", profilePath, "--")
	args = append(args, cmd...)
	return args, nil
}

// ProbeSeatbelt verifies that sandbox-exec can enforce a minimal profile on
// macOS. On non-darwin platforms it returns an ErrUnavailable error immediately.
func ProbeSeatbelt(ctx context.Context, bin string) error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("%w: seatbelt is only supported on macOS (got %s); use mode %q only if you want to run unconfined", ErrUnavailable, runtime.GOOS, ModeOff)
	}
	if bin == "" {
		bin = defaultSeatbeltBin
	}
	cmd := exec.CommandContext(ctx, bin, "-p", "(version 1)(allow default)", "/usr/bin/true")
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return fmt.Errorf("%w: seatbelt probe failed (%v): %s; use mode %q only if you want to run unconfined", ErrUnavailable, err, detail, ModeOff)
		}
		return fmt.Errorf("%w: seatbelt probe failed (%v); use mode %q only if you want to run unconfined", ErrUnavailable, err, ModeOff)
	}
	return nil
}

// SeatbeltRunner implements Runner using macOS sandbox-exec.
type SeatbeltRunner struct {
	Bin         string
	Spec        Spec
	ProfilePath string
}

// Name returns the backend identifier.
func (r SeatbeltRunner) Name() string {
	return "seatbelt"
}

// Probe runs ProbeSeatbelt against r.Bin.
func (r SeatbeltRunner) Probe(ctx context.Context) error {
	return ProbeSeatbelt(ctx, r.Bin)
}

// Wrap returns the full argv that executes cmd under sandbox-exec.
// If ProfilePath is empty, it writes a new 0600 profile file via WriteSeatbeltProfile.
func (r SeatbeltRunner) Wrap(cmd []string) ([]string, error) {
	if len(cmd) == 0 {
		return nil, fmt.Errorf("%w: command is empty", ErrInvalidSpec)
	}
	profilePath := r.ProfilePath
	if profilePath == "" {
		var err error
		profilePath, err = WriteSeatbeltProfile(r.Spec)
		if err != nil {
			return nil, err
		}
	}
	args, err := BuildSeatbeltArgs(profilePath, cmd)
	if err != nil {
		return nil, err
	}
	bin := r.Bin
	if bin == "" {
		bin = defaultSeatbeltBin
	}
	return append([]string{bin}, args...), nil
}
