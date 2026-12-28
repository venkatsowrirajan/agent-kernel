package supervisor

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Answers to the diff-size question.
const (
	SizeDeliver = "deliver anyway"
	SizeSplit   = "split"  // first delivery: cut the branch down to a first slice
	SizeRevise  = "revise" // PR follow-up round: trim what the round added
)

// sizeGrowth is how far, in halves, a head may grow past the lines the
// captain allowed before the gate asks again: 3 halves is 1.5 times.
const sizeGrowth = 3

// sizeOptions are the answers to l's diff-size question. A lane with an open
// PR is on a follow-up round, and splitting is for its first delivery.
func sizeOptions(l *store.Lane) []string {
	if l.PRURL != "" {
		return []string{SizeDeliver, SizeRevise}
	}
	return []string{SizeDeliver, SizeSplit}
}

// sizeRule is how the gate decides, and how whoever answers its question
// should.
const sizeRule = "Deliver anyway when the change is one coherent piece; split only at a real seam, and name it."

// sizeSeam is the seam l's worker named for its change, unless the gate
// already sent the lane back to split there.
func sizeSeam(l *store.Lane) string {
	if s := l.SizeGate.Seam; s != l.SizeGate.Split {
		return s
	}
	return ""
}

// grewText says how much a PR of allowed added lines at its last delivery
// grew to reach lines, or "" when the kernel didn't record its size.
func grewText(allowed, lines int) string {
	if allowed <= 0 {
		return ""
	}
	return fmt.Sprintf(", and this round added %d of them to the %d it had", lines-allowed, allowed)
}

// sizeAllows reports whether lines are within the lane's allowance.
func sizeAllows(allowed, lines int) bool {
	return allowed > 0 && 2*lines <= sizeGrowth*allowed
}

// sizeResult is the diff-size gate's finding on a head.
type sizeResult struct {
	devlane.DiffStat
	Limit   int
	Allowed int // the lane's allowance, when it let this head through
	Over    bool
	Auto    bool // over the limit, and the gate delivers it anyway: no seam was named
	// Base is the branch the PR now merges into, when the gate measured
	// against it rather than the lane's base.
	Base string
}

func (r sizeResult) String() string {
	t := fmt.Sprintf("%d added lines in %s, limit %d", r.Lines, filesText(r.DiffStat), r.Limit)
	if r.Base != "" {
		t += ", against " + r.Base + ", the PR's base"
	}
	return t
}

// baseText is what r was measured against.
func (r sizeResult) baseText() string {
	if r.Base != "" {
		return "origin/" + r.Base + ", the base its PR now merges into"
	}
	return "its base"
}

// filesText is how many files st changes, and how many of them are binary.
// It says so when the count failed closed.
func filesText(st devlane.DiffStat) string {
	t := fmt.Sprintf("%d files", st.Files)
	if st.Binary > 0 {
		t = fmt.Sprintf("%d files (%d binary, whose lines with NUL bytes don't count)", st.Files, st.Binary)
	}
	if st.Unmatched > 0 {
		t += fmt.Sprintf(" (the kernel couldn't place the lines of %d file(s) git shows as binary, "+
			"so every changed line outside diff_exclude counts, except lines with NUL bytes)", st.Unmatched)
	}
	return t
}

// sizeGate measures the lines head adds against the repo's diff limit. A
// head over the limit passes only if it's at most 1.5 times the lane's
// allowance.
func (sv *Supervisor) sizeGate(ctx context.Context, l *store.Lane, head string) (sizeResult, error) {
	rc, err := devlane.LoadRepoConfig(sv.S.DB, l.Repo)
	if err != nil {
		return sizeResult{}, err
	}
	st, err := devlane.DiffSize(ctx, l, head, rc.DiffExcludes())
	if err != nil {
		return sizeResult{}, err
	}
	r := sizeResult{DiffStat: st, Limit: rc.DiffLimit()}
	if st.Lines > r.Limit {
		if sizeAllows(l.SizeGate.Allowed, st.Lines) {
			r.Allowed = l.SizeGate.Allowed
		} else {
			r.Over = true
		}
	}
	return r, nil
}

// sizeAudit is the audit detail of a gate result.
func sizeAudit(head string, r sizeResult, result string) string {
	return fmt.Sprintf("head %s: %s: %s", short(head), r, result)
}

// sizeOnPRBase measures head again against the base st, a read of l's PR,
// says it merges into, when that isn't l's base. A stacked lane keeps its
// parent's branch as base until a follow read sees its PR retargeted at the
// kernel's own delivery. When the parent squash-merges and the captain
// retargets the PR and steers a rebase in one go, no such read comes before
// the round's gate, and the parent's old branch shares no history with the
// rebased one: measured against it, the change would count everything the
// default branch gained since. r is the result against l's base.
func (sv *Supervisor) sizeOnPRBase(ctx context.Context, l *store.Lane, head string, st *devlane.PRStatus, r sizeResult) (sizeResult, error) {
	if st.State != "OPEN" || st.Base == "" || st.Base == l.BaseBranch || st.Branch != l.Branch || !devlane.ValidBranch(st.Base) {
		return r, nil
	}
	pr := *l
	pr.BaseBranch = st.Base
	if _, err := devlane.FetchBase(ctx, &pr); err != nil {
		return sizeResult{}, fmt.Errorf("fetching %s, the base %s merges into: %w", st.Base, l.PRURL, err)
	}
	r, err := sv.sizeGate(ctx, &pr, head)
	r.Base = st.Base
	return r, err
}

// sizePass records a delivered head's gate result. A lane delivered to a PR
// takes the PR's size as its allowance, so a later round asks only when it
// grows the PR past 1.5 times what was last delivered.
func (sv *Supervisor) sizePass(tx *sql.Tx, l *store.Lane, runID, evID int64, head string, r sizeResult) error {
	result := "pass"
	switch {
	case r.Auto:
		result = "over the limit, delivered anyway: no seam named, so it is one coherent piece"
	case r.Allowed > 0:
		result = fmt.Sprintf("pass, within the lane's allowance of %d lines (asks again past %d)", r.Allowed, sizeGrowth*r.Allowed/2)
	}
	if l.PRURL != "" {
		l.SizeGate.Allowed = max(l.SizeGate.Allowed, r.Lines)
	}
	l.SizeGate.Split = ""
	return sv.audit(tx, l, runID, evID, "diff_size", sizeAudit(head, r, result))
}

// sizeSplitBack sends l back to its worker to split head's change at the
// seam it named, with no question: a named seam is the split the rule asks for.
func (sv *Supervisor) sizeSplitBack(ev *store.Event, l *store.Lane, head string, r sizeResult) (app.Step, app.Change, error) {
	seam := sizeSeam(l)
	feedback := fmt.Sprintf("The change adds %d lines in %s against %s, over the repo's diff limit of %d, and you "+
		"named a seam: %q. Split it there: keep the first part on this branch and leave the rest for a follow-up. "+
		"Say in your summary what is left.", r.Lines, filesText(r.DiffStat), r.baseText(), r.Limit, seam)
	if l.PRURL != "" {
		feedback = fmt.Sprintf("This round grows the PR to %d added lines in %s against %s, over the repo's diff "+
			"limit of %d and past its allowance, and you named a seam: %q. Split it there: keep what this round "+
			"needs on this branch and leave the rest for a follow-up PR. Leave the PR's earlier rounds as they are. "+
			"Say in your summary what you took out.", r.Lines, filesText(r.DiffStat), r.baseText(), r.Limit, seam)
	}
	why := "diff over the size limit at the worker's seam: " + r.String()
	return app.Step{Kind: app.BackToWorker, Reason: why, Feedback: feedback, NoRejectLimit: true},
		func(tx *sql.Tx) error {
			l.SizeGate.Split = seam
			return sv.audit(tx, l, ev.RunID, ev.ID, "diff_size", sizeAudit(head, r, fmt.Sprintf("sent back to split at the seam %q", seam)))
		}, nil
}

// sizePark settles a head over the limit that sizeGate didn't let through:
// it sends it back to split at the worker's seam, or else parks l with the
// captain's question about its size.
func (sv *Supervisor) sizePark(ev *store.Event, l *store.Lane, head string, r sizeResult) (app.Step, app.Change, error) {
	if sizeSeam(l) != "" {
		return sv.sizeSplitBack(ev, l, head, r)
	}
	why := "diff over the size limit: " + r.String()
	opts := sizeOptions(l)
	ask := sizeRule + " No seam was named. Deliver it anyway, or send it back to the worker to split?"
	if opts[1] == SizeRevise {
		ask = "This is a follow-up round on an open PR, and the worker named no seam. " + sizeRule +
			" Deliver it anyway, or send it back to the worker to trim what this round added?"
	}
	if a := l.SizeGate.Allowed; a > 0 {
		ask = fmt.Sprintf("The lane was allowed %d added lines, its PR's size at its last delivery or an earlier "+
			"deliver anyway, and this round grew it by %d, past 1.5 times that. ", a, r.Lines-a) + ask
	}
	return app.Step{Kind: app.Ask, Result: why + "; captain decision required", Detail: why},
		func(tx *sql.Tx) error {
			l.VerifyStep = ""
			l.SizeGate.Pending, l.SizeGate.Head = true, head
			l.SizeGate.Lines, l.SizeGate.Files = r.Lines, r.Files
			l.OutcomeReason = why
			if err := sv.audit(tx, l, ev.RunID, ev.ID, "diff_size", sizeAudit(head, r, "parked")); err != nil {
				return err
			}
			return store.InsertDecision(tx, &store.Decision{LaneID: l.ID, RunID: l.CurrentRunID, CreatedAt: sv.now(),
				Asker: store.AskerKernel,
				Question: fmt.Sprintf("Head %s adds %d lines in %s against %s, over this repo's limit of %d "+
					"(repo_checks diff_limit). %s", short(head), r.Lines, filesText(r.DiffStat), r.baseText(), r.Limit, ask),
				Options:        opts,
				Recommendation: SizeDeliver})
		}, nil
}

// answerSizeGate takes the captain's answer to the diff-size question.
func (sv *Supervisor) answerSizeGate(ev *store.Event, l *store.Lane, answer string) (outcome, error) {
	answer = strings.TrimSpace(answer)
	opts := sizeOptions(l)
	if answer == SizeSplit && l.PRURL != "" {
		// A question parked on a PR lane before follow-up rounds offered
		// revise still shows split, and split there means revise.
		answer = SizeRevise
	}
	if !slices.Contains(opts, answer) {
		return outcome{}, reject("answer the diff size question with %s", strings.Join(opts, " or "))
	}
	g := l.SizeGate
	return outcome{"diff size answered: " + answer, func(tx *sql.Tx) error {
		l.OutcomeReason = ""
		if answer == SizeDeliver {
			l.SizeGate.Allowed = g.Lines
		}
		if err := sv.closeQuestions(tx, l, answer); err != nil {
			return err
		}
		if err := sv.audit(tx, l, ev.RunID, ev.ID, "diff_size", fmt.Sprintf("head %s: %d added lines in %d files: captain answered %s",
			short(g.Head), g.Lines, g.Files, answer)); err != nil {
			return err
		}
		if err := sv.move(tx, l, lane.ReviewContinue, lane.Captain, ev.ID, l.CurrentRunID, "diff size: "+answer+" at "+g.Head); err != nil {
			return err
		}
		switch answer {
		case SizeSplit:
			l.Feedback = fmt.Sprintf("The captain asked you to split this change. It adds %d lines in %d files "+
				"against its base, over the repo's diff limit. Cut this branch down to a first self-contained slice under "+
				"the limit, and say in your summary what is left for follow-up work.", g.Lines, g.Files)
			return sv.move(tx, l, lane.VerifyReject, lane.Kernel, ev.ID, l.CurrentRunID, "captain asked to split the change")
		case SizeRevise:
			l.Feedback = fmt.Sprintf("The captain asked you to trim what this round added. With it the PR adds %d "+
				"lines in %d files against its base, over the repo's diff limit%s. Keep this round to what it needs: drop "+
				"changes it doesn't need and do the fix in fewer lines. Leave the PR's earlier rounds as they are. Say in "+
				"your summary what you took out.", g.Lines, g.Files, grewText(g.Allowed, g.Lines))
			return sv.move(tx, l, lane.VerifyReject, lane.Kernel, ev.ID, l.CurrentRunID, "captain asked to revise the change")
		}
		l.VerifyRound++
		if err := store.SaveLane(tx, l, sv.now()); err != nil {
			return err
		}
		return sv.queueDeliver(tx, l)
	}}, nil
}

// closeQuestions answers or withdraws l's open questions in tx. The kernel's
// review-limit, diff-size and no-checks questions go with them, so their
// gates stop waiting on an answer, a PR that merged or closed included.
func (sv *Supervisor) closeQuestions(tx *sql.Tx, l *store.Lane, answer string) error {
	l.ReviewCycle.Pending, l.ReviewCycle.QuestionHead = false, ""
	l.SizeGate.Pending, l.SizeGate.Head = false, ""
	l.ChecksGate = store.ChecksGate{}
	return store.CloseDecisions(tx, sv.now(), l.ID, answer)
}
