package devlane

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// prFixture adds what a PR from a fork looks like to f: a fork remote whose
// topic branch has one commit on main, and origin's refs/pull/7/head at that
// commit, as GitHub keeps it. It returns the fork's path and the commit.
func prFixture(t *testing.T, f *fixture) (fork, tip string) {
	t.Helper()
	fork = filepath.Join(f.tmp, "fork.git")
	must(t, f.tmp, "clone", "-q", "--bare", f.origin, fork)
	tip = commit(t, f.seed, "pr.txt", "pr")
	must(t, f.seed, "push", "-q", fork, "HEAD:refs/heads/topic")
	must(t, f.seed, "push", "-q", f.origin, "HEAD:refs/pull/7/head")
	must(t, f.repo, "remote", "add", "fork", fork)
	return fork, tip
}

// fetchSpecs is the repo's git config for fetching, which a lane's base must
// never change.
func fetchSpecs(t *testing.T, repo string) string {
	t.Helper()
	out, _ := git(repo, "config", "--get-regexp", `^(remote|branch)\.`)
	return out
}

// ResolveBase reads only the name, so it needs no repo.
func TestResolveBase(t *testing.T) {
	for _, c := range []struct{ base, remote, src, ref, name string }{
		{"main", "", "refs/heads/main", "refs/remotes/origin/main", "origin/main"},
		{"release/1.2", "", "refs/heads/release/1.2", "refs/remotes/origin/release/1.2", "origin/release/1.2"},
		{"pull/3955/head", "", "refs/pull/3955/head", "refs/ak/base/pull/3955/head", "refs/ak/base/pull/3955/head"},
		{"refs/remotes/fork/a/b", "fork", "refs/heads/a/b", "refs/ak/base/fork/a/b", "refs/ak/base/fork/a/b"},
		// Unpinned, fork/a/b is a branch on origin, whatever remotes exist.
		{"fork/a/b", "", "refs/heads/fork/a/b", "refs/remotes/origin/fork/a/b", "origin/fork/a/b"},
		{"origin/x", "", "refs/heads/origin/x", "refs/remotes/origin/origin/x", "origin/origin/x"},
		{"pull/0/head", "", "refs/heads/pull/0/head", "refs/remotes/origin/pull/0/head", "origin/pull/0/head"},
		// A remote git would read as an option is no remote.
		{"refs/remotes/-x/b", "", "refs/heads/refs/remotes/-x/b", "refs/remotes/origin/refs/remotes/-x/b",
			"origin/refs/remotes/-x/b"},
	} {
		b := ResolveBase(c.base)
		if b.Remote != c.remote || b.Src != c.src || b.Ref != c.ref || b.Name() != c.name {
			t.Errorf("%s: got %+v named %s", c.base, b, b.Name())
		}
		if b.External() != strings.HasPrefix(c.ref, "refs/ak/") {
			t.Errorf("%s: external %v", c.base, b.External())
		}
	}
}

// A submit's <remote>/<branch> is pinned to the remote only when origin
// lacks that branch, and once pinned a later remote change can't move it.
func TestPinBase(t *testing.T) {
	f := newFixture(t)
	prFixture(t, f)
	// origin has fork/x, so fork/x stays origin's even with a fork remote.
	must(t, f.seed, "push", "-q", "origin", "HEAD:refs/heads/fork/x", "HEAD:refs/heads/rel/1")
	must(t, f.repo, "fetch", "-q", "origin")
	// origin has fork/sync too, but the repo hasn't fetched it: origin is
	// asked, not its remote-tracking refs.
	must(t, f.seed, "push", "-q", "origin", "HEAD:refs/heads/fork/sync")
	pin := func(base string) (string, error) { return PinBase(t.Context(), f.repo, f.origin, base) }
	for base, want := range map[string]string{
		"main":                     "main",
		"pull/7/head":              "pull/7/head",
		"fork/topic":               "refs/remotes/fork/topic",
		"fork/x":                   "fork/x",
		"fork/sync":                "fork/sync",
		"rel/1":                    "rel/1",
		"nope/x":                   "nope/x",
		"origin/x":                 "origin/x",
		"refs/remotes/fork/x":      "refs/remotes/fork/x",
		"refs/remotes/origin/main": "main",
	} {
		if got, err := pin(base); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", base, got, err, want)
		}
	}
	for _, base := range []string{"refs/remotes/nope/x", "refs/remotes/fork", "refs/remotes/origin/"} {
		if got, err := pin(base); err == nil {
			t.Errorf("%s: pinned to %q", base, got)
		}
	}
	// A pinned name resolves the same after the remotes change.
	// An origin that can't be asked leaves the pin open, not guessed.
	if got, err := PinBase(t.Context(), f.repo, filepath.Join(f.tmp, "gone.git"), "fork/topic"); err == nil ||
		!strings.Contains(err.Error(), "can't ask origin whether it has branch fork/topic") {
		t.Errorf("origin gone: %q %v", got, err)
	}
	pinned, _ := pin("fork/topic")
	must(t, f.repo, "remote", "remove", "fork")
	must(t, f.repo, "remote", "add", "rel", f.origin)
	if b := ResolveBase(pinned); b.Remote != "fork" || b.Ref != "refs/ak/base/fork/topic" {
		t.Errorf("fork/topic after the remote went: %+v", b)
	}
	if b := ResolveBase("rel/1"); b.External() {
		t.Errorf("rel/1 after a rel remote came: %+v", b)
	}
}

// onBase makes a worktree for lane name on base.
func (f *fixture) onBase(t *testing.T, name, base string) string {
	t.Helper()
	wt := filepath.Join(f.tmp, "wt-"+name)
	if err := CreateWorktree(context.Background(), f.repo, wt, "ak/"+name, base); err != nil {
		t.Fatal(err)
	}
	return wt
}

// A lane can start on a PR's head or a fork's branch, fetched into a ref of
// the kernel's own, without a change to the repo's git config.
func TestWorktreeOnExternalBase(t *testing.T) {
	f := newFixture(t)
	_, tip := prFixture(t, f)
	before := fetchSpecs(t, f.repo)
	for i, base := range []string{"pull/7/head", "refs/remotes/fork/topic"} {
		name := fmt.Sprint("e", i)
		wt := f.onBase(t, name, base)
		w := f.wt(wt)
		ref := ResolveBase(base).Ref
		if head, _ := Head(w); head != tip {
			t.Fatalf("%s: HEAD %s, want the base's tip %s", base, head, tip)
		}
		if got := must(t, f.repo, "rev-parse", ref); got != tip {
			t.Fatalf("%s: kernel ref at %s", base, got)
		}
		if n, err := Ahead(w, base); err != nil || n != 0 {
			t.Fatalf("%s: ahead %d %v", base, n, err)
		}
		commit(t, wt, "lane.txt", "lane")
		if n, err := Ahead(w, base); err != nil || n != 1 {
			t.Fatalf("%s: ahead after a commit %d %v", base, n, err)
		}
		if got, err := Changes(w, "ak/"+name, base); err != nil || got != "1 commit(s) beyond "+ref {
			t.Fatalf("%s: changes %q %v", base, got, err)
		}
	}
	if after := fetchSpecs(t, f.repo); after != before {
		t.Fatalf("git config changed:\n%s\nwas:\n%s", after, before)
	}
}

// A lane on a PR's head lands once its work is on the PR's branch, which
// lives on a fork: GitHub moves refs/pull/N/head with it. The kernel never
// pushes there; the test plays the user pushing.
func TestCheckLandedPullBase(t *testing.T) {
	f := newFixture(t)
	fork, _ := prFixture(t, f)
	wt := f.onBase(t, "p", "pull/7/head")
	head := commit(t, wt, "lane.txt", "lane")
	for _, mode := range []string{DeliverLocal, DeliverPush} {
		l, err := CheckLanded(t.Context(), f.wt(wt), f.origin, "pull/7/head", "ak/p", mode, nil)
		if err != nil || l.Landed || mode == DeliverLocal &&
			l.Reason != "branch ak/p is not on refs/ak/base/pull/7/head yet; push it to the branch behind pull/7/head" {
			t.Fatalf("%s, before the push: %+v %v", mode, l, err)
		}
	}
	must(t, wt, "push", "-q", fork, "HEAD:refs/heads/topic")
	must(t, wt, "push", "-q", f.origin, head+":refs/pull/7/head") // GitHub's move
	// Push mode first, so its own fetch must bring the PR's new head.
	for _, mode := range []string{DeliverPush, DeliverLocal} {
		l, err := CheckLanded(t.Context(), f.wt(wt), f.origin, "pull/7/head", "ak/p", mode, nil)
		if err != nil || !l.Landed || !strings.Contains(l.Reason, "refs/ak/base/pull/7/head") {
			t.Fatalf("%s, on the PR's head: %+v %v", mode, l, err)
		}
	}
	// Cleanup's other gate: nothing would be lost but the worktree.
	if got, err := Changes(f.wt(wt), "ak/p", "pull/7/head"); err != nil || got != "" {
		t.Fatalf("changes after landing: %q %v", got, err)
	}
}

// A lane on a fork's branch lands once that branch holds its work.
func TestCheckLandedForkBase(t *testing.T) {
	f := newFixture(t)
	fork, _ := prFixture(t, f)
	const base = "refs/remotes/fork/topic"
	wt := f.onBase(t, "k", base)
	commit(t, wt, "lane.txt", "lane")
	if l, err := CheckLanded(t.Context(), f.wt(wt), f.origin, base, "ak/k", DeliverLocal, nil); err != nil || l.Landed {
		t.Fatalf("before the push: %+v %v", l, err)
	}
	must(t, wt, "push", "-q", fork, "HEAD:refs/heads/topic")
	// Push mode first, so its own fetch must bring the branch's new tip.
	for _, c := range [][2]string{{DeliverPush, "HEAD's changes are already on refs/ak/base/fork/topic"},
		{DeliverLocal, "HEAD's work is on refs/ak/base/fork/topic"}} {
		if l, err := CheckLanded(t.Context(), f.wt(wt), f.origin, base, "ak/k", c[0], nil); err != nil ||
			!l.Landed || l.Reason != c[1] {
			t.Fatalf("%s, on the fork's branch: %+v %v", c[0], l, err)
		}
	}
}

// A local lane on a PR's head or a fork's branch lands by a push there,
// which the captain runs, not a merge into a local branch.
func TestLandLocalExternalBase(t *testing.T) {
	f := newFixture(t)
	prFixture(t, f)
	for base, want := range map[string]string{
		"main":                    "with main checked out in " + f.repo + ", run git -C " + ShellQuote(f.repo) + " merge ak/x",
		"refs/remotes/fork/topic": "run git -C " + ShellQuote(f.repo) + " push fork ak/x:topic",
		"pull/7/head":             "push ak/x to the branch of PR #7",
	} {
		if got := LandLocal(&store.Lane{Repo: f.repo, BaseBranch: base, Branch: "ak/x"}); got != want {
			t.Errorf("%s: %q, want %q", base, got, want)
		}
	}
}

// A merged-tree check fetches the lane's base the way worktree prep does, so
// a lane on a PR's head or a fork's branch gets that base's tip, not a fetch
// of a refs/heads/ branch origin doesn't have.
func TestFetchBaseExternal(t *testing.T) {
	f := newFixture(t)
	_, tip := prFixture(t, f)
	for _, base := range []string{"pull/7/head", "refs/remotes/fork/topic"} {
		got, err := FetchBase(t.Context(), &store.Lane{ID: "l1", Repo: f.repo, BaseBranch: base})
		if err != nil || got != tip {
			t.Fatalf("%s: FetchBase = %s, %v; want the base's tip %s", base, got, err, tip)
		}
		if ref := must(t, f.repo, "rev-parse", ResolveBase(base).Ref); ref != tip {
			t.Fatalf("%s: kernel ref at %s", base, ref)
		}
	}
}
