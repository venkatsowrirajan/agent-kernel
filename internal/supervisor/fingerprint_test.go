package supervisor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Two dirty builds of one commit get different stamps, and a clean one
// gets the bare revision.
func TestBuildStampDirty(t *testing.T) {
	g, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	run := func(name string, args ...string) {
		t.Helper()
		c := exec.Command(name, args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=true", "CGO_ENABLED=0", "GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	write := func(msg string) {
		os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() { println(\""+msg+"\") }\n"), 0o644)
	}
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module stamp\n\ngo 1.22\n"), 0o644)
	write("a")
	run(g, "init", "-q")
	run(g, "add", ".")
	run(g, "commit", "-qm", "init")
	build := func(out string) string {
		run("go", "build", "-o", out, ".")
		return BuildStamp(dir, out)
	}
	clean := build(filepath.Join(dir, "clean"))
	write("b")
	b := build(filepath.Join(dir, "b"))
	write("c")
	c := build(filepath.Join(dir, "c"))
	if clean == "" || strings.Contains(clean, "dirty") || !strings.HasPrefix(b, clean+"+dirty.") ||
		!strings.HasPrefix(c, clean+"+dirty.") || b == c {
		t.Fatalf("clean %q, dirty %q and %q", clean, b, c)
	}
}

// AK_PASS_ENV's names are kept sorted, trimmed and once each, so their
// order in the variable doesn't make a supervisor look out of date.
func TestNormPassEnv(t *testing.T) {
	if got := NormPassEnv(" B, A ,B,,C_*"); got != "A,B,C_*" {
		t.Fatalf("NormPassEnv: %q", got)
	}
	if NormPassEnv("X,Y") != NormPassEnv("Y,X") {
		t.Fatal("order matters")
	}
}
