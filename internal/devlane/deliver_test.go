package devlane

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A review-only lane is made only by adopt, never by a delivery a submit or
// a repo names, and Deliver refuses it before it runs any git.
func TestDeliverReviewRefused(t *testing.T) {
	if _, err := ParseDelivery(DeliverReview); err == nil || !strings.Contains(err.Error(), "adopt") {
		t.Fatalf("ParseDelivery(%q): %v", DeliverReview, err)
	}
	// No repo and no worktree: any git call would fail with another error.
	missing := filepath.Join(t.TempDir(), "missing")
	l := &store.Lane{ID: "l1", Repo: missing, Worktree: missing, Delivery: DeliverReview, PRURL: "https://github.com/o/r/pull/7"}
	for name, deliver := range map[string]func() error{
		"Deliver": func() error {
			_, err := Deliver(context.Background(), nil, 0, l, nil, "")
			return err
		},
		"DeliverHead": func() error {
			_, err := DeliverHead(context.Background(), nil, 0, l, nil, "", "abc")
			return err
		},
	} {
		if err := deliver(); err == nil || !strings.Contains(err.Error(), "review-only") {
			t.Errorf("%s of a review-only lane: %v", name, err)
		}
	}
	if !ReviewOnly(l) || ReviewOnly(&store.Lane{Delivery: DeliverPR}) {
		t.Fatal("ReviewOnly")
	}
}

// A review lane's start, a fork PR's head, comes from GitHub's
// refs/pull/N/head into the kernel's ref for it. A head the repo has needs
// no fetch, and one the PR moved past is gone.
func TestHavePRHead(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	write(t, filepath.Join(f.seed, "fork.txt"), "fork\n")
	must(t, f.seed, "add", ".")
	must(t, f.seed, "commit", "-qm", "from a fork")
	head := strings.TrimSpace(must(t, f.seed, "rev-parse", "HEAD"))
	must(t, f.seed, "push", "-q", "origin", "HEAD:refs/pull/7/head")
	l := &store.Lane{Repo: f.repo, OriginURL: f.origin}
	if err := HavePRHead(ctx, l, 7, head); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(must(t, f.repo, "rev-parse", "refs/ak/base/pull/7/head")); got != head {
		t.Fatalf("refs/ak/base/pull/7/head is %q, want %s", got, head)
	}
	// Had already: no fetch, so a broken origin doesn't matter.
	if err := HavePRHead(ctx, &store.Lane{Repo: f.repo, OriginURL: filepath.Join(f.tmp, "gone.git")}, 7, head); err != nil {
		t.Fatalf("a head the repo has: %v", err)
	}
	moved := strings.Repeat("1", 40)
	if err := HavePRHead(ctx, l, 7, moved); err == nil || !strings.Contains(err.Error(), "PR #7's head is no longer 1111111") {
		t.Fatalf("a head the PR moved past: %v", err)
	}
}
