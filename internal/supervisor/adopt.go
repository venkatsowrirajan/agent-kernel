package supervisor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

const CmdAdopt = "adopt"

func Adopt(s *store.Store, now int64, c Command) (string, int64, error) {
	if c.PR <= 0 || c.Repo == "" {
		return "", 0, errors.New("adopt needs a repo and a positive PR number")
	}
	c.Delivery, c.Follow = devlane.DeliverPR, devlane.FollowOn
	if err := ApplyRegistry(s.DB, &c); err != nil {
		return "", 0, err
	}
	if err := ResolveWorkspace(s.DB, &c); err != nil {
		return "", 0, err
	}
	if err := oldLeader(s, c); err != nil {
		return "", 0, err
	}
	id := newLaneID()
	ev, _, err := store.InsertEvent(s.DB, now, store.NewEvent{Source: "captain", Type: "captain." + CmdAdopt,
		LaneID: id, DedupKey: "adopt:" + id, Payload: c})
	return id, ev, err
}

func (sv *Supervisor) adopt(ev *store.Event, c Command) (outcome, error) {
	return sv.commandIO(ev, func(ctx context.Context) (outcome, error) {
		return sv.prepareAdoption(ctx, ev, c)
	})
}

func (sv *Supervisor) prepareAdoption(ctx context.Context, ev *store.Event, c Command) (outcome, error) {
	f, ok := sv.cfg.Forge.(devlane.PRAdopter)
	if !ok {
		return outcome{}, reject("this forge cannot adopt a PR")
	}
	if _, ok := sv.cfg.Forge.(devlane.PRFollower); !ok {
		return outcome{}, reject("this forge cannot follow a PR")
	}
	if !laneIDRe.MatchString(ev.LaneID) || c.PR <= 0 {
		return outcome{}, reject("adopt needs a valid lane id and PR number")
	}
	if err := ApplyRegistry(sv.S.DB, &c); err != nil {
		return outcome{}, reject("%v", err)
	}
	if err := sv.cfg.CheckAccount(sv.S.DB, c); err != nil {
		return outcome{}, err
	}
	if err := ResolveWorkspace(sv.S.DB, &c); err != nil {
		return outcome{}, reject("%v", err)
	}
	if err := laneWorkspace(sv.S.DB, c.WorkspaceID); err != nil {
		return outcome{}, reject("%v", err)
	}
	root, err := devlane.RepoRoot(c.Repo)
	if err != nil {
		return outcome{}, reject("%v", err)
	}
	if _, err := sv.defaults.resolveCommand(sv.S.DB, &c); err != nil {
		return outcome{}, reject("%v", err)
	}
	if a, ok := sv.adapterNamed(c.Harness); !ok {
		return outcome{}, reject("harness %s is not configured on this supervisor", c.Harness)
	} else if why := a.Caps().Refuses(adapter.LaunchSpec{Model: c.Model, ReasoningEffort: c.ReasoningEffort}); why != "" {
		return outcome{}, reject("%s", why)
	}
	pr, err := f.ReadPR(ctx, root, c.PR)
	if err != nil {
		return outcome{}, err
	}
	if pr == nil || pr.State != "OPEN" {
		return outcome{}, reject("adopt only enrolls an open PR")
	}
	if c.ReviewOnly {
		return sv.adoptForReview(ctx, ev, c, root, pr)
	}
	if pr.CrossRepo {
		return outcome{}, reject("cannot adopt a fork PR yet. Adopt supports a head branch in the same repository only")
	}
	if !devlane.ValidBranch(pr.Branch) || !devlane.ValidBranch(pr.Base) || pr.HeadRefOid == "" {
		return outcome{}, reject("PR has no valid head or base branch")
	}
	owner, err := activePROwner(sv.S.DB, pr.URL)
	if err != nil {
		return outcome{}, err
	}
	if owner != nil {
		return outcome{}, reject("%s already belongs to lane %s. Use follow_lane or steer_lane on it", pr.URL, owner.ID)
	}
	lanes, err := store.ListLanes(sv.S.DB, "")
	if err != nil {
		return outcome{}, err
	}
	for _, owner := range lanes {
		if owner.Repo != root || owner.Branch != pr.Branch || owner.Worktree == "" {
			continue
		}
		if _, err := os.Stat(owner.Worktree); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return outcome{}, err
		}
		return outcome{}, reject("branch %s is retained in lane %s's worktree at %s. Please clean up or discard that lane before adopting",
			pr.Branch, owner.ID, owner.Worktree)
	}
	occupied, prunable, err := devlane.BranchWorktree(ctx, root, pr.Branch)
	if err != nil {
		return outcome{}, err
	}
	worktree := filepath.Join(sv.cfg.Home, "worktrees", ev.LaneID)
	if occupied != "" {
		resolved, err := filepath.EvalSymlinks(occupied)
		if errors.Is(err, os.ErrNotExist) {
			prunable = true
		} else if err != nil {
			return outcome{}, err
		} else {
			own, err := filepath.EvalSymlinks(worktree)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return outcome{}, err
			}
			if err == nil && own == resolved {
				occupied = ""
			}
		}
	}
	if occupied != "" {
		if prunable {
			return outcome{}, reject("branch %s is still registered to stale worktree %q. Run git worktree prune in %q before adopting",
				pr.Branch, occupied, root)
		}
		return outcome{}, reject("branch %s is already checked out at %q. Switch that checkout to another branch or remove the worktree before adopting",
			pr.Branch, occupied)
	}
	fetch, push, err := devlane.Remotes(root)
	if err != nil {
		return outcome{}, err
	}
	l := &store.Lane{ID: ev.LaneID, Pack: lane.KindDev, Title: pr.Title, Task: pr.Body, Repo: root,
		BaseBranch: pr.Base, Branch: pr.Branch, PRURL: pr.URL, Delivery: devlane.DeliverPR,
		Follow: devlane.FollowOn, State: string(lane.Following), WorktreeState: "present",
		Worktree: worktree, StartAt: pr.HeadRefOid,
		OriginURL: fetch, PushURL: push, CreatedAt: sv.now(), Harness: c.Harness,
		Model: c.Model, ReasoningEffort: c.ReasoningEffort, ModelSource: c.ModelSource, EffortSource: c.EffortSource,
		FollowSeen: (devlane.FollowSeen{Adopted: true}).Encode(), WorkspaceID: c.WorkspaceID}
	created, err := devlane.AdoptWorktree(ctx, root, l.Worktree, l.Branch, l.BaseBranch, pr.HeadRefOid)
	if err != nil {
		return outcome{}, err
	}
	// A PR already over the limit when adopted has its size allowed, so its
	// first follow-up round doesn't park on the diff size question. It asks
	// again only past 1.5 times that. One within the limit gets no allowance
	// and is gated like any lane. A failed measurement fails the event, and
	// the adoption is retried.
	size, err := sv.sizeGate(ctx, l, pr.HeadRefOid)
	if err != nil {
		// No lane row holds the new worktree, so remove it, or it would keep
		// the PR's branch checked out and refuse every later adoption. A local
		// branch this adoption made goes too, or a new push to the PR would
		// leave it behind the PR's head. One that was there before stays.
		// Forced, since a fresh checkout can look modified (a CRLF blob under
		// a text attribute), and the worktree is this adoption's own.
		branch := ""
		if created {
			branch = l.Branch
		}
		if rmErr := devlane.RemoveWorktree(root, l.Worktree, branch, true); rmErr != nil {
			return outcome{}, fmt.Errorf("%w; removing the new worktree also failed: %v", err, rmErr)
		}
		return outcome{}, err
	}
	sizeResult := "within limit"
	if size.Lines > size.Limit {
		l.SizeGate.Allowed, sizeResult = size.Lines, "allowed as adopted"
	}
	where, err := workspaceNote(sv.S.DB, l.WorkspaceID)
	if err != nil {
		return outcome{}, err
	}
	return outcome{fmt.Sprintf("lane %s%s follows %s on its own branch %s. Its description is the accepted intent",
		l.ID, where, l.PRURL, l.Branch), func(tx *sql.Tx) error {
		if err := store.InsertLane(tx, l); err != nil {
			return err
		}
		// Adoption is the lane's first move, as submit is for others, so
		// every lane has a last move the dashboard's guards can name.
		if err := store.Audit(tx, store.AuditRow{At: sv.now(), Actor: string(lane.Captain), LaneID: l.ID, EventID: ev.ID,
			Action: CmdAdopt, Before: string(lane.None), After: l.State, Detail: l.PRURL}); err != nil {
			return err
		}
		e, err := store.EnsureEffect(tx, sv.now(), l.ID, "adopt", "adopt:"+l.ID)
		if err != nil {
			return err
		}
		if err := store.FinishEffect(tx, sv.now(), e.ID, "done", pr.HeadRefOid, pr.URL); err != nil {
			return err
		}
		// Inserted following, so no move queues its first review.
		if err := sv.queuePRReview(tx, l); err != nil {
			return err
		}
		if err := sv.audit(tx, l, 0, ev.ID, "pr_adopted", l.PRURL); err != nil {
			return err
		}
		return sv.audit(tx, l, 0, ev.ID, "diff_size", sizeAudit(pr.HeadRefOid, size, sizeResult))
	}}, nil
}

// adoptForReview enrolls pr, a fork's too, in review-only mode: a following
// lane with delivery review and no worktree or branch, whose every new head
// gets one review. The kernel never pushes to it. The branch stays empty, so
// no cleanup can delete a local branch the PR's head happens to share a
// name with, such as a fork's main.
func (sv *Supervisor) adoptForReview(ctx context.Context, ev *store.Event, c Command, root string,
	pr *devlane.ExistingPR) (outcome, error) {
	if !devlane.ValidBranch(pr.Base) || pr.HeadRefOid == "" {
		return outcome{}, reject("PR has no head commit or valid base branch")
	}
	owner, err := activePROwner(sv.S.DB, pr.URL)
	if err != nil {
		return outcome{}, err
	}
	if owner != nil {
		return outcome{}, reject("%s already belongs to lane %s. Use follow_lane or steer_lane on it", pr.URL, owner.ID)
	}
	host, _, _, err := devlane.ParsePRURL(pr.URL)
	if err != nil {
		return outcome{}, reject("PR URL %q: %v", pr.URL, err)
	}
	login, err := sv.cfg.Forge.(devlane.PRFollower).Login(ctx, root, host)
	if err != nil {
		return outcome{}, fmt.Errorf("reading who the kernel posts as: %w", err)
	}
	fetch, push, err := devlane.Remotes(root)
	if err != nil {
		return outcome{}, err
	}
	own := login != "" && strings.EqualFold(login, pr.Author.Login)
	l := &store.Lane{ID: ev.LaneID, Pack: lane.KindDev, Title: pr.Title, Task: pr.Body, Repo: root,
		BaseBranch: pr.Base, PRURL: pr.URL, Delivery: devlane.DeliverReview, Follow: devlane.FollowOn,
		State: string(lane.Following), WorktreeState: "none", StartAt: pr.HeadRefOid,
		OriginURL: fetch, PushURL: push, CreatedAt: sv.now(), Harness: c.Harness,
		Model: c.Model, ReasoningEffort: c.ReasoningEffort, ModelSource: c.ModelSource, EffortSource: c.EffortSource,
		FollowSeen: (devlane.FollowSeen{Own: own}).Encode(), WorkspaceID: c.WorkspaceID}
	where, err := workspaceNote(sv.S.DB, l.WorkspaceID)
	if err != nil {
		return outcome{}, err
	}
	whose := "someone else's PR"
	if own {
		whose = "your own PR"
	}
	return outcome{fmt.Sprintf("lane %s%s follows %s (%s) to review each new head. It never pushes",
		l.ID, where, l.PRURL, whose), func(tx *sql.Tx) error {
		if err := store.InsertLane(tx, l); err != nil {
			return err
		}
		if err := store.Audit(tx, store.AuditRow{At: sv.now(), Actor: string(lane.Captain), LaneID: l.ID, EventID: ev.ID,
			Action: CmdAdopt, Before: string(lane.None), After: l.State, Detail: l.PRURL}); err != nil {
			return err
		}
		e, err := store.EnsureEffect(tx, sv.now(), l.ID, "adopt", "adopt:"+l.ID)
		if err != nil {
			return err
		}
		if err := store.FinishEffect(tx, sv.now(), e.ID, "done", pr.HeadRefOid, pr.URL); err != nil {
			return err
		}
		if err := sv.queuePRReview(tx, l); err != nil {
			return err
		}
		return sv.audit(tx, l, 0, ev.ID, "pr_adopted", fmt.Sprintf("%s, review-only at %s", l.PRURL, short(pr.HeadRefOid)))
	}}, nil
}
