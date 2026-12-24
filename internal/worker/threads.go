package worker

import (
	"errors"
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func ValidateThreadOutcomes(l *store.Lane, d Declaration) error {
	if len(d.ThreadOutcomes) > 0 && d.Kind != Complete && d.Kind != NeedsDecision {
		return errors.New("thread_outcomes belongs on complete or needs_decision")
	}
	if d.Kind != Complete && d.Kind != NeedsDecision {
		return nil
	}
	seen := devlane.DecodeFollowSeen(l.FollowSeen)
	threads := map[string]bool{}
	if seen.Pending != nil {
		for _, t := range seen.Pending.Threads {
			threads[t.ID] = false
		}
	}
	// Replies post under the user's account, so they pass the PR
	// description's checks. A one-line reply may restate the summary.
	gate := *l
	gate.Summary = ""
	decisions := 0
	for _, o := range d.ThreadOutcomes {
		done, ok := threads[o.Thread]
		if !ok || done {
			return fmt.Errorf("thread %q is not in this round or was classified twice", o.Thread)
		}
		threads[o.Thread] = true
		switch o.Action {
		case "fix", "no_change":
			if strings.TrimSpace(o.Reply) == "" || len(o.Reply) > 2000 {
				return fmt.Errorf("thread %s needs a reply of 1..2000 bytes", o.Thread)
			}
			if reasons := devlane.ReplyReasons(&gate, "thread "+o.Thread+" reply", o.Reply); len(reasons) > 0 {
				hint := ""
				if strings.Contains(strings.Join(reasons, "\n"), "branch name") {
					// A path like cmd/ak/main.go reads as an ak/ branch.
					hint = " If it names a file path, put the path in backticks."
				}
				return fmt.Errorf("reply check failed:\n- %s\nRewrite the reply, then report again.%s", strings.Join(reasons, "\n- "), hint)
			}
			if o.Action == "fix" && d.NoChange {
				return errors.New("a fix needs committed changes, not no_change")
			}
		case "decision":
			decisions++
			if d.Kind != NeedsDecision || strings.TrimSpace(o.Question) == "" ||
				len(o.Options) < 2 || strings.TrimSpace(o.Recommendation) == "" || o.Reply != "" {
				return errors.New("a decision needs needs_decision, a question with options and a recommendation, and no reply")
			}
		default:
			return fmt.Errorf("thread %s action must be fix, no_change or decision", o.Thread)
		}
	}
	for id, done := range threads {
		if !done {
			return fmt.Errorf("classify thread %s in thread_outcomes before reporting", id)
		}
	}
	if len(threads) > 0 && d.Kind == NeedsDecision && decisions == 0 {
		return errors.New("needs_decision must identify the decision thread")
	}
	return nil
}
