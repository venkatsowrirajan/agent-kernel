package supervisor

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The gated merge's gates (issue 205), in the order MergeGates checks them.
// The first one that fails is the one that holds the merge.
const (
	GateGrant     = "grant"
	GateLane      = "lane"
	GatePR        = "pr"
	GateHead      = "head"
	GateStacked   = "stacked"
	GateCI        = "ci"
	GateReview    = "review"
	GateBase      = "base"
	GateChanges   = "changes"
	GateThreads   = "threads"
	GateGitHub    = "github"
	GateBypass    = "bypass"
	GateHoldPaths = "hold_paths"
)

// MergeGate is one gate's result on a PR's head. Value is the kernel's words for
// what holds, or why it doesn't. Kernel marks a failure that only stops the
// kernel merging the PR itself: no grant, a PR the kernel doesn't follow, or
// a read the kernel makes only right before its own merge. The user's merge
// on GitHub doesn't wait on those.
type MergeGate struct {
	Name     string `json:"name"`
	Holds    bool   `json:"holds"`
	Value    string `json:"value"`
	Evidence string `json:"evidence,omitempty"`
	Kernel   bool   `json:"kernel,omitempty"`
	// NoVerdict marks a held review gate whose head a review ran on and
	// recorded no typed verdict.
	NoVerdict bool `json:"no_verdict,omitempty"`
	// Missing marks a held review gate with no typed verdict stored on the
	// head, whether or not a review ran on it.
	Missing bool `json:"-"`
}

// Bypass is a read of whether the token the kernel merges with could merge
// past the base's rules (devlane.PRMerger.CanBypass).
type Bypass struct {
	Can bool
	Why string
}

// MergeInput is what MergeGates reads beside the store. State and Bypass
// are the forge reads the kernel makes only for a lane whose stored gates
// hold, nil when not read: each then fails its gate, since an unknown never
// counts as a pass.
type MergeInput struct {
	Lane   *store.Lane
	State  *devlane.MergeState
	Bypass *Bypass
	// Now and MaxAge: a PR read older than MaxAge seconds at Now is stale.
	// MaxAge 0 sets no limit.
	Now, MaxAge int64
}

// MergeGates checks every gate of a kernel merge on the lane's PR at its
// exact head H: the head the poller's last read saw, which must be the head
// the kernel delivered. CI and the review count only on H. It returns
// every gate in order, each with its value and evidence, and makes no
// forge call. Every place that says whether a PR can merge reads it here.
func MergeGates(q store.Q, in MergeInput) ([]MergeGate, error) {
	g := gater{q: q, in: in, l: in.Lane}
	if err := g.load(); err != nil {
		return nil, err
	}
	for _, step := range []func() (MergeGate, error){g.grant, g.lane, g.pr, g.head, g.stacked, g.ci, g.review, g.base,
		g.changes, g.threads, g.github, g.bypass, g.holdPaths} {
		gate, err := step()
		if err != nil {
			return nil, err
		}
		g.out = append(g.out, gate)
	}
	return g.out, nil
}

// FirstHeld is the first gate that fails, the one that holds the merge, or
// false when every gate holds.
func FirstHeld(gs []MergeGate) (MergeGate, bool) {
	for _, g := range gs {
		if !g.Holds {
			return g, true
		}
	}
	return MergeGate{}, false
}

// gater holds what the gates share.
type gater struct {
	q   store.Q
	in  MergeInput
	l   *store.Lane
	out []MergeGate

	repo      *store.Repo // the lane's registered repo, nil for none
	grantRow  *store.MergeGrant
	f         *store.ForgePR // the poller's row, nil before any
	st        *devlane.PRStatus
	prNum     int
	h         string // the read's head, "" without a read of the open PR
	delivered string
	verdict   *store.StoredPRVerdict
}

func (g *gater) load() error {
	var err error
	if g.repo, err = store.RepoAtPath(g.q, g.l.Repo); err != nil {
		return err
	}
	if g.repo != nil {
		gr, found, err := store.LatestGrant(g.q, g.repo.Name)
		if err != nil {
			return err
		}
		if found {
			g.grantRow = &gr
		}
	}
	if g.f, err = store.GetForgePR(g.q, g.l.ID); errors.Is(err, store.ErrNotFound) {
		g.f = nil
	} else if err != nil {
		return err
	}
	if g.f != nil && g.f.PRURL == g.l.PRURL {
		g.st = DecodePRStatus(g.f.Status)
	}
	if g.st != nil && g.st.State == "OPEN" {
		g.h = g.st.Head
	}
	_, _, g.prNum, _ = devlane.ParsePRURL(g.l.PRURL)
	if g.delivered, err = DeliveredHead(g.q, g.l.ID); err != nil {
		return err
	}
	g.verdict, err = HeadVerdict(g.q, g.l, g.prNum, g.h)
	return err
}

func (g *gater) short() string { return short(g.h) }

func gateHeld(name, value string) MergeGate { return MergeGate{Name: name, Value: value} }

func gateHolds(name, value string) MergeGate { return MergeGate{Name: name, Holds: true, Value: value} }

// G1: the user's grant for the repo is on or shadow, and no pause holds
// every merge.
func (g *gater) grant() (MergeGate, error) {
	out := MergeGate{Name: GateGrant}
	since, paused, err := store.MergesPaused(g.q)
	if err != nil {
		return out, err
	}
	gr := g.grantRow
	switch {
	case paused:
		out.Value = "ak merge pause holds every merge, since " + time.Unix(since, 0).UTC().Format(time.RFC3339)
	case g.repo == nil:
		out.Value = "the lane's repo isn't registered, so it has no merge grant"
	case gr == nil || gr.Mode == store.MergeOff:
		out.Value = "merging is off for " + g.repo.Name
	case gr.Effective() == store.MergeOff:
		out.Value = fmt.Sprintf("grant %d for %s isn't verified: it has no matching audit row, or the repo changed "+
			"since, so it reads as off", gr.ID, g.repo.Name)
	case gr.Origin != store.PRRepoKey(g.l):
		out.Value = fmt.Sprintf("grant %d names %s, not the lane's origin %s", gr.ID, gr.Origin, store.PRRepoKey(g.l))
	default:
		out.Holds = true
		out.Value = fmt.Sprintf("merging is %s for %s", gr.Mode, g.repo.Name)
		if gr.Mode == store.MergeShadow {
			out.Value += ": the kernel records what it would merge and doesn't merge it"
		}
	}
	if gr != nil {
		out.Evidence = fmt.Sprintf("grant %d, set at %s from %s", gr.ID, time.Unix(gr.At, 0).UTC().Format(time.RFC3339),
			gr.SetBy)
	}
	out.Kernel = !out.Holds
	return out, nil
}

// G2: the kernel follows the lane's PR, a dev lane's own, and nothing on
// the lane is open: no question, no captain message unread, no follow round
// and no gate pending.
func (g *gater) lane() (MergeGate, error) {
	l := g.l
	ds, err := store.OpenDecisionsOf(g.q, []string{l.ID})
	if err != nil {
		return MergeGate{}, err
	}
	ms, err := store.UnackedMessagesOf(g.q, []string{l.ID})
	if err != nil {
		return MergeGate{}, err
	}
	gate := func(value string, kernel bool) (MergeGate, error) {
		return MergeGate{Name: GateLane, Value: value, Kernel: kernel}, nil
	}
	switch {
	case l.Pack != lane.KindDev || l.ReviewOf != "" || l.JudgeOf != "":
		return gate("only a dev lane's own PR merges", false)
	case len(ds[l.ID]) > 0:
		return gate("the lane has an open question", false)
	case len(ms[l.ID]) > 0:
		return gate("the lane has a captain message no worker has read", false)
	case l.FollowRound != "":
		return gate("a follow round is under way: "+l.FollowRound, false)
	case l.SizeGate.Pending:
		return gate("the diff-size gate waits for an answer", false)
	case l.ChecksGate.Pending:
		return gate("the checks gate waits for an answer", false)
	case l.ReviewCycle.Pending:
		return gate("the review cycle waits for an answer", false)
	case l.State == string(lane.Parked):
		return gate("the lane is parked", false)
	case devlane.DecodeFollowSeen(l.FollowSeen).Adopted:
		return gate("an adopted PR waits for your merge", true)
	case l.State != string(lane.Following):
		return gate("the kernel doesn't follow this PR", l.State == string(lane.Done))
	}
	return MergeGate{Name: GateLane, Holds: true, Value: "the kernel follows the PR, and nothing on the lane is open"}, nil
}

// G3: a good read of the lane's own PR, recent enough, shows it open.
func (g *gater) pr() (MergeGate, error) {
	f, st := g.f, g.st
	switch {
	case f == nil || f.PRURL != g.l.PRURL || st == nil && f.Failures == 0:
		return gateHeld(GatePR, "nothing has read the PR yet"), nil
	case f.NotFound > 0:
		return gateHeld(GatePR, "the last PR read found no PR"), nil
	case f.Failures == 1:
		return gateHeld(GatePR, "the last PR read failed"), nil
	case f.Failures > 1:
		return gateHeld(GatePR, fmt.Sprintf("the last %d PR reads failed", f.Failures)), nil
	case g.in.MaxAge > 0 && g.in.Now-f.ReadAt > g.in.MaxAge:
		return gateHeld(GatePR, "the PR read is stale"), nil
	case st.State != "OPEN":
		return gateHeld(GatePR, "the PR is "+strings.ToLower(st.State)), nil
	}
	out := gateHolds(GatePR, fmt.Sprintf("PR #%d is open", g.prNum))
	out.Evidence = "read at " + time.Unix(f.ReadAt, 0).UTC().Format(time.RFC3339)
	return out, nil
}

// G4: the read's head is the one the kernel delivered, on the lane's branch
// and base, and two reads in a row saw it.
func (g *gater) head() (MergeGate, error) {
	switch {
	case g.h == "":
		return gateHeld(GateHead, "no read of the open PR's head"), nil
	case g.delivered != g.h:
		return gateHeld(GateHead, fmt.Sprintf("the PR is at %s, not %s, the head the kernel delivered", g.short(),
			short(g.delivered))), nil
	case !factsOf(g.st, g.l, g.h).matches:
		return gateHeld(GateHead, fmt.Sprintf("the PR isn't from %s into %s", g.l.Branch, g.l.BaseBranch)), nil
	case g.f.StableHead != g.h:
		return gateHeld(GateHead, g.short()+" hasn't settled: one read saw it so far"), nil
	}
	out := gateHolds(GateHead, g.short()+" is the head the kernel delivered, settled since "+
		time.Unix(g.f.StableAt, 0).UTC().Format(time.RFC3339))
	out.Evidence = g.h
	return out, nil
}

// G5: the PR's base is the repo's base branch, and no open PR's head is
// its base.
func (g *gater) stacked() (MergeGate, error) {
	if g.st == nil {
		return gateHeld(GateStacked, "no read of the PR's base"), nil
	}
	trunk := ""
	if g.repo != nil {
		trunk = g.repo.Base
	}
	if trunk == "" {
		path := g.l.Repo
		if g.repo != nil {
			path = g.repo.Path
		}
		trunk = devlane.DefaultBranch(path)
	}
	if g.st.Base != trunk {
		return gateHeld(GateStacked, fmt.Sprintf("the PR's base is %s, not the repo's base branch %s", g.st.Base, trunk)), nil
	}
	if url := devlane.DecodeFollowSeen(g.l.FollowSeen).BasePRURL; url != "" {
		merged, err := prMerged(g.q, url)
		if err != nil {
			return MergeGate{}, err
		}
		if !merged {
			return gateHeld(GateStacked, "the PR is stacked on "+url+", which isn't merged"), nil
		}
	}
	return gateHolds(GateStacked, "the PR's base is "+trunk+", the repo's base branch"), nil
}

// G6: CI is green on H. A run that failed only because GitHub cancelled
// jobs before they ran a step counts as pending, not failed.
func (g *gater) ci() (MergeGate, error) {
	if g.h == "" {
		return gateHeld(GateCI, "no read of the PR's CI"), nil
	}
	st := *g.st
	st.Runs = make([]devlane.CIRun, len(g.st.Runs))
	var unrun []string
	for i, r := range g.st.Runs {
		if r.Result == devlane.CIFail && r.NotRun {
			r.Result = devlane.CIPending
			unrun = append(unrun, r.Name)
		}
		st.Runs[i] = r
	}
	f := factsOf(&st, g.l, g.h)
	switch {
	case f.ciGreen:
		out := gateHolds(GateCI, "CI is green on "+g.short())
		out.Evidence = "read at " + time.Unix(g.f.ReadAt, 0).UTC().Format(time.RFC3339)
		return out, nil
	case f.failing():
		return gateHeld(GateCI, "CI fails on "+g.short()+": "+strings.Join(f.failNames(), ", ")), nil
	case !st.RequiredKnown:
		return gateHeld(GateCI, "the base's required checks couldn't be read"), nil
	case len(unrun) > 0:
		return gateHeld(GateCI, fmt.Sprintf("CI is pending on %s: %s had jobs cancelled before they ran, as when no runner "+
			"takes them, so they need a rerun", g.short(), strings.Join(unrun, ", "))), nil
	}
	return gateHeld(GateCI, "CI hasn't passed on "+g.short()+" yet"), nil
}

// G7: a clean typed verdict on H from a PR review lane, and no judge sent H
// on over a blocking finding.
func (g *gater) review() (MergeGate, error) {
	v := g.verdict
	if v == nil {
		out := MergeGate{Name: GateReview, Value: "no PR review of " + g.short() + " yet", Missing: true}
		if g.h == "" {
			out.Value = "no read of the PR's head to review"
			return out, nil
		}
		n, err := HeadNoVerdict(g.q, g.l, g.prNum, g.h)
		if err != nil || n == nil {
			return out, err
		}
		out.Value, out.NoVerdict = n.Text(), true
		return out, nil
	}
	ev := fmt.Sprintf("verdict of lane %s at %s", v.Lane, time.Unix(v.At, 0).UTC().Format(time.RFC3339))
	by, err := store.GetLane(g.q, v.Lane)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return MergeGate{}, err
	}
	out := MergeGate{Name: GateReview, Evidence: ev}
	switch {
	case by == nil || by.Pack != lane.KindReport || by.PR != g.prNum:
		out.Value = "the review of " + g.short() + " isn't from a PR review lane of this PR"
	case !v.Verdict.Clean():
		out.Value = "the review of " + g.short() + " isn't clean: " + v.Verdict.Summary()
	default:
		sentOn, err := g.sentOn()
		if err != nil {
			return out, err
		}
		if sentOn {
			out.Value = "a judge sent " + g.short() + " on over a blocking finding"
		} else {
			out.Holds, out.Value = true, "a clean PR review of "+g.short()
		}
	}
	return out, nil
}

// sentOn reports whether a judge's proceed sent H on over the review.
func (g *gater) sentOn() (bool, error) {
	if g.l.ProceedVerdict == 0 {
		return false, nil
	}
	pv, err := store.GetVerdict(g.q, g.l.ProceedVerdict)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil && pv.SubjectHead == g.h, err
}

// G8: the review saw the base's tip as the read shows it, or a merged-tree
// check of H on that tip passed.
func (g *gater) base() (MergeGate, error) {
	switch {
	case g.verdict == nil:
		return gateHeld(GateBase, "no review to compare the base with"), nil
	case g.st.BaseSHA == "":
		return gateHeld(GateBase, "the PR read has no base tip"), nil
	case g.verdict.Verdict.BaseSHA == g.st.BaseSHA:
		return gateHolds(GateBase, "the review saw the base at its tip, "+short(g.st.BaseSHA)), nil
	}
	tip := short(g.st.BaseSHA)
	c, err := store.LaneMergedCheck(g.q, g.l.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return MergeGate{}, err
	}
	switch {
	case c == nil || c.Head != g.h || c.Base != g.st.BaseSHA:
		return gateHeld(GateBase, "the base moved to "+tip+" since the review, and no merged-tree check ran on it"), nil
	case c.Status == store.MergedPassed:
		out := gateHolds(GateBase, "the merged-tree check passed on the base's tip, "+tip)
		out.Evidence = "merged-tree check at " + time.Unix(c.EndedAt, 0).UTC().Format(time.RFC3339)
		return out, nil
	case c.Status == store.MergedFailed:
		return gateHeld(GateBase, "the merged-tree check failed on the base's tip, "+tip), nil
	}
	return gateHeld(GateBase, "the merged-tree check on the base's tip, "+tip+", hasn't ended"), nil
}

// G9: no reviewer's latest review asks for changes, and GitHub's review
// decision neither asks for changes nor waits for a review.
func (g *gater) changes() (MergeGate, error) {
	switch {
	case g.h == "":
		return gateHeld(GateChanges, "no read of the PR's reviews"), nil
	case factsOf(g.st, g.l, g.h).changesAsked:
		return gateHeld(GateChanges, "a reviewer asked for changes on the PR"), nil
	case g.in.State == nil:
		return MergeGate{Name: GateChanges, Kernel: true, Value: "no changes request in the PR's reviews, and GitHub's " +
			"review decision isn't read yet"}, nil
	}
	switch d := g.in.State.ReviewDecision; d {
	case "CHANGES_REQUESTED":
		return gateHeld(GateChanges, "GitHub's review decision asks for changes"), nil
	case "REVIEW_REQUIRED":
		return gateHeld(GateChanges, "GitHub's review decision waits for a required review"), nil
	}
	return gateHolds(GateChanges, "no outstanding changes request on the PR"), nil
}

// G10: no review thread on the PR is unresolved.
func (g *gater) threads() (MergeGate, error) {
	ms := g.in.State
	switch {
	case ms == nil:
		return MergeGate{Name: GateThreads, Kernel: true, Value: "the PR's review threads aren't read yet"}, nil
	case ms.UnresolvedThreads == 1:
		return gateHeld(GateThreads, "a review thread on the PR is unresolved"), nil
	case ms.UnresolvedThreads > 1:
		return gateHeld(GateThreads, fmt.Sprintf("%d review threads on the PR are unresolved", ms.UnresolvedThreads)), nil
	}
	return gateHolds(GateThreads, "every review thread on the PR is resolved"), nil
}

// G11: GitHub says H merges cleanly, with no merge queue, and the PR isn't
// a draft.
func (g *gater) github() (MergeGate, error) {
	ms := g.in.State
	if ms == nil {
		switch m := g.st; {
		case g.h == "":
			return gateHeld(GateGitHub, "no read of whether the PR merges"), nil
		case m.Mergeable == nil:
			return gateHeld(GateGitHub, "GitHub hasn't said whether "+g.short()+" merges"), nil
		case !*m.Mergeable:
			return gateHeld(GateGitHub, "the PR has merge conflicts"), nil
		}
		return MergeGate{Name: GateGitHub, Kernel: true, Value: "mergeable, no conflict; GitHub's merge state isn't read yet"},
			nil
	}
	switch {
	case ms.State != "OPEN" || ms.Head != g.h || g.h == "":
		return gateHeld(GateGitHub, "GitHub's merge state read isn't of the open PR at "+g.short()), nil
	case ms.Draft:
		return gateHeld(GateGitHub, "the PR is a draft"), nil
	case ms.MergeQueue:
		return gateHeld(GateGitHub, "the base uses a merge queue, which the kernel leaves to you"), nil
	case ms.Mergeable != "MERGEABLE":
		return gateHeld(GateGitHub, "GitHub reads the PR's mergeable as "+ms.Mergeable), nil
	case ms.Status != "CLEAN":
		return gateHeld(GateGitHub, "GitHub reads the PR's merge state as "+ms.Status+", not CLEAN"), nil
	}
	return gateHolds(GateGitHub, "GitHub says "+g.short()+" merges cleanly"), nil
}

// G12: the token the kernel merges with can't merge past the base's rules.
func (g *gater) bypass() (MergeGate, error) {
	b := g.in.Bypass
	switch {
	case b == nil:
		return MergeGate{Name: GateBypass, Kernel: true, Value: "whether the kernel's token can bypass the base's rules isn't " +
			"read yet"}, nil
	case b.Can:
		return MergeGate{Name: GateBypass, Value: "the kernel's token could merge past the base's rules", Evidence: b.Why}, nil
	}
	return MergeGate{Name: GateBypass, Holds: true, Value: "the kernel's token can't bypass the base's rules",
		Evidence: b.Why}, nil
}

// G13: the PR changes no path the grant holds. Nothing sets hold paths yet,
// so a grant that names any holds every merge until the kernel checks the
// PR's paths against them.
func (g *gater) holdPaths() (MergeGate, error) {
	if g.grantRow == nil {
		return gateHolds(GateHoldPaths, "no grant names hold paths"), nil
	}
	paths, err := store.GrantHoldPaths(g.q, g.grantRow.ID)
	if err != nil {
		return MergeGate{}, err
	}
	if len(paths) > 0 {
		return gateHeld(GateHoldPaths, fmt.Sprintf("grant %d names hold paths (%s), which the kernel doesn't check yet",
			g.grantRow.ID, strings.Join(paths, ", "))), nil
	}
	return gateHolds(GateHoldPaths, "the grant names no hold paths"), nil
}
