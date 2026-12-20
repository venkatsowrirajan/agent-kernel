package devlane

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/venkata91/agent-kernel/internal/store"
)

// MaxThreadReply caps one thread reply, which should be short anyway.
const MaxThreadReply = 4000

// ThreadRepliesReject checks a worker's thread replies in a review round
// against the threads the round handed over, before anything is pushed or
// posted: exactly one reply per thread, no unknown id, no empty body, and the
// writing rules and internal-content check the PR description gate runs.
func ThreadRepliesReject(l *store.Lane) Reject {
	threads := DecodeFollowSeen(l.FollowSeen).Threads
	if !strings.Contains(l.FollowRound, RoundReview) {
		threads = nil
	}
	if len(threads) == 0 && len(l.ThreadReplies) == 0 {
		return Reject{}
	}
	var reasons []string
	answered := map[int64]bool{}
	for i, r := range l.ThreadReplies {
		name := fmt.Sprintf("thread_replies[%d]", i)
		id, ok := threadOf(threads, r.ID)
		switch {
		case !ok:
			reasons = append(reasons, fmt.Sprintf("%s has id %d, which is not a review thread of this round", name, r.ID))
			continue
		case answered[id]:
			reasons = append(reasons, fmt.Sprintf("%s answers thread %d again: give each thread exactly one reply", name, id))
		}
		answered[id] = true
		name = fmt.Sprintf("the reply to thread %d", id)
		switch {
		case strings.TrimSpace(r.Body) == "":
			reasons = append(reasons, name+" is empty")
			continue
		case utf8.RuneCountInString(r.Body) > MaxThreadReply:
			reasons = append(reasons, fmt.Sprintf("%s exceeds %d characters", name, MaxThreadReply))
		}
		reasons = append(reasons, writingReasons(name, r.Body)...)
		reasons = append(reasons, internalDescriptionReasons(l, name, r.Body)...)
	}
	for _, t := range threads {
		if !answered[t.ID] {
			reasons = append(reasons, fmt.Sprintf("thread %d has no reply", t.ID))
		}
	}
	if len(reasons) == 0 {
		return Reject{}
	}
	return Reject{Feedback: "Thread replies check failed:\n- " + strings.Join(reasons, "\n- ") +
		"\nRewrite thread_replies with exactly one reply per review thread of this round, then report complete again.",
		Reason: "thread replies check failed"}
}

// threadOf finds the thread id names, as the thread's own id or one of its new
// comments' ids.
func threadOf(threads []FollowThread, id int64) (int64, bool) {
	for _, t := range threads {
		if t.ID == id || slices.Contains(t.Comments, id) {
			return t.ID, true
		}
	}
	return 0, false
}

// RoundReplies are the thread replies of l's round, by thread, with what
// ThreadRepliesReject accepted.
func RoundReplies(l *store.Lane) map[int64]store.ThreadReply {
	threads := DecodeFollowSeen(l.FollowSeen).Threads
	out := map[int64]store.ThreadReply{}
	for _, r := range l.ThreadReplies {
		if id, ok := threadOf(threads, r.ID); ok {
			r.ID = id
			out[id] = r
		}
	}
	return out
}
