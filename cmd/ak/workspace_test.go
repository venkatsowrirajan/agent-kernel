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
	run(0, "workspace", "add", "work", "-dirs", src, "-account", "github.com=octocat_corp")
	run(0, "workspace", "add", "oss", "-dirs", git, "-account", "github.com=octocat")
	out := run(0, "workspace", "list")
	for _, w := range []string{"workspace work\n", "dirs: " + src, "github accounts: github.com=octocat_corp",
		"workspace oss\n", "dirs: " + git, "github accounts: github.com=octocat"} {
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
	if out := run(0, "repo", "list"); !strings.Contains(out, "X  "+repo+" (your checkout)\n  workspace: work\n") {
		t.Fatalf("repo list:\n%s", out)
	}
	if out := run(0, "workspace", "show", "work"); !strings.Contains(out, "repos: X") ||
		strings.Contains(out, "add_repo") {
		t.Fatalf("show work:\n%s", out)
	}
	if out := run(0, "workspace", "adopt", "work"); !strings.Contains(out, "workspace work adopted repos X, with 0 open lanes") {
		t.Fatalf("adopt:\n%s", out)
	}
	if out := run(1, "workspace", "adopt", "nope"); !strings.Contains(out, "workspace nope doesn't exist") {
		t.Fatalf("adopt nope:\n%s", out)
	}
}

// ak workspace set -max-open-prs and -max-wait set the attention budget's
// caps, which show and ak status read, 0 clears them, and a negative count
// or a duration that doesn't parse is refused with the caps left as they were.
func TestWorkspaceBudgetFlags(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	env := []string{"AK_HOME=" + filepath.Join(tmp, "home"), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
	run := func(want int, args ...string) string {
		t.Helper()
		out, errOut, code := ak(t, env, "", args...)
		if code != want {
			t.Fatalf("%v: exit %d\n%s%s", args, code, out, errOut)
		}
		return out + errOut
	}
	run(0, "workspace", "add", "oss")
	run(0, "workspace", "set", "oss", "-max-open-prs", "15", "-max-wait", "24h")
	if out := run(0, "workspace", "show", "oss"); !strings.Contains(out, "max open PRs: 15\n") ||
		!strings.Contains(out, "max wait: 24h\n") {
		t.Fatalf("show:\n%s", out)
	}
	if out := run(0, "status"); !strings.Contains(out,
		"attention budget, workspace oss: 0 questions, 0 blocking, 0 ready, 0/15 open PRs, oldest wait none/24h\n") ||
		!strings.Contains(out, "attention budget, workspace default: 0 questions, 0 blocking, 0 ready, 0 open PRs, "+
			"oldest wait none\n") {
		t.Fatalf("status:\n%s", out)
	}
	for flag, want := range map[string][2]string{"-max-open-prs": {"-1", "max_open_prs -1"},
		"-max-wait": {"soon", `bad max_wait "soon"`}} {
		if out := run(1, "workspace", "set", "oss", flag, want[0]); !strings.Contains(out, want[1]) {
			t.Errorf("%s %s: %s", flag, want[0], out)
		}
	}
	if out := run(1, "workspace", "set", "oss", "-max-wait", "-1h"); !strings.Contains(out, `bad max_wait "-1h"`) {
		t.Errorf("-max-wait -1h: %s", out)
	}
	if out := run(0, "workspace", "show", "oss"); !strings.Contains(out, "max open PRs: 15\n") {
		t.Fatalf("a refused set changed the caps:\n%s", out)
	}
	run(0, "workspace", "set", "oss", "-max-open-prs", "0", "-max-wait", "0")
	if out := run(0, "workspace", "show", "oss"); strings.Contains(out, "max open PRs") || strings.Contains(out, "max wait") {
		t.Fatalf("0 didn't clear the caps:\n%s", out)
	}
}
