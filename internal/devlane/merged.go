package devlane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

// FetchBase fetches l's base branch from origin and returns its tip.
func FetchBase(ctx context.Context, l *store.Lane) (string, error) {
	ref := "refs/remotes/origin/" + l.BaseBranch
	if err := fetching(ctx, l.Repo, func() error {
		_, err := gitCtx(ctx, l.Repo, "fetch", "--no-tags", FetchURL(l), "+refs/heads/"+l.BaseBranch+":"+ref)
		return err
	}); err != nil {
		return "", err
	}
	return gitCtx(ctx, l.Repo, "rev-parse", "--verify", ref+"^{commit}")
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
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && ee.ExitCode() == 1 && ctx.Err() == nil {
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
	return nil, addWorktree(ctx, repo, commit, nil, "--force", "--detach", path, commit)
}

// RemoveMergedTree removes the worktree MergedTree made at path, if any.
func RemoveMergedTree(repo, path string) {
	git(repo, "worktree", "remove", "--force", path)
	removeAll(path)
}

// TouchedGoPackages lists, as ./dir paths, the Go packages in the merged
// tree at dir that hold a Go file the change from base to head touches. ok
// is false when dir isn't one Go module (no go.mod at its top, or a touched
// file sits in a nested module), so the caller runs the repo's checks
// whole.
func TouchedGoPackages(ctx context.Context, repo, dir, base, head string) (pkgs []string, ok bool, err error) {
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		return nil, false, nil
	}
	out, err := gitCtx(ctx, repo, "diff", "--no-ext-diff", "--name-only", "--no-renames", "-z", base+"..."+head, "--")
	if err != nil {
		return nil, false, err
	}
	seen := map[string]bool{}
	for _, p := range strings.Split(out, "\x00") {
		d := filepath.Dir(p)
		if !strings.HasSuffix(p, ".go") || !goPackageDir(d) {
			continue
		}
		if seen[d] {
			continue
		}
		seen[d] = true
		for up := d; up != "."; up = filepath.Dir(up) {
			if _, err := os.Stat(filepath.Join(dir, up, "go.mod")); err == nil {
				return nil, false, nil
			}
		}
		if goFiles, _ := filepath.Glob(filepath.Join(dir, d, "*.go")); len(goFiles) > 0 {
			pkgs = append(pkgs, "./"+filepath.ToSlash(d))
		}
	}
	slices.Sort(pkgs)
	return pkgs, true, nil
}

// goPackageDir reports whether go test ./... would visit dir: no path part
// is testdata or starts with . or _.
func goPackageDir(dir string) bool {
	for _, p := range strings.Split(filepath.ToSlash(dir), "/") {
		if p == "testdata" || p != "." && (strings.HasPrefix(p, ".") || strings.HasPrefix(p, "_")) {
			return false
		}
	}
	return true
}

// MergedCmds is what a merged-tree check runs of checks, the repo's: its
// vet checks as they are, and its go test checks on pkgs in place of ./... .
// With no vet check, a test check that doesn't name ./..., or goMod false,
// it runs every check.
func MergedCmds(checks, pkgs []string, goMod bool) []string {
	var vet, tests []string
	for _, c := range checks {
		switch {
		case strings.Contains(c, "go vet"):
			vet = append(vet, c)
		case strings.Contains(c, "go test"):
			if !strings.Contains(c, "./...") {
				return checks
			}
			tests = append(tests, c)
		}
	}
	if !goMod || len(vet) == 0 {
		return checks
	}
	if len(pkgs) == 0 {
		return vet
	}
	quoted := make([]string, len(pkgs))
	for i, p := range pkgs {
		quoted[i] = shellQuote(p)
	}
	for _, t := range tests {
		vet = append(vet, strings.ReplaceAll(t, "./...", strings.Join(quoted, " ")))
	}
	return vet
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
