package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ak workspace adds and lists the two example workspaces, refuses
// overlapping dirs, and ak repo add homes a checkout under one by its path,
// with ak repo list naming it. Before any workspace, repo list says nothing
// about workspaces.
func TestWorkspaceCommands(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	home, src, git := filepath.Join(tmp, "home"), filepath.Join(tmp, "src"), filepath.Join(tmp, "git")
	repo := filepath.Join(src, "X")
	env := []string{"AK_HOME=" + home, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
	for _, args := range [][]string{{"init", "-q", repo}, {"-C", repo, "remote", "add", "origin", "https://example.invalid/o/X.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	run := func(want int, args ...string) string {
		t.Helper()
		out, errOut, code := ak(t, env, "", args...)
		if code != want {
			t.Fatalf("%v: exit %d\n%s%s", args, code, out, errOut)
		}
		return out + errOut
	}
	run(0, "repo", "add", "-path", repo)
	if out := run(0, "repo", "list"); strings.Contains(out, "workspace") {
		t.Fatalf("no workspace yet:\n%s", out)
	}
	run(0, "workspace", "add", "mai", "-dirs", src, "-account", "github.com=vsowrirajan_microsoft")
	run(0, "workspace", "add", "oss", "-dirs", git, "-account", "github.com=venkatsowrirajan")
	out := run(0, "workspace", "list")
	for _, w := range []string{"workspace mai\n", "dirs: " + src, "github accounts: github.com=vsowrirajan_microsoft",
		"workspace oss\n", "dirs: " + git, "github accounts: github.com=venkatsowrirajan"} {
		if !strings.Contains(out, w) {
			t.Fatalf("missing %q in:\n%s", w, out)
		}
	}
	if out := run(1, "workspace", "add", "dup", "-dirs", filepath.Join(git, "sub")); !strings.Contains(out, "a dir of workspace oss") {
		t.Fatalf("overlap: %s", out)
	}
	if out := run(1, "workspace", "set", "oss", "-dirs", "rel"); !strings.Contains(out, "not an absolute path") {
		t.Fatalf("relative: %s", out)
	}
	run(0, "workspace", "set", "oss", "-max-live", "2", "-scope", "open source")
	if out := run(0, "workspace", "show", "oss"); !strings.Contains(out, "max live lanes: 2") ||
		!strings.Contains(out, "scope: open source") || !strings.Contains(out, "dirs: "+git) {
		t.Fatalf("show:\n%s", out)
	}

	run(0, "repo", "add", "-path", repo)
	if out := run(0, "repo", "list"); !strings.Contains(out, "X  "+repo+" (your checkout)\n  workspace: mai\n") {
		t.Fatalf("repo list:\n%s", out)
	}
	if out := run(0, "workspace", "show", "mai"); !strings.Contains(out, "repos: X") ||
		strings.Contains(out, "add_repo") {
		t.Fatalf("show mai:\n%s", out)
	}
	if out := run(0, "workspace", "adopt", "mai"); !strings.Contains(out, "workspace mai adopted repos X, with 0 open lanes") {
		t.Fatalf("adopt:\n%s", out)
	}
	if out := run(1, "workspace", "adopt", "nope"); !strings.Contains(out, "workspace nope doesn't exist") {
		t.Fatalf("adopt nope:\n%s", out)
	}
}
