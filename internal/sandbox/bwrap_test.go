package sandbox

import (
	"context"
	"errors"
	"os"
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
	maskIdx := tripleIndex(args, "--ro-bind", "/dev/null", spec.MaskedPaths[0])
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

func TestBuildBwrapArgsMaskedPathsLstat(t *testing.T) {
	dir := t.TempDir()
	maskedDir := filepath.Join(dir, "secret-dir")
	if err := os.Mkdir(maskedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	maskedFile := filepath.Join(dir, "secret-file")
	if err := os.WriteFile(maskedFile, []byte("shh"), 0o600); err != nil {
		t.Fatal(err)
	}

	spec := Spec{
		Mode:        ModeWorkspaceWrite,
		Network:     NetProxyOnly,
		Worktree:    dir,
		MaskedPaths: []string{maskedDir, maskedFile},
	}
	args, err := BuildBwrapArgs(spec)
	if err != nil {
		t.Fatalf("BuildBwrapArgs error = %v", err)
	}
	if pairIndex(args, "--tmpfs", maskedDir) < 0 {
		t.Fatalf("directory masked path should use --tmpfs: %v", args)
	}
	if !hasTriple(args, "--ro-bind", "/dev/null", maskedFile) {
		t.Fatalf("file masked path should use --ro-bind /dev/null: %v", args)
	}

	// Unexpected lstat error (masked path under a regular file -> ENOTDIR) must fail closed.
	spec.MaskedPaths = []string{filepath.Join(maskedFile, "child")}
	if _, err := BuildBwrapArgs(spec); err == nil {
		t.Fatalf("expected error when os.Lstat fails with non-ENOENT")
	}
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
