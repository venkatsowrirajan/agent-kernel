// Package devlane is the dev pack: git worktrees for coding lanes, the landed
// check that gates cleanup, PR delivery through a forge, and the task brief.
package devlane

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/gitenv"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// env is this process's environment without the variables that override -C,
// plus extra. PATH keeps only its absolute entries: git runs filters such as
// git-lfs in the worktree, where "." or an empty entry finds a program the
// worker committed.
func env(extra ...string) []string {
	e := gitenv.Without(os.Environ(), gitenv.RepoVars())
	for i, kv := range e {
		if path, ok := strings.CutPrefix(kv, "PATH="); ok {
			e[i] = "PATH=" + absPath(path)
		}
	}
	return append(e, extra...)
}

func absPath(path string) string {
	var keep []string
	for _, dir := range filepath.SplitList(path) {
		if filepath.IsAbs(dir) {
			keep = append(keep, dir)
		}
	}
	return strings.Join(keep, string(filepath.ListSeparator))
}

// git runs git in dir and returns trimmed stdout.
func git(dir string, args ...string) (string, error) {
	return gitCtx(context.Background(), dir, args...)
}

// safeFlags go on every kernel git call. A worker can plant a submodule in
// its worktree whose config runs code (core.fsmonitor, core.sshCommand) when
// git recurses into it, and a relative core.hooksPath (husky's .husky/_)
// finds hooks in the worktree (#100). The user's submodule.recurse would make
// push recurse into it. git 2.54 and later run hooks defined in config too, so
// each event a kernel call fires is turned off (2.54 needs configOff). Older
// git ignores those keys. Auto maintenance, which a fetch starts, can run
// config hooks and pack-refs, which removes the empty refs/heads/ak/ a
// sandboxed worker commits under. pinned's GIT_GRAFT_FILE would otherwise add
// git's grafts deprecation hint to every error contains returns.
var safeFlags = []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "maintenance.auto=false",
	"-c", "fetch.recurseSubmodules=false", "-c", "push.recurseSubmodules=no", "-c", "submodule.recurse=false",
	"-c", "hook.reference-transaction.enabled=false", "-c", "hook.post-index-change.enabled=false",
	"-c", "hook.post-checkout.enabled=false", "-c", "hook.pre-push.enabled=false", "-c", "hook.pre-auto-gc.enabled=false",
	"-c", "advice.graftFileDeprecated=false"}

// gitCtx is git, stopped when ctx ends, so a stalled fetch, push or
// ls-remote cannot hold up a delivery, or a landed check in the supervisor's
// tick, past its deadline.
func gitCtx(ctx context.Context, dir string, args ...string) (string, error) {
	return gitEnvCtx(ctx, dir, nil, args...)
}

// gitEnvCtx is gitCtx with extra environment variables.
func gitEnvCtx(ctx context.Context, dir string, extra []string, args ...string) (string, error) {
	return runGit(ctx, dir, dir, nil, extra, args...)
}

// runGit is gitEnvCtx that also sets each config key in set for the call. A
// call to a remote runs as the account of repo, the registered checkout dir
// is or is a lane worktree of.
func runGit(ctx context.Context, repo, dir string, set [][2]string, extra []string, args ...string) (string, error) {
	if isRemoteCall(args) {
		s, e, err := gitAuthFor(ctx, repo, args)
		if err != nil {
			return "", fmt.Errorf("git %s: %w", args[0], err)
		}
		set, extra = append(set[:len(set):len(set)], s...), append(extra[:len(extra):len(extra)], e...)
	}
	cmd := command(ctx, "git", append(append(safeFlags[:len(safeFlags):len(safeFlags)], "-C", dir), args...)...)
	off, _ := configOff(ctx, dir)
	// Never let git block on a credential prompt or an editor.
	cmd.Env = env(append(append([]string{"GIT_TERMINAL_PROMPT=0", "GIT_EDITOR=true"}, extra...),
		configEnv(append(off, set...))...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := runCmd(ctx, cmd); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return strings.TrimSpace(out.String()), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err,
			strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

var hooksOffByName = gitenv.HooksOffByName

// mergeFile is git's own 3-way merge, standing in for a merge driver.
const mergeFile = "git merge-file %A %O %B"

// lfsValues are the filter commands git lfs install writes, with and without
// --skip-smudge. Only these whole values count as git-lfs's: a value that
// starts with git-lfs can still run something else after it.
var lfsValues = map[string][]string{
	"clean":   {"git-lfs clean -- %f"},
	"smudge":  {"git-lfs smudge -- %f", "git-lfs smudge --skip -- %f"},
	"process": {"git-lfs filter-process", "git-lfs filter-process --skip"},
}

// configOff returns the config that overrides, for one call, the commands in
// the config dir sees that git can run from the worktree, and whether it
// keeps a git-lfs filter.
//
// On a git that has no hook.<event>.enabled, each hook defined in config is
// turned off by name. A hook a worker defines between this list and the call
// still runs; git 2.55 closes that.
//
// Filters and merge drivers run in the worktree, where a worker can plant the
// code they load: nbstripout's `python -m` imports from there first, and npx
// looks in its node_modules/.bin (#166). An empty filter passes content
// through. A filter whose every value is one git lfs install writes stays,
// since a lane needs its LFS files and git-lfs ignores the .lfsconfig keys
// that run commands. It still follows an lfs.url the worker commits there, so
// the kernel's calls that check out files in a lane pin it (noLFSDownloads),
// and its own LFS downloads and pushes run in your checkout.
func configOff(ctx context.Context, dir string) (pairs [][2]string, lfs bool) {
	re := `filter\..+\.(clean|smudge|process)|merge\..+\.driver`
	hooks := hooksOffByName()
	if hooks {
		re += `|hook\..+\.(command|event)`
	}
	cmd := command(ctx, "git", append(safeFlags[:len(safeFlags):len(safeFlags)], "-C", dir,
		"config", "-z", "--get-regexp", "^("+re+")$")...)
	cmd.Env = env("GIT_TERMINAL_PROMPT=0")
	var out bytes.Buffer
	cmd.Stdout = &out
	runCmd(ctx, cmd) // exit 1 is none set; any other failure shows on the call itself
	var filters []string
	lfsOnly := map[string]bool{}
	hookSeen := map[string]bool{}
	for _, entry := range strings.Split(out.String(), "\x00") {
		key, val, _ := strings.Cut(entry, "\n")
		section, rest, _ := strings.Cut(key, ".")
		i := strings.LastIndexByte(rest, '.')
		if i <= 0 {
			continue
		}
		name := rest[:i]
		switch section {
		case "hook":
			if hooks && !hookSeen[name] {
				hookSeen[name] = true
				pairs = append(pairs, [2]string{"hook." + name + ".enabled", "false"})
			}
		case "merge":
			pairs = append(pairs, [2]string{key, mergeFile})
		case "filter":
			kept := slices.Contains(lfsValues[rest[i+1:]], val)
			if was, seen := lfsOnly[name]; !seen {
				filters = append(filters, name)
				lfsOnly[name] = kept
			} else {
				lfsOnly[name] = was && kept
			}
		}
	}
	for _, name := range filters {
		if lfsOnly[name] {
			lfs = true
			continue
		}
		for _, k := range []string{"clean", "smudge", "process"} {
			pairs = append(pairs, [2]string{"filter." + name + "." + k, ""})
		}
		pairs = append(pairs, [2]string{"filter." + name + ".required", "false"})
	}
	return pairs, lfs
}

// configEnv sets each key to its value for one git call. The environment
// takes any name, where -c splits on the first "=".
func configEnv(pairs [][2]string) []string {
	if len(pairs) == 0 {
		return nil
	}
	var vars []string
	for i, p := range pairs {
		n := strconv.Itoa(i)
		vars = append(vars, "GIT_CONFIG_KEY_"+n+"="+p[0], "GIT_CONFIG_VALUE_"+n+"="+p[1])
	}
	return append(vars, "GIT_CONFIG_COUNT="+strconv.Itoa(len(pairs)))
}

// command is exec.Command, except that when ctx ends it signals the
// command's whole process group: an ssh or credential helper left holding the
// output pipe would otherwise keep Wait blocked. It sends SIGTERM, not
// SIGKILL, so git removes its ref locks in the shared git dir; runCmd kills
// whatever is left.
func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	if ctx.Done() == nil {
		return exec.Command(name, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = time.Second
	return cmd
}

// runCmd runs a command from command, then kills its group if ctx ended, in
// case something in it ignored SIGTERM.
func runCmd(ctx context.Context, cmd *exec.Cmd) error {
	err := cmd.Run()
	if ctx.Err() != nil && cmd.Process != nil && cmd.SysProcAttr != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return err
}

// gitOK runs git and reports only whether it exited 0.
func gitOK(dir string, args ...string) bool {
	_, err := git(dir, args...)
	return err == nil
}

// DefaultBranch returns origin's default branch, falling back to "main".
func DefaultBranch(repo string) string {
	if ref, err := git(repo, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		return strings.TrimPrefix(ref, "origin/")
	}
	return "main"
}

// ResolveCommit is the full SHA of the one commit in repo that sha, a full
// SHA or a prefix of one, names. It errs when sha names no commit, or
// several, or repo can't be read. The caller checks that sha is hex, so it
// can't be read as an option or a revision expression.
func ResolveCommit(repo, sha string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := gitCtx(ctx, repo, "rev-parse", "--verify", "--quiet", "--end-of-options", sha+"^{commit}")
	if err != nil {
		return "", errors.New("git resolves it to no single commit")
	}
	return out, nil
}

// FileAt returns the file at path in commit ref of repo, as cat-file reads
// the blob: no textconv or other filter runs.
func FileAt(repo, ref, path string) (string, error) {
	return git(repo, "cat-file", "blob", ref+":"+path)
}

// ValidBranch reports whether name is a plain branch name. Base branches reach
// `git fetch origin <base>`, where a leading dash would be read as an option
// and a refspec could overwrite a local branch.
func ValidBranch(name string) bool {
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, ":+") {
		return false
	}
	return exec.Command("git", "check-ref-format", "refs/heads/"+name).Run() == nil
}

// fetchLocks holds a lock per git common dir.
var fetchLocks sync.Map

// fetching runs fetch, a git fetch into repo's refs, as the only one of the
// kernel's fetches there. Fetches that update the same remote-tracking ref at
// once fail on its lock once origin has moved, and every checkout and
// worktree of one common dir shares its refs. A ctx that ends while waiting
// returns its error.
func fetching(ctx context.Context, repo string, fetch func() error) error {
	common, err := commonDir(ctx, repo)
	if err != nil {
		return err
	}
	v, _ := fetchLocks.LoadOrStore(common, make(chan struct{}, 1))
	lock := v.(chan struct{})
	select {
	case lock <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-lock }()
	return retryHalfAdded(ctx, fetch)
}

// halfAdded matches git dying on a linked worktree that a git worktree add,
// another lane's or anyone's, has made but not finished. The add creates its
// commondir file and writes it a moment later. A git command that reads every
// worktree's refs in that gap, as a fetch and a worktree add do, finds it
// empty and exits with "fatal: failed to read .git/worktrees/<id>/commondir".
// The kernel's lock can't cover adds it doesn't run, and holding it across a
// checkout would make lanes of one repo start one at a time.
var halfAdded = regexp.MustCompile(`failed to read \S*worktrees/[^/\s]+/commondir`)

// halfAddedWait waits before retry try. Tests replace it to finish the add.
var halfAddedWait = func(ctx context.Context, try int) error {
	select {
	case <-time.After(time.Duration(try) * 50 * time.Millisecond):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// retryHalfAdded runs run, again while it fails on a half-made worktree. The
// gap lasts one write, so a few short waits are plenty.
func retryHalfAdded(ctx context.Context, run func() error) error {
	for try := 1; ; try++ {
		err := run()
		if err == nil || try == 5 || !halfAdded.MatchString(err.Error()) {
			return err
		}
		if werr := halfAddedWait(ctx, try); werr != nil {
			return err
		}
	}
}

// hasBranch reports whether repo has branch. A ctx that ends first is an
// error, not a missing branch.
func hasBranch(ctx context.Context, repo, branch string) (bool, error) {
	_, err := gitCtx(ctx, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return err == nil, nil
}

// CreateWorktree creates path on branch, starting a new branch from the
// tip of base (see ResolveBase), or reusing the branch if it already exists.
func CreateWorktree(ctx context.Context, repo, path, branch, base string) error {
	return retryHalfAdded(ctx, func() error { return createWorktree(ctx, repo, path, branch, base, nil) })
}

func createWorktree(ctx context.Context, repo, path, branch, base string, step Step) error {
	b := ResolveBase(base)
	if err := fetching(ctx, repo, func() error {
		// Timed inside the lock, so a wait for another lane's fetch isn't
		// counted as this one's.
		return step.Run("fetch "+cmp.Or(b.Remote, "origin")+" "+base, func() error {
			_, err := gitCtx(ctx, repo, b.fetchArgs("origin")...)
			return err
		})
	}); err != nil {
		return err
	}
	if ok, err := hasBranch(ctx, repo, branch); err != nil {
		return err
	} else if ok {
		return addWorktree(ctx, repo, path, branch, step, path, branch)
	}
	return addWorktree(ctx, repo, path, b.Ref, step, "-b", branch, path, b.Ref)
}

// addWorktree runs git worktree add with args in repo, which checks out
// commit at path. When ctx ends, git gets SIGTERM and starts removing the
// half-made worktree, its .git among the first, but runCmd kills it a second
// later. A big checkout outlives that, so path keeps a marker while git runs,
// and a failed add removes what it left (see clearPartial).
func addWorktree(ctx context.Context, repo, path, commit string, step Step, args ...string) error {
	// Timed apart from the checkout, since a download can take longer.
	if err := fetchLFSStep(ctx, repo, commit, step); err != nil {
		return err
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return cmp.Or(err, fmt.Errorf("%s exists and is not a worktree", path))
	}
	// git worktree add makes path's missing parents, with these modes.
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	if err := os.WriteFile(prepMarker(path), nil, 0o600); err != nil {
		return err
	}
	err := step.Run("worktree add", func() error {
		_, err := runGit(ctx, repo, repo, [][2]string{noLFSDownloads}, nil, append([]string{"worktree", "add"}, args...)...)
		return err
	})
	if err != nil {
		if cerr := clearPartial(repo, path); cerr != nil {
			return fmt.Errorf("%w (and removing what it left at %s failed: %v)", err, path, cerr)
		}
		return err
	}
	return os.Remove(prepMarker(path))
}

// prepMarker is the file next to path that says the kernel's git worktree
// add made path and may not have finished.
func prepMarker(path string) string { return filepath.Clean(path) + ".ak-prep" }

// clearPartial removes path when its marker says the kernel's own git
// worktree add made it and it has no live .git: what an add cut short
// leaves. A path without the marker isn't the kernel's, and one with a live
// .git is a worktree, so both are kept. The marker goes either way.
func clearPartial(repo, path string) error {
	marker := prepMarker(path)
	if _, err := os.Lstat(marker); err != nil {
		return nil
	}
	if _, err := os.Lstat(path); err == nil && gitdirGone(path) {
		if err := removeAll(path); err != nil {
			return err
		}
		git(repo, "worktree", "prune")
	}
	return os.Remove(marker)
}

// RepoRoot returns the top level of the checkout at path. Delivery pushes to
// origin, so a repo without one is refused up front.
func RepoRoot(path string) (string, error) {
	top, err := git(path, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%s is not a git checkout", path)
	}
	if !gitOK(top, "remote", "get-url", "origin") {
		return "", fmt.Errorf("%s has no origin remote", top)
	}
	return top, nil
}

// Origin returns the top level of the checkout at dir and its origin URL.
func Origin(dir string) (top, url string, err error) {
	if top, err = RepoRoot(dir); err != nil {
		return "", "", err
	}
	url, err = git(top, "remote", "get-url", "origin")
	return top, url, err
}

// Remotes returns origin's fetch and push URLs in repo. A relative path is
// made absolute, since git also runs from the lane's worktree.
func Remotes(repo string) (fetch, push string, err error) {
	top, fetch, err := Origin(repo)
	if err != nil {
		return "", "", err
	}
	if push, err = git(top, "remote", "get-url", "--push", "origin"); err != nil {
		return "", "", err
	}
	return absURL(fetch, top), absURL(push, top), nil
}

func absURL(u, top string) string {
	if filepath.IsAbs(u) || strings.Contains(u, ":") {
		return u
	}
	return filepath.Join(top, u)
}

// OriginMoved says how origin in l's repo differs from what it was at submit,
// or "" if it has not changed. The worktree shares the repo's config, so a
// worker can repoint it; the lane must not then deliver or remember there.
// The caller adds what to do next.
func OriginMoved(l *store.Lane) string {
	const tail = ". A worker may have changed it. Check it and restore it with git remote set-url"
	if l.OriginURL != "" {
		fetch, push, err := Remotes(l.Repo)
		if err != nil {
			return fmt.Sprintf("cannot read origin in %s: %v", l.Repo, err)
		}
		if fetch != l.OriginURL || push != l.PushURL {
			return fmt.Sprintf("origin in %s changed after the lane was submitted: it was %s, and is now %s",
				l.Repo, urls(l.OriginURL, l.PushURL), urls(fetch, push)) + tail
		}
	}
	return ""
}

func urls(fetch, push string) string {
	if fetch == push {
		return fetch
	}
	return fetch + " (push " + push + ")"
}

// FetchURL is where l fetches origin from; see remotes.
func FetchURL(l *store.Lane) string {
	fetch, _ := remotes(l)
	return fetch
}

// remotes are where l fetches and pushes: origin's URLs at submit, or origin
// itself on a lane from before they were recorded.
func remotes(l *store.Lane) (fetch, push string) {
	if l.OriginURL == "" {
		return "origin", "origin"
	}
	return l.OriginURL, l.PushURL
}

// EnsureWorktree creates the worktree, or accepts one already at path on
// branch (a launch that crashed after creating it). The branch starts at
// commit start if given (a review lane's), else at origin/base.
func EnsureWorktree(ctx context.Context, repo, path, branch, base, start string) error {
	return ensureWorktree(ctx, repo, path, branch, base, start, nil)
}

func ensureWorktree(ctx context.Context, repo, path, branch, base, start string, step Step) error {
	// A whole retry, not just the add: an add that fails this way may have
	// made the branch, and the next try must check it out, not make it again.
	return retryHalfAdded(ctx, func() error { return ensureWorktreeOnce(ctx, repo, path, branch, base, start, step) })
}

func ensureWorktreeOnce(ctx context.Context, repo, path, branch, base, start string, step Step) error {
	// A prep cut short before addWorktree could clean up, by a crash say.
	if err := clearPartial(repo, path); err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil && start != "" {
		if ok, err := hasBranch(ctx, repo, branch); err != nil {
			return err
		} else if ok {
			return addWorktree(ctx, repo, path, branch, step, path, branch)
		}
		return addWorktree(ctx, repo, path, start, step, "-b", branch, path, start)
	} else if err != nil {
		return createWorktree(ctx, repo, path, branch, base, step)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(path, ".git")); err != nil {
		return fmt.Errorf("%s exists and is not a worktree", path)
	}
	w := Worktree{repo, path}
	top, err := w.gitCtx(ctx, "rev-parse", "--show-toplevel")
	if errors.Is(err, ErrPointers) || ctx.Err() != nil {
		return cmp.Or(ctx.Err(), err)
	}
	if err != nil || top != real {
		return fmt.Errorf("%s exists and is not a worktree", path)
	}
	// A rebase detaches HEAD until it ends. One of the lane's own branch is
	// the worker's unfinished work, which the next run resumes: the launch
	// prompt tells it so. Aborting it here would drop that work.
	cur, p, err := HeadState(ctx, w)
	if err != nil {
		return err
	}
	if Resumable(p, cur, branch) {
		return nil
	}
	return wrongBranch(path, branch, cur, p)
}

// wrongBranch is the error for worktree path found off branch, on cur (""
// for a detached HEAD) with p in progress.
func wrongBranch(path, branch, cur string, p Paused) error {
	at := "has a detached HEAD"
	if cur != "" {
		at = "is on branch " + cur
	}
	if p.Kind != "" {
		return fmt.Errorf("worktree %s %s, not %s, with %s in progress. Finish it there or run git -C %s %s "+
			"(which drops its progress), check out %s, then retry the lane", path, at, branch, p, path,
			strings.TrimPrefix(p.Abort(), "git "), branch)
	}
	return fmt.Errorf("worktree %s %s, not %s. Check out %s there (git -C %s switch %s), keeping any commits "+
		"you want on it, then retry the lane", path, at, branch, branch, path, branch)
}

// ErrWontRemove is a forced removal that failed in a way a retry is unlikely
// to fix: git refused a worktree whose .git still looks live, or files
// couldn't be deleted.
var ErrWontRemove = errors.New("the worktree can't be removed")

// RemoveWorktree removes the worktree and deletes its local branch. force
// discards uncommitted and unlanded work, and a lock, so only an explicit
// discard sets it.
func RemoveWorktree(repo, path, branch string, force bool) error {
	if _, err := os.Stat(path); err == nil {
		args := []string{"worktree", "remove", path}
		if force {
			// Twice, since git keeps a locked worktree from a single --force.
			args = []string{"worktree", "remove", "--force", "--force", path}
		}
		if _, err := git(repo, args...); err != nil {
			// A removal cut short can leave the directory without git's record
			// of it: a crash can take the .git file first, and git itself drops
			// the record when it can't delete a read-only directory. git then
			// refuses to remove the rest.
			if !force {
				return err
			}
			if !gitdirGone(path) {
				return fmt.Errorf("%w: %v", ErrWontRemove, err)
			}
			if err := removeAll(path); err != nil {
				return fmt.Errorf("%w: %v", ErrWontRemove, err)
			}
		}
	} else if force {
		// Prune keeps a locked worktree's record, which keeps its branch.
		git(repo, "worktree", "unlock", path)
	}
	git(repo, "worktree", "prune")
	if branch != "" && gitOK(repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch) {
		if _, err := git(repo, "branch", "-D", branch); err != nil {
			return err
		}
	}
	return nil
}

// Submodules names the submodules that stop git removing wt without --force:
// ones checked out now, and the repos git keeps for wt's submodules after a
// deinit. --force would delete their repos, and the kernel runs nothing inside
// them to see what work they hold.
func Submodules(w Worktree) (string, error) {
	out, err := w.git("ls-files", "-s", "-z")
	if err != nil {
		return "", err
	}
	var names []string
	for _, e := range strings.Split(out, "\x00") {
		meta, path, ok := strings.Cut(e, "\t")
		if !ok || !strings.HasPrefix(meta, "160000 ") {
			continue
		}
		if _, err := os.Lstat(filepath.Join(w.Dir, path, ".git")); err == nil {
			names = append(names, strconv.Quote(path))
		}
	}
	gitDir, err := w.git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(filepath.Join(gitDir, "modules")); err == nil {
		names = append(names, "the submodule repos in "+filepath.Join(gitDir, "modules"))
	}
	return strings.Join(names, ", "), nil
}

// IgnoredRepos names the git repos inside wt's ignored paths, such as a
// dependency cloned into a gitignored directory. Neither Dirty nor git's own
// removal check looks there, so removing wt would delete their commits.
func IgnoredRepos(w Worktree) (string, error) {
	wt := w.Dir
	out, err := w.git("ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return "", err
	}
	var names []string
	for _, e := range strings.Split(out, "\x00") {
		if !strings.HasSuffix(e, "/") {
			continue
		}
		err := filepath.WalkDir(filepath.Join(wt, e), func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return err
			}
			if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
				rel, _ := filepath.Rel(wt, p)
				names = append(names, strconv.Quote(rel))
				return filepath.SkipDir
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	if len(names) > 5 {
		names = append(names[:5], fmt.Sprintf("and %d more", len(names)-5))
	}
	return strings.Join(names, ", "), nil
}

// Locked reports whether git worktree lock was run on wt, which makes git
// refuse to remove it, even with one --force.
func Locked(w Worktree) bool {
	gitDir, err := w.git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return false
	}
	_, err = os.Lstat(filepath.Join(gitDir, "locked"))
	return err == nil
}

// gitdirGone reports whether path's .git is missing, or is a gitdir file
// naming a directory that no longer exists.
func gitdirGone(path string) bool {
	dotgit := filepath.Join(path, ".git")
	fi, err := os.Lstat(dotgit)
	if os.IsNotExist(err) {
		return true
	}
	// A worker could leave a FIFO here, whose open never returns.
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(dotgit)
	if err != nil {
		return false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if err != nil || !ok {
		return false
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(path, dir)
	}
	_, err = os.Stat(dir)
	return os.IsNotExist(err)
}

// removeAll is os.RemoveAll that first makes each directory writable, since
// a tool's read-only cache (Go's module cache, say) would stop it.
func removeAll(path string) error {
	filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// ForgetWorktree drops git's record of a worktree whose directory is gone
// and reports whether its branch still exists.
func ForgetWorktree(repo, branch string) (branchLeft bool, err error) {
	if _, err := git(repo, "worktree", "prune"); err != nil {
		return false, err
	}
	return gitOK(repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch), nil
}

// Dirty returns `git status --porcelain` output including untracked files.
func Dirty(w Worktree) (string, error) {
	// A committed .gitmodules "ignore = none" overrides -c diff.ignoreSubmodules,
	// but not this flag. Only content changes inside a submodule are ignored,
	// since finding them runs git inside it. A submodule HEAD that differs from
	// the recorded gitlink is still dirty: delivery wouldn't ship it.
	out, err := w.git("status", "--porcelain", "--untracked-files=all", "--ignore-submodules=dirty")
	// The listing reaches the worker's next brief, an argv string the kernel
	// caps at 128 KiB; a worktree with thousands of untracked files would
	// make that launch fail.
	if lines := strings.Split(out, "\n"); err == nil && len(lines) > maxDirty {
		out = strings.Join(lines[:maxDirty], "\n") + fmt.Sprintf("\n... and %d more", len(lines)-maxDirty)
	}
	return out, err
}

const maxDirty = 20

// dirtyCount says how many files a Dirty listing names.
func dirtyCount(dirty string) string {
	lines := strings.Split(dirty, "\n")
	n := len(lines)
	var more int
	if _, err := fmt.Sscanf(lines[n-1], "... and %d more", &more); err == nil {
		n += more - 1
	}
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

func Head(w Worktree) (string, error) { return w.git("rev-parse", "HEAD") }

// Ahead counts commits on HEAD that base's tip (see ResolveBase) does not
// have.
func Ahead(w Worktree, base string) (int, error) {
	out, err := w.git("rev-list", "--count", ResolveBase(base).Ref+"..HEAD")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

// remoteSHA returns the commit remote has for branch, or "" if none.
func remoteSHA(ctx context.Context, w Worktree, remote, branch string) (string, error) {
	out, err := w.gitCtx(ctx, "ls-remote", remote, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	if f := strings.Fields(out); len(f) > 0 {
		return f[0], nil
	}
	return "", nil
}

// push pushes sha to branch on remote. With lease set it force-pushes, but
// only while remote still has branch at lease. It takes sha, not HEAD, since
// the worker may have committed past the head that was checked.
func push(ctx context.Context, w Worktree, remote, branch, sha, lease string) error {
	if err := pushLFS(ctx, w.Repo, remote, sha); err != nil {
		return err
	}
	args := []string{"push"}
	if lease != "" {
		args = append(args, "--force-with-lease=refs/heads/"+branch+":"+lease)
	}
	_, err := w.gitCtx(ctx, append(args, remote, sha+":refs/heads/"+branch)...)
	return err
}

// pushLFS uploads the Git LFS objects sha needs, which git-lfs's pre-push
// hook would do if the kernel ran hooks. It runs in your checkout repo, so
// git-lfs reads your .lfsconfig, not the worker's. The objects are in the
// LFS store the lane shares. The worker's PATH can have git-lfs when the
// supervisor's doesn't, so a missing git-lfs fails the push if git config
// sets LFS up, which git lfs install does and storing an object needs.
func pushLFS(ctx context.Context, repo, remote, sha string) error {
	if uses, err := usesLFS(ctx, repo, sha); err != nil || !uses {
		return err
	}
	if _, err := lookPath("git-lfs"); err != nil {
		if _, err := gitCtx(ctx, repo, "config", "--get-regexp", `^filter\.lfs\.`); err == nil {
			return errors.New("the commit uses Git LFS and git-lfs is set up in git config, " +
				"but it isn't on the supervisor's PATH, so its objects can't be pushed")
		}
		return nil
	}
	if filepath.IsAbs(remote) {
		// git lfs push refuses a plain path, which a local remote is. The URL
		// escapes "#", "?" and "%" in it.
		remote = (&url.URL{Scheme: "file", Path: remote}).String()
	}
	_, err := gitCtx(ctx, repo, "lfs", "push", remote, sha)
	return err
}

// usesLFS reports whether a .gitattributes in commit mentions filter=lfs.
func usesLFS(ctx context.Context, repo, commit string) (bool, error) {
	_, err := gitCtx(ctx, repo, "grep", "-q", "-F", "filter=lfs", commit, "--", ":(glob)**/.gitattributes")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// Landed is the result of the landed check.
type Landed struct {
	Landed bool
	Reason string
}

// ErrInconclusive wraps failures that leave the landed question open. Callers
// must treat it as not landed.
var ErrInconclusive = errors.New("landed check inconclusive")

// CheckLanded decides whether the work in worktree wt is safe to delete. For
// the pr and push modes the order follows firstmate's teardown check:
//  1. uncommitted or untracked changes are never landed;
//  2. HEAD reachable from an origin remote-tracking branch (pushed) is landed;
//  3. a merged PR for the branch whose head contains HEAD, or whose merge
//     commit already has HEAD's changes, is landed;
//  4. HEAD's content already in origin/<base> (squash merge) is landed;
//  5. every commit not on origin whose change is already in origin/<base>
//     or the merged PR (see commitsMissing) is landed;
//  6. anything else is not landed, and the reason names the commits
//     missing. An error (ErrInconclusive) is not landed too.
//
// A local lane was never pushed, so after step 1 it is landed only when the
// local <base> or origin/<base> holds HEAD's work, by ancestry or content.
//
// A base that isn't a branch on origin (see ResolveBase) is fetched again
// into its kernel ref, which takes origin/<base>'s place above. For
// pull/N/head that's the PR's head as it is now: once HEAD's work is pushed
// to the PR's branch, on a fork or not, or the PR merged with it, the lane
// is landed. For <remote>/<branch> it's that branch on the remote.
//
// remote is where to fetch origin from: the lane's recorded URL, or "origin".
// Git resolves a relative origin URL against the worktree, not the repo.
func CheckLanded(ctx context.Context, w Worktree, remote, base, branch, mode string, forge Forge) (Landed, error) {
	// A rebase stopped part way has HEAD at a commit that may already be on
	// origin, while the branch's own commits wait to be replayed. HEAD moved
	// off the branch leaves its commits out of what's checked below, and
	// cleanup deletes the branch.
	cur, p, err := HeadState(ctx, w)
	if err != nil {
		return Landed{}, fmt.Errorf("%w: %v", ErrInconclusive, err)
	}
	if p.Kind != "" {
		return Landed{false, p.String() + " is in progress in the worktree"}, nil
	}
	dirty, err := Dirty(w)
	if err != nil {
		return Landed{}, fmt.Errorf("%w: %v", ErrInconclusive, err)
	}
	if dirty != "" {
		return Landed{false, "uncommitted changes in the worktree"}, nil
	}
	if cur != branch {
		return Landed{false, "the worktree has " + offBranch(cur, branch)}, nil
	}
	b := ResolveBase(base)
	fetchBase := func() error {
		return fetching(ctx, w.Repo, func() error {
			_, err := w.gitCtx(ctx, b.fetchArgs(remote)...)
			return err
		})
	}
	if mode == DeliverLocal {
		// origin/<base> may hold HEAD by plain ancestry even when the
		// local <base> needs a merge-tree this git can't run. A base
		// that isn't origin's has no local branch to look at.
		var ok bool
		var localErr error
		if !b.External() {
			if ok, localErr = contains(w, "refs/heads/"+base); ok {
				return Landed{true, "HEAD's work is on " + base}, nil
			}
		}
		if err := fetchBase(); err != nil {
			return Landed{}, fmt.Errorf("%w: %v", ErrInconclusive, err)
		}
		if ok, err := contains(w, b.Ref); err != nil {
			return Landed{}, err
		} else if ok {
			return Landed{true, "HEAD's work is on " + b.Name()}, nil
		}
		if localErr != nil {
			return Landed{}, localErr
		}
		if b.External() {
			return Landed{false, fmt.Sprintf("branch %s is not on %s yet; push it to the branch behind %s", branch, b.Name(), base)}, nil
		}
		return Landed{false, fmt.Sprintf("branch %s is not in %s yet; merge it into %s", branch, base, base)}, nil
	}
	if err := fetching(ctx, w.Repo, func() error {
		_, err := w.gitCtx(ctx, "fetch", "--prune", remote, "+refs/heads/*:refs/remotes/origin/*")
		return err
	}); err != nil {
		return Landed{}, fmt.Errorf("%w: %v", ErrInconclusive, err)
	}
	if b.External() {
		if err := fetchBase(); err != nil {
			return Landed{}, fmt.Errorf("%w: %v", ErrInconclusive, err)
		}
	}
	head, err := Head(w)
	if err != nil {
		return Landed{}, fmt.Errorf("%w: %v", ErrInconclusive, err)
	}
	unpushed, err := w.git("rev-list", "HEAD", "--not", "--remotes=origin")
	if err != nil {
		return Landed{}, fmt.Errorf("%w: %v", ErrInconclusive, err)
	}
	if unpushed == "" {
		return Landed{true, "HEAD is reachable from origin"}, nil
	}
	// Where a commit's changes may already be: the base, and a merged PR's
	// head and merge commit.
	targets := []string{b.Ref}
	var prHead string
	if forge != nil {
		if pr, err := forge.FindPR(ctx, w.Dir, branch); err == nil && pr != nil && pr.State == "MERGED" {
			if pr.HeadRefOid != "" && (pr.HeadRefOid == head || w.gitOK("merge-base", "--is-ancestor", head, pr.HeadRefOid)) {
				return Landed{true, "merged PR " + pr.URL + " contains HEAD"}, nil
			}
			// HEAD can be the PR's patch rebased after its last push, and
			// a stacked lane's recorded base can be its parent's branch,
			// deleted once the parent merged. The commit the merge made
			// answers both, and later changes to main don't blur it.
			if pr.MergeCommit != nil && isOid(pr.MergeCommit.Oid) {
				if ok, err := contains(w, pr.MergeCommit.Oid); err != nil {
					return Landed{}, err
				} else if ok {
					return Landed{true, fmt.Sprintf("merged PR %s's merge commit %s has HEAD's changes",
						pr.URL, pr.MergeCommit.Oid[:7])}, nil
				}
				targets = append(targets, pr.MergeCommit.Oid)
			}
			if isOid(pr.HeadRefOid) {
				prHead = pr.HeadRefOid
				targets = append(targets, prHead)
			}
		}
	}
	if ok, err := contains(w, b.Ref); err != nil {
		return Landed{}, err
	} else if ok {
		return Landed{true, "HEAD's changes are already on " + b.Name()}, nil
	}
	if !gitenv.NoLazyFetch() {
		return Landed{false, fmt.Sprintf("%d commit(s) not on origin and not merged", len(strings.Fields(unpushed)))}, nil
	}
	missing, err := commitsMissing(w, head, prHead, targets)
	if err != nil {
		return Landed{}, err
	}
	if len(missing) == 0 {
		return Landed{true, "the changes of every commit not on origin are already on " + b.Name() +
			" or in its merged PR"}, nil
	}
	return Landed{false, fmt.Sprintf("%d %s %s: %s", len(missing), MissingCommits, b.Name(),
		listMissing(missing))}, nil
}

// MissingCommits is the words in a not-landed reason that list the lane's
// commits whose changes are on neither the base nor its merged PR.
const MissingCommits = "commit(s) with changes not on"

// missingCommit is a commit whose changes no target has, and how many
// files of the base differ from it.
type missingCommit struct {
	sha   string
	files int
}

// commitsMissing checks each commit on head that no origin branch and no
// merged PR head prHead holds, oldest first, the way a rebase drops a
// commit already upstream: picking it onto a target changes nothing. A
// squash merge, or the same change landed by another PR, passes even when
// main later changed those lines again or the branch as a whole no longer
// merges cleanly. It returns the commits no target has, each with how many
// files of targets[0], the base, differ from its change, or 0 when the base
// has no tree here. Callers check gitenv.NoLazyFetch first: merge-tree
// --merge-base needs git 2.40, and a missing object must read as missing
// rather than be fetched.
func commitsMissing(w Worktree, head, prHead string, targets []string) ([]missingCommit, error) {
	run := func(extra []string, args ...string) (string, error) {
		return w.gitEnvCtx(context.Background(), append(extra, pinned...), args...)
	}
	var trees, have []string
	for _, t := range targets {
		if tree, err := run(nil, "rev-parse", "--verify", "-q", t+"^{tree}"); err == nil {
			trees, have = append(trees, tree), append(have, t)
		}
	}
	args := []string{"rev-list", "--reverse", head, "--not", "--remotes=origin"}
	if prHead != "" {
		if _, err := run(nil, "rev-parse", "--verify", "-q", prHead+"^{commit}"); err == nil {
			args = append(args, prHead)
		}
	}
	list, err := run(nil, args...)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInconclusive, err)
	}
	var missing []missingCommit
	for _, c := range strings.Fields(list) {
		m := missingCommit{sha: c}
		landed := false
		if _, err := run(nil, "rev-parse", "--verify", "-q", c+"^1"); err == nil {
			for i, t := range have {
				ok, files, err := picksEmpty(w, c, t, trees[i])
				if err != nil {
					return nil, err
				}
				if ok {
					landed = true
					break
				}
				if t == targets[0] {
					m.files = files
				}
			}
		}
		if !landed {
			missing = append(missing, m)
		}
	}
	return missing, nil
}

// picksEmpty reports whether picking commit c onto target, whose tree is
// tree, changes nothing. If it would, files is how many paths it changes or
// conflicts on.
func picksEmpty(w Worktree, c, target, tree string) (bool, int, error) {
	env := append([]string{"GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=none"}, pinned...)
	out, err := w.gitEnvCtx(context.Background(), env, "merge-tree", "--write-tree", "--name-only",
		"--merge-base", c+"^1", target, c)
	var ee *exec.ExitError
	conflict := errors.As(err, &ee) && ee.ExitCode() == 1
	if err != nil && !conflict {
		return false, 0, fmt.Errorf("%w: %v", ErrInconclusive, err)
	}
	// The tree, then the conflicted files, then a blank line and messages.
	lines := strings.Split(out, "\n")
	if conflict {
		files := 0
		for _, f := range lines[1:] {
			if f == "" {
				break
			}
			files++
		}
		return false, files, nil
	}
	if lines[0] == tree {
		return true, 0, nil
	}
	diff, err := w.gitEnvCtx(context.Background(), pinned, "diff-tree", "-r", "-z", "--name-only", tree, lines[0])
	if err != nil {
		return false, 0, fmt.Errorf("%w: %v", ErrInconclusive, err)
	}
	return false, strings.Count(diff, "\x00"), nil
}

// listMissing names up to five commits, each with how many files differ.
// It counts files rather than naming them, since the worker chose the names.
func listMissing(ms []missingCommit) string {
	var parts []string
	for i, m := range ms {
		if i == 5 {
			return strings.Join(parts, ", ") + fmt.Sprintf(" and %d more", len(ms)-5)
		}
		s := m.sha[:7]
		switch {
		case m.files == 1:
			s += " (1 file differs)"
		case m.files > 1:
			s += fmt.Sprintf(" (%d files differ)", m.files)
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ", ")
}

// mayOpenSubmodule reports whether merge-tree of commits head and other
// could open a submodule: either side has one, or they have more than one
// merge base, so merge-ort merges the bases too and their history counts.
func mayOpenSubmodule(w Worktree, head, other string) (bool, error) {
	bases, err := w.gitEnvCtx(context.Background(), pinned, "merge-base", "--all", head, other)
	var ee *exec.ExitError
	if err != nil && !(errors.As(err, &ee) && ee.ExitCode() == 1) {
		return false, err
	}
	// No merge base (exit 1): merge-tree refuses unrelated histories.
	if len(strings.Fields(bases)) > 1 {
		return true, nil
	}
	for _, side := range []string{head, other} {
		out, err := w.gitEnvCtx(context.Background(), pinned, "ls-tree", "-r", "-z", side)
		if err != nil {
			return false, err
		}
		for _, e := range strings.Split(out, "\x00") {
			if strings.HasPrefix(e, "160000 ") {
				return true, nil
			}
		}
	}
	return false, nil
}

// pinned turns off replace refs and grafts. Grafts have no command-line
// switch, so both go in the environment.
var pinned = []string{"GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE=/dev/null"}

// contains reports whether ref already has HEAD's work: HEAD is its ancestor,
// or merging HEAD into it changes nothing (a squash or rebase merge). It
// returns ErrInconclusive when merge-tree cannot answer.
func contains(w Worktree, ref string) (bool, error) {
	run := func(extra []string, args ...string) (string, error) {
		return w.gitEnvCtx(context.Background(), append(extra, pinned...), args...)
	}
	// A worker process can outlive its run and move a ref, add a replace ref
	// or write a grafts file while this runs, so every step reads the same
	// commit IDs, with replace refs and grafts off. It can still change what
	// those commits' history reads as, through the shallow file or a loose
	// object git doesn't hash-check, which GIT_ALLOW_PROTOCOL below covers.
	head, err := run(nil, "rev-parse", "--verify", "-q", "HEAD^{commit}")
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrInconclusive, err)
	}
	other, err := run(nil, "rev-parse", "--verify", "-q", ref+"^{commit}")
	if err != nil {
		return false, nil // no such ref holds anything
	}
	if _, err := run(nil, "merge-base", "--is-ancestor", head, other); err == nil {
		return true, nil
	}
	tree, err := run(nil, "rev-parse", "--verify", "-q", other+"^{tree}")
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrInconclusive, err)
	}
	// merge-ort opens the repo checked out at a submodule path, also while
	// merging merge bases, and a worker can make that a partial clone whose
	// lazy fetch runs a command it chose. GIT_NO_LAZY_FETCH stops every lazy
	// fetch in the process; a missing commit then reads as not landed. Older
	// git ignores it, so the guard refuses such histories there, and
	// GIT_ALLOW_PROTOCOL stops the fetch if the history changes after the
	// guard looks.
	if !gitenv.NoLazyFetch() {
		if may, err := mayOpenSubmodule(w, head, other); err != nil {
			return false, fmt.Errorf("%w: %v", ErrInconclusive, err)
		} else if may {
			return false, fmt.Errorf("%w: squash-merge detection in a repo with submodules or more than one merge base "+
				"needs git 2.45 or later; check by hand that the work landed", ErrInconclusive)
		}
	}
	out, err := run([]string{"GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=none"}, "merge-tree", "--write-tree", other, head)
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, nil // conflicts: not landed
	}
	if err != nil && !gitenv.MergeTreeWriteTree() {
		return false, fmt.Errorf("%w: squash-merge detection needs git 2.38 or later: %v", ErrInconclusive, err)
	}
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrInconclusive, err)
	}
	return strings.SplitN(out, "\n", 2)[0] == tree, nil
}

// isOid reports whether s is a full SHA-1 or SHA-256 object name, so a
// forge's value can't reach git as an option or a revision expression.
func isOid(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}
