package supervisor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// conflict leaves wt with a commit on its branch and a detached commit that
// changes the same file differently, and returns the detached one.
func conflict(t *testing.T, wt, branch string) string {
	t.Helper()
	base := git(t, wt, "rev-parse", "HEAD")
	writeFile(t, wt, "clash.txt", "ours\n")
	git(t, wt, "add", ".")
	git(t, wt, "commit", "-qm", "ours")
	git(t, wt, "checkout", "-q", "--detach", base)
	writeFile(t, wt, "clash.txt", "theirs\n")
	git(t, wt, "add", ".")
	git(t, wt, "commit", "-qm", "theirs")
	theirs := git(t, wt, "rev-parse", "HEAD")
	git(t, wt, "checkout", "-q", branch)
	return theirs
}

// stopsOnConflict runs git in wt and wants it to stop on a conflict.
func stopsOnConflict(t *testing.T, wt string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", wt}, args...)...).CombinedOutput(); err == nil {
		t.Fatalf("git %v did not stop on a conflict:\n%s", args, out)
	}
}

// parkOn launches a lane, lets mess change its worktree, then parks it on a
// question and answers it, and returns the lane id.
func parkOn(t *testing.T, e *env, mess func(wt, branch string)) string {
	t.Helper()
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	e.hook(r1, adapter.HookBusy)
	l := e.lane(id)
	mess(l.Worktree, l.Branch)
	e.declare(r1, worker.Declaration{Kind: worker.NeedsDecision, Question: "Which side wins?", Options: []string{"ours", "theirs"}})
	e.tick()
	e.want(id, "parked/decision")
	if res := e.send(CmdAnswer, id, Command{Answer: "ours"}); res != "answered; lane requeued" {
		t.Fatalf("answer: %q", res)
	}
	return id
}

func TestParkedMidRebaseRelaunches(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	var onto string
	id := parkOn(t, e, func(wt, branch string) {
		onto = conflict(t, wt, branch)
		stopsOnConflict(t, wt, "rebase", onto)
		git(t, wt, "add", "clash.txt") // a partial resolution, staged
	})
	qs, _ := store.Decisions(e.sv.S.DB, id, false)
	// The kernel's note stays out of the worker's text.
	if len(qs) != 1 || qs[0].Question != "Which side wins?" ||
		qs[0].KernelNote != "a rebase of ak/"+id+" onto "+onto[:12]+" is in progress in the worktree. The next run resumes it." {
		t.Fatalf("question does not say the rebase is paused: %+v", qs)
	}
	e.want(id, "running")
	r2 := e.launches(2)
	if !strings.Contains(r2.Spec.Prompt, "## Unfinished git operation\n\nA rebase of ak/"+id+" onto "+onto[:12]+" is in progress") ||
		!strings.Contains(r2.Spec.Prompt, "git rebase --continue") || !strings.Contains(r2.Spec.Prompt, "git rebase --abort") {
		t.Fatalf("relaunch prompt does not tell the worker about the rebase:\n%s", r2.Spec.Prompt)
	}
	// The kernel left the worker's rebase and its staged resolution alone.
	wt := e.lane(id).Worktree
	if st := git(t, wt, "status", "--porcelain"); !strings.Contains(st, "clash.txt") {
		t.Fatalf("staged resolution gone: %q", st)
	}
	if _, err := exec.Command("git", "-C", wt, "symbolic-ref", "-q", "HEAD").Output(); err == nil {
		t.Fatal("the rebase was ended")
	}

	// Complete mid-rebase goes back to the worker instead of delivering.
	e.declare(r2, worker.Declaration{Kind: worker.Complete, Note: "done"})
	e.tick()
	e.tick()
	if l := e.lane(id); !strings.Contains(l.Feedback, "a rebase of ak/"+id+" onto "+onto[:12]+" is in progress in the worktree") ||
		l.PRURL != "" {
		t.Fatalf("delivered mid-rebase: state %s/%s feedback %q pr %q", l.State, l.ParkedReason, l.Feedback, l.PRURL)
	}
}

func TestParkedMidMergeRelaunches(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := parkOn(t, e, func(wt, branch string) {
		stopsOnConflict(t, wt, "merge", "-q", conflict(t, wt, branch))
	})
	e.want(id, "running")
	r2 := e.launches(2)
	if !strings.Contains(r2.Spec.Prompt, "A merge is in progress in this worktree") {
		t.Fatalf("relaunch prompt does not tell the worker about the merge:\n%s", r2.Spec.Prompt)
	}
}

func TestDetachedHeadStillFailsLaunch(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := parkOn(t, e, func(wt, _ string) {
		git(t, wt, "checkout", "-q", "--detach")
	})
	l := e.want(id, "failed")
	if !strings.Contains(l.OutcomeReason, "has a detached HEAD, not ak/"+id) ||
		!strings.Contains(l.OutcomeReason, "switch ak/"+id) || !strings.Contains(l.OutcomeReason, "retry the lane") {
		t.Fatalf("reason %q", l.OutcomeReason)
	}
}

func TestRebaseOfAnotherBranchFailsLaunch(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := parkOn(t, e, func(wt, branch string) {
		onto := conflict(t, wt, branch)
		git(t, wt, "checkout", "-q", "-b", "side")
		stopsOnConflict(t, wt, "rebase", onto)
	})
	// The captain answering was told the launch would fail, and why.
	qs, _ := store.Decisions(e.sv.S.DB, id, false)
	if len(qs) != 1 || !strings.HasPrefix(qs[0].KernelNote, "a rebase of side onto ") ||
		!strings.Contains(qs[0].KernelNote, "HEAD is detached, not ak/"+id+", so the next launch fails.") ||
		!strings.Contains(qs[0].KernelNote, " rebase --abort (which drops its progress)") ||
		strings.Contains(qs[0].KernelNote, "resumes") {
		t.Fatalf("kernel note %+v", qs)
	}
	l := e.want(id, "failed")
	if !strings.Contains(l.OutcomeReason, "with a rebase of side onto") || !strings.Contains(l.OutcomeReason, "rebase --abort") {
		t.Fatalf("reason %q", l.OutcomeReason)
	}
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An attention item carries the kernel's note beside the worker's question,
// not inside the text that holds the worker's words.
func TestAttentionKernelNoteApart(t *testing.T) {
	const note = "a rebase of ak/x onto 0123456789ab is in progress in the worktree. The next run resumes it."
	it := AttentionItem{Kind: AttnQuestion, Lane: &LaneView{Questions: []store.Decision{{Question: "which side?", KernelNote: note}}}}
	if n := it.Note(); n.Text != "which side?" || n.KernelNote != note || !n.WorkerWords {
		t.Fatalf("note %+v", n)
	}
}
