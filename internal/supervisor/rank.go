package supervisor

import (
	"sort"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Attention groups, in the order every surface lists them.
const (
	GroupBlocking     = "blocking"     // you are blocking a lane now
	GroupReady        = "ready"        // work is ready for you
	GroupHousekeeping = "housekeeping" // nothing waits on it
)

var groupOrder = map[string]int{GroupBlocking: 0, GroupReady: 1, GroupHousekeeping: 2}

// GroupOrder is group g's place in the order, 0 first.
func GroupOrder(g string) int { return groupOrder[g] }

// StillWorking reports whether a lane in state s still works toward a
// delivery.
func StillWorking(s string) bool {
	switch lane.State(s) {
	case lane.Queued, lane.Running, lane.Parked, lane.Verifying, lane.Following:
		return true
	}
	return false
}

// GroupOf places an item by its kind and its lane's state. Blocking means
// only that you are blocking a lane now, so done, closed, failed and
// cancelled lanes never block.
func GroupOf(it AttentionItem) string {
	v := it.Lane
	switch it.Kind {
	case AttnQuestion, AttnBlocked, AttnStale, AttnSilent, AttnFollow:
		return GroupBlocking
	case AttnDead:
		if Stalls(v, it.Event) {
			return GroupBlocking
		}
		return GroupHousekeeping
	case AttnJudge:
		switch {
		case it.Judge != nil && it.Judge.Verdict.Class == ClassSideFinding:
			return GroupHousekeeping
		case v != nil && StillWorking(v.State):
			return GroupBlocking
		}
		return GroupReady
	case AttnUnread:
		if v != nil && StillWorking(v.State) {
			return GroupBlocking
		}
		return GroupHousekeeping
	case AttnReviewDraft:
		if it.Draft != nil && it.Draft.CI {
			return GroupHousekeeping // nothing to do until CI finishes
		}
		return GroupReady
	case AttnMergeReady, AttnReview, "pr_reminder", "pr_replies", AttnBaseRed, AttnMerged, AttnPRClosed,
		AttnCleanupRefused, AttnPRNotFound, AttnRerunNeeded, AttnVerdictRejected:
		return GroupReady
	}
	return GroupHousekeeping // report, failed and anything new
}

// SinceOf is when item it started waiting on you: the question's, verdict's,
// dead event's or failed note's time, when a draft review last changed, when
// the doorbell gave up on an unread message, or else when its lane entered
// its state. A dashboard message, doc answer or dashboard action waits from
// when the user sent it, and an attention_budget item from when its
// workspace went over.
func SinceOf(q store.Q, it AttentionItem) (int64, error) {
	var at int64
	v := it.Lane
	if v != nil {
		_, moved, err := store.LastMoveAt(q, v.ID)
		if err != nil {
			return 0, err
		}
		at = moved
		if at == 0 {
			at = v.UpdatedAt
		}
	}
	if it.Judge != nil && it.Judge.Verdict.ID != 0 {
		at = it.Judge.Verdict.CreatedAt
	}
	switch {
	case it.Event != nil:
		return it.Event.DoneAt, nil
	case it.Outbox != nil:
		return it.Outbox.UpdatedAt, nil
	case it.Budget != nil:
		return it.Budget.Since, nil
	case it.Schedule != nil:
		return it.Schedule.At, nil
	case it.Message != nil:
		return it.Message.CreatedAt, nil
	case it.Doc != nil:
		return it.Doc.AnsweredAt, nil
	case it.News != nil:
		return it.News.Event.CreatedAt, nil
	case it.Draft != nil:
		return it.Draft.At, nil
	case it.Kind == AttnQuestion && v != nil && len(v.Questions) > 0:
		return v.Questions[0].CreatedAt, nil
	case it.Kind == AttnUnread && v != nil && len(v.Unread) > 0 && v.Unread[len(v.Unread)-1].GaveUpAt > 0:
		return v.Unread[len(v.Unread)-1].GaveUpAt, nil
	}
	return at, nil
}

// Rank sorts items by group, then oldest first inside each. It reads each
// item's Since, so set that first. Items with the same group and age keep
// their order.
func Rank(items []AttentionItem) {
	sort.SliceStable(items, func(i, j int) bool {
		if gi, gj := GroupOrder(GroupOf(items[i])), GroupOrder(GroupOf(items[j])); gi != gj {
			return gi < gj
		}
		return items[i].Since < items[j].Since
	})
}
