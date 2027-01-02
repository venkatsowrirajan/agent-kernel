package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func bwrapTestSpec() Spec {
	return Spec{
		Mode:           ModeWorkspaceWrite,
		Network:        NetProxyOnly,
		Worktree:       "/home/alice/.agent-kernel/worktrees/lane1",
		RunDir:         "/home/alice/.agent-kernel/runs/lane1/1",
		AKHome:         "/home/alice/.agent-kernel",
		AKSock:         "/home/alice/.agent-kernel/runs/lane1/1/ak.sock",
		AgentConfigDir: "/home/alice/.agent-kernel/runs/lane1/1/agent",
		ScratchDir:     "/tmp/ak-run-1",
		CacheDirs:      []string{"/tmp/cache-b", "/tmp/cache-a"},
		Toolchains:     []string{"/opt/node", "/opt/go"},
		MaskedPaths:    []string{"/home/alice/.agent-kernel/worktrees/lane1/.env"},
		ProxySockets:   []string{"/tmp/ak-run-1/proxy.sock"},
		EnvAllow:       []string{"PATH=/usr/bin:/bin", "HOME=/home/alice"},
		Command:        []string{"/usr/bin/env"},
	}
}

func TestBuildBwrapArgsModesAndNetwork(t *testing.T) {
	spec := bwrapTestSpec()
	// Masked paths that do not exist are skipped, so mask a real file. Reach
	// it through a symlinked dir, as macOS's t.TempDir does through /var. No
	// grant holds it, so the mask goes at the resolved path.
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(base, "link", ".env")
	if err := os.WriteFile(secret, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretReal, err := filepath.EvalSymlinks(secret)
	if err != nil {
		t.Fatal(err)
	}
	spec.MaskedPaths = []string{secret}
	args, err := BuildBwrapArgs(spec)
	if err != nil {
		t.Fatalf("BuildBwrapArgs error = %v", err)
	}

	for _, flag := range []string{"--die-with-parent", "--new-session", "--unshare-pid", "--unshare-ipc", "--unshare-uts", "--unshare-net", "--clearenv"} {
		if !slices.Contains(args, flag) {
			t.Fatalf("missing flag %s in args: %v", flag, args)
		}
	}

	if !hasTriple(args, "--bind", spec.Worktree, spec.Worktree) {
		t.Fatalf("workspace-write should --bind worktree: %v", args)
	}
	if !hasTriple(args, "--ro-bind", spec.RunDir, spec.RunDir) {
		t.Fatalf("RunDir should be --ro-bind: %v", args)
	}
	if !hasTriple(args, "--bind", spec.AKSock, spec.AKSock) {
		t.Fatalf("AKSock should be --bind: %v", args)
	}
	if !hasTriple(args, "--bind", spec.AgentConfigDir, spec.AgentConfigDir) {
		t.Fatalf("AgentConfigDir should be --bind: %v", args)
	}
	if !hasTriple(args, "--bind", spec.ScratchDir, spec.ScratchDir) {
		t.Fatalf("ScratchDir should be --bind: %v", args)
	}
	if !hasTriple(args, "--bind", "/tmp/cache-a", "/tmp/cache-a") || !hasTriple(args, "--bind", "/tmp/cache-b", "/tmp/cache-b") {
		t.Fatalf("CacheDirs should be bound: %v", args)
	}
	if !hasTriple(args, "--ro-bind", "/opt/go", "/opt/go") || !hasTriple(args, "--ro-bind", "/opt/node", "/opt/node") {
		t.Fatalf("Toolchains should be --ro-bind: %v", args)
	}
	if !hasTriple(args, "--bind", "/tmp/ak-run-1/proxy.sock", "/tmp/ak-run-1/proxy.sock") {
		t.Fatalf("ProxySockets should be bound in proxy-only mode: %v", args)
	}

	// Ensure $HOME and $AK_HOME are masked with --tmpfs and never wholesale bound.
	if hasTriple(args, "--bind", "/home/alice", "/home/alice") || hasTriple(args, "--ro-bind", "/home/alice", "/home/alice") {
		t.Fatalf("HOME must not be bound wholesale: %v", args)
	}
	if hasTriple(args, "--bind", spec.AKHome, spec.AKHome) || hasTriple(args, "--ro-bind", spec.AKHome, spec.AKHome) {
		t.Fatalf("AK_HOME must not be bound wholesale: %v", args)
	}
	homeTmpfsIdx := pairIndex(args, "--tmpfs", "/home/alice")
	akTmpfsIdx := pairIndex(args, "--tmpfs", spec.AKHome)
	wtBindIdx := tripleIndex(args, "--bind", spec.Worktree, spec.Worktree)
	if homeTmpfsIdx < 0 || akTmpfsIdx < 0 {
		t.Fatalf("expected --tmpfs for HOME and AK_HOME: %v", args)
	}
	if homeTmpfsIdx > wtBindIdx || akTmpfsIdx > wtBindIdx {
		t.Fatalf("HOME and AK_HOME --tmpfs must precede worktree bind: %v", args)
	}

	// Masked path must appear after worktree bind.
	maskIdx := tripleIndex(args, "--ro-bind", "/dev/null", secretReal)
	if maskIdx < 0 || maskIdx < wtBindIdx {
		t.Fatalf("masked path should be applied after worktree bind: %v", args)
	}

	// EnvAllow should be deterministic and sorted by key.
	homeEnvIdx := tripleIndex(args, "--setenv", "HOME", "/home/alice")
	pathEnvIdx := tripleIndex(args, "--setenv", "PATH", "/usr/bin:/bin")
	if homeEnvIdx < 0 || pathEnvIdx < 0 || homeEnvIdx > pathEnvIdx {
		t.Fatalf("expected sorted --setenv HOME then PATH: %v", args)
	}

	// Trailing command.
	if got := args[len(args)-2:]; !reflect.DeepEqual(got, []string{"--", "/usr/bin/env"}) {
		t.Fatalf("unexpected trailing command %v", got)
	}

	// Read-only + NetOn.
	ro := spec
	ro.Mode = ModeReadOnly
	ro.Network = NetOn
	roArgs, err := BuildBwrapArgs(ro)
	if err != nil {
		t.Fatalf("BuildBwrapArgs read-only error = %v", err)
	}
	if slices.Contains(roArgs, "--unshare-net") {
		t.Fatalf("NetOn must not pass --unshare-net: %v", roArgs)
	}
	if !hasTriple(roArgs, "--ro-bind", ro.Worktree, ro.Worktree) {
		t.Fatalf("read-only must --ro-bind worktree: %v", roArgs)
	}
	if hasTriple(roArgs, "--bind", ro.Worktree, ro.Worktree) {
		t.Fatalf("read-only must not --bind worktree rw: %v", roArgs)
	}

	// DNS config is visible only with network on, and proxy sockets only in
	// proxy-only mode.
	if !hasTriple(roArgs, "--ro-bind-try", "/etc/resolv.conf", "/etc/resolv.conf") {
		t.Fatalf("NetOn should bind /etc/resolv.conf: %v", roArgs)
	}
	if slices.Contains(args, "/etc/resolv.conf") {
		t.Fatalf("proxy-only must not bind /etc/resolv.conf: %v", args)
	}
	if slices.Contains(roArgs, "/tmp/ak-run-1/proxy.sock") {
		t.Fatalf("NetOn must not bind ProxySockets: %v", roArgs)
	}
}

func TestBuildBwrapArgsRefusesOffAndDeterminism(t *testing.T) {
	if _, err := BuildBwrapArgs(Spec{Mode: ModeOff}); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("BuildBwrapArgs(ModeOff) error = %v, want ErrInvalidSpec", err)
	}

	a := bwrapTestSpec()
	b := bwrapTestSpec()
	b.Toolchains = []string{"/opt/go", "/opt/node"}
	b.CacheDirs = []string{"/tmp/cache-a", "/tmp/cache-b"}
	b.EnvAllow = []string{"HOME=/home/alice", "PATH=/usr/bin:/bin"}

	argsA, err := BuildBwrapArgs(a)
	if err != nil {
		t.Fatalf("argsA error = %v", err)
	}
	argsB, err := BuildBwrapArgs(b)
	if err != nil {
		t.Fatalf("argsB error = %v", err)
	}
	if !reflect.DeepEqual(argsA, argsB) {
		t.Fatalf("BuildBwrapArgs not deterministic:\nA=%v\nB=%v", argsA, argsB)
	}
}

func TestProbeBwrapFakeExecutable(t *testing.T) {
	dir := t.TempDir()
	okBin := filepath.Join(dir, "bwrap-ok")
	if err := os.WriteFile(okBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ProbeBwrap(context.Background(), okBin); err != nil {
		t.Fatalf("ProbeBwrap(ok) error = %v", err)
	}

	failBin := filepath.Join(dir, "bwrap-fail")
	if err := os.WriteFile(failBin, []byte("#!/bin/sh\necho 'setting up uid map: Permission denied' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := ProbeBwrap(context.Background(), failBin)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ProbeBwrap(fail) error = %v, want ErrUnavailable", err)
	}
	if !strings.Contains(err.Error(), "Permission denied") || !strings.Contains(err.Error(), `"off"`) {
		t.Fatalf("ProbeBwrap(fail) error should include detail and off escape: %v", err)
	}

	if err := ProbeBwrap(context.Background(), filepath.Join(dir, "missing")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ProbeBwrap(missing) error = %v, want ErrUnavailable", err)
	}
}

func TestBwrapRunnerWrap(t *testing.T) {
	r := BwrapRunner{Spec: bwrapTestSpec()}
	if r.Name() != "bwrap" {
		t.Fatalf("Name() = %q, want bwrap", r.Name())
	}
	argv, err := r.Wrap([]string{"/bin/echo", "hi"})
	if err != nil {
		t.Fatalf("Wrap error = %v", err)
	}
	if argv[0] != "bwrap" {
		t.Fatalf("argv[0] = %q, want bwrap", argv[0])
	}
	if got := argv[len(argv)-3:]; !reflect.DeepEqual(got, []string{"--", "/bin/echo", "hi"}) {
		t.Fatalf("unexpected wrapped command: %v", got)
	}
	if _, err := r.Wrap(nil); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("Wrap(nil) error = %v, want ErrInvalidSpec", err)
	}
}

func TestBuildBwrapArgsMaskedPaths(t *testing.T) {
	dir := t.TempDir()
	maskedDir := filepath.Join(dir, "secret-dir")
	if err := os.Mkdir(maskedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	maskedFile := filepath.Join(dir, "secret-file")
	if err := os.WriteFile(maskedFile, []byte("shh"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(dir, "dir-link")
	if err := os.Symlink(maskedDir, dirLink); err != nil {
		t.Fatal(err)
	}
	fileLink := filepath.Join(dir, "file-link")
	if err := os.Symlink(maskedFile, fileLink); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing", "file")
	// A symlinked parent, as when the worktree path runs through a symlink.
	parentLink := filepath.Join(dir, "parent-link")
	if err := os.Symlink(dir, parentLink); err != nil {
		t.Fatal(err)
	}

	// Outside every grant, as a system path would be.
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "f")
	if err := os.WriteFile(outsideFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// On macOS t.TempDir runs through the /var symlink.
	outsideReal, err := filepath.EvalSymlinks(outsideFile)
	if err != nil {
		t.Fatal(err)
	}
	outsideLink := filepath.Join(dir, "outside-link")
	if err := os.Symlink(outsideFile, outsideLink); err != nil {
		t.Fatal(err)
	}
	// A nested grant, whose bind covers its part of the worktree.
	nested := filepath.Join(dir, "cache")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	nestedFile := filepath.Join(nested, "token")
	if err := os.WriteFile(nestedFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	nestedLink := filepath.Join(outside, "nested-link")
	if err := os.Symlink(nested, nestedLink); err != nil {
		t.Fatal(err)
	}

	build := func(worktree string, masked ...string) []string {
		t.Helper()
		args, err := BuildBwrapArgs(Spec{
			Mode:        ModeReadOnly,
			Network:     NetProxyOnly,
			Worktree:    worktree,
			CacheDirs:   []string{nestedLink},
			MaskedPaths: masked,
		})
		if err != nil {
			t.Fatalf("BuildBwrapArgs(%v) error = %v", masked, err)
		}
		return args
	}

	// Mask destinations never hold a symlink, since bwrap before 0.12.0 can't
	// follow one. Targets map back under the grant path the sandbox sees.
	cases := []struct {
		name     string
		worktree string
		path     string
		want     []string
	}{
		{"directory", dir, maskedDir, []string{"--tmpfs", maskedDir}},
		{"file", dir, maskedFile, []string{"--ro-bind", "/dev/null", maskedFile}},
		{"symlink to directory", dir, dirLink, []string{"--tmpfs", maskedDir}},
		{"symlink to file", dir, fileLink, []string{"--ro-bind", "/dev/null", maskedFile}},
		{"symlinked path, plain worktree", dir, filepath.Join(parentLink, "secret-file"), []string{"--ro-bind", "/dev/null", maskedFile}},
		{"symlinked worktree parent", parentLink, filepath.Join(parentLink, "secret-file"), []string{"--ro-bind", "/dev/null", filepath.Join(parentLink, "secret-file")}},
		{"canonical path, symlinked worktree", parentLink, maskedFile, []string{"--ro-bind", "/dev/null", filepath.Join(parentLink, "secret-file")}},
		{"symlink in symlinked worktree", parentLink, filepath.Join(parentLink, "dir-link"), []string{"--tmpfs", filepath.Join(parentLink, "secret-dir")}},
		{"aliased grant masks every path", dir, nestedFile, []string{"--ro-bind", "/dev/null", nestedFile, "--ro-bind", "/dev/null", filepath.Join(nestedLink, "token")}},
		{"target outside grants", dir, outsideLink, []string{"--ro-bind", "/dev/null", outsideReal}},
		{"dangling symlink", dir, dangling, nil},
		{"missing", dir, missing, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := build(tc.worktree)
			args := build(tc.worktree, tc.path)
			// The mask goes right before --chdir, after every bind.
			chdir := slices.Index(args, "--chdir")
			got := args[len(base)-2 : chdir]
			if len(tc.want) == 0 && len(got) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("mask args = %v, want %v\nall: %v", got, tc.want, args)
			}
		})
	}

	// An unexpected error (masked path under a regular file: ENOTDIR) fails closed.
	if _, err := BuildBwrapArgs(Spec{
		Mode:        ModeReadOnly,
		Network:     NetProxyOnly,
		Worktree:    dir,
		MaskedPaths: []string{filepath.Join(maskedFile, "child")},
	}); err == nil {
		t.Fatalf("expected error when the masked path cannot be resolved")
	}
}

// TestBuildBwrapArgsMasksEveryExposedPath combines the masking cases that
// each broke on their own: a symlinked worktree parent, masked paths given
// through absolute symlinks, and files visible through several grants
// (nested and aliased). It models bwrap's mount table from the argv and
// checks every path at which the sandbox exposes a masked file.
func TestBuildBwrapArgsMasksEveryExposedPath(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mk := func(rel string, dir bool) string {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if dir {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(p, []byte("top-secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	link := func(rel, target string) string {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Host layout: the worktree lives at real/wt and is reached through the
	// symlinked parent wt-parent. Inside it, cache is also granted on its own
	// (nested), and alias/cache-link is a grant that points back at it.
	wtReal := mk("real/wt", true)
	wtParent := link("wt-parent", filepath.Join(root, "real"))
	wt := filepath.Join(wtParent, "wt")
	envFile := mk("real/wt/.env", false)
	secretDir := mk("real/wt/secret", true)
	mk("real/wt/secret/key", false)
	token := mk("real/wt/cache/token", false)
	nested := filepath.Join(wt, "cache")
	alias := link("alias/cache-link", filepath.Join(wtReal, "cache"))
	envLink := link("links/env", envFile)
	secretLink := link("links/secret", secretDir)
	tokenLink := link("links/token", token)

	cases := []struct {
		name   string
		masked []string
		files  []string // host files that must be hidden wherever exposed
	}{
		{"canonical paths", []string{envFile, secretDir, token}, []string{envFile, secretDir, token}},
		{"through symlinked parent", []string{filepath.Join(wt, ".env"), filepath.Join(wt, "secret"), filepath.Join(wt, "cache", "token")}, []string{envFile, secretDir, token}},
		{"absolute symlinks", []string{envLink, secretLink, tokenLink}, []string{envFile, secretDir, token}},
		{"through an aliased grant", []string{filepath.Join(alias, "token")}, []string{token}},
		{"through a nested grant", []string{filepath.Join(nested, "token")}, []string{token}},
		{"every name at once", []string{envFile, envLink, filepath.Join(wt, ".env"), tokenLink, filepath.Join(alias, "token"), secretLink}, []string{envFile, secretDir, token}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args, err := BuildBwrapArgs(Spec{
				Mode:        ModeWorkspaceWrite,
				Network:     NetProxyOnly,
				Worktree:    wt,
				CacheDirs:   []string{nested, alias},
				MaskedPaths: tc.masked,
			})
			if err != nil {
				t.Fatalf("BuildBwrapArgs error = %v", err)
			}
			mounts := parseMounts(t, args)
			for _, f := range tc.files {
				exposed := exposedAt(t, mounts, f)
				// token shows through the worktree, the nested grant and the alias.
				want := 1
				if f == token {
					want = 3
				}
				if len(exposed) != want {
					t.Fatalf("%s: exposed at %v, want %d paths", f, exposed, want)
				}
				for _, p := range exposed {
					if !hiddenAt(mounts, p) {
						t.Errorf("%s is readable in the sandbox at %s\nargs: %v", f, p, args)
					}
				}
			}
			// Mask destinations hold no host symlinks, which bwrap before
			// 0.12.0 can't follow. Grant paths are real dirs inside the box.
			for _, m := range mounts {
				if !m.mask {
					continue
				}
				if hasSymlinkBelowGrant(t, mounts, m.dest) {
					t.Errorf("mask destination %s runs through a symlink", m.dest)
				}
			}
		})
	}
}

type mount struct {
	src, dest string
	mask      bool
	dir       bool
}

// parseMounts reads the bind and tmpfs mounts from bwrap argv, in order.
func parseMounts(t *testing.T, args []string) []mount {
	t.Helper()
	var out []mount
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--bind", "--ro-bind", "--ro-bind-try":
			src, dest := args[i+1], args[i+2]
			out = append(out, mount{src: src, dest: dest, mask: src == "/dev/null"})
			i += 2
		case "--tmpfs":
			out = append(out, mount{dest: args[i+1], mask: true, dir: true})
			i++
		case "--setenv":
			i += 2
		case "--proc", "--dev", "--chdir":
			i++
		case "--":
			return out
		}
	}
	return out
}

// exposedAt lists the sandbox paths where host file f shows up through a
// bind mount whose source resolves to a directory containing f.
func exposedAt(t *testing.T, mounts []mount, f string) []string {
	t.Helper()
	var out []string
	for _, m := range mounts {
		if m.src == "" || m.mask {
			continue
		}
		real, err := filepath.EvalSymlinks(m.src)
		if err != nil {
			continue
		}
		if pathWithin(f, real) {
			out = append(out, m.dest+strings.TrimPrefix(f, real))
		}
	}
	return out
}

// hiddenAt reports whether sandbox path p is covered by a mask: the mount
// that wins at p (deepest destination, then last) must be a mask, and a file
// mask must sit exactly at p.
func hiddenAt(mounts []mount, p string) bool {
	win := -1
	for i, m := range mounts {
		if !pathWithin(p, m.dest) {
			continue
		}
		if win < 0 || len(m.dest) >= len(mounts[win].dest) {
			win = i
		}
	}
	if win < 0 {
		return false
	}
	m := mounts[win]
	return m.mask && (m.dir || m.dest == p)
}

// hasSymlinkBelowGrant reports whether dest, below the grant mount that
// contains it, passes through a symlink on the host. The grant path itself is
// created as a real directory inside the sandbox, so only the part under it
// matters.
func hasSymlinkBelowGrant(t *testing.T, mounts []mount, dest string) bool {
	t.Helper()
	for _, m := range mounts {
		if m.mask || m.src == "" || !pathWithin(dest, m.dest) || dest == m.dest {
			continue
		}
		real, err := filepath.EvalSymlinks(m.src)
		if err != nil {
			continue
		}
		cur := real
		for _, part := range strings.Split(strings.TrimPrefix(dest, m.dest+"/"), "/") {
			cur = filepath.Join(cur, part)
			info, err := os.Lstat(cur)
			if err == nil && info.Mode()&os.ModeSymlink != 0 {
				return true
			}
		}
	}
	return false
}

// TestBwrapLive runs real bwrap. It skips where bwrap can't create a sandbox,
// such as hosts and CI runners without unprivileged user namespaces.
func TestBwrapLive(t *testing.T) {
	if err := ProbeBwrap(context.Background(), ""); err != nil {
		t.Skipf("bwrap unavailable: %v", err)
	}
	base := t.TempDir()
	wt := filepath.Join(base, "wt")
	secretDir := filepath.Join(wt, "secret-dir")
	if err := os.MkdirAll(secretDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, "key"), []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "secret.env"), []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretDir, filepath.Join(wt, "link")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AK_SANDBOX_LEAK", "leaked")

	runIn := func(t *testing.T, mode Mode, worktree string, masked []string, script string) (string, error) {
		t.Helper()
		// NetOn, because ProbeBwrap does not check --unshare-net yet.
		r := BwrapRunner{Spec: Spec{
			Mode:        mode,
			Network:     NetOn,
			Worktree:    worktree,
			MaskedPaths: masked,
			EnvAllow:    []string{"PATH=/usr/bin:/bin"},
		}}
		argv, err := r.Wrap([]string{"/bin/sh", "-c", script})
		if err != nil {
			t.Fatalf("Wrap error = %v", err)
		}
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
		return string(out), err
	}
	run := func(t *testing.T, mode Mode, script string) (string, error) {
		t.Helper()
		return runIn(t, mode, wt, []string{
			filepath.Join(wt, "link"),
			filepath.Join(wt, "secret.env"),
			filepath.Join(wt, "missing.env"),
		}, script)
	}

	t.Run("read-only", func(t *testing.T) {
		// A missing masked path inside a read-only worktree must not stop the launch.
		out, err := run(t, ModeReadOnly, `cat secret.env; ls secret-dir; echo "env=$AK_SANDBOX_LEAK"; if touch new.txt 2>/dev/null; then echo wrote; fi`)
		if err != nil {
			t.Fatalf("sandboxed run failed (%v): %s", err, out)
		}
		if strings.Contains(out, "top-secret") || strings.Contains(out, "key") {
			t.Fatalf("masked content visible: %q", out)
		}
		if strings.Contains(out, "leaked") {
			t.Fatalf("host environment leaked: %q", out)
		}
		if strings.Contains(out, "wrote") {
			t.Fatalf("read-only worktree was writable: %q", out)
		}
	})

	t.Run("workspace-write", func(t *testing.T) {
		out, err := run(t, ModeWorkspaceWrite, `echo hi > new.txt && cat link/key 2>/dev/null; true`)
		if err != nil {
			t.Fatalf("sandboxed run failed (%v): %s", err, out)
		}
		if strings.Contains(out, "top-secret") {
			t.Fatalf("masked content visible through symlink: %q", out)
		}
		if data, err := os.ReadFile(filepath.Join(wt, "new.txt")); err != nil || string(data) != "hi\n" {
			t.Fatalf("worktree write = %q, %v", data, err)
		}
		// Skipped missing masked paths leave no stub on the host.
		if _, err := os.Lstat(filepath.Join(wt, "missing.env")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing masked path left a host stub: %v", err)
		}
	})

	t.Run("symlinked worktree parent", func(t *testing.T) {
		// The worktree is reached through a symlink, so grants and masks are
		// bound at the unresolved path inside the sandbox.
		wtLink := filepath.Join(base, "wt-link")
		if err := os.Symlink(wt, wtLink); err != nil {
			t.Fatal(err)
		}
		masked := []string{filepath.Join(wtLink, "secret.env"), filepath.Join(wtLink, "secret-dir")}
		out, err := runIn(t, ModeReadOnly, wtLink, masked, `cat secret.env; ls secret-dir; true`)
		if err != nil {
			t.Fatalf("sandboxed run failed (%v): %s", err, out)
		}
		if strings.Contains(out, "top-secret") || strings.Contains(out, "key") {
			t.Fatalf("masked content visible through symlinked parent: %q", out)
		}
	})
}

func hasTriple(args []string, a, b, c string) bool {
	return tripleIndex(args, a, b, c) >= 0
}

func tripleIndex(args []string, a, b, c string) int {
	for i := 0; i+2 < len(args); i++ {
		if args[i] == a && args[i+1] == b && args[i+2] == c {
			return i
		}
	}
	return -1
}

func pairIndex(args []string, a, b string) int {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == a && args[i+1] == b {
			return i
		}
	}
	return -1
}
