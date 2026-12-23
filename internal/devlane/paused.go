package devlane

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/venkata91/agent-kernel/internal/store"
)

// Paused is a git operation stopped part way in a worktree, such as a rebase
// waiting on a conflict. Kind is "" when there is none.
type Paused struct {
	Kind   string // "rebase", "am", "merge", "cherry-pick" or "revert"
	Branch string // the branch a rebase rewrites, or "" if it started on a detached HEAD
	Onto   string // the commit a rebase replays onto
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
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		dir := filepath.Join(gitDir, d)
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			continue
		}
		if d == "rebase-apply" && present(filepath.Join(dir, "applying")) {
			return Paused{Kind: "am"}, nil
		}
		p := Paused{Kind: "rebase", Onto: readLine(filepath.Join(dir, "onto"))}
		if b, ok := strings.CutPrefix(readLine(filepath.Join(dir, "head-name")), "refs/heads/"); ok {
			p.Branch = b
		}
		return p, nil
	}
	for _, f := range []struct{ file, kind string }{
		{"MERGE_HEAD", "merge"}, {"CHERRY_PICK_HEAD", "cherry-pick"}, {"REVERT_HEAD", "revert"},
	} {
		if present(filepath.Join(gitDir, f.file)) {
			return Paused{Kind: f.kind}, nil
		}
	}
	return Paused{}, nil
}

func present(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// readLine is the trimmed start of git's small state file at path, or "".
func readLine(path string) string { return strings.TrimSpace(readSmall(path, 4096)) }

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

%s is in progress in this worktree: an earlier run stopped part way through it. Check git status, then finish it (resolve the conflicts, git add them, then %s) or abort it (%s) before you go on. Do not report complete, needs_decision or blocked while it is in progress, unless your question is about that conflict, and then say so in the question.

`, capitalize(p.String()), p.Continue(), p.Abort())
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
