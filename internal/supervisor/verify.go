package supervisor

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Verification steps a verifying lane waits on; see store.Lane.VerifyStep.
const (
	StepChecks = "checks"
	StepReview = "review"
	// StepJudge: the review asked for changes and the judge decides what
	// happens; ReviewLane is still the review it decides on.
	StepJudge = "judge"
	// stepDelivery is a running delivery's step in set_checks' reply; it is
	// never saved.
	stepDelivery = "delivery"
)

// plan is what verification runs for l.
func (sv *Supervisor) plan(l *store.Lane) (devlane.Plan, error) { return CheckPlan(sv.S.DB, l) }

// CheckPlan is what verification would run for l now: the lane's settings
// over the repo's (in the registry), else what its worktree shows, or before
// it has one, the repo checkout.
func CheckPlan(q store.Q, l *store.Lane) (devlane.Plan, error) {
	rc, err := devlane.LoadRepoConfig(q, l.Repo)
	if err != nil {
		return devlane.Plan{}, err
	}
	dir := l.Worktree
	if !HasWorktree(l) {
		dir = l.Repo
	}
	return devlane.Resolve(rc, devlane.LaneChecks{Checks: l.Checks, NoChecks: l.NoChecks, Review: l.Review}, dir), nil
}

// ChecksText says in one line which checks l runs before delivery, and why.
func ChecksText(q store.Q, l *store.Lane) string {
	p, err := CheckPlan(q, l)
	if err != nil {
		return "unknown: " + err.Error()
	}
	s := p.Describe()
	if !HasWorktree(l) && (strings.HasPrefix(p.Source, "detected") || p.Source == "none detected") {
		s += "; found in the repo checkout now, and looked for again in the lane's worktree when it verifies"
	}
	switch {
	case p.Review && l.Review == "on":
		s += "; then a review by a fresh worker (asked for this lane)"
	case p.Review:
		s += "; then a review by a fresh worker (on for this repo)"
	case l.Review == "off":
		s += "; no review (turned off for this lane)"
	}
	return s
}

// laneChecks is l's own check and review settings, for the audit trail.
func laneChecks(l *store.Lane) string {
	s := "auto"
	switch {
	case l.NoChecks:
		s = "off"
	case len(l.Checks) > 0:
		s = strings.Join(l.Checks, "; ")
	}
	return s + ", review " + firstOf(l.Review, "repo")
}

// LastCheckLog is the newest checks log among runs, or "".
func LastCheckLog(home string, runs []store.Run) string {
	for i := len(runs) - 1; i >= 0; i-- {
		p := filepath.Join(RunDir(home, runs[i].LaneID, runs[i].Incarnation), devlane.CheckLog)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// setChecks changes l's own check and review settings. Checks already
// running are stopped and started again with the new ones; a review already
// running is stopped if the review is now off.
func (sv *Supervisor) setChecks(ev *store.Event, l *store.Lane, c Command) (outcome, error) {
	if err := VerifyOptions(&c, true); err != nil {
		return outcome{}, reject("%v", err)
	}
	switch {
	case l.Pack == lane.KindReport:
		return outcome{}, reject("lane %s is a report; it delivers nothing, so it runs no checks", l.ID)
	case l.State == string(lane.Done) || l.State == string(lane.Closed):
		return outcome{}, reject("lane %s is %s; its checks are over", l.ID, l.State)
	}
	checks := len(c.Checks) > 0 || c.NoChecks || c.Auto
	switch {
	case c.Auto:
		l.Checks, l.NoChecks = nil, false
	case c.NoChecks:
		l.Checks, l.NoChecks = nil, true
	case len(c.Checks) > 0:
		l.Checks, l.NoChecks = c.Checks, false
	}
	if checks {
		// Checks that passed under the old setting don't count for the new one.
		l.CheckedHead = ""
	}
	if c.Review != "" {
		l.Review = c.Review
		if c.Review == ReviewRepo {
			l.Review = ""
		}
	}
	reviewerChanged := hasReviewer(c)
	if c.ReviewModelsSet || len(c.ReviewModels) > 0 {
		l.ReviewCycle.Models = c.ReviewModels
	}
	if c.ReviewRoundsSet || c.ReviewRounds > 0 {
		l.ReviewCycle.Rounds = c.ReviewRounds
	}
	if c.ReviewHarnessSet || c.ReviewHarness != "" {
		l.ReviewHarness = c.ReviewHarness
	}
	if c.ReviewModelSet || c.ReviewModel != "" {
		l.ReviewModel = c.ReviewModel
	}
	if c.ReviewReasoningEffortSet || c.ReviewReasoningEffort != "" {
		l.ReviewReasoningEffort = c.ReviewReasoningEffort
	}
	rc, err := devlane.LoadRepoConfig(sv.S.DB, l.Repo)
	if err != nil {
		return outcome{}, err
	}
	if reviewerChanged || c.Review == ReviewOn || c.Review == ReviewRepo && rc.ReviewOn() {
		d, err := sv.defaults.inWorkspace(sv.S.DB, l.WorkspaceID)
		if err != nil {
			return outcome{}, err
		}
		models, _, _, err := d.reviewRotation(l, rc, firstOf(l.Harness, sv.cfg.Adapter.Name()))
		if err == nil {
			err = validateReviewers(models)
		}
		if err != nil {
			return outcome{}, reject("%v", err)
		}
		for _, m := range models {
			a, ok := sv.adapterNamed(m.Harness)
			if !ok {
				return outcome{}, reject("review harness %s is not configured on this supervisor", m.Harness)
			}
			if why := a.Caps().Refuses(adapter.LaunchSpec{Model: m.Model, ReasoningEffort: m.Effort}); why != "" {
				return outcome{}, reject("%s", why)
			}
		}
		if reviewerChanged {
			l.ReviewedHead = ""
			l.ReviewCycle.Retry = false
		}
	}
	p, err := sv.plan(l)
	if err != nil {
		return outcome{}, err
	}
	verifying := l.State == string(lane.Verifying)
	step := l.VerifyStep
	// A delivery still deciding under the old settings starts over with the
	// new ones. One that has begun pushing finishes: stopped, it would leave a
	// pushed branch or open PR the lane doesn't record.
	pushing := false
	if step == "" && verifying && sv.delivering(l.ID) {
		if pushing = !sv.takeBackDelivery(l.ID); !pushing {
			step = stepDelivery
		}
	}
	restart := verifying && ((checks && step == StepChecks) || ((!p.Review || reviewerChanged) && (step == StepReview || step == StepJudge)) || step == stepDelivery)
	var drop func(tx *sql.Tx) error
	if restart {
		sv.stopChecks(l.ID)
		sv.stopDeliveries(l.ID)
		if drop, err = sv.dropCurrentReview(ev.ID, l, "the lane's settings changed"); err != nil {
			return outcome{}, err
		}
	}
	result := "checks: " + ChecksText(sv.S.DB, l)
	if restart {
		result += fmt.Sprintf("; the running %s stopped, and verification goes on with these settings", step)
	}
	if pushing {
		result += fmt.Sprintf("; the delivery under the old settings has begun pushing %s, so it finishes, "+
			"and these settings apply if the lane is verified again", l.Branch)
	}
	return outcome{result, then(drop, func(tx *sql.Tx) error {
		if restart {
			l.VerifyStep = ""
			l.VerifyRound++
		}
		if err := store.SaveLane(tx, l, sv.now()); err != nil {
			return err
		}
		if err := sv.audit(tx, l, l.CurrentRunID, ev.ID, "set_checks", laneChecks(l)); err != nil {
			return err
		}
		if restart {
			return sv.queueDeliver(tx, l)
		}
		return nil
	})}, nil
}

// advance takes a verifying lane whose worker reported complete one step on:
// the worktree's own checks, then the repo's checks, then delivery. A step
// that starts saves the lane and returns; its result comes back as an event
// that queues the next kernel.deliver. The fetch, push and PR calls run off
// the tick in a deliverJob, and the event comes back here when it ends.
func (sv *Supervisor) advance(ev *store.Event, l *store.Lane, summary string) (app.Step, app.Change, error) {
	job := sv.deliveries[ev.ID]
	if job == nil {
		for _, j := range sv.deliveries {
			if j.lane == l.ID && j.delivers() && !j.ended() {
				return app.Step{}, nil, reject("lane %s is delivering already", l.ID)
			}
		}
		if sv.prWriting(l.PRURL) {
			if err := store.Defer(sv.S.DB, ev.ID, sv.owner, sv.now()+1); err != nil {
				return app.Step{}, nil, err
			}
			return app.Step{}, nil, errDelivering
		}
		sv.startDelivery(ev.ID, *l, summary)
		return app.Step{}, nil, errDelivering
	}
	if !job.ended() {
		return app.Step{}, nil, errDelivering
	}
	// A result counts once: if this event fails, its retry delivers again.
	delete(sv.deliveries, ev.ID)
	if job.round != l.VerifyRound {
		return app.Step{}, nil, reject("stale: the lane's checks changed during its delivery")
	}
	res := job.res
	if res.err != nil {
		// Infrastructure errors (a timeout, say) fail the event to be retried.
		return app.Step{}, nil, res.err
	}
	if res.reject.Feedback != "" {
		return sv.verifyReject(l, res.reject.Feedback, res.reject.Reason)
	}
	if res.prEnd != "" {
		return sv.roundPREnded(l, res.prEnd)
	}
	head, p := res.head, res.plan
	if res.size.Over {
		return sv.sizePark(ev, l, head, res.size)
	}
	if res.noChecks {
		return sv.checksPark(ev, l, head, p)
	}
	switch res.step {
	case StepChecks:
		return app.Step{Kind: app.Wait, Result: "running checks: " + p.Describe()}, func(tx *sql.Tx) error {
			l.VerifyStep, l.VerifyHead = StepChecks, head
			l.VerifyRound++
			if err := store.SaveLane(tx, l, sv.now()); err != nil {
				return err
			}
			return sv.audit(tx, l, ev.RunID, ev.ID, "checks_started", p.Describe())
		}, nil
	case StepReview:
		title, body := l.PRTitle, l.PRBody
		if res.reviewPR != nil {
			title, body = &res.reviewPR.Title, &res.reviewPR.Body
		}
		return sv.startReview(ev, l, head, title, body)
	}
	d := res.delivery
	if d.Reject.Feedback != "" {
		return sv.verifyReject(l, d.Reject.Feedback, d.Reject.Reason)
	}
	l.PRURL = d.PRURL
	st := app.Step{Kind: app.Done, Result: "delivered " + d.Where, Detail: d.Where + " at " + d.Head}
	if sv.follows(l) {
		st.Kind = app.Follow
	}
	return st, func(tx *sql.Tx) error {
		if err := sv.sizePass(tx, l, ev.RunID, ev.ID, d.Head, res.size); err != nil {
			return err
		}
		if len(p.Checks) == 0 {
			if err := sv.audit(tx, l, ev.RunID, ev.ID, "checks_skipped", p.Describe()); err != nil {
				return err
			}
		}
		l.Feedback, l.VerifyStep = "", ""
		resetReviewBudget(l)
		l.PRTitle, l.PRBody = nil, nil
		if st.Kind == app.Follow {
			return sv.followOn(tx, l, summary, d.Head)
		}
		l.FollowRound, l.FollowBrief = "", ""
		return nil
	}, nil
}

// deliverJob is one kernel.deliver's network work running off the tick, so a
// stalled fetch, push or gh call holds up only its own lane. Its event stays
// claimed meanwhile. So a failed delivery retries and goes dead as any event
// does, and one cut off by a restart runs again once the next supervisor
// releases the claim; effect rows keep it from pushing or opening a PR twice.
type deliverJob struct {
	forgeWrite bool
	// check is "origin" or "landed" for a check alone, which pushes nothing
	// and leaves the worktree as it is; see originRead and landedRead.
	check  string
	lane   string
	round  int // the lane's VerifyRound when it started
	phase  atomic.Int32
	cancel context.CancelFunc
	done   chan struct{}
	res    deliverResult // set before done closes
	// prURL is the PR the job may edit. Two on one PR never run at once.
	prURL string
	// postReview marks a post_review job. A lane has one at a time.
	postReview bool
}

// A deliverJob's phase. It moves from deciding to pushing in the job, or to
// stopped by set_checks, whichever comes first.
const (
	jobDeciding int32 = iota // prechecks and plans; safe to start over
	jobPushing               // in devlane.DeliverHead, whose effects can't be taken back
	jobStopped               // taken back before it pushed
)

// delivers says whether j is a delivery, not a forge write or an origin or
// landed check that only shares its event's job.
func (j *deliverJob) delivers() bool { return !j.forgeWrite && j.check == "" }

func (j *deliverJob) ended() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// deliverResult is what a deliverJob found: a reject for the worker, the next
// verification step, or the delivery.
type deliverResult struct {
	reviewPR *devlane.PR
	head     string
	reject   devlane.Reject
	plan     devlane.Plan
	step     string     // StepChecks or StepReview when one comes first
	size     sizeResult // the diff-size gate's finding; Over parks the lane
	noChecks bool       // no checks and none turned off: parks the lane
	delivery devlane.Delivery
	// prEnd is MERGED or CLOSED for a lane with a PR, whose PR ended while
	// it ran: nothing was pushed.
	prEnd   string
	posted  *devlane.ReviewPost // a posted PR review (postreview.go)
	err     error
	command *outcome
	origin  *originResult
	landed  *landedResult
	note    string // what a review-log write did
}

func (sv *Supervisor) commandIO(ev *store.Event, run func(context.Context) (outcome, error)) (outcome, error) {
	job := sv.deliveries[ev.ID]
	if job == nil {
		ctx, cancel := context.WithTimeout(sv.runCtx(), forgeTimeout)
		job = &deliverJob{lane: ev.LaneID, cancel: cancel, done: make(chan struct{})}
		job.phase.Store(jobPushing)
		sv.deliveries[ev.ID] = job
		go func() {
			defer close(job.done)
			defer cancel()
			result, err := run(ctx)
			job.res.command, job.res.err = &result, err
		}()
		return outcome{}, errDelivering
	}
	if !job.ended() {
		return outcome{}, errDelivering
	}
	delete(sv.deliveries, ev.ID)
	return *job.res.command, job.res.err
}

// startDelivery runs event evID's delivery of l in the background, under one
// deadline for all its git and gh calls.
func (sv *Supervisor) startDelivery(evID int64, l store.Lane, summary string) {
	ctx, cancel := context.WithTimeout(sv.runCtx(), sv.cfg.DeliverTimeout)
	job := &deliverJob{lane: l.ID, round: l.VerifyRound, prURL: l.PRURL, cancel: cancel, done: make(chan struct{})}
	sv.deliveries[evID] = job
	sv.logf("lane %s: delivering", l.ID)
	go func() {
		defer close(job.done)
		defer cancel()
		job.res = sv.deliver(ctx, job, &l, summary)
	}()
}

// prWriting reports whether a running job may edit the PR at url.
func (sv *Supervisor) prWriting(url string) bool {
	for _, j := range sv.deliveries {
		if url != "" && j.prURL == url && !j.ended() {
			return true
		}
	}
	return false
}

func (sv *Supervisor) deliver(ctx context.Context, job *deliverJob, l *store.Lane, summary string) (r deliverResult) {
	if sv.beforeDeliver != nil {
		sv.beforeDeliver(ctx, l.ID)
	}
	// Reading origin runs git, so it's here rather than on the tick. The
	// event goes dead, not the lane, so restoring the remote and redriving
	// delivers without a new run.
	if why := sv.originMoved(ctx, l); why != "" {
		r.err = errors.New(why + ", then redrive the delivery")
		return r
	}
	if r.reject = devlane.DescriptionReject(l); r.reject.Feedback != "" {
		return r
	}
	if r.head, r.reject, r.err = devlane.Precheck(ctx, l); r.err != nil || r.reject.Feedback != "" {
		return r
	}
	seen := devlane.DecodeFollowSeen(l.FollowSeen)
	for _, o := range seen.Outcomes {
		if o.Action == "fix" && (seen.RoundHead == "" || seen.RoundHead == r.head) {
			r.reject = devlane.Reject{Feedback: "A thread fix needs a new commit beyond this round's starting head. Commit the fix, or classify it as no_change with a reason.",
				Reason: "thread fix has no new commit"}
			return r
		}
	}
	if r.plan, r.err = sv.plan(l); r.err != nil {
		return r
	}
	if r.size, r.err = sv.sizeGate(ctx, l, r.head); r.err != nil {
		return r
	}
	if r.size.Over {
		// A PR that ended while the round ran ends the lane, not a question.
		st, err := sv.followedPR(ctx, l)
		if r.err = err; err != nil {
			return r
		}
		if st != nil {
			if r.prEnd = prEndState(st); r.prEnd != "" {
				return r
			}
			if r.size, r.err = sv.sizeOnPRBase(ctx, l, r.head, st, r.size); r.err != nil {
				return r
			}
		}
		if r.size.Over {
			// A named seam sends the change back to split there, and a PR's
			// round past its allowance with none is the captain's call.
			if sizeSeam(l) != "" || l.PRURL != "" {
				return r
			}
			// With no PR yet and no seam named, the change is one coherent
			// piece, which the gate delivers whatever its size.
			r.size.Over, r.size.Auto = false, true
		}
	}
	if r.noChecks = needsChecksAnswer(r.plan); r.noChecks {
		r.prEnd, r.err = sv.followedPRState(ctx, l)
		return r
	}
	switch {
	case len(r.plan.Checks) > 0 && l.CheckedHead != PlanKey(r.head, r.plan):
		r.step = StepChecks
	case r.plan.Review && l.ReviewedHead != r.head:
		r.step = StepReview
		if l.PRURL != "" && l.PRTitle == nil && l.PRBody == nil {
			r.reviewPR, r.err = sv.cfg.Forge.FindPR(ctx, l.Worktree, l.Branch)
			if r.err == nil && (r.reviewPR == nil || r.reviewPR.URL != l.PRURL) {
				if r.prEnd, r.err = sv.followedPRState(ctx, l); r.err != nil || r.prEnd != "" {
					return r
				}
				r.err = errors.New("cannot find the lane's PR description for review")
			}
		}
	default:
		if l.PRURL != "" {
			if r.prEnd, r.err = sv.followedPRState(ctx, l); r.err != nil || r.prEnd != "" {
				return r
			}
		}
		if sv.beforePush != nil {
			sv.beforePush(ctx, l.ID)
		}
		if r.err = ctx.Err(); r.err != nil {
			return r
		}
		if !job.phase.CompareAndSwap(jobDeciding, jobPushing) {
			r.err = errors.New("delivery taken back")
			return r
		}
		r.delivery, r.err = devlane.DeliverHead(ctx, sv.S, sv.now(), l, sv.cfg.Forge, summary, r.head)
	}
	return r
}

// finishDeliveries hands each ended delivery's result to its event.
func (sv *Supervisor) finishDeliveries() error {
	// Stopping: a delivery cut short stays claimed for the next supervisor.
	if sv.runCtx().Err() != nil {
		return nil
	}
	for _, id := range slices.Sorted(maps.Keys(sv.deliveries)) {
		job := sv.deliveries[id]
		if job == nil || !job.ended() {
			continue
		}
		ev, err := store.GetEvent(sv.S.DB, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		// Not claimed: handled already, after its claim expired.
		if err == nil && ev.Status == "claimed" && ev.ClaimedBy == sv.owner {
			if err := sv.process(ev); err != nil {
				return err
			}
		}
		// The event may have started its next job, as a cleanup's landed
		// check follows its origin check.
		if sv.deliveries[id] == job {
			delete(sv.deliveries, id)
		}
	}
	return nil
}

// delivering reports whether lane id has a delivery whose result the tick has
// not taken yet.
func (sv *Supervisor) delivering(id string) bool {
	for _, job := range sv.deliveries {
		if job.lane == id && job.delivers() {
			return true
		}
	}
	return false
}

// stopDeliveries stops lane id's deliveries, or with "" all of them, and
// waits for them to end. Their events stay claimed: the tick rejects one
// whose lane moved on, and a closing supervisor leaves it to the next.
func (sv *Supervisor) stopDeliveries(id string) {
	for _, job := range sv.deliveries {
		if id == "" || job.lane == id {
			job.cancel()
			<-job.done
		}
	}
}

// stopWrites stops lane id's deliveries and thread writes, as stopDeliveries
// does, and waits for them to end. It leaves the lane's origin and landed
// checks running, since they don't touch the worktree.
func (sv *Supervisor) stopWrites(id string) {
	for _, job := range sv.deliveries {
		if job.lane == id && job.check == "" {
			job.cancel()
			<-job.done
		}
	}
}

// takeBackDelivery stops lane id's delivery unless it has begun pushing, and
// reports whether it stopped.
func (sv *Supervisor) takeBackDelivery(id string) bool {
	for _, job := range sv.deliveries {
		if job.lane == id && job.delivers() && !job.phase.CompareAndSwap(jobDeciding, jobStopped) && job.phase.Load() == jobPushing {
			return false
		}
	}
	sv.stopDeliveries(id)
	return true
}

// verifyReject returns a verifying lane to its worker with feedback; the
// kernel fails it past the bound, keeping the feedback as the evidence (see
// take). reason is the one-line cause for the audit trail and the failed lane.
func (sv *Supervisor) verifyReject(l *store.Lane, feedback, reason string) (app.Step, app.Change, error) {
	l.VerifyStep = ""
	return app.Step{Kind: app.BackToWorker, Reason: reason, Feedback: feedback}, nil, nil
}

// queueDeliver queues the next kernel.deliver for l's current run after a
// verification step. Each round has its own, so an earlier round's never
// stands in for it.
func (sv *Supervisor) queueDeliver(tx *sql.Tx, l *store.Lane) error {
	_, _, err := store.InsertEvent(tx, sv.now(), store.NewEvent{Source: "kernel", Type: "kernel.deliver", LaneID: l.ID,
		RunID: l.CurrentRunID, DedupKey: fmt.Sprintf("deliver:%s:%d:r%d", l.ID, l.CurrentRunID, l.VerifyRound),
		Payload: deliverPayload{Summary: l.Summary}})
	return err
}

// checkedPayload is how a lane's checks went.
type checkedPayload struct {
	Round  int                 `json:"round"`
	Head   string              `json:"head"`
	Key    string              `json:"key"` // CheckKey of the head and the commands run
	Result devlane.CheckResult `json:"result"`
	Error  string              `json:"error,omitempty"` // the checks could not run at all
}

func (sv *Supervisor) checked(ev *store.Event, l *store.Lane) (app.Step, app.Change, error) {
	var p checkedPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return app.Step{}, nil, reject("bad payload: %v", err)
	}
	if l.State != string(lane.Verifying) || l.VerifyStep != StepChecks || l.VerifyRound != p.Round || ev.RunID != l.CurrentRunID {
		return app.Step{}, nil, reject("stale: checks of round %d; the lane is %s, step %q, round %d", p.Round, l.State,
			l.VerifyStep, l.VerifyRound)
	}
	ran := p.Result.Command != ""
	// The checks ran when they passed or a command failed by itself, even if
	// the kernel then could not clean up after them.
	first := func() {
		switch {
		case l.FirstCheck != "":
		case p.Result.Passed:
			l.FirstCheck = "pass"
		case ran && p.Result.Missing == "":
			l.FirstCheck = "fail"
		}
	}
	if p.Error != "" || p.Result.Missing != "" {
		// Not the worker's to fix: fail the lane at once, for the captain to
		// fix the cause and retry.
		why := p.Result.Summary()
		if p.Error != "" {
			why = p.Error
			if ran {
				why += "; before that, " + p.Result.Summary()
			}
		}
		why = "checks could not run: " + why
		return app.Step{Kind: app.BackToWorkerFinal, Result: why, Detail: why}, func(tx *sql.Tx) error {
			first()
			l.VerifyStep = ""
			l.OutcomeReason = why
			if ran {
				l.Feedback = p.Result.Feedback()
			}
			return nil
		}, nil
	}
	if p.Result.Base.PreExisting() {
		st, park, err := sv.baseRedPark(ev, l, p)
		return st, func(tx *sql.Tx) error { first(); return park(tx) }, err
	}
	if !p.Result.Passed {
		st, _, err := sv.verifyReject(l, p.Result.Feedback(), p.Result.Summary())
		return st, func(*sql.Tx) error { first(); return nil }, err
	}
	return app.Step{Kind: app.Wait, Result: p.Result.Summary()}, func(tx *sql.Tx) error {
		first()
		l.CheckedHead, l.VerifyStep = p.Key, ""
		if err := store.SaveLane(tx, l, sv.now()); err != nil {
			return err
		}
		if err := sv.audit(tx, l, ev.RunID, ev.ID, "checks_passed", p.Result.Summary()); err != nil {
			return err
		}
		return sv.queueDeliver(tx, l)
	}, nil
}

// ChecksPassed reports whether l's checks last passed on head with the
// commands plan runs now.
func ChecksPassed(l *store.Lane, plan devlane.Plan, head string) bool {
	return head != "" && len(plan.Checks) > 0 && l.CheckedHead == PlanKey(head, plan)
}

// PlanKey is the CheckKey of plan p's checks on head. A plan that may skip
// test checks on a docs-only change folds its docs paths and test checks
// in, so changing either undoes the passes made under the old ones.
func PlanKey(head string, p devlane.Plan) string {
	cmds := p.Checks
	if len(p.DocsPaths) > 0 && len(p.TestChecks) > 0 {
		cmds = append(slices.Clone(cmds), "docs_paths: "+strings.Join(p.DocsPaths, "\x01"),
			"test_checks: "+strings.Join(p.TestChecks, "\x01"))
	}
	return CheckKey(head, cmds)
}

// CheckKey names a pass of checks cmds on commit head, so a pass counts only
// for the same commit and the same commands.
func CheckKey(head string, cmds []string) string {
	h := sha256.Sum256([]byte(strings.Join(cmds, "\x00")))
	return head + " " + hex.EncodeToString(h[:6])
}

// checkJob is a lane's checks running in the background. It stays in
// sv.checks after it ends, until its lane moves on, so a result the tick has
// not handled yet does not start the same checks again.
type checkJob struct {
	round  int
	cancel context.CancelFunc
	done   chan struct{}
}

func (j *checkJob) ended() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// startChecks starts the checks of each verifying lane that waits on them and
// has none for its round: just asked for, or left by a supervisor that
// stopped. They run off the tick, which must not wait minutes for a test
// suite. Checks of a lane that moved on are stopped, and the lane's next ones
// wait for them to end.
func (sv *Supervisor) startChecks() error {
	lanes, err := store.ListLanes(sv.S.DB, string(lane.Verifying))
	if err != nil {
		return err
	}
	want := map[string]*store.Lane{}
	for i := range lanes {
		if lanes[i].VerifyStep == StepChecks {
			want[lanes[i].ID] = &lanes[i]
		}
	}
	sv.checksMu.Lock()
	defer sv.checksMu.Unlock()
	for id, job := range sv.checks {
		if l := want[id]; l != nil && l.VerifyRound == job.round {
			continue
		}
		job.cancel()
		if job.ended() {
			delete(sv.checks, id)
		}
	}
	// A lane's checks load the host like a worker, so the gate holds them
	// back the same way, oldest lane first. They don't count toward the
	// cap: the lane's worker has ended. Lanes come in submit order, so
	// those that ask in the same tick get check slots first come, first
	// served.
	busy := -1
	for _, l := range lanes {
		id := l.ID
		if want[id] == nil || sv.checks[id] != nil {
			continue
		}
		if busy < 0 && sv.cfg.Gate.On() {
			runs, err := store.UnendedRuns(sv.S.DB)
			if err != nil {
				return err
			}
			busy = len(runs) + len(sv.preps) + sv.runningMerged()
			for _, j := range sv.checks {
				if !j.ended() {
					busy++
				}
			}
		}
		if why := sv.gated(busy); why != "" {
			sv.gate.checks, sv.gate.checksWhy = append(sv.gate.checks, id), why
			continue
		}
		r, err := store.GetRun(sv.S.DB, want[id].CurrentRunID)
		if err != nil {
			return err
		}
		sv.runChecks(want[id], filepath.Join(sv.runDir(id, r.Incarnation), devlane.CheckLog))
		busy++
		sv.started()
	}
	return nil
}

// runChecks starts l's checks; sv.checksMu is held.
func (sv *Supervisor) runChecks(l *store.Lane, logPath string) {
	// The head advance saw: a check that committed before a crash must not
	// move it.
	head, perr := l.VerifyHead, error(nil)
	if head == "" {
		head, perr = devlane.Head(devlane.LaneWorktree(l))
	}
	// Detection reads the worktree, which checks cut off by a crash may have
	// changed.
	var p devlane.Plan
	if perr == nil {
		_, perr = devlane.ResetTo(devlane.LaneWorktree(l), head)
	}
	if perr == nil {
		p, perr = sv.plan(l)
	}
	ctx, cancel := context.WithCancel(context.Background())
	job := &checkJob{round: l.VerifyRound, cancel: cancel, done: make(chan struct{})}
	sv.checks[l.ID] = job
	sv.logf("lane %s: running checks: %s", l.ID, p.Describe())
	// In line now, under checksMu, so slots go in the order lanes asked.
	var slot *slotTicket
	if perr == nil && len(p.Missing) == 0 && len(p.Checks) > 0 {
		slot = sv.checkSlots.join()
	}
	go func() {
		defer close(job.done)
		defer cancel()
		if slot != nil {
			defer sv.checkSlots.leave(slot)
		}
		out := checkedPayload{Round: l.VerifyRound, Head: head, Key: PlanKey(head, p)}
		var err error
		switch {
		case perr != nil:
			err = perr
		case len(p.Missing) > 0:
			// A detected stack whose tool is missing fails the checks by name,
			// instead of being skipped.
			out.Result = p.Missing[0].Result(logPath)
		case !sv.awaitCheckSlot(ctx, l, slot):
			// Stopped while waiting, which the check below returns on.
		default:
			// The time limit starts here, so waiting for a slot doesn't use it.
			cmds, skipped, note := laneCmds(ctx, l, head, p)
			out.Result, err = devlane.RunLaneChecks(ctx, devlane.LaneWorktree(l), head, cmds, note, logPath, p.Timeout, sv.cfg.Go)
			out.Result.Skipped = skipped
			if err == nil && !out.Result.Passed {
				out.Result.Base = sv.rerunOnBase(ctx, l, head, cmds, out.Result, p.Timeout)
			}
		}
		if ctx.Err() != nil {
			return // stopped: the lane moved on, or the supervisor is closing
		}
		if err != nil {
			out.Error = err.Error()
		}
		if _, _, err := store.InsertEvent(sv.S.DB, sv.now(), store.NewEvent{Source: "kernel", Type: "kernel.checked",
			LaneID: l.ID, RunID: l.CurrentRunID, DedupKey: fmt.Sprintf("checked:%s:%d", l.ID, l.VerifyRound),
			Payload: out}); err != nil {
			sv.logf("lane %s: checks result lost, so they run again: %v", l.ID, err)
			sv.checksMu.Lock()
			if sv.checks[l.ID] == job {
				delete(sv.checks, l.ID)
			}
			sv.checksMu.Unlock()
		}
	}()
}

// rerunOnBase runs the Go tests that failed in res, l's checks cmds on head,
// again on l's base, as devlane.BaseRerun says when, and notes at the end of
// the checks' log how that went. It holds the checks' slot meanwhile.
func (sv *Supervisor) rerunOnBase(ctx context.Context, l *store.Lane, head string, cmds []string, res devlane.CheckResult,
	limit time.Duration) *devlane.BaseTests {
	b, why := devlane.BaseRerun{Lane: l, Head: head, Result: res, Cmds: cmds, Tree: filepath.Join(sv.cfg.Home, "runs", l.ID, "base"),
		Log: filepath.Join(filepath.Dir(res.Log), devlane.BaseCheckLog), Timeout: min(sv.cfg.BaseRerunTimeout, limit),
		Go: sv.cfg.Go}.Run(ctx)
	var note string
	switch {
	case ctx.Err() != nil:
		return nil
	case b != nil:
		note = fmt.Sprintf("[the failed tests, run again on %s at %s: %s; log %s]\n", l.BaseBranch, b.SHA,
			b.Text(), b.Log)
	case why != "":
		note = "[the failed tests were not run again on the lane's base: " + why + "]\n"
	default:
		return nil
	}
	sv.logf("lane %s: %s", l.ID, strings.TrimSpace(note))
	if f, err := os.OpenFile(res.Log, os.O_APPEND|os.O_WRONLY, 0); err == nil {
		f.WriteString("\n" + note)
		f.Close()
	}
	return b
}

// awaitCheckSlot waits until slot holds a check slot, and reports false if
// ctx ends first. While it waits, l's activity says so. Checks with no
// commands take no slot, and their nil slot needs no wait.
func (sv *Supervisor) awaitCheckSlot(ctx context.Context, l *store.Lane, slot *slotTicket) bool {
	if slot == nil {
		return true
	}
	select {
	case <-slot.ready:
		if l.CheckWait != 0 {
			// A supervisor that died while these checks waited left the
			// mark, which would read as waiting while they run.
			sv.clearCheckWait(l)
		}
		return true
	default:
	}
	sv.logf("lane %s: checks wait for a check slot (%d run at once)", l.ID, sv.cfg.MaxChecks)
	if err := store.SetCheckWait(sv.S.DB, l.ID, l.VerifyRound); err != nil {
		sv.logf("lane %s: recording the wait for a check slot: %v", l.ID, err)
	}
	defer sv.clearCheckWait(l)
	select {
	case <-slot.ready:
		return true
	case <-ctx.Done():
		return false
	}
}

func (sv *Supervisor) clearCheckWait(l *store.Lane) {
	if err := store.SetCheckWait(sv.S.DB, l.ID, 0); err != nil {
		sv.logf("lane %s: clearing the wait for a check slot: %v", l.ID, err)
	}
}

// laneCmds is which of p's checks l runs on head, which it skips (its test
// checks, when every path the lane changes is a docs path), and the note
// checks.log starts with about them.
func laneCmds(ctx context.Context, l *store.Lane, head string, p devlane.Plan) (cmds, skip []string, note string) {
	if len(p.DocsPaths) == 0 || len(p.TestChecks) == 0 {
		return p.Checks, nil, ""
	}
	files, err := devlane.ChangedPaths(ctx, l, head)
	if err != nil {
		return p.Checks, nil, fmt.Sprintf("[could not list the changed paths, so every check runs: %v]\n\n", err)
	}
	if skip = p.DocsSkip(files); len(skip) == 0 {
		return p.Checks, nil, ""
	}
	for _, c := range p.Checks {
		if !slices.Contains(skip, c) {
			cmds = append(cmds, c)
		}
	}
	return cmds, skip, devlane.DocsSkipNote(files, skip)
}

// stopChecks stops lane id's checks, if any run, and waits for them to end,
// so nothing writes in the worktree after.
func (sv *Supervisor) stopChecks(id string) {
	sv.checksMu.Lock()
	job := sv.checks[id]
	delete(sv.checks, id)
	sv.checksMu.Unlock()
	if job != nil {
		job.cancel()
		<-job.done
	}
}

func (sv *Supervisor) stopAllChecks() {
	sv.checksMu.Lock()
	ids := make([]string, 0, len(sv.checks))
	for id := range sv.checks {
		ids = append(ids, id)
	}
	sv.checksMu.Unlock()
	for _, id := range ids {
		sv.stopChecks(id)
	}
}

// VerifyActivity says what a verifying lane waits on.
func VerifyActivity(l *store.Lane) string {
	switch l.VerifyStep {
	case StepChecks:
		if l.CheckWait != 0 && l.CheckWait == l.VerifyRound {
			return "waiting for a check slot"
		}
		return "running checks"
	case StepReview:
		return "in review by lane " + l.ReviewLane
	case StepJudge:
		return "waiting on the kernel's judge about lane " + l.ReviewLane + "'s review"
	}
	return "delivering"
}
