package supervisor

import (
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
// nobody acted on. Like forgeItems, it reads only stored state: the forge
// poller's cached read and the report lanes on the PR. An item shows while what it's about holds, and its key
// names the lane and the head or review, so it reaches the captain once.
func prReviewItems(q store.Q, views []LaneView) ([]AttentionItem, error) {
	var prLanes []*LaneView
	for i := range views {
		v := &views[i]
		if watchingFollow(&v.Lane) && v.ReviewOf == "" && v.JudgeOf == "" {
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
		if st == nil || st.State != "OPEN" || st.Head == "" {
			continue
		}
		_, _, n, err := devlane.ParsePRURL(v.PRURL)
		if err != nil {
			continue
		}
		r := prReviews(reports, &v.Lane, n, st.Head)
		switch {
		case r.atHead != nil:
			// The head has a review. It needs the captain only while it sits
			// done with no other review of the PR under way: cleanup says it
			// was handled.
			if lane.State(r.atHead.State) != lane.Done || r.newer {
				continue
			}
			items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%s:%s", AttnReviewUnacted, v.ID, r.atHead.ID),
				Kind: AttnReviewUnacted, Lane: v, Judge: &JudgeItem{
					Verdict: store.Verdict{LaneID: v.ID, CreatedAt: r.atHead.UpdatedAt},
					Lead: fmt.Sprintf("review of PR %d at %s finished (lane %s); act or re-review", n, sha7(st.Head),
						r.atHead.ID)}})
		case r.inHand || f.StableHead != st.Head:
			// A review at this head is on its way, or the head only just
			// moved: a fix round or rebase may push again.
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
	atHead *store.Lane // the newest finished review of the head
	last   *store.Lane // the newest finished review of any head
	// inHand: a report lane at the head, or queued or running and yet to
	// fetch one, hasn't finished.
	inHand bool
	// newer: a report lane that hasn't finished, failed or been cancelled
	// was submitted after atHead or is at the head.
	newer bool
}

// prReviews reads reports, oldest first, for the ones on PR n of v's repo.
// A lane's StartAt is set when it launches, not when it's submitted, so a
// head counts as reviewed by any finished lane at it, whatever the order.
func prReviews(reports []store.Lane, v *store.Lane, n int, head string) prReview {
	var r prReview
	var mine []*store.Lane
	for i := range reports {
		if l := &reports[i]; l.PR == n && sameRepo(l, v) {
			mine = append(mine, l)
		}
	}
	after := -1 // index of atHead in mine
	for i, l := range mine {
		if s := lane.State(l.State); (s == lane.Done || s == lane.Closed) && l.Report != "" && l.StartAt != "" {
			r.last = l
			if l.StartAt == head {
				r.atHead, after = l, i
			}
		}
	}
	for i, l := range mine {
		switch lane.State(l.State) {
		case lane.Queued, lane.Running:
			if l.StartAt == "" {
				r.inHand = true
			}
		case lane.Parked, lane.Verifying:
		default:
			continue // finished, failed or cancelled
		}
		if l.StartAt == head {
			r.inHand = true
		}
		if r.atHead != nil && (i > after || l.StartAt == head) {
			r.newer = true
		}
	}
	return r
}

// sameRepo reports whether two lanes work on one repo: the same checkout, or
// the same origin as recorded at submit.
func sameRepo(a, b *store.Lane) bool {
	return a.Repo == b.Repo || a.OriginURL != "" && a.OriginURL == b.OriginURL
}

func sha7(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
