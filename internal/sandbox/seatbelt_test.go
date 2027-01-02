package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func seatbeltTestSpec() Spec {
	return Spec{
		Mode:           ModeWorkspaceWrite,
		Network:        NetProxyOnly,
		Worktree:       "/Users/alice/.agent-kernel/worktrees/lane1",
		RunDir:         "/Users/alice/.agent-kernel/runs/lane1/1",
		AKHome:         "/Users/alice/.agent-kernel",
		AKSock:         "/Users/alice/.agent-kernel/runs/lane1/1/ak.sock",
		AgentConfigDir: "/Users/alice/.agent-kernel/runs/lane1/1/agent",
		ScratchDir:     "/private/tmp/ak-run-1",
		CacheDirs:      []string{"/private/tmp/cache-b", "/private/tmp/cache-a"},
		Toolchains:     []string{"/opt/homebrew"},
		MaskedPaths:    []string{"/Users/alice/.agent-kernel/worktrees/lane1/.env"},
		ProxyPorts:     []int{18080, 18081},
		ProxySockets:   []string{"/private/tmp/ak-run-1/proxy.sock"},
		EnvAllow:       []string{"HOME=/Users/alice", "PATH=/usr/bin:/bin"},
	}
}

func TestBuildSeatbeltProfileModesAndNetwork(t *testing.T) {
	spec := seatbeltTestSpec()
	prof, err := BuildSeatbeltProfile(spec)
	if err != nil {
		t.Fatalf("BuildSeatbeltProfile error = %v", err)
	}

	for _, want := range []string{
		"(version 1)",
		"(deny default)",
		"(allow process-fork)",
		"(allow process-exec)",
		"(allow sysctl-read)",
		`(literal "/dev/null")`,
		`(literal "/dev/urandom")`,
		`(literal "/dev/tty")`,
		`(subpath "/opt/homebrew")`,
		`(deny file-read* file-write* (subpath "/Users/alice"))`,
		`(deny file-read* file-write* (subpath "/Users/alice/.agent-kernel"))`,
		`(allow file-read* file-write* (subpath "/Users/alice/.agent-kernel/worktrees/lane1"))`,
		`(allow file-read* (subpath "/Users/alice/.agent-kernel/runs/lane1/1"))`,
		`(allow file-read* file-write* (literal "/Users/alice/.agent-kernel/runs/lane1/1/ak.sock"))`,
		`(allow file-read* file-write* (subpath "/Users/alice/.agent-kernel/runs/lane1/1/agent"))`,
		`(allow file-read* file-write* (subpath "/private/tmp/ak-run-1"))`,
		`(allow file-read* file-write* (subpath "/private/tmp/cache-a"))`,
		`(allow file-read* file-write* (subpath "/private/tmp/cache-b"))`,
		"(deny network*)",
		`(allow network-outbound (remote tcp "localhost:18080"))`,
		`(allow network-outbound (remote tcp "localhost:18081"))`,
		`(allow network-outbound (remote unix-socket (path-literal "/private/tmp/ak-run-1/proxy.sock")))`,
		`(allow network-outbound (remote unix-socket (path-literal "/Users/alice/.agent-kernel/runs/lane1/1/ak.sock")))`,
	} {
		if !strings.Contains(prof, want) {
			t.Fatalf("profile missing %s:\n%s", want, prof)
		}
	}

	// Masked path must appear after worktree allow rule so Seatbelt denies it.
	allowIdx := strings.Index(prof, `(allow file-read* file-write* (subpath "/Users/alice/.agent-kernel/worktrees/lane1"))`)
	denyIdx := strings.Index(prof, `(deny file-read* file-write* (subpath "/Users/alice/.agent-kernel/worktrees/lane1/.env"))`)
	denySockIdx := strings.Index(prof, `(deny network-outbound (remote unix-socket (subpath "/Users/alice/.agent-kernel/worktrees/lane1/.env")))`)
	if denyIdx < 0 || denyIdx < allowIdx {
		t.Fatalf("masked path deny must follow worktree allow (allow=%d deny=%d):\n%s", allowIdx, denyIdx, prof)
	}
	if denySockIdx < 0 || denySockIdx < allowIdx {
		t.Fatalf("masked path unix-socket deny must follow worktree allow (allow=%d denySock=%d):\n%s", allowIdx, denySockIdx, prof)
	}

	// Read-only + NetOn.
	ro := spec
	ro.Mode = ModeReadOnly
	ro.Network = NetOn
	roProf, err := BuildSeatbeltProfile(ro)
	if err != nil {
		t.Fatalf("BuildSeatbeltProfile(ro) error = %v", err)
	}
	if !strings.Contains(roProf, `(allow file-read* (subpath "/Users/alice/.agent-kernel/worktrees/lane1"))`) {
		t.Fatalf("read-only must allow read-only worktree:\n%s", roProf)
	}
	if strings.Contains(roProf, `(allow file-read* file-write* (subpath "/Users/alice/.agent-kernel/worktrees/lane1"))`) {
		t.Fatalf("read-only must not allow rw worktree:\n%s", roProf)
	}
	netOnIdx := strings.Index(roProf, "(allow network-outbound)")
	roDenySockIdx := strings.Index(roProf, `(deny network-outbound (remote unix-socket (subpath "/Users/alice/.agent-kernel/worktrees/lane1/.env")))`)
	if netOnIdx < 0 || strings.Contains(roProf, "(deny network*)") {
		t.Fatalf("NetOn should allow outbound network:\n%s", roProf)
	}
	if roDenySockIdx < 0 || roDenySockIdx < netOnIdx {
		t.Fatalf("NetOn must still deny masked unix socket after allow network-outbound:\n%s", roProf)
	}

	if _, err := BuildSeatbeltProfile(Spec{Mode: ModeOff}); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("BuildSeatbeltProfile(ModeOff) error = %v, want ErrInvalidSpec", err)
	}
}

func TestSBPLStringEscaping(t *testing.T) {
	got, err := sbplString(`/tmp/a"b\c`)
	if err != nil {
		t.Fatalf("sbplString error = %v", err)
	}
	want := `"/tmp/a\"b\\c"`
	if got != want {
		t.Fatalf("sbplString = %s, want %s", got, want)
	}

	for _, bad := range []string{"/tmp/a\x00b", "/tmp/a\nb", "/tmp/a\tb"} {
		if _, err := sbplString(bad); !errors.Is(err, ErrInvalidSpec) {
			t.Fatalf("sbplString(%q) error = %v, want ErrInvalidSpec", bad, err)
		}
	}

	spec := seatbeltTestSpec()
	spec.MaskedPaths = []string{`/Users/alice/.agent-kernel/worktrees/lane1/a"b\c`}
	prof, err := BuildSeatbeltProfile(spec)
	if err != nil {
		t.Fatalf("BuildSeatbeltProfile escaping error = %v", err)
	}
	if !strings.Contains(prof, `(deny file-read* file-write* (subpath "/Users/alice/.agent-kernel/worktrees/lane1/a\"b\\c"))`) {
		t.Fatalf("expected escaped masked path in profile:\n%s", prof)
	}
}

func TestWriteSeatbeltProfileAndRunnerWrap(t *testing.T) {
	runDir := t.TempDir()
	spec := seatbeltTestSpec()
	spec.RunDir = runDir

	path, err := WriteSeatbeltProfile(spec)
	if err != nil {
		t.Fatalf("WriteSeatbeltProfile error = %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat profile: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("profile perm = %o, want 0600", perm)
	}

	args, err := BuildSeatbeltArgs(path, []string{"/bin/echo", "ok"})
	if err != nil {
		t.Fatalf("BuildSeatbeltArgs error = %v", err)
	}
	want := []string{"-f", path, "--", "/bin/echo", "ok"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("BuildSeatbeltArgs = %v, want %v", args, want)
	}

	r := SeatbeltRunner{Spec: spec}
	if r.Name() != "seatbelt" {
		t.Fatalf("Name() = %q, want seatbelt", r.Name())
	}
	argv, err := r.Wrap([]string{"/usr/bin/true"})
	if err != nil {
		t.Fatalf("Wrap error = %v", err)
	}
	// The environment is cleared and rebuilt from EnvAllow, sorted by key,
	// before sandbox-exec runs.
	wantArgv := []string{envBin, "-i", "HOME=/Users/alice", "PATH=/usr/bin:/bin", defaultSeatbeltBin, "-f", argv[6], "--", "/usr/bin/true"}
	if !reflect.DeepEqual(argv, wantArgv) {
		t.Fatalf("Wrap argv = %v, want %v", argv, wantArgv)
	}

	// No EnvAllow still clears the environment.
	r.Spec.EnvAllow = nil
	r.ProfilePath = path
	argv, err = r.Wrap([]string{"/usr/bin/true"})
	if err != nil {
		t.Fatalf("Wrap(no env) error = %v", err)
	}
	if want := []string{envBin, "-i", defaultSeatbeltBin, "-f", path, "--", "/usr/bin/true"}; !reflect.DeepEqual(argv, want) {
		t.Fatalf("Wrap(no env) argv = %v, want %v", argv, want)
	}

	// A preset ProfilePath does not skip spec validation.
	r.Spec.EnvAllow = []string{"BAD"}
	if _, err := r.Wrap([]string{"/usr/bin/true"}); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("Wrap(bad env) error = %v, want ErrInvalidSpec", err)
	}
}

func TestSeatbeltProfileMachAndSignals(t *testing.T) {
	prof, err := BuildSeatbeltProfile(seatbeltTestSpec())
	if err != nil {
		t.Fatalf("BuildSeatbeltProfile error = %v", err)
	}
	if strings.Contains(prof, "(allow mach-lookup)\n") {
		t.Fatalf("mach-lookup must be limited to named services:\n%s", prof)
	}
	for _, want := range []string{
		"(allow mach-lookup\n",
		`(global-name "com.apple.system.logger")`,
		`(global-name "com.apple.trustd.agent")`,
		"(allow signal (target same-sandbox))",
	} {
		if !strings.Contains(prof, want) {
			t.Fatalf("profile missing %s:\n%s", want, prof)
		}
	}
	for _, banned := range []string{"com.apple.coreservices.launchservicesd", "com.apple.pasteboard", "(target self)"} {
		if strings.Contains(prof, banned) {
			t.Fatalf("profile must not contain %s:\n%s", banned, prof)
		}
	}
}

func TestProbeSeatbeltOffDarwin(t *testing.T) {
	if runtime.GOOS == "darwin" {
		return // TestProbeSeatbeltLive and TestProbeSeatbeltFailingBinary cover darwin.
	}
	if err := ProbeSeatbelt(context.Background(), "/usr/bin/true"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ProbeSeatbelt off darwin error = %v, want ErrUnavailable", err)
	}
}

func TestCanonicalPathAndSymlinkProfile(t *testing.T) {
	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	realDir := filepath.Join(realBase, "real")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(realBase, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}

	gotExisting, err := canonicalPath(linkDir)
	if err != nil {
		t.Fatalf("canonicalPath(existing) error = %v", err)
	}
	if gotExisting != realDir {
		t.Fatalf("canonicalPath(existing) = %q, want %q", gotExisting, realDir)
	}

	missingChild := filepath.Join(linkDir, "not-yet", "secret.env")
	gotMissing, err := canonicalPath(missingChild)
	if err != nil {
		t.Fatalf("canonicalPath(missing) error = %v", err)
	}
	wantMissing := filepath.Join(realDir, "not-yet", "secret.env")
	if gotMissing != wantMissing {
		t.Fatalf("canonicalPath(missing) = %q, want %q", gotMissing, wantMissing)
	}

	spec := Spec{
		Mode:         ModeWorkspaceWrite,
		Network:      NetProxyOnly,
		Worktree:     linkDir,
		MaskedPaths:  []string{missingChild},
		ProxySockets: []string{filepath.Join(linkDir, "proxy.sock")},
	}
	prof, err := BuildSeatbeltProfile(spec)
	if err != nil {
		t.Fatalf("BuildSeatbeltProfile error = %v", err)
	}
	if !strings.Contains(prof, `(allow file-read* file-write* (subpath "`+realDir+`"))`) {
		t.Fatalf("expected canonical worktree path %s in profile:\n%s", realDir, prof)
	}
	if !strings.Contains(prof, `(deny file-read* file-write* (subpath "`+wantMissing+`"))`) {
		t.Fatalf("expected canonical masked path %s in profile:\n%s", wantMissing, prof)
	}
	if !strings.Contains(prof, `(allow network-outbound (remote unix-socket (path-literal "`+filepath.Join(realDir, "proxy.sock")+`")))`) {
		t.Fatalf("expected canonical proxy socket path in profile:\n%s", prof)
	}
	// The symlink node itself is readable so tools can traverse it.
	if !strings.Contains(prof, `(allow file-read* (literal "`+linkDir+`"))`) {
		t.Fatalf("expected symlink traversal allow for %s in profile:\n%s", linkDir, prof)
	}
	if strings.Contains(prof, `(allow file-read* (literal "`+realDir+`"))`) {
		t.Fatalf("canonical path needs no traversal allow:\n%s", prof)
	}
}
