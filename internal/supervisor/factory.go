package supervisor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// factory is today's dev code as an app: dev, report and review lanes, their
// checks, review, delivery and PR following. It still lives in this package
// and in devlane; moving it out is phase 3 of docs/design/kernel-app-split.md.
type factory struct {
	sv *Supervisor
	k  app.Kernel
}

var _ app.App = (*factory)(nil)

func (f *factory) Name() string { return "factory" }

func (f *factory) Kinds() []string {
	return []string{lane.KindDev, lane.KindReport, lane.KindReview, lane.KindJudge}
}

func (f *factory) Profile(l *store.Lane) app.Profile {
	switch l.Pack {
	case lane.KindReport:
		// A PR review drains the pile rather than adding to it, whether the
		// kernel or the captain started it: holding it could keep the PRs
		// that hold the workspace over its cap from ever merging.
		return app.Profile{Priority: 2, Nudge: ReportNudgeText, Memory: true,
			Intake: l.PRReviewOf == "" && l.PR == 0}
	case lane.KindReview:
		return app.Profile{Priority: 1, Nudge: ReviewNudgeText}
	case lane.KindJudge:
		return app.Profile{Priority: 0, Nudge: JudgeNudgeText, QuickNudge: true}
	}
	return app.Profile{Priority: 2, Nudge: NudgeText, Memory: true, Finish: true, Intake: true}
}

func (f *factory) Acquire(_ context.Context, l *store.Lane) error {
	sv := f.sv
	if l.Pack == lane.KindJudge {
		return nil // a judge works in an empty dir of its run
	}
	// The prep job checks origin first, off the tick.
	job := sv.prepared(l)
	if job == nil {
		return errPreparing
	}
	if job.origin != nil {
		l.OriginURL, l.PushURL = job.origin.fetch, job.origin.push
	}
	// Once fetched, the lane keeps that commit as its start.
	if job.head != "" && l.StartAt == "" {
		l.StartAt = job.head
		if err := store.SaveLane(sv.S.DB, l, sv.now()); err != nil {
			return err
		}
	}
	if job.why != "" {
		return app.Refuse("%s", job.why)
	}
	// Saved now: a launch that dies before its run is recorded leaves the
	// worktree, and cleanup must know it is there.
	l.WorktreeState = "present"
	if err := store.SaveLane(sv.S.DB, l, sv.now()); err != nil {
		return err
	}
	return f.acquirePack(l)
}

func (f *factory) Launch(_ context.Context, l *store.Lane, r app.Run) (app.LaunchPlan, error) {
	if l.Pack == lane.KindJudge {
		// Its prompt holds all it reads, so it gets an empty dir, no
		// worktree, and no built-in tools to look further. Each run has a
		// new dir, so it starts a fresh session too.
		js, err := worker.ParseJudgeSpec(l)
		if err != nil {
			return app.LaunchPlan{}, app.Refuse("%s", err.Error())
		}
		return app.LaunchPlan{Brief: devlane.BriefPR(l, r.Incarnation, r.Answered, r.Unread, r.Memory, "", nil, "", nil, app.Skill{}, nil),
			Workdir: filepath.Join(r.Dir, "work"), Model: js.Model, NoTools: true, Tools: js.Tools(), Fresh: true}, nil
	}
	if l.Pack == lane.KindReview && l.ReviewOf != "" {
		// A reviewer judges against the reviewed lane's task as the captain
		// has since amended it, not its own messages.
		var err error
		if r.Answered, r.Unread, err = laneDirection(f.sv.S.DB, l.ReviewOf); err != nil {
			return app.LaunchPlan{}, err
		}
	}
	dir, start, record, err := f.launchPack(l, r)
	if err != nil {
		return app.LaunchPlan{}, err
	}
	prDir := ""
	if l.PR > 0 {
		prDir = filepath.Join(r.Dir, devlane.PRPackDir)
		if err := f.sv.writePRPack(l, prDir); err != nil {
			return app.LaunchPlan{}, app.Refuse("PR #%d context: %v", l.PR, err)
		}
	}
	var checks *devlane.Plan
	if l.Pack != lane.KindReport {
		// A dev lane's brief lists them, so the worker needn't run them too.
		if p, err := CheckPlan(f.sv.S.DB, l); err == nil {
			checks = &p
		}
	}
	handoff := ""
	if r.DeadEnd != "" {
		progress, err := f.sv.lastProgress(l.ID)
		if err != nil {
			return app.LaunchPlan{}, err
		}
		handoff = devlane.Handoff(l, r.DeadEnd, progress)
	}
	return app.LaunchPlan{Brief: devlane.BriefPR(l, r.Incarnation, r.Answered, r.Unread, r.Memory, prDir, r.Unblocked, handoff, checks, start, r.After),
		Skills: dir, Record: record}, nil
}

// Finish takes a worker's claim that it finished: deliver the change, or
// confirm there is none to deliver.
func (f *factory) Finish(_ context.Context, l *store.Lane, c app.Completion) (app.Step, app.Change, error) {
	sv := f.sv
	ev := &store.Event{ID: c.EventID, RunID: c.RunID, LaneID: l.ID}
	// Infrastructure errors return as errors, so the event retries with
	// backoff and goes dead for the captain to redrive. Both paths keep the
	// gh check of a moved origin off the tick: a delivery in its job
	// (deliver), and no change in originRead.
	if !c.NoChange {
		if l.VerifyStep != "" {
			return app.Step{}, nil, reject("lane is waiting on its %s", l.VerifyStep)
		}
		// An event queued by an older ak carries the summary; later ones
		// find it on the lane.
		return sv.advance(ev, l, firstOf(c.Summary, l.Summary))
	}
	// The event goes dead, not the lane, so restoring the remote and
	// redriving delivers without a new run. A moved origin is checked off
	// the tick.
	if why, err := sv.originRead(c.EventID, l); err != nil {
		return app.Step{}, nil, err
	} else if why != "" {
		return app.Step{}, nil, errors.New(why + ", then redrive the delivery")
	}
	if l.FollowRound != "" {
		return sv.followNoChange(l, c.Summary)
	}
	rej, err := devlane.ConfirmNoChange(l)
	if err != nil {
		return app.Step{}, nil, err
	}
	if rej.Feedback != "" {
		return sv.verifyReject(l, rej.Feedback, rej.Reason)
	}
	return app.Step{Kind: app.NoChange, Result: "no change needed", Detail: c.Summary}, func(*sql.Tx) error {
		l.Report, l.Feedback = c.Summary, ""
		return nil
	}, nil
}

// Observe takes the kernel events the factory's own work queues: checks
// that ended, a review lane that ended, and a merged PR's cleanup.
func (f *factory) Observe(_ context.Context, l *store.Lane, e app.Event) (app.Step, app.Change, error) {
	switch e.Type {
	case "kernel.checked":
		return f.sv.checked(e.Stored, l)
	case "kernel.reviewed":
		return f.sv.reviewed(e.Stored, l)
	case "kernel.cleanup":
		return f.sv.mergedCleanup(e.Stored, l)
	}
	return app.Step{}, nil, fmt.Errorf("factory: no observer for %s", e.Type)
}

// Transition resets review attempts on retry, notifies a review's parent
// when that review stops, and queues a PR review of each head a followed
// lane delivers.
func (f *factory) Transition(q store.Q, l *store.Lane, from, to lane.State) error {
	if to == lane.Queued && (from == lane.Failed || from == lane.Cancelled) {
		resetReviewBudget(l)
		if err := store.SaveLane(q, l, f.sv.now()); err != nil {
			return err
		}
	}
	if to == lane.Following {
		if err := f.sv.queuePRReview(q, l); err != nil {
			return err
		}
	}
	if lane.Terminal(to) && !lane.Terminal(from) {
		if err := f.sv.queuePRReviewEnd(q, l); err != nil {
			return err
		}
	}
	return f.sv.reviewEnded(q, l)
}

// Stop stops the lane's checks, delivery and review for a pause or cancel.
// A cancel notes what a delivery left behind.
func (f *factory) Stop(_ context.Context, l *store.Lane, ev lane.Event, eventID int64) (app.Stopped, error) {
	sv := f.sv
	if err := sv.stopPrep(l.ID); err != nil {
		// Still cancelled: the lane stops, and the sweep forgets the job.
		sv.logf("stop %s: %v", l.ID, err)
	}
	sv.stopChecks(l.ID)
	sv.stopDeliveries(l.ID)
	drop, err := sv.dropCurrentReview(eventID, l, "the lane it reviews: "+string(ev)+" by captain")
	if err != nil {
		return app.Stopped{}, err
	}
	var s app.Stopped
	if ev == lane.Cancel {
		// From the effect rows, not the job: a delivery that failed after it
		// pushed or opened a PR may be backing off, or dead, with no job. A
		// paused lane was never verifying, so it had no delivery.
		effs, err := store.LaneEffects(sv.S.DB, l.ID)
		if err != nil {
			return app.Stopped{}, err
		}
		s.Note = leftBehind(effs, l.Branch)
	}
	s.Change = func(tx *sql.Tx) error {
		if drop != nil {
			if err := drop(tx); err != nil {
				return err
			}
		}
		if ev == lane.Cancel {
			l.VerifyStep = ""
		}
		return nil
	}
	return s, nil
}

// Release removes the lane's worktree: once the guards show nothing would be
// lost, or with force, the branch too. A cleanup leaves the lane's origin
// checks running: it runs again when its own ends, and stopping them would
// cut short another cleanup's check, so both fail and retry in lockstep.
func (f *factory) Release(_ context.Context, l *store.Lane, force bool, eventID int64) (string, error) {
	if force {
		f.sv.stopDeliveries(l.ID)
	} else {
		f.sv.stopWrites(l.ID)
	}
	if err := f.sv.stopPrep(l.ID); err != nil {
		return "", reject("%v; try again", err)
	}
	if devlane.ReviewOnly(l) {
		return "a review-only lane has no worktree or branch; lane closed", nil
	}
	if !force {
		return f.sv.cleanWorktree(eventID, l)
	}
	lease := devlane.LeaseOf(l)
	if devlane.DecodeFollowSeen(l.FollowSeen).Adopted {
		lease.Branch = ""
	}
	if err := devlane.ProviderFor(l).Release(context.Background(), lease, true); errors.Is(err, devlane.ErrWontRemove) {
		// The detail can name a file the worker made.
		detail := strings.TrimPrefix(err.Error(), devlane.ErrWontRemove.Error()+": ")
		return "", reject("%v (%s); remove %s by hand, then discard again",
			devlane.ErrWontRemove, strconv.Quote(detail), l.Worktree)
	} else if err != nil {
		return "", err
	}
	f.sv.dropScratch(l.ID)
	if lease.Branch == "" {
		return "worktree discarded; adopted branch kept; lane closed", nil
	}
	return "worktree and branch discarded; lane closed", nil
}

// Sources are the factory's background work, polled each tick: deliveries
// that ended, checks to start, PR reads and merged-tree checks.
func (f *factory) Sources() []app.Source {
	sv := f.sv
	return []app.Source{
		{Name: "deliveries", Phase: app.BeforeEvents, Poll: sv.finishDeliveries},
		{Name: "checks", Phase: app.AfterEvents, Poll: sv.startChecks},
		{Name: "forge", Phase: app.AfterRuns, Poll: sv.pollForge},
		{Name: "merged checks", Phase: app.AfterRuns, Poll: sv.pollMergeChecks},
	}
}

func (f *factory) Close() {
	f.sv.stopSkills()
	f.sv.stopDeliveries("")
	f.sv.stopAllChecks()
	f.sv.stopForge()
	f.sv.stopMergeChecks()
}

// Policies settle forge decisions and a review's findings by rule, and a
// review's verdict as the lane's next step.
func (f *factory) Policies() []app.JudgePolicy {
	sv := f.sv
	return []app.JudgePolicy{
		{Source: SourceForge, Rule: func(d app.Decision) (store.Verdict, bool, error) {
			v, err := sv.forgeRule(decisionOf(d))
			return v, err == nil, err
		}},
		{Class: ClassReviewDone, Rule: func(d app.Decision) (store.Verdict, bool, error) {
			sevs, err := sv.reviewSeverities(decisionOf(d))
			if err != nil {
				return store.Verdict{}, false, err
			}
			v, ok := reviewRule(sevs)
			return v, ok, nil
		}, Subject: func(d app.Decision) (app.Subject, error) {
			l := *d.Lane
			c, err := store.GetLane(sv.S.DB, d.Occurrence)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			return &reviewSubject{sv: sv, k: f.k, d: decisionOf(d), l: &l, c: c}, nil
		}},
	}
}
