package supervisor

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Answers to the diff-size question.
const (
	SizeDeliver = "deliver anyway"
	SizeSplit   = "split"
)

// sizeResult is the diff-size gate's finding on a head.
type sizeResult struct {
	devlane.DiffStat
	Limit   int
	Allowed int // the captain's earlier allowance, when it let this head through
	Over    bool
}

func (r sizeResult) String() string {
	return fmt.Sprintf("%d changed lines in %d files, limit %d", r.Lines, r.Files, r.Limit)
}

// sizeGate measures head's change against the repo's diff limit. A head over
// the limit passes only if it's no bigger than what the captain allowed.
func (sv *Supervisor) sizeGate(ctx context.Context, l *store.Lane, head string) (sizeResult, error) {
	rc, err := devlane.LoadRepoConfig(sv.S.DB, l.Repo)
	if err != nil {
		return sizeResult{}, err
	}
	st, err := devlane.DiffSize(ctx, l, head, rc.DiffExclude)
	if err != nil {
		return sizeResult{}, err
	}
	r := sizeResult{DiffStat: st, Limit: rc.DiffLimit()}
	if st.Lines > r.Limit {
		if st.Lines <= l.SizeGate.Allowed {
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
		result = fmt.Sprintf("pass, the captain allowed up to %d lines", r.Allowed)
	}
	return sv.audit(tx, l, runID, evID, "diff_size", sizeAudit(head, r, result))
}

// sizePark parks l with the captain's question about head's size.
func (sv *Supervisor) sizePark(ev *store.Event, l *store.Lane, head string, r sizeResult) (app.Step, app.Change, error) {
	why := "diff over the size limit: " + r.String()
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
				Question: fmt.Sprintf("Head %s changes %d lines in %d files against its base, over this repo's limit of %d "+
					"(repo_checks diff_limit). Deliver it anyway, or send it back to the worker to split?",
					short(head), r.Lines, r.Files, r.Limit),
				Options:        []string{SizeDeliver, SizeSplit},
				Recommendation: SizeSplit})
		}, nil
}

// answerSizeGate takes the captain's answer to the diff-size question.
func (sv *Supervisor) answerSizeGate(ev *store.Event, l *store.Lane, answer string) (outcome, error) {
	answer = strings.TrimSpace(answer)
	if answer != SizeDeliver && answer != SizeSplit {
		return outcome{}, reject("answer the diff size question with %s or %s", SizeDeliver, SizeSplit)
	}
	g := l.SizeGate
	return outcome{"diff size answered: " + answer, func(tx *sql.Tx) error {
		l.OutcomeReason = ""
		if answer == SizeDeliver {
			l.SizeGate.Allowed = max(l.SizeGate.Allowed, g.Lines)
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
		if answer == SizeSplit {
			l.Feedback = fmt.Sprintf("The captain asked you to split this change. It has %d changed lines in %d files "+
				"against its base, over the repo's diff limit. Cut this branch down to a first self-contained slice under "+
				"the limit, and say in your summary what is left for follow-up work.", g.Lines, g.Files)
			return sv.move(tx, l, lane.VerifyReject, lane.Kernel, ev.ID, l.CurrentRunID, "captain asked to split the change")
		}
		l.VerifyRound++
		if err := store.SaveLane(tx, l, sv.now()); err != nil {
			return err
		}
		return sv.queueDeliver(tx, l)
	}}, nil
}

// closeQuestions answers or withdraws l's open questions in tx. The diff-size
// and no-checks questions go with them, so their gates stop waiting on an
// answer.
func (sv *Supervisor) closeQuestions(tx *sql.Tx, l *store.Lane, answer string) error {
	l.SizeGate.Pending, l.SizeGate.Head = false, ""
	l.ChecksGate = store.ChecksGate{}
	return store.CloseDecisions(tx, sv.now(), l.ID, answer)
}
