package bearings

import (
	"errors"
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// projectCalls puts the attention items into Your call. repo, when set,
// keeps a memory_budget or memory_docs item only for the user's notes, that repo's, or a
// workspace's that scope keeps. A read scoped to a workspace leaves out
// another workspace's.
func projectCalls(q store.Q, b *Report, views []supervisor.LaneView, ready map[string]bool, repo string,
	scope memoryScope) error {
	items, _, err := supervisor.AttentionFrom(q, views, b.Now, -1)
	if err != nil {
		return err
	}
	for _, a := range items {
		if o := a.Memory; o != nil {
			if scope.shows(o.Scope, o.WorkspaceID) && (repo == "" || scope.keeps(o.Scope, o.Repo, repo, o.WorkspaceID)) {
				b.YourCall = append(b.YourCall, budgetItem(a))
			}
			continue
		}
		if mv := a.Moves; mv != nil {
			if scope.shows(memory.Repo, 0) && (repo == "" || scope.keeps(memory.Repo, mv.Repo, repo, 0)) {
				b.YourCall = append(b.YourCall, movesItem(a))
			}
			continue
		}
		v := a.Lane
		if v == nil || a.Kind == supervisor.AttnDead && v.State == string(lane.Closed) {
			continue
		}
		// Bearings computes readiness from the stored head and review settings,
		// not an older attention-feed verdict about that PR.
		if a.Kind == supervisor.AttnMergeReady || a.Kind == supervisor.AttnReview && ready[v.ID] {
			continue
		}
		it := baseItem(&v.Lane)
		n := a.Note()
		it.Kind, it.Text, it.WorkerWords = a.Kind, n.Text, n.WorkerWords
		it.At = v.UpdatedAt
		it.Options = []string{"show_lane", "leave open"}
		it.Recommendation = "Inspect the lane before deciding what to do next."
		if it.PR, _, err = prRead(q, &v.Lane, b.Now); err != nil {
			return err
		}
		switch a.Kind {
		case supervisor.AttnQuestion:
			if len(v.Questions) > 0 {
				d := v.Questions[0]
				it.Decision, it.At = d.ID, d.CreatedAt
				it.Options, it.Recommendation = d.Options, d.Recommendation
				it.WorkerAdvice = d.Asker != store.AskerKernel
			}
		case supervisor.AttnFailed:
			it.Options = []string{"retry_lane", "leave stopped"}
			it.Recommendation = "Inspect the failure and fix its cause before retrying."
		case supervisor.AttnBlocked, supervisor.AttnStale, supervisor.AttnPaused, supervisor.AttnFollow:
			it.Options = []string{"resume_lane", "leave parked"}
			it.Recommendation = "Inspect the reason before resuming."
		case supervisor.AttnSilent:
			it.Recommendation = "Inspect the worker's activity and any surviving processes before restarting it."
		case supervisor.AttnUnread:
			it.Recommendation = "Check whether the worker received the instructions before steering it again."
		case supervisor.AttnDead:
			it.Event, it.At = a.Event.ID, a.Event.DoneAt
			it.Options = []string{"redrive_event", "leave dead"}
			it.Recommendation = "Fix the event's cause before redriving it."
		case supervisor.AttnReport:
			if v.PR > 0 {
				sv, err := store.LanePRVerdict(q, v.ID)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					return err
				}
				it.Verdict = verdictOf(sv)
			}
			it.Options = []string{"show_lane", "cleanup_lane", "leave open"}
			it.Recommendation = "Read the findings, then clean up when finished with them."
		case supervisor.AttnVerdictRejected:
			it.Options = []string{"submit_task", "cleanup_lane", "leave open"}
			it.Recommendation = "Review the PR's head again: the kernel rejected this review's verdict block, so no typed verdict gates the merge."
		case supervisor.AttnUnreviewedHead:
			it.Options = []string{"submit_task", "leave unreviewed"}
			it.Recommendation = "Review the PR's current head with a report lane before deciding on it."
		case supervisor.AttnReviewUnacted:
			// The item's lane is the PR's, which stays open: cleanup is for
			// the review lane its text names.
			it.Options = []string{"show_lane", "leave open"}
			it.Recommendation = "Read the findings on the review lane the text names, act on them or review again, " +
				"then clean up that review lane."
		}
		b.YourCall = append(b.YourCall, it)
	}
	for _, v := range views {
		if v.ReviewOf != "" || v.JudgeOf != "" || v.State == string(lane.Closed) {
			continue
		}
		for _, d := range v.Questions {
			if d.HeldUntil > b.Now {
				it := baseItem(&v.Lane)
				it.Kind, it.Blocker, it.At = "queued", "judge", d.CreatedAt
				it.Text = fmt.Sprintf("waiting for the kernel's judge for up to %s", age(d.HeldUntil-b.Now))
				b.Next = append(b.Next, it)
			}
		}
	}
	return nil
}

// budgetItem is a memory_budget item, which has no lane: a memory scope over
// its budget. Repo is the repo key for a repo's notes, "" for the user's.
func budgetItem(a supervisor.AttentionItem) Item {
	o := a.Memory
	next, first := supervisor.MemoryNextFor(o), "revise_memory"
	if o.Compactable() {
		first = "compact_memory"
	}
	return Item{Repo: o.Repo, RepoURL: repoURL(o.Repo), Workspace: o.Workspace, Title: "Memory over budget", Kind: a.Kind,
		Text:           a.Note().Text,
		Options:        []string{first, "forget_memory", "leave open"},
		Recommendation: strings.ToUpper(next[:1]) + next[1:]}
}

// movesItem is a memory_docs item, which has no lane: a repo's confirmed
// test notes due one docs lane. Repo is the repo key.
func movesItem(a supervisor.AttentionItem) Item {
	next := supervisor.MovesNext(a.Moves)
	return Item{Repo: a.Moves.Repo, RepoURL: repoURL(a.Moves.Repo), Title: "Test notes due a docs lane", Kind: a.Kind,
		Text: a.Note().Text, Options: []string{"submit_task", "leave open"},
		Recommendation: strings.ToUpper(next[:1]) + next[1:]}
}
