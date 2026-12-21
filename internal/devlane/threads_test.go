package devlane

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestThreadAPIRateLimits(t *testing.T) {
	for _, message := range []string{"API rate limit exceeded (HTTP 403)", "HTTP 429", "permission denied"} {
		t.Run(message, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "gh")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' '"+message+"' >&2\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			g := GH{Bin: bin}
			url := "https://github.example/o/r/pull/12"
			for name, call := range map[string]func() error{
				"threads": func() error { _, err := g.ReviewThreads(t.Context(), dir, url); return err },
				"thread":  func() error { _, err := g.ReviewThread(t.Context(), dir, url, "thread-1"); return err },
				"reply":   func() error { return g.ReplyThread(t.Context(), dir, url, "thread-1", "Already handled.") },
				"resolve": func() error { return g.ResolveThread(t.Context(), dir, url, "thread-1") },
			} {
				t.Run(name, func(t *testing.T) {
					err := call()
					if err == nil || !strings.Contains(err.Error(), message) ||
						errors.Is(err, ErrRateLimited) != (message != "permission denied") {
						t.Fatalf("incorrect thread API error classification: %v", err)
					}
				})
			}
		})
	}
}

func TestReviewThreadPagesAndEditedCommentTokens(t *testing.T) {
	gh, log := fakeGH(t, map[string]string{
		`.data.repository.pullRequest.reviewThreads`: `{"nodes":[{"id":"thread-1","path":"a.go","line":3,"isResolved":false,
"comments":{"pageInfo":{"hasNextPage":false},"nodes":[{"id":"c1","body":"missing guard","updatedAt":"2026-01-01","author":{"login":"reviewer"}}]}}]}
{"nodes":[{"id":"thread-2","isResolved":true,"comments":{"nodes":[]}}]}`,
	})
	threads, err := gh.ReviewThreads(t.Context(), t.TempDir(), "https://github.example/o/r/pull/12")
	if err != nil || len(threads) != 2 || threads[0].Comments[0].Author != "reviewer" || !threads[1].Resolved {
		t.Fatalf("threads %+v: %v", threads, err)
	}
	before := threads[0].Token()
	threads[0].Comments[0].UpdatedAt = "2026-01-02"
	if threads[0].Token() == before {
		t.Fatal("edited comment retained its old event token")
	}
	b, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(b), "--hostname github.example graphql --paginate") {
		t.Fatalf("wrong host or missing pagination: %s: %v", b, err)
	}
}

func TestReviewThreadsRefusesIncompleteConversation(t *testing.T) {
	gh, _ := fakeGH(t, map[string]string{
		`.data.repository.pullRequest.reviewThreads`: `{"nodes":[{"id":"thread-1",
"comments":{"pageInfo":{"hasNextPage":true},"nodes":[]}}]}`,
	})
	if _, err := gh.ReviewThreads(t.Context(), t.TempDir(), "https://github.com/o/r/pull/1"); err == nil {
		t.Fatal("accepted incomplete thread evidence")
	}
}

func TestReviewThreadReadsOnlyTheOwnedConversation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  string
		state string
	}{
		{"owned", `{"id":"thread-1","path":"a.go","line":3,"pullRequest":{"number":12,"state":"OPEN","repository":{"nameWithOwner":"o/r"}},
"comments":{"nodes":[{"id":"c1","body":"missing guard","author":{"login":"reviewer"}}]}}`, "OPEN"},
		{"closed", `{"id":"thread-1","pullRequest":{"number":12,"state":"CLOSED","repository":{"nameWithOwner":"o/r"}}}`, "CLOSED"},
		{"merged", `{"id":"thread-1","pullRequest":{"number":12,"state":"MERGED","repository":{"nameWithOwner":"o/r"}}}`, "MERGED"},
		{"missing state", `{"id":"thread-1","pullRequest":{"number":12,"repository":{"nameWithOwner":"o/r"}}}`, ""},
		{"missing", `null`, ""},
		{"foreign PR", `{"id":"thread-1","pullRequest":{"number":13,"state":"OPEN","repository":{"nameWithOwner":"o/r"}}}`, ""},
		{"foreign repo", `{"id":"thread-1","pullRequest":{"number":12,"state":"OPEN","repository":{"nameWithOwner":"o/other"}}}`, ""},
		{"incomplete", `{"id":"thread-1","pullRequest":{"number":12,"state":"OPEN","repository":{"nameWithOwner":"o/r"}},
"comments":{"pageInfo":{"hasNextPage":true}}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh, log := fakeGH(t, map[string]string{".data.node": tc.body})
			thread, err := gh.ReviewThread(t.Context(), t.TempDir(), "https://github.example/o/r/pull/12", "thread-1")
			if (err == nil) != (tc.state != "") {
				t.Fatalf("owned complete conversation state=%q: %+v: %v", tc.state, thread, err)
			}
			if tc.state != "" && (thread.ID != "thread-1" || thread.PRState != tc.state) {
				t.Fatalf("wrong thread or PR state: %+v", thread)
			}
			if tc.name == "owned" && (len(thread.Comments) != 1 || thread.Comments[0].Author != "reviewer") {
				t.Fatalf("incomplete conversation: %+v", thread)
			}
			b, err := os.ReadFile(log)
			if err != nil || !strings.Contains(string(b), "node(id:$thread)") || !strings.Contains(string(b), "number state repository") ||
				strings.Contains(string(b), "reviewThreads(") || !strings.Contains(string(b), "--hostname github.example") {
				t.Fatalf("read was not targeted at this host's thread: %s: %v", b, err)
			}
		})
	}
}

func TestFindThreadsIncludesAccountOwnerComments(t *testing.T) {
	st := &PRStatus{Threads: []PRThread{
		{ID: "owner-comment", Comments: []ThreadComment{{ID: "c1", Author: "owner", Body: "Please add this guard."}}},
		{ID: "kernel-reply", Comments: []ThreadComment{{ID: "c2", Author: "owner",
			Body: FollowReply("l123456", 1, "Fixed.", "", nil)}}},
	}}
	got := FindThreads(st, FollowSeen{}, "owner", 30, 1000, 0)
	if len(got) != 1 || got[0].ID != "owner-comment" {
		t.Fatalf("ordinary account-owner comment lost or kernel reply repeated: %+v", got)
	}
}

func TestThreadMutationsRequireConfirmedOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{"posted", `{"data":{"addPullRequestReviewThreadReply":{"comment":{"id":"reply-1"}}}}`, true},
		{"resolved", `{"data":{"resolveReviewThread":{"thread":{"id":"thread-1","isResolved":true}}}}`, true},
		{"not resolved", `{"data":{"resolveReviewThread":{"thread":{"id":"thread-1","isResolved":false}}}}`, false},
		{"missing outcome", `{"data":{}}`, false},
		{"forge error", `{"data":null,"errors":[{"message":"denied"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh, _ := fakeGH(t, map[string]string{"thread=thread-1": tc.body, "body=reply": tc.body})
			var err error
			if tc.name == "posted" {
				err = gh.ReplyThread(t.Context(), t.TempDir(), "https://github.example/o/r/pull/12", "thread-1", "reply")
			} else {
				err = gh.ResolveThread(t.Context(), t.TempDir(), "https://github.example/o/r/pull/12", "thread-1")
			}
			if (err == nil) != tc.ok {
				t.Fatalf("confirmed=%v: %v", tc.ok, err)
			}
		})
	}
}
