package supervisor

import (
	"errors"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

func TestPruneThreadRaisesMatchesCurrentAnswer(t *testing.T) {
	for _, kind := range []string{"kernel answer", "spoofed answer", "reviewer follow-up", "edited feedback", "different reply"} {
		t.Run(kind, func(t *testing.T) {
			thread := devlane.PRThread{ID: "thread-1", Comments: []devlane.ThreadComment{
				{ID: "review-1", Author: "reviewer", Body: "Keep the guard."},
				{ID: "reply-1", Author: "kernel-bot", Body: devlane.FollowReply("l123456", 1, "The guard exists.", "", nil)},
			}}
			reply := threadReply{Thread: thread.ID, Token: thread.WithoutReplies("kernel-bot").Token(),
				Body: thread.Comments[1].Body}
			if kind == "spoofed answer" {
				thread.Comments[1].Author = "someone-else"
			}
			if kind == "reviewer follow-up" {
				thread.Comments = append(thread.Comments, devlane.ThreadComment{
					ID: "review-2", Author: "reviewer", Body: "What about the other path?"})
			}
			if kind == "edited feedback" {
				thread.Comments[0].Body = "What about the other path?"
				thread.Comments[0].UpdatedAt = "2026-12-20T21:00:00Z"
			}
			if kind == "different reply" {
				thread.Comments[1].Body = devlane.FollowReply("l123456", 2, "A different answer.", "", nil)
			}
			token := thread.WithoutReplies("kernel-bot").Token()
			seen := devlane.FollowSeen{Raised: map[string]int64{token: 1000},
				ReminderAt: 1300, ReminderThreads: []string{thread.ID}}
			pruneThreadRaises(&devlane.PRStatus{Threads: []devlane.PRThread{thread}}, &seen, "kernel-bot", []threadReply{reply})
			if kind == "kernel answer" {
				if len(seen.Raised) != 0 || seen.ReminderAt != 0 || len(seen.ReminderThreads) != 0 {
					t.Fatalf("answered thread retained reminder state: %+v", seen)
				}
			} else if seen.Raised[token] != 1000 || seen.ReminderAt != 1300 ||
				len(seen.ReminderThreads) != 1 || seen.ReminderThreads[0] != thread.ID {
				t.Fatalf("unanswered conversation lost its filtered token or reminder: %+v", seen)
			}
		})
	}
}

// A thread the kernel answered raises no reminder while it stays open:
// a fix whose resolve failed, or a no_change reply left open on purpose.
func TestAnsweredThreadDoesNotRemindAfterResolveFailure(t *testing.T) {
	parallelForgeTest(t)
	for _, action := range []string{"fix", "no_change"} {
		t.Run(action, func(t *testing.T) {
			e, f, l, _ := newThreadEnv(t)
			e.repoChecks(devlane.RepoConfig{ReplyAgeSeconds: 300})
			if action == "fix" {
				f.resolveErr = errors.New("resolution unavailable")
			}
			r := e.launches(2)
			e.hook(r, adapter.HookBusy)
			if action == "fix" {
				e.declareFix(r, f, l, "Added the guard.")
			} else {
				e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
					ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard exists."}}})
			}
			e.tick()
			e.want(l.ID, "following")
			e.tick()
			if len(f.posts()) != 1 || len(f.resolved) != 0 {
				t.Fatalf("expected a posted but unresolved answer: posts %q, resolved %v", f.posts(), f.resolved)
			}
			for range 2 {
				e.clk.Add(301)
				e.forgeTick()
				if kinds := attnKinds(e, l.ID); strings.Contains(kinds, "pr_reminder") {
					t.Fatalf("answered thread raised a false reminder: %s", kinds)
				}
			}
			seen := devlane.DecodeFollowSeen(e.lane(l.ID).FollowSeen)
			if len(seen.Raised) != 0 || seen.ReminderAt != 0 || len(seen.ReminderThreads) != 0 {
				t.Fatalf("answered thread retained reminder state: %+v", seen)
			}
			if len(f.posts()) != 1 || len(f.resolved) != 0 {
				t.Fatal("reminder duplicated the answer or resolved the thread")
			}
		})
	}
}

func TestEditedFeedbackRemindsAfterEarlierAnswer(t *testing.T) {
	for _, held := range []string{"decision", "approval"} {
		t.Run(held, func(t *testing.T) {
			e, f, l, _ := newThreadEnv(t)
			e.repoChecks(devlane.RepoConfig{ReplyAgeSeconds: 300})
			f.resolveErr = errors.New("resolution unavailable")
			r := e.launches(2)
			e.hook(r, adapter.HookBusy)
			e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard exists."}}})
			e.tick()
			if len(f.posts()) != 1 || len(f.resolved) != 0 {
				t.Fatal("expected an answer whose resolution failed")
			}

			f.mu.Lock()
			f.threads[0].Comments[0].Body = "Should the other path get the guard too?"
			f.threads[0].Comments[0].UpdatedAt = "2026-12-20T21:00:00Z"
			f.resolveErr = nil
			token := f.threads[0].WithoutReplies("kernel-bot").Token()
			f.mu.Unlock()
			e.clk.Add(1000)
			e.tick()
			e.forgeTick()
			r = e.launches(3)
			if !strings.Contains(r.Spec.Prompt, "Should the other path get the guard too?") {
				t.Fatal("edited feedback did not reach the new round")
			}
			if held == "approval" {
				e.repoChecks(devlane.RepoConfig{PRReplies: "ask", ReplyAgeSeconds: 300})
			}
			e.hook(r, adapter.HookBusy)
			d := worker.Declaration{Kind: worker.NeedsDecision, Question: "Extend the guard?",
				Options: []string{"No", "Yes"}, Recommendation: "No",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "decision", Question: "Extend the guard?",
					Options: []string{"No", "Yes"}, Recommendation: "No"}}}
			if held == "approval" {
				d = worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
					ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The other path is guarded."}}}
			}
			e.declare(r, d)
			e.tick()
			e.reopen()
			for range 2 {
				e.clk.Add(301)
				e.forgeTick()
				if kinds := attnKinds(e, l.ID); !strings.Contains(kinds, "pr_reminder") {
					t.Fatalf("edited feedback lost its reminder while awaiting %s: %s", held, kinds)
				}
				seen := devlane.DecodeFollowSeen(e.lane(l.ID).FollowSeen)
				if seen.Raised[token] == 0 || len(seen.ReminderThreads) != 1 || seen.ReminderThreads[0] != "thread-1" {
					t.Fatalf("edited conversation lost its reminder state: %+v", seen)
				}
			}
			if held == "approval" && len(e.replySelection(l.ID).ReplyIDs) != 1 {
				t.Fatal("reminders duplicated the queued approval")
			}
			if len(f.posts()) != 1 || len(f.resolved) != 0 {
				t.Fatal("reminders replied to or resolved edited feedback")
			}
			e.launches(3)
		})
	}
}

func TestUnansweredThreadReminder(t *testing.T) {
	for _, mode := range []string{"off", "ask"} {
		t.Run(mode, func(t *testing.T) {
			e, f, l, _ := newThreadEnv(t)
			e.repoChecks(devlane.RepoConfig{PRReplies: mode, ReplyAgeSeconds: 300})
			r := e.launches(2)
			e.hook(r, adapter.HookBusy)
			e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "Already guarded."}}})
			e.tick()
			e.reopen()
			e.clk.Add(299)
			e.forgeTick()
			if strings.Contains(attnKinds(e, l.ID), "pr_reminder") {
				t.Fatal("reminder raised too early")
			}
			for range 2 {
				e.clk.Add(301)
				e.forgeTick()
				e.want(l.ID, "following")
				e.launches(2)
				if !strings.Contains(attnKinds(e, l.ID), "pr_reminder") {
					t.Fatal("unanswered thread did not raise captain attention")
				}
			}
			if mode == "ask" && len(e.replySelection(l.ID).ReplyIDs) != 1 {
				t.Fatal("reminder duplicated a queued reply approval")
			}
			if len(f.posts()) != 0 {
				t.Fatal("reminder posted an unapproved reply")
			}
		})
	}
}

func TestDecisionThreadReminderStaysHeld(t *testing.T) {
	parallelForgeTest(t)
	e, f, l, _ := newThreadEnv(t)
	e.repoChecks(devlane.RepoConfig{ReplyAgeSeconds: 300})
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.NeedsDecision, Question: "Expand scope?",
		Options: []string{"No", "Yes"}, Recommendation: "No",
		ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "decision", Question: "Expand scope?",
			Options: []string{"No", "Yes"}, Recommendation: "No"}}})
	e.tick()
	e.want(l.ID, "parked/decision")
	e.clk.Add(301)
	e.forgeTick()
	e.want(l.ID, "parked/decision")
	if got := attnKinds(e, l.ID); !strings.Contains(got, "pr_reminder") {
		t.Fatalf("no reminder: %s", got)
	}

	if len(f.posts()) != 0 {
		t.Fatal("decision reminder posted")
	}
	e.repoChecks(devlane.RepoConfig{})
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	if got := attnKinds(e, l.ID); strings.Contains(got, "pr_reminder") {
		t.Fatalf("disabled reminder remains: %s", got)
	}
}

func TestEndedPRRetiresApprovalAndReminder(t *testing.T) {
	parallelForgeTest(t)
	for _, state := range []string{"MERGED", "CLOSED"} {
		for _, held := range []string{"approval", "decision"} {
			t.Run(state+"/"+held, func(t *testing.T) {
				e, f, l, head := newThreadEnv(t)
				e.repoChecks(devlane.RepoConfig{PRReplies: "ask", ReplyAgeSeconds: 300})
				r := e.launches(2)
				e.hook(r, adapter.HookBusy)
				d := worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already handled",
					ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard exists."}}}
				if held == "decision" {
					d = worker.Declaration{Kind: worker.NeedsDecision, Question: "Expand scope?",
						Options: []string{"No", "Yes"}, Recommendation: "No",
						ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "decision", Question: "Expand scope?",
							Options: []string{"No", "Yes"}, Recommendation: "No"}}}
				}

				e.declare(r, d)
				e.tick()
				e.forgeTick()
				if held == "decision" {
					e.clk.Add(301)
					e.forgeTick()
					if !strings.Contains(attnKinds(e, l.ID), "pr_reminder") {
						t.Fatal("expected a pending decision reminder")
					}
				}
				st := green(l, head)
				st.State = state
				f.set(l.PRURL, st)
				e.clk.Add(1000)
				e.forgeTick()
				if kinds := attnKinds(e, l.ID); strings.Contains(kinds, "pr_replies") || strings.Contains(kinds, "pr_reminder") {
					t.Fatalf("ended PR still asks for action: %s", kinds)
				}
				if pending, err := PendingReplies(e.sv.S.DB, l); err != nil || pending != "" {
					t.Fatalf("ended PR retained approvals: %q: %v", pending, err)
				}
			})
		}
	}
}

func TestAbandonedLaneRetiresPRReplies(t *testing.T) {
	parallelForgeTest(t)
	for _, command := range []string{CmdDiscard, CmdCleanup, CmdCancel} {
		t.Run(command, func(t *testing.T) {
			e, f, l, head := newThreadEnv(t)
			e.repoChecks(devlane.RepoConfig{PRReplies: "ask", ReplyAgeSeconds: 300, FollowRounds: 1})
			r := e.launches(2)
			e.hook(r, adapter.HookBusy)
			e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already guarded",
				ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard exists."}}})
			e.tick()
			e.clk.Add(301)
			e.forgeTick()
			if kinds := attnKinds(e, l.ID); !strings.Contains(kinds, "pr_replies") || !strings.Contains(kinds, "pr_reminder") {
				t.Fatalf("missing pending approval or reminder: %s", kinds)
			}
			summary, err := store.EnsureEffect(e.sv.S.DB, e.clk.Now(), l.ID, "reply", "summary:"+l.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.FinishEffect(e.sv.S.DB, e.clk.Now(), summary.ID, "approval", head, "Queued summary"); err != nil {
				t.Fatal(err)
			}
			selection := e.replySelection(l.ID)
			state := "closed"
			if command == CmdCleanup {
				git(t, e.repo, "merge", "--ff-only", l.Branch)
				git(t, e.repo, "push", "origin", "main")
				f.forge.mu.Lock()
				f.forge.prs[l.Branch].State = "MERGED"
				f.forge.mu.Unlock()
			}
			if command == CmdCancel {
				st := green(l, head)
				st.Comments = []devlane.PRNote{{ID: 1, Author: "reviewer", Body: "Another review comment"}}
				f.set(l.PRURL, st)
				e.clk.Add(e.sv.cfg.FollowEvery)
				e.forgeTick()
				e.want(l.ID, "parked/follow")
				state = "cancelled"
			}
			e.send(command, l.ID, Command{})
			l = e.want(l.ID, state)
			if kinds := attnKinds(e, l.ID); strings.Contains(kinds, "pr_replies") || strings.Contains(kinds, "pr_reminder") {
				t.Errorf("ended lane still asks for action: %s", kinds)
			}
			if pending, err := PendingReplies(e.sv.S.DB, l); err != nil || pending != "" {
				t.Errorf("ended lane retained approvals: %q: %v", pending, err)
			}
			seen := devlane.DecodeFollowSeen(l.FollowSeen)
			if seen.ReminderAt != 0 || len(seen.ReminderThreads) != 0 || len(seen.Raised) != 0 {
				t.Errorf("ended lane retained reminder state: %+v", seen)
			}
			if command == CmdCancel {
				if result := e.send(CmdApproveReplies, l.ID, selection); !strings.Contains(result, "rejected") {
					t.Errorf("cancelled lane accepted a stale reply approval: %s", result)
				}
			}
			p := threadReply{Thread: "thread-1", Token: f.threads[0].Token(), Head: head,
				Key: "late-reply:" + l.ID, Body: "Do not post after cleanup", Approved: true}
			evID, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{
				Source: "kernel", Type: "kernel.thread_reply", LaneID: l.ID, DedupKey: p.Key, Payload: p})
			if err != nil {
				t.Fatal(err)
			}
			e.tick()
			ev, err := store.GetEvent(e.sv.S.DB, evID)
			if err != nil || ev.Status != "done" {
				t.Errorf("ended lane's reply was retried: %+v: %v", ev, err)
			}
			if len(f.posts()) != 0 || len(f.resolved) != 0 {
				t.Fatal("ended lane replied or resolved a thread")
			}
		})
	}

}

func TestThreadReplySurvivesFailureAndRetry(t *testing.T) {
	parallelForgeTest(t)
	for _, mode := range []string{"auto", "ask"} {
		t.Run(mode, func(t *testing.T) {
			e, f, l, head := newThreadEnv(t)
			e.repoChecks(devlane.RepoConfig{PRReplies: mode})
			r := e.launches(2)
			e.hook(r, adapter.HookBusy)
			if mode == "ask" {
				e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "Already guarded",
					ThreadOutcomes: []store.ThreadOutcome{{Thread: "thread-1", Action: "no_change", Reply: "The guard exists."}}})
				e.tick()
				e.send(CmdSteer, l.ID, Command{Text: "Check another edge case."})
				r = e.launches(3)
				e.hook(r, adapter.HookBusy)
			}
			e.declare(r, worker.Declaration{Kind: worker.Fail, Note: "Cannot finish this round"})
			e.tick()
			e.want(l.ID, "failed")
			if mode == "ask" {
				e.send(CmdApproveReplies, l.ID, e.replySelection(l.ID))
			} else {
				p := threadReply{Thread: "thread-1", Token: f.threads[0].Token(), Head: head,
					Key: "late-reply:" + l.ID, Body: devlane.FollowReply(l.ID, 1, "The guard exists.", "", nil)}
				if _, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{
					Source: "kernel", Type: "kernel.thread_reply", LaneID: l.ID, DedupKey: p.Key, Payload: p}); err != nil {
					t.Fatal(err)
				}
				e.tick()
			}
			e.send(CmdRetry, l.ID, Command{})
			e.want(l.ID, "running")
			// A payload queued before keep_open existed still resolves.
			if resolves := map[string]int{"auto": 1, "ask": 0}[mode]; len(f.posts()) != 1 || len(f.resolved) != resolves {
				t.Fatalf("verified reply was lost across failure and retry: posts %q, resolved %v", f.posts(), f.resolved)
			}
		})
	}
}
