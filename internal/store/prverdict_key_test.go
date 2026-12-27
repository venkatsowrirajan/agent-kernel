package store

import (
	"errors"
	"testing"
)

// A verdict stored from one checkout of a repo is found from any other
// checkout of it, including a row stored under the reviewing lane's path
// before verdicts were keyed by origin. Another repo's verdict on the same PR
// number and head never matches.
func TestHeadPRVerdictAcrossCheckouts(t *testing.T) {
	s := open(t)
	const origin, head = "git@github.com:o/r.git", "h1"
	main := &Lane{ID: "dev", State: "following", Repo: "/git/r", OriginURL: "https://github.com/o/r"}
	wt := &Lane{ID: "rev", State: "done", Repo: "/git/r/.claude/worktrees/x", OriginURL: origin}
	old := &Lane{ID: "old", State: "done", Repo: "/git/r/.claude/worktrees/y", OriginURL: origin}
	other := &Lane{ID: "oth", State: "done", Repo: "/git/fork", OriginURL: "git@github.com:p/r.git"}
	bare := &Lane{ID: "bare", State: "following", Repo: "/git/r"}
	for _, l := range []*Lane{main, wt, old, other} {
		if err := InsertLane(s.DB, l); err != nil {
			t.Fatal(err)
		}
	}
	if got := PRRepoKey(wt); got != "github.com/o/r" || PRRepoKey(main) != got || PRRepoKey(bare) != "/git/r" {
		t.Fatalf("keys %q %q %q", got, PRRepoKey(main), PRRepoKey(bare))
	}
	find := func(l *Lane) string {
		t.Helper()
		v, err := HeadPRVerdict(s.DB, l, 7, head)
		if errors.Is(err, ErrNotFound) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return v.Lane
	}
	// Another repo's verdict on PR 7 at the same head is not this repo's.
	if err := SavePRVerdict(s.DB, other.ID, PRRepoKey(other), 7, head, PRVerdict{Verdict: "approve"}, 1); err != nil {
		t.Fatal(err)
	}
	if got := find(main); got != "" {
		t.Fatalf("found %q's verdict from another repo", got)
	}
	// A row from before the fix, stored under the reviewing lane's path.
	if err := SavePRVerdict(s.DB, old.ID, old.Repo, 7, head, PRVerdict{Verdict: "approve"}, 2); err != nil {
		t.Fatal(err)
	}
	if got := find(main); got != "old" {
		t.Fatalf("legacy row: found %q", got)
	}
	if err := SavePRVerdict(s.DB, wt.ID, PRRepoKey(wt), 7, head, PRVerdict{Verdict: "request_changes"}, 3); err != nil {
		t.Fatal(err)
	}
	if got := find(main); got != "rev" {
		t.Fatalf("found %q", got)
	}
	// A lane with no origin matches on its checkout path alone.
	if got := find(bare); got != "" {
		t.Fatalf("bare lane at another checkout found %q", got)
	}
	if got := find(&Lane{Repo: wt.Repo}); got != "rev" {
		t.Fatalf("bare lane at the reviewing checkout found %q", got)
	}
	if got := find(other); got != "oth" {
		t.Fatalf("other repo found %q", got)
	}
}
