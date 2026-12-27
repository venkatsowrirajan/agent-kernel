package supervisor

import (
	"errors"
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// recordPRVerdict stores the typed verdict a PR report lane's report ends
// in, against the PR head the kernel fetched for the lane. A report without
// a valid block keeps its prose and stores no verdict, and drops any the
// lane stored before, so a stale verdict never outlives a newer report.
func (sv *Supervisor) recordPRVerdict(tx store.Q, l *store.Lane, runID, eventID int64, report string) error {
	v, err := worker.ParsePRVerdict(report, l.StartAt)
	if v == nil {
		if err := store.ClearPRVerdict(tx, l.ID); err != nil {
			return err
		}
		if err != nil {
			return sv.audit(tx, l, runID, eventID, "pr_verdict_rejected", err.Error())
		}
		return sv.audit(tx, l, runID, eventID, "pr_verdict_missing", "the report has no typed verdict block")
	}
	if err := store.SavePRVerdict(tx, l.ID, store.PRRepoKey(l), l.PR, l.StartAt, *v, sv.now()); err != nil {
		return err
	}
	return sv.audit(tx, l, runID, eventID, "pr_verdict", v.Summary())
}

// HeadVerdict is the newest typed review verdict stored on PR pr of l's repo
// at head, by a review from any checkout of that repo, or nil.
func HeadVerdict(q store.Q, l *store.Lane, pr int, head string) (*store.StoredPRVerdict, error) {
	if pr <= 0 || head == "" {
		return nil, nil
	}
	v, err := store.HeadPRVerdict(q, l, pr, head)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return v, err
}

// PRVerdictLine is the kernel's line on a lane's typed review verdict. For a
// PR report lane it's the verdict its report ended in. For a lane that
// delivered a PR it's the newest verdict on its delivered head. It is "" when
// neither applies. The line holds only checked enums, counts and the head, never the
// worker's text.
func PRVerdictLine(q store.Q, l *store.Lane) (string, error) {
	if l.Pack == lane.KindReport {
		if l.PR <= 0 || l.Report == "" {
			return "", nil
		}
		v, err := store.LanePRVerdict(q, l.ID)
		if errors.Is(err, store.ErrNotFound) {
			return "typed verdict: none stored (the audit's pr_verdict_rejected or pr_verdict_missing says why)", nil
		}
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("typed verdict on PR #%d: %s", v.PR, v.Verdict.Summary()), nil
	}
	if l.PRURL == "" {
		return "", nil
	}
	_, _, n, err := devlane.ParsePRURL(l.PRURL)
	if err != nil {
		return "", nil
	}
	head, err := DeliveredHead(q, l.ID)
	if err != nil || head == "" {
		return "", err
	}
	v, err := HeadVerdict(q, l, n, head)
	if err != nil {
		return "", err
	}
	if v == nil {
		return fmt.Sprintf("review verdict: none stored on the delivered head %s", short(head)), nil
	}
	return fmt.Sprintf("review verdict by lane %s: %s", v.Lane, v.Verdict.Summary()), nil
}

// withVerdict adds to a merge_ready lead what the newest typed review verdict
// on head says. It stays advice: the captain merges, never the kernel.
func withVerdict(q store.Q, l *store.Lane, head, lead string) (string, error) {
	_, _, n, err := devlane.ParsePRURL(l.PRURL)
	if err != nil {
		return lead, nil
	}
	v, err := HeadVerdict(q, l, n, head)
	switch {
	case err != nil:
		return "", err
	case v == nil:
		return lead + "; no typed review verdict is stored on this head", nil
	}
	return lead + "; review verdict by lane " + v.Lane + ": " + v.Verdict.Summary(), nil
}
