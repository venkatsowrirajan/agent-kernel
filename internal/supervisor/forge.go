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

	"github.com/venkata91/agent-kernel/internal/app"
	"github.com/venkata91/agent-kernel/internal/devlane"
	"github.com/venkata91/agent-kernel/internal/lane"
	"github.com/venkata91/agent-kernel/internal/store"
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

// AuditReplyFailed is the audit action for a thread reply the kernel couldn't
// post or a thread it couldn't resolve, which the catch-up shows the captain.
const AuditReplyFailed = "pr_reply_failed"

const (
	forgeParallel   = 2 // PR reads at once
	forgeTimeout    = 2 * time.Minute
	forgeMaxBackoff = 30 * 60 // seconds between reads of a PR that keeps failing
	forgeHoldMin    = 5 * 60  // first pause on a rate limit, doubling
	forgeHoldMax    = 60 * 60
)

type forgeJob struct {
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
	// Thread replies and resolves owed, and the thread replies already done,
	// by idempotency key.
	threads  []store.Effect
	resolves []store.Effect
	answered map[string]bool
	posted   []store.Effect   // reply effects now on the PR
	failed   []failedEffect   // thread effects that failed, for the captain
	skipped  []store.Effect   // resolves left undone: the thread has feedback the worker hasn't seen
	logs     map[int64]string // by run id
	notes    []string         // what failed, for the log
}

// failedEffect is a thread reply or resolve the forge refused.
type failedEffect struct {
	effect store.Effect
	why    string
}

func (j *forgeJob) ended() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// forgeOn reports whether l's repo turns the poller on.
func (sv *Supervisor) forgeOn(l *store.Lane) bool {
	rc, err := devlane.LoadRepoConfig(sv.S.DB, l.Repo)
	if err != nil {
		sv.logf("lane %s: no forge reads: %v", l.ID, err)
	}
	return err == nil && rc.Judge != nil && rc.Judge.Forge
}

// pollForge takes the results of PR reads that ended and starts the reads
// that are due. A forge that can't read PRs polls nothing.
func (sv *Supervisor) pollForge() error {
	w, ok := sv.cfg.Forge.(devlane.PRWatcher)
	if !ok {
		return nil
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
	if now < sv.forgeHold || sv.runCtx().Err() != nil || len(sv.forgeJobs) >= forgeParallel {
		return nil
	}
	lanes, err := store.ForgeDue(sv.S.DB, now)
	if err != nil {
		return err
	}
	on := map[string]bool{} // by repo
	for i := range lanes {
		l := &lanes[i]
		if len(sv.forgeJobs) >= forgeParallel {
			break
		}
		if sv.forgeJobs[l.ID] != nil {
			continue
		}
		if followed(l) {
			if err := sv.startFollow(w, l); err != nil {
				return err
			}
			continue
		}
		if sv.forgeSkip[l.ID] > now {
			continue
		}
		yes, seen := on[l.Repo]
		if !seen {
			yes = sv.forgeOn(l)
			on[l.Repo] = yes
		}
		if !yes {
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
			f := w.(devlane.PRFollower)
			if fj.login == "" {
				if fj.login, job.err = f.Login(ctx, dir, fj.host); job.err != nil {
					job.err = fmt.Errorf("reading who the kernel posts as: %w", job.err)
					return
				}
			}
			fj.run(ctx, f, dir, job.prURL, job.st)
		}
	}()
}

// stopForge stops the PR reads and waits for them to end.
func (sv *Supervisor) stopForge() {
	for _, job := range sv.forgeJobs {
		job.cancel()
		<-job.done
	}
}

// forgeRead records a read of lane laneID's PR and raises what it shows.
func (sv *Supervisor) forgeRead(laneID string, job *forgeJob) error {
	now := sv.now()
	switch {
	case errors.Is(job.err, devlane.ErrRateLimited) && now >= sv.forgeHold:
		// Reads that hit the same limit together pause once, not once each.
		sv.forgeHoldFor = min(max(sv.forgeHoldFor*2, forgeHoldMin), forgeHoldMax)
		sv.forgeHold = now + sv.forgeHoldFor
		sv.logf("forge rate limit: no PR reads for %ds", sv.forgeHoldFor)
	case job.err == nil:
		sv.forgeHoldFor = 0
	}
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
			f.LastError = clipLine(job.err.Error(), 400)
			if errors.Is(job.err, devlane.ErrRateLimited) {
				// Not this PR's fault: it waits out the hold like every other.
				f.NextAt = sv.forgeHold
				return store.SaveForgePR(tx, f)
			}
			f.Failures++
			f.NextAt = now + min(every<<min(f.Failures, 10), max(forgeMaxBackoff, every))
			sv.logf("lane %s: reading %s failed (%d in a row): %v", l.ID, l.PRURL, f.Failures, job.err)
			return store.SaveForgePR(tx, f)
		}
		st := job.st
		// Unknown changes nothing: a mergeable GitHub is still working out
		// keeps the last answer for the same head and base.
		if prev := DecodePRStatus(f.Status); st.Mergeable == nil && prev != nil && prev.Head == st.Head &&
			prev.BaseSHA == st.BaseSHA {
			st.Mergeable = prev.Mergeable
		}
		b, err := json.Marshal(st.Bounded())
		if err != nil {
			return err
		}
		f.Status, f.ReadAt, f.Failures, f.LastError = string(b), now, 0, ""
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
			for _, e := range job.follow.skipped {
				if err := store.FinishEffect(tx, now, e.ID, "skipped", "", e.Detail); err != nil {
					return err
				}
			}
			for _, x := range job.follow.failed {
				if err := store.FinishEffect(tx, now, x.effect.ID, "failed", "", x.effect.Detail); err != nil {
					return err
				}
				msg := clipLine(fmt.Sprintf("%s on %s; post or resolve it yourself if it still matters", x.why, l.PRURL), 600)
				sv.logf("lane %s: %s", l.ID, msg)
				if err := sv.audit(tx, l, 0, 0, AuditReplyFailed, msg); err != nil {
					return err
				}
			}
			for _, n := range job.follow.notes {
				sv.logf("lane %s: %s", l.ID, n)
			}
		}
		if followed(l) || job.follow != nil {
			return sv.followRead(tx, l, st, job.follow)
		}
		if f.Finished {
			return sv.audit(tx, l, 0, 0, "forge_done", fmt.Sprintf("%s is %s; the kernel stops reading it", l.PRURL,
				strings.ToLower(st.State)))
		}
		return sv.raiseForge(tx, l, st)
	})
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
	effs, err := store.LaneEffects(q, id)
	if err != nil {
		return "", err
	}
	for i := len(effs) - 1; i >= 0; i-- {
		if e := effs[i]; e.Kind == "push" && e.Status == "done" {
			return e.ExternalID, nil
		}
	}
	return "", nil
}

// prFacts is what a PR read says about the lane's delivery.
type prFacts struct {
	// matches: the PR is at the head the kernel delivered, from the lane's
	// branch into its base.
	matches bool
	// pushFails are the failed push runs of the lane's branch on the head,
	// otherRuns every other failing workflow run, and otherChecks the names
	// of the failing check runs and statuses. A pull_request run counts only
	// if GitHub lists this PR, into the lane's base, among the open PRs at
	// its head.
	pushFails   []devlane.CIRun
	otherRuns   []devlane.CIRun
	otherChecks []string
	green       bool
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
	f.green = f.matches && st.Mergeable != nil && *st.Mergeable && !f.failing() && !pending && required &&
		(pushPassed || prPassed || pinned)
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
// and forge reviews also for a failed one.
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
	sentOn := false
	if p.Class == ClassCIGreen && d.l.ProceedVerdict != 0 {
		pv, err := store.GetVerdict(sv.S.DB, d.l.ProceedVerdict)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return v, err
		}
		sentOn = err == nil && pv.SubjectHead == p.Head
	}
	switch {
	case sentOn:
		v.Status = store.VerdictEscalated
		v.Reason = fmt.Sprintf("a judge sent this head on over a blocking finding (verdict %d), so the rule tier "+
			"doesn't recommend merging it", d.l.ProceedVerdict)
	case p.Class == ClassCIGreen:
		v.Action = "recommend_merge"
		v.Reason = "CI is green on the delivered head, the PR merges cleanly and no changes request is outstanding; " +
			"the captain merges"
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
// Words text from the forge (check names, a review), which is data.
type JudgeItem struct {
	Verdict store.Verdict
	Lead    string
	Words   string
}

// forgeItems works out the poller's attention items from its verdicts and
// each PR's latest read, as dead items are worked out from events: an item
// shows while what it's about still holds.
func forgeItems(q store.Q, views []LaneView) ([]AttentionItem, error) {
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
	var items []AttentionItem
	for _, v := range vs {
		lv, f := byID[v.LaneID], prs[v.LaneID]
		if lv == nil || f == nil || f.PRURL != lv.PRURL {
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
			items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%d", kind, v.ID), Kind: kind, Lane: lv, Judge: it})
		}
	}
	return items, nil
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
		if occ != head || v.Status != store.VerdictApplied || f.failing() || conflict || f.changesAsked {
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
	if _, ok := w.(devlane.PRFollower); !ok {
		sv.startForge(w, l)
		return nil
	}
	host, _, _, _ := devlane.ParsePRURL(l.PRURL) // a bad URL fails the read
	fj := &followJob{lane: *l, host: host, seen: devlane.DecodeFollowSeen(l.FollowSeen), logs: map[int64]string{}}
	// gh posts as the repo's account, if it has one, so the login is
	// cached by host and account. One that can't be read is asked again.
	if rc, err := devlane.LoadRepoConfig(sv.S.DB, l.Repo); err == nil {
		fj.who = host + "\x00" + rc.Account
		fj.login = sv.forgeLogins[fj.who]
	}
	var err error
	if fj.head, err = DeliveredHead(sv.S.DB, l.ID); err != nil {
		return err
	}
	effs, err := store.LaneEffects(sv.S.DB, l.ID)
	if err != nil {
		return err
	}
	fj.answered = map[string]bool{}
	for _, e := range effs {
		switch {
		case e.Kind == effThreadReply && e.Status == "done":
			fj.answered[e.IdemKey] = true
		case e.Status != "intent":
		case e.Kind == "reply":
			fj.replies = append(fj.replies, e)
		case e.Kind == effThreadReply:
			fj.threads = append(fj.threads, e)
		case e.Kind == effThreadResolve:
			fj.resolves = append(fj.resolves, e)
		}
	}
	sv.startForgeJob(w, l, fj)
	return nil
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
			if err := f.PostComment(ctx, dir, prURL, e.Detail); err != nil {
				fj.notes = append(fj.notes, "posting the worker's reply failed, to retry on the next read: "+err.Error())
				continue
			}
		}
		fj.posted = append(fj.posted, e)
	}
	fj.answer(ctx, f, dir, prURL, st)
	// A parked lane acts on no failure, so it needs no logs.
	if st.State != "OPEN" || fj.lane.State != string(lane.Following) {
		return
	}
	n := 0
	for _, x := range newFails(st, &fj.lane, fj.head, fj.seen) {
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

// Effect kinds for a review round's thread replies and resolves. Their keys
// end in round:thread, and a resolve's matches its reply's but for the kind.
const (
	effThreadReply   = "thread_reply"
	effThreadResolve = "thread_resolve"
)

func threadKey(kind, laneID string, round int, thread int64) string {
	return fmt.Sprintf("%s:%s:%d:%d", kind, laneID, round, thread)
}

// parseThreadKey reads the round and thread from a thread effect's key.
func parseThreadKey(e store.Effect, laneID string) (int, int64, bool) {
	var round int
	var thread int64
	_, err := fmt.Sscanf(e.IdemKey, e.Kind+":"+laneID+":%d:%d", &round, &thread)
	return round, thread, err == nil
}

// answer posts the thread replies the lane owes, each unless the thread
// already holds it from before a crash, then resolves the threads whose
// reply is on the PR and the worker marked resolve. A rate limit or a
// supervisor stopping leaves an effect for the next read. Any other failure
// is the captain's to see, and fails nothing else.
func (fj *followJob) answer(ctx context.Context, f devlane.PRFollower, dir, prURL string, st *devlane.PRStatus) {
	retry := func(err error) bool { return errors.Is(err, devlane.ErrRateLimited) || ctx.Err() != nil }
	failedReply := map[string]bool{}
	// A thread with a comment no round has handed over yet stays open: the
	// worker's resolve answered older feedback, and the next round hands
	// this one over.
	unread := map[int64]bool{}
	reviews, _ := devlane.FindNotes(st, fj.seen, fj.login, 0)
	for _, r := range reviews {
		for _, c := range r.Comments {
			unread[c.Thread()] = true
		}
	}
	for _, e := range fj.threads {
		round, thread, ok := parseThreadKey(e, fj.lane.ID)
		if !ok {
			continue
		}
		if !devlane.ThreadReplied(st, fj.lane.ID, round, thread, fj.login) {
			if err := f.ReplyThread(ctx, dir, prURL, thread, e.Detail); err != nil {
				if retry(err) {
					fj.notes = append(fj.notes, fmt.Sprintf("replying in thread %d, to retry on the next read: %v", thread, err))
				} else {
					fj.failed = append(fj.failed, failedEffect{e, fmt.Sprintf("posting the worker's reply in thread %d failed: %v", thread, err)})
					failedReply[e.IdemKey] = true
				}
				continue
			}
		}
		fj.posted = append(fj.posted, e)
		fj.answered[e.IdemKey] = true
	}
	for _, e := range fj.resolves {
		_, thread, ok := parseThreadKey(e, fj.lane.ID)
		if !ok {
			continue
		}
		reply := effThreadReply + strings.TrimPrefix(e.IdemKey, effThreadResolve)
		switch {
		case failedReply[reply]:
			fj.failed = append(fj.failed, failedEffect{e, fmt.Sprintf("thread %d was left open, since its reply didn't post", thread)})
			continue
		case !fj.answered[reply]:
			continue // its reply waits for the next read
		case unread[thread]:
			fj.skipped = append(fj.skipped, e)
			fj.notes = append(fj.notes, fmt.Sprintf("left thread %d open: it has a comment the worker hasn't seen yet", thread))
			continue
		}
		if err := f.ResolveThread(ctx, dir, prURL, thread); err != nil {
			if retry(err) {
				fj.notes = append(fj.notes, fmt.Sprintf("resolving thread %d, to retry on the next read: %v", thread, err))
			} else {
				fj.failed = append(fj.failed, failedEffect{e, fmt.Sprintf("resolving thread %d failed: %v", thread, err)})
			}
			continue
		}
		fj.posted = append(fj.posted, e)
	}
}

// newFails are the failing checks on head, the delivered one, that seen
// hasn't had a round for.
func newFails(st *devlane.PRStatus, l *store.Lane, head string, seen devlane.FollowSeen) []devlane.FollowFail {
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
		add(devlane.FollowFail{Key: fmt.Sprintf("%s:run:%d:%d", head, r.ID, r.Attempt), Name: r.Name, RunID: r.ID})
	}
	// Each failed run is its own, even two named alike. One of this PR's
	// pull_request runs has a log too; check runs and statuses are known by
	// name.
	_, _, prNum, _ := devlane.ParsePRURL(l.PRURL)
	ours := devlane.RunPR{Number: prNum, Base: l.BaseBranch}
	for _, r := range f.otherRuns {
		x := devlane.FollowFail{Key: fmt.Sprintf("%s:run:%d:%d", head, r.ID, r.Attempt), Name: r.Name}
		if r.Event == "pull_request" && slices.Contains(r.PRs, ours) {
			x.RunID = r.ID
		}
		add(x)
	}
	for _, name := range f.otherChecks {
		add(devlane.FollowFail{Key: head + ":check:" + name, Name: name})
	}
	return out
}

// followRead acts on a read of a followed lane's PR, in the transaction that
// saves the read, so a crash either keeps both or neither and a restart's
// read acts once. fj is nil when the forge can't follow.
func (sv *Supervisor) followRead(tx *sql.Tx, l *store.Lane, st *devlane.PRStatus, fj *followJob) error {
	if !followed(l) {
		// A round started while the read ran; the round's end reads the PR
		// again.
		return nil
	}
	if st.State == "MERGED" || st.State == "CLOSED" {
		step, ch := sv.prEnded(l, st.State, "")
		if err := ch(tx); err != nil {
			return err
		}
		return sv.step(tx, l, 0, 0, step)
	}
	if l.State != string(lane.Following) || fj == nil {
		return nil // parked: only a merge or close moves it
	}
	seen := devlane.DecodeFollowSeen(l.FollowSeen)
	save := func() error {
		l.FollowSeen = seen.Encode()
		return store.SaveLane(tx, l, sv.now())
	}
	head, err := DeliveredHead(tx, l.ID)
	if err != nil {
		return err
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
	if seen.Baseline {
		// Started late: what the PR said before isn't news.
		var old devlane.FollowFound
		old.Reviews, old.Comments = devlane.FindNotes(st, seen, fj.login, 0)
		old.Mark(&seen)
		seen.Baseline = false
	}
	var found devlane.FollowFound
	found.Reviews, found.Comments = devlane.FindNotes(st, seen, fj.login, devlane.MaxRoundNotes)
	found.Fails = newFails(st, l, head, seen)
	for i, x := range found.Fails {
		found.Fails[i].Log = fj.logs[x.RunID]
	}
	if st.Mergeable != nil && !*st.Mergeable && !slices.Contains(seen.Conflicts, head) {
		found.Conflict = head
	}
	if found.Empty() {
		return save()
	}
	rc, err := devlane.LoadRepoConfig(tx, l.Repo)
	if err != nil {
		return err
	}
	if limit := rc.MaxFollowRounds(); l.FollowRounds >= limit {
		// Left unseen, so resuming the lane acts on them.
		l.FollowSeen = seen.Encode()
		l.OutcomeReason = fmt.Sprintf("%s has new %s, but the kernel has used its %d fix rounds on it; resume the "+
			"lane for %d more, steer it, or handle the PR yourself", l.PRURL, strings.ReplaceAll(found.Kinds(), ",", ", "),
			limit, limit)
		return sv.step(tx, l, 0, 0, app.Step{Kind: app.Ask, Detail: fmt.Sprintf("%d fix rounds used", limit)})
	}
	found.Mark(&seen)
	found.Round(&seen)
	l.FollowSeen = seen.Encode()
	l.ThreadReplies = nil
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
	if state == "MERGED" {
		return app.Step{Kind: app.Landed, Detail: l.PRURL + " merged"}, func(tx *sql.Tx) error {
			l.FollowRound, l.FollowBrief, l.VerifyStep = "", "", ""
			l.FollowEnd = "merged"
			l.OutcomeReason = l.PRURL + " merged" + note + "; the kernel cleans up the worktree"
			_, _, err := store.InsertEvent(tx, sv.now(), store.NewEvent{Source: "kernel", Type: "kernel.cleanup",
				LaneID: l.ID, DedupKey: "cleanup:" + l.ID + ":" + l.PRURL})
			return err
		}
	}
	return app.Step{Kind: app.Withdrawn, Detail: l.PRURL + " closed without merging"}, func(*sql.Tx) error {
		l.FollowRound, l.FollowBrief, l.VerifyStep = "", "", ""
		l.FollowEnd = "closed"
		l.OutcomeReason = l.PRURL + " was closed without merging" + note + "; the worktree is kept"
		return nil
	}
}

// followedPRState reads the PR lane l already has before a follow-up round,
// or a retry of a lane that followed it, pushes, and returns its state if
// it merged or closed meanwhile, or "".
func (sv *Supervisor) followedPRState(ctx context.Context, l *store.Lane) (string, error) {
	w, ok := sv.cfg.Forge.(devlane.PRWatcher)
	if !ok || l.PRURL == "" {
		return "", nil // devlane.DeliverHead still opens no new PR
	}
	st, err := sv.readPR(ctx, l, w)
	if err != nil {
		return "", fmt.Errorf("reading %s before pushing to it: %w", l.PRURL, err)
	}
	if st.State == "MERGED" || st.State == "CLOSED" {
		return st.State, nil
	}
	return "", nil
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
	if strings.Contains(l.FollowRound, devlane.RoundReview) {
		owe := func(kind, key string, detail func() string) error {
			e, err := store.EnsureEffect(tx, sv.now(), l.ID, kind, key)
			if err != nil || e.Status != "intent" {
				return err
			}
			return store.FinishEffect(tx, sv.now(), e.ID, "intent", "", detail())
		}
		seen := devlane.DecodeFollowSeen(l.FollowSeen)
		if seen.Summarized() {
			if err := owe("reply", fmt.Sprintf("reply:%s:%d", l.ID, l.FollowTotal), func() string {
				return devlane.FollowReply(l.ID, l.FollowTotal, summary, pushed, os.Environ())
			}); err != nil {
				return err
			}
		}
		// ThreadRepliesReject passed them, so each thread has one.
		replies := devlane.RoundReplies(l)
		for _, t := range seen.Threads {
			r, ok := replies[t.ID]
			if !ok {
				continue
			}
			if err := owe(effThreadReply, threadKey(effThreadReply, l.ID, l.FollowTotal, t.ID), func() string {
				return devlane.ThreadReplyBody(l.ID, l.FollowTotal, t.ID, r.Body, os.Environ())
			}); err != nil {
				return err
			}
			if r.Resolve {
				if err := owe(effThreadResolve, threadKey(effThreadResolve, l.ID, l.FollowTotal, t.ID), func() string {
					return fmt.Sprintf("resolve thread %d", t.ID)
				}); err != nil {
					return err
				}
			}
		}
		seen.Threads, seen.Notes = nil, false
		l.FollowSeen = seen.Encode()
	}
	l.FollowRound, l.FollowBrief, l.ThreadReplies = "", "", nil
	// Read again soon: to post the replies and see what the push started.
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
	if rej := devlane.ThreadRepliesReject(l); rej.Feedback != "" {
		return sv.verifyReject(l, rej.Feedback, rej.Reason)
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
		l.PRTitle, l.PRBody, l.ThreadReplies = nil, nil, nil
		l.FollowRound, l.FollowBrief, l.Report = "", "", summary
		return nil
	}, nil
}

const cleanupRefused = "cleanup refused"

// mergedCleanup removes the worktree of a lane whose followed PR merged,
// through the captain's cleanup guards. A guard that refuses leaves the lane
// done, its reason on the lane for the captain.
func (sv *Supervisor) mergedCleanup(ev *store.Event, l *store.Lane) (app.Step, app.Change, error) {
	if l.State != string(lane.Done) || l.FollowEnd != "merged" {
		return app.Step{}, nil, reject("lane %s is %s, not done after its PR merged", l.ID, l.State)
	}
	result, err := sv.cleanWorktree(l)
	var refused *rejectErr
	if errors.As(err, &refused) {
		why := cleanupRefused + ": " + refused.Msg
		return app.Step{Kind: app.Wait, Result: why}, func(tx *sql.Tx) error {
			l.OutcomeReason = l.PRURL + " merged; " + why
			if err := store.SaveLane(tx, l, sv.now()); err != nil {
				return err
			}
			return sv.audit(tx, l, 0, ev.ID, "cleanup_refused", refused.Msg)
		}, nil
	}
	if err != nil {
		return app.Step{}, nil, err
	}
	return app.Step{Kind: app.Close, Result: result, Detail: l.PRURL + " merged; " + result}, func(tx *sql.Tx) error {
		l.WorktreeState, l.OutcomeReason = "removed", l.PRURL+" merged; cleaned up"
		return nil
	}, nil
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
