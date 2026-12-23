package dash

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/venkata91/agent-kernel/internal/lane"
	"github.com/venkata91/agent-kernel/internal/memory"
	"github.com/venkata91/agent-kernel/internal/store"
	"github.com/venkata91/agent-kernel/internal/supervisor"
)

// Card kinds beside the attention kinds, and who wrote a quote.
const (
	KindMemory      = "memory"
	KindSideFinding = "side_finding"

	ByWorker   = "worker"
	ByReviewer = "reviewer"
	ByJudge    = "judge"
	ByForge    = "forge"
	ByError    = "error"   // a dead event's last error, which can carry anyone's output
	ByUnknown  = "unknown" // kernel text that can embed anyone's words
)

// Decision is one pending decision card. It's apart from store.Decision,
// which is just a question row.
type Decision struct {
	Key              string // the attention key: one occurrence of one thing
	Kind             string // an attention kind, KindMemory or KindSideFinding
	Lane             string
	Since            int64 // when it started blocking, for the order
	Question         Text
	Draft            Text // the judge's draft answer or note, quoted, with any kernel refusal of it
	Options          []Option
	Rec              int    // index into Options, -1 for none
	RecBy            string // "kernel", "judge" or "worker"
	Confidence, Risk Bar
	Input            string // "answer", "steer" or "" for no free text
	ReadOnly         bool   // its actions stay in chat for now
	// Guards, sent back with every action.
	DecisionID int64  // the open question's id
	AtMove     int64  // store.LastMove when the snapshot was taken
	NoteHash   string // a memory card's note text, status and tier, hashed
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
	Event  int64  // the dead event a redrive sends again
	Note   int64  // the memory note
	URL    string // the merge link's PR
}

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
type builder struct{ q store.Q }

// decisions turns the snapshot's attention items, the unreviewed memory
// notes and the open side findings into cards, newest-blocking first.
func decisions(q store.Q, items []supervisor.AttentionItem) ([]Decision, error) {
	b := &builder{q: q}
	var out []Decision
	judgedFinding := map[int64]bool{}
	for _, it := range items {
		if it.Kind == supervisor.AttnPaused {
			continue // the user paused it
		}
		d, err := b.card(it)
		if err != nil {
			return nil, err
		}
		if it.Judge != nil && it.Judge.Verdict.ID != 0 {
			judgedFinding[it.Judge.Verdict.ID] = true
		}
		out = append(out, d)
	}
	notes, err := store.ListMemory(q, store.MemoryFilter{Statuses: []string{memory.Unreviewed}})
	if err != nil {
		return nil, err
	}
	for _, m := range notes {
		out = append(out, noteCard(m))
	}
	fs, err := store.OpenSideFindings(q)
	if err != nil {
		return nil, err
	}
	for _, f := range fs {
		if f.VerdictID != 0 && judgedFinding[f.VerdictID] {
			continue // the judge's item shows it
		}
		out = append(out, Decision{Key: fmt.Sprintf("side_finding:%d", f.ID), Kind: KindSideFinding, Lane: f.LaneID,
			Since:    f.CreatedAt,
			Question: Text{Kernel: "a worker saw a problem outside its task", Quote: f.Text, Who: ByWorker},
			Rec:      -1, Confidence: Bar{Unknown, "nothing checks a side finding"}, Risk: highest(nil),
			ReadOnly: true})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Since > out[j].Since })
	return out, nil
}

func (b *builder) card(it supervisor.AttentionItem) (Decision, error) {
	d := Decision{Key: it.Key, Kind: it.Kind, Rec: -1}
	v := it.Lane
	if v != nil {
		d.Lane, d.Since = v.ID, v.UpdatedAt
		var err error
		if d.AtMove, err = store.LastMove(b.q, v.ID); err != nil {
			return d, err
		}
	}
	head, err := b.headBar(v)
	if err != nil {
		return d, err
	}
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
	case it.Kind == supervisor.AttnQuestion && len(v.Questions) > 0:
		if j, err = b.question(&d, v); err != nil {
			return d, err
		}
		if j.refused && j.answer >= 1 && j.answer <= len(v.Questions[0].Options) {
			refused = j.answer - 1
		}
	case it.Kind == supervisor.AttnMergeReady:
		d.Question = kernel(it.Judge.Lead)
		d.Options = []Option{option(kernel("merge it on the forge: "+v.PRURL),
			Action{Kind: ActMergeLink, URL: v.PRURL})}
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
	if v != nil && d.DecisionID == 0 && !d.ReadOnly && v.State != string(lane.Done) &&
		v.State != string(lane.Closed) && !v.ReviewCycle.Pending && !v.SizeGate.Pending && !reviewOrJudge(v) {
		d.Input = InputSteer
	}
	d.Risk = highest(d.Options)
	return d, nil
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
	opts := slices.Clone(q.Options)
	if q.Recommendation != "" && !slices.Contains(opts, q.Recommendation) && who == ByWorker {
		opts = append(opts, q.Recommendation)
	}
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
	d.Rec = slices.Index(opts, q.Recommendation)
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

func option(label Text, a Action) Option {
	return Option{Label: label, Action: a, Risk: RiskOf(a.Kind)}
}

// answerKind is the action an answer to a kernel question takes.
func answerKind(answer string) string {
	switch {
	case answer == supervisor.SizeDeliver:
		return ActDeliverAnyway
	case answer == supervisor.SizeSplit:
		return ActSplit
	case answer == "ship anyway":
		return ActShipAnyway
	case answer == "fail":
		return ActFail
	case strings.HasPrefix(answer, "give it ") && strings.HasSuffix(answer, " more rounds"):
		return ActMoreRounds
	}
	return ActAnswer
}

// redriveKinds is the action each event type carries out, whose risk a
// redrive of it takes. A judged event can apply review_done proceed, which
// delivers past blocking findings, so it counts as one that pushes. A type missing here, or a redrive of any event, counts
// as one that pushes.
var redriveKinds = map[string]string{
	"kernel.deliver": ActRedrivePush, "kernel.thread_reply": ActRedrivePush, "kernel.cleanup": ActCleanup,
	"kernel.judged": ActRedrivePush, "kernel.checked": ActRedrive, "kernel.reviewed": ActRedrive,
	"kernel.ring": ActRedrive, "kernel.run_exited": ActRedrive, "kernel.decide": ActRedrive,

	"captain." + supervisor.CmdSubmit: ActRetry, "captain." + supervisor.CmdAdopt: ActFollow,
	"captain." + supervisor.CmdAnswer: ActAnswer, "captain." + supervisor.CmdPause: ActPause,
	"captain." + supervisor.CmdResume: ActResume, "captain." + supervisor.CmdCancel: ActCancel,
	"captain." + supervisor.CmdRetry: ActRetry, "captain." + supervisor.CmdCleanup: ActCleanup,
	"captain." + supervisor.CmdDiscard: ActDiscard, "captain." + supervisor.CmdRedrive: ActRedrivePush,
	"captain." + supervisor.CmdSteer: ActSteer, "captain." + supervisor.CmdSetChecks: ActSkipGates,
	"captain." + supervisor.CmdFollow: ActFollow, "captain." + supervisor.CmdApproveReplies: ActApproveReplies,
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
	o := option(kernel("redrive event "+fmt.Sprint(e.ID)), Action{Kind: ActRedrive, Event: e.ID})
	o.Risk = Bar{r.Level, "redrives " + e.Type + ": " + r.Why}
	return o
}

func reviewOrJudge(v *supervisor.LaneView) bool { return v.ReviewOf != "" || v.JudgeOf != "" }

// laneCmds are the captain commands a card offers, in order, by the
// lane.Table event each one fires.
var laneCmds = []struct {
	ev    lane.Event
	kind  string
	label string
}{
	{lane.Resume, ActResume, "resume"},
	{lane.Pause, ActPause, "pause"},
	{lane.Retry, ActRetry, "retry"},
	{lane.Follow, ActFollow, "follow the PR"},
	{lane.Unfollow, ActUnfollow, "stop following the PR"},
	{lane.Cancel, ActCancel, "cancel (keeps the worktree)"},
	{lane.Discard, ActDiscard, "discard"},
}

// laneOptions are the commands lane.Table lets the captain run in v's state.
func laneOptions(v *supervisor.LaneView) []Option {
	if reviewOrJudge(v) {
		return nil // the captain can't command the kernel's own lanes
	}
	s := lane.State(v.State)
	forPR := s != lane.Parked || v.ParkedReason == lane.ReasonFollow
	var out []Option
	for _, c := range laneCmds {
		if !slices.ContainsFunc(lane.Table, func(r lane.Rule) bool {
			return r.From == s && r.Event == c.ev && r.Actor == lane.Captain
		}) {
			continue
		}
		// Following needs a PR still open, and answering resumes a question.
		if c.ev == lane.Follow && (v.PRURL == "" || v.FollowEnd != "" || !forPR) ||
			c.ev == lane.Unfollow && !forPR || c.ev == lane.Resume && v.ParkedReason == lane.ReasonDecision {
			continue
		}
		o := option(kernel(c.label), Action{Kind: c.kind})
		if c.kind == ActDiscard {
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
		lead, note := supervisor.SplitActivity(v.Run, v.Activity)
		return Text{Kernel: lead, Quote: note, Who: ByWorker}
	case supervisor.AttnReview, supervisor.AttnUnread, supervisor.AttnStale:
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

// noteCard is a worker's note waiting for the user to confirm it.
func noteCard(m store.Memory) Decision {
	what := "a worker saved this note for " + m.Repo + ". It reaches a brief only once you confirm it"
	if m.Corrects != 0 {
		what += fmt.Sprintf(", and confirming it archives note %d, which it says is wrong", m.Corrects)
	}
	sum := sha256.Sum256([]byte(m.Text + "\x00" + m.Status + "\x00" + m.Tier))
	d := Decision{Key: fmt.Sprintf("memory:%d", m.ID), Kind: KindMemory, Lane: m.LaneID, Since: m.CreatedAt,
		Question: Text{Kernel: what, Quote: m.Text, Who: ByWorker}, Rec: -1,
		Confidence: Bar{Unknown, "nothing checks a note's text"}, NoteHash: hex.EncodeToString(sum[:8])}
	for _, o := range []struct{ kind, label string }{
		{ActConfirmWorkerNote, "confirm"}, {ActRevise, "revise"}, {ActForget, "forget"},
	} {
		opt := option(kernel(o.label), Action{Kind: o.kind, Note: m.ID})
		opt.Confidence = d.Confidence
		d.Options = append(d.Options, opt)
	}
	d.Risk = highest(d.Options)
	return d
}

// headBar is the confidence the stored evidence gives v's current head.
func (b *builder) headBar(v *supervisor.LaneView) (Bar, error) {
	if v == nil {
		return evidence{}.bar(), nil
	}
	l := &v.Lane
	delivered, err := supervisor.DeliveredHead(b.q, l.ID)
	if err != nil {
		return Bar{}, err
	}
	head := delivered
	switch {
	case l.SizeGate.Pending:
		head = l.SizeGate.Head
	case l.ReviewCycle.Pending:
		head = l.ReviewCycle.QuestionHead
	case head == "":
		head = l.VerifyHead
	}
	e := evidenceOf(l, head)
	if l.PRURL != "" && head != "" {
		e.pr = true
		f, err := store.GetForgePR(b.q, l.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return Bar{}, err
		case f.PRURL == l.PRURL && supervisor.DecodePRStatus(f.Status) != nil:
			st := supervisor.DecodePRStatus(f.Status)
			e.prGreen, e.prRed = supervisor.PRChecks(st, l, head)
			e.prRed = e.prRed && st.Head == head // an older head's red says nothing of this one
		}
	}
	return e.bar(), nil
}

func (b *builder) judged(laneID, class, occurrence string) (judged, error) {
	vs, err := store.Verdicts(b.q, laneID)
	return judgedOf(vs, class, occurrence), err
}
