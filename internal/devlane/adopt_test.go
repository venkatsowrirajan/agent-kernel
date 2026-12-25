package devlane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// AdoptWorktree fetches the PR's base into origin's tracking refs, so a base
// name git would take but the kernel refuses, such as one starting with a
// dash, stops it before any fetch or worktree.
func TestAdoptWorktreeRefusesInvalidBase(t *testing.T) {
	f := newFixture(t)
	head := commit(t, f.seed, "pr.txt", "pr\n")
	must(t, f.seed, "push", "-q", "origin", "HEAD:refs/heads/pr", "HEAD:refs/heads/-base")
	wt := filepath.Join(f.tmp, "wt-bad")
	if _, err := AdoptWorktree(context.Background(), f.repo, wt, "pr", "-base", head); err == nil {
		t.Fatal("adopted a PR onto base -base")
	}
	if _, err := os.Stat(wt); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("made a worktree: %v", err)
	}
	created, err := AdoptWorktree(context.Background(), f.repo, filepath.Join(f.tmp, "wt-ok"), "pr", "main", head)
	if err != nil || !created {
		t.Fatalf("valid base: created %v, %v", created, err)
	}
}
