package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/housekeep"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A merged-tree check re-checks a followed PR that's ready to merge after
// its base branch moves: the PR's head merged onto the new tip, then the
// repo's vet step and its tests on the packages the PR touches. It takes a
// lane check slot, and its result is stored for the captain to cite
// (docs/internals.md, "Merged-tree check after a base move").

// AuditMergedCheck is the audit action for a merged-tree check's result.
const AuditMergedCheck = "merged_check"

// mergeCand is a followed PR the kernel would merge-check: its head has a
// clean review verdict and green CI.
type mergeCand struct {
	lane store.Lane
	pr   int
	head string
	// reviewed is the base the verdict's review saw.
	reviewed string
	last     *store.MergedCheck // the lane's latest check, or nil
}

// mergeJob is one lane's merged-tree check, from the base fetch to its
// stored result.
type mergeJob struct {
	head   string
	cancel context.CancelFunc
	done   chan struct{}
}

func (j *mergeJob) ended() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// mergeCandidates lists the PRs the kernel follows whose settled head, as
// the poller last read it, is open with green CI and a clean typed review
// verdict. Like prReviewItems it reads only stored state.
func mergeCandidates(q store.Q) ([]mergeCand, error) {
	var lanes []store.Lane
	for _, s := range []lane.State{lane.Following, lane.Parked} {
		ls, err := store.ListLanes(q, string(s))
		if err != nil {
			return nil, err
		}
		lanes = append(lanes, ls...)
	}
	prs, err := store.OpenForgePRs(q)
	if err != nil {
		return nil, err
	}
	var out []mergeCand
	for _, l := range lanes {
		f := prs[l.ID]
		if !watchingFollow(&l) || l.ReviewOf != "" || l.JudgeOf != "" || f == nil || f.PRURL != l.PRURL ||
			f.LastError != "" {
			continue
		}
		st := DecodePRStatus(f.Status)
		if st == nil || st.State != "OPEN" || st.Head == "" || f.StableHead != st.Head ||
			!PRChecks(st, &l, st.Head).CIGreen {
			continue
		}
		_, _, n, err := devlane.ParsePRURL(l.PRURL)
		if err != nil {
			continue
		}
		v, err := HeadVerdict(q, l.Repo, n, st.Head)
		if err != nil {
			return nil, err
		}
		if v == nil || !v.Verdict.Clean() {
			continue
		}
		c := mergeCand{lane: l, pr: n, head: st.Head, reviewed: v.Verdict.BaseSHA}
		if c.last, err = store.LaneMergedCheck(q, l.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// due reports whether c needs a check on base, the base branch's tip now:
// the base moved past the one the review saw, and no check of this head on
// it has ended. A check still marked running, which a supervisor that
// stopped left, runs again.
func (c *mergeCand) due(base string) bool {
	if base == c.reviewed {
		return false
	}
	r := c.last
	return r == nil || r.Head != c.head || r.Base != base || r.Status == store.MergedRunning
}

// pollMergeChecks stops the checks of PRs that stopped being candidates, or
// moved to a new head, and starts one for each candidate due a look at its
// base: every FollowEvery, or at once for a check a stopped supervisor left
// running. One check per lane runs at a time, so main merges that land while
// it runs fold into the next check, on the base's tip by then.
func (sv *Supervisor) pollMergeChecks() error {
	if sv.runCtx().Err() != nil {
		return nil
	}
	cands, err := mergeCandidates(sv.S.DB)
	if err != nil {
		return err
	}
	heads := map[string]string{}
	for _, c := range cands {
		heads[c.lane.ID] = c.head
	}
	for id := range sv.mergeNext {
		if _, ok := heads[id]; !ok {
			delete(sv.mergeNext, id)
		}
	}
	for id, j := range sv.mergeJobs {
		if j.ended() {
			delete(sv.mergeJobs, id)
		} else if heads[id] != j.head {
			j.cancel()
		}
	}
	now := sv.now()
	for _, c := range cands {
		id := c.lane.ID
		if sv.mergeJobs[id] != nil {
			continue
		}
		resume := c.last != nil && c.last.Status == store.MergedRunning && c.last.Head == c.head
		if !resume && sv.mergeNext[id] > now {
			continue
		}
		sv.mergeNext[id] = now + sv.cfg.FollowEvery
		ctx, cancel := context.WithCancel(sv.runCtx())
		j := &mergeJob{head: c.head, cancel: cancel, done: make(chan struct{})}
		sv.mergeJobs[id] = j
		go func() {
			defer close(j.done)
			defer cancel()
			sv.mergeCheck(ctx, c)
		}()
	}
	return nil
}

// stopMergeChecks stops the merged-tree checks and waits for them to end.
// A check cut off leaves its row running, so the next supervisor runs it
// again.
func (sv *Supervisor) stopMergeChecks() {
	for _, j := range sv.mergeJobs {
		j.cancel()
		<-j.done
	}
}

// mergeCheck fetches c's base branch and, when c is due a check on its tip,
// runs it and stores the result. A fetch that fails is logged and tried
// again on the next look.
func (sv *Supervisor) mergeCheck(ctx context.Context, c mergeCand) {
	l := &c.lane
	base, err := devlane.FetchBase(ctx, l)
	if err != nil {
		if ctx.Err() == nil {
			sv.logf("lane %s: reading the tip of %s for a merged-tree check: %v", l.ID, l.BaseBranch, err)
		}
		return
	}
	if !c.due(base) {
		return
	}
	rec := &store.MergedCheck{LaneID: l.ID, Head: c.head, Branch: l.BaseBranch, Base: base,
		Status: store.MergedRunning, Log: filepath.Join(sv.cfg.Home, "runs", l.ID, "merged",
			sha7(c.head)+"-"+sha7(base)+".log"), StartedAt: sv.now()}
	if err := store.SaveMergedCheck(sv.S.DB, rec); err != nil {
		sv.logf("lane %s: recording a merged-tree check: %v", l.ID, err)
		return
	}
	sv.logf("lane %s: merged-tree check of %s on %s at %s", l.ID, sha7(c.head), l.BaseBranch, sha7(base))
	slot := sv.checkSlots.join()
	defer sv.checkSlots.leave(slot)
	select {
	case <-slot.ready:
	case <-ctx.Done():
		return
	}
	rec.Status, rec.Detail = sv.runMergedCheck(ctx, c, base, rec.Log)
	if ctx.Err() != nil {
		return // stopped: a new head, or the supervisor is closing
	}
	rec.EndedAt = sv.now()
	if err := store.SaveMergedCheck(sv.S.DB, rec); err != nil {
		sv.logf("lane %s: merged-tree check result lost, so it runs again: %v", l.ID, err)
		return
	}
	line := MergedCheckText(rec)
	sv.logf("lane %s: %s", l.ID, line)
	if err := sv.audit(sv.S.DB, l, 0, 0, AuditMergedCheck, line); err != nil {
		sv.logf("lane %s: auditing the merged-tree check: %v", l.ID, err)
	}
}

// runMergedCheck builds c's head merged onto base in the lane's scratch
// dir, runs the checks there, and removes it. It returns the check's status
// and the kernel's one-line detail.
func (sv *Supervisor) runMergedCheck(ctx context.Context, c mergeCand, base, logPath string) (string, string) {
	l := &c.lane
	fail := func(err error) (string, string) { return store.MergedError, clipLine(err.Error(), 400) }
	if err := devlane.HaveCommit(ctx, l, c.head, c.pr); err != nil {
		return fail(fmt.Errorf("fetching the PR head: %w", err))
	}
	dir := filepath.Join(housekeep.ScratchDir(sv.cfg.Home, l.ID), "merged")
	defer devlane.RemoveMergedTree(l.Repo, dir)
	conflicts, err := devlane.MergedTree(ctx, l.Repo, dir, base, c.head)
	if err != nil {
		return fail(fmt.Errorf("merging the head onto %s: %w", sha7(base), err))
	}
	if len(conflicts) > 0 {
		writeLog(logPath, fmt.Sprintf("%s does not merge onto %s at %s. Conflicting files:\n%s\n", c.head,
			l.BaseBranch, base, strings.Join(conflicts, "\n")))
		return store.MergedConflict, fmt.Sprintf("%d files conflict", len(conflicts))
	}
	rc, err := devlane.LoadRepoConfig(sv.S.DB, l.Repo)
	if err != nil {
		return fail(err)
	}
	p := devlane.Resolve(rc, devlane.LaneChecks{Checks: l.Checks, NoChecks: l.NoChecks}, dir)
	pkgs, goMod, err := devlane.TouchedGoPackages(ctx, l.Repo, dir, base, c.head)
	if err != nil {
		return fail(err)
	}
	cmds := devlane.MergedCmds(p.Checks, pkgs, goMod)
	switch {
	case len(p.Missing) > 0:
		return store.MergedFailed, p.Missing[0].Result(logPath).Summary()
	case len(cmds) == 0:
		return fail(errors.New("the repo has no checks to run: " + p.Describe()))
	}
	note := fmt.Sprintf("[merged-tree check: %s merged onto %s at %s]\n\n", c.head, l.BaseBranch, base)
	res, err := devlane.RunMergedChecks(ctx, dir, cmds, note, logPath, p.Timeout, sv.cfg.Go)
	switch {
	case err != nil:
		return fail(err)
	case res.Passed:
		return store.MergedPassed, res.Summary()
	}
	return store.MergedFailed, res.Summary()
}

// writeLog writes s as a merged-tree check's whole log.
func writeLog(path, s string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		os.WriteFile(path, []byte(s), 0o600)
	}
}

// MergedCheckText is a merged-tree check in one line, in the kernel's words:
// its status, the head and base SHAs, and its log.
func MergedCheckText(r *store.MergedCheck) string {
	s := fmt.Sprintf("merged-tree check %s: head %s merged onto %s at %s", r.Status, sha7(r.Head), r.Branch, sha7(r.Base))
	switch r.Status {
	case store.MergedPassed, store.MergedFailed:
		return s + "; " + r.Detail
	case store.MergedConflict, store.MergedError:
		return s + "; " + r.Detail + "; log " + r.Log
	}
	return s + "; log " + r.Log
}

// MergedCheckLine is the kernel's line on l's latest merged-tree check, or
// "" when it has none. A check of a head the PR has moved past says so.
func MergedCheckLine(q store.Q, l *store.Lane) (string, error) {
	r, err := store.LaneMergedCheck(q, l.ID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	s := MergedCheckText(r)
	f, err := store.GetForgePR(q, l.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if f != nil && f.PRURL == l.PRURL {
		if st := DecodePRStatus(f.Status); st != nil && st.Head != "" && st.Head != r.Head {
			s += fmt.Sprintf(" (for an older head: the PR is at %s now)", sha7(st.Head))
		}
	}
	return s, nil
}
