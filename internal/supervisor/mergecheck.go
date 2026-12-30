package supervisor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A merged-tree check re-checks a followed PR that's ready to merge after
// its base branch moves: the PR's head merged onto the new tip, then the
// repo's vet step and its tests on the packages the PR touches. It waits
// for the resource gate and takes a lane check slot, and its result is
// stored for the captain to cite (docs/internals.md, "Merged-tree check
// after a base move").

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

// mergeJob is one lane's merged-tree work: first a look at its base
// branch's tip, then, if that says a check is due and the gate lets it
// start, the check itself.
type mergeJob struct {
	cand   mergeCand
	run    bool // the check, not the look
	cancel context.CancelFunc
	done   chan struct{}
	// A look sets base, and due when cand needs a check on it, before done
	// closes.
	base string
	due  bool
	// stop is why the tick stopped the job, "" for a supervisor closing.
	// Only the tick touches it.
	stop string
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
		// A review-only lane's PR is often someone else's fork, and the
		// kernel won't merge it, so no merged-tree check runs its code.
		if !watchingFollow(&l) || devlane.ReviewOnly(&l) || l.ReviewOf != "" || l.JudgeOf != "" || f == nil || f.PRURL != l.PRURL ||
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
		v, err := HeadVerdict(q, &l, n, st.Head)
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

// mergeStopWhy says why a merged-tree job for lane id at head should stop,
// or "" if it can go on: the lane stopped following its PR, or the
// poller's last good read shows the PR merged, closed or at another head.
// A failed read or CI that's running again doesn't stop it.
func mergeStopWhy(q store.Q, id, head string) (string, error) {
	l, err := store.GetLane(q, id)
	if errors.Is(err, store.ErrNotFound) {
		return "the lane is gone", nil
	}
	if err != nil {
		return "", err
	}
	if !watchingFollow(l) {
		return "the lane no longer follows its PR", nil
	}
	f, err := store.GetForgePR(q, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && f.PRURL != l.PRURL {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	switch st := DecodePRStatus(f.Status); {
	case st == nil:
	case st.State != "OPEN":
		return "the PR is " + strings.ToLower(st.State), nil
	case st.Head != "" && st.Head != head:
		return "the PR moved to head " + sha7(st.Head), nil
	}
	return "", nil
}

// pollMergeChecks runs the merged-tree work from the tick. It stops a job
// whose PR moved on (mergeStopWhy) and stores a check it stopped as ended.
// It starts a look at the base for each candidate every FollowEvery, at
// once on its first poll, so a check a stopped supervisor left running is
// looked at again. A look that finds a check due waits for the resource
// gate like lane checks, and a check counts as busy for the gate while it
// runs. One job per lane runs at a time, so main merges that land while it
// runs fold into the next check, on the base's tip by then.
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
	var want []*mergeJob
	for _, id := range slices.Sorted(maps.Keys(sv.mergeJobs)) {
		j := sv.mergeJobs[id]
		why, err := mergeStopWhy(sv.S.DB, id, j.cand.head)
		if err != nil {
			return err
		}
		if !j.ended() {
			if why != "" && j.stop == "" {
				j.stop = why
				j.cancel()
			}
			continue
		}
		switch {
		case j.run && j.stop != "":
			delete(sv.mergeJobs, id)
			if err := sv.mergeStopped(j); err != nil {
				return err
			}
		case !j.run && j.due && why == "" && heads[id] == j.cand.head:
			// It stays, holding the lane, until it starts. One whose PR
			// stopped being a candidate while the gate held it goes, and
			// the lane gets a fresh look when it comes back.
			want = append(want, j)
		default:
			delete(sv.mergeJobs, id)
		}
	}
	if err := sv.startMergeRuns(want); err != nil {
		return err
	}
	now := sv.now()
	for _, c := range cands {
		id := c.lane.ID
		if sv.mergeJobs[id] != nil || sv.mergeNext[id] > now {
			continue
		}
		sv.mergeNext[id] = now + sv.cfg.FollowEvery
		j := &mergeJob{cand: c, done: make(chan struct{})}
		sv.startMergeJob(j, func(ctx context.Context) { j.base, j.due = sv.mergeLook(ctx, &c) })
	}
	for id := range sv.mergeNext {
		if _, ok := heads[id]; !ok {
			delete(sv.mergeNext, id) // looked at again at once when it comes back
		}
	}
	return nil
}

// startMergeRuns starts the checks the looks found due, in lane id order,
// each through the resource gate. One the gate holds waits for a later
// tick.
func (sv *Supervisor) startMergeRuns(want []*mergeJob) error {
	busy := -1
	for _, j := range want {
		if busy < 0 && sv.cfg.Gate.On() {
			runs, err := store.UnendedRuns(sv.S.DB)
			if err != nil {
				return err
			}
			busy = len(runs) + len(sv.preps) + sv.runningChecks()
		}
		if sv.gated(busy) != "" {
			return nil
		}
		run := &mergeJob{cand: j.cand, run: true, base: j.base, done: make(chan struct{})}
		sv.startMergeJob(run, func(ctx context.Context) { sv.mergeRun(ctx, &run.cand, run.base) })
		busy++
		sv.started()
	}
	return nil
}

// startMergeJob runs f as lane j.cand's merged-tree job.
func (sv *Supervisor) startMergeJob(j *mergeJob, f func(context.Context)) {
	ctx, cancel := context.WithCancel(sv.runCtx())
	j.cancel = cancel
	sv.mergeJobs[j.cand.lane.ID] = j
	go func() {
		defer close(j.done)
		defer cancel()
		f(ctx)
	}()
}

// runningMerged counts the merged-tree checks running, for the gate.
func (sv *Supervisor) runningMerged() int {
	n := 0
	for _, j := range sv.mergeJobs {
		if j.run && !j.ended() {
			n++
		}
	}
	return n
}

// mergeStopped stores the check j ran, which the tick stopped, as ended
// with an error that says why, unless it already ended.
func (sv *Supervisor) mergeStopped(j *mergeJob) error {
	r, err := store.LaneMergedCheck(sv.S.DB, j.cand.lane.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil || r.Status != store.MergedRunning || r.Head != j.cand.head || r.Base != j.base {
		return err
	}
	r.Status, r.Detail, r.EndedAt = store.MergedError, "stopped: "+j.stop, sv.now()
	return sv.saveMerged(&j.cand.lane, r)
}

// stopMergeChecks stops the merged-tree jobs and waits for them to end. A
// check cut off leaves its row running, so the next supervisor runs it
// again.
func (sv *Supervisor) stopMergeChecks() {
	for _, j := range sv.mergeJobs {
		j.cancel()
		<-j.done
	}
}

// mergeLook fetches c's base branch and reports its tip, and whether c is
// due a check on it. A fetch that fails is logged and tried again on the
// next look.
func (sv *Supervisor) mergeLook(ctx context.Context, c *mergeCand) (string, bool) {
	base, err := devlane.FetchBase(ctx, &c.lane)
	if err != nil {
		if ctx.Err() == nil {
			sv.logf("lane %s: reading the tip of %s for a merged-tree check: %v", c.lane.ID, c.lane.BaseBranch, err)
		}
		return "", false
	}
	return base, c.due(base)
}

// mergeRun runs c's check on base and stores the result. Stopped, it
// stores nothing: the tick says why, or the next supervisor runs it again.
func (sv *Supervisor) mergeRun(ctx context.Context, c *mergeCand, base string) {
	l := &c.lane
	merged := filepath.Join(sv.cfg.Home, "runs", l.ID, "merged")
	rec := &store.MergedCheck{LaneID: l.ID, Head: c.head, Branch: l.BaseBranch, Base: base,
		Status: store.MergedRunning, Log: filepath.Join(merged, sha7(c.head)+"-"+sha7(base)+".log"), StartedAt: sv.now()}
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
	rec.Status, rec.Detail = sv.runMergedCheck(ctx, c, base, filepath.Join(merged, "tree"), rec.Log)
	if ctx.Err() != nil {
		return
	}
	rec.EndedAt = sv.now()
	if err := sv.saveMerged(l, rec); err != nil {
		sv.logf("lane %s: merged-tree check result lost, so it runs again: %v", l.ID, err)
	}
}

// saveMerged stores r, an ended check, and audits it.
func (sv *Supervisor) saveMerged(l *store.Lane, r *store.MergedCheck) error {
	if err := store.SaveMergedCheck(sv.S.DB, r); err != nil {
		return err
	}
	line := MergedCheckText(r)
	sv.logf("lane %s: %s", l.ID, line)
	return sv.audit(sv.S.DB, l, 0, 0, AuditMergedCheck, line)
}

// runMergedCheck builds c's head merged onto base at dir, runs the checks
// there, and removes it. It returns the check's status and the kernel's
// one-line detail.
func (sv *Supervisor) runMergedCheck(ctx context.Context, c *mergeCand, base, dir, logPath string) (string, string) {
	l := &c.lane
	fail := func(err error) (string, string) { return store.MergedError, clipLine(err.Error(), 400) }
	if err := devlane.HaveCommit(ctx, l, c.head, c.pr); err != nil {
		return fail(fmt.Errorf("fetching the PR head: %w", err))
	}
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
	touched, err := devlane.TouchedGoPackages(ctx, l.Repo, dir, base, c.head)
	if err != nil {
		return fail(err)
	}
	cmds, scope := devlane.MergedCmds(p.Checks, touched)
	switch {
	case len(p.Missing) > 0:
		return store.MergedFailed, p.Missing[0].Result(logPath).Summary()
	case len(cmds) == 0:
		return fail(errors.New("the repo has no checks to run: " + p.Describe()))
	}
	note := fmt.Sprintf("[merged-tree check: %s merged onto %s at %s; running %s]\n\n", c.head, l.BaseBranch, base,
		scope)
	res, err := devlane.RunMergedChecks(ctx, dir, cmds, note, logPath, p.Timeout, sv.cfg.Go)
	switch {
	case err != nil:
		return fail(err)
	case res.Passed:
		return store.MergedPassed, scope + ": " + res.Summary()
	}
	return store.MergedFailed, scope + ": " + res.Summary()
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
