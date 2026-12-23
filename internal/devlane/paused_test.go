package devlane

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkata91/agent-kernel/internal/store"
)

// rebaseOnto starts a rebase of wt's branch onto origin/main with args, and
// wants it to stop part way.
func rebaseOnto(t *testing.T, wt string, env []string, args ...string) {
	t.Helper()
	must(t, wt, "fetch", "-q", "origin")
	cmd := exec.Command("git", append([]string{"-C", wt, "rebase"}, append(args, "origin/main")...)...)
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err == nil && !strings.Contains(string(out), "Stopped") {
		t.Fatalf("rebase did not stop:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(must(t, wt, "rev-parse", "--absolute-git-dir"), "rebase-merge")); err != nil {
		t.Fatalf("no rebase in progress: %v", err)
	}
}

func TestVerifyAndDeliverRefuseMidRebase(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "p")
	l := &store.Lane{ID: "p", Pack: "dev", Repo: f.repo, Worktree: wt, BaseBranch: "main", Branch: "ak/p"}
	commit(t, wt, "clash.txt", "ours\n")
	write(t, filepath.Join(f.seed, "clash.txt"), "theirs\n")
	must(t, f.seed, "add", ".")
	must(t, f.seed, "commit", "-qm", "theirs")
	must(t, f.seed, "push", "-q", "origin", "HEAD:main")
	onto := must(t, f.seed, "rev-parse", "HEAD")
	rebaseOnto(t, wt, nil)
	must(t, wt, "add", "clash.txt") // a partial resolution, staged

	p, err := PausedOp(t.Context(), f.wt(wt))
	if err != nil || p != (Paused{Kind: "rebase", Branch: "ak/p", Onto: onto}) {
		t.Fatalf("PausedOp %+v %v", p, err)
	}
	lead := "a rebase of ak/p onto " + shortSHA(onto) + " is in progress in the worktree"
	refused := func(what string, r Reject, err error) {
		t.Helper()
		if err != nil || r.Reason != lead || !strings.Contains(r.Feedback, "git rebase --continue") ||
			!strings.Contains(r.Feedback, "git rebase --abort") {
			t.Fatalf("%s did not refuse the paused rebase: %+v %v", what, r, err)
		}
	}
	_, r, err := Precheck(t.Context(), l)
	refused("Precheck", r, err)
	d, err := DeliverHead(t.Context(), nil, 0, l, nil, "", must(t, wt, "rev-parse", "HEAD"))
	refused("DeliverHead", d.Reject, err)
	r, err = ConfirmNoChange(l)
	refused("ConfirmNoChange", r, err)
	r, err = ConfirmFollowNoChange(l, "")
	refused("ConfirmFollowNoChange", r, err)
	// The kernel left the rebase as it was.
	if p2, _ := PausedOp(t.Context(), f.wt(wt)); p2 != p {
		t.Fatalf("rebase changed: %+v", p2)
	}
}

// A rebase paused before its first pick has HEAD on origin/main and nothing
// uncommitted, so without a look at the rebase the branch's commits would
// count as landed and cleanup would delete them.
func TestCleanPausedRebaseIsNotLanded(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "q")
	commit(t, wt, "q.txt", "q\n")
	rebaseOnto(t, wt, []string{"GIT_SEQUENCE_EDITOR=sed -i 1ibreak"}, "-i")
	if st := must(t, wt, "status", "--porcelain"); st != "" {
		t.Fatalf("not clean: %q", st)
	}
	res, err := CheckLanded(t.Context(), f.wt(wt), "origin", "main", "ak/q", DeliverPR, nil)
	if err != nil || res.Landed || !strings.Contains(res.Reason, "a rebase of ak/q onto ") {
		t.Fatalf("CheckLanded %+v %v", res, err)
	}
	if got, err := Changes(f.wt(wt), "main"); err != nil || !strings.HasPrefix(got, "a rebase of ak/q onto ") {
		t.Fatalf("Changes %q %v", got, err)
	}
	l := &store.Lane{ID: "q", Pack: "dev", Repo: f.repo, Worktree: wt, BaseBranch: "main", Branch: "ak/q"}
	if _, r, err := Precheck(t.Context(), l); err != nil || !strings.HasPrefix(r.Reason, "a rebase of ak/q onto ") {
		t.Fatalf("Precheck %+v %v", r, err)
	}
}

func TestPrecheckRefusesDetachedHead(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "h")
	commit(t, wt, "h.txt", "h\n")
	must(t, wt, "checkout", "-q", "--detach")
	l := &store.Lane{ID: "h", Pack: "dev", Repo: f.repo, Worktree: wt, BaseBranch: "main", Branch: "ak/h"}
	if _, r, err := Precheck(t.Context(), l); err != nil || r.Reason != "HEAD in the worktree is detached, not on ak/h" ||
		!strings.Contains(r.Feedback, "git switch ak/h") {
		t.Fatalf("Precheck %+v %v", r, err)
	}
	err := EnsureWorktree(t.Context(), f.repo, wt, "ak/h", "main", "")
	if err == nil || !strings.Contains(err.Error(), "has a detached HEAD, not ak/h") {
		t.Fatalf("EnsureWorktree %v", err)
	}
}

func TestMergeInProgress(t *testing.T) {
	f := newFixture(t)
	wt := f.worktree(t, "m")
	commit(t, wt, "clash.txt", "ours\n")
	write(t, filepath.Join(f.seed, "clash.txt"), "theirs\n")
	must(t, f.seed, "add", ".")
	must(t, f.seed, "commit", "-qm", "theirs")
	must(t, f.seed, "push", "-q", "origin", "HEAD:main")
	must(t, wt, "fetch", "-q", "origin")
	if _, err := git(wt, "merge", "-q", "origin/main"); err == nil {
		t.Fatal("merge did not stop")
	}
	if err := EnsureWorktree(t.Context(), f.repo, wt, "ak/m", "main", ""); err != nil {
		t.Fatalf("EnsureWorktree refused a merge on the lane's branch: %v", err)
	}
	l := &store.Lane{ID: "m", Pack: "dev", Repo: f.repo, Worktree: wt, BaseBranch: "main", Branch: "ak/m"}
	if b := Brief(l, 2, nil, nil, ""); !strings.Contains(b, "A merge is in progress in this worktree") ||
		!strings.Contains(b, "git merge --abort") {
		t.Fatalf("brief does not say a merge is in progress:\n%s", b)
	}
	if _, r, err := Precheck(t.Context(), l); err != nil || r.Reason != "a merge is in progress in the worktree" {
		t.Fatalf("Precheck %+v %v", r, err)
	}
	if !gitOK(wt, "rev-parse", "-q", "--verify", "MERGE_HEAD") {
		t.Fatal("the merge was ended")
	}
}
