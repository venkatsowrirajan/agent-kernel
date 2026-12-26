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
	OwesForge    = "forge"
	OwesNobody   = "nobody"
	NoSupervisor = "nobody until a supervisor runs"
)

// Owe names who owes a lane's next move, with a short reason in kernel words.
type Owe struct{ Who, Why string }

// The merge wording on a lane with a merge_ready item, as the user decided
// (f) and (h): name the merge only when the card shows the recommendation,
// and never call a PR ready to merge on green CI alone.
const (
	WhyMergeRecommended = "PR ready to merge"
	WhyMergeFacts       = "PR green, see the merge facts"
	WhyMergeNoReview    = "PR green, no PR review on this head"
)

// mergeWhy picks the merge wording. recommended is an open merge_recs row
// with every fact holding on this render, and reviewed a clean PR review on
// the head. Neither is stored before phases R1 and 7b, so both are false.
func mergeWhy(recommended, reviewed bool) string {
	switch {
	case recommended:
		return WhyMergeRecommended
	case reviewed:
		return WhyMergeFacts
	}
	return WhyMergeNoReview
}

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

// Owes names who owes v's next move, first match wins. It reads v's own
// attention items, since merge_ready comes from verdicts and PR reads, not the
// lane row. leaderUp is whether a supervisor runs, and prState the state in
// the lane's latest PR read, "" for none.
func Owes(v *supervisor.LaneView, items []supervisor.AttentionItem, leaderUp bool, now int64, prState string) Owe {
	for _, it := range items {
		mine := it.Lane != nil && it.Lane.ID == v.ID || it.Event != nil && it.Event.LaneID == v.ID
		switch {
		case !mine:
		// A dead event the lane doesn't wait on leaves its usual party, (i).
		case it.Kind == supervisor.AttnDead && supervisor.Stalls(v, it.Event):
			return Owe{OwesYou, deadWhy(it.Event.Type)}
		case it.Kind == supervisor.AttnMergeReady:
			return Owe{OwesYou, mergeWhy(false, false)}
		}
	}
	if len(v.Questions) > 0 {
		if v.Questions[0].HeldUntil > now {
			return gate(Owe{OwesKernel, "waiting on the judge"}, leaderUp)
		}
		return Owe{OwesYou, "open question"}
	}
	return gate(owes(v, now, prState), leaderUp)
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
			return Owe{OwesWorker, fmt.Sprintf("declared wait, %s left", ago(r.WaitUntil-now))}
		} else if r != nil && (r.Busy == adapter.HookBusy || r.Busy == adapter.HookActivity) &&
			!strings.HasPrefix(v.Activity, "busy-stale") {
			return Owe{OwesWorker, fmt.Sprintf("busy · hook %s ago", ago(now-r.LastHookAt))}
		}
		why := "nudge or park as stale next"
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

// ago is a duration in seconds as "6s", "12m" or "1h 10m".
func ago(d int64) string {
	switch {
	case d < 0:
		d = 0
		fallthrough
	case d < 60:
		return fmt.Sprintf("%ds", d)
	case d < 3600:
		return fmt.Sprintf("%dm", d/60)
	case d < 86400:
		if m := d % 3600 / 60; m > 0 {
			return fmt.Sprintf("%dh %dm", d/3600, m)
		}
		return fmt.Sprintf("%dh", d/3600)
	}
	return fmt.Sprintf("%dd", d/86400)
}
