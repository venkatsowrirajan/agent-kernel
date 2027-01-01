package devlane

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/gitenv"
)

// A lane's PR squash-merged without the nit commit the lane made after its
// last push, main then changed the PR's lines again, and the nit reached
// main through another PR. Every change of the lane is on main, though no
// commit id matches and the branch as a whole no longer merges cleanly, so
// it landed. The same nit landed with one line different is not landed, and
// the refusal names that commit alone.
func TestCheckLandedByCommit(t *testing.T) {
	if !gitenv.NoLazyFetch() {
		t.Skip("the per-commit check needs git 2.45 or later")
	}
	f := newFixture(t)
	forge := &fakeForge{origin: f.origin, prs: map[string]*PR{}}
	check := func(wt, branch string) Landed {
		t.Helper()
		l, err := CheckLanded(t.Context(), f.wt(wt), "origin", "main", branch, DeliverPR, forge)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	pushMain := func(file, content, msg string) string {
		t.Helper()
		must(t, f.seed, "pull", "-q", "origin", "main")
		write(t, filepath.Join(f.seed, file), content)
		must(t, f.seed, "add", ".")
		must(t, f.seed, "commit", "-qm", msg)
		must(t, f.seed, "push", "-q", "origin", "HEAD:main")
		return must(t, f.seed, "rev-parse", "HEAD")
	}

	ok := f.worktree(t, "ok")
	bad := f.worktree(t, "bad")
	var nits []string
	for _, c := range []struct{ wt, name string }{{ok, "ok"}, {bad, "bad"}} {
		pushed := commit(t, c.wt, c.name+".txt", "pr\n")
		must(t, c.wt, "push", "-q", "origin", "HEAD:refs/heads/ak/"+c.name)
		squash := pushMain(c.name+".txt", "pr\n", "squash of "+c.name)
		forge.prs["ak/"+c.name] = &PR{URL: "pr/" + c.name, State: "MERGED", HeadRefOid: pushed,
			MergeCommit: &Commit{Oid: squash}}
		must(t, f.origin, "update-ref", "-d", "refs/heads/ak/"+c.name)
		nits = append(nits, commit(t, c.wt, c.name+"-nit.txt", "one\ntwo\n"))
	}
	pushMain("ok.txt", "changed on main later\n", "later")
	pushMain("ok-nit.txt", "one\ntwo\n", "land the nit from another PR")
	pushMain("bad-nit.txt", "one\nTWO\n", "land the nit with a line changed")

	if l := check(ok, "ak/ok"); !l.Landed || !strings.Contains(l.Reason, "origin/main") {
		t.Fatalf("every change on main: %+v", l)
	}
	l := check(bad, "ak/bad")
	if l.Landed || !strings.Contains(l.Reason, nits[1][:7]) || !strings.Contains(l.Reason, "(1 file differs)") ||
		strings.Contains(l.Reason, "2 commit") {
		t.Fatalf("one line differs: %+v", l)
	}
}
