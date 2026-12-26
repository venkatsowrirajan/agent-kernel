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

// prReviewItems works out, for each PR the kernel follows, whether its
// current head lacks a review or has one nobody acted on. Like forgeItems,
// it reads only stored state: the forge poller's cached read and the report
// lanes on the PR. An item shows while what it's about holds, and its key
// names the lane and the head or review, so it reaches the captain once.
func prReviewItems(q store.Q, views []LaneView) ([]AttentionItem, error) {
	var followed []*LaneView
	for i := range views {
		v := &views[i]
		if lane.State(v.State) == lane.Following && v.PRURL != "" && v.ReviewOf == "" && v.JudgeOf == "" {
			followed = append(followed, v)
		}
	}
	if len(followed) == 0 {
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
	for _, v := range followed {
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
		case r.last != nil && r.last.StartAt == st.Head:
			// The head has a review. It needs the captain only while it sits
			// done with nothing newer on the PR: cleanup says it was handled.
			if lane.State(r.last.State) != lane.Done || r.newer {
				continue
			}
			items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%s:%s", AttnReviewUnacted, v.ID, r.last.ID),
				Kind: AttnReviewUnacted, Lane: v, Judge: &JudgeItem{
					Verdict: store.Verdict{LaneID: v.ID, CreatedAt: r.last.UpdatedAt},
					Lead: fmt.Sprintf("review of PR %d at %s finished (lane %s); act or re-review", n, sha7(st.Head),
						r.last.ID)}})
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
					Verdict: store.Verdict{LaneID: v.ID, CreatedAt: f.ReadAt},
					Lead:    fmt.Sprintf("PR %d head %s has no review (%s)", n, sha7(st.Head), since)}})
		}
	}
	return items, nil
}

// prReview is what the report lanes on one PR say about it.
type prReview struct {
	last   *store.Lane // the newest finished review
	newer  bool        // a report lane on the PR started after last and has not failed
	inHand bool        // a report lane at head, or yet to fetch one, has not finished
}

// prReviews reads reports, oldest first, for the ones on PR n of v's repo.
func prReviews(reports []store.Lane, v *store.Lane, n int, head string) prReview {
	var r prReview
	for i := range reports {
		l := &reports[i]
		if l.PR != n || !sameRepo(l, v) {
			continue
		}
		switch lane.State(l.State) {
		case lane.Done, lane.Closed:
			if l.Report != "" && l.StartAt != "" {
				r.last, r.newer = l, false
				continue
			}
		case lane.Queued, lane.Running, lane.Parked, lane.Verifying:
			if l.StartAt == "" || l.StartAt == head {
				r.inHand = true
			}
		case lane.Failed, lane.Cancelled:
			continue
		}
		if r.last != nil {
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
