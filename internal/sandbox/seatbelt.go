package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

const defaultSeatbeltBin = "/usr/bin/sandbox-exec"

// envBin clears the environment before sandbox-exec runs, so the sandboxed
// command sees only Spec.EnvAllow, as bwrap's --clearenv gives on Linux.
const envBin = "/usr/bin/env"

// seatbeltMachServices lists the launchd services a sandboxed command may look
// up. The names are plain ASCII, so %q quotes them as valid SBPL strings.
var seatbeltMachServices = []string{
	"com.apple.bsd.dirhelper",
	"com.apple.logd",
	"com.apple.securityd.xpc",
	"com.apple.SecurityServer",
	"com.apple.system.logger",
	"com.apple.system.notification_center",
	"com.apple.system.opendirectoryd.libinfo",
	"com.apple.system.opendirectoryd.membership",
	"com.apple.trustd.agent",
}

// BuildSeatbeltProfile constructs a strict macOS Seatbelt (SBPL) profile for
// spec. It starts with (deny default), resolves symlinks on emitted paths so
// they match Seatbelt's canonical path checks, hides $HOME and $AK_HOME unless
// specific subpaths are granted, limits outbound network in proxy-only mode to
// ProxyPorts and ProxySockets (plus AKSock when set), and applies MaskedPaths
// last for both file I/O and Unix socket outbound connects.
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

	// Basic process execution, signals within the sandbox (so shells can
	// signal their children), and sysctl reads.
	b.WriteString("(allow process-fork)\n")
	b.WriteString("(allow process-exec)\n")
	b.WriteString("(allow signal (target same-sandbox))\n")
	b.WriteString("(allow sysctl-read)\n\n")

	// Mach lookups only for the launchd services that command-line tools
	// need (logging, notifications, user and group lookups, keychain and
	// certificate trust). Everything else, such as LaunchServices and the
	// pasteboard, stays denied.
	b.WriteString("(allow mach-lookup\n")
	for _, name := range seatbeltMachServices {
		fmt.Fprintf(&b, "    (global-name %q)\n", name)
	}
	b.WriteString(")\n\n")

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
	// Allow literal reads on macOS's standard root symlinks (/etc, /tmp, /var) so
	// processes can resolve them without granting access to /private/tmp or /private/var.
	b.WriteString("(allow file-read* (literal \"/\"))\n")
	b.WriteString("(allow file-read*\n")
	for _, p := range []string{"/etc", "/tmp", "/var"} {
		q, err := sbplString(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "    (literal %s)\n", q)
	}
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
	canonDeny, err := canonicalPaths(denyPrefixes)
	if err != nil {
		return "", err
	}
	for _, p := range canonDeny {
		q, err := sbplString(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(deny file-read* file-write* (subpath %s))\n", q)
	}
	if len(canonDeny) > 0 {
		b.WriteByte('\n')
	}

	// Allow reading symlink nodes themselves when an allowed path differs from
	// its canonical target, so tools opening the symlinked path can traverse it
	// while Seatbelt still enforces all rules on the canonical target.
	allowSymlinkTraversal := func(orig, canon string) error {
		cleaned := filepath.Clean(orig)
		if cleaned == canon {
			return nil
		}
		q, err := sbplString(cleaned)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "(allow file-read* (literal %s))\n", q)
		return nil
	}

	// Toolchains are read-only.
	for _, orig := range sortedUniqueStrings(spec.Toolchains) {
		cp, err := canonicalPath(orig)
		if err != nil {
			return "", err
		}
		if err := allowSymlinkTraversal(orig, cp); err != nil {
			return "", err
		}
		q, err := sbplString(cp)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(allow file-read* (subpath %s))\n", q)
	}

	// Worktree: read-write in workspace-write mode, read-only in read-only mode.
	canonWT, err := canonicalPath(spec.Worktree)
	if err != nil {
		return "", err
	}
	if err := allowSymlinkTraversal(spec.Worktree, canonWT); err != nil {
		return "", err
	}
	wt, err := sbplString(canonWT)
	if err != nil {
		return "", err
	}
	if spec.Mode == ModeWorkspaceWrite {
		fmt.Fprintf(&b, "(allow file-read* file-write* (subpath %s))\n", wt)
	} else {
		fmt.Fprintf(&b, "(allow file-read* (subpath %s))\n", wt)
	}

	if spec.RunDir != "" {
		cp, err := canonicalPath(spec.RunDir)
		if err != nil {
			return "", err
		}
		if err := allowSymlinkTraversal(spec.RunDir, cp); err != nil {
			return "", err
		}
		q, err := sbplString(cp)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(allow file-read* (subpath %s))\n", q)
	}
	if spec.AKSock != "" {
		cp, err := canonicalPath(spec.AKSock)
		if err != nil {
			return "", err
		}
		if err := allowSymlinkTraversal(spec.AKSock, cp); err != nil {
			return "", err
		}
		q, err := sbplString(cp)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(allow file-read* file-write* (literal %s))\n", q)
	}
	if spec.AgentConfigDir != "" {
		cp, err := canonicalPath(spec.AgentConfigDir)
		if err != nil {
			return "", err
		}
		if err := allowSymlinkTraversal(spec.AgentConfigDir, cp); err != nil {
			return "", err
		}
		q, err := sbplString(cp)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(allow file-read* file-write* (subpath %s))\n", q)
	}
	if spec.ScratchDir != "" {
		cp, err := canonicalPath(spec.ScratchDir)
		if err != nil {
			return "", err
		}
		if err := allowSymlinkTraversal(spec.ScratchDir, cp); err != nil {
			return "", err
		}
		q, err := sbplString(cp)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(allow file-read* file-write* (subpath %s))\n", q)
	}
	for _, orig := range sortedUniqueStrings(spec.CacheDirs) {
		cp, err := canonicalPath(orig)
		if err != nil {
			return "", err
		}
		if err := allowSymlinkTraversal(orig, cp); err != nil {
			return "", err
		}
		q, err := sbplString(cp)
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
		canonSockets, err := canonicalPaths(sockets)
		if err != nil {
			return "", err
		}
		for _, sock := range canonSockets {
			q, err := sbplString(sock)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "(allow network-outbound (remote unix-socket (path-literal %s)))\n", q)
		}
	}

	// Emit MaskedPaths last because Seatbelt applies the last matching rule.
	// Also deny network-outbound to Unix sockets at or under masked paths so
	// NetOn mode cannot connect to a masked socket or to any socket inside a
	// masked directory.
	masked, err := canonicalPaths(spec.MaskedPaths)
	if err != nil {
		return "", err
	}
	if len(masked) > 0 {
		b.WriteByte('\n')
		for _, p := range masked {
			q, err := sbplString(p)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "(deny file-read* file-write* (subpath %s))\n", q)
			fmt.Fprintf(&b, "(deny network-outbound (remote unix-socket (subpath %s)))\n", q)
		}
	}

	return b.String(), nil
}

// canonicalPath resolves symlinks in p for Seatbelt, which evaluates canonical
// paths (for example /tmp -> /private/tmp and /var -> /private/var on macOS).
// For paths that do not exist yet, it walks up to the deepest existing ancestor,
// resolves symlinks on that ancestor, and reattaches the remaining components.
func canonicalPath(p string) (string, error) {
	cleaned := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("resolve symlinks for %q: %w", p, err)
	}

	var tail []string
	cur := cleaned
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent

		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("resolve symlinks for %q: %w", p, err)
		}
	}
}

func canonicalPaths(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		cp, err := canonicalPath(s)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[cp]; ok {
			continue
		}
		seen[cp] = struct{}{}
		out = append(out, cp)
	}
	sort.Strings(out)
	return out, nil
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

// Wrap returns the full argv that executes cmd under sandbox-exec with an
// environment holding only Spec.EnvAllow, sorted by key:
//
//	/usr/bin/env -i K=V ... /usr/bin/sandbox-exec -f <profile> -- cmd...
//
// If ProfilePath is empty, it writes a new 0600 profile file via WriteSeatbeltProfile.
func (r SeatbeltRunner) Wrap(cmd []string) ([]string, error) {
	if len(cmd) == 0 {
		return nil, fmt.Errorf("%w: command is empty", ErrInvalidSpec)
	}
	if err := r.Spec.Validate(); err != nil {
		return nil, err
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
	env := append([]string(nil), r.Spec.EnvAllow...)
	sort.Slice(env, func(i, j int) bool {
		ki, _, _ := strings.Cut(env[i], "=")
		kj, _, _ := strings.Cut(env[j], "=")
		return ki < kj
	})
	argv := make([]string, 0, 3+len(env)+len(args))
	argv = append(argv, envBin, "-i")
	argv = append(argv, env...)
	argv = append(argv, bin)
	return append(argv, args...), nil
}
