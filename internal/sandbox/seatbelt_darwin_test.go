//go:build darwin

package sandbox

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestProbeSeatbeltLive(t *testing.T) {
	if err := ProbeSeatbelt(context.Background(), ""); err != nil {
		t.Fatalf("ProbeSeatbelt live error = %v", err)
	}
}

func TestSeatbeltWorkspaceWriteAndSymlinkMasking(t *testing.T) {
	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	wtReal := filepath.Join(realBase, "wt-real")
	if err := os.Mkdir(wtReal, 0o755); err != nil {
		t.Fatal(err)
	}
	wtLink := filepath.Join(realBase, "wt-link")
	if err := os.Symlink(wtReal, wtLink); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(realBase, "run")
	if err := os.Mkdir(runDir, 0o755); err != nil {
		t.Fatal(err)
	}

	publicFile := filepath.Join(wtReal, "public.txt")
	secretFile := filepath.Join(wtReal, "secret.env")
	if err := os.WriteFile(publicFile, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		worktree string
		masked   string
	}{
		{"symlink worktree, canonical masked", wtLink, secretFile},
		{"canonical worktree, symlink masked", wtReal, filepath.Join(wtLink, "secret.env")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := Spec{
				Mode:        ModeWorkspaceWrite,
				Network:     NetProxyOnly,
				Worktree:    tc.worktree,
				RunDir:      runDir,
				MaskedPaths: []string{tc.masked},
			}
			profPath, err := WriteSeatbeltProfile(spec)
			if err != nil {
				t.Fatalf("WriteSeatbeltProfile error = %v", err)
			}

			// Reading public file through either path must succeed.
			if out, err := runUnderSeatbelt(profPath, "/bin/cat", filepath.Join(tc.worktree, "public.txt")); err != nil {
				t.Fatalf("expected public read to succeed (%v): %s", err, out)
			}

			// Writing a new file inside worktree must succeed.
			created := filepath.Join(tc.worktree, "created.txt")
			_ = os.Remove(created)
			if out, err := runUnderSeatbelt(profPath, "/bin/sh", "-c", "printf hi > "+shellQuote(created)); err != nil {
				t.Fatalf("expected worktree write to succeed (%v): %s", err, out)
			}
			if data, err := os.ReadFile(created); err != nil || string(data) != "hi" {
				t.Fatalf("expected written file content 'hi', got %q (err=%v)", data, err)
			}

			// Reading and writing masked path must fail via both canonical and symlinked paths.
			for _, p := range []string{secretFile, filepath.Join(wtLink, "secret.env")} {
				if out, err := runUnderSeatbelt(profPath, "/bin/cat", p); err == nil {
					t.Fatalf("expected masked read of %s to fail, got output %q", p, out)
				}
				if out, err := runUnderSeatbelt(profPath, "/bin/sh", "-c", "printf pwn > "+shellQuote(p)); err == nil {
					t.Fatalf("expected masked write to %s to fail, got output %q", p, out)
				}
			}
		})
	}
}

func TestSeatbeltModeReadOnlyDeniesWrite(t *testing.T) {
	worktree := t.TempDir()
	runDir := t.TempDir()
	hello := filepath.Join(worktree, "hello.txt")
	if err := os.WriteFile(hello, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	spec := Spec{
		Mode:     ModeReadOnly,
		Network:  NetProxyOnly,
		Worktree: worktree,
		RunDir:   runDir,
	}
	profPath, err := WriteSeatbeltProfile(spec)
	if err != nil {
		t.Fatalf("WriteSeatbeltProfile error = %v", err)
	}

	if out, err := runUnderSeatbelt(profPath, "/bin/cat", hello); err != nil {
		t.Fatalf("expected read-only read to succeed (%v): %s", err, out)
	}
	denied := filepath.Join(worktree, "denied.txt")
	if out, err := runUnderSeatbelt(profPath, "/bin/sh", "-c", "printf no > "+shellQuote(denied)); err == nil {
		t.Fatalf("expected read-only write to fail, got output %q", out)
	}
}

func TestSeatbeltNetProxyOnlyAndMaskedSocket(t *testing.T) {
	allowedTCP, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer allowedTCP.Close()
	go acceptDrain(allowedTCP)

	blockedTCP, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blockedTCP.Close()
	go acceptDrain(blockedTCP)

	// Use /tmp (symlink to /private/tmp on macOS) so sun_path stays short and
	// verifies symlink canonicalization for Unix sockets.
	sockDir, err := os.MkdirTemp("/tmp", "ak-sb-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	allowedSock := filepath.Join(sockDir, "allowed.sock")
	allowedUnix, err := net.Listen("unix", allowedSock)
	if err != nil {
		t.Fatal(err)
	}
	defer allowedUnix.Close()
	go acceptDrain(allowedUnix)

	blockedSock := filepath.Join(sockDir, "blocked.sock")
	blockedUnix, err := net.Listen("unix", blockedSock)
	if err != nil {
		t.Fatal(err)
	}
	defer blockedUnix.Close()
	go acceptDrain(blockedUnix)

	allowedPort := allowedTCP.Addr().(*net.TCPAddr).Port
	blockedPort := blockedTCP.Addr().(*net.TCPAddr).Port
	runDir := t.TempDir()
	worktree := t.TempDir()

	// Helper runs the test binary itself with net.DialTimeout.
	helperBin := os.Args[0]

	proxySpec := Spec{
		Mode:         ModeReadOnly,
		Network:      NetProxyOnly,
		Worktree:     worktree,
		RunDir:       runDir,
		Toolchains:   []string{filepath.Dir(helperBin)},
		ProxyPorts:   []int{allowedPort},
		ProxySockets: []string{allowedSock},
	}
	proxyProf, err := WriteSeatbeltProfile(proxySpec)
	if err != nil {
		t.Fatalf("WriteSeatbeltProfile(proxy-only) error = %v", err)
	}

	if out, err := runDialHelper(proxyProf, helperBin, "tcp", fmt.Sprintf("127.0.0.1:%d", allowedPort)); err != nil {
		t.Fatalf("expected allowed TCP port %d to connect (%v): %s", allowedPort, err, out)
	}
	if out, err := runDialHelper(proxyProf, helperBin, "tcp", fmt.Sprintf("127.0.0.1:%d", blockedPort)); err == nil {
		t.Fatalf("expected blocked TCP port %d to fail, got %s", blockedPort, out)
	}
	if out, err := runDialHelper(proxyProf, helperBin, "unix", allowedSock); err != nil {
		t.Fatalf("expected allowed unix socket %s to connect (%v): %s", allowedSock, err, out)
	}
	if out, err := runDialHelper(proxyProf, helperBin, "unix", blockedSock); err == nil {
		t.Fatalf("expected blocked unix socket %s to fail, got %s", blockedSock, out)
	}

	// NetOn allows TCP broadly but must still deny Unix socket connect to MaskedPaths.
	netOnSpec := Spec{
		Mode:        ModeReadOnly,
		Network:     NetOn,
		Worktree:    worktree,
		RunDir:      runDir,
		Toolchains:  []string{filepath.Dir(helperBin)},
		MaskedPaths: []string{blockedSock},
	}
	netOnProf, err := WriteSeatbeltProfile(netOnSpec)
	if err != nil {
		t.Fatalf("WriteSeatbeltProfile(net-on) error = %v", err)
	}
	if out, err := runDialHelper(netOnProf, helperBin, "tcp", fmt.Sprintf("127.0.0.1:%d", allowedPort)); err != nil {
		t.Fatalf("expected NetOn TCP connect to succeed (%v): %s", err, out)
	}
	if out, err := runDialHelper(netOnProf, helperBin, "unix", blockedSock); err == nil {
		t.Fatalf("expected NetOn masked unix socket %s to fail, got %s", blockedSock, out)
	}
}

func TestSeatbeltDialHelper(t *testing.T) {
	if os.Getenv("AK_SB_DIAL_HELPER") != "1" {
		return
	}
	network := os.Getenv("AK_SB_DIAL_NET")
	addr := os.Getenv("AK_SB_DIAL_ADDR")
	conn, err := net.DialTimeout(network, addr, 2*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dial %s %s failed: %v\n", network, addr, err)
		os.Exit(2)
	}
	_ = conn.Close()
}

func runUnderSeatbelt(profPath string, cmd ...string) ([]byte, error) {
	args, err := BuildSeatbeltArgs(profPath, cmd)
	if err != nil {
		return nil, err
	}
	return exec.Command(defaultSeatbeltBin, args...).CombinedOutput()
}

func runDialHelper(profPath, helperBin, network, addr string) ([]byte, error) {
	args, err := BuildSeatbeltArgs(profPath, []string{helperBin, "-test.run=^TestSeatbeltDialHelper$"})
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(defaultSeatbeltBin, args...)
	cmd.Env = []string{
		"AK_SB_DIAL_HELPER=1",
		"AK_SB_DIAL_NET=" + network,
		"AK_SB_DIAL_ADDR=" + addr,
	}
	return cmd.CombinedOutput()
}

func acceptDrain(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		_ = c.Close()
	}
}

func shellQuote(s string) string {
	return "'" + s + "'"
}
