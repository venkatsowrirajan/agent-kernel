package supervisor

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The forge poller reads each delivered lane's PR, in repos that turn it on,
// and raises decisions from what it sees. It only reads the forge, calls no
// model, and moves no lane; see docs/checks-and-review.md.
//
// A lane the kernel follows (docs/internals.md, "Following a PR") is read
// whatever the repo's poller switch says. What a read of it shows moves the
// lane in the same transaction that saves the read: a new review comment,
// failing check or conflict sends it back to its worker, a merge closes it
// through cleanup.

// SourceForge marks a decision the forge poller raised.
const SourceForge = "forge"

const (
	forgeParallel   = 2 // PR reads and thread-reply jobs at once
	forgeTimeout    = 2 * time.Minute
	forgeMaxBackoff = 30 * 60 // seconds between reads of a PR that keeps failing
	forgeHoldMin    = 5 * 60  // first pause on a rate limit, doubling
	forgeHoldMax    = 60 * 60

	// A PR whose reads find nothing (HTTP 404) this many times in a row, and
	// for at least forgeNotFoundAge since its last good read, is no longer
	// read. Both, so a brief forge outage or a PR GitHub has yet to show
	// never trips it.
	forgeNotFoundReads = 20
	forgeNotFoundAge   = 24 * 60 * 60
)

type forgeJob struct {
	dirty  string
	prURL  string
	cancel context.CancelFunc
	done   chan struct{}
	st     *devlane.PRStatus // set before done closes
	err    error
	follow *followJob // for a followed lane
}

// followJob is the extra forge work for a followed lane: replies to post,
// and the logs of new failing runs on its delivered head.
type followJob struct {
	lane    store.Lane
	host    string
	login   string // the login replies are posted as, which only marks a comment as the kernel's
	who     string // the key login is cached under in sv.forgeLogins; "" caches nothing
	head    string
	seen    devlane.FollowSeen
	replies []store.Effect
	posted  []store.Effect   // reply effects now on the PR
	logs    map[int64]string // by run id
	notes   []string         // what failed, for the log
	base    *baseRead        // the base's failing checks, nil when not read
	// defBase is the repo's default base branch, "" until known. retarget
	// is the PR's base when the PR, at the delivered head, moved from the
	// lane's base to defBase, as a stacked PR does once its parent merges.
	defBase  string
	retarget string
	// reruns are the CI job reruns this read makes, and rerunOut what came
	// of them. jobs are the jobs it read of runs that failed, by run id,
	// and queued says the read's transaction recorded a rerun to make.
	reruns   []rerunCall
	rerunOut []rerunResult
	jobs     map[int64][]devlane.CIJob
	queued   bool
}

func (j *forgeJob) ended() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// forgeOn reports whether l's repo turns the poller on. known is false when
// its settings didn't load, which reads nothing but settles nothing either.
func (sv *Supervisor) forgeOn(l *store.Lane) (on, known bool) {
	rc, err := devlane.LoadRepoConfig(sv.S.DB, l.Repo)
	if err != nil {
		sv.logf("lane %s: no forge reads: %v", l.ID, err)
		return false, false
	}
	return rc.Judge != nil && rc.Judge.Forge, true
}

// forgeSetting is a repo's poller switch, as forgeOn read it.
type forgeSetting struct{ on, known bool }

// pollForge takes the results of PR reads that ended and starts the reads
// that are due. A forge that can't read PRs polls nothing.
func (sv *Supervisor) pollForge() error {
	w, ok := sv.cfg.Forge.(devlane.PRWatcher)
	if !ok {
		return nil
	}
	if err := sv.pollNotifications(); err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(sv.forgeJobs)) {
		job := sv.forgeJobs[id]
		if !job.ended() {
			continue
		}
		delete(sv.forgeJobs, id)
		if sv.runCtx().Err() != nil {
			continue // stopping: the read was cut short
		}
		if err := sv.forgeRead(id, job); err != nil {
			return err
		}
	}
	now := sv.now()
	if now < sv.forgeHold || sv.runCtx().Err() != nil || sv.forgeBusy() >= forgeParallel {
		return nil
	}
	lanes, err := store.ForgeDue(sv.S.DB, now)
	if err != nil {
		return err
	}
	on := map[string]forgeSetting{} // by repo
	for i := range lanes {
		l := &lanes[i]
		if sv.forgeBusy() >= forgeParallel {
			break
		}
		if sv.forgeJobs[l.ID] != nil {
			continue
		}
		if watchingFollow(l) {
			due, err := sv.notificationDue(l, now)
			if err != nil {
				return err
			}
			if !due {
				continue
			}
			if err := sv.startFollow(w, l); err != nil {
				return err
			}
			continue
		}
		if sv.forgeSkip[l.ID] > now {
			continue
		}
		set, seen := on[l.Repo]
		if !seen {
			set.on, set.known = sv.forgeOn(l)
			on[l.Repo] = set
		}
		if !set.on && set.known && l.State == string(lane.Closed) {
			// Nothing reads a closed lane's PR in a repo with the poller off,
			// so its record ends here, the one an older ak left open too.
			// One the poller reads ends when the PR merges or closes. Settings
			// that don't load end nothing: they may say on once fixed.
			ended, err := store.FinishForgePR(sv.S.DB, l.ID, l.PRURL)
			if err != nil {
				return err
			}
			if ended {
				sv.logf("lane %s: closed, and its repo's poller is off, so the kernel stops reading %s", l.ID, l.PRURL)
				continue
			}
		}
		if !set.on {
			// Asked again later, so turning the switch on needs no restart.
			sv.forgeSkip[l.ID] = now + sv.cfg.ForgeEvery
			continue
		}
		sv.startForge(w, l)
	}
	return nil
}

func (sv *Supervisor) startForge(w devlane.PRWatcher, l *store.Lane) {
	sv.startForgeJob(w, l, nil)
}

func (sv *Supervisor) startForgeJob(w devlane.PRWatcher, l *store.Lane, fj *followJob) {
	ctx, cancel := context.WithTimeout(sv.runCtx(), forgeTimeout)
	job := &forgeJob{prURL: l.PRURL, cancel: cancel, done: make(chan struct{}), follow: fj}
	job.dirty, _, _ = store.MetaValue(sv.S.DB, "pr_dirty:"+l.ID)
	sv.forgeJobs[l.ID] = job
	dir := l.Repo
	snapshot := *l
	go func() {
		defer close(job.done)
		defer cancel()
		job.st, job.err = sv.readPR(ctx, &snapshot, w)
		if job.err == nil {
			job.prURL = snapshot.PRURL
		}
		if job.err == nil && fj != nil {
			if tf, ok := w.(devlane.PRThreadForge); ok && job.st.State == "OPEN" {
				job.st.Threads, job.err = tf.ReviewThreads(ctx, dir, job.prURL)
				if job.err != nil {
					return
				}
				if job.st.Threads == nil {
					job.st.Threads = []devlane.PRThread{}
				}
			}
			f := w.(devlane.PRFollower)
			if fj.login == "" {
				if fj.login, job.err = f.Login(ctx, dir, fj.host); job.err != nil {
					job.err = fmt.Errorf("reading who the kernel posts as: %w", job.err)
					return
				}
			}
			fj.retargeted(dir, job.st)
			fj.run(ctx, f, dir, job.prURL, job.st)
			if jr, ok := w.(devlane.JobRerunner); ok && fj.lane.State == string(lane.Following) {
				fj.rerunJobs(ctx, jr, dir, job.prURL, job.st)
			}
			sv.readBase(ctx, w, dir, job.prURL, job.st, fj)
		}
	}()
}

// stopForge stops the PR reads and waits for them to end.
func (sv *Supervisor) stopForge() {
	for _, j := range sv.notificationJobs {
		j.cancel()
		<-j.done
	}
	for _, j := range sv.loginJobs {
		j.cancel()
		<-j.done
	}
	for _, job := range sv.forgeJobs {
		job.cancel()
		<-job.done
		if err := sv.unsentReruns(sv.S.DB, job.follow); err != nil {
			sv.logf("putting back CI reruns: %v", err)
		}
	}
}

func (sv *Supervisor) forgeBusy() int {
	n := len(sv.forgeJobs)
	for _, job := range sv.deliveries {
		if job.forgeWrite {
			n++
		}
	}
	return n
}

func (sv *Supervisor) forgeResult(err error) {
	now := sv.now()
	switch {
	case errors.Is(err, devlane.ErrRateLimited) && now >= sv.forgeHold:
		sv.forgeHoldFor = min(max(sv.forgeHoldFor*2, forgeHoldMin), forgeHoldMax)
		sv.forgeHold = now + sv.forgeHoldFor
		sv.logf("forge rate limit: no forge reads or thread replies for %ds", sv.forgeHoldFor)
	case err == nil:
		sv.forgeHoldFor = 0
	}
}

// forgeRead records a read of lane laneID's PR and raises what it shows.
func (sv *Supervisor) forgeRead(laneID string, job *forgeJob) error {
	now := sv.now()
	sv.forgeResult(job.err)
	return sv.S.Tx(func(tx *sql.Tx) error {
		l, err := store.GetLane(tx, laneID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		jobURL, urlErr := store.CanonicalLanePRURL(tx, laneID, job.prURL)
		if urlErr != nil {
			return urlErr
		}
		if err != nil || l.PRURL != jobURL {
			return err // a new PR is due a read of its own
		}
		f, err := store.GetForgePR(tx, l.ID)
		if errors.Is(err, store.ErrNotFound) || err == nil && f.PRURL != l.PRURL {
			f, err = &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL}, nil
		}
		if err != nil {
			return err
		}
		f.PolledAt = now
		if fj := job.follow; fj != nil && fj.login != "" && fj.who != "" {
			sv.forgeLogins[fj.who] = fj.login
		}
		// A lane parked on its PR waits for the captain, or a merge or close.
		every := sv.cfg.ForgeEvery
		if l.State == string(lane.Following) {
			every = sv.cfg.FollowEvery
		}
		if job.err != nil {
			if err := sv.unsentReruns(tx, job.follow); err != nil {
				return err
			}
			f.LastError = clipLine(job.err.Error(), 400)
			if errors.Is(job.err, devlane.ErrRateLimited) {
				// Not this PR's fault: it waits out the hold like every other.
				f.NextAt = sv.forgeHold
				return store.SaveForgePR(tx, f)
			}
			f.Failures++
			f.NextAt = now + min(every<<min(f.Failures, 10), max(forgeMaxBackoff, every))
			sv.logf("lane %s: reading %s failed (%d in a row): %v", l.ID, l.PRURL, f.Failures, job.err)
			if !errors.Is(job.err, devlane.ErrPRNotFound) {
				f.NotFound, f.NotFoundSince = 0, 0
				return store.SaveForgePR(tx, f)
			}
			if f.NotFound == 0 {
				f.NotFoundSince = now
			}
			f.NotFound++
			if !prGone(f, now) {
				return store.SaveForgePR(tx, f)
			}
			f.Finished = true
			if err := store.SaveForgePR(tx, f); err != nil {
				return err
			}
			why := notFoundText(f, now)
			sv.logf("lane %s: %s", l.ID, why)
			return sv.audit(tx, l, 0, 0, AuditPRNotFound, why)
		}
		st := job.st
		if _, err := tx.Exec(`DELETE FROM meta WHERE key = ? AND value = ?`, "pr_dirty:"+l.ID, job.dirty); err != nil {
			return err
		}
		// Unknown changes nothing: a mergeable GitHub is still working out
		// keeps the last answer for the same head and base.
		prev := DecodePRStatus(f.Status)
		if st.Mergeable == nil && prev != nil && prev.Head == st.Head && prev.BaseSHA == st.BaseSHA {
			st.Mergeable = prev.Mergeable
		}
		// A head two reads in a row show has settled: the unreviewed-head item
		// waits for that, so a push mid-round raises nothing.
		if prev != nil && prev.Head == st.Head && f.StableHead != st.Head {
			f.StableHead, f.StableAt = st.Head, now
		}
		b, err := json.Marshal(st.Bounded())
		if err != nil {
			return err
		}
		f.Status, f.ReadAt, f.Failures, f.LastError, f.NotFound, f.NotFoundSince = string(b), now, 0, "", 0, 0
		f.NextAt, f.Finished = now+every, st.State != "OPEN"
		if err := store.SaveForgePR(tx, f); err != nil {
			return err
		}
		if job.follow != nil {
			for _, e := range job.follow.posted {
				if err := store.FinishEffect(tx, now, e.ID, "done", l.PRURL, e.Detail); err != nil {
					return err
				}
			}
			for _, n := range job.follow.notes {
				sv.logf("lane %s: %s", l.ID, n)
			}
			if err := sv.finishReruns(tx, l, job.follow); err != nil {
				return err
			}
		}
		if watchingFollow(l) || job.follow != nil {
			if err := sv.followRead(tx, l, st, job.follow); err != nil || job.follow == nil || !job.follow.queued {
				return err
			}
			// The rerun it recorded is made by the next read, due now.
			f.NextAt = now
			return store.SaveForgePR(tx, f)
		}
		if f.Finished {
			return sv.audit(tx, l, 0, 0, "forge_done", fmt.Sprintf("%s is %s; the kernel stops reading it", l.PRURL,
				strings.ToLower(st.State)))
		}
		return sv.raiseForge(tx, l, st)
	})
}

// AuditPRNotFound is the audit action for a PR the poller stopped reading
// because the forge kept finding no such PR.
const AuditPRNotFound = "forge_not_found"

// AuditPRResumed is the audit action for follow_lane resuming the reads of a
// PR the poller stopped reading as not found.
const AuditPRResumed = "forge_resumed"

// notFoundStop reports whether f records the poller stopping its reads of
// lane l's PR because the forge kept finding no such PR.
func notFoundStop(f *store.ForgePR, l *store.Lane) bool {
	return f.Finished && f.PRURL == l.PRURL && prGone(f, f.PolledAt)
}

// prGone reports whether f's PR has been not found long enough to stop
// reading it: forgeNotFoundReads reads in a row, and forgeNotFoundAge since
// the last good read, or since the first of them when there was none.
func prGone(f *store.ForgePR, now int64) bool {
	since := f.ReadAt
	if since == 0 {
		since = f.NotFoundSince
	}
	return f.NotFound >= forgeNotFoundReads && now-since >= forgeNotFoundAge
}

// notFoundText says why the poller stopped reading f's PR, and how to resume.
func notFoundText(f *store.ForgePR, now int64) string {
	last := "never read"
	if f.ReadAt > 0 {
		last = fmt.Sprintf("last read %.1fh ago", float64(now-f.ReadAt)/3600)
	}
	return fmt.Sprintf("%s is not found or not visible to this account (%d reads in a row, %s); "+
		"the kernel stops reading it. follow_lane resumes reading it", f.PRURL, f.NotFound, last)
}

// notFoundItems lists the PRs the poller stopped reading as not found. Each
// shows until the captain resumes reading it.
func notFoundItems(q store.Q, views []LaneView) ([]AttentionItem, error) {
	var items []AttentionItem
	for i := range views {
		v := &views[i]
		if v.PRURL == "" || v.ReviewOf != "" || v.JudgeOf != "" {
			continue
		}
		f, err := store.GetForgePR(q, v.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !notFoundStop(f, &v.Lane) {
			continue
		}
		items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%s:%d", AttnPRNotFound, v.ID, f.PolledAt),
			Kind: AttnPRNotFound, Lane: v, Judge: &JudgeItem{Lead: notFoundText(f, f.PolledAt), Words: f.LastError}})
	}
	return items, nil
}

// DecodePRStatus reads a stored PR read, or nil for none.
func DecodePRStatus(s string) *devlane.PRStatus {
	var st devlane.PRStatus
	if s == "" || json.Unmarshal([]byte(s), &st) != nil {
		return nil
	}
	return &st
}

// DeliveredHead is the commit the kernel last pushed for lane id, or "".
func DeliveredHead(q store.Q, id string) (string, error) {
	head, _, err := Delivery(q, id)
	return head, err
}

// Delivery is the head the kernel last pushed or adopted for lane id, or a
// review-only lane last saw, and when, or "" and 0 when it has none.
func Delivery(q store.Q, id string) (string, int64, error) {
	effs, err := store.LaneEffects(q, id)
	if err != nil {
		return "", 0, err
	}
	for i := len(effs) - 1; i >= 0; i-- {
		if e := effs[i]; (e.Kind == "push" || e.Kind == "adopt" || e.Kind == "review_head") && e.Status == "done" {
			return e.ExternalID, e.UpdatedAt, nil
		}
	}
	return "", 0, nil
}

// prFacts is what a PR read says about the lane's delivery.
type prFacts struct {
	// matches: the PR is at the head the kernel delivered, from the lane's
	// branch into its base.
	matches bool
	// pushFails are the failed push runs of the lane's branch on the head,
	// otherRuns every other failing workflow run (neither holds a NotRun
	// run, which counts as pending), and otherChecks the names
	// of the failing check runs and statuses. A pull_request run counts only
	// if GitHub lists this PR, into the lane's base, among the open PRs at
	// its head.
	pushFails   []devlane.CIRun
	otherRuns   []devlane.CIRun
	otherChecks []string
	green       bool
	// ciGreen: green but for mergeability.
	ciGreen bool
	// changesAsked: an author's latest deciding review requests changes.
	changesAsked bool
}

func (f prFacts) failing() bool { return len(f.pushFails)+len(f.otherRuns)+len(f.otherChecks) > 0 }

// failNames names every failing check, push runs first.
func (f prFacts) failNames() []string {
	var out []string
	for _, r := range append(slices.Clip(f.pushFails), f.otherRuns...) {
		out = append(out, r.Name)
	}
	return append(out, f.otherChecks...)
}

// PREvidence is what a PR read says for and against a lane's head.
type PREvidence struct {
	// Green: the read shows head green, as a merge_ready item needs it.
	Green bool
	// CIGreen: CI alone is green on head, whatever the forge says of
	// mergeability.
	CIGreen bool
	// Failing: a check on the PR fails.
	Failing bool
	// ChangesAsked: a reviewer's latest deciding review requests changes.
	ChangesAsked bool
	// Conflict: the forge says the PR can't merge cleanly.
	Conflict bool
}

// PRChecks is the evidence read st gives l's delivered head, from the facts
// the supervisor acts on.
func PRChecks(st *devlane.PRStatus, l *store.Lane, head string) PREvidence {
	f := factsOf(st, l, head)
	return PREvidence{Green: f.green, CIGreen: f.ciGreen, Failing: f.failing(), ChangesAsked: f.changesAsked,
		Conflict: st.Mergeable != nil && !*st.Mergeable}
}

func factsOf(st *devlane.PRStatus, l *store.Lane, head string) prFacts {
	f := prFacts{matches: st.State == "OPEN" && head != "" && st.Head == head && st.Base == l.BaseBranch &&
		st.Branch == l.Branch}
	_, _, prNum, _ := devlane.ParsePRURL(l.PRURL)
	ours := devlane.RunPR{Number: prNum, Base: l.BaseBranch}
	pushPassed, prPassed, pending := false, false, false
	for _, r := range st.Runs {
		push := r.Event == "push" && r.Branch == l.Branch
		// GitHub lists every open PR at the run's head, not the one that
		// started it, so only a run listing this PR alone can make it green.
		pr := r.Event == "pull_request" && slices.Contains(r.PRs, ours)
		mine := pr && len(r.PRs) == 1
		switch {
		case r.Event == "pull_request" && !pr: // another PR's or base's run says nothing of this one
		case r.Result == devlane.CIFail && r.NotRun:
			// GitHub failed it only for jobs no runner took: that says
			// nothing of the code, so it's pending a rerun, not failed.
			pending = true
		case r.Result == devlane.CIFail && push:
			f.pushFails = append(f.pushFails, r)
		case r.Result == devlane.CIFail:
			f.otherRuns = append(f.otherRuns, r)
		case r.Result == devlane.CIPending, (push || pr) && r.Result != devlane.CIPass:
			pending = true
		case r.Result == devlane.CIPass && push:
			pushPassed = true
		case r.Result == devlane.CIPass && mine:
			prPassed = true
		}
	}
	passed := map[string][]devlane.CICheck{}
	for _, c := range st.Checks {
		if c.Result == devlane.CIPass {
			passed[c.Name] = append(passed[c.Name], c)
		}
		// A workflow run already counts its jobs' check runs.
		if c.App == devlane.ActionsApp {
			continue
		}
		switch c.Result {
		case devlane.CIFail:
			f.otherChecks = append(f.otherChecks, c.Name)
		case devlane.CIPending:
			pending = true
		}
	}
	required, pinned := st.RequiredKnown, false
	for _, r := range st.Required {
		ok := false
		for _, c := range passed[r.Context] {
			if r.AppID <= 0 || c.AppID == r.AppID {
				ok = true
			}
		}
		required = required && ok
		// A check any source may post can't be what makes a head green.
		pinned = pinned || ok && r.AppID > 0
	}
	latest := map[string]string{}
	for _, r := range st.Reviews {
		switch r.State {
		case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
			latest[r.Author] = r.State
		}
	}
	for _, s := range latest {
		f.changesAsked = f.changesAsked || s == "CHANGES_REQUESTED"
	}
	f.ciGreen = f.matches && !f.failing() && !pending && required && (pushPassed || prPassed || pinned)
	f.green = f.ciGreen && st.Mergeable != nil && *st.Mergeable
	return f
}

// counted reports whether a forge review raises review_done: a changes
// request, or a review that says something, from anyone but the PR's author.
// The author's thread replies are reviews too, and the PR's author is the
// user, whose own words need no item.
func counted(r devlane.PRReview, prAuthor string) bool {
	if prAuthor != "" && r.Author == prAuthor {
		return false
	}
	switch r.State {
	case "CHANGES_REQUESTED":
		return true
	case "APPROVED", "COMMENTED":
		return r.Body != "" || len(r.Comments) > 0
	}
	return false
}

// raiseForge raises the decisions a read of l's open PR shows. Each has an
// occurrence from what was seen, so the next read raises it again only if
// something changed. CI and conflicts count only for a done or closed lane,
// and forge reviews also for a failed one. A closed lane's green CI never
// shows as merge advice, and its other items show only while closedReadLive
// holds.
func (sv *Supervisor) raiseForge(q store.Q, l *store.Lane, st *devlane.PRStatus) error {
	s := lane.State(l.State)
	if s != lane.Done && s != lane.Closed && s != lane.Failed {
		return nil
	}
	head, err := DeliveredHead(q, l.ID)
	if err != nil {
		return err
	}
	raise := func(class, subject, occurrence string) error {
		return sv.raise(q, l, 0, decidePayload{Class: class, Source: SourceForge, PRURL: l.PRURL, Head: subject,
			Occurrence: occurrence})
	}
	if s != lane.Failed && head != "" {
		f := factsOf(st, l, head)
		r10 := "r10:" + st.Head + ":" + head
		conflict := st.Mergeable != nil && !*st.Mergeable
		switch {
		case !f.matches:
			// Rule 10: not what the kernel delivered, so it goes to the captain.
			if f.failing() {
				if err := raise(ClassCIRed, st.Head, r10); err != nil {
					return err
				}
			}
			if conflict {
				if err := raise(ClassMergeConflict, st.Head, r10); err != nil {
					return err
				}
			}
		default:
			for _, r := range f.pushFails {
				if err := raise(ClassCIRed, head, fmt.Sprintf("%s:%d:%d", head, r.ID, r.Attempt)); err != nil {
					return err
				}
			}
			if len(f.otherRuns)+len(f.otherChecks) > 0 {
				if err := raise(ClassCIRed, head, r10); err != nil {
					return err
				}
			}
			if conflict {
				if err := raise(ClassMergeConflict, head, head); err != nil {
					return err
				}
			}
			if f.green && !f.changesAsked {
				if err := raise(ClassCIGreen, head, head); err != nil {
					return err
				}
			}
		}
	}
	for _, r := range st.Reviews {
		if counted(r, st.Author) {
			if err := raise(ClassReviewDone, r.CommitID, fmt.Sprintf("forge:%d", r.ID)); err != nil {
				return err
			}
		}
	}
	return nil
}

// forgeRule is the rule tier for the poller's decisions. Until a model tier
// exists, everything but a green head goes to the captain.
func (sv *Supervisor) forgeRule(d decision) (store.Verdict, error) {
	p := d.p
	v := store.Verdict{Action: "escalate", Confidence: "high", Status: store.VerdictApplied}
	sentOn, hold := false, ""
	if p.Class == ClassCIGreen {
		var err error
		if hold, err = ReviewHold(sv.S.DB, d.l, sv.now()); err != nil {
			return v, err
		}
		if d.l.ProceedVerdict != 0 {
			pv, err := store.GetVerdict(sv.S.DB, d.l.ProceedVerdict)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return v, err
			}
			sentOn = err == nil && pv.SubjectHead == p.Head
		}
	}
	switch {
	case sentOn:
		v.Status = store.VerdictEscalated
		v.Reason = fmt.Sprintf("a judge sent this head on over a blocking finding (verdict %d), so the rule tier "+
			"doesn't recommend merging it", d.l.ProceedVerdict)
	case p.Class == ClassCIGreen && hold != "":
		v.Reason = hold + ": CI is green on the delivered head, but the kernel recommends merging only with a clean " +
			"typed PR review of this exact head; the captain decides"
	case p.Class == ClassCIGreen:
		v.Action = "recommend_merge"
		v.Reason = "CI is green on the delivered head, the PR merges cleanly, no changes request is outstanding and " +
			"a clean PR review covers this head; the captain merges"
	case strings.HasPrefix(p.Occurrence, "r10:"):
		v.Reason = "rule 10: the PR doesn't match the kernel's delivery, or the failing check isn't a push run on " +
			"the delivered head"
	case p.Class == ClassReviewDone:
		v.Reason = "a forge review goes to the captain; the kernel doesn't send it to a worker yet"
	default:
		v.Status = store.VerdictEscalated
		v.Reason = "no tier decides this yet, so it goes to the captain"
	}
	return v, nil
}

// JudgeItem is an attention item from a verdict: Lead is the kernel's words,
// Words text from the forge (check names, a review), which is data. Hold is
// set on a merge_ready item the kernel doesn't recommend merging, and says
// why (ReviewHold).
type JudgeItem struct {
	Verdict store.Verdict
	Lead    string
	Words   string
	// NoVerdict marks a merge_ready item whose head a review ran on and
	// recorded no typed verdict, so nothing may recommend its merge.
	NoVerdict *NoVerdict
	Hold      string
}

// Text is the item's lead as chat shows it: a merge_ready item the kernel
// doesn't recommend merging leads with why. The dashboard's merge card shows
// Hold as its kind line, so it uses Lead alone.
func (j *JudgeItem) Text() string {
	if j.Hold != "" {
		return j.Hold + ": " + j.Lead
	}
	return j.Lead
}

// forgeItems works out the poller's attention items from its verdicts and
// each PR's latest read, as dead items are worked out from events: an item
// shows while what it's about still holds.
func forgeItems(q store.Q, views []LaneView, now int64) ([]AttentionItem, error) {
	vs, err := store.ForgeVerdicts(q)
	if err != nil || len(vs) == 0 {
		return nil, err
	}
	prs, err := store.OpenForgePRs(q)
	if err != nil {
		return nil, err
	}
	byID := map[string]*LaneView{}
	for i := range views {
		byID[views[i].ID] = &views[i]
	}
	type read struct {
		st   *devlane.PRStatus
		head string
	}
	reads := map[string]*read{}
	on := map[string]bool{}
	var items []AttentionItem
	for _, v := range vs {
		lv, f := byID[v.LaneID], prs[v.LaneID]
		if lv == nil || f == nil || f.PRURL != lv.PRURL {
			continue
		}
		if lv.State == string(lane.Closed) && !closedReadLive(q, &lv.Lane, f, now, on) {
			continue
		}
		r := reads[v.LaneID]
		if r == nil {
			head, err := DeliveredHead(q, v.LaneID)
			if err != nil {
				return nil, err
			}
			r = &read{DecodePRStatus(f.Status), head}
			reads[v.LaneID] = r
		}
		if r.st == nil {
			continue
		}
		if it, kind, ok := judgeItem(v, &lv.Lane, r.st, r.head); ok {
			if kind == AttnMergeReady {
				if err := withVerdict(q, &lv.Lane, r.head, it); err != nil {
					return nil, err
				}
				if it.Hold, err = ReviewHold(q, &lv.Lane, now); err != nil {
					return nil, err
				}
			}
			items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%d", kind, v.ID), Kind: kind, Lane: lv, Judge: it})
		}
	}
	return items, nil
}

// forgeStaleRead is how old, in seconds, a closed lane's PR read can be and
// still show items. With the default read interval it's past the longest gap
// between good reads of a PR the poller still reads, a failure backoff or a
// rate-limit hold.
const forgeStaleRead = 2 * forgeHoldMax

// closedReadLive reports whether closed lane l's PR read f still shows its
// items. A closed lane keeps its CI, conflict and review items while the
// poller reads its PR. It loses them once its follow ended in a merge or a
// close, or once nothing refreshes the read: the repo's judge.forge is off
// (or its settings don't parse), or the last good read is older than
// forgeStaleRead. Such a read may predate a merge by hand. on caches
// judge.forge by repo.
func closedReadLive(q store.Q, l *store.Lane, f *store.ForgePR, now int64, on map[string]bool) bool {
	if l.FollowEnd == "merged" || l.FollowEnd == "closed" || now-f.ReadAt > forgeStaleRead {
		return false
	}
	yes, seen := on[l.Repo]
	if !seen {
		rc, err := devlane.LoadRepoConfig(q, l.Repo)
		yes = err == nil && rc.Judge != nil && rc.Judge.Forge
		on[l.Repo] = yes
	}
	return yes
}

// judgeItem is verdict v's item on the latest read st, if it shows.
func judgeItem(v store.Verdict, l *store.Lane, st *devlane.PRStatus, head string) (*JudgeItem, string, bool) {
	s := lane.State(l.State)
	if st.State != "OPEN" || s != lane.Done && s != lane.Closed && s != lane.Failed {
		return nil, "", false
	}
	f := factsOf(st, l, head)
	conflict := st.Mergeable != nil && !*st.Mergeable
	it := &JudgeItem{Verdict: v}
	occ := v.SubjectOccurrence
	switch {
	case v.Class == ClassReviewDone:
		var id int64
		if _, err := fmt.Sscanf(occ, "forge:%d", &id); err != nil {
			return nil, "", false
		}
		i := slices.IndexFunc(st.Reviews, func(r devlane.PRReview) bool { return r.ID == id })
		if i < 0 || st.Reviews[i].State == "DISMISSED" {
			return nil, "", false
		}
		r := st.Reviews[i]
		// A reviewer's later review answers this one, or shows as its own item,
		// so each reviewer has one comment item at most, plus an outstanding
		// changes request. That stays until they approve or ask again, since it
		// keeps the PR from green.
		for _, later := range st.Reviews[i+1:] {
			if later.Author != r.Author {
				continue
			}
			if later.State == "APPROVED" || later.State == "CHANGES_REQUESTED" ||
				r.State != "CHANGES_REQUESTED" && counted(later, st.Author) {
				return nil, "", false
			}
		}
		it.Lead, it.Words = reviewLead(r, l.PRURL), reviewWords(r)
	case s == lane.Failed:
		return nil, "", false
	case strings.HasPrefix(occ, "r10:"):
		prHead, laneHead, _ := strings.Cut(strings.TrimPrefix(occ, "r10:"), ":")
		if laneHead != head || st.Head != prHead || prHead != laneHead && f.matches {
			return nil, "", false
		}
		where := "the delivered head " + short(head)
		if prHead != laneHead {
			where = fmt.Sprintf("PR head %s, which isn't the head the kernel delivered (%s)", short(prHead), short(head))
		}
		switch v.Class {
		case ClassCIRed:
			if !f.failing() {
				return nil, "", false
			}
			it.Lead = "checks fail on " + where
			if prHead == laneHead {
				it.Lead = "checks other than the branch's push runs fail on " + where
			}
			it.Words = strings.Join(f.failNames(), "; ")
		case ClassMergeConflict:
			if !conflict {
				return nil, "", false
			}
			it.Lead = fmt.Sprintf("the PR no longer merges cleanly into %s, at %s", l.BaseBranch, where)
		default:
			return nil, "", false
		}
	case !f.matches || head == "":
		return nil, "", false
	case v.Class == ClassCIRed:
		var h string
		var id int64
		var attempt int
		parts := strings.Split(occ, ":")
		if len(parts) != 3 {
			return nil, "", false
		}
		h = parts[0]
		fmt.Sscanf(parts[1]+" "+parts[2], "%d %d", &id, &attempt)
		i := slices.IndexFunc(f.pushFails, func(r devlane.CIRun) bool { return r.ID == id && r.Attempt == attempt })
		if h != head || i < 0 {
			return nil, "", false
		}
		it.Lead = fmt.Sprintf("workflow run %d (attempt %d) failed on the delivered head %s", id, attempt, short(head))
		it.Words = f.pushFails[i].Name
	case v.Class == ClassMergeConflict:
		if occ != head || !conflict {
			return nil, "", false
		}
		it.Lead = fmt.Sprintf("the PR no longer merges cleanly into %s, at the delivered head %s", l.BaseBranch,
			short(head))
	case v.Class == ClassCIGreen:
		// A closed lane (cleaned up or discarded) is past merging, so it never
		// gets merge advice.
		if s == lane.Closed || occ != head || v.Status != store.VerdictApplied || f.failing() || conflict ||
			f.changesAsked {
			return nil, "", false
		}
		it.Lead = fmt.Sprintf("CI is green on the delivered head %s, the PR merges cleanly into %s and no changes "+
			"request is outstanding", short(head), l.BaseBranch)
		return it, AttnMergeReady, true
	default:
		return nil, "", false
	}
	return it, AttnJudge, true
}

func reviewLead(r devlane.PRReview, prURL string) string {
	what := "a review"
	switch r.State {
	case "CHANGES_REQUESTED":
		what = "a review requesting changes"
	case "APPROVED":
		what = "an approving review with comments"
	case "COMMENTED":
		what = "a review comment"
	}
	return fmt.Sprintf("%s on %s (review %d)", what, prURL, r.ID)
}

// reviewWords is a forge review as one quotable text: who wrote it, its body
// and its inline comments.
func reviewWords(r devlane.PRReview) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s", firstNonEmpty(r.Author, "(unknown author)"))
	if r.Body != "" {
		fmt.Fprintf(&b, ": %s", clipLine(r.Body, 400))
	}
	for i, c := range r.Comments {
		if i == 5 {
			fmt.Fprintf(&b, "\n(%d more inline comments)", len(r.Comments)-i)
			break
		}
		fmt.Fprintf(&b, "\n%s:%d: %s", c.Path, c.Line, clipLine(c.Body, 200))
	}
	return b.String()
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// ForgeText says in one line what the poller last read of l's PR, or "" when
// it hasn't read it.
func ForgeText(q store.Q, l *store.Lane, now int64) (string, error) {
	f, err := store.GetForgePR(q, l.ID)
	if errors.Is(err, store.ErrNotFound) || err == nil && f.PRURL != l.PRURL {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	st := DecodePRStatus(f.Status)
	var b strings.Builder
	if st == nil {
		b.WriteString("not read yet")
	} else {
		fmt.Fprintf(&b, "%s at %s", strings.ToLower(st.State), short(st.Head))
		if st.State == "OPEN" {
			head, err := DeliveredHead(q, l.ID)
			if err != nil {
				return "", err
			}
			fx := factsOf(st, l, head)
			switch {
			case !fx.matches:
				b.WriteString(", not the kernel's delivery")
			case fx.green:
				b.WriteString(", green")
			case fx.failing():
				fmt.Fprintf(&b, ", %d failing check(s)", len(fx.failNames()))
			default: // pending, or a run skipped, cancelled or shared with another PR
				b.WriteString(", not green yet")
			}
			switch {
			case st.Mergeable == nil:
				b.WriteString(", mergeability unknown")
			case *st.Mergeable:
				b.WriteString(", merges cleanly")
			default:
				b.WriteString(", conflicts with its base")
			}
			if fx.changesAsked {
				b.WriteString(", changes requested")
			}
		}
		fmt.Fprintf(&b, "; read %ds ago", now-f.ReadAt)
	}
	if f.LastError != "" {
		fmt.Fprintf(&b, "; the last %d read(s) failed: %s", f.Failures, f.LastError)
	}
	return b.String(), nil
}

// followed reports whether l is a lane the kernel follows the PR of now:
// following, or parked because it stopped acting on it.
func followed(l *store.Lane) bool {
	return l.PRURL != "" && (l.State == string(lane.Following) ||
		l.State == string(lane.Parked) && l.ParkedReason == lane.ReasonFollow)
}

func watchingFollow(l *store.Lane) bool {
	return followed(l) || l.PRURL != "" && l.FollowRound != "" && l.Follow != devlane.FollowOff &&
		l.State == string(lane.Parked) && l.ParkedReason == lane.ReasonDecision
}

// follows reports whether the kernel follows l's PR once it delivers it: a
// dev lane delivered to a PR, on a forge that can, and not turned off for
// the lane or, unless the lane turns it on, its repo.
func (sv *Supervisor) follows(l *store.Lane) bool {
	if l.Pack != lane.KindDev || l.PRURL == "" || l.Follow == devlane.FollowOff {
		return false
	}
	if _, ok := sv.cfg.Forge.(devlane.PRFollower); !ok {
		return false
	}
	if l.Follow == devlane.FollowOn {
		return true
	}
	rc, err := devlane.LoadRepoConfig(sv.S.DB, l.Repo)
	if err != nil {
		sv.logf("lane %s: not following its PR: %v", l.ID, err)
	}
	return err == nil && !rc.NoFollow
}

// startFollow starts a followed lane's PR read, with the replies it owes
// the PR and what it needs to read new failures' logs.
func (sv *Supervisor) startFollow(w devlane.PRWatcher, l *store.Lane) error {
	// A review-only lane posts no reply, reruns no job and reads no log: it
	// needs the PR read alone.
	if _, ok := w.(devlane.PRFollower); !ok || devlane.ReviewOnly(l) {
		sv.startForge(w, l)
		return nil
	}
	host, _, _, _ := devlane.ParsePRURL(l.PRURL) // a bad URL fails the read
	fj := &followJob{lane: *l, host: host, seen: devlane.DecodeFollowSeen(l.FollowSeen), logs: map[int64]string{},
		jobs: map[int64][]devlane.CIJob{}}
	// gh posts as the repo's account, its own or its workspace's, if it
	// has one, so the login is cached by host and account. One that can't
	// be read is asked again.
	rc, err := devlane.LoadRepoConfig(sv.S.DB, l.Repo)
	if err != nil {
		return err
	}
	account, _, err := devlane.AccountAt(sv.S.DB, l.Repo)
	if err != nil {
		return err
	}
	if r, err := store.RepoAt(sv.S.DB, l.Repo); err == nil {
		fj.defBase = r.Base
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	fj.who = host + "\x00" + account.Login
	fj.login = sv.forgeLogins[fj.who]
	if fj.head, err = DeliveredHead(sv.S.DB, l.ID); err != nil {
		return err
	}
	effs, err := store.LaneEffects(sv.S.DB, l.ID)
	if err != nil {
		return err
	}
	for _, e := range effs {
		if e.Kind != "reply" || rc.Replies() == "off" {
			continue
		}
		if e.Status == "intent" && rc.Replies() == "ask" {
			if err := store.FinishEffect(sv.S.DB, sv.now(), e.ID, "approval", e.ExternalID, e.Detail); err != nil {
				return err
			}
			continue
		}
		if e.Status == "intent" || e.Status == "approved" {
			fj.replies = append(fj.replies, e)
		}
	}
	if _, ok := w.(devlane.JobRerunner); ok {
		if err := sv.loadReruns(l, fj); err != nil {
			return err
		}
	}
	sv.startForgeJob(w, l, fj)
	return nil
}

// retargeted notes st's base when the PR, still at the kernel's delivery,
// now merges into the repo's default branch instead of the lane's base, and
// takes it as the lane's base for the rest of the read.
func (fj *followJob) retargeted(dir string, st *devlane.PRStatus) {
	if st.State != "OPEN" || st.Base == fj.lane.BaseBranch || st.Head != fj.head || st.Branch != fj.lane.Branch {
		return
	}
	if fj.defBase == "" {
		fj.defBase = devlane.DefaultBranch(dir)
	}
	if st.Base == fj.defBase {
		fj.retarget, fj.lane.BaseBranch = st.Base, st.Base
	}
}

// run posts the replies the lane owes the PR, unless a reply cut short by a
// crash is there already, and, for a following lane, reads the logs of new
// failing runs. Neither failing fails the read.
func (fj *followJob) run(ctx context.Context, f devlane.PRFollower, dir, prURL string, st *devlane.PRStatus) {
	for _, e := range fj.replies {
		var round int
		if _, err := fmt.Sscanf(e.IdemKey, "reply:"+fj.lane.ID+":%d", &round); err != nil {
			continue
		}
		if !devlane.Replied(st, fj.lane.ID, round, fj.login) {
			if st.State != "OPEN" {
				continue
			}
			if err := f.PostComment(ctx, dir, prURL, e.Detail); err != nil {
				fj.notes = append(fj.notes, "posting the worker's reply failed, to retry on the next read: "+err.Error())
				continue
			}
		}
		fj.posted = append(fj.posted, e)
	}
	// A parked lane acts on no failure, so it needs no logs.
	if st.State != "OPEN" || fj.lane.State != string(lane.Following) {
		return
	}
	n := 0
	for _, x := range newFails(st, &fj.lane, fj.head, fj.seen, nil) {
		if x.RunID == 0 || n == devlane.MaxFailLogs {
			continue
		}
		n++
		log, err := f.FailedLog(ctx, dir, prURL, x.RunID)
		if err != nil {
			fj.notes = append(fj.notes, fmt.Sprintf("reading run %d's failed log: %v", x.RunID, err))
			continue
		}
		fj.logs[x.RunID] = log
	}
}

// newFails are the failing checks on head, the delivered one, that seen
// hasn't had a round for.
// base, when read, tags each failure the base shares.
func newFails(st *devlane.PRStatus, l *store.Lane, head string, seen devlane.FollowSeen, base *baseRead) []devlane.FollowFail {
	f := factsOf(st, l, head)
	if !f.matches {
		return nil
	}
	var out []devlane.FollowFail
	add := func(x devlane.FollowFail) {
		if !slices.Contains(seen.Fails, x.Key) && !slices.ContainsFunc(out, func(y devlane.FollowFail) bool {
			return y.Key == x.Key
		}) {
			out = append(out, x)
		}
	}
	for _, r := range f.pushFails {
		add(devlane.FollowFail{Key: fmt.Sprintf("%s:run:%d:%d", head, r.ID, r.Attempt), Name: r.Name, RunID: r.ID,
			OnBase: base.run(st, r, l.BaseBranch)})
	}
	// Each failed run is its own, even two named alike. One of this PR's
	// pull_request runs has a log too; check runs and statuses are known by
	// name.
	_, _, prNum, _ := devlane.ParsePRURL(l.PRURL)
	ours := devlane.RunPR{Number: prNum, Base: l.BaseBranch}
	for _, r := range f.otherRuns {
		x := devlane.FollowFail{Key: fmt.Sprintf("%s:run:%d:%d", head, r.ID, r.Attempt), Name: r.Name,
			OnBase: base.run(st, r, l.BaseBranch)}
		if r.Event == "pull_request" && slices.Contains(r.PRs, ours) {
			x.RunID = r.ID
		}
		add(x)
	}
	for _, name := range f.otherChecks {
		add(devlane.FollowFail{Key: head + ":check:" + name, Name: name, OnBase: base.check(st, name, l.BaseBranch)})
	}
	return out
}

// followRead acts on a read of a followed lane's PR, in the transaction that
// saves the read, so a crash either keeps both or neither and a restart's
// read acts once. fj is nil when the forge can't follow.
func (sv *Supervisor) followRead(tx *sql.Tx, l *store.Lane, st *devlane.PRStatus, fj *followJob) error {
	if !watchingFollow(l) {
		// A round started while the read ran; the round's end reads the PR
		// again.
		return nil
	}
	if devlane.ReviewOnly(l) {
		return sv.followReview(tx, l, st)
	}
	if st.State == "MERGED" || st.State == "CLOSED" {
		step, ch := sv.prEnded(l, st.State, "")
		if err := ch(tx); err != nil {
			return err
		}
		return sv.step(tx, l, 0, 0, step)
	}
	if l.State != string(lane.Following) || fj == nil {
		if fj != nil {
			return sv.remindHeldThreads(tx, l, st, fj.login)
		}
		return nil // parked: only a merge or close moves it
	}
	seen := devlane.DecodeFollowSeen(l.FollowSeen)
	replies, err := recordedThreadReplies(tx, l.ID)
	if err != nil {
		return err
	}
	pruneThreadRaises(st, &seen, fj.login, replies)
	save := func() error {
		l.FollowSeen = seen.Encode()
		return store.SaveLane(tx, l, sv.now())
	}
	head, err := DeliveredHead(tx, l.ID)
	if err != nil {
		return err
	}
	if fj != nil && fj.retarget != "" && st.Head == head && l.BaseBranch != fj.retarget {
		// The parent of a stacked lane merged and its PR now merges into
		// the default branch: follow it there.
		was := l.BaseBranch
		l.BaseBranch = fj.retarget
		if err := store.SetLaneBase(tx, l.ID, l.BaseBranch, sv.now()); err != nil {
			return err
		}
		if err := sv.audit(tx, l, 0, 0, "follow_base", fmt.Sprintf("%s now merges into %s, not %s; the kernel "+
			"follows it there", l.PRURL, l.BaseBranch, was)); err != nil {
			return err
		}
	}
	if !factsOf(st, l, head).matches {
		// Someone else pushed, or a read raced the kernel's own push. Seen
		// twice, it's not a race.
		if seen.Moved != st.Head {
			seen.Moved = st.Head
			return save()
		}
		l.OutcomeReason = fmt.Sprintf("%s is at %s, from %s into %s, not the kernel's delivery %s of %s into %s; "+
			"the kernel stopped acting on it. Steer the worker to take the new commits, unfollow, or clean up "+
			"once it merges", l.PRURL, short(st.Head), st.Branch, st.Base, short(head), l.Branch, l.BaseBranch)
		return sv.step(tx, l, 0, 0, app.Step{Kind: app.Ask, Detail: "PR head moved to " + short(st.Head)})
	}
	seen.Moved = ""
	// The captain's base-red note lasts while those checks fail on this head.
	keepBaseRed(&seen, st, head)
	keepGivenUp(&seen, st, head)
	spent, queued, err := sv.planReruns(tx, l, &seen, st, head, fj)
	if err != nil {
		return err
	}
	if fj != nil {
		fj.queued = queued
	}
	rc, err := devlane.LoadRepoConfig(tx, l.Repo)
	if err != nil {
		return err
	}
	if seen.Baseline {
		// Started late: what the PR said before isn't news.
		var old devlane.FollowFound
		old.Threads = devlane.FindThreads(st, seen, fj.login, 0, sv.now(), 0)
		old.Reviews, old.Comments = devlane.FindNotes(st, seen, fj.login, 0)
		old.Mark(&seen)
		seen.Baseline = false
	}
	if !seen.ThreadsBaselined && st.Threads != nil {
		if !seen.Adopted {
			(devlane.FollowFound{Threads: devlane.FindThreads(st, seen, fj.login, 0, sv.now(), 0)}).Mark(&seen)
		}
		seen.ThreadsBaselined = true
	}
	var found devlane.FollowFound
	found.Threads = devlane.FindThreads(st, seen, fj.login, devlane.MaxRoundNotes, sv.now(), 0)
	found.Reviews, found.Comments = devlane.FindNotes(st, seen, fj.login, devlane.MaxRoundNotes)
	found.Fails = newFails(st, l, head, seen, fj.base)
	reran := false
	for i, x := range found.Fails {
		found.Fails[i].Log = fj.logs[x.RunID]
		found.Fails[i].Rerun = spent[x.Key]
		reran = reran || spent[x.Key]
	}
	if st.Mergeable != nil && !*st.Mergeable && !slices.Contains(seen.Conflicts, head) {
		found.Conflict = head
	}
	if baseRedOnly(found.Fails) && (devlane.FollowFound{Threads: found.Threads, Reviews: found.Reviews,
		Comments: found.Comments, Conflict: found.Conflict}).Empty() {
		// Every new failure is the base's too, and nothing else is new: no
		// round for the worker, one note for the captain. A round that
		// starts anyway hands them over, tagged.
		seen.BaseRed = noteBaseRed(seen.BaseRed, found.Fails, l.BaseBranch, fj.base.sha, head)
		devlane.FollowFound{Fails: found.Fails}.Mark(&seen)
		found.Fails = nil
	}
	if found.Empty() {
		l.FollowSeen = seen.Encode()
		return sv.remindHeldThreads(tx, l, st, fj.login)
	}
	if limit := rc.MaxFollowRounds(); l.FollowRounds >= limit {
		// Left unseen, so resuming the lane acts on them.
		l.FollowSeen = seen.Encode()
		l.OutcomeReason = fmt.Sprintf("%s has new %s, but the kernel has used its %d fix rounds on it; resume the "+
			"lane for %d more, steer it, or handle the PR yourself", l.PRURL, strings.ReplaceAll(found.Kinds(), ",", ", "),
			limit, limit)
		if reran {
			l.OutcomeReason += ". A failing run lost its runner again after the kernel reran it once"
		}
		return sv.step(tx, l, 0, 0, app.Step{Kind: app.Ask, Detail: fmt.Sprintf("%d fix rounds used", limit)})
	}
	seen.Pending, seen.Outcomes, seen.RoundHead, seen.BaseRed = &found, nil, head, nil
	if seen.Raised == nil {
		seen.Raised = map[string]int64{}
	}
	for _, t := range found.Threads {
		seen.Raised[t.Token()] = sv.now()
	}
	l.FollowSeen = seen.Encode()
	l.FollowRounds++
	l.FollowTotal++
	l.FollowRound = found.Kinds()
	l.FollowBrief = devlane.FollowText(found, l.BaseBranch)
	l.VerifyAttempts, l.Relaunches, l.NotBefore, l.Feedback, l.OutcomeReason = 0, 0, 0, "", ""
	return sv.step(tx, l, 0, 0, app.Step{Kind: app.BackToWorker,
		Detail: fmt.Sprintf("round %d: %s", l.FollowRounds, l.FollowRound)})
}

// prEnded is the step that ends lane l, whose PR is state (MERGED or
// CLOSED), and the change that comes before it: a merge cleans up through
// the guards, a close keeps the worktree. note adds to the lane's reason.
func (sv *Supervisor) prEnded(l *store.Lane, state, note string) (app.Step, app.Change) {
	if devlane.ReviewOnly(l) {
		// No worktree or branch to clean up or keep.
		return sv.reviewOnlyEnded(l, state)
	}
	if state == "MERGED" {
		return app.Step{Kind: app.Landed, Detail: l.PRURL + " merged"}, func(tx *sql.Tx) error {
			if err := sv.retirePRReplies(tx, l); err != nil {
				return err
			}
			base, err := basePRNotice(tx, l)
			if err != nil {
				return err
			}
			l.FollowRound, l.FollowBrief, l.VerifyStep = "", "", ""
			l.FollowEnd = "merged"
			l.OutcomeReason = l.PRURL + " merged" + note + "; the kernel cleans up the worktree" + base
			if _, err := memory.Moved(tx, sv.now(), l.ID); err != nil {
				return err
			}
			_, _, err = store.InsertEvent(tx, sv.now(), store.NewEvent{Source: "kernel", Type: "kernel.cleanup",
				LaneID: l.ID, DedupKey: "cleanup:" + l.ID + ":" + l.PRURL})
			return err
		}
	}
	return app.Step{Kind: app.Withdrawn, Detail: l.PRURL + " closed without merging"}, func(tx *sql.Tx) error {
		l.FollowRound, l.FollowBrief, l.VerifyStep = "", "", ""
		l.FollowEnd = "closed"
		l.OutcomeReason = fmt.Sprintf("%s was closed without merging%s; the worktree is kept for %d days, "+
			"then the kernel cleans it up if its guards allow", l.PRURL, note, sv.cfg.Keep.UnmergedDays)
		return sv.retirePRReplies(tx, l)
	}
}

// followedPRState reads the PR lane l already has before a follow-up round,
// or a retry of a lane that followed it, pushes, and returns its state if
// it merged or closed meanwhile, or "".
func (sv *Supervisor) followedPRState(ctx context.Context, l *store.Lane) (string, error) {
	st, err := sv.followedPR(ctx, l)
	if err != nil || st == nil {
		return "", err
	}
	return prEndState(st), nil
}

// followedPR reads the PR lane l already has, or returns nil when it has
// none or the forge can't read PRs.
func (sv *Supervisor) followedPR(ctx context.Context, l *store.Lane) (*devlane.PRStatus, error) {
	w, ok := sv.cfg.Forge.(devlane.PRWatcher)
	if !ok || l.PRURL == "" {
		return nil, nil // devlane.DeliverHead still opens no new PR
	}
	st, err := sv.readPR(ctx, l, w)
	if err != nil {
		return nil, fmt.Errorf("reading %s before pushing to it: %w", l.PRURL, err)
	}
	return st, nil
}

// prEndState is MERGED or CLOSED for a PR that ended, or "".
func prEndState(st *devlane.PRStatus) string {
	if st.State == "MERGED" || st.State == "CLOSED" {
		return st.State
	}
	return ""
}

// roundPREnded ends the delivery of a lane whose PR merged or closed while
// a follow-up round or a retry ran, without pushing it.
func (sv *Supervisor) roundPREnded(l *store.Lane, state string) (app.Step, app.Change, error) {
	step, ch := sv.prEnded(l, state, " before the lane's new commits were pushed, which the kernel left unpushed")
	step.Result = l.PRURL + " is " + strings.ToLower(state) + "; the lane's change wasn't pushed"
	return step, func(tx *sql.Tx) error {
		l.Feedback = ""
		return ch(tx)
	}, nil
}

// followOn ends a delivery or a follow-up round of l in tx, before the Follow
// step: the lane goes on following its PR, with the worker's reply owed to a
// review round. pushed is the head the round delivered, "" for no change.
func (sv *Supervisor) followOn(tx *sql.Tx, l *store.Lane, summary, pushed string) error {
	seen := devlane.DecodeFollowSeen(l.FollowSeen)
	if l.FollowRound == "" {
		seen.ThreadsBaselined = true
		l.FollowSeen = seen.Encode()
	}
	hasThreads := seen.Pending != nil && len(seen.Pending.Threads) > 0
	if hasThreads {
		if err := sv.queueThreadReplies(tx, l, seen, pushed); err != nil {
			return err
		}
	}
	if seen.Pending != nil {
		for _, t := range seen.Pending.Threads {
			if seen.Raised == nil {
				seen.Raised = map[string]int64{}
			}
			seen.Raised[t.Token()] = sv.now()
		}
		seen.Pending.Mark(&seen)
		seen.Pending, seen.Outcomes, seen.RoundHead = nil, nil, ""
		seen.ReminderAt, seen.ReminderThreads = 0, nil
		l.FollowSeen = seen.Encode()
	}
	rc, err := devlane.LoadRepoConfig(tx, l.Repo)
	if err != nil {
		return err
	}
	if !hasThreads && strings.Contains(l.FollowRound, devlane.RoundReview) && rc.Replies() != "off" {
		e, err := store.EnsureEffect(tx, sv.now(), l.ID, "reply", fmt.Sprintf("reply:%s:%d", l.ID, l.FollowTotal))
		if err != nil {
			return err
		}
		if e.Status == "intent" {
			body := devlane.FollowReply(l.ID, l.FollowTotal, summary, pushed, os.Environ())
			status := "intent"
			if rc.Replies() == "ask" {
				status = "approval"
			}
			if err := store.FinishEffect(tx, sv.now(), e.ID, status, "", body); err != nil {
				return err
			}
		}
	}
	l.FollowRound, l.FollowBrief = "", ""
	// Read again soon: to post the reply and see what the push started.
	return store.ReopenForgePR(tx, l.ID)
}

// followNoChange takes a worker's no_change in a follow-up round: the
// worktree must still be at the delivered head, and the lane goes on
// following, its reason owed to the PR for a review round.
func (sv *Supervisor) followNoChange(l *store.Lane, summary string) (app.Step, app.Change, error) {
	head, err := DeliveredHead(sv.S.DB, l.ID)
	if err != nil {
		return app.Step{}, nil, err
	}
	rej, err := devlane.ConfirmFollowNoChange(l, head)
	if err != nil {
		return app.Step{}, nil, err
	}
	if rej.Feedback != "" {
		return sv.verifyReject(l, rej.Feedback, rej.Reason)
	}
	if sv.follows(l) {
		return app.Step{Kind: app.Follow, Result: "no change needed", Detail: "no change: " + summary}, func(tx *sql.Tx) error {
			l.Feedback = ""
			resetReviewBudget(l)
			l.PRTitle, l.PRBody = nil, nil
			return sv.followOn(tx, l, summary, "")
		}, nil
	}
	return app.Step{Kind: app.NoChange, Result: "no change needed", Detail: summary}, func(tx *sql.Tx) error {
		l.Feedback = ""
		resetReviewBudget(l)
		l.PRTitle, l.PRBody = nil, nil
		l.FollowRound, l.FollowBrief, l.Report = "", "", summary
		return nil
	}, nil
}

const cleanupRefused = "cleanup refused"

// unmergedState reads the PR of a lane whose PR closed without merging, just
// before its cleanup: the kernel stopped following it at the close, so
// nothing else would notice a reopen. It refuses when the PR is open again,
// or can't be read, and returns the state it read, CLOSED or MERGED.
func (sv *Supervisor) unmergedState(l *store.Lane) (string, error) {
	w, ok := sv.cfg.Forge.(devlane.PRWatcher)
	if !ok {
		return "", reject("this supervisor's forge can't read %s; clean up or discard the lane yourself", l.PRURL)
	}
	ctx, cancel := context.WithTimeout(sv.runCtx(), sv.cfg.DeliverTimeout)
	defer cancel()
	st, err := sv.readPR(ctx, l, w)
	if err != nil {
		return "", reject("cannot read %s: %v; clean up or discard the lane yourself", l.PRURL, err)
	}
	if st.State != "CLOSED" && st.State != "MERGED" {
		return "", reject("%s is %s now, not closed; follow the lane again, or clean it up yourself", l.PRURL, strings.ToLower(st.State))
	}
	return st.State, nil
}

// mergedCleanup removes the worktree of a lane whose followed PR merged, or
// closed without merging Keep.UnmergedDays ago, through the captain's
// cleanup guards. A guard that refuses leaves the lane done, its reason on
// the lane for the captain.
func (sv *Supervisor) mergedCleanup(ev *store.Event, l *store.Lane) (app.Step, app.Change, error) {
	ended := " merged"
	var err error
	switch {
	case l.State == string(lane.Done) && l.FollowEnd == "merged":
	case l.State == string(lane.Done) && l.FollowEnd == "closed":
		since, serr := store.EnteredState(sv.S.DB, l.ID, string(lane.Done))
		if serr != nil {
			return app.Step{}, nil, serr
		}
		if ev.DedupKey != unmergedKey(l, since) {
			return app.Step{}, nil, reject("lane %s's PR closed again since this cleanup was queued", l.ID)
		}
		ended = " closed without merging"
		var st string
		if st, err = sv.unmergedState(l); st == "MERGED" {
			// Merged after all, after the kernel stopped following it.
			ended = " merged"
		}
	default:
		return app.Step{}, nil, reject("lane %s is %s, not done after its PR merged or closed", l.ID, l.State)
	}
	var result string
	if err == nil {
		result, err = sv.cleanWorktree(ev.ID, l)
	}
	var refused *rejectErr
	if errors.As(err, &refused) {
		why := cleanupRefused + ": " + refused.Msg
		return app.Step{Kind: app.Wait, Result: why}, func(tx *sql.Tx) error {
			base, err := basePRNotice(tx, l)
			if err != nil {
				return err
			}
			if err := sv.mergedLate(tx, l, ended); err != nil {
				return err
			}
			l.OutcomeReason = l.PRURL + ended + "; " + why + base
			if err := store.SaveLane(tx, l, sv.now()); err != nil {
				return err
			}
			return sv.audit(tx, l, 0, ev.ID, "cleanup_refused", refused.Msg)
		}, nil
	}
	if err != nil {
		return app.Step{}, nil, err
	}
	return app.Step{Kind: app.Close, Result: result, Detail: l.PRURL + ended + "; " + result}, func(tx *sql.Tx) error {
		base, err := basePRNotice(tx, l)
		if err != nil {
			return err
		}
		if err := sv.mergedLate(tx, l, ended); err != nil {
			return err
		}
		l.WorktreeState, l.OutcomeReason = "removed", l.PRURL+ended+"; cleaned up"+base
		return nil
	}, nil
}

// mergedLate records, when ended says lane l's PR merged, that it did,
// even after it closed and the kernel stopped following it, and archives the
// notes its docs move took.
func (sv *Supervisor) mergedLate(tx *sql.Tx, l *store.Lane, ended string) error {
	if ended != " merged" {
		return nil
	}
	l.FollowEnd = "merged"
	_, err := memory.Moved(tx, sv.now(), l.ID)
	return err
}

// FollowText says where following lane l's PR stands, or "" for a lane the
// kernel doesn't follow.
func FollowText(q store.Q, l *store.Lane) string {
	switch {
	case l.FollowEnd == "merged":
		return "the PR merged; following ended"
	case l.FollowEnd == "closed":
		return "the PR closed without merging; following ended"
	case !followed(l) && l.FollowRound == "":
		return ""
	}
	limit := devlane.DefaultFollowRounds
	if rc, err := devlane.LoadRepoConfig(q, l.Repo); err == nil {
		limit = rc.MaxFollowRounds()
	}
	s := fmt.Sprintf("%d of %d automatic fix rounds used", l.FollowRounds, limit)
	switch {
	case l.FollowRound != "":
		s = fmt.Sprintf("the worker is on a %s round; %s", l.FollowRound, s)
	case l.State == string(lane.Parked):
		s = "stopped acting on the PR; " + s
	default:
		s = "watching the PR; " + s
	}
	return s
}
