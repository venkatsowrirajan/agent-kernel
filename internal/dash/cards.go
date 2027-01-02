package dash

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// Group is one of the Decisions page's three groups of cards. Tone and
// Icon colour and mark its heading.
type Group struct {
	ID, Name, Tone, Icon string
	Blocking             bool
	Stacks               []Stack
}

// Card is a Decision with what its card shows of the lane and event.
type Card struct {
	Decision
	N         int // the card's place on the page, for element ids
	L         *supervisor.LaneView
	Ev        *store.Event
	StartOpen bool
	// In is the lane whose stack the card is a row of, "" when it stands
	// alone.
	In string
	// Workspace names the card's lane's workspace, "" for a card with no
	// lane or while default is the only workspace.
	Workspace string
	now       int64
}

// Stack is one lane's cards, with those of the review and judge lanes
// serving it, shown as one card with a row per item. A card with no lane
// stacks alone.
type Stack struct {
	Key   string // "lane:" and the lane's id, or the lone card's key
	Lane  Card   // the lane itself, with no decision of its own
	Cards []Card // most urgent first
}

// Title is the stack's heading: its lane's title, or a lone card's own.
func (s Stack) Title() string {
	if s.Lane.Lane == "" {
		return s.Cards[0].Title()
	}
	return s.Lane.Title()
}

// Kinds names the stack's items in order, for its face.
func (s Stack) Kinds() string {
	names := make([]string, len(s.Cards))
	for i, c := range s.Cards {
		names[i] = c.ItemName()
	}
	return strings.Join(names, ", ")
}

// Merging reports whether the stack holds its lane's merge card, whose
// Open PR button is the primary one.
func (s Stack) Merging() bool {
	return slices.ContainsFunc(s.Cards, func(c Card) bool { return c.Kind == supervisor.AttnMergeReady })
}

// Held is the Needs you group as away mode names it: what waits for you
// to come back.
func (g Group) Held() Group {
	g.Name = "Held for you"
	return g
}

var groupNames = []struct{ id, name, tone, icon string }{
	{GroupBlocking, "Needs you", "red", "alert"},
	{GroupReady, "Ready for you", "green", "pr"},
	{GroupHousekeeping, "Tidy-up", "grey", "inbox"},
}

// servingID is a review, PR review or judge lane's id: its lane's id and a
// suffix.
var servingID = regexp.MustCompile(`^(.+)-[rpj][0-9]+$`)

// laneOf is the lane a card's lane serves, or the lane itself. A lane with
// no view, closed too long ago, goes by its id.
func laneOf(id string, lanes map[string]*supervisor.LaneView) string {
	if v := lanes[id]; v != nil {
		if of := v.ReviewOf + v.JudgeOf + v.PRReviewOf; of != "" {
			return of
		}
		return id
	}
	if m := servingID.FindStringSubmatch(id); m != nil {
		return m[1]
	}
	return id
}

// Groups are the snapshot's cards stacked by lane and placed by group, in
// the page's order. A lane's stack sits in the group of its most urgent
// card. A group with no cards is left out.
func (s *Snapshot) Groups() []Group {
	lanes := map[string]*supervisor.LaneView{}
	for i := range s.Lanes {
		lanes[s.Lanes[i].ID] = &s.Lanes[i]
	}
	events := map[string]*store.Event{}
	for _, it := range s.Items {
		if it.Event != nil {
			events[it.Key] = it.Event
		}
	}
	// Decisions come by group, then longest blocked, so each stack's first
	// card is its most urgent.
	var stacks []*Stack
	byLane := map[string]*Stack{}
	for _, d := range s.Decisions {
		c := Card{Decision: d, L: lanes[d.Lane], Ev: events[d.Key], Workspace: s.workspaceOf(lanes[d.Lane]), now: s.Now}
		if d.Lane == "" {
			stacks = append(stacks, &Stack{Key: d.Key, Cards: []Card{c}})
			continue
		}
		id := laneOf(d.Lane, lanes)
		st := byLane[id]
		if st == nil {
			st = &Stack{Key: "lane:" + id, Lane: Card{Decision: Decision{Lane: id}, L: lanes[id],
				Workspace: s.workspaceOf(lanes[id]), now: s.Now}}
			byLane[id] = st
			stacks = append(stacks, st)
		}
		st.Cards = append(st.Cards, c)
	}
	var out []Group
	n := 0
	for _, g := range groupNames {
		grp := Group{ID: g.id, Name: g.name, Tone: g.tone, Icon: g.icon, Blocking: g.id == GroupBlocking}
		for _, st := range stacks {
			if st.Cards[0].Group != g.id {
				continue
			}
			for i := range st.Cards {
				n++
				st.Cards[i].N = n
				if len(st.Cards) > 1 {
					st.Cards[i].In = st.Lane.Lane
				}
			}
			grp.Stacks = append(grp.Stacks, *st)
		}
		if len(grp.Stacks) == 0 {
			continue
		}
		// The first card holding a lane up starts open, so the page leads
		// with its question. On a lane's stack that opens its most urgent
		// row too.
		if grp.Blocking {
			grp.Stacks[0].Cards[0].StartOpen = true
		}
		out = append(out, grp)
	}
	return out
}

// NotesWaiting is how many workers' notes wait for you on the Memory tab.
func (s *Snapshot) NotesWaiting() int {
	n := 0
	if s.Notes != nil {
		for _, g := range s.Notes.Groups {
			for _, r := range g.Notes {
				if r.New {
					n++
				}
			}
		}
	}
	return n
}

// Counts are the Decisions tab's two counts: cards blocking a lane, and the rest.
type Counts struct{ Blocking, Rest int }

func (s *Snapshot) Counts() Counts {
	var c Counts
	for _, d := range s.Decisions {
		if d.Group == GroupBlocking {
			c.Blocking++
		} else {
			c.Rest++
		}
	}
	return c
}

var kindNames = map[string]string{
	supervisor.AttnBlocked: "Blocked", supervisor.AttnStale: "Stale lane", supervisor.AttnSilent: "Worker gone quiet",
	supervisor.AttnFollow: "Follow round stopped", supervisor.AttnDead: "Dead event",
	supervisor.AttnJudge: "Judge verdict", supervisor.AttnUnread: "Unread message", supervisor.AttnReview: "Ready for review",
	"pr_reminder": "PR reminder", "pr_replies": "PR replies to approve", supervisor.AttnMerged: "PR merged",
	supervisor.AttnPRClosed: "PR closed", supervisor.AttnCleanupRefused: "Cleanup refused",
	supervisor.AttnReport: "Report", supervisor.AttnFailed: "Failed lane", KindDoc: "Decision doc",
	supervisor.AttnReviewDraft: "Draft review",
}

// KindName is what the card's kind line calls it. A merge_ready card reads
// "PR ready to merge" only when it shows the merge recommendation. Otherwise
// it reads "PR green" and the first fact that fails, the PR review first and
// then the PR read, so green CI alone never reads as ready. A review that
// ran on the head and recorded no verdict says so.
func (c Card) KindName() string {
	switch c.Kind {
	case supervisor.AttnMergeReady:
		if c.recommends() {
			return "PR ready to merge"
		}
		switch f, failed := c.failing("PR review"); {
		case failed && f.NoVerdict:
			return supervisor.GreenNoVerdict
		case failed && !f.Missing:
			return supervisor.GreenUnclean
		case failed || len(c.Facts) == 0:
			return supervisor.GreenNoReview
		}
		for _, name := range []string{"forge read", ""} {
			if f, ok := c.failing(name); ok {
				return "PR green, " + f.Short
			}
		}
		return "PR green"
	case supervisor.AttnQuestion:
		if c.Question.Who == ByWorker {
			return "Worker question"
		}
		return "Kernel question"
	}
	if n, ok := kindNames[c.Kind]; ok {
		return n
	}
	return c.Kind
}

// ItemName labels the card as a row in its lane's stack: which PR reply,
// a stuck reply's question, or else its kind.
func (c Card) ItemName() string {
	_, id, _ := strings.Cut(c.Key, ":")
	switch {
	case c.Kind == "pr_replies":
		return "PR reply " + id
	case c.Effect != 0:
		return c.Title()
	}
	return c.KindName()
}

// Folds reports whether the card leads with its kernel line alone and keeps
// the quoted text in What's behind this: a stuck reply, and a draft review.
func (c Card) Folds() bool { return c.Effect != 0 || c.Kind == supervisor.AttnReviewDraft }

// OpenFacts are the merge gates that hold the user's merge.
func (c Card) OpenFacts() []Fact {
	var out []Fact
	for _, f := range c.Facts {
		if !f.Holds && !f.Kernel {
			out = append(out, f)
		}
	}
	return out
}

// FoldedFacts are the rest: the gates that hold, and those only the
// kernel's own merge waits on.
func (c Card) FoldedFacts() []Fact {
	var out []Fact
	for _, f := range c.Facts {
		if f.Holds || f.Kernel {
			out = append(out, f)
		}
	}
	return out
}

// failing is the first fact named name that fails, or the first failing
// fact of any name when name is "". A fact that fails only for the kernel's
// own merge doesn't count: the card is about the user's merge.
func (c Card) failing(name string) (Fact, bool) {
	for _, f := range c.Facts {
		if !f.Holds && !f.Kernel && (name == "" || f.Name == name) {
			return f, true
		}
	}
	return Fact{}, false
}

// recommends reports whether a merge card shows the kernel's merge
// recommendation: the rule recorded one (Rec) and every fact, a PR review
// among them, still holds on this render.
func (c Card) recommends() bool {
	_, failed := c.failing("")
	return c.Rec >= 0 && c.RecBy == RecKernel && !failed &&
		slices.ContainsFunc(c.Facts, func(f Fact) bool { return f.Name == "PR review" })
}

// AgeWord is what the age on the kind line counts: blocked on you, or the
// lane's state.
func (c Card) AgeWord() string {
	switch {
	case c.Doc != nil:
		return "sent" // a doc blocks no lane, so its age counts from when the captain sent it
	case c.Group == GroupBlocking:
		return "blocked"
	case c.L == nil:
		return ""
	}
	return c.AgeWordState()
}

// KeepsWorking is a grey dead event on a lane that doesn't wait on it.
func (c Card) KeepsWorking() bool {
	return c.Kind == supervisor.AttnDead && c.Group != GroupBlocking && c.L != nil && supervisor.StillWorking(c.L.State)
}

// Tone colours the card's icon tile and chip. Red means only that the card
// blocks a lane, and amber a PR read that's stale or failing on a card about
// the PR. Anything else ready for you is green, and the rest of Tidy-up
// grey.
func (c Card) Tone() string {
	switch {
	case c.Group == GroupBlocking:
		return "red"
	case c.staleRead():
		return "amber"
	case c.Group == GroupReady:
		return "green"
	}
	return "grey"
}

// icons are the sprite icon for each kind of card. A kind not here gets
// "alert".
var icons = map[string]string{
	supervisor.AttnQuestion: "help", supervisor.AttnDead: "bolt", supervisor.AttnMergeReady: "merge",
	supervisor.AttnReview: "eye", supervisor.AttnFailed: "x", supervisor.AttnReport: "note", supervisor.AttnJudge: "shield",
	supervisor.AttnUnread: "chat", supervisor.AttnBlocked: "pause", supervisor.AttnStale: "clock",
	supervisor.AttnSilent: "clock", supervisor.AttnFollow: "pr", "pr_reminder": "pr", "pr_replies": "pr",
	supervisor.AttnBaseRed: "pr", supervisor.AttnMerged: "merge", supervisor.AttnPRClosed: "pr",
	supervisor.AttnPRNotFound: "pr", supervisor.AttnRerunNeeded: "pr", supervisor.AttnCleanupRefused: "alert", KindDoc: "note",
	supervisor.AttnReviewDraft: "eye", supervisor.AttnVerdictRejected: "eye",
}

// Icon is the sprite icon on the card's tile, by kind.
func (c Card) Icon() string {
	if i, ok := icons[c.Kind]; ok {
		return i
	}
	return "alert"
}

// staleRead is a stale or failing PR read on a card about the PR, one that
// blocks nothing and isn't about a dead event. Every fact on such a card
// rests on the read, so its tone and chip say so.
func (c Card) staleRead() bool {
	return c.Group != GroupBlocking && c.Kind != supervisor.AttnDead && c.ReadLine().Stale
}

// Chip is the face's status chip: what the card waits on, in a few words.
func (c Card) Chip() string {
	if c.staleRead() {
		if c.Read.Failures > 0 {
			return "PR read failing"
		}
		return "PR read stale"
	}
	switch c.Kind {
	case supervisor.AttnQuestion:
		return "Needs your answer"
	case supervisor.AttnDead:
		switch {
		case c.Effect != 0:
			return "Reply to GitHub"
		case c.Group == GroupBlocking:
			return "Stuck on you"
		case c.KeepsWorking():
			return "Lane keeps working"
		}
		return "Dead event"
	case supervisor.AttnMergeReady:
		if c.recommends() {
			return "Ready to merge"
		}
		return "PR green"
	case supervisor.AttnFailed:
		return "Failed"
	case KindDoc:
		return c.docChip()
	}
	if c.Group == GroupBlocking {
		return "Stuck on you"
	}
	return c.KindName()
}

// docChip is a doc card's chip: how many picks it waits on, or that it's
// answered or only to read.
func (c Card) docChip() string {
	d := c.Doc
	switch n := d.Open(); {
	case n == 1:
		return "1 pick waits"
	case n > 1:
		return fmt.Sprintf("%d picks wait", n)
	case d.AnsweredAt > 0:
		return "Answered"
	case len(d.Decisions()) == 0 && d.Broken == nil:
		return "To read"
	}
	return "Needs your note"
}

// Status is the face's status line before the age: the kind and what the
// age counts.
func (c Card) Status() string {
	if c.Effect != 0 {
		return c.PRName() + " ·"
	}
	if w := c.AgeWord(); w != "" {
		return c.KindName() + " · " + w
	}
	return c.KindName() + " ·"
}

// Words is a bar as a sentence for the open card: "Medium. The answer
// steers the worker's next run." A merge card's neutral risk is its reason
// alone.
func (b Bar) Words() string {
	why := sentence(b.Why)
	if b.Level == Neutral {
		return why
	}
	return sentence(b.Level) + " " + why
}

// sentence capitalises s and ends it with a full stop.
func sentence(s string) string {
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	s = string(unicode.ToUpper(r)) + s[n:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// Title is the card's heading: the lane's title, or what the card is about.
func (c Card) Title() string {
	switch {
	case c.Effect != 0:
		return "A reply to GitHub may not have posted. Did it?"
	case c.Doc != nil:
		return c.Doc.Title()
	case c.L != nil && c.L.Title != "":
		return c.L.Title
	case c.Ev != nil && c.Lane == "":
		return fmt.Sprintf("Event %d", c.Ev.ID)
	}
	return "Lane " + c.Lane
}

// Repo is the lane's repo by its directory name.
func (c Card) Repo() string {
	if c.L == nil || c.L.Repo == "" {
		return ""
	}
	return path.Base(c.L.Repo)
}

// PR is the lane's PR link, only when the kernel stored an https:// URL.
func (c Card) PR() string {
	if c.L == nil || !strings.HasPrefix(c.L.PRURL, "https://") {
		return ""
	}
	return c.L.PRURL
}

// PRName is "PR #12", or "PR" when the URL doesn't end in a number.
func (c Card) PRName() string { return prName(c.PR()) }

// prName is "PR #12" for a PR's https:// URL, or "PR" when it doesn't end
// in a number.
func prName(url string) string {
	n := path.Base(url)
	if !strings.HasPrefix(url, "https://") || n == "" || strings.Trim(n, "0123456789") != "" {
		return "PR"
	}
	return "PR #" + n
}

// RiskName labels the card's risk bar: a PR change's risk, or the riskiest
// option's.
func (c Card) RiskName() string {
	if c.ChangeRisk {
		return "Change risk"
	}
	return "Risk"
}

// SameBars is a worker question's options, whose bars are all the same,
// so the card shows them once and drops its own risk bar.
func (c Card) SameBars() bool {
	if len(c.Options) < 2 || c.Question.Who != ByWorker {
		return false
	}
	for _, o := range c.Options[1:] {
		if o.Risk != c.Options[0].Risk || o.Confidence != c.Options[0].Confidence {
			return false
		}
	}
	return true
}

// WorkerPick is the option a worker recommended, from 1, or 0. It is never
// pre-selected.
func (c Card) WorkerPick() int {
	if c.RecBy == RecWorker && c.Rec >= 0 {
		return c.Rec + 1
	}
	return 0
}

// Recommended reports whether option i is a kernel's or judge's pick.
func (c Card) Recommended(i int) bool {
	return i == c.Rec && (c.RecBy == RecKernel || c.RecBy == RecJudge)
}

// RecSource names who recommended.
func (c Card) RecSource() string {
	if c.RecBy == RecJudge {
		return "judge's draft"
	}
	return "kernel rule"
}

// CI is what the merge rule's facts say of the PR's CI, "" when the card
// has none.
func (c Card) CI() string {
	for _, f := range c.Facts {
		if f.Name == "CI" {
			if f.Holds {
				return f.Value
			}
			return f.Short
		}
	}
	return ""
}

// EventLine says which event went dead and how often it failed.
func (c Card) EventLine() string {
	if c.Ev == nil {
		return ""
	}
	n := "once"
	if c.Ev.Attempts != 1 {
		n = fmt.Sprintf("%d times", c.Ev.Attempts)
	}
	return fmt.Sprintf("event %d, %s, failed %s", c.Ev.ID, c.Ev.Type, n)
}

// ReadLine is the PR read's age in words, and whether it shows amber. A
// read with an age renders Text, the age live from At, then After.
type ReadLine struct {
	Text  string
	At    int64
	After string
	Stale bool
}

func (c Card) ReadLine() ReadLine {
	r := c.Read
	switch {
	case r == nil:
		return ReadLine{}
	case r.Failures > 1:
		return ReadLine{Text: fmt.Sprintf("last %d PR reads failed", r.Failures), Stale: true}
	case r.Failures == 1:
		return ReadLine{Text: "PR read failed", Stale: true}
	case r.At == 0:
		return ReadLine{Text: "PR not read yet"}
	case r.Finished:
		return ReadLine{Text: "PR read ", At: r.At, After: " ago, final"}
	}
	return ReadLine{Text: "PR read ", At: r.At, After: " ago", Stale: r.Stale}
}

// ago is a short age: 9s, 4m, 3h, 2d.
func ago(now, at int64) string {
	s := max(now-at, 0)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm", s/60)
	case s < 48*3600:
		return fmt.Sprintf("%dh", s/3600)
	}
	return fmt.Sprintf("%dd", s/86400)
}

// whoLabel labels a quote by who wrote it.
func whoLabel(who string) string {
	if l, ok := map[string]string{ByWorker: "worker's words", ByReviewer: "reviewer's findings",
		ByJudge: "judge's words", ByForge: "from GitHub", ByCaptain: "your message", ByError: "last error",
		ByUnknown: "may quote a worker, reviewer or check"}[who]; ok {
		return l
	}
	return "quoted"
}

// Ago is how long ago at was, as of the snapshot.
func (c Card) Ago(at int64) string { return ago(c.now, at) }

// StateLine is the lane's state on the card's meta line, with a verifying
// lane's step.
func (c Card) StateLine() string {
	if c.L == nil {
		return ""
	}
	if c.L.State == string(lane.Verifying) {
		switch c.L.VerifyStep {
		case supervisor.StepReview:
			return "verifying · kernel review running"
		case supervisor.StepJudge:
			return "verifying · waiting on the judge"
		case supervisor.StepChecks:
			return "verifying · checks running"
		}
	}
	return c.AgeWordState()
}

// AgeWordState is the lane's state name, "paused" for a lane you paused.
func (c Card) AgeWordState() string {
	if c.L.State == string(lane.Parked) && c.L.ParkedReason == lane.ReasonPaused {
		return "paused"
	}
	return c.L.State
}
