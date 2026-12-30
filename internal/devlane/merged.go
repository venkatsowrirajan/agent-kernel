package devlane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/goenv"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A merged-tree check runs the repo's checks on a followed PR's head merged
// onto the current tip of its base branch, after the base moved past the
// one its review saw. These are its git steps, all in the lane's repo
// checkout and none in the lane's worktree.

// FetchBase fetches l's base into its ref (see ResolveBase) and returns its
// tip.
func FetchBase(ctx context.Context, l *store.Lane) (string, error) {
	b := ResolveBase(l.BaseBranch)
	if err := fetching(ctx, l.Repo, func() error {
		_, err := gitCtx(ctx, l.Repo, b.fetchArgs(FetchURL(l), "--no-tags")...)
		return err
	}); err != nil {
		return "", err
	}
	return gitCtx(ctx, l.Repo, "rev-parse", "--verify", b.Ref+"^{commit}")
}

// HaveCommit makes sure repo has commit sha, the head of PR n, fetching the
// PR's head from origin when it's missing, as it is for a PR the kernel
// adopted and never fetched.
func HaveCommit(ctx context.Context, l *store.Lane, sha string, n int) error {
	if _, err := gitCtx(ctx, l.Repo, "cat-file", "-e", sha+"^{commit}"); err == nil {
		return nil
	}
	if err := fetching(ctx, l.Repo, func() error {
		_, err := gitCtx(ctx, l.Repo, "fetch", "--no-tags", FetchURL(l), fmt.Sprintf("refs/pull/%d/head", n))
		return err
	}); err != nil {
		return err
	}
	_, err := gitCtx(ctx, l.Repo, "cat-file", "-e", sha+"^{commit}")
	return err
}

// HavePRHead makes sure l's repo has sha, the head of PR n, which a
// review lane starts at. When it's missing, as a fork PR's head always is
// at first, it fetches GitHub's refs/pull/N/head into the kernel's ref for
// it (see ResolveBase), which also keeps it from git's gc. A head still
// missing after that is one the PR has moved past.
func HavePRHead(ctx context.Context, l *store.Lane, n int, sha string) error {
	if _, err := gitCtx(ctx, l.Repo, "cat-file", "-e", sha+"^{commit}"); err == nil {
		return nil
	}
	b := ResolveBase(fmt.Sprintf("pull/%d/head", n))
	if err := fetching(ctx, l.Repo, func() error {
		_, err := gitCtx(ctx, l.Repo, append(b.fetchArgs(FetchURL(l)), "--no-tags")...)
		return err
	}); err != nil {
		return err
	}
	if _, err := gitCtx(ctx, l.Repo, "cat-file", "-e", sha+"^{commit}"); err != nil {
		return fmt.Errorf("PR #%d's head is no longer %s", n, short7(sha))
	}
	return nil
}

// mergedIdent signs the merge commit MergedTree makes, which never leaves
// the repo.
var mergedIdent = []string{"GIT_AUTHOR_NAME=agent-kernel", "GIT_AUTHOR_EMAIL=agent-kernel@localhost",
	"GIT_COMMITTER_NAME=agent-kernel", "GIT_COMMITTER_EMAIL=agent-kernel@localhost"}

// MergedTree checks out head merged onto base in a detached worktree of repo
// at path, replacing any left there. When the merge doesn't apply it makes
// no worktree and returns the files that conflict.
func MergedTree(ctx context.Context, repo, path, base, head string) (conflicts []string, err error) {
	RemoveMergedTree(repo, path)
	out, err := runGit(ctx, repo, repo, nil, pinned, "merge-tree", "--write-tree", "--name-only", "--no-messages",
		base, head)
	lines := strings.Split(out, "\n")
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 && ctx.Err() == nil {
		// Exit 1 is a merge with conflicts: the tree, then the files.
		return slices.DeleteFunc(lines[1:], func(s string) bool { return s == "" }), nil
	}
	if err != nil {
		return nil, err
	}
	commit, err := runGit(ctx, repo, repo, nil, append(slices.Clone(mergedIdent), pinned...), "commit-tree", lines[0],
		"-p", base, "-p", head, "-m", "agent-kernel merged-tree check")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return nil, addWorktree(ctx, repo, path, commit, nil, "--force", "--detach", path, commit)
}

// RemoveMergedTree removes the worktree MergedTree made at path, if any.
func RemoveMergedTree(repo, path string) {
	git(repo, "worktree", "remove", "--force", path)
	removeAll(path)
}

// Touched is what a change from base to head touches in a merged tree, as
// a merged-tree check picks its tests from it.
type Touched struct {
	// OneModule: the tree is one Go module, with go.mod at its top and none
	// below it on a changed path. Without it the repo's checks run whole.
	OneModule bool
	// AllPkgs: go.mod, go.sum or a go.work file changed, so every package's
	// tests run.
	AllPkgs bool
	// Pkgs are the packages, as ./dir, that hold a changed file of any kind:
	// a Go file, an embedded file or a testdata file. Each is one go list
	// loads with no error.
	Pkgs []string
}

// moduleFiles are the top-level files whose change can move every package.
var moduleFiles = []string{"go.mod", "go.sum", "go.work", "go.work.sum"}

// TouchedGoPackages works out what the change from base to head touches in
// the merged tree at dir. Each changed file counts for the nearest dir at or
// above it that holds Go files, starting outside any testdata dir or dir go
// skips (a leading . or _). go list then drops the dirs that don't load,
// such as one whose files a build constraint excludes.
func TouchedGoPackages(ctx context.Context, repo, dir, base, head string) (Touched, error) {
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		return Touched{}, nil
	}
	out, err := gitCtx(ctx, repo, "diff", "--no-ext-diff", "--name-only", "--no-renames", "-z", base+"..."+head, "--")
	if err != nil {
		return Touched{}, err
	}
	t := Touched{OneModule: true}
	seen := map[string]bool{}
	var cands []string
	for _, p := range strings.Split(out, "\x00") {
		if p == "" {
			continue
		}
		if slices.Contains(moduleFiles, p) {
			t.AllPkgs = true
			continue
		}
		if nestedModule(dir, p) {
			return Touched{}, nil
		}
		d := goPackageDir(filepath.Dir(p))
		for !hasGoFiles(filepath.Join(dir, d)) && d != "." {
			d = filepath.Dir(d)
		}
		if !seen[d] && hasGoFiles(filepath.Join(dir, d)) {
			seen[d] = true
			cands = append(cands, "./"+filepath.ToSlash(d))
		}
	}
	if t.AllPkgs || len(cands) == 0 {
		return t, nil
	}
	t.Pkgs = loadable(ctx, dir, cands)
	slices.Sort(t.Pkgs)
	return t, nil
}

// nestedModule reports whether changed path p, in the tree at dir, is or
// sits in a module below the top one.
func nestedModule(dir, p string) bool {
	if filepath.Base(p) == "go.mod" {
		return true
	}
	for up := filepath.Dir(p); up != "."; up = filepath.Dir(up) {
		if _, err := os.Stat(filepath.Join(dir, up, "go.mod")); err == nil {
			return true
		}
	}
	return false
}

// goPackageDir is dir cut short at its first part go test ./... skips:
// testdata, or a name that starts with . or _.
func goPackageDir(dir string) string {
	parts := strings.Split(filepath.ToSlash(dir), "/")
	for i, p := range parts {
		if p == "testdata" || p != "." && (strings.HasPrefix(p, ".") || strings.HasPrefix(p, "_")) {
			return filepath.FromSlash(path.Join(append([]string{"."}, parts[:i]...)...))
		}
	}
	return dir
}

func hasGoFiles(dir string) bool {
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	return len(files) > 0
}

// loadable is the dirs among pkgs, ./dir paths in the module at dir, that
// go list loads without an error. When go list itself fails it keeps them
// all, and the tests say what's wrong.
func loadable(ctx context.Context, dir string, pkgs []string) []string {
	cmd := exec.CommandContext(ctx, "go", append([]string{"list", "-e", "-f", "{{if not .Error}}{{.Dir}}{{end}}"},
		pkgs...)...)
	cmd.Dir, cmd.Env = dir, env()
	b, err := cmd.Output()
	if err != nil {
		return pkgs
	}
	root, _ := filepath.EvalSymlinks(dir)
	var out []string
	for _, d := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if d == "" {
			continue
		}
		if real, err := filepath.EvalSymlinks(d); err == nil {
			d = real
		}
		if rel, err := filepath.Rel(root, d); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			out = append(out, "./"+filepath.ToSlash(rel))
		}
	}
	return out
}

// MergedCmds is what a merged-tree check runs of checks, the repo's, and
// what that covers in words. In one Go module whose checks have a vet step
// and name ./... in each go test check, it runs the vet checks as they are
// and the test checks on t's packages, or on every package when t says so.
// Otherwise it runs every check.
func MergedCmds(checks []string, t Touched) (cmds []string, scope string) {
	var vet, tests []string
	for _, c := range checks {
		switch {
		case strings.Contains(c, "go vet"):
			vet = append(vet, c)
		case strings.Contains(c, "go test"):
			if !strings.Contains(c, "./...") {
				return checks, "the repo's checks"
			}
			tests = append(tests, c)
		}
	}
	switch {
	case !t.OneModule || len(vet) == 0:
		return checks, "the repo's checks"
	case t.AllPkgs:
		return append(vet, tests...), "vet and every package's tests, since a go.mod, go.sum or go.work file changed"
	case len(t.Pkgs) == 0:
		return vet, "vet only, no package touched"
	}
	quoted := make([]string, len(t.Pkgs))
	for i, p := range t.Pkgs {
		quoted[i] = shellQuote(p)
	}
	for _, c := range tests {
		vet = append(vet, strings.ReplaceAll(c, "./...", strings.Join(quoted, " ")))
	}
	return vet, fmt.Sprintf("vet and the tests of %d packages", len(t.Pkgs))
}

// shellQuote quotes s for /bin/sh when it holds anything but a path's plain
// characters.
func shellQuote(s string) string {
	if strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789./_-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// RunMergedChecks runs cmds in the merged tree at dir as a lane's checks
// run: one by one, in a TMPDIR of their own, under timeout, logged to
// logPath with note at the top.
func RunMergedChecks(ctx context.Context, dir string, cmds []string, note, logPath string, timeout time.Duration,
	gs goenv.Settings) (CheckResult, error) {
	return runChecks(ctx, dir, cmds, note, logPath, timeout, gs)
}
