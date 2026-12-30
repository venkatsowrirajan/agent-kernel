package supervisor

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// currentRun checks the event's token again at consume time: the run may
// have ended or been replaced since the event was written.
func (sv *Supervisor) currentRun(ev *store.Event) (*store.Lane, *store.Run, error) {
	r, err := store.GetRunByToken(sv.S.DB, ev.Token)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, reject("stale: unknown token")
	}
	if err != nil {
		return nil, nil, err
	}
	l, err := store.GetLane(sv.S.DB, r.LaneID)
	if err != nil {
		return nil, nil, err
	}
	if r.ID != ev.RunID || r.Phase == store.PhaseExited || l.CurrentRunID != r.ID || l.State != string(lane.Running) {
		return nil, nil, reject("stale: run %d is no longer the live run of lane %s", r.ID, l.ID)
	}
	return l, r, nil
}

func (sv *Supervisor) handleWorker(ev *store.Event) (outcome, error) {
	if ev.Type == "worker."+worker.Remember || ev.Type == "worker."+worker.RulingTool {
		// The run was live when the note or ruling was sent. A complete
		// sent with it may be consumed first, and it still stands.
		r, err := store.GetRunByToken(sv.S.DB, ev.Token)
		if errors.Is(err, store.ErrNotFound) || err == nil && r.ID != ev.RunID {
			return outcome{}, reject("stale: unknown token")
		}
		if err != nil {
			return outcome{}, err
		}
		l, err := store.GetLane(sv.S.DB, r.LaneID)
		if err != nil {
			return outcome{}, err
		}
		if ev.Type == "worker."+worker.RulingTool {
			return sv.handleRuling(ev, l, r)
		}
		return sv.handleRemember(ev, l, r)
	}
	l, r, err := sv.currentRun(ev)
	if err != nil {
		return outcome{}, err
	}
	if ev.Type == "worker."+worker.Read {
		var p struct {
			Through int `json:"through"`
		}
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return outcome{}, reject("bad payload: %v", err)
		}
		return outcome{fmt.Sprintf("messages through %d read", p.Through), func(tx *sql.Tx) error {
			n, err := store.AckMessages(tx, sv.now(), l.ID, p.Through)
			if err != nil || n == 0 {
				return err
			}
			return sv.audit(tx, l, r.ID, ev.ID, "messages_read", fmt.Sprintf("through %d", p.Through))
		}}, nil
	}
	var d worker.Declaration
	if l.Pack == lane.KindReview && ev.Type == "worker."+worker.Complete {
		var err error
		d, err = worker.ParseReview(ev.Payload, l.Severities)
		if err != nil {
			d = worker.Declaration{Kind: worker.Complete, Verdict: "invalid", Note: "malformed review verdict: " + err.Error()}
		}
	} else if err := json.Unmarshal(ev.Payload, &d); err != nil {
		return outcome{}, reject("bad payload: %v", err)
	}
	if err := worker.ValidateThreadOutcomes(l, d); err != nil {
		return outcome{}, reject("%v", err)
	}
	kind := strings.TrimPrefix(ev.Type, "worker.")
	le := lane.Event(kind)
	report := kind == worker.Complete && !sv.appOf(l).Profile(l).Finish
	if report {
		le = lane.Report
	}

	if kind == worker.Progress {
		return outcome{"ok", func(tx *sql.Tx) error {
			// A report shows the worker is still at it, so the nudge cap
			// starts over: it bounds one idle stretch, not the whole run.
			// Hooks and screen activity don't reset it.
			r.LastActivityAt, r.Nudges = ev.CreatedAt, 0
			if d.WaitMinutes > 0 {
				r.WaitUntil, r.WaitReason = ev.CreatedAt+int64(d.WaitMinutes)*60, d.Note
			}
			if err := store.SaveRun(tx, r); err != nil {
				return err
			}
			return sv.move(tx, l, le, lane.Worker, ev.ID, r.ID, d.Note)
		}}, nil
	}
	if _, err := lane.Next(lane.State(l.State), le, lane.Worker); err != nil {
		return outcome{}, reject("%v", err)
	}
	var key string
	if kind == worker.Complete && len(d.MemoryUsed) > 0 {
		key = sv.repoKey(l)
	}
	judge := kind == worker.NeedsDecision && sv.judging(l) && l.FollowRound == ""
	// Every other declaration ends the run. Stop the session first; the
	// worktree stays.
	if err := sv.adapterOf(r).Exit(handleOf(r), sv.cfg.ExitTimeout); err != nil {
		return outcome{}, err
	}
	// A worker that stops mid-rebase parks its lane with HEAD detached. The
	// captain answering it should know, in the kernel's words and apart from
	// the worker's, whether the next run picks the rebase up.
	var parkNote string
	if (kind == worker.NeedsDecision || kind == worker.Blocked) && l.Pack == lane.KindDev && l.Worktree != "" {
		parkNote = devlane.ParkNote(sv.runCtx(), devlane.LaneWorktree(l), l.Branch)
	}
	return outcome{"run ended: " + kind, func(tx *sql.Tx) error {
		if len(d.ThreadOutcomes) > 0 {
			seen := devlane.DecodeFollowSeen(l.FollowSeen)
			if seen.RoundHead == "" {
				var err error
				if seen.RoundHead, err = DeliveredHead(tx, l.ID); err != nil {
					return err
				}
			}
			seen.Outcomes = d.ThreadOutcomes
			l.FollowSeen = seen.Encode()
		}
		// A worker declaration proves the harness took a prompt even if its
		// best-effort busy hook was dropped.
		r.LastActivityAt = ev.CreatedAt
		if err := sv.endRun(tx, r, "worker reported "+kind); err != nil {
			return err
		}
		if kind == worker.Complete {
			if err := sv.reinforce(tx, l, r, ev.ID, key, d.MemoryUsed); err != nil {
				return err
			}
		}
		detail := d.Note
		switch kind {
		case worker.NeedsDecision:
			detail = d.Question
			for _, o := range d.ThreadOutcomes {
				if o.Action == "decision" {
					d.Question += fmt.Sprintf("\n\nThread %s: %s\nOptions: %s\nRecommendation: %s",
						o.Thread, o.Question, strings.Join(o.Options, " | "), o.Recommendation)
				}
			}
			q := &store.Decision{LaneID: l.ID, RunID: r.ID, Question: d.Question, Options: d.Options,
				Recommendation: d.Recommendation, CreatedAt: sv.now(), KernelNote: parkNote}
			if err := store.InsertDecision(tx, q); err != nil {
				return err
			}
			if judge {
				if sv.modelTiers(l, ClassWorkerQuestion) {
					// Rule 9: the question waits for the judge, until its deadline at the latest.
					if err := store.HoldDecision(tx, q.ID, sv.now()+DecideDeadline); err != nil {
						return err
					}
				}
				if err := sv.raiseDecision(tx, l, r.ID, ClassWorkerQuestion, "", strconv.FormatInt(q.ID, 10)); err != nil {
					return err
				}
			}
		case worker.Blocked, worker.Fail:
			l.OutcomeReason = d.Note
			if parkNote != "" {
				if err := sv.audit(tx, l, r.ID, ev.ID, "worktree", parkNote); err != nil {
					return err
				}
			}
		case worker.Complete:
			if report {
				// Nothing to verify or deliver: the findings are the result.
				l.Report, l.Feedback, l.Verdict, l.Findings = d.Note, "", d.Verdict, d.Findings
				if d.Judgement != nil {
					b, err := json.Marshal(d.Judgement)
					if err != nil {
						return err
					}
					l.Report, l.Verdict = string(b), d.Judgement.Action
					detail = d.Judgement.Action + ": " + d.Judgement.Reason
				}
				if d.Verdict != "" {
					detail = d.Verdict + ": " + d.Note
				}
				if err := sv.queueReviewLog(tx, l, r.ID, ev.ID, d.Note); err != nil {
					return err
				}
				if l.Pack == lane.KindReport && l.PR > 0 {
					if err := sv.recordPRVerdict(tx, l, r.ID, ev.ID, d.Note); err != nil {
						return err
					}
					if err := sv.draftReview(tx, l); err != nil {
						return err
					}
				}
				break
			}
			l.Summary = d.Note
			l.SizeGate.Seam = d.Seam
			l.ReviewCycle.Optional = nil
			// A rewrite of the description needs a fresh review even when
			// the commit has not changed.
			if d.PRTitle != nil || d.PRBody != nil {
				l.ReviewedHead = ""
				l.PRTitle, l.PRBody = d.PRTitle, d.PRBody
			}
			if err := sv.sideFindings(tx, l, r, d.SideFindings); err != nil {
				return err
			}
			if _, _, err := store.InsertEvent(tx, sv.now(), store.NewEvent{Source: "kernel", Type: "kernel.deliver",
				LaneID: l.ID, RunID: r.ID, DedupKey: fmt.Sprintf("deliver:%s:%d", l.ID, r.ID),
				Payload: deliverPayload{NoChange: d.NoChange, Summary: d.Note}}); err != nil {
				return err
			}
		}
		return sv.move(tx, l, le, lane.Worker, ev.ID, r.ID, detail)
	}}, nil
}

func (sv *Supervisor) handleHook(ev *store.Event) (outcome, error) {
	l, r, err := sv.currentRun(ev)
	if err != nil {
		return outcome{}, err
	}
	var p struct {
		Event  string `json:"event"`
		Detail string `json:"detail"`
	}
	json.Unmarshal(ev.Payload, &p)
	kind := strings.TrimPrefix(ev.Type, "hook.")
	switch kind {
	case adapter.HookFatal:
		// Nudges and relaunches cannot fix this (a missing login, say), so
		// stop the session and fail the lane; retry after fixing the cause.
		sv.captureExit(r)
		if err := sv.adapterOf(r).Exit(handleOf(r), sv.cfg.ExitTimeout); err != nil {
			return outcome{}, err
		}
		cause := p.Detail
		if cause == "" {
			cause = "harness failed (" + p.Event + ")"
		}
		r.LastHook, r.LastHookAt, r.LastHookEvent = p.Event, ev.CreatedAt, ev.ID
		return outcome{"failed: " + cause, func(tx *sql.Tx) error {
			if err := sv.endRun(tx, r, cause); err != nil {
				return err
			}
			l.OutcomeReason = cause
			return sv.move(tx, l, lane.HarnessFailed, lane.Kernel, ev.ID, r.ID, cause)
		}}, nil
	case adapter.HookBusy, adapter.HookActivity:
		r.Busy, r.LastActivityAt = adapter.HookBusy, ev.CreatedAt
	case adapter.HookIdle, adapter.HookExiting:
		r.Busy = kind
	default:
		return outcome{}, reject("unknown hook %q", kind)
	}
	// Any later hook changes LastHookEvent, which voids pending idle checks.
	r.LastHook, r.LastHookAt, r.LastHookEvent = p.Event, ev.CreatedAt, ev.ID
	return outcome{"ok", func(tx *sql.Tx) error {
		if err := store.SaveRun(tx, r); err != nil {
			return err
		}
		if kind == adapter.HookIdle {
			after := sv.cfg.IdleAfter
			if sv.appOf(l).Profile(l).QuickNudge && r.Nudges == 0 {
				// Claude Code sends a judge's prompt before its ak MCP server
				// connects, so the first turn often ends with the answer as
				// text and no tool to give it with. A quick nudge gets a turn
				// that has them; later nudges keep the full wait, for a server
				// slow to connect.
				after = sv.cfg.JudgeIdleAfter
			}
			return sv.armIdle(tx, r, ev.ID, ev.CreatedAt+after, "")
		}
		return nil
	}}, nil
}

// deliverPayload carries a worker's no_change claim to kernel.deliver.
type deliverPayload struct {
	NoChange bool   `json:"no_change,omitempty"`
	Summary  string `json:"summary,omitempty"`
}
