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

// Owes names who owes v's next move, first match wins. It reads v's own
// attention items, since merge_ready comes from verdicts and PR reads, not the
// lane row. leaderUp is whether a supervisor runs.
func Owes(v *supervisor.LaneView, items []supervisor.AttentionItem, leaderUp bool) Owe {
	s := lane.State(v.State)
	for _, it := range items {
		mine := it.Lane != nil && it.Lane.ID == v.ID || it.Event != nil && it.Event.LaneID == v.ID
		switch {
		case !mine:
		case it.Kind == supervisor.AttnDead:
			return Owe{OwesYou, fmt.Sprintf("event %d went dead and waits for a redrive", it.Event.ID)}
		// A followed lane never gets merge_ready: the kernel still acts on its PR.
		case it.Kind == supervisor.AttnMergeReady && s != lane.Following:
			return Owe{OwesYou, "the PR is green and waits for you to merge it"}
		}
	}
	if len(v.Questions) > 0 {
		return Owe{OwesYou, fmt.Sprintf("question %d waits for your answer", v.Questions[0].ID)}
	}
	o := owes(v, s)
	if !leaderUp && (o.Who == OwesKernel || o.Who == OwesWorker) {
		return Owe{OwesNobody, NoSupervisor}
	}
	return o
}

func owes(v *supervisor.LaneView, s lane.State) Owe {
	switch s {
	case lane.Parked:
		return Owe{OwesYou, "parked: " + v.ParkedReason}
	case lane.Running:
		if r := v.Run; r != nil && strings.HasPrefix(v.Activity, "waiting ") {
			return Owe{OwesWorker, "the worker is in a declared wait"}
		} else if r != nil && (r.Busy == adapter.HookBusy || r.Busy == adapter.HookActivity) &&
			!strings.HasPrefix(v.Activity, "busy-stale") {
			return Owe{OwesWorker, "the worker is busy"}
		}
		return Owe{OwesKernel, "the kernel nudges the worker or parks it as stale"}
	case lane.Queued:
		return Owe{OwesKernel, "queued for a worker"}
	case lane.Verifying:
		return Owe{OwesKernel, "the kernel is verifying it"}
	case lane.Following:
		return Owe{OwesForge, "the kernel reads the PR until it merges or closes"}
	case lane.Done:
		return Owe{OwesYou, "done: review it, clean it up or discard it"}
	case lane.Failed, lane.Cancelled:
		return Owe{OwesYou, string(s) + ": retry or discard it"}
	}
	return Owe{OwesNobody, "closed"}
}
