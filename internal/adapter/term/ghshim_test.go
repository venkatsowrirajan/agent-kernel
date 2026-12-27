package term

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeRealGH is a real gh for the shim tests. auth token prints tok-USER, or
// "leaked" when it got a token in its environment. Any other call prints
// the token it was given and its arguments. It runs no gh itself.
const fakeRealGH = `#!/bin/sh
if [ "$1 $2" = "auth token" ]; then
	[ -z "$GH_TOKEN$GITHUB_TOKEN$GH_ENTERPRISE_TOKEN" ] || { echo leaked; exit 0; }
	[ "$6" = nobody ] && { echo "no oauth token found for $4 account $6" >&2; exit 1; }
	echo "tok-$6"; exit 0
fi
echo "GH_TOKEN=$GH_TOKEN GH_ENTERPRISE_TOKEN=$GH_ENTERPRISE_TOKEN args=$*"
`

func writeFakeGH(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(p, []byte(fakeRealGH), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// runShim runs gh found on a PATH with dir first, the way a worker does,
// with env added to a fixed base environment. The test's own environment
// and PATH are never changed. The timeout ends a shim that loops.
func runShim(t *testing.T, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", `exec gh "$@"`, "sh"}, args...)...)
	cmd.Env = append([]string{"PATH=" + dir + ":/usr/bin:/bin", "HOME=" + t.TempDir()}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("the shim ran past its timeout:\n%s", out)
	}
	return strings.TrimSpace(string(out)), err
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 0
}

func TestGHShim(t *testing.T) {
	real := writeFakeGH(t)
	dir := t.TempDir()
	if _, err := (GHShim{Real: real, Login: "mona_corp", Host: "github.com", TokenVar: "GH_TOKEN"}).Write(dir); err != nil {
		t.Fatal(err)
	}
	// A token already in the worker's environment reaches neither the token
	// read nor the call.
	out, err := runShim(t, dir, []string{"GH_TOKEN=worker-own"}, "api", "user")
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if want := "GH_TOKEN=tok-mona_corp GH_ENTERPRISE_TOKEN= args=api user"; out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
	script, _ := os.ReadFile(filepath.Join(dir, "gh"))
	if strings.Contains(string(script), "tok-") {
		t.Fatalf("the shim holds a token:\n%s", script)
	}

	// An Enterprise Server host's token goes in GH_ENTERPRISE_TOKEN.
	ghes := t.TempDir()
	if _, err := (GHShim{Real: real, Login: "mona", Host: "ghe.example.com", TokenVar: "GH_ENTERPRISE_TOKEN"}).Write(ghes); err != nil {
		t.Fatal(err)
	}
	if out, _ := runShim(t, ghes, nil, "pr", "list"); out != "GH_TOKEN= GH_ENTERPRISE_TOKEN=tok-mona args=pr list" {
		t.Fatalf("enterprise: %q", out)
	}

	// No login for the account: the call fails rather than run as another.
	none := t.TempDir()
	if _, err := (GHShim{Real: real, Login: "nobody", Host: "github.com", TokenVar: "GH_TOKEN"}).Write(none); err != nil {
		t.Fatal(err)
	}
	out, err = runShim(t, none, nil, "api", "user")
	if err == nil || !strings.Contains(out, `can't read gh's token for nobody on github.com`) || strings.Contains(out, "args=") {
		t.Fatalf("no login: %v: %s", err, out)
	}
}

// TestGHShimNoSelfCall: a shim never runs itself, whether its real gh is
// its own path, a link to it, or a chain of shims, and it never looks gh up
// on PATH.
func TestGHShimNoSelfCall(t *testing.T) {
	dir := t.TempDir()
	shim := GHShim{Login: "mona", Host: "github.com", TokenVar: "GH_TOKEN"}

	for name, real := range map[string]string{"relative": "gh", "own path": filepath.Join(dir, "gh"),
		"own path unclean": filepath.Join(dir, ".", "gh")} {
		shim.Real = real
		if _, err := shim.Write(dir); err == nil {
			t.Errorf("%s: wrote a shim whose real gh is %s", name, real)
		}
	}
	shim.Real = writeFakeGH(t)
	path, err := shim.Write(dir)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "gh")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	shim.Real = link
	if _, err := shim.Write(dir); err == nil {
		t.Error("wrote a shim whose real gh links to the shim")
	}

	// The real gh turns into the shim after it was written: it refuses to
	// run, without a second shim process.
	other := t.TempDir()
	real := filepath.Join(t.TempDir(), "gh")
	os.WriteFile(real, []byte(fakeRealGH), 0o700)
	shim.Real = real
	if path, err = shim.Write(other); err != nil {
		t.Fatal(err)
	}
	os.Remove(real)
	if err := os.Symlink(path, real); err != nil {
		t.Fatal(err)
	}
	out, err := runShim(t, other, nil, "api", "user")
	if exitCode(err) != 97 || !strings.Contains(out, "is this shim; refusing") {
		t.Fatalf("a shim whose real gh is itself: %v: %s", err, out)
	}

	// Two shims that came to run each other after they were written stop
	// at the depth bound: a runs b, whose real gh is now a link to a.
	if _, err := (GHShim{Real: path, Login: "mona", Host: "github.com", TokenVar: "GH_TOKEN"}).Write(t.TempDir()); err == nil {
		t.Error("wrote a shim whose real gh is another shim")
	}
	a, b := t.TempDir(), t.TempDir()
	bReal := filepath.Join(t.TempDir(), "gh")
	os.WriteFile(bReal, []byte(fakeRealGH), 0o700)
	if _, err := (GHShim{Real: bReal, Login: "mona", Host: "github.com", TokenVar: "GH_TOKEN"}).Write(b); err != nil {
		t.Fatal(err)
	}
	aPath, err := (GHShim{Real: bReal, Login: "mona", Host: "github.com", TokenVar: "GH_TOKEN"}).Write(a)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(bReal)
	os.Symlink(aPath, bReal)
	script, _ := os.ReadFile(aPath)
	os.WriteFile(aPath, []byte(strings.Replace(string(script), "real="+Shq(bReal), "real="+Shq(filepath.Join(b, "gh")), 1)), 0o700)
	out, err = runShim(t, a, nil, "api", "user")
	if err == nil || !strings.Contains(out, "nested 8 deep") {
		t.Fatalf("two shims running each other: %v: %s", err, out)
	}

	// A gh on PATH ahead of the real one is never run: the shim names its
	// real gh by path.
	trap := t.TempDir()
	os.WriteFile(filepath.Join(trap, "gh"), []byte("#!/bin/sh\necho trapped\n"), 0o700)
	out, err = runShim(t, dir+":"+trap, nil, "api", "user")
	if err != nil || strings.Contains(out, "trapped") || !strings.HasSuffix(out, "args=api user") {
		t.Fatalf("with another gh on PATH: %v: %s", err, out)
	}
}

func TestResolveGH(t *testing.T) {
	real := writeFakeGH(t)
	shims := t.TempDir()
	if _, err := (GHShim{Real: real, Login: "mona", Host: "github.com", TokenVar: "GH_TOKEN"}).Write(shims); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shims+":"+filepath.Dir(real))
	if got, err := ResolveGH("gh"); err != nil || got != real {
		t.Fatalf("ResolveGH(gh) = %q, %v, want %s past the shim", got, err, real)
	}
	if _, err := ResolveGH(filepath.Join(shims, "gh")); err == nil {
		t.Fatal("resolved a shim's path")
	}
	t.Setenv("PATH", shims)
	if got, err := ResolveGH("gh"); err == nil {
		t.Fatalf("resolved %s with only a shim on PATH", got)
	}
}

func TestPathLine(t *testing.T) {
	if PathLine("") != "" {
		t.Fatal("a run with no shim changes PATH")
	}
	if got, want := PathLine("/r/it's"), `export PATH='/r/it'\''s'${PATH:+:$PATH}`+"\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
