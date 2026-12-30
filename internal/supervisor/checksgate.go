package supervisor

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Answers to the no-checks question.
const (
	ChecksAgain   = "verify again"
	ChecksWithout = "deliver without checks"
)

// needsChecksAnswer reports whether a lane with plan p must ask the captain
// before it delivers: it has no checks, and neither it nor its repo turned
// them off. The quality floor fails closed.
func needsChecksAnswer(p devlane.Plan) bool { return len(p.Checks) == 0 && !p.Off }

// checksPark parks l with the captain's question about delivering head with
// no checks.
func (sv *Supervisor) checksPark(ev *store.Event, l *store.Lane, head string, p devlane.Plan) (app.Step, app.Change, error) {
	why := "no checks to run: " + p.Source
	return app.Step{Kind: app.Ask, Result: why + "; captain decision required", Detail: why},
		func(tx *sql.Tx) error {
			l.VerifyStep = ""
			l.ChecksGate.Pending, l.ChecksGate.Head = true, head
			l.OutcomeReason = why
			if err := sv.audit(tx, l, ev.RunID, ev.ID, "checks_gate", fmt.Sprintf("head %s: %s: parked", short(head), why)); err != nil {
				return err
			}
			return store.InsertDecision(tx, &store.Decision{LaneID: l.ID, RunID: l.CurrentRunID, CreatedAt: sv.now(),
				Asker: store.AskerKernel,
				Question: fmt.Sprintf("Head %s has no checks to run before delivery: none are saved for the lane or the repo, "+
					"and none are detected in its worktree. Add checks with set_lane_checks or repo_checks and answer %s, "+
					"or answer %s to deliver this lane unchecked.", short(head), ChecksAgain, ChecksWithout),
				Options:        []string{ChecksAgain, ChecksWithout},
				Recommendation: ChecksAgain})
		}, nil
}

// answerChecksGate takes the captain's answer to the no-checks question.
// Delivering without checks turns them off for the lane, as skip_checks
// would, so later rounds don't ask again.
func (sv *Supervisor) answerChecksGate(ev *store.Event, l *store.Lane, answer string) (outcome, error) {
	answer = strings.TrimSpace(answer)
	if answer != ChecksAgain && answer != ChecksWithout {
		return outcome{}, reject("answer the no-checks question with %s or %s", ChecksAgain, ChecksWithout)
	}
	if answer == ChecksAgain {
		p, err := sv.plan(l)
		if err != nil {
			return outcome{}, err
		}
		if needsChecksAnswer(p) {
			return outcome{}, reject("lane %s still has no checks (%s): add them with set_lane_checks or repo_checks first, "+
				"or answer %s", l.ID, p.Source, ChecksWithout)
		}
	}
	head := l.ChecksGate.Head
	return outcome{"no-checks question answered: " + answer, func(tx *sql.Tx) error {
		l.OutcomeReason = ""
		if answer == ChecksWithout {
			l.Checks, l.NoChecks = nil, true
		}
		if err := sv.closeQuestions(tx, l, answer); err != nil {
			return err
		}
		if err := sv.audit(tx, l, ev.RunID, ev.ID, "checks_gate", fmt.Sprintf("head %s: captain answered %s",
			short(head), answer)); err != nil {
			return err
		}
		if err := sv.move(tx, l, lane.ReviewContinue, lane.Captain, ev.ID, l.CurrentRunID, "no checks: "+answer+" at "+head); err != nil {
			return err
		}
		l.VerifyRound++
		if err := store.SaveLane(tx, l, sv.now()); err != nil {
			return err
		}
		return sv.queueDeliver(tx, l)
	}}, nil
}

// Answers to the question about checks that fail on the base too.
const (
	BaseRedDeliver = "deliver anyway"
	BaseRedRetry   = "retry checks"
)

// baseRedPark parks l with the captain's question about its checks, which
// failed only in tests that fail on its base too. No fix round is spent on
// them.
func (sv *Supervisor) baseRedPark(ev *store.Event, l *store.Lane, p checkedPayload) (app.Step, app.Change, error) {
	b := p.Result.Base
	tests := strings.Join(b.Failed, ", ")
	why := "checks fail on base too: " + tests
	return app.Step{Kind: app.Ask, Result: p.Result.Summary() + "; captain decision required", Detail: why},
		func(tx *sql.Tx) error {
			l.VerifyStep = ""
			l.ChecksGate = store.ChecksGate{Pending: true, Head: p.Head, Base: b.SHA, Tests: b.Failed, Key: p.Key}
			l.OutcomeReason = why
			if err := sv.audit(tx, l, ev.RunID, ev.ID, "checks_gate", fmt.Sprintf("head %s: %s: parked; %s",
				short(p.Head), why, p.Result.Summary())); err != nil {
				return err
			}
			return store.InsertDecision(tx, &store.Decision{LaneID: l.ID, RunID: l.CurrentRunID, CreatedAt: sv.now(),
				Asker: store.AskerKernel,
				Question: fmt.Sprintf("%s. Head %s failed `%s` only in these tests, outside the packages the change "+
					"touches, and they fail when the kernel runs them on the lane's base %s at %s too, so the "+
					"worker wasn't sent to fix them. Answer %s to deliver this head as it is, or %s to run its "+
					"checks again. Logs: %s and %s.", why, short(p.Head), p.Result.Command, l.BaseBranch, short(b.SHA),
					BaseRedDeliver, BaseRedRetry, p.Result.Log, b.Log),
				Options:        []string{BaseRedDeliver, BaseRedRetry},
				Recommendation: BaseRedDeliver})
		}, nil
}

// answerBaseRed takes the captain's answer to the question baseRedPark
// asks. Delivering anyway counts the checks as passed on that head, with
// the commands they ran; retrying runs them again.
func (sv *Supervisor) answerBaseRed(ev *store.Event, l *store.Lane, answer string) (outcome, error) {
	answer = strings.TrimSpace(answer)
	if answer != BaseRedDeliver && answer != BaseRedRetry {
		return outcome{}, reject("answer the question about checks that fail on the base too with %s or %s",
			BaseRedDeliver, BaseRedRetry)
	}
	g := l.ChecksGate
	return outcome{"checks on the base question answered: " + answer, func(tx *sql.Tx) error {
		l.OutcomeReason = ""
		if answer == BaseRedDeliver {
			l.CheckedHead = g.Key
		}
		if err := sv.closeQuestions(tx, l, answer); err != nil {
			return err
		}
		if err := sv.audit(tx, l, ev.RunID, ev.ID, "checks_gate", fmt.Sprintf("head %s: checks fail on base %s too: "+
			"captain answered %s", short(g.Head), short(g.Base), answer)); err != nil {
			return err
		}
		if err := sv.move(tx, l, lane.ReviewContinue, lane.Captain, ev.ID, l.CurrentRunID,
			"checks fail on base too: "+answer+" at "+g.Head); err != nil {
			return err
		}
		l.VerifyRound++
		if err := store.SaveLane(tx, l, sv.now()); err != nil {
			return err
		}
		return sv.queueDeliver(tx, l)
	}}, nil
}

// checksQuestion is how to answer l's open checks question, with either
// answer.
func checksQuestion(l *store.Lane) string {
	if l.ChecksGate.Base != "" {
		return fmt.Sprintf("answer the question about checks that fail on the base too: %s or %s", BaseRedDeliver,
			BaseRedRetry)
	}
	return fmt.Sprintf("answer the no-checks question: %s or %s", ChecksAgain, ChecksWithout)
}
