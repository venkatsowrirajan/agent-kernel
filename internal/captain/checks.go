package captain

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// RepoChange changes a repo's check settings; the zero value changes nothing.
type RepoChange struct {
	Checks                []string // the commands to run, in order
	Auto                  bool     // drop saved commands and the off switch: detect again
	Off                   bool     // run no checks
	TimeoutMinutes        int      // the time limit, when positive
	Review                string   // on or off, or "" to leave it
	ReviewHarness         *string  // nil keeps the default, empty clears it
	ReviewModel           *string
	ReviewReasoningEffort *string
	ReviewModels          []store.ReviewModel
	ReviewRounds          int
	ReviewRoundsSet       bool
	Follow                string // on or off: follow PR lanes' PRs once delivered, or "" to leave it
	FollowRounds          int    // the automatic fix rounds a followed PR gets, when positive
	PRReview              string // on or off: review each new head of a followed PR, or "" to leave it
	PRReplies             string
	ReviewPost            string // ask or auto: whether a drafted review of someone else's PR waits for you, or "" to leave it
	ReplyAgeSeconds       *int64
	DiffLimit             *int     // nil keeps it, 0 restores the default
	DiffExclude           []string // nil keeps them, empty counts every path
	DocsPaths             []string // nil keeps them, empty turns the docs-only skip off
	TestChecks            []string // nil keeps them, empty clears them
	EgressAllow           []string // nil keeps them, empty clears them
	// MemoryBudget and MemoryUnreviewedBudget are the repo's memory budgets
	// in bytes: nil keeps one, 0 restores the kernel-wide default.
	MemoryBudget           *int
	MemoryUnreviewedBudget *int
	// MemoryCompact is on or off: let compact_memory merge and shorten the
	// repo's notes with no user step, or "" to leave it.
	MemoryCompact string
}

// RepoChecks shows a repo's check settings, after applying ch. The settings
// live in the repo registry, keyed by the repo's top-level path, and apply to
// each lane that verifies from then on unless the lane has its own. Changing
// them registers a repo that isn't yet.
func RepoChecks(s *store.Store, home string, now int64, repo string, ch RepoChange) (string, error) {
	if strings.TrimSpace(repo) == "" {
		return "", errors.New("repo is required: the path of a local git checkout")
	}
	root, err := devlane.RepoRoot(repo)
	if err != nil {
		return "", err
	}
	c := supervisor.Command{Checks: ch.Checks, NoChecks: ch.Off, Auto: ch.Auto,
		ReviewModels: ch.ReviewModels, ReviewRounds: ch.ReviewRounds, ReviewRoundsSet: ch.ReviewRoundsSet}
	set := len(ch.Checks) > 0 || ch.Off || ch.Auto
	if err := supervisor.VerifyOptions(&c, set); err != nil {
		return "", err
	}
	if ch.Review != "" && ch.Review != supervisor.ReviewOn && ch.Review != supervisor.ReviewOff {
		return "", fmt.Errorf("review is on or off, not %q", ch.Review)
	}
	if ch.TimeoutMinutes < 0 || ch.TimeoutMinutes > devlane.MaxTimeoutMinutes {
		return "", fmt.Errorf("timeout_minutes must be from 1 to %d", devlane.MaxTimeoutMinutes)
	}
	if ch.Follow != "" && ch.Follow != devlane.FollowOn && ch.Follow != devlane.FollowOff {
		return "", fmt.Errorf("follow is on or off, not %q", ch.Follow)
	}
	if ch.MemoryCompact != "" && ch.MemoryCompact != devlane.FollowOn && ch.MemoryCompact != devlane.FollowOff {
		return "", fmt.Errorf("memory_compact is on or off, not %q", ch.MemoryCompact)
	}
	if ch.PRReview != "" && ch.PRReview != devlane.FollowOn && ch.PRReview != devlane.FollowOff {
		return "", fmt.Errorf("pr_review is on or off, not %q", ch.PRReview)
	}
	if ch.FollowRounds < 0 || ch.FollowRounds > devlane.MaxFollowRounds {
		return "", fmt.Errorf("follow_rounds must be from 1 to %d", devlane.MaxFollowRounds)
	}
	if len(ch.ReviewModels) > 0 || ch.ReviewRounds > 0 {
		if err := supervisor.ReviewRotationReady(s); err != nil {
			return "", err
		}
	}
	if ch.PRReplies != "" && ch.PRReplies != "auto" && ch.PRReplies != "ask" && ch.PRReplies != "off" {
		return "", errors.New("pr_replies is auto, ask or off")
	}
	if ch.ReviewPost != "" && ch.ReviewPost != devlane.ReviewPostAsk && ch.ReviewPost != devlane.ReviewPostAuto {
		return "", errors.New("review_post is ask or auto")
	}
	if ch.ReplyAgeSeconds != nil && *ch.ReplyAgeSeconds < 0 {
		return "", errors.New("reply_age_seconds must be nonnegative (0 disables reminders)")
	}
	if ch.DiffLimit != nil && (*ch.DiffLimit < 0 || *ch.DiffLimit > devlane.MaxDiffLimit) {
		return "", fmt.Errorf("diff_limit must be from 1 to %d added lines (0 restores the default %d)",
			devlane.MaxDiffLimit, devlane.DefaultDiffLimit)
	}
	if err := devlane.ValidDiffExclude(ch.DiffExclude); err != nil {
		return "", err
	}
	if err := devlane.ValidDocsPaths(ch.DocsPaths); err != nil {
		return "", err
	}
	if err := devlane.ValidTestChecks(ch.TestChecks); err != nil {
		return "", err
	}
	if err := devlane.ValidEgressAllow(ch.EgressAllow); err != nil {
		return "", err
	}
	if ch.MemoryBudget != nil {
		if err := memory.CheckRepoBudget("memory_budget", *ch.MemoryBudget, memory.MaxRepoBudget); err != nil {
			return "", err
		}
	}
	if ch.MemoryUnreviewedBudget != nil {
		if err := memory.CheckRepoBudget("memory_unreviewed_budget", *ch.MemoryUnreviewedBudget,
			memory.MaxUnreviewedBudget); err != nil {
			return "", err
		}
	}
	changed := set || ch.TimeoutMinutes > 0 || ch.Review != "" || ch.Follow != "" || ch.FollowRounds > 0 || ch.PRReview != "" ||
		ch.ReviewHarness != nil || ch.ReviewModel != nil || ch.ReviewReasoningEffort != nil ||
		ch.ReviewModels != nil || ch.ReviewRounds > 0 || ch.ReviewRoundsSet ||
		ch.PRReplies != "" || ch.ReviewPost != "" || ch.ReplyAgeSeconds != nil || ch.DiffLimit != nil || ch.DiffExclude != nil ||
		ch.DocsPaths != nil || ch.TestChecks != nil || ch.EgressAllow != nil ||
		ch.MemoryBudget != nil || ch.MemoryUnreviewedBudget != nil || ch.MemoryCompact != ""
	var rc devlane.RepoConfig
	if changed {
		rc, err = devlane.UpdateRepoConfigChecked(s, now, root, func(rc *devlane.RepoConfig) error {
			switch {
			case c.Auto:
				rc.Checks, rc.NoChecks = nil, false
			case c.NoChecks:
				rc.Checks, rc.NoChecks = nil, true
			case len(c.Checks) > 0:
				rc.Checks, rc.NoChecks = c.Checks, false
			}
			if ch.TimeoutMinutes > 0 {
				rc.TimeoutMinutes = ch.TimeoutMinutes
			}
			if ch.Review != "" {
				rc.SetReview(ch.Review == supervisor.ReviewOn)
			}
			if ch.ReviewHarness != nil {
				rc.ReviewHarness = *ch.ReviewHarness
			}
			if ch.ReviewModel != nil {
				rc.ReviewModel = *ch.ReviewModel
			}
			if ch.ReviewReasoningEffort != nil {
				rc.ReviewReasoningEffort = *ch.ReviewReasoningEffort
			}
			if err := supervisor.ValidateReviewHarness(rc.ReviewHarness); err != nil {
				return err
			}
			if err := supervisor.ValidateHarnessModel(rc.ReviewHarness, rc.ReviewModel); err != nil {
				return err
			}
			if err := supervisor.ValidateHarnessEffort(rc.ReviewHarness, rc.ReviewReasoningEffort); err != nil {
				return err
			}
			if ch.ReviewModels != nil {
				rc.ReviewModels = ch.ReviewModels
			}
			if ch.ReviewRoundsSet || ch.ReviewRounds > 0 {
				rc.ReviewRounds = ch.ReviewRounds
			}
			if ch.Follow != "" {
				rc.NoFollow = ch.Follow == devlane.FollowOff
			}
			if ch.FollowRounds > 0 {
				rc.FollowRounds = ch.FollowRounds
			}
			if ch.PRReview != "" {
				rc.NoPRReview = ch.PRReview == devlane.FollowOff
			}
			if ch.PRReplies != "" {
				rc.PRReplies = ch.PRReplies
			}
			if ch.ReviewPost != "" {
				rc.ReviewPost = ch.ReviewPost
			}
			if ch.ReplyAgeSeconds != nil {
				rc.ReplyAgeSeconds = *ch.ReplyAgeSeconds
			}
			if ch.DiffLimit != nil {
				rc.DiffLines = *ch.DiffLimit
			}
			if ch.DiffExclude != nil {
				rc.DiffExclude = ch.DiffExclude
			}
			if ch.DocsPaths != nil {
				rc.DocsPaths = ch.DocsPaths
			}
			if ch.TestChecks != nil {
				rc.TestChecks = ch.TestChecks
			}
			if ch.EgressAllow != nil {
				rc.EgressAllow = ch.EgressAllow
			}
			if ch.MemoryBudget != nil {
				rc.MemoryBudget = *ch.MemoryBudget
			}
			if ch.MemoryUnreviewedBudget != nil {
				rc.MemoryUnreviewedBudget = *ch.MemoryUnreviewedBudget
			}
			if ch.MemoryCompact != "" {
				rc.NoMemoryCompact = ch.MemoryCompact == devlane.FollowOff
			}
			return nil
		})
	} else {
		rc, err = devlane.LoadRepoConfig(s.DB, root)
	}
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if r, err := store.RepoAt(s.DB, root); err == nil {
		fmt.Fprintf(&b, "repo %s (%s)\n", r.Name, root)
	} else {
		fmt.Fprintf(&b, "repo %s\n", root)
	}
	fmt.Fprintf(&b, "review harness: %s, model: %s, reasoning effort: %s\n", firstOf(rc.ReviewHarness, "worker harness"),
		firstOf(rc.ReviewModel, "harness default"), firstOf(rc.ReviewReasoningEffort, "harness default"))
	if len(rc.ReviewModels) > 0 || rc.ReviewRounds > 0 {
		fmt.Fprintf(&b, "review rotation: %+v; review rounds: %d (0 uses AK_REVIEW_ROUNDS, then the skills pack, else 4)\n", rc.ReviewModels, rc.ReviewRounds)
	}
	switch {
	case rc.NoChecks:
		b.WriteString("saved setting: no checks\n")
	case len(rc.Checks) > 0:
		fmt.Fprintf(&b, "saved setting: run %s\n", strings.Join(rc.Checks, "; "))
	default:
		b.WriteString("saved setting: none; each lane's checks are detected in its worktree\n")
	}
	p := devlane.Resolve(rc, devlane.LaneChecks{}, root)
	fmt.Fprintf(&b, "a new lane runs: %s\n", p.Describe())
	if len(rc.Checks) == 0 && !rc.NoChecks {
		b.WriteString("  (detected in the repo checkout now; a lane looks again in its own worktree when it verifies)\n")
	}
	fmt.Fprintf(&b, "time limit: %s for all of one verification's checks\n", p.Timeout)
	b.WriteString(docsSkipText(p))
	if rc.ReviewOn() {
		b.WriteString("review: on; a fresh worker reviews each lane's change after its checks pass\n")
	} else {
		b.WriteString("review: off, except for lanes that ask for one\n")
	}
	if rc.NoFollow {
		b.WriteString("follow: off; the kernel opens a PR lane's PR and stops there, except for lanes that ask\n")
	} else {
		fmt.Fprintf(&b, "follow: on; the kernel follows each PR it opens until it merges or closes, sending the worker "+
			"back for review comments, failing checks and conflicts, at most %d rounds a PR\n", rc.MaxFollowRounds())
	}
	if rc.PRReviewOn() {
		b.WriteString("pr_review: on; the kernel starts a factory-reviewer review lane on each new head of a PR it follows\n")
	} else {
		b.WriteString("pr_review: off; a followed PR is reviewed only when you submit a review\n")
	}
	fmt.Fprintf(&b, "diff limit: %d added lines against the base; a bigger delivery waits for your decision\n", rc.DiffLimit())
	switch {
	case rc.DiffExclude == nil:
		fmt.Fprintf(&b, "  not counted (the default lockfiles): %s\n", strings.Join(devlane.DefaultDiffExclude, ", "))
	case len(rc.DiffExclude) > 0:
		fmt.Fprintf(&b, "  not counted: %s\n", strings.Join(rc.DiffExcludes(), ", "))
	default:
		b.WriteString("  every path counts\n")
	}
	writeMemoryBudgets(&b, rc)
	if s.RepoFileErr != nil {
		fmt.Fprintf(&b, "warning: %v\n", s.RepoFileErr)
	}
	fmt.Fprintf(&b, "pr_replies: %s\nunanswered thread reminder age: %ds (0 is off)\n", rc.Replies(), rc.ReplyAgeSeconds)
	if rc.ReviewPosting() == devlane.ReviewPostAuto {
		b.WriteString("review_post: auto; a review the kernel drafts on someone else's PR posts without asking, " +
			"except one with an ask_user finding\n")
	} else {
		b.WriteString("review_post: ask; a review the kernel drafts on someone else's PR waits for your post_review\n")
	}
	if len(rc.EgressAllow) == 0 {
		b.WriteString("egress_allow: none (not wired into worker launches yet)\n")
	} else {
		fmt.Fprintf(&b, "egress_allow: %s (not wired into worker launches yet)\n", strings.Join(rc.EgressAllow, ", "))
	}
	if changed {
		b.WriteString("saved. Lanes of this repo that verify from now on use it, unless the lane has its own setting " +
			"(set_lane_checks).\n")
		if why := supervisor.OldVerifyLeader(home); why != "" {
			b.WriteString("but not yet: " + why + "\n")
		}
	}
	return b.String(), nil
}

// docsSkipText says which checks a lane changing only docs skips, under
// the repo's plan p.
func docsSkipText(p devlane.Plan) string {
	if len(p.DocsPaths) == 0 || len(p.TestChecks) == 0 {
		s := "docs-only skip: off; set docs_paths and test_checks to skip test checks on a change to docs only\n"
		if len(p.DocsPaths) > 0 || len(p.TestChecks) > 0 {
			s += fmt.Sprintf("  docs paths: %s; test checks: %s\n", listOr(p.DocsPaths), listOr(p.TestChecks))
		}
		return s
	}
	s := fmt.Sprintf("docs-only skip: a lane whose every changed path matches %s skips %s\n",
		strings.Join(p.DocsPaths, ", "), strings.Join(p.TestChecks, "; "))
	for _, c := range p.TestChecks {
		if !slices.Contains(p.Checks, c) {
			s += fmt.Sprintf("  warning: test check %q is not one of the checks a new lane runs, so it skips nothing\n", c)
		}
	}
	return s
}

func listOr(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, "; ")
}

// writeMemoryBudgets says the budgets of the repo's memory notes: its own
// settings, else the kernel-wide ones.
func writeMemoryBudgets(b *strings.Builder, rc devlane.RepoConfig) {
	env := memory.EnvBudgets()
	budget := func(own, def int) string {
		if own > 0 {
			return fmt.Sprintf("%d bytes", own)
		}
		return fmt.Sprintf("%d bytes (the default)", def)
	}
	fmt.Fprintf(b, "memory budget: %s of confirmed notes, %s of unreviewed ones; over budget, confirmed notes are kept "+
		"and you get an item proposing merges\n", budget(rc.MemoryBudget, env.Repo),
		budget(rc.MemoryUnreviewedBudget, env.Unreviewed))
	if rc.NoMemoryCompact {
		b.WriteString("memory_compact: off; merges of the repo's notes wait for the user\n")
	} else {
		b.WriteString("memory_compact: on; compact_memory merges and shortens the repo's notes, keeping every fact, with no user step\n")
	}
}
