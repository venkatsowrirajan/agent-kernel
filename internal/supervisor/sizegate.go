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
	SizeRevise  = "revise" // PR follow-up round: trim the round's change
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

// sizeAllows reports whether lines are within the lane's allowance.
func sizeAllows(allowed, lines int) bool {
	return allowed > 0 && 2*lines <= sizeGrowth*allowed
}

// sizeResult is the diff-size gate's finding on a head.
type sizeResult struct {
	devlane.DiffStat
	Limit   int
	Allowed int // the lane's allowance, from deliver anyway or adoption, when it let this head through
	Over    bool
}

func (r sizeResult) String() string {
	return fmt.Sprintf("%d changed lines in %s, limit %d", r.Lines, filesText(r.DiffStat), r.Limit)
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

// sizeGate measures head's change against the repo's diff limit. A head over
// the limit passes only if it's at most 1.5 times the lane's allowance.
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

// sizePass records a delivered head's gate result.
func (sv *Supervisor) sizePass(tx *sql.Tx, l *store.Lane, runID, evID int64, head string, r sizeResult) error {
	result := "pass"
	if r.Allowed > 0 {
		result = fmt.Sprintf("pass, within the lane's allowance of %d lines (asks again past %d)", r.Allowed, sizeGrowth*r.Allowed/2)
	}
	return sv.audit(tx, l, runID, evID, "diff_size", sizeAudit(head, r, result))
}

// sizePark parks l with the captain's question about head's size.
func (sv *Supervisor) sizePark(ev *store.Event, l *store.Lane, head string, r sizeResult) (app.Step, app.Change, error) {
	why := "diff over the size limit: " + r.String()
	opts := sizeOptions(l)
	ask := "Deliver it anyway, or send it back to the worker to split?"
	if opts[1] == SizeRevise {
		ask = "This is a follow-up round on an open PR. Deliver it anyway, or send it back to the worker to revise this round's change?"
	}
	if l.SizeGate.Allowed > 0 {
		ask = fmt.Sprintf("The lane was allowed %d lines, by an earlier deliver anyway or when it adopted its PR, "+
			"and it grew past 1.5 times that. ", l.SizeGate.Allowed) + ask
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
				Question: fmt.Sprintf("Head %s changes %d lines in %s against its base, over this repo's limit of %d "+
					"(repo_checks diff_limit). %s", short(head), r.Lines, filesText(r.DiffStat), r.Limit, ask),
				Options:        opts,
				Recommendation: opts[1]})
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
		if err := sv.audit(tx, l, ev.RunID, ev.ID, "diff_size", fmt.Sprintf("head %s: %d changed lines in %d files: captain answered %s",
			short(g.Head), g.Lines, g.Files, answer)); err != nil {
			return err
		}
		if err := sv.move(tx, l, lane.ReviewContinue, lane.Captain, ev.ID, l.CurrentRunID, "diff size: "+answer+" at "+g.Head); err != nil {
			return err
		}
		switch answer {
		case SizeSplit:
			l.Feedback = fmt.Sprintf("The captain asked you to split this change. It has %d changed lines in %d files "+
				"against its base, over the repo's diff limit. Cut this branch down to a first self-contained slice under "+
				"the limit, and say in your summary what is left for follow-up work.", g.Lines, g.Files)
			return sv.move(tx, l, lane.VerifyReject, lane.Kernel, ev.ID, l.CurrentRunID, "captain asked to split the change")
		case SizeRevise:
			l.Feedback = fmt.Sprintf("The captain asked you to revise this round's change. With it the PR has %d changed "+
				"lines in %d files against its base, over the repo's diff limit. Keep this round to what it needs: drop "+
				"changes it doesn't need and do the fix in fewer lines. Say in your summary what you took out.", g.Lines, g.Files)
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
