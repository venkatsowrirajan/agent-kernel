package dash

import (
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// Bar levels.
const (
	Unknown = "unknown"
	Low     = "low"
	Medium  = "medium"
	High    = "high"
	// Neutral is a merge card's risk: the dashboard never carries it out.
	Neutral = "neutral"
)

// Bar is low, medium, high or unknown, with a one-line reason in kernel words.
type Bar struct{ Level, Why string }

var rank = map[string]int{Unknown: 0, Low: 1, Medium: 2, High: 3}

// Action kinds: every command or memory call a card can offer, one row of
// riskTable each.
const (
	ActDiscard        = "discard"
	ActDeliverAnyway  = "deliver_anyway"
	ActDeliverNoCheck = "deliver_unchecked"
	ActShipAnyway     = "ship_anyway"
	ActMergeLink      = "merge_link"
	ActApproveReplies = "approve_replies"
	ActPostReview     = "post_review"
	ActCleanup        = "cleanup"
	ActSkipGates      = "skip_gates"   // set_checks that can loosen a gate
	ActRedrivePush    = "redrive_push" // redriving an event that pushes, posts or deletes

	ActAnswer            = "answer"
	ActSteer             = "steer"
	ActSplit             = "split"
	ActMoreRounds        = "more_rounds"
	ActVerifyAgain       = "verify_again"
	ActFail              = "fail"
	ActRetry             = "retry"
	ActConfirmWorkerNote = "confirm_worker_note"
	ActReviseWorkerNote  = "revise_worker_note"

	ActPause    = "pause"
	ActResume   = "resume"
	ActCancel   = "cancel"
	ActFollow   = "follow"
	ActUnfollow = "unfollow"
	ActRevise   = "revise"
	ActForget   = "forget"
	ActRedrive  = "redrive" // redriving any other event
	ActMarkSent = "mark_sent"

	// Memory actions phase 5 offers, rated now so every action has a row.
	ActConfirmNote       = "confirm_note"        // your own note
	ActRestoreNote       = "restore_note"        // your own note
	ActRestoreWorkerNote = "restore_worker_note" // a worker's note
)

// riskTable is the only source of risk: never a model or a worker. Each row
// is a level, its rule, and each action's reason line.
var riskTable = []struct {
	level, rule string
	why         map[string]string
}{
	{High, "irreversible, deletes your data, outward-facing, or loosens a gate", map[string]string{
		ActDiscard:        "deletes the lane's branch and its worktree",
		ActDeliverAnyway:  "delivers a change over the repo's diff limit, or with checks that fail on its base too",
		ActDeliverNoCheck: "delivers this head unchecked and turns checks off for the lane",
		ActShipAnyway:     "delivers past open blocking review findings",
		ActMergeLink:      "merging on GitHub lands the change",
		ActApproveReplies: "posts the worker's replies on the PR",
		ActPostReview:     "posts the review on GitHub under your account",
		ActCleanup:        "removes the lane's worktree",
		ActSkipGates:      "can turn off the lane's checks or review",
		ActRedrivePush:    "sends again an event that pushes, posts or deletes your data",
	}},
	{Medium, "changes a lane's scope or direction, or costs another full run", map[string]string{
		ActAnswer:            "the answer steers the worker's next run",
		ActSteer:             "a steer changes the worker's direction",
		ActSplit:             "starts another full run to cut the change down",
		ActMoreRounds:        "starts more review rounds",
		ActVerifyAgain:       "runs the lane's checks as they are set now, and delivers only if they pass",
		ActFail:              "ends the lane as failed",
		ActRetry:             "starts another full run",
		ActConfirmWorkerNote: "puts a worker's words in every later brief in that repo",
		ActReviseWorkerNote:  "saving it makes the worker's text an active note in every later brief in that repo",
		ActRestoreWorkerNote: "puts a worker's words back on the path to every later brief in that repo",
		ActMarkSent:          "the kernel takes your word that it went out and never sends it again",
	}},
	{Low, "reversible bookkeeping", map[string]string{
		ActPause:    "reversible: resume picks it up",
		ActResume:   "reversible: pause stops it again",
		ActCancel:   "reversible: keeps the worktree, and retry picks it up",
		ActFollow:   "reversible: stop following ends it",
		ActUnfollow: "reversible: follow starts it again",
		ActRevise:   "reversible: edits your own copy of the note",
		ActForget:   "reversible: archives the note, which restore brings back",
		ActRedrive:  "sends again an event that neither pushes nor posts",

		ActConfirmNote: "reversible: marks your own note as still true",
		ActRestoreNote: "reversible: brings your own note back, and forget archives it again",
	}},
}

// RiskOf is action kind's row of riskTable.
func RiskOf(kind string) Bar {
	for _, r := range riskTable {
		if why, ok := r.why[kind]; ok {
			return Bar{r.level, why}
		}
	}
	return Bar{Unknown, "no risk rule covers this action"}
}

// highest is the riskiest of the options' bars, the card's risk.
func highest(opts []Option) Bar {
	b := Bar{Unknown, "nothing to act on here"}
	for _, o := range opts {
		if rank[o.Risk.Level] > rank[b.Level] {
			b = o.Risk
		}
	}
	return b
}

// delivers reports whether an action delivers the lane's head.
func delivers(kind string) bool {
	return kind == ActShipAnyway || kind == ActDeliverAnyway || kind == ActDeliverNoCheck || kind == ActMergeLink
}

// evidence is what the kernel has stored about a lane's current head.
type evidence struct {
	head         string
	checked      bool   // local checks passed on head, with the commands the lane runs now
	checksFailed string // why the lane's last checks failed on head, "" if they didn't
	approved     bool   // the kernel's reviewer approved head and no blocking finding is open
	blocking     bool   // an open blocking finding on head
	// prReviewClean is the stored factory-reviewer verdict on head coming
	// back clean (store.PRVerdict.Clean). A verdict on an older head doesn't
	// count.
	prReviewClean bool
	pr            bool
	unread        bool // nothing has read the lane's PR yet
	forge         supervisor.PREvidence
}

// evidenceOf reads l's review rounds for head. checked says whether the
// lane's current checks passed on it.
func evidenceOf(l *store.Lane, head string, checked bool) evidence {
	e := evidence{head: head}
	if head == "" {
		return e
	}
	e.checked = checked
	// Each model's latest round on this head speaks for it. Every delivery
	// resets the review budget, so this reads the whole history, not the
	// rounds since the last reset.
	seen := map[string]bool{}
	h := l.ReviewCycle.History
	for i := len(h) - 1; i >= 0; i-- {
		r := h[i]
		if r.Head != head || r.Verdict == "failed" || seen[r.Model] {
			continue
		}
		seen[r.Model] = true
		e.blocking = e.blocking || r.Blocking > 0
	}
	// Shipping anyway or a judge's proceed sets ReviewedHead without approval,
	// so approval also needs the rounds the supervisor counts as clean.
	e.approved = l.ReviewedHead == head && supervisor.ReviewClean(l.ReviewCycle, head) && !e.blocking &&
		l.ProceedVerdict == 0
	return e
}

// bar is the confidence the evidence gives the head: low for any evidence
// against it, high only when checks passed, the factory-reviewer review of
// the head came back clean and its PR is green. The kernel's own reviewer
// counts as evidence for, never as enough for high.
func (e evidence) bar() Bar {
	h := short(e.head)
	switch {
	case e.head == "":
		return Bar{Unknown, "no head to judge yet"}
	case e.blocking:
		return Bar{Low, "a blocking review finding is open on " + h}
	case e.checksFailed != "":
		return Bar{Low, e.checksFailed}
	case e.forge.Failing:
		return Bar{Low, "checks fail on the PR"}
	case e.forge.ChangesAsked:
		return Bar{Low, "a reviewer asked for changes on the PR"}
	case e.forge.Conflict:
		return Bar{Low, "the PR has merge conflicts"}
	case e.checked && e.prReviewClean && e.pr && e.forge.Green:
		return Bar{High, "checks passed, the factory-reviewer review of " + h + " came back clean, and its PR is green"}
	case !e.checked && !e.approved && !e.forge.CIGreen:
		return Bar{Unknown, "no checks, review or CI on record for " + h}
	}
	var for_, miss []string
	if e.checked {
		for_ = append(for_, "checks passed on "+h)
	} else {
		miss = append(miss, "no checks passed")
	}
	if e.approved {
		for_ = append(for_, "the kernel's reviewer approved it")
	}
	switch {
	case !e.pr:
		miss = append(miss, "with no PR there's no factory-reviewer review")
	case e.forge.Green:
		for_ = append(for_, "the PR is green")
		miss = append(miss, "no clean factory-reviewer review of it yet")
	case e.forge.CIGreen:
		// A conflict reads low above, so the forge hasn't said yet.
		for_ = append(for_, "CI is green on the PR")
		miss = append(miss, "no clean factory-reviewer review of it yet", "GitHub hasn't said whether it merges")
	case e.unread:
		miss = append(miss, "no clean factory-reviewer review of it yet", "nothing has read the PR yet")
	default:
		miss = append(miss, "no clean factory-reviewer review of it yet", "the PR isn't green")
	}
	return Bar{Medium, strings.Join(for_, ", ") + ", but " + strings.Join(miss, ", ")}
}

// judged is what the judge's verdicts say about one decision.
type judged struct {
	confidence string // the latest verdict's, "" for none
	answer     int    // the option it picked, from 1, 0 for none
	disagreed  bool   // tiers gave different answers
	refused    bool   // a hard rule refused the latest verdict
}

func judgedOf(vs []store.Verdict, class, occurrence string) judged {
	var j judged
	var first *store.Verdict
	for i := range vs {
		v := &vs[i]
		if v.Class != class || v.SubjectOccurrence != occurrence ||
			v.Status == store.VerdictShadow || v.Status == store.VerdictLate || v.Status == store.VerdictStale {
			continue
		}
		if first == nil {
			first = v
		} else if v.Action != first.Action || v.Answer != first.Answer {
			j.disagreed = true
		}
		j.confidence, j.answer, j.refused = v.Confidence, 0, v.Status == store.VerdictRefused
		if v.Action == "answer" {
			j.answer = v.Answer
		}
	}
	return j
}

// lower drops b to low when the judge doubts it. A verdict never raises a bar.
func (j judged) lower(b Bar) Bar {
	switch {
	case j.disagreed:
		return Bar{Low, "the judge's tiers disagreed"}
	case j.confidence == Low:
		return Bar{Low, "the judge's verdict was low confidence"}
	}
	return b
}

// optionBar is an option's confidence. A delivering option's is its head's,
// and any other is high only when the judge picked it with high confidence.
// The judge's pick that a hard rule refused is low.
func optionBar(kind string, head Bar, j judged, pickedByJudge, refusedPick bool) Bar {
	switch {
	case refusedPick:
		return Bar{Low, "a hard rule refused the judge's pick"}
	case delivers(kind), pickedByJudge && (j.disagreed || j.confidence == Low):
		return j.lower(head)
	case pickedByJudge && j.confidence == High:
		return Bar{High, "the judge picked it with high confidence"}
	}
	return Bar{Unknown, "no evidence about this choice"}
}
