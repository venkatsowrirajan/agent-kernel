package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

const defaultBwrapBin = "bwrap"

// BuildBwrapArgs constructs deterministic bubblewrap argv for spec.
// It denies $HOME and $AK_HOME by default, clears the environment, and passes
// only EnvAllow entries. It refuses ModeOff and any invalid spec.
//
// In NetProxyOnly mode, bwrap uses --unshare-net and binds only ProxySockets;
// Spec.ProxyPorts applies to Seatbelt only and is ignored here.
//
// BuildBwrapArgs inspects MaskedPaths on the host (see maskArgs), so its
// output depends on which masked paths exist when it runs.
func BuildBwrapArgs(spec Spec) ([]string, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if spec.Mode == ModeOff {
		return nil, fmt.Errorf("%w: cannot build bwrap args for mode %q", ErrInvalidSpec, ModeOff)
	}

	args := []string{
		"--die-with-parent",
		"--new-session",
		"--unshare-pid",
		"--unshare-ipc",
		"--unshare-uts",
	}
	if spec.Network == NetProxyOnly {
		args = append(args, "--unshare-net")
	}
	args = append(args, "--clearenv")

	// Minimal runtime filesystem and isolated /tmp.
	args = append(args,
		"--proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp",
	)

	// Read-only system runtime directories. Use --ro-bind-try so architectures
	// or distros lacking a given directory (such as /lib64 on arm64) still launch.
	sysRO := []string{
		"/usr",
		"/bin",
		"/sbin",
		"/lib",
		"/lib64",
		"/etc/ssl",
		"/etc/ca-certificates",
		"/etc/nsswitch.conf",
		"/etc/hosts",
		"/etc/ld.so.cache",
	}
	if spec.Network == NetOn {
		sysRO = append(sysRO, "/etc/resolv.conf")
	}
	for _, p := range sysRO {
		args = append(args, "--ro-bind-try", p, p)
	}

	// Hide $HOME and $AK_HOME before re-binding only the paths this lane needs.
	var hideDirs []string
	if home, ok := envValue(spec.EnvAllow, "HOME"); ok && filepath.IsAbs(home) {
		hideDirs = append(hideDirs, home)
	}
	if spec.AKHome != "" {
		hideDirs = append(hideDirs, spec.AKHome)
	}
	for _, dir := range sortedUniqueStrings(hideDirs) {
		args = append(args, "--tmpfs", dir)
	}

	// Toolchains are read-only.
	for _, p := range sortedUniqueStrings(spec.Toolchains) {
		args = append(args, "--ro-bind", p, p)
	}

	// Worktree: read-write in workspace-write mode, read-only in read-only mode.
	wt := filepath.Clean(spec.Worktree)
	if spec.Mode == ModeWorkspaceWrite {
		args = append(args, "--bind", wt, wt)
	} else {
		args = append(args, "--ro-bind", wt, wt)
	}

	if spec.RunDir != "" {
		p := filepath.Clean(spec.RunDir)
		args = append(args, "--ro-bind", p, p)
	}
	if spec.AKSock != "" {
		p := filepath.Clean(spec.AKSock)
		args = append(args, "--bind", p, p)
	}
	if spec.AgentConfigDir != "" {
		p := filepath.Clean(spec.AgentConfigDir)
		args = append(args, "--bind", p, p)
	}
	if spec.ScratchDir != "" {
		p := filepath.Clean(spec.ScratchDir)
		args = append(args, "--bind", p, p)
	}

	for _, p := range sortedUniqueStrings(spec.CacheDirs) {
		args = append(args, "--bind", p, p)
	}

	// Proxy Unix sockets must stay reachable when running in proxy-only mode.
	// Spec.ProxyPorts applies to Seatbelt only; bwrap isolates the net namespace
	// with --unshare-net and reaches proxies via ProxySockets.
	if spec.Network == NetProxyOnly {
		for _, p := range sortedUniqueStrings(spec.ProxySockets) {
			args = append(args, "--bind", p, p)
		}
	}

	// Mask explicitly denied paths after all binds so they cover paths inside
	// otherwise allowed prefixes. See maskArgs for how each path is handled.
	grants, err := resolveGrants(spec)
	if err != nil {
		return nil, err
	}
	masked := make(map[string]bool)
	for _, p := range sortedUniqueStrings(spec.MaskedPaths) {
		m, err := maskArgs(p, grants)
		if err != nil {
			return nil, err
		}
		// Two masked names can resolve to the same file: mount it once.
		for i := 0; i < len(m); {
			n := 2
			if m[i] == "--ro-bind" {
				n = 3
			}
			if dest := m[i+n-1]; !masked[dest] {
				masked[dest] = true
				args = append(args, m[i:i+n]...)
			}
			i += n
		}
	}

	// Pass only allowlisted environment variables in deterministic key order.
	envPairs := make([]envKV, 0, len(spec.EnvAllow))
	for _, entry := range spec.EnvAllow {
		k, v, err := parseEnvEntry(entry)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidSpec, err)
		}
		envPairs = append(envPairs, envKV{key: k, val: v})
	}
	sort.Slice(envPairs, func(i, j int) bool {
		return envPairs[i].key < envPairs[j].key
	})
	for _, kv := range envPairs {
		args = append(args, "--setenv", kv.key, kv.val)
	}

	args = append(args, "--chdir", wt)
	if len(spec.Command) > 0 {
		args = append(args, "--")
		args = append(args, spec.Command...)
	}
	return args, nil
}

// resolvedGrant is a path bound into the sandbox at dest, whose host
// target after resolving symlinks is real.
type resolvedGrant struct {
	dest string
	real string
}

// resolveGrants lists every path BuildBwrapArgs binds, with its resolved host
// target. Grants that don't exist on the host are left out: no masked path
// can resolve under them.
func resolveGrants(spec Spec) ([]resolvedGrant, error) {
	paths := append([]string{spec.Worktree, spec.RunDir, spec.AKSock, spec.AgentConfigDir, spec.ScratchDir}, spec.Toolchains...)
	paths = append(paths, spec.CacheDirs...)
	if spec.Network == NetProxyOnly {
		paths = append(paths, spec.ProxySockets...)
	}
	var out []resolvedGrant
	for _, p := range paths {
		if p == "" {
			continue
		}
		dest := filepath.Clean(p)
		real, err := filepath.EvalSymlinks(dest)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("resolve grant %q: %w", p, err)
		}
		out = append(out, resolvedGrant{dest: dest, real: real})
	}
	return out, nil
}

// maskArgs returns the bwrap arguments that hide masked path p.
//
// A mount destination must hold no symlinks: bwrap before 0.12.0 resolves
// absolute symlinks in a destination against its setup root, where they
// don't exist, and the launch dies. So maskArgs resolves p on the host and
// maps the target back under every grant that contains it. One file can be
// visible through several grants (a nested grant, or a grant that is a
// symlink into another), and each of those paths gets its own mask. Grants
// are bound at their unresolved paths, so a symlinked worktree parent gets
// the mask under the path the sandbox sees, not on a stub at the resolved
// path. A target under no grant is masked at its resolved path.
//
// A directory gets --tmpfs and anything else gets --ro-bind /dev/null. A
// path that does not exist (or a dangling symlink) is skipped. Masking it
// would make bwrap create a mount point, which fails inside a read-only bind
// and leaves an empty stub on the host inside a writable one. Other errors
// fail closed.
func maskArgs(p string, grants []resolvedGrant) ([]string, error) {
	target, err := filepath.EvalSymlinks(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("resolve masked path %q: %w", p, err)
	}
	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat masked path %q: %w", p, err)
	}
	var dests []string
	for _, g := range grants {
		if pathWithin(target, g.real) {
			dests = append(dests, g.dest+strings.TrimPrefix(target, g.real))
		}
	}
	if len(dests) == 0 {
		dests = []string{target}
	}
	var out []string
	for _, dest := range sortedUniqueStrings(dests) {
		if info.IsDir() {
			out = append(out, "--tmpfs", dest)
		} else {
			out = append(out, "--ro-bind", "/dev/null", dest)
		}
	}
	return out, nil
}

type envKV struct {
	key string
	val string
}

// ProbeBwrap verifies that bin exists and can execute a real minimal sandboxed
// command. Checking LookPath alone is not enough on kernels that advertise user
// namespaces yet reject bwrap at runtime.
func ProbeBwrap(ctx context.Context, bin string) error {
	if bin == "" {
		bin = defaultBwrapBin
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return fmt.Errorf("%w: bwrap binary %q not found (%v); use mode %q only if you want to run unconfined", ErrUnavailable, bin, err, ModeOff)
	}
	probeArgs := []string{
		"--die-with-parent",
		"--new-session",
		"--unshare-pid",
		"--unshare-ipc",
		"--unshare-uts",
		"--ro-bind", "/", "/",
		"--proc", "/proc",
		"--dev", "/dev",
		"--",
		"/bin/true",
	}
	cmd := exec.CommandContext(ctx, path, probeArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return fmt.Errorf("%w: bwrap probe failed (%v): %s; use mode %q only if you want to run unconfined", ErrUnavailable, err, detail, ModeOff)
		}
		return fmt.Errorf("%w: bwrap probe failed (%v); use mode %q only if you want to run unconfined", ErrUnavailable, err, ModeOff)
	}
	return nil
}

// BwrapRunner implements Runner using Linux bubblewrap.
type BwrapRunner struct {
	Bin  string
	Spec Spec
}

// Name returns the backend identifier.
func (r BwrapRunner) Name() string {
	return "bwrap"
}

// Probe runs ProbeBwrap against r.Bin.
func (r BwrapRunner) Probe(ctx context.Context) error {
	return ProbeBwrap(ctx, r.Bin)
}

// Wrap returns the full argv that executes cmd inside bubblewrap.
func (r BwrapRunner) Wrap(cmd []string) ([]string, error) {
	if len(cmd) == 0 {
		return nil, fmt.Errorf("%w: command is empty", ErrInvalidSpec)
	}
	spec := r.Spec
	spec.Command = append([]string(nil), cmd...)
	args, err := BuildBwrapArgs(spec)
	if err != nil {
		return nil, err
	}
	bin := r.Bin
	if bin == "" {
		bin = defaultBwrapBin
	}
	return append([]string{bin}, args...), nil
}
