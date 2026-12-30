package devlane

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Delivery modes, chosen per lane at submit. The kernel never merges in any
// of them.
const (
	DeliverPR    = "pr"    // push the branch and open a PR
	DeliverPush  = "push"  // push the branch, open no PR
	DeliverLocal = "local" // push nothing; the branch waits in the repo
	DeliverNone  = "none"  // a report lane: nothing is delivered
	// DeliverReview is a lane that follows someone else's PR, a fork's too,
	// only to review each head. It has no worktree and runs no worker, so it
	// delivers nothing. Only adopt makes one.
	DeliverReview = "review"
)

// ReviewOnly reports whether l follows a PR only to review it.
func ReviewOnly(l *store.Lane) bool { return l.Delivery == DeliverReview }

// errReviewOnly refuses to deliver a review-only lane.
func errReviewOnly(l *store.Lane) error {
	return fmt.Errorf("lane %s is review-only: it follows %s to review it and never pushes", l.ID, l.PRURL)
}

// ParseDelivery checks a delivery mode. Empty means DeliverPR.
func ParseDelivery(s string) (string, error) {
	switch s {
	case "":
		return DeliverPR, nil
	case DeliverPR, DeliverPush, DeliverLocal:
		return s, nil
	case DeliverReview:
		return "", fmt.Errorf("delivery %s is only for a PR adopted to review; use pr, push or local, or adopt the PR with -review", s)
	case removedDelivery:
		return "", fmt.Errorf("delivery %s was removed from ak; use pr, push or local", s)
	}
	return "", fmt.Errorf("unknown delivery %q; use pr, push or local", s)
}

// removedDelivery handed the branch to an external gate. A repo or lane
// saved with it is refused, never delivered another way.
const removedDelivery = "no-mistakes"

func modeOf(l *store.Lane) string {
	if l.Delivery == "" {
		return DeliverPR
	}
	return l.Delivery
}

// Delivery is the outcome of Deliver. A non-empty Reject means the work
// itself is not ready, and the worker must fix it. Infrastructure failures
// come back as errors instead, so the event store retries them with backoff.
type Delivery struct {
	PRURL  string
	Head   string
	Where  string // where the delivered work is: the PR, the pushed branch, or the local branch
	Reject Reject
}

// A Reject is what a worker must fix before its lane can deliver. Feedback,
// for the worker, may list files the worker made; Reason, which the captain
// reads as the kernel's own words, only counts them.
type Reject struct{ Feedback, Reason string }

func plainReject(s string) Reject { return Reject{s, s} }

// Deliver verifies the lane's worktree and delivers it by the lane's mode:
// for pr and push it pushes the branch, and for pr it finds or creates the
// PR. Each external step is an effect row: intent first, then an external
// lookup, then create only if absent, so a crash or retry never duplicates a
// push or a PR. A local lane has no external step. PR metadata comes from the
// completion stored on the lane, separately from the worker's status summary.
func Deliver(ctx context.Context, s *store.Store, now int64, l *store.Lane, forge Forge, summary string) (Delivery, error) {
	if ReviewOnly(l) {
		return Delivery{}, errReviewOnly(l)
	}
	head, reject, err := Precheck(ctx, l)
	if err != nil || reject.Feedback != "" {
		return Delivery{Reject: reject}, err
	}
	return DeliverHead(ctx, s, now, l, forge, summary, head)
}

// DeliverHead is Deliver for the head a Precheck just returned, so it does
// not fetch again. It refuses if HEAD has moved since: that commit was not
// the one checked.
func DeliverHead(ctx context.Context, s *store.Store, now int64, l *store.Lane, forge Forge, summary, head string) (Delivery, error) {
	if ReviewOnly(l) {
		return Delivery{}, errReviewOnly(l)
	}
	w := LaneWorktree(l)
	wt := w.Dir
	if got, err := Head(w); err != nil {
		return Delivery{}, err
	} else if got != head {
		return Delivery{}, fmt.Errorf("HEAD moved from %s to %s during delivery", head, got)
	}
	if reject, err := OnBranch(ctx, w, l.Branch); err != nil || reject.Feedback != "" {
		return Delivery{Reject: reject}, err
	}
	if reject := DescriptionReject(l); reject.Feedback != "" {
		return Delivery{Reject: reject}, nil
	}
	mode := modeOf(l)
	switch mode {
	case DeliverLocal:
		return Delivery{Head: head, Where: Ready(l)}, nil
	case DeliverPR, DeliverPush:
	default:
		// A lane saved by an older ak may name a delivery this one doesn't
		// have. Pushing it to origin instead would publish what the user
		// meant to send elsewhere. The error takes the event dead, which
		// the captain sees, and the lane waits.
		return Delivery{}, fmt.Errorf("lane %s has delivery %s, which this ak doesn't have (it delivers by pr, push or "+
			"local); branch %s waits in %s: push it yourself, or discard the lane", l.ID, mode, l.Branch, wt)
	}
	fetchURL, pushURL := remotes(l)
	if err := pushOnce(ctx, s, now, l, "push", pushURL, head); err != nil {
		return Delivery{}, err
	}
	if mode == DeliverPush {
		return Delivery{Head: head, Where: Ready(l)}, nil
	}

	// The PR is looked for even once its effect is done: it may have merged
	// or closed since, and a closed one is opened again.
	var pr *PR
	_, err := app.RunEffect(ctx, s.DB, now, l.ID, app.Effect{Kind: "pr", Key: "pr:" + l.ID, Refind: true,
		Find: func(ctx context.Context) (app.Result, bool, error) {
			found, err := forge.FindPR(ctx, wt, l.Branch)
			if err != nil {
				return app.Result{}, false, err
			}
			// A merged PR at another commit is an earlier delivery (a retried
			// lane's, or an old lane's that had this branch name), not this one.
			if found != nil && found.State == "MERGED" && found.HeadRefOid != head {
				found = nil
			}
			// A lane that already has a PR (a follow-up round, or a retry of
			// a lane that followed one) delivers to it, never to a new one:
			// that PR merged or closed since the kernel last read it.
			if l.PRURL != "" && (found == nil || found.URL != l.PRURL) {
				same := false
				if found != nil {
					same, err = ReconcilePR(ctx, s, now, l, forge, found.URL)
				}
				if !same {
					why := fmt.Sprintf("%s is no longer open at %s; a lane with a PR never opens a new one", l.PRURL, l.Branch)
					if err != nil {
						return app.Result{}, false, fmt.Errorf("%s: %w", why, err)
					}
					return app.Result{}, false, fmt.Errorf("%s", why)
				}
			}
			if found == nil {
				return app.Result{}, false, nil
			}
			pr = found
			return app.Result{ExternalID: pr.URL, Detail: pr.State}, true, nil
		},
		Do: func(ctx context.Context) (app.Result, error) {
			// A PR opens at origin's branch head, so that must be HEAD. A done
			// push effect skips the push, and the branch may have moved since
			// (a reviewer's commit on a since-merged PR, say).
			got, err := remoteSHA(ctx, w, fetchURL, l.Branch)
			if err != nil {
				return app.Result{}, err
			}
			if got != head {
				return app.Result{}, fmt.Errorf("origin has %s at %q, not HEAD %s; not opening a PR for it", l.Branch, got, head)
			}
			if pr, err = forge.CreatePR(ctx, wt, l.BaseBranch, l.Branch, *l.PRTitle, KeepReviews("", *l.PRBody)); err != nil {
				// A gh pr create that a killed supervisor left running may have
				// opened the PR since FindPR looked, and this one failed on it.
				// A cancelled or timed-out delivery stops here instead.
				if ctx.Err() != nil {
					return app.Result{}, err
				}
				found, ferr := forge.FindPR(ctx, wt, l.Branch)
				if ferr != nil || found == nil || found.State != "OPEN" {
					return app.Result{}, err
				}
				pr = found
			}
			return app.Result{ExternalID: pr.URL, Detail: pr.State}, nil
		}})
	if err != nil {
		return Delivery{}, err
	}
	if pr.HeadRefOid != "" && pr.HeadRefOid != head {
		return Delivery{}, fmt.Errorf("PR %s head is %s, worktree HEAD is %s", pr.URL, pr.HeadRefOid, head)
	}
	if l.PRURL != "" && l.PRTitle != nil && l.PRBody != nil {
		if pr.State != "OPEN" {
			return Delivery{}, fmt.Errorf("PR %s is %s; not editing it", pr.URL, pr.State)
		}
		title, body := *l.PRTitle, *l.PRBody
		digest := sha256.Sum256([]byte(title + "\x00" + body))
		write := body
		_, err := app.RunEffect(ctx, s.DB, now, l.ID, app.Effect{Kind: "pr_edit",
			Key: fmt.Sprintf("pr_edit:%s:%s:%x", l.ID, head, digest),
			Find: func(ctx context.Context) (app.Result, bool, error) {
				found, err := forge.FindPR(ctx, wt, l.Branch)
				if err != nil {
					return app.Result{}, false, err
				}
				if found == nil || found.URL != l.PRURL || found.State != "OPEN" || (found.HeadRefOid != "" && found.HeadRefOid != head) {
					return app.Result{}, false, fmt.Errorf("PR changed before its description could be edited")
				}
				write = KeepReviews(found.Body, body)
				return app.Result{ExternalID: found.URL}, found.Title == title && found.Body == write, nil
			},
			Do: func(ctx context.Context) (app.Result, error) {
				err := forge.EditPR(ctx, wt, l.PRURL, title, write)
				return app.Result{ExternalID: l.PRURL}, err
			}})
		if err != nil {
			return Delivery{}, err
		}
	}
	return Delivery{PRURL: pr.URL, Head: head, Where: pr.URL}, nil
}

// pushOnce pushes head to the lane's branch on remote, recorded as an effect
// so a retry pushes only what is not there yet.
func pushOnce(ctx context.Context, s *store.Store, now int64, l *store.Lane, kind, remote, head string) error {
	if ReviewOnly(l) {
		return errReviewOnly(l)
	}
	w := LaneWorktree(l)
	var got string
	_, err := app.RunEffect(ctx, s.DB, now, l.ID, app.Effect{Kind: kind, Key: pushKey(kind, l.ID, head),
		Find: func(ctx context.Context) (app.Result, bool, error) {
			var err error
			got, err = remoteSHA(ctx, w, remote, l.Branch)
			return app.Result{ExternalID: head}, err == nil && got == head, err
		},
		Do: func(ctx context.Context) (app.Result, error) {
			lease := ""
			if got != "" && !w.gitOK("merge-base", "--is-ancestor", got, head) {
				// Replace a rewritten head only on the lane's own branch,
				// with a lease on a recorded push or enrolled head.
				adopted, err := adoptedBranch(s, l)
				if err != nil {
					return app.Result{}, err
				}
				if l.Branch != "ak/"+l.ID && !adopted {
					return app.Result{}, fmt.Errorf("%s has %s at %s, which HEAD does not contain; the kernel replaces a "+
						"rewritten branch only on the lane's own ak/%s", remote, l.Branch, got, l.ID)
				}
				ours, err := kernelPushed(s, l.ID, kind, got)
				if err != nil {
					return app.Result{}, err
				}
				if !ours {
					return app.Result{}, fmt.Errorf("%s has %s at %s, which the kernel did not push; it will not overwrite it. "+
						"Delete or reset the remote branch, or have the worker rebase onto it",
						remote, l.Branch, got)
				}
				lease = got
			}
			if err := push(ctx, w, remote, l.Branch, head, lease); err != nil {
				return app.Result{}, err
			}
			got, err := remoteSHA(ctx, w, remote, l.Branch)
			if err != nil {
				return app.Result{}, err
			}
			if got != head {
				return app.Result{}, fmt.Errorf("%s has %s at %q after push, want %s", remote, l.Branch, got, head)
			}
			return app.Result{ExternalID: head}, nil
		}})
	return err
}

func pushKey(kind, laneID, sha string) string { return fmt.Sprintf("%s:%s:%s", kind, laneID, sha) }

// kernelPushed reports whether the lane ever set out to push sha. A pending
// effect counts, since its push may have landed unrecorded. Any push counts,
// not only the newest done one, because a worker can go back to an earlier
// commit whose retried push then lands last.
func kernelPushed(s *store.Store, laneID, kind, sha string) (bool, error) {
	effs, err := store.LaneEffects(s.DB, laneID)
	if err != nil {
		return false, err
	}
	key := pushKey(kind, laneID, sha)
	for _, e := range effs {
		if e.IdemKey == key || kind == "push" && e.Kind == "adopt" && e.Status == "done" && e.ExternalID == sha {
			return true, nil
		}
	}
	return false, nil
}

func adoptedBranch(s *store.Store, l *store.Lane) (bool, error) {
	effs, err := store.LaneEffects(s.DB, l.ID)
	if err != nil {
		return false, err
	}
	for _, e := range effs {
		if e.Kind == "adopt" && e.Status == "done" && e.Detail == l.PRURL && l.PRURL != "" {
			return true, nil
		}
	}
	return false, nil
}

// Precheck checks that a lane's worktree is ready to verify and deliver:
// nothing uncommitted, and commits beyond the base's tip. It returns the HEAD
// commit, or in reject what the worker must fix.
func Precheck(ctx context.Context, l *store.Lane) (head string, reject Reject, err error) {
	w := LaneWorktree(l)
	// Before the dirty check: a stopped rebase's staged resolution is not a
	// change to commit on its own.
	if reject, err := OnBranch(ctx, w, l.Branch); err != nil || reject.Feedback != "" {
		return "", reject, err
	}
	dirty, err := Dirty(w)
	if err != nil {
		return "", Reject{}, err
	}
	if dirty != "" {
		lead := "the worktree has uncommitted changes; commit or remove them"
		return "", Reject{lead + ":\n" + dirty, lead + " (" + dirtyCount(dirty) + ")"}, nil
	}
	// A local lane counts commits against the base's tip as last fetched, so
	// it needs no network.
	b := ResolveBase(l.BaseBranch)
	if modeOf(l) != DeliverLocal {
		fetchURL, _ := remotes(l)
		if err := fetching(ctx, w.Repo, func() error {
			_, err := w.gitCtx(ctx, b.fetchArgs(fetchURL)...)
			return err
		}); err != nil {
			return "", Reject{}, err
		}
	}
	ahead, err := Ahead(w, l.BaseBranch)
	if err != nil {
		return "", Reject{}, err
	}
	if ahead == 0 {
		return "", plainReject(fmt.Sprintf("branch %s has no commits beyond %s; commit your change, "+
			"or if the task needs none, report complete with no_change and say why", l.Branch, b.Name())), nil
	}
	head, err = Head(w)
	return head, Reject{}, err
}

// Changes describes what in worktree w would be lost if it were removed
// with its branch: a git operation stopped part way, uncommitted or
// untracked files, HEAD off branch, or commits beyond the base's tip as last
// fetched. It returns "" when there is nothing. It counts files rather than
// naming them, since the worker chose the names. It does not fetch, so it
// needs no network.
func Changes(w Worktree, branch, base string) (string, error) {
	from := ResolveBase(base).Name()
	// Before the dirty check: a conflicted rebase is more than its files.
	cur, p, err := HeadState(context.Background(), w)
	if err != nil {
		return "", err
	}
	if p.Kind != "" {
		return p.String() + " in progress", nil
	}
	dirty, err := Dirty(w)
	if err != nil {
		return "", err
	}
	if dirty != "" {
		return "uncommitted changes (" + dirtyCount(dirty) + ")", nil
	}
	// Removal deletes branch, whose commits HEAD may no longer hold.
	if cur != branch {
		return offBranch(cur, branch), nil
	}
	out, err := w.git("rev-list", "--count", from+"..HEAD")
	if err != nil {
		return "", err
	}
	if ahead, err := strconv.Atoi(out); err != nil {
		return "", err
	} else if ahead > 0 {
		return fmt.Sprintf("%d commit(s) beyond %s", ahead, from), nil
	}
	return "", nil
}

// ReportChanges describes what in a report lane's worktree w would be lost if
// it were removed with branch, or "" when there is nothing. A report lane
// delivers nothing, so HEAD may be detached or on any branch: a reviewer may
// check out the head it reviews. What counts is a git operation or bisect
// stopped part way, uncommitted or untracked files, and commits on HEAD or
// branch that no ref outliving the worktree holds. start, the commit the
// worktree began from, counts as held when the repo still has the object,
// since a fetched PR head may have no ref. kept names the branch HEAD is on
// when that is not branch, since removal leaves it.
func ReportChanges(w Worktree, branch, start string) (lost, kept string, err error) {
	ctx := context.Background()
	cur, p, err := HeadState(ctx, w)
	if err != nil {
		return "", "", err
	}
	if p.Kind != "" {
		return p.String() + " in progress", "", nil
	}
	gitDir, err := w.git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", "", err
	}
	if present(filepath.Join(gitDir, "BISECT_LOG")) || present(filepath.Join(gitDir, "BISECT_START")) {
		return "a git bisect in progress", "", nil
	}
	dirty, err := Dirty(w)
	if err != nil {
		return "", "", err
	}
	if dirty != "" {
		return "uncommitted changes (" + dirtyCount(dirty) + ")", "", nil
	}
	// Every commit ID is read with replace refs and grafts off, since a
	// worker can write either to make a lost commit look held.
	head, err := w.gitEnvCtx(ctx, pinned, "rev-parse", "--verify", "-q", "HEAD^{commit}")
	if err != nil {
		return "", "", err
	}
	// The holders are the refs of the checkout itself, so the lane
	// worktree's own refs (refs/worktree/, refs/bisect/), which go with it,
	// don't count. Neither does the lane's branch, which removal deletes, or
	// a symbolic ref, which can point at that branch.
	syms, err := gitEnvCtx(ctx, w.Repo, pinned, "for-each-ref", "--format=%(if)%(symref)%(then)%(refname)%(end)")
	if err != nil {
		return "", "", err
	}
	held := []string{"--not", "--exclude=refs/heads/" + branch}
	for _, r := range strings.Fields(syms) {
		held = append(held, "--exclude="+r)
	}
	held = append(held, "--glob=refs/*")
	if start != "" {
		if id, err := gitEnvCtx(ctx, w.Repo, pinned, "rev-parse", "--verify", "-q", start+"^{commit}"); err == nil {
			held = append(held, id)
		}
	}
	count := func(tips ...string) (int, error) {
		out, err := gitEnvCtx(ctx, w.Repo, pinned, append(append([]string{"rev-list", "--count"}, tips...), held...)...)
		if err != nil {
			return 0, err
		}
		return strconv.Atoi(out)
	}
	tips := []string{head}
	var where []string
	if n, err := count(head); err != nil {
		return "", "", err
	} else if n > 0 {
		where = append(where, headName(cur))
	}
	if cur != branch {
		// Only a branch show-ref doesn't find is absent, as RemoveWorktree
		// decides before it deletes one. Any other failure to read it stops
		// cleanup, since its commits would go unchecked.
		_, err := gitEnvCtx(ctx, w.Repo, pinned, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
		var exit *exec.ExitError
		if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
			return "", "", err
		}
		if err == nil {
			tip, err := gitEnvCtx(ctx, w.Repo, pinned, "rev-parse", "--verify", "-q", "refs/heads/"+branch+"^{commit}")
			if err != nil {
				return "", "", err
			}
			tips = append(tips, tip)
			if n, err := count(tip); err != nil {
				return "", "", err
			} else if n > 0 {
				where = append(where, "branch "+branch)
			}
		}
		if cur != "" {
			kept = headName(cur)
		}
	}
	if len(where) == 0 {
		return "", kept, nil
	}
	n, err := count(tips...)
	if err != nil {
		return "", "", err
	}
	return fmt.Sprintf("%d local commit(s) on %s that no ref outliving the worktree holds, "+
		"which removing it would lose", n, strings.Join(where, " and ")), "", nil
}

// headName names where HEAD is: on branch cur, or detached when cur is "".
// A branch name the kernel won't repeat reads as another branch.
func headName(cur string) string {
	switch {
	case cur == "":
		return "a detached HEAD"
	case !branchName(cur):
		return "another branch"
	}
	return "branch " + cur
}

// offBranch says HEAD is on cur ("" when detached), not branch.
func offBranch(cur, branch string) string {
	if cur == "" {
		return "a detached HEAD, not " + branch
	}
	return "branch " + cur + " checked out, not " + branch
}

// ConfirmNoChange checks a dev lane whose worker reported complete with
// no_change: the worktree must hold no change at all. A non-empty reject goes
// back to the worker, like a delivery reject.
func ConfirmNoChange(l *store.Lane) (Reject, error) {
	if reject, err := OnBranch(context.Background(), LaneWorktree(l), l.Branch); err != nil || reject.Feedback != "" {
		return reject, err
	}
	found, err := Changes(LaneWorktree(l), l.Branch, l.BaseBranch)
	if err != nil || found == "" {
		return Reject{}, err
	}
	lead := "you reported that no change is needed, but the worktree has " + found
	feedback := lead
	if dirty, err := Dirty(LaneWorktree(l)); err == nil && dirty != "" {
		feedback += ":\n" + dirty
	}
	return Reject{feedback + "\nRemove them and report no_change again, or commit your change and report complete without no_change.",
		lead}, nil
}

// Ready says where a delivered lane's work waits: its PR, its pushed branch,
// or its local branch. A lane an older ak delivered by a mode this one lacks
// has no PR, so it names the branch.
func Ready(l *store.Lane) string {
	switch mode := modeOf(l); mode {
	case DeliverPR, DeliverNone:
		return l.PRURL
	case DeliverPush:
		return "origin/" + l.Branch
	case DeliverLocal:
		return fmt.Sprintf("branch %s in %s", l.Branch, l.Repo)
	default:
		return fmt.Sprintf("branch %s (its %s delivery was removed from ak)", l.Branch, mode)
	}
}

// LandLocal says how to land a local lane's branch. The kernel never runs it,
// but the captain pastes it into a shell. A lane on a base that isn't on
// origin lands by a push to the branch behind that base.
func LandLocal(l *store.Lane) string {
	if b := ResolveBase(l.BaseBranch); b.Remote != "" {
		return fmt.Sprintf("run git -C %s push %s %s:%s", ShellQuote(l.Repo), ShellQuote(b.Remote), ShellQuote(l.Branch),
			ShellQuote(strings.TrimPrefix(b.Src, "refs/heads/")))
	} else if b.External() {
		return fmt.Sprintf("push %s to the branch of PR #%s", l.Branch, strings.Split(l.BaseBranch, "/")[1])
	}
	return fmt.Sprintf("with %s checked out in %s, run git -C %s merge %s", l.BaseBranch, l.Repo, ShellQuote(l.Repo), ShellQuote(l.Branch))
}

var shSafe = regexp.MustCompile(`^[A-Za-z0-9._/=:@+-]+$`)

// ShellQuote quotes s for a command the captain may paste into a shell.
func ShellQuote(s string) string {
	if shSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "\n..."
}

// quote treats a bare \r as a line end too, as Markdown does, so no line
// of s shows outside the quote.
func quote(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	return "> " + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n> ")
}
