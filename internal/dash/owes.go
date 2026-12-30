package dash

import (
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// Parties that can owe a lane's next move, and NoSupervisor, why the kernel's
// and worker's turns wait.
const (
	OwesYou      = "you"
	OwesWorker   = "worker"
	OwesKernel   = "kernel"
	OwesForge    = "GitHub"
	OwesNobody   = "nobody"
	NoSupervisor = "nobody until a supervisor runs"
)

// nudgeNext is the kernel's turn on a running lane that isn't busy, before
// what it sees of the run.
const nudgeNext = "nudge or park as stale next"

// Owe names who owes a lane's next move, with a short reason in kernel words.
type Owe struct{ Who, Why string }

// deadHolds says what a dead event holds up, by its type.
var deadHolds = map[string]string{
	"kernel.deliver":      "the delivery can't finish",
	"kernel.checked":      "the check result can't be applied",
	"kernel.reviewed":     "the review result can't be applied",
	"kernel.run_exited":   "the run's exit can't be handled",
	"timer.launch_grace":  "the launch check can't run",
	"timer.idle_check":    "the idle check can't run",
	"kernel.thread_reply": "a review-thread reply or resolve failed",
}

func deadWhy(typ string) string {
	if h, ok := deadHolds[typ]; ok {
		return "dead event: " + h
	}
	return "dead event: " + typ + " waits for a redrive"
}

// OweFacts is what Owes reads beside the lane row.
type OweFacts struct {
	Items []supervisor.AttentionItem // the snapshot's attention items
	// Blocking is the kind line of the lane's first card in the Blocking a
	// lane group, "" when it has none. Such a card always means you, so the
	// board's Blocked on you column and the owes line agree.
	Blocking string
	// Merge is the kind line of the lane's merge_ready card, "" for none. It
	// names the merge only when the card shows the recommendation, (h).
	Merge    string
	LeaderUp bool // whether a supervisor runs
	Now      int64
	PRState  string // the state in the lane's latest PR read, "" for none
}

// Owes names who owes v's next move, first match wins.
func Owes(v *supervisor.LaneView, f OweFacts) Owe {
	for _, it := range f.Items {
		// A dead event the lane doesn't wait on leaves its usual party, (i).
		if it.Kind == supervisor.AttnDead && it.Event.LaneID == v.ID && supervisor.Stalls(v, it.Event) {
			return Owe{OwesYou, deadWhy(it.Event.Type)}
		}
	}
	held := len(v.Questions) > 0 && v.Questions[0].HeldUntil > f.Now
	switch {
	case len(v.Questions) > 0 && !held:
		return Owe{OwesYou, "open question"}
	case f.Blocking != "":
		return Owe{OwesYou, strings.ToLower(f.Blocking[:1]) + f.Blocking[1:]}
	case f.Merge != "": // a followed lane's too, (f)
		return Owe{OwesYou, f.Merge}
	case held:
		return gate(Owe{OwesKernel, "waiting on the judge"}, f.LeaderUp)
	case v.State == string(lane.Following) && readsStopped(v, f.Items):
		// Nothing reads the PR, so GitHub can't move it on.
		return Owe{OwesYou, "PR not found, reads stopped"}
	}
	return gate(owes(v, f.Now, f.PRState), f.LeaderUp)
}

// readsStopped reports whether items hold v's pr_not_found card.
func readsStopped(v *supervisor.LaneView, items []supervisor.AttentionItem) bool {
	for _, it := range items {
		if it.Kind == supervisor.AttnPRNotFound && it.Lane != nil && it.Lane.ID == v.ID {
			return true
		}
	}
	return false
}

// gate reads the kernel's and worker's turns as nobody's with no supervisor.
func gate(o Owe, leaderUp bool) Owe {
	if !leaderUp && (o.Who == OwesKernel || o.Who == OwesWorker) {
		return Owe{OwesNobody, NoSupervisor}
	}
	return o
}

func owes(v *supervisor.LaneView, now int64, prState string) Owe {
	worktree := v.WorktreeState == "present"
	switch s := lane.State(v.State); s {
	case lane.Parked:
		switch v.ParkedReason {
		case lane.ReasonPaused:
			return Owe{OwesYou, "you paused it"}
		case lane.ReasonStale:
			return Owe{OwesYou, "parked as stale"}
		case lane.ReasonBlocked:
			return Owe{OwesYou, "parked, the worker reported it blocked"}
		case lane.ReasonFollow:
			return Owe{OwesYou, "parked, the kernel stopped acting on its PR"}
		}
		return Owe{OwesYou, "parked: " + v.ParkedReason}
	case lane.Running:
		r := v.Run
		if r != nil && r.WaitUntil > now {
			return Owe{OwesWorker, fmt.Sprintf("declared wait, %s left", ago(r.WaitUntil, now))}
		} else if r != nil && (r.Busy == adapter.HookBusy || r.Busy == adapter.HookActivity) &&
			!strings.HasPrefix(v.Activity, "busy-stale") {
			return Owe{OwesWorker, fmt.Sprintf("busy · hook %s ago", ago(now, r.LastHookAt))}
		}
		why := nudgeNext
		if v.Activity != "" {
			why += " · " + v.Activity
		}
		return Owe{OwesKernel, why}
	case lane.Queued:
		if v.Activity != "" {
			return Owe{OwesKernel, v.Activity}
		}
		return Owe{OwesKernel, "waiting for a worker slot"}
	case lane.Verifying:
		switch v.VerifyStep {
		case "review":
			return Owe{OwesKernel, "kernel review running"}
		case "judge":
			return Owe{OwesKernel, "waiting on the judge"}
		}
		return Owe{OwesKernel, "running checks"}
	case lane.Following:
		return Owe{OwesForge, "waiting on the PR's CI, reviews or merge"}
	case lane.Done:
		switch {
		case v.FollowEnd == "merged" || prState == "MERGED":
			return Owe{OwesYou, "done, PR read as merged"}
		case worktree:
			return Owe{OwesYou, "done, worktree still present"}
		}
		return Owe{OwesYou, "done"}
	case lane.Failed:
		lead, _ := supervisor.SplitWords(v.OutcomeReason, v.ReasonByWorker)
		if lead == "" {
			return Owe{OwesYou, "the worker failed it, retry or discard"}
		}
		return Owe{OwesYou, "the kernel stopped it: " + lead + ", retry or discard"}
	case lane.Cancelled:
		if worktree {
			return Owe{OwesYou, "you cancelled it, the worktree stays"}
		}
		return Owe{OwesYou, "you cancelled it"}
	}
	switch v.FollowEnd {
	case "merged":
		return Owe{OwesNobody, "closed after the merge"}
	case "closed":
		return Owe{OwesNobody, "closed, PR closed unmerged"}
	}
	return Owe{OwesNobody, "closed"}
}
