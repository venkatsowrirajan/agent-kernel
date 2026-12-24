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
