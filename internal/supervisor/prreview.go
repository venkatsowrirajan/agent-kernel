package supervisor

import (
	"errors"
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Attention kinds for a followed PR's review state (docs/internals.md,
// "Review state of a followed PR").
const (
	// AttnUnreviewedHead: the PR's settled head has no finished review.
	AttnUnreviewedHead = "unreviewed_head"
	// AttnReviewUnacted: a review of the PR's current head finished and
	// still waits for the captain to act on it or review again.
	AttnReviewUnacted = "review_unacted"
)

// prReviewItems works out, for each PR the kernel follows (following,
// parked on its PR, or parked on a question in a follow round), whether its current head lacks a review or has one
// nobody acted on. A lane in a follow round gets the finished review's item
// too, which says the PR is not ready to merge (RoundHold). Like forgeItems, it reads only stored state: the forge
// poller's cached read and the report lanes on the PR. An item shows while what it's about holds, and its key
// names the lane and the head or review, so it reaches the captain once.
func prReviewItems(q store.Q, views []LaneView) ([]AttentionItem, error) {
	var prLanes []*LaneView
	for i := range views {
		v := &views[i]
		if (watchingFollow(&v.Lane) || RoundHold(&v.Lane) != "") && v.ReviewOf == "" && v.JudgeOf == "" {
			prLanes = append(prLanes, v)
		}
	}
	if len(prLanes) == 0 {
		return nil, nil
	}
	prs, err := store.OpenForgePRs(q)
	if err != nil {
		return nil, err
	}
	reports, err := store.PRReportLanes(q)
	if err != nil {
		return nil, err
	}
	var items []AttentionItem
	for _, v := range prLanes {
		f := prs[v.ID]
		if f == nil || f.PRURL != v.PRURL {
			continue
		}
		st := DecodePRStatus(f.Status)
		// A read that's due (after a fix round, say) or that failed may show
		// a new head: the cached one could raise an item for a head already
		// gone.
		if st == nil || st.State != "OPEN" || st.Head == "" || f.NextAt == 0 || f.LastError != "" {
			continue
		}
		_, _, n, err := devlane.ParsePRURL(v.PRURL)
		if err != nil {
			continue
		}
		r := prReviews(reports, &v.Lane, n, st.Head)
		switch {
		case r.reviewed:
			// The head has a review. It needs the captain only while one
			// sits done with no other review of the PR under way: cleanup
			// says it was handled.
			if r.done == nil || r.newer {
				continue
			}
			lead := fmt.Sprintf("review of PR %d at %s finished (lane %s); act or re-review", n, sha7(st.Head), r.done.ID)
			switch _, err := store.LanePRVerdict(q, r.done.ID); {
			case errors.Is(err, store.ErrNotFound):
				nv, err := laneNoVerdict(q, r.done, st.Head)
				if err != nil {
					return nil, err
				}
				lead = fmt.Sprintf("PR %d: %s; act or re-review", n, nv.Text())
			case err != nil:
				return nil, err
			}
			key := fmt.Sprintf("%s:%s:%s", AttnReviewUnacted, v.ID, r.done.ID)
			if hold := RoundHold(&v.Lane); hold != "" {
				// A new key, so the item reaches the captain again once
				// the round starts.
				lead += "; " + hold
				key += ":round"
			}
			items = append(items, AttentionItem{Key: key,
				Kind: AttnReviewUnacted, Lane: v, Judge: &JudgeItem{
					Verdict: store.Verdict{LaneID: v.ID, CreatedAt: r.done.UpdatedAt}, Lead: lead}})
		case r.inHand || f.StableHead != st.Head || !watchingFollow(&v.Lane):
			// A review at this head is on its way, or the head only just
			// moved or a running round will move it: a fix round or
			// rebase may push again.
		default:
			since := "never reviewed"
			if r.last != nil {
				since = "last review at " + sha7(r.last.StartAt)
			}
			items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%s:%s", AttnUnreviewedHead, v.ID, st.Head),
				Kind: AttnUnreviewedHead, Lane: v, Judge: &JudgeItem{
					Verdict: store.Verdict{LaneID: v.ID, CreatedAt: f.StableAt},
					Lead:    fmt.Sprintf("PR %d head %s has no review (%s)", n, sha7(st.Head), since)}})
		}
	}
	return items, nil
}

// prReview is what the report lanes on one PR say about its head.
type prReview struct {
	reviewed bool        // a finished review is at the head
	done     *store.Lane // the latest review of the head still done
	last     *store.Lane // the latest finished review of any head
	// inHand: a report lane at the head, or queued or running and yet to
	// fetch one, hasn't finished.
	inHand bool
	// newer: a report lane queued or running at the head, or yet to fetch
	// one, so a review is under way.
	newer bool
}

// prReviews reads reports, oldest submitted first, for the ones on PR n of
// v's repo. A lane's StartAt is set when it launches, not when it's
// submitted, so a head counts as reviewed by any finished lane at it, and
// latest means last submitted.
func prReviews(reports []store.Lane, v *store.Lane, n int, head string) prReview {
	var r prReview
	for i := range reports {
		l := &reports[i]
		if l.PR != n || !sameRepo(l, v) {
			continue
		}
		switch lane.State(l.State) {
		case lane.Done, lane.Closed:
			if l.Report == "" || l.StartAt == "" {
				continue
			}
			r.last = l
			if l.StartAt == head {
				r.reviewed = true
				if lane.State(l.State) == lane.Done {
					r.done = l
				}
			}
		case lane.Queued, lane.Running:
			if l.StartAt == "" || l.StartAt == head {
				r.inHand, r.newer = true, true
			}
		case lane.Parked, lane.Verifying:
			if l.StartAt == head {
				r.inHand = true
			}
		}
	}
	return r
}

// sameRepo reports whether two lanes work on one repo: the same checkout, or
// the same origin as recorded at submit, so an ssh and an https clone match.
func sameRepo(a, b *store.Lane) bool {
	return a.Repo == b.Repo || a.OriginURL != "" && b.OriginURL != "" && store.PRRepoKey(a) == store.PRRepoKey(b)
}

func sha7(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
