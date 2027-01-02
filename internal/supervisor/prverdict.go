package supervisor

import (
	"errors"
	"fmt"
	"strconv"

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
	v, err := worker.ParsePRVerdictWith(report, l.StartAt, func(sha string) (string, error) {
		return devlane.ResolveCommit(l.Repo, sha)
	})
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

// AttnVerdictRejected is a PR review lane whose report held a verdict block
// the kernel rejected, so it stored no typed verdict and the merge gate has
// nothing to read. It shows until a later report of the lane stores one or
// cleanup closes the lane.
const AttnVerdictRejected = "verdict_rejected"

// verdictRejectedItems are the done PR review lanes whose newest verdict
// audit row is a rejection, one item each. Words is the parse error, which
// can quote the reviewer's JSON.
func verdictRejectedItems(q store.Q, views []LaneView) ([]AttentionItem, error) {
	var items []AttentionItem
	for i := range views {
		v := &views[i]
		if v.Pack != lane.KindReport || v.PR <= 0 || v.State != string(lane.Done) {
			continue
		}
		a, err := store.VerdictRejection(q, v.ID)
		if err != nil {
			return nil, err
		}
		if a == nil {
			continue
		}
		items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%s:%d", AttnVerdictRejected, v.ID, a.ID),
			Kind: AttnVerdictRejected, Lane: v, Judge: &JudgeItem{
				Verdict: store.Verdict{LaneID: v.ID, CreatedAt: a.At},
				Lead: fmt.Sprintf("review lane %s of PR #%d at %s stored no typed verdict: the kernel rejected its block",
					v.ID, v.PR, short(v.StartAt)),
				Words: a.Detail}})
	}
	return items, nil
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

// NoVerdictWords is what every captain-facing surface says about a PR head
// whose review lane finished and stored no typed verdict. Such a head holds
// the merge.
const NoVerdictWords = "review ran, no verdict recorded"

// NoVerdict is a PR head that a review lane finished on with no typed
// verdict stored.
type NoVerdict struct {
	Lane, Head string
	// Reason is the review lane's pr_verdict_rejected or pr_verdict_missing
	// detail, "" when it has none. A rejection can quote the worker's JSON,
	// so Text quotes it and cuts it short.
	Reason string
}

// noVerdictReason is the most of a reason Text shows, in runes.
const noVerdictReason = 200

// Text is the kernel's words for n: NoVerdictWords, the head, the review
// lane and the reason, quoted.
func (n *NoVerdict) Text() string {
	s := NoVerdictWords + " for " + short(n.Head) + " (lane " + n.Lane
	if r := []rune(n.Reason); len(r) > 0 {
		if len(r) > noVerdictReason {
			r = append(r[:noVerdictReason], '…')
		}
		s += ": " + strconv.Quote(string(r))
	}
	return s + ")"
}

// laneNoVerdict is report lane l's NoVerdict on head, its audit's reason
// read.
func laneNoVerdict(q store.Q, l *store.Lane, head string) (*NoVerdict, error) {
	why, err := store.VerdictAudit(q, l.ID)
	if err != nil {
		return nil, err
	}
	return &NoVerdict{Lane: l.ID, Head: head, Reason: why}, nil
}

// HeadNoVerdict is the newest PR review lane of PR pr of l's repo that
// finished on head, or nil. Ask it only when HeadVerdict found no verdict on
// head. A review that ran and recorded nothing holds the merge as surely as
// no review, but the captain needs to know it ran.
func HeadNoVerdict(q store.Q, l *store.Lane, pr int, head string) (*NoVerdict, error) {
	if pr <= 0 || head == "" {
		return nil, nil
	}
	reports, err := store.PRReportLanes(q)
	if err != nil {
		return nil, err
	}
	key := store.PRRepoKey(l)
	var last *store.Lane
	for i := range reports {
		r := &reports[i]
		if r.PR == pr && r.StartAt == head && r.Report != "" && (r.Repo == l.Repo || store.PRRepoKey(r) == key) &&
			(r.State == string(lane.Done) || r.State == string(lane.Closed)) {
			last = r
		}
	}
	if last == nil {
		return nil, nil
	}
	return laneNoVerdict(q, last, head)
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
			n, err := laneNoVerdict(q, l, l.StartAt)
			if err != nil {
				return "", err
			}
			return "typed verdict: " + n.Text(), nil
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
		switch n, err := HeadNoVerdict(q, l, n, head); {
		case err != nil:
			return "", err
		case n != nil:
			return "review verdict: " + n.Text(), nil
		}
		return fmt.Sprintf("review verdict: none stored on the delivered head %s", short(head)), nil
	}
	return fmt.Sprintf("review verdict by lane %s: %s", v.Lane, v.Verdict.Summary()), nil
}

// withVerdict adds to merge_ready item it what the newest typed review
// verdict on head says, and marks it when a review ran on head and recorded
// none. It stays advice: the captain merges, never the kernel.
func withVerdict(q store.Q, l *store.Lane, head string, it *JudgeItem) error {
	_, _, n, err := devlane.ParsePRURL(l.PRURL)
	if err != nil {
		return nil
	}
	v, err := HeadVerdict(q, l, n, head)
	switch {
	case err != nil:
		return err
	case v != nil:
		it.Lead += "; review verdict by lane " + v.Lane + ": " + v.Verdict.Summary()
		return nil
	}
	if it.NoVerdict, err = HeadNoVerdict(q, l, n, head); err != nil || it.NoVerdict == nil {
		it.Lead += "; no typed review verdict is stored on this head"
		return err
	}
	it.Lead += "; " + it.NoVerdict.Text()
	return nil
}
