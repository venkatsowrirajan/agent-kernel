package devlane

import (
	"os"
	"strings"
	"testing"

	"github.com/venkata91/agent-kernel/internal/store"
)

func threadLane(replies ...store.ThreadReply) *store.Lane {
	seen := FollowSeen{Threads: []FollowThread{{ID: 101, Comments: []int64{101, 103}}, {ID: 102, Comments: []int64{102}}}}
	return &store.Lane{FollowRound: RoundReview, FollowSeen: seen.Encode(), ThreadReplies: replies}
}

func TestThreadRepliesReject(t *testing.T) {
	for _, c := range []struct {
		name    string
		replies []store.ThreadReply
		want    []string
	}{
		{"em-dash", []store.ThreadReply{{ID: 101, Body: "Renamed \u2014 done."}, {ID: 102, Body: "Kept it."}},
			[]string{"em-dash"}},
		{"semicolon", []store.ThreadReply{{ID: 101, Body: "Renamed it; done."}, {ID: 102, Body: "Kept it."}},
			[]string{"semicolon"}},
		{"unknown", []store.ThreadReply{{ID: 101, Body: "Renamed."}, {ID: 102, Body: "Kept."}, {ID: 7, Body: "Hm."}},
			[]string{"id 7"}},
		{"missing", []store.ThreadReply{{ID: 101, Body: "Renamed."}}, []string{"thread 102 has no reply"}},
		{"empty", []store.ThreadReply{{ID: 101, Body: " "}, {ID: 102, Body: "Kept."}}, []string{"is empty"}},
		{"internal", []store.ThreadReply{{ID: 101, Body: "Fixed on ak/l382e59 in lane l382e59."}, {ID: 102, Body: "Kept."}},
			[]string{"internal lane ID", "internal branch name"}},
		{"twice", []store.ThreadReply{{ID: 101, Body: "Renamed."}, {ID: 103, Body: "Again."}, {ID: 102, Body: "Kept."}},
			[]string{"exactly one reply"}},
	} {
		rj := ThreadRepliesReject(threadLane(c.replies...))
		for _, w := range c.want {
			if !strings.Contains(rj.Feedback, w) {
				t.Errorf("%s: feedback lacks %q:\n%s", c.name, w, rj.Feedback)
			}
		}
	}
	// A semicolon in code is fine, and a reply may name a later comment of
	// its thread.
	ok := threadLane(store.ThreadReply{ID: 103, Body: "Renamed it, see `a; b`.", Resolve: true},
		store.ThreadReply{ID: 102, Body: "The test reads it."})
	if rj := ThreadRepliesReject(ok); rj.Feedback != "" {
		t.Fatalf("rejected %q", rj.Feedback)
	}
	if got := RoundReplies(ok); got[101].Body != "Renamed it, see `a; b`." || !got[101].Resolve || got[102].Resolve {
		t.Fatalf("round replies %+v", got)
	}
	// Outside a review round there are no threads to answer.
	ci := threadLane()
	ci.FollowRound = RoundCI
	if rj := ThreadRepliesReject(ci); rj.Feedback != "" {
		t.Fatalf("CI round rejected: %q", rj.Feedback)
	}
}

// ReplyThread posts in the thread, and ResolveThread resolves the thread
// starting at the comment, leaving a resolved one alone.
func TestGHReplyAndResolveThread(t *testing.T) {
	gh, log, script := scriptedGH(t, "agent-kernel")
	ctx, dir := t.Context(), t.TempDir()
	const url = "https://github.com/venkata91/agent-kernel/pull/211"
	script.set("api POST repos/venkata91/agent-kernel/pulls/211/comments/101/replies", `{"id": 9}`)
	if err := gh.ReplyThread(ctx, dir, url, 101, "Renamed it."); err != nil {
		t.Fatal(err)
	}
	script.set("api graphql", `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false},
"nodes":[{"id":"T_a","isResolved":false,"comments":{"nodes":[{"databaseId":101}]}},
{"id":"T_b","isResolved":true,"comments":{"nodes":[{"databaseId":102}]}}]}}}}}`)
	if err := gh.ResolveThread(ctx, dir, url, 101); err != nil {
		t.Fatal(err)
	}
	if err := gh.ResolveThread(ctx, dir, url, 102); err != nil {
		t.Fatal(err)
	}
	if err := gh.ResolveThread(ctx, dir, url, 555); err == nil {
		t.Fatal("resolved a thread that isn't there")
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	calls := string(b)
	if !strings.Contains(calls, "pulls/211/comments/101/replies -f body=Renamed it.") ||
		strings.Count(calls, "resolveReviewThread") != 1 || !strings.Contains(calls, "id=T_a") ||
		strings.Contains(calls, "id=T_b") {
		t.Fatalf("calls:\n%s", calls)
	}
}
