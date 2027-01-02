package supervisor

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A lane submitted with after waits in the queue until that lane is done,
// then starts with its summary quoted in the brief. The wait is the
// kernel's, not an app's: launchQueued checks it before any cap, so the
// lane shows what it waits for whatever else is full, and it takes no slot
// and makes no worktree meanwhile.

// AfterWait leads what a queued lane shows while it waits for its after lane.
const AfterWait = "waits for lane "

// The answers to the question a lane parks with when its after lane stopped.
const (
	AfterStart  = "start anyway"
	AfterCancel = "cancel"
)

// afterEnd is how lane p ended for a lane waiting on it: done when it
// delivered or reported, else failed, cancelled or discarded when it
// stopped without that, or "" while it may still finish.
func afterEnd(q store.Q, p *store.Lane) (done bool, stopped string, err error) {
	switch lane.State(p.State) {
	case lane.Done, lane.Following:
		return true, "", nil
	case lane.Failed:
		return false, "failed", nil
	case lane.Cancelled:
		return false, "cancelled", nil
	case lane.Closed:
		// Cleanup closes failed and cancelled lanes too, so only one
		// cleaned up from done or following had finished. A discarded lane
		// was thrown away, finished or not.
		by, from, err := store.ClosedBy(q, p.ID)
		switch {
		case err != nil:
			return false, "", err
		case by == string(lane.Cleanup) && (from == string(lane.Done) || from == string(lane.Following)):
			return true, "", nil
		case by == string(lane.Cleanup) && (from == string(lane.Failed) || from == string(lane.Cancelled)):
			return false, from, nil
		}
		return false, "discarded", nil
	}
	return false, "", nil
}

// waitsAfter reports whether queued lane l still has to check its after
// lane before it launches. A lane that left its question some other way
// than an answer (cancelled, then retried) checks again.
func waitsAfter(l *store.Lane) bool {
	return l.After != "" && (l.AfterState == store.AfterWaiting || l.AfterState == store.AfterAsked)
}

// afterCheck reads queued lane l's after lane: done when it finished,
// stopped (failed, cancelled, discarded or "is gone") when it never will,
// else why l waits.
func afterCheck(q store.Q, l *store.Lane) (done bool, stopped, why string, err error) {
	p, err := store.GetLane(q, l.After)
	if errors.Is(err, store.ErrNotFound) {
		// Its submit may run off the tick, as a PR lane's does.
		if pending, err := store.SubmitPending(q, l.After); err != nil || pending {
			return false, "", AfterWait + l.After + ", whose submit the supervisor hasn't taken yet", err
		}
		return false, "is gone", "", nil
	} else if err != nil {
		return false, "", "", err
	}
	if done, stopped, err = afterEnd(q, p); err != nil || done || stopped != "" {
		return done, stopped, "", err
	}
	return false, "", fmt.Sprintf("%s%s to finish (it is %s)", AfterWait, p.ID, p.State), nil
}

// afterText is why queued lane l waits for its after lane, or "" when it
// doesn't. Status shows it from the lane rows, so it shows with no leader.
func afterText(q store.Q, l *store.Lane) (string, error) {
	if l.State != string(lane.Queued) || !waitsAfter(l) {
		return "", nil
	}
	_, stopped, why, err := afterCheck(q, l)
	if stopped != "" {
		why = fmt.Sprintf("%s%s, which %s", AfterWait, l.After, stopped)
	}
	return why, err
}

// holdAfter checks queued lane l's after lane in the launch pass. It
// returns why the lane waits, or "" when it may launch. A lane whose after
// lane stopped parks with a question, and parked says it left the queue.
func (sv *Supervisor) holdAfter(l *store.Lane) (why string, parked bool, err error) {
	if !waitsAfter(l) {
		return "", false, nil
	}
	done, stopped, why, err := afterCheck(sv.S.DB, l)
	switch {
	case err != nil || why != "":
		return why, false, err
	case done:
		// Kept, so a later move of that lane (a follow-up round sends it
		// back to the queue) can't hold this one again.
		l.AfterState = store.AfterMet
		return "", false, store.SaveLane(sv.S.DB, l, sv.now())
	}
	return "", true, sv.S.Tx(func(tx *sql.Tx) error { return sv.parkAfter(tx, l, stopped) })
}

// parkAfter parks queued lane l, whose after lane stopped, with a question
// to the captain: start it anyway, or cancel it.
func (sv *Supervisor) parkAfter(tx *sql.Tx, l *store.Lane, stopped string) error {
	why := fmt.Sprintf("lane %s, which this lane waits for, %s", l.After, stopped)
	l.AfterState, l.OutcomeReason = store.AfterAsked, why
	if err := store.InsertDecision(tx, &store.Decision{LaneID: l.ID, RunID: l.CurrentRunID, CreatedAt: sv.now(),
		Asker: store.AskerKernel,
		Question: fmt.Sprintf("Lane %s, which this lane was submitted to wait for, %s, so this lane hasn't started. "+
			"Answer %s to start it now, with whatever summary lane %s has, or %s to cancel it. "+
			"To wait for a retry of lane %s instead, cancel this lane and retry it once that one is done.",
			l.After, stopped, AfterStart, l.After, AfterCancel, l.After),
		Options:        []string{AfterStart, AfterCancel},
		Recommendation: AfterCancel}); err != nil {
		return err
	}
	sv.logf("lane %s: %s; parked with a question", l.ID, why)
	return sv.move(tx, l, lane.AfterStopped, lane.Kernel, 0, 0, why)
}

// answerAfter takes the captain's answer to the question parkAfter asked.
func (sv *Supervisor) answerAfter(ev *store.Event, l *store.Lane, answer string) (outcome, error) {
	answer = strings.TrimSpace(answer)
	switch answer {
	case AfterStart:
		return outcome{"started without waiting for lane " + l.After + "; lane requeued", func(tx *sql.Tx) error {
			l.AfterState, l.OutcomeReason = store.AfterStarted, ""
			if err := sv.closeQuestions(tx, l, answer); err != nil {
				return err
			}
			return sv.move(tx, l, lane.Answer, lane.Captain, ev.ID, l.CurrentRunID, answer)
		}}, nil
	case AfterCancel:
		// AfterAsked stays, so a retry checks the after lane again.
		return outcome{"cancelled before it made a worktree", func(tx *sql.Tx) error {
			if err := sv.closeQuestions(tx, l, answer); err != nil {
				return err
			}
			return sv.move(tx, l, lane.Cancel, lane.Captain, ev.ID, l.CurrentRunID, answer)
		}}, nil
	}
	return outcome{}, reject("answer with %s or %s", AfterStart, AfterCancel)
}

// afterAsks reports whether parked lane l waits on parkAfter's question.
func afterAsks(l *store.Lane) bool {
	return l.State == string(lane.Parked) && l.AfterState == store.AfterAsked
}

// afterBrief is what lane l's brief quotes from its after lane, or nil for
// none.
func afterBrief(q store.Q, l *store.Lane) (*app.After, error) {
	if l.After == "" {
		return nil, nil
	}
	p, err := store.GetLane(q, l.After)
	if errors.Is(err, store.ErrNotFound) {
		return &app.After{Lane: l.After, State: "gone"}, nil
	} else if err != nil {
		return nil, err
	}
	return &app.After{Lane: p.ID, Kind: p.Pack, State: p.State, Text: firstOf(p.Report, p.Summary)}, nil
}

// checkAfter refuses a submit whose after names no lane this one can wait
// for. Lanes in other repos are fine: the wait and the quoted summary work
// across repos.
func checkAfter(q store.Q, id, after string) error {
	if after == "" {
		return nil
	}
	seen := map[string]bool{id: true}
	for cur := after; cur != ""; {
		if seen[cur] {
			return fmt.Errorf("after %s makes a cycle: lane %s waits, through its after lanes, for lane %s", after, after, cur)
		}
		seen[cur] = true
		p, err := store.GetLane(q, cur)
		if errors.Is(err, store.ErrNotFound) {
			// A lane whose submit is still queued is made before this one,
			// or refused, and then this one parks with a question.
			pending, err := store.SubmitPending(q, cur)
			if err == nil && !pending && cur == after {
				err = fmt.Errorf("after: no lane %s (list_lanes shows the lanes)", after)
			}
			return err
		} else if err != nil {
			return err
		}
		if cur == after && (p.Pack == lane.KindReview || p.Pack == lane.KindJudge) {
			return fmt.Errorf("after: lane %s is the kernel's %s lane; name a dev or report lane", after, p.Pack)
		}
		cur = p.After
	}
	return nil
}
