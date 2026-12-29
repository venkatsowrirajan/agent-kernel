package devlane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// PRMerger reads what the forge says about merging a PR and merges it. The
// gated merge (issue 205) is meant to be its only caller, after every gate
// holds on the exact head.
type PRMerger interface {
	MergeState(ctx context.Context, dir, prURL string) (*MergeState, error)
	CanBypass(ctx context.Context, dir, prURL, base string) (bool, string, error)
	Merge(ctx context.Context, dir, prURL, head, method string) (string, error)
}

var _ PRMerger = GH{}

// MergeUnknown is a merge state or mergeable value the forge hasn't worked
// out yet. It never counts as a pass.
const MergeUnknown = "UNKNOWN"

// MergeState is GitHub's own view of merging a PR, from one GraphQL read.
type MergeState struct {
	State string `json:"state"` // OPEN, MERGED or CLOSED
	Head  string `json:"head"`
	Base  string `json:"base"`
	// Status is mergeStateStatus: CLEAN, BEHIND, BLOCKED, DIRTY, DRAFT,
	// HAS_HOOKS, UNSTABLE or UNKNOWN. A null reads as UNKNOWN.
	Status string `json:"status"`
	// Mergeable is MERGEABLE, CONFLICTING or UNKNOWN. A null reads as UNKNOWN.
	Mergeable string `json:"mergeable"`
	Draft     bool   `json:"draft,omitempty"`
	// ReviewDecision is APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED, or
	// empty when the base asks for no review.
	ReviewDecision string `json:"review_decision,omitempty"`
	MergeQueue     bool   `json:"merge_queue,omitempty"`
	// UnresolvedThreads counts the PR's unresolved review threads.
	UnresolvedThreads int `json:"unresolved_threads,omitempty"`
}

const mergeStateQuery = `query($owner:String!,$repo:String!,$number:Int!){
repository(owner:$owner,name:$repo){pullRequest(number:$number){
state headRefOid baseRefName isDraft mergeable mergeStateStatus reviewDecision isMergeQueueEnabled
reviewThreads(first:100){pageInfo{hasNextPage} nodes{isResolved}}}}}`

// MergeState reads the PR's merge state, draft flag, review decision, merge
// queue and unresolved review threads in one GraphQL call. It fails when the
// PR has more review threads than one page holds, since the count would be
// short.
func (g GH) MergeState(ctx context.Context, dir, prURL string) (*MergeState, error) {
	host, repo, n, err := ParsePRURL(prURL)
	if err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(repo, "/")
	out, err := g.run(ctx, dir, "api", "--hostname", host, "graphql",
		"-f", "query="+mergeStateQuery, "-f", "owner="+owner, "-f", "repo="+name, "-F", "number="+strconv.Itoa(n),
		"--jq", ".data.repository.pullRequest")
	if err != nil {
		return nil, limited(err)
	}
	var pr *struct {
		State               string
		HeadRefOid          string
		BaseRefName         string
		IsDraft             bool
		Mergeable           *string
		MergeStateStatus    *string
		ReviewDecision      *string
		IsMergeQueueEnabled bool
		ReviewThreads       struct {
			PageInfo struct{ HasNextPage bool }
			Nodes    []struct{ IsResolved bool }
		}
	}
	if err := json.Unmarshal([]byte(out), &pr); err != nil {
		return nil, fmt.Errorf("parse merge state of %s: %w", prURL, err)
	}
	if pr == nil {
		return nil, fmt.Errorf("%w: merge state read of %s returned no PR", ErrPRNotFound, prURL)
	}
	switch pr.State {
	case "OPEN", "MERGED", "CLOSED":
	default:
		return nil, fmt.Errorf("merge state of %s: unknown PR state %q", prURL, pr.State)
	}
	if pr.ReviewThreads.PageInfo.HasNextPage {
		return nil, fmt.Errorf("merge state of %s: over 100 review threads, so the unresolved count is incomplete", prURL)
	}
	known := func(s *string) string {
		if s == nil || *s == "" {
			return MergeUnknown
		}
		return *s
	}
	m := &MergeState{State: pr.State, Head: pr.HeadRefOid, Base: pr.BaseRefName, Status: known(pr.MergeStateStatus),
		Mergeable: known(pr.Mergeable), Draft: pr.IsDraft, MergeQueue: pr.IsMergeQueueEnabled}
	if pr.ReviewDecision != nil {
		m.ReviewDecision = *pr.ReviewDecision
	}
	for _, t := range pr.ReviewThreads.Nodes {
		if !t.IsResolved {
			m.UnresolvedThreads++
		}
	}
	return m, nil
}

// CanBypass reports whether the token gh uses for the PR's repo could merge
// into base past its rules, and why. GitHub holds an admin's token to branch
// rules only when told to, so this passes only when every active ruleset on
// base reads current_user_can_bypass "never", and classic branch protection,
// if base has it, enforces admins and allows no one to skip pull request
// rules. Any failed read counts as a bypass: it returns true with the error.
func (g GH) CanBypass(ctx context.Context, dir, prURL, base string) (bool, string, error) {
	host, repo, _, err := ParsePRURL(prURL)
	if err != nil {
		return true, "", err
	}
	r := "repos/" + repo
	b := escapePath(base)
	one := func(path, jq string, v any) error {
		vals, err := g.apiValues(ctx, dir, host, path, jq, false)
		if err != nil {
			return err
		}
		if len(vals) != 1 {
			return fmt.Errorf("gh api %s: want one value, got %d", path, len(vals))
		}
		return json.Unmarshal(vals[0], v)
	}
	fail := func(err error) (bool, string, error) {
		return true, "the bypass read failed: " + err.Error(), err
	}

	var ids []int64
	if err := g.apiEach(ctx, dir, host, r+"/rules/branches/"+b+"?per_page=100", `.[] | .ruleset_id`,
		func(v json.RawMessage) error {
			var id int64
			if err := json.Unmarshal(v, &id); err != nil {
				return err
			}
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
			return nil
		}); err != nil {
		return fail(err)
	}
	for _, id := range ids {
		// gh prints a bare string unquoted, so the value comes in an object.
		var rs struct {
			Can *string `json:"can"`
		}
		if err := one(fmt.Sprintf("%s/rulesets/%d?includes_parents=true", r, id), `{can: .current_user_can_bypass}`, &rs); err != nil {
			return fail(err)
		}
		if rs.Can == nil || *rs.Can != "never" {
			v := "nothing"
			if rs.Can != nil {
				v = strconv.Quote(*rs.Can)
			}
			return true, fmt.Sprintf("ruleset %d on %s reads current_user_can_bypass %s, not \"never\"", id, base, v), nil
		}
	}

	// A branch that only rulesets guard reads protected true with
	// protection.enabled false, and its classic protection read is a 404.
	var br struct{ Classic bool }
	if err := one(r+"/branches/"+b, `{classic: (.protected and .protection.enabled != false)}`, &br); err != nil {
		return fail(err)
	}
	if br.Classic {
		var p struct {
			EnforceAdmins bool `json:"enforce_admins"`
			Allowed       int  `json:"allowed"`
		}
		if err := one(r+"/branches/"+b+"/protection", `{enforce_admins: (.enforce_admins.enabled == true), `+
			`allowed: ([.required_pull_request_reviews.bypass_pull_request_allowances // {} | .[]? | .[]?] | length)}`, &p); err != nil {
			return fail(err)
		}
		if !p.EnforceAdmins {
			return true, "branch protection on " + base + " doesn't enforce its rules for admins", nil
		}
		if p.Allowed > 0 {
			return true, "branch protection on " + base + " lets some people or apps skip its pull request rules", nil
		}
	}
	return false, fmt.Sprintf("%d ruleset(s) on %s read current_user_can_bypass \"never\", and branch protection binds admins or is off", len(ids), base), nil
}

// Merge errors. Any other error leaves the outcome unknown: the merge may or
// may not have happened, so the caller reads the PR again before it retries.
var (
	// ErrMergeHeadMoved is GitHub's 409: the PR's head is no longer the sha
	// the merge named.
	ErrMergeHeadMoved = errors.New("the PR head moved off the sha the merge named")
	// ErrMergeRefused is GitHub's 405 or 422: the PR can't be merged as it
	// stands, for its rules, its state or the merge method.
	ErrMergeRefused = errors.New("GitHub refused the merge")
)

// Merge merges the PR at prURL with method (merge, squash or rebase), only
// while its head is still head: GitHub refuses the merge with a 409 when the
// head moved. It returns the merge commit's sha.
func (g GH) Merge(ctx context.Context, dir, prURL, head, method string) (string, error) {
	host, repo, n, err := ParsePRURL(prURL)
	if err != nil {
		return "", err
	}
	if head == "" {
		return "", fmt.Errorf("merge %s: no head sha to match", prURL)
	}
	out, err := g.run(ctx, dir, "api", "--hostname", host, "-X", "PUT", "-f", "sha="+head, "-f", "merge_method="+method,
		fmt.Sprintf("repos/%s/pulls/%d/merge", repo, n))
	if err != nil {
		if ctx.Err() == nil {
			switch msg := err.Error(); {
			case strings.Contains(msg, "(HTTP 409)"):
				return "", fmt.Errorf("%w: %v", ErrMergeHeadMoved, err)
			case strings.Contains(msg, "(HTTP 405)"), strings.Contains(msg, "(HTTP 422)"):
				return "", fmt.Errorf("%w: %v", ErrMergeRefused, err)
			}
		}
		return "", limited(err)
	}
	var res struct {
		Merged bool   `json:"merged"`
		SHA    string `json:"sha"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return "", fmt.Errorf("parse merge of %s: %w", prURL, err)
	}
	if !res.Merged {
		return "", fmt.Errorf("merge of %s: GitHub did not confirm it: %s", prURL, out)
	}
	return res.SHA, nil
}
