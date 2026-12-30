package dash

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// Who wrote a quote.
const (
	ByWorker   = "worker"
	ByReviewer = "reviewer"
	ByJudge    = "judge"
	ByForge    = "forge"
	ByCaptain  = "captain"
	ByError    = "error"   // a dead event's last error, which can carry anyone's output
	ByUnknown  = "unknown" // kernel text that can embed anyone's words
)

// Decision is one pending decision card. It's apart from store.Decision,
// which is just a question row.
type Decision struct {
	Key      string // the attention key: one occurrence of one thing
	Kind     string // an attention kind
	Group    string // GroupBlocking, GroupReady or GroupHousekeeping
	Lane     string
	Since    int64 // when it started blocking, for the order
	Question Text
	Draft    Text // the judge's draft answer or note, quoted, with any kernel refusal of it
	// WorkerRec is a worker's recommendation that isn't one of its options,
	// quoted. The captain can send it only as a typed answer.
	WorkerRec        Text
	Options          []Option
	Rec              int    // index into Options, -1 for none
	RecBy            string // "kernel", "judge" or "worker"
	Facts            []Fact // the merge rule's facts on a merge_ready card
	Confidence, Risk Bar
	Read             *Read  // the lane's last PR read, nil when nothing reads its PR
	Input            string // "answer", "steer" or "" for no free text
	ReadOnly         bool   // its actions stay in chat for now
	// Guards, sent back with every action.
	DecisionID int64 // the open question's id
	AtMove     int64 // store.LastMove when the snapshot was taken
	// Note is the outbox note a notify_failed card is about, which places
	// the card in its workspace.
	Note *store.OutboxRow
	// ChangeRisk marks Risk as the PR change's risk, from its factory-reviewer
	// verdict, rather than the riskiest option's.
	ChangeRisk bool
	// RiskReason is the reviewer's own reason for that risk, quoted apart
	// from the kernel's bar reason.
	RiskReason string
	// Effect is the reply to GitHub a dead thread_reply event left at
	// intent, 0 for none. It may or may not have posted, so its card asks
	// you, and nothing sends it again until you pick.
	Effect int64
	// Doc is a decision doc's card, nil for any other kind.
	Doc *DocCard
}

// Option is one choice on a card.
type Option struct {
	Label            Text
	Action           Action
	Confidence, Risk Bar
}

// Action is one kernel command or memory call.
type Action struct {
	Kind   string // one of the Act kinds
	Answer string // what an answer sends
	Event  int64  // the dead event a redrive or mark_sent names
	Effect int64  // the effect mark_sent finishes
	Note   int64  // the memory note
	URL    string // the merge link's PR
}

// Fact is one condition of the merge rule, in kernel words, with whether it
// holds and the value it read.
type Fact struct {
	Name  string // a gate's name on the card: "PR review", "CI", "forge read" and the rest of gateNames
	Holds bool
	Value string
	Short string // what the kind line says when the fact fails, after "PR green, "
	// Missing marks a PR review fact with no review of the head at all, as
	// opposed to one that ran and isn't clean. The kind line words those two
	// itself.
	Missing bool
	// NoVerdict marks a PR review fact whose head a review ran on and
	// recorded no typed verdict.
	NoVerdict bool
	// Kernel marks a fact that fails only for the kernel's own merge: no
	// grant, a PR it doesn't follow, or a read it makes only before it
	// merges. The user's merge doesn't wait on it.
	Kernel bool
}

// Read is how old the forge's facts about a lane's PR are.
type Read struct {
	At       int64 // forge_prs.read_at, 0 before the first good read
	Failures int   // reads that failed since the last good one
	Finished bool  // the PR merged or closed, or kept going unfound, so nothing reads it again
	Stale    bool  // older than StaleRead or failing, as of the snapshot
}

// StaleRead is how old a PR read can get before its facts count as stale.
const StaleRead = 15 * 60 // seconds

// Groups, in the page's order.
const (
	GroupBlocking     = "blocking"
	GroupReady        = "ready"
	GroupHousekeeping = "housekeeping"
)

var groupOrder = map[string]int{GroupBlocking: 0, GroupReady: 1, GroupHousekeeping: 2}

// Text keeps the kernel's words apart from someone else's, which render only quoted.
type Text struct{ Kernel, Quote, Who string }

func kernel(s string) Text { return Text{Kernel: s} }

// Inputs and recommenders.
const (
	InputAnswer = "answer"
	InputSteer  = "steer"

	RecKernel = "kernel"
	RecJudge  = "judge"
	RecWorker = "worker"
)

const reviewFindingsMark = " Open blocking findings (reviewer text):\n"

// builder makes the cards of one snapshot inside its transaction.
type builder struct {
	q   store.Q
	now int64
}

// decisions turns the snapshot's attention items and open decision docs
// into cards, by group and longest blocked first inside each. Workers' notes wait on the Memory tab
// and side findings on Activity, so neither gets a card here.
func decisions(q store.Q, items []supervisor.AttentionItem, now int64) ([]Decision, error) {
	b := &builder{q: q, now: now}
	merging := map[string]bool{}
	for _, it := range items {
		if it.Kind == supervisor.AttnMergeReady && it.Lane != nil {
			merging[it.Lane.ID] = true
		}
	}
	var out []Decision
	for _, it := range items {
		if it.Kind == supervisor.AttnPaused {
			continue // the user paused it
		}
		if it.Kind == supervisor.AttnDashMessage || it.Kind == supervisor.AttnDocAnswer {
			continue // the Message captain box shows a message, and a doc's card its answers
		}
		if it.Kind == supervisor.AttnReview && it.Lane != nil && merging[it.Lane.ID] {
			continue // the merge_ready card says the same and more
		}
		if it.Kind == supervisor.AttnMemory {
			continue // the Memory tab shows each scope's budget
		}
		if it.Kind == supervisor.AttnMerged {
			continue // the kernel cleans up after a merge itself, and a refusal has its own card
		}
		d, err := b.card(it)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	docs, err := docDecisions(q)
	if err != nil {
		return nil, err
	}
	out = append(out, docs...)
	sort.SliceStable(out, func(i, j int) bool {
		if gi, gj := groupOrder[out[i].Group], groupOrder[out[j].Group]; gi != gj {
			return gi < gj
		}
		return out[i].Since < out[j].Since
	})
	return out, nil
}

// working is whether a lane in state s still works toward a delivery.
func working(s string) bool {
	switch lane.State(s) {
	case lane.Queued, lane.Running, lane.Parked, lane.Verifying, lane.Following:
		return true
	}
	return false
}

// groupOf places an item by its kind and its lane's state. Red means only
// that you are blocking a lane now, so done, closed, failed and cancelled
// lanes never block.
func groupOf(it supervisor.AttentionItem) string {
	v := it.Lane
	switch it.Kind {
	case supervisor.AttnQuestion, supervisor.AttnBlocked, supervisor.AttnStale, supervisor.AttnSilent,
		supervisor.AttnFollow:
		return GroupBlocking
	case supervisor.AttnDead:
		if supervisor.Stalls(v, it.Event) {
			return GroupBlocking
		}
		return GroupHousekeeping
	case supervisor.AttnJudge:
		switch {
		case it.Judge != nil && it.Judge.Verdict.Class == supervisor.ClassSideFinding:
			return GroupHousekeeping
		case v != nil && working(v.State):
			return GroupBlocking
		}
		return GroupReady
	case supervisor.AttnUnread:
		if v != nil && working(v.State) {
			return GroupBlocking
		}
		return GroupHousekeeping
	case supervisor.AttnMergeReady, supervisor.AttnReview, "pr_reminder", "pr_replies", supervisor.AttnBaseRed,
		supervisor.AttnMerged, supervisor.AttnPRClosed, supervisor.AttnCleanupRefused,
		supervisor.AttnPRNotFound:
		return GroupReady
	}
	return GroupHousekeeping // report, failed and anything new
}

func (b *builder) card(it supervisor.AttentionItem) (Decision, error) {
	d := Decision{Key: it.Key, Kind: it.Kind, Group: groupOf(it), Rec: -1}
	v := it.Lane
	if v != nil {
		// A plain lane-state item has waited since the lane entered its state.
		var at int64
		var err error
		if d.AtMove, at, err = store.LastMoveAt(b.q, v.ID); err != nil {
			return d, err
		}
		d.Lane, d.Since = v.ID, at
		if at == 0 {
			d.Since = v.UpdatedAt
		}
	}
	head, pr, err := b.headBar(v)
	if err != nil {
		return d, err
	}
	d.Read = pr.read
	var j judged
	refused := -1 // the option a hard rule refused as the judge's pick
	if it.Judge != nil && it.Judge.Verdict.ID != 0 {
		jv := it.Judge.Verdict
		if j, err = b.judged(jv.LaneID, jv.Class, jv.SubjectOccurrence); err != nil {
			return d, err
		}
		d.Since = jv.CreatedAt
	}
	switch {
	case it.Event != nil:
		e := it.Event
		d.Lane, d.Since = e.LaneID, e.DoneAt
		d.Question = Text{Kernel: supervisor.DeadLead(e), Quote: e.LastError, Who: ByError}
		d.Options = []Option{redrive(e)}
		head = Bar{Unknown, "nothing says whether a redrive will succeed"}
		if err := b.stuckSend(&d, e, v); err != nil {
			return d, err
		}
	case it.Outbox != nil:
		// Resending a note is for the captain, so the card only reports.
		r := it.Outbox
		d.Since, d.ReadOnly, d.Note = r.UpdatedAt, true, r
		d.Question = Text{Kernel: "the notify command didn't deliver a note", Quote: it.Note().Text, Who: ByError}
	case it.Kind == supervisor.AttnQuestion && len(v.Questions) > 0:
		if j, err = b.question(&d, v); err != nil {
			return d, err
		}
		if j.refused && j.answer >= 1 && j.answer <= len(v.Questions[0].Options) {
			refused = j.answer - 1
		}
	case it.Kind == supervisor.AttnMergeReady:
		d.Question = kernel(it.Judge.Lead)
		d.Options = []Option{option(kernel("review the diff, then merge it on GitHub"),
			Action{Kind: ActMergeLink, URL: v.PRURL})}
		if d.Facts, err = b.mergeFacts(v, pr); err != nil {
			return d, err
		}
	default:
		d.Question = textOf(it)
		d.Options = laneOptions(v)
		if it.Kind == "pr_replies" {
			d.Options = append(d.Options, option(kernel("approve the PR replies"), Action{Kind: ActApproveReplies}))
			d.ReadOnly = true
		}
		if it.Judge != nil && it.Judge.Verdict.Class == supervisor.ClassSideFinding {
			// Acting on side findings stays in chat. The judge's note is its own quote.
			finding := it.Judge.Words
			if r := it.Judge.Verdict.Reason; r != "" {
				finding, _ = strings.CutSuffix(finding, "\n(the judge: "+r+")")
			}
			d.Question = Text{Kernel: it.Judge.Lead, Quote: finding, Who: ByWorker}
			d.Draft = Text{Quote: it.Judge.Verdict.Reason, Who: ByJudge}
			d.Options, d.ReadOnly = nil, true
		}
		if it.Kind == supervisor.AttnUnread && len(v.Unread) > 0 && v.Unread[len(v.Unread)-1].GaveUpAt > 0 {
			d.Since = v.Unread[len(v.Unread)-1].GaveUpAt
		}
	}
	d.Confidence = j.lower(head)
	for i := range d.Options {
		d.Options[i].Confidence = optionBar(d.Options[i].Action.Kind, head, j, d.RecBy == RecJudge && i == d.Rec,
			i == refused)
	}
	if d.DecisionID == 0 && d.Effect == 0 && !d.ReadOnly && slices.Contains(buttons(v), ActSteer) {
		d.Input = InputSteer
	}
	d.Risk = cardRisk(d)
	if v != nil && v.PRURL != "" && it.Event == nil && d.Kind != supervisor.AttnMergeReady {
		d.Risk, d.ChangeRisk = changeRisk(pr), true
		if d.Risk.Level != Unknown {
			d.RiskReason = pr.review.Risk.Reason
		}
	}
	return d, nil
}

// mergeFacts are the gated merge's gates on v's PR, as the evaluator the
// kernel merges by reads them (supervisor.MergeGates), so the card and the
// kernel never disagree. The forge reads the kernel makes only right before
// its own merge aren't made for a card, so those gates say so and count as
// the kernel's own holds.
func (b *builder) mergeFacts(v *supervisor.LaneView, pr prRead) ([]Fact, error) {
	gs, err := supervisor.MergeGates(b.q, supervisor.MergeInput{Lane: &v.Lane, Now: b.now, MaxAge: StaleRead})
	if err != nil {
		return nil, err
	}
	fs := make([]Fact, 0, len(gs))
	for _, g := range gs {
		n := gateNames[g.Name]
		f := Fact{Name: n.name, Holds: g.Holds, Value: g.Value, Short: n.short, Kernel: g.Kernel}
		if g.Name == supervisor.GateReview {
			f.Missing = !g.Holds && pr.review == nil
			f.NoVerdict = g.NoVerdict
		}
		fs = append(fs, f)
	}
	return fs, nil
}

// gateNames are each gate's fact name and the words the kind line uses
// when it fails.
var gateNames = map[string]struct{ name, short string }{
	supervisor.GateGrant:     {"merge grant", "merging off"},
	supervisor.GateLane:      {"lane", "lane has open work"},
	supervisor.GatePR:        {"forge read", "PR read not fresh"},
	supervisor.GateHead:      {"head", "head not settled"},
	supervisor.GateStacked:   {"stack", "stacked on another PR"},
	supervisor.GateCI:        {"CI", "CI not green on this head"},
	supervisor.GateReview:    {"PR review", "review not clean"},
	supervisor.GateBase:      {"base", "base moved since the review"},
	supervisor.GateChanges:   {"changes request", "changes requested"},
	supervisor.GateThreads:   {"review threads", "unresolved review threads"},
	supervisor.GateGitHub:    {"mergeable", "GitHub won't merge it yet"},
	supervisor.GateBypass:    {"bypass", "token could bypass the base's rules"},
	supervisor.GateHoldPaths: {"hold paths", "touches a hold path"},
}

func short(h string) string { return h[:min(7, len(h))] }

// staleWhy says why a PR read can't be trusted.
func staleWhy(r *Read) string {
	switch {
	case r == nil || r.At == 0 && r.Failures == 0:
		return "nothing has read the PR yet"
	case r.Failures == 1:
		return "the last PR read failed"
	case r.Failures > 1:
		return fmt.Sprintf("the last %d PR reads failed", r.Failures)
	}
	return "the PR read is stale"
}

// question is a parked lane's open question, a worker's or the kernel's.
func (b *builder) question(d *Decision, v *supervisor.LaneView) (j judged, err error) {
	q := v.Questions[0]
	d.DecisionID, d.Since = q.ID, q.CreatedAt
	who := ByWorker
	if q.Asker == store.AskerKernel {
		who, d.RecBy = "", RecKernel
		d.Question = kernel(q.Question)
		if lead, findings, ok := strings.Cut(q.Question, reviewFindingsMark); ok {
			d.Question = Text{Kernel: lead + strings.TrimSuffix(reviewFindingsMark, "\n"), Quote: findings,
				Who: ByReviewer}
		}
	} else {
		d.Question, d.RecBy, d.Input = Text{Quote: q.Question, Who: ByWorker}, RecWorker, InputAnswer
	}
	opts := q.Options
	for _, o := range opts {
		kind := ActAnswer
		if who == "" {
			kind = answerKind(o)
		}
		label := kernel(o)
		if who != "" {
			label = Text{Quote: o, Who: who}
		}
		d.Options = append(d.Options, option(label, Action{Kind: kind, Answer: o}))
	}
	// A recommendation that isn't an option stays the worker's words.
	if q.Recommendation != "" {
		d.Rec = slices.Index(opts, q.Recommendation)
		if d.Rec < 0 && who == ByWorker {
			d.WorkerRec = Text{Quote: q.Recommendation, Who: ByWorker}
		}
	}
	if q.Draft != "" || q.Refusal != "" {
		if j, err = b.judged(v.ID, supervisor.ClassWorkerQuestion, fmt.Sprint(q.ID)); err != nil {
			return j, err
		}
		d.RecBy, d.Rec = RecJudge, -1
		// The kernel doesn't recommend a pick a hard rule refused.
		if j.answer >= 1 && j.answer <= len(q.Options) && !j.refused {
			d.Rec = j.answer - 1
		}
		d.Draft = Text{Quote: q.Draft, Who: ByJudge}
		if q.Refusal != "" {
			d.Draft.Kernel = "the kernel refused the judge's answer under hard " + q.Refusal
		}
	}
	if d.Rec < 0 {
		d.RecBy = ""
	}
	return j, nil
}

// inputKinds is the action the free text of each input kind sends.
var inputKinds = map[string]string{InputAnswer: ActAnswer, InputSteer: ActSteer}

// cardRisk is the riskiest thing the card lets the captain do: an option or
// the free text it takes.
func cardRisk(d Decision) Bar {
	if d.Kind == supervisor.AttnMergeReady {
		// The dashboard never carries out the merge, so the best outcome
		// doesn't read as the most alarming one.
		return Bar{Neutral, "you merge on GitHub · outward-facing"}
	}
	opts := d.Options
	if kind, ok := inputKinds[d.Input]; ok {
		opts = append(slices.Clip(opts), option(kernel(""), Action{Kind: kind}))
	}
	return highest(opts)
}

// changeRisk is a PR lane's change risk: the level of the factory-reviewer
// verdict on its current head. Its reason is the reviewer's text, so the card
// quotes it apart (RiskReason). Each option keeps its own action risk.
func changeRisk(pr prRead) Bar {
	if pr.review == nil || rank[pr.review.RiskLevel()] == 0 {
		return Bar{Unknown, "not reviewed: no factory-reviewer review of the current head"}
	}
	return Bar{pr.review.RiskLevel(), "the factory-reviewer review of " + short(pr.head) + " rates the change " +
		pr.review.RiskLevel()}
}

func option(label Text, a Action) Option {
	return Option{Label: label, Action: a, Risk: RiskOf(a.Kind)}
}

// answerKind is the action an answer to a kernel question takes.
func answerKind(answer string) string {
	switch {
	case answer == supervisor.SizeDeliver:
		return ActDeliverAnyway
	case answer == supervisor.SizeSplit || answer == supervisor.SizeRevise:
		return ActSplit
	case answer == supervisor.ChecksWithout:
		return ActDeliverNoCheck
	case answer == supervisor.ChecksAgain || answer == supervisor.BaseRedRetry:
		return ActVerifyAgain
	case answer == "ship anyway":
		return ActShipAnyway
	case answer == "fail":
		return ActFail
	case strings.HasPrefix(answer, "give it ") && strings.HasSuffix(answer, " more rounds"):
		return ActMoreRounds
	}
	return ActAnswer
}

// stuckSend turns a dead thread_reply's card into a question for you when
// its effect is still at intent: the reply may or may not have reached
// GitHub, and the kernel never sends it again on its own. Its two answers
// are the redrive and mark_sent the kernel already has. The card holds no
// lane up, but it waits on you alone, so it goes under Needs you.
func (b *builder) stuckSend(d *Decision, e *store.Event, v *supervisor.LaneView) error {
	if e.Type != "kernel.thread_reply" {
		return nil
	}
	err := b.q.QueryRow(`SELECT id FROM effects WHERE idem_key = ? AND kind = 'thread_reply' AND status = 'intent'`,
		strings.TrimSuffix(e.DedupKey, ":approved")).Scan(&d.Effect)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	on := "its PR"
	if v != nil {
		if n := prName(v.PRURL); n != "PR" {
			on = n
		}
	}
	d.Group = GroupBlocking
	d.Question.Kernel = "The factory tried to post a review reply on " + on + " and lost track of the result. " +
		"Check the PR, then pick one. Nothing sends it again until you do."
	again := redrive(e)
	again.Label = kernel("it's not there: send it again")
	sent := option(kernel("it's there: mark it as sent"), Action{Kind: ActMarkSent, Event: e.ID, Effect: d.Effect})
	d.Options = []Option{again, sent}
	return nil
}

// redriveKinds is the action each event type carries out, whose risk a
// redrive of it takes. A judged event can apply review_done proceed, which
// delivers past blocking findings, so it counts as one that pushes. A type
// missing here counts as one that pushes too.
var redriveKinds = map[string]string{
	"kernel.deliver": ActRedrivePush, "kernel.thread_reply": ActRedrivePush,
	"kernel.review_log": ActRedrivePush, "kernel.cleanup": ActCleanup,
	"kernel.judged": ActRedrivePush, "kernel.checked": ActRedrive, "kernel.reviewed": ActRedrive,
	"kernel.ring": ActRedrive, "kernel.run_exited": ActRedrive, "kernel.decide": ActRedrive,
	"kernel.pr_review": ActRedrive, "kernel.pr_review_end": ActRedrive,

	"captain." + supervisor.CmdSubmit: ActRetry, "captain." + supervisor.CmdAdopt: ActFollow,
	"captain." + supervisor.CmdAnswer: ActAnswer, "captain." + supervisor.CmdPause: ActPause,
	"captain." + supervisor.CmdResume: ActResume, "captain." + supervisor.CmdCancel: ActCancel,
	"captain." + supervisor.CmdRetry: ActRetry, "captain." + supervisor.CmdCleanup: ActCleanup,
	"captain." + supervisor.CmdDiscard: ActDiscard, "captain." + supervisor.CmdRedrive: ActRedrivePush,
	"captain." + supervisor.CmdMarkSent: ActMarkSent, "captain." + supervisor.CmdResendNote: ActRedrivePush,
	"captain." + supervisor.CmdSteer: ActSteer, "captain." + supervisor.CmdSetChecks: ActSkipGates,
	"captain." + supervisor.CmdFollow: ActFollow, "captain." + supervisor.CmdApproveReplies: ActApproveReplies,
	"captain." + supervisor.CmdPostReview: ActRedrivePush, // it posts a review on the PR
}

// redrive takes the risk of the action the event it sends again carries out.
func redrive(e *store.Event) Option {
	kind, ok := redriveKinds[e.Type]
	if !ok {
		kind = ActRedrivePush
	}
	var c supervisor.Command
	if e.Type == "captain."+supervisor.CmdAnswer && json.Unmarshal(e.Payload, &c) == nil {
		kind = answerKind(c.Answer)
	}
	r := RiskOf(kind)
	if why, ok := redriveWhy[e.Type]; ok {
		r.Why = why
	}
	o := option(kernel("redrive event "+fmt.Sprint(e.ID)), Action{Kind: ActRedrive, Event: e.ID})
	o.Risk = Bar{r.Level, "redrives " + e.Type + ": " + r.Why}
	return o
}

// redriveWhy are honest reason lines for unmapped event types that push,
// post and delete nothing. They keep the unmapped default's level until
// their rating is decided.
var redriveWhy = map[string]string{
	"worker.remember": "adds a worker note that waits for your review, or restates one, " +
		"and may archive older unreviewed notes over budget",
	"worker.read":   "acks the worker's messages",
	"worker.ruling": "records the worker's ruling",
}

func reviewOrJudge(v *supervisor.LaneView) bool { return v.ReviewOf != "" || v.JudgeOf != "" }

// laneCmd is a captain command a card offers, by the lane.Table event it fires.
type laneCmd struct {
	ev          lane.Event
	kind, label string
}

// laneCmds are the lane commands, in the order a card offers them.
var laneCmds = []laneCmd{
	{lane.Resume, ActResume, "resume"},
	{lane.Pause, ActPause, "pause"},
	{lane.Retry, ActRetry, "retry"},
	{lane.Follow, ActFollow, "follow the PR"},
	{lane.Unfollow, ActUnfollow, "stop following the PR"},
	{lane.Cancel, ActCancel, "cancel (keeps the worktree)"},
	{lane.Discard, ActDiscard, "discard"},
}

// laneOptions are the lane commands buttons offers in v's state, steer and
// answer aside, which the card takes as text.
func laneOptions(v *supervisor.LaneView) []Option {
	var out []Option
	for _, k := range buttons(v) {
		i := slices.IndexFunc(laneCmds, func(c laneCmd) bool { return c.kind == k })
		if i < 0 {
			continue
		}
		o := option(kernel(laneCmds[i].label), Action{Kind: k})
		if k == ActDiscard {
			o.Risk.Why = fmt.Sprintf("deletes branch %s and its worktree", v.Branch)
		}
		out = append(out, o)
	}
	return out
}

// textOf is an item's question: the kernel's lead and, quoted, whatever a
// worker, reviewer, judge or forge wrote.
func textOf(it supervisor.AttentionItem) Text {
	v := it.Lane
	if j := it.Judge; j != nil {
		who := ByForge
		switch {
		case it.Kind == "pr_replies":
			who = ByWorker
		case j.Words != "" && j.Words == j.Verdict.Reason:
			who = ByJudge // kernelItems quote the verdict's reason
		}
		return Text{Kernel: j.Lead, Quote: j.Words, Who: who}
	}
	switch it.Kind {
	case supervisor.AttnReport:
		return Text{Kernel: supervisor.ReportHeading(&v.Lane), Quote: v.Report, Who: ByWorker}
	case supervisor.AttnSilent:
		// The activity can embed process names and the worker's wait reason.
		lead := "the worker has gone quiet"
		if v.RelaunchWait != "" {
			lead = "the lane is waiting to relaunch"
		}
		return Text{Kernel: lead, Quote: v.Activity, Who: ByUnknown}
	case supervisor.AttnUnread:
		if len(v.Unread) == 0 {
			return kernel("the worker has not read a message")
		}
		m := v.Unread[len(v.Unread)-1]
		lead := fmt.Sprintf("the worker has not read message %d", m.Seq)
		if lane.State(v.State) == lane.Done {
			lead = fmt.Sprintf("the lane finished before the worker read message %d", m.Seq)
		}
		return Text{Kernel: lead, Quote: m.Text, Who: ByCaptain}
	case supervisor.AttnReview, supervisor.AttnStale:
		return kernel(it.Note().Text)
	}
	lead, words := supervisor.SplitWords(v.OutcomeReason, v.ReasonByWorker)
	switch {
	case v.ReasonByWorker || strings.HasPrefix(lead, "harness process exited"):
		return Text{Kernel: lead, Quote: words, Who: ByWorker}
	case words != "":
		return Text{Kernel: lead, Quote: words, Who: ByReviewer}
	}
	// An unsplit reason can embed a reviewer's, judge's or check's words.
	return Text{Kernel: "the lane's reason", Quote: v.OutcomeReason, Who: ByUnknown}
}

// prRead is what the forge's last read of a lane's PR says of its head.
type prRead struct {
	head  string
	read  *Read
	forge supervisor.PREvidence
	// ofHead is a decoded read of head itself, and mergeable what it says
	// of merging: "yes", "no" or "" when the forge hasn't said.
	ofHead    bool
	mergeable string
	review    *store.PRVerdict // the factory-reviewer verdict on head, nil for none
}

// headBar is the confidence the stored evidence gives v's current head, and
// what the last PR read says of it.
func (b *builder) headBar(v *supervisor.LaneView) (Bar, prRead, error) {
	var pr prRead
	if v == nil {
		return evidence{}.bar(), pr, nil
	}
	l := &v.Lane
	head, deliveredAt, err := delivery(b.q, l.ID)
	if err != nil {
		return Bar{}, pr, err
	}
	delivered := head
	switch {
	case l.SizeGate.Pending:
		head = l.SizeGate.Head
	case l.ChecksGate.Pending:
		head = l.ChecksGate.Head
	case l.ReviewCycle.Pending:
		head = l.ReviewCycle.QuestionHead
	case l.ReviewCycle.RefusedHead != "":
		head = l.ReviewCycle.RefusedHead
	case l.State == string(lane.Verifying) && l.VerifyStep == supervisor.StepChecks && l.VerifyHead != "":
		// VerifyHead holds only while the checks run, and it's newer than any delivery.
		head = l.VerifyHead
	}
	pr.head = head
	if l.PRURL != "" {
		f, err := store.GetForgePR(b.q, l.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return Bar{}, pr, err
		case f.PRURL == l.PRURL:
			pr.read = &Read{At: f.ReadAt, Failures: f.Failures, Finished: f.Finished}
			// A read the poller stopped because the PR went missing is
			// finished but says nothing current.
			pr.read.Stale = f.NotFound > 0 || !f.Finished && (f.Failures > 0 || f.ReadAt > 0 && b.now-f.ReadAt > StaleRead)
			if st := supervisor.DecodePRStatus(f.Status); st != nil && head != "" {
				pr.forge = supervisor.PRChecks(st, l, head)
				pr.ofHead = st.Head == head
				if pr.ofHead && st.Mergeable != nil {
					pr.mergeable = map[bool]string{true: "yes", false: "no"}[*st.Mergeable]
				}
				if st.Head != head {
					// An older head's checks and mergeability say nothing of this one.
					pr.forge.Failing, pr.forge.Conflict = false, false
				}
			}
		}
	}
	// Failed local checks count against a lane with no PR, since a PR
	// lane's bar is about the head that merges. They count when they ran on
	// the head judged, or when no gate judges a newer head and they ran
	// after the last delivery: a later round that failed, or a lane that
	// never delivered. A delivery after them supersedes them, as one with
	// checks off does. Events and effects share no sequence, so this orders
	// by their times in seconds, and a delivery in the same second as the
	// failure supersedes it.
	failedOn, failedAt, failedWhy, err := failedCheck(b.q, l.ID)
	if err != nil {
		return Bar{}, pr, err
	}
	if l.PRURL == "" && failedOn != "" && head == delivered && failedAt > deliveredAt {
		return Bar{Low, failedWhy}, pr, nil
	}
	if head == "" {
		return evidence{}.bar(), pr, nil
	}
	plan, err := supervisor.CheckPlan(b.q, l)
	if err != nil {
		return Bar{}, pr, err
	}
	e := evidenceOf(l, head, supervisor.ChecksPassed(l, plan, head))
	e.pr, e.forge = l.PRURL != "", pr.forge
	if _, _, n, err := devlane.ParsePRURL(l.PRURL); err == nil {
		sv, err := supervisor.HeadVerdict(b.q, l, n, head)
		if err != nil {
			return Bar{}, pr, err
		}
		if sv != nil {
			pr.review = &sv.Verdict
		}
	}
	e.prReviewClean = pr.review != nil && pr.review.Clean()
	if !e.checked && !e.pr && failedOn == head {
		e.checksFailed = failedWhy
	}
	e.unread = e.pr && (pr.read == nil || pr.read.At == 0)
	bar := e.bar()
	if e.pr && pr.read != nil && pr.read.Stale && !e.blocking {
		// Nothing that rests on a stale or failing read reads fresher than
		// it is, red CI, conflicts and changes requests included, and an
		// unknown bar names the read as its reason. Only local evidence
		// against stays low. That caps a gate's head too, even when the
		// read is of another head.
		bar = Bar{Unknown, staleWhy(pr.read)}
	}
	return bar, pr, nil
}

// delivery is the head the kernel last delivered for the lane and when.
// A push or adopt counts first, as supervisor.Delivery reads it. A
// no-mistakes handoff, which an older ak delivered, records a handoff effect
// instead, and a local delivery records no effect at all, only the
// verify_pass move whose detail ends " at " and the head.
func delivery(q store.Q, laneID string) (string, int64, error) {
	head, at, err := supervisor.Delivery(q, laneID)
	if err != nil || head != "" {
		return head, at, err
	}
	effs, err := store.LaneEffects(q, laneID)
	if err != nil {
		return "", 0, err
	}
	for i := len(effs) - 1; i >= 0; i-- {
		if e := effs[i]; e.Kind == "handoff" && e.Status == "done" {
			return e.ExternalID, e.UpdatedAt, nil
		}
	}
	var detail string
	err = q.QueryRow(`SELECT at, detail FROM audit WHERE lane_id = ? AND action = ? ORDER BY id DESC LIMIT 1`,
		laneID, string(lane.VerifyPass)).Scan(&at, &detail)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	if i := strings.LastIndex(detail, " at "); i >= 0 {
		head = detail[i+len(" at "):]
	}
	return head, at, nil
}

// failedCheck is the head the lane's last checks result failed on, when,
// and the bar's reason for it, or "" when it passed, ran no command or
// missed its tool.
func failedCheck(q store.Q, laneID string) (head string, at int64, why string, err error) {
	var payload string
	err = q.QueryRow(`SELECT payload, created_at FROM events WHERE lane_id = ? AND type = 'kernel.checked'
		AND status = 'done' ORDER BY id DESC LIMIT 1`, laneID).Scan(&payload, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, "", nil
	}
	if err != nil {
		return "", 0, "", err
	}
	var p struct {
		Head   string `json:"head"`
		Result struct {
			Command string             `json:"command"`
			Passed  bool               `json:"passed"`
			Missing string             `json:"missing"`
			Base    *devlane.BaseTests `json:"base"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(payload), &p) != nil || p.Result.Command == "" || p.Result.Missing != "" ||
		p.Result.Passed {
		return "", 0, "", nil
	}
	why = "checks failed on " + short(p.Head)
	if b := p.Result.Base; b.PreExisting() {
		why += ", and on base " + short(b.SHA) + " too"
	}
	return p.Head, at, why, nil
}

func (b *builder) judged(laneID, class, occurrence string) (judged, error) {
	vs, err := store.Verdicts(b.q, laneID)
	return judgedOf(vs, class, occurrence), err
}

// Hello is the line under the Decisions title: what needs you first. It
// counts cards as the page shows them, a lane's stack as one. An open
// decision doc sits with the cards that need you but holds no lane up, so
// it gets a sentence of its own.
func (s *Snapshot) Hello() string {
	var blocking, docs, rest int
	for _, g := range s.Groups() {
		for _, st := range g.Stacks {
			switch {
			case g.Blocking && st.Cards[0].Kind == KindDoc:
				docs++
			case g.Blocking:
				blocking++
			default:
				rest++
			}
		}
	}
	line := lanesHello(blocking, rest, docs)
	switch {
	case docs == 1:
		line += " One decision doc waits on your picks."
	case docs > 1:
		line += fmt.Sprintf(" %s decision docs wait on your picks.", count(docs))
	}
	return line
}

// lanesHello is Hello's sentence about the cards that hold a lane up and the
// rest. docs counts toward what's left after the lanes, but not as a card
// that can wait.
func lanesHello(blocking, rest, docs int) string {
	switch {
	case blocking == 1 && rest+docs == 0:
		return "One card holds a lane up. Clear it and you're done."
	case blocking == 1:
		return "One card holds a lane up. Clear it and the rest can wait."
	case blocking > 1 && rest+docs == 0:
		return fmt.Sprintf("%s cards hold a lane up. Clear those and you're done.", count(blocking))
	case blocking > 1:
		return fmt.Sprintf("%s cards hold a lane up. Clear those and the rest can wait.", count(blocking))
	case rest == 0 && docs > 0:
		return "Nothing holds a lane up."
	case rest == 1:
		return "Nothing holds a lane up. One card waits for when you have a moment."
	}
	return fmt.Sprintf("Nothing holds a lane up. %s cards wait for when you have a moment.", count(rest))
}

// count spells out a number up to nine, as a sentence opens with it.
func count(n int) string {
	if n >= 2 && n <= 9 {
		return []string{"Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine"}[n-2]
	}
	return fmt.Sprint(n)
}
