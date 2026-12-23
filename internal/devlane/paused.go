package devlane

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Paused is a git operation stopped part way in a worktree, such as a rebase
// waiting on a conflict. Kind is "" when there is none.
type Paused struct {
	Kind string // "rebase", "am", "merge", "cherry-pick" or "revert"
	// Branch is the branch a rebase rewrites, or "" if it started on a
	// detached HEAD or git's record of it doesn't read as a branch name.
	// Other is set in that last case.
	Branch string
	Other  bool
	Onto   string // the commit a rebase replays onto, or "" if git's record isn't a commit ID
}

// String names p in the kernel's words, such as "a rebase of ak/x onto
// cdefb0f".
func (p Paused) String() string {
	switch p.Kind {
	case "":
		return ""
	case "rebase":
		s := "a rebase"
		if p.Branch != "" {
			s += " of " + p.Branch
		} else if p.Other {
			s += " of another branch"
		}
		if p.Onto != "" {
			s += " onto " + shortSHA(p.Onto)
		}
		return s
	case "am":
		return "a git am"
	default:
		return "a " + p.Kind
	}
}

// Abort is the git command that drops p and puts back what was there before
// it started. The kernel only ever names it: aborting drops the resolution
// a worker has made so far.
func (p Paused) Abort() string {
	if p.Kind == "" {
		return ""
	}
	return "git " + p.Kind + " --abort"
}

// Continue is the git command that goes on with p once its conflicts are
// resolved and staged.
func (p Paused) Continue() string {
	switch p.Kind {
	case "", "merge":
		return "git commit"
	}
	return "git " + p.Kind + " --continue"
}

// PausedOp reads which git operation, if any, is stopped part way in w. It
// reads the files git keeps in the worktree's git dir and runs nothing else
// there.
func PausedOp(ctx context.Context, w Worktree) (Paused, error) {
	gitDir, err := w.gitCtx(ctx, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return Paused{}, err
	}
	return pausedIn(gitDir), nil
}

// pausedIn is PausedOp for the worktree whose git dir is gitDir.
func pausedIn(gitDir string) Paused {
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		dir := filepath.Join(gitDir, d)
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			continue
		}
		if d == "rebase-apply" && present(filepath.Join(dir, "applying")) {
			return Paused{Kind: "am"}
		}
		// A worker can write these files, and what they name reaches the
		// kernel's own messages, so only a plain commit ID and branch name
		// get through.
		p := Paused{Kind: "rebase"}
		if onto := readLine(filepath.Join(dir, "onto")); commitID.MatchString(onto) {
			p.Onto = onto
		}
		switch head := readLine(filepath.Join(dir, "head-name")); {
		case head == "detached HEAD":
		case strings.HasPrefix(head, "refs/heads/") && branchName(strings.TrimPrefix(head, "refs/heads/")):
			p.Branch = strings.TrimPrefix(head, "refs/heads/")
		default:
			p.Other = true
		}
		return p
	}
	for _, f := range []struct{ file, kind string }{
		{"MERGE_HEAD", "merge"}, {"CHERRY_PICK_HEAD", "cherry-pick"}, {"REVERT_HEAD", "revert"},
	} {
		if present(filepath.Join(gitDir, f.file)) {
			return Paused{Kind: f.kind}
		}
	}
	// A cherry-pick or revert of several commits keeps its sequencer after
	// the worker commits one it stopped on, until the rest are done.
	if fi, err := os.Lstat(filepath.Join(gitDir, "sequencer")); err == nil && fi.IsDir() {
		kind := "cherry-pick"
		if strings.HasPrefix(readLine(filepath.Join(gitDir, "sequencer", "todo")), "revert") {
			kind = "revert"
		}
		return Paused{Kind: kind}
	}
	return Paused{}
}

var commitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// branchName reports whether b is a branch name the kernel will repeat: a
// stricter test than git check-ref-format --branch, in plain characters.
func branchName(b string) bool {
	if b == "" || len(b) > 200 || strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") ||
		strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".") || strings.HasSuffix(b, ".lock") ||
		strings.Contains(b, "..") || strings.Contains(b, "//") || strings.Contains(b, "/.") || strings.HasPrefix(b, ".") {
		return false
	}
	for _, r := range b {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._/-", r)) {
			return false
		}
	}
	return true
}

// Resumable reports whether a launch takes a worktree whose HEAD is on cur
// ("" when detached) with p in progress, as the lane's on branch: HEAD is on
// branch, or a rebase of branch has detached it. Anything else fails the
// launch.
func Resumable(p Paused, cur, branch string) bool {
	return cur == branch || cur == "" && p.Kind == "rebase" && p.Branch == branch
}

// HeadState reads where w's HEAD is (its branch, or "" when detached) and
// what operation is paused there.
func HeadState(ctx context.Context, w Worktree) (cur string, p Paused, err error) {
	// One git call: the supervisor runs this as a worker parks, in its tick.
	out, err := w.gitCtx(ctx, "rev-parse", "--absolute-git-dir", "--symbolic-full-name", "HEAD")
	if err != nil {
		return "", Paused{}, err
	}
	gitDir, head, _ := strings.Cut(out, "\n")
	// A detached HEAD reads as HEAD.
	cur, _ = strings.CutPrefix(strings.TrimSpace(head), "refs/heads/")
	if cur == "HEAD" || !strings.HasPrefix(strings.TrimSpace(head), "refs/heads/") {
		cur = ""
	}
	return cur, pausedIn(strings.TrimSpace(gitDir)), nil
}

// ParkNote is the kernel's note on a lane that parks with its worktree in
// the middle of a git operation or off its branch, or "" if neither. It
// says whether the next launch picks the worktree up.
func ParkNote(ctx context.Context, w Worktree, branch string) string {
	cur, p, err := HeadState(ctx, w)
	if err != nil || (p.Kind == "" && cur == branch) {
		return ""
	}
	if Resumable(p, cur, branch) {
		return p.String() + " is in progress in the worktree. The next run resumes it."
	}
	at := "HEAD is detached"
	if cur != "" {
		at = "the worktree is on branch " + cur
	}
	s := at + ", not " + branch + ", so the next launch fails."
	if p.Kind != "" {
		s = p.String() + " is in progress in the worktree and " + s +
			" Finish it there or run git -C " + w.Dir + " " + strings.TrimPrefix(p.Abort(), "git ") +
			" (which drops its progress), check out " + branch + ", then answer or retry the lane."
	} else {
		s = capitalize(s) + " Check out " + branch + " there (git -C " + w.Dir + " switch " + branch + ") first."
	}
	return s
}

func present(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// readLine is the trimmed first line of git's small state file at path, or
// "".
func readLine(path string) string {
	first, _, _ := strings.Cut(readSmall(path, 4096), "\n")
	return strings.TrimSpace(first)
}

// OnBranch checks that w is ready for the kernel to verify or deliver
// branch: HEAD is on it and no git operation is stopped part way. A non-empty
// reject says what the worker must do first.
func OnBranch(ctx context.Context, w Worktree, branch string) (Reject, error) {
	p, err := PausedOp(ctx, w)
	if err != nil {
		return Reject{}, err
	}
	if p.Kind != "" {
		lead := p.String() + " is in progress in the worktree"
		return Reject{fmt.Sprintf("%s. Finish it (resolve the conflicts, git add them, then %s) or abort it (%s), "+
			"so that HEAD is on %s with your change committed, then report again.", lead, p.Continue(), p.Abort(), branch),
			lead}, nil
	}
	cur, err := w.gitCtx(ctx, "symbolic-ref", "-q", "--short", "HEAD")
	if ctx.Err() != nil {
		return Reject{}, ctx.Err()
	}
	if err == nil && cur == branch {
		return Reject{}, nil
	}
	lead := "HEAD in the worktree is detached, not on " + branch
	if err == nil && cur != "" {
		lead = fmt.Sprintf("the worktree is on branch %s, not %s", cur, branch)
	}
	return Reject{fmt.Sprintf("%s. Put your commits on %s and check it out (git switch %s), then report again.",
		lead, branch, branch), lead}, nil
}

// pausedNote is what a launch prompt says about an operation stopped part
// way in the lane's worktree, or "" if there is none.
func pausedNote(l *store.Lane) string {
	if l.Worktree == "" {
		return ""
	}
	if _, err := os.Lstat(l.Worktree); err != nil {
		return ""
	}
	p, err := PausedOp(context.Background(), LaneWorktree(l))
	if err != nil || p.Kind == "" {
		return ""
	}
	return fmt.Sprintf(`## Unfinished git operation

%s is in progress in this worktree: an earlier run stopped part way through it. Check git status, then finish it (resolve the conflicts, git add them, then %s) or abort it (%s) before you go on. Do not report while it is in progress, unless you are asking the captain about that conflict, and then say so in the question.

`, capitalize(p.String()), p.Continue(), p.Abort())
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
