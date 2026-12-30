package devlane

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type ExistingPR struct {
	PR
	Title  string `json:"title"`
	Body   string `json:"body"`
	Branch string `json:"headRefName"`
	Base   string `json:"baseRefName"`
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
}

type PRAdopter interface {
	ReadPR(context.Context, string, int) (*ExistingPR, error)
}

func (g GH) ReadPR(ctx context.Context, dir string, n int) (*ExistingPR, error) {
	out, err := g.run(ctx, dir, "pr", "view", strconv.Itoa(n), "--json",
		"number,url,state,headRefOid,isCrossRepository,title,body,headRefName,baseRefName,author")
	if err != nil {
		return nil, err
	}
	var pr ExistingPR
	if err := json.Unmarshal([]byte(out), &pr); err != nil {
		return nil, fmt.Errorf("read PR: %w", err)
	}
	return &pr, nil
}

// BranchWorktree includes user-owned checkouts and stale Git registrations.
// The boolean reports whether Git considers the registration prunable.
func BranchWorktree(ctx context.Context, repo, branch string) (string, bool, error) {
	out, err := gitCtx(ctx, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", false, err
	}
	for _, record := range strings.Split(out, "\x00\x00") {
		var path, ref string
		var prunable bool
		for _, field := range strings.Split(record, "\x00") {
			switch {
			case strings.HasPrefix(field, "worktree "):
				path = strings.TrimPrefix(field, "worktree ")
			case strings.HasPrefix(field, "branch "):
				ref = strings.TrimPrefix(field, "branch ")
			case field == "prunable" || strings.HasPrefix(field, "prunable "):
				prunable = true
			}
		}
		if ref == "refs/heads/"+branch {
			if path == "" {
				return "", false, fmt.Errorf("Git worktree registration for branch %s has no path", branch)
			}
			return path, prunable, nil
		}
	}
	return "", false, nil
}

// AdoptWorktree never resets an existing local branch. It fetches base too,
// for measuring the PR against it. created reports whether it made the
// local branch, so a caller undoing the adoption knows to delete it.
func AdoptWorktree(ctx context.Context, repo, path, branch, base, head string) (created bool, err error) {
	if !ValidBranch(branch) || !ValidBranch(base) || head == "" {
		return false, fmt.Errorf("PR has no valid head branch or commit")
	}
	if err := fetching(ctx, repo, func() error {
		_, err := gitCtx(ctx, repo, "fetch", "--no-tags", "origin", "refs/heads/"+branch,
			"+refs/heads/"+base+":refs/remotes/origin/"+base)
		return err
	}); err != nil {
		return false, err
	}
	exists, err := hasBranch(ctx, repo, branch)
	if err != nil {
		return false, err
	}
	if exists {
		got, err := gitCtx(ctx, repo, "rev-parse", "refs/heads/"+branch)
		if err != nil {
			return false, err
		}
		if got != head {
			return false, fmt.Errorf("local branch %s is at %s, not PR head %s. Reconcile it before adopting", branch, got, head)
		}
	}
	return !exists, EnsureWorktree(ctx, repo, path, branch, "", head)
}
