package worker

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Thread replies post under the user's account, so they get the PR
// description's writing and internal-content checks.
func TestThreadRepliesPassDescriptionGate(t *testing.T) {
	seen := devlane.FollowSeen{Pending: &devlane.FollowFound{Threads: []devlane.PRThread{{ID: "thread-1"}}}}
	l := &store.Lane{ID: "l1a2b3c", Branch: "ak/l1a2b3c", Worktree: "/tmp/wt/l1a2b3c", FollowSeen: seen.Encode(),
		Summary: "Done with the rename",
		Task:    "rename the greeting helper and keep every caller of the old name working until the next release ships"}
	for _, c := range []struct{ reply, want string }{
		{"Renamed the helper and kept the old name as an alias.", ""},
		{"Renamed it \u2014 the alias stays.", "em-dash"},
		{"Renamed it; the alias stays.", "semicolon in prose"},
		{"Renamed it in `a; b` code.", ""},
		{"Fixed in l1a2b3c.", "internal lane ID"},
		{"Pushed to ak/l1a2b3c.", "internal branch name"},
		{"Updated cmd/ak/main.go.", "put the path in backticks"},
		{"Updated `cmd/ak/main.go`.", ""},
		{"See /tmp/wt/l1a2b3c/hello.go.", "worktree path"},
		{"Committed 0123abc on the branch.", "status-note phrasing"},
		{"Kept every caller of the old name working until the next release ships as asked.", "copied task text"},
		// A one-line reply may say what the summary says.
		{"Done with the rename", ""},
	} {
		for _, action := range []string{"fix", "no_change"} {
			d := Declaration{Kind: Complete, Note: "done with the rename",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: action, Reply: c.reply}}}
			err := ValidateThreadOutcomes(l, d)
			if c.want == "" && err != nil {
				t.Errorf("%s %q: %v", action, c.reply, err)
			}
			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("%s %q: got %v, want %q", action, c.reply, err, c.want)
			}
		}
	}
}

// An adopted PR keeps the user's own branch name, often a plain word, so a
// reply that uses the word is fine. Kernel ak/ branches are still refused.
func TestAdoptedReplyMayUseBranchWord(t *testing.T) {
	seen := devlane.FollowSeen{Adopted: true,
		Pending: &devlane.FollowFound{Threads: []devlane.PRThread{{ID: "thread-1"}}}}
	l := &store.Lane{ID: "l1a2b3c", Branch: "test", FollowSeen: seen.Encode()}
	for reply, want := range map[string]string{
		"Added a test for the empty input.": "",
		"Pushed to ak/l9f8e7d.":             "internal branch name",
	} {
		d := Declaration{Kind: Complete, Note: "Added the test",
			ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "fix", Reply: reply}}}
		err := ValidateThreadOutcomes(l, d)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: got %v, want %q", reply, err, want)
		}
	}
}

// A lane that isn't adopted matches its branch as a whole name only, so
// the branch can't hide in a reply but a longer word containing it is fine.
func TestReplyMatchesBranchAsWholeName(t *testing.T) {
	seen := devlane.FollowSeen{Pending: &devlane.FollowFound{Threads: []devlane.PRThread{{ID: "thread-1"}}}}
	l := &store.Lane{ID: "l1a2b3c", Branch: "fix-empty", FollowSeen: seen.Encode()}
	for reply, want := range map[string]string{
		"Pushed fix-empty with the guard.":      "internal branch name",
		"Pushed to fix-empty.":                  "internal branch name",
		"Added a fix-empty-input test.":         "",
		"Added a fix for the empty input case.": "",
	} {
		d := Declaration{Kind: Complete, Note: "Added the guard",
			ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "fix", Reply: reply}}}
		err := ValidateThreadOutcomes(l, d)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: got %v, want %q", reply, err, want)
		}
	}
}
