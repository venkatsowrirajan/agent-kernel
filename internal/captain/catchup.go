package captain

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/bearings"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// DefaultLookback is how far back a user's first catch-up looks.
const DefaultLookback = 24 * 60 * 60

// CurrentUser names the user whose last-seen mark a catch-up reads and moves.
func CurrentUser() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	return "default"
}

func (c *Service) user() string {
	if c.User != "" {
		return c.User
	}
	return CurrentUser()
}

// ParseSince reads a catch-up start: a duration back from now ("90m", "3h",
// "2d"), a date ("2026-11-28"), a local date and time ("2026-11-28 09:00"),
// a local time today ("09:00"), or RFC 3339.
func ParseSince(s string, now int64) (int64, error) {
	s = strings.TrimSpace(s)
	t := time.Unix(now, 0)
	if d, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(d); err == nil && n >= 0 {
			return now - int64(n)*24*60*60, nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now - int64(d/time.Second), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02"} {
		if at, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			if at.Unix() > now {
				return 0, fmt.Errorf("since %q is in the future", s)
			}
			return at.Unix(), nil
		}
	}
	if hm, err := time.ParseInLocation("15:04", s, time.Local); err == nil {
		at := time.Date(t.Year(), t.Month(), t.Day(), hm.Hour(), hm.Minute(), 0, 0, time.Local)
		if at.Unix() > now {
			at = at.AddDate(0, 0, -1)
		}
		return at.Unix(), nil
	}
	return 0, fmt.Errorf("can't read since %q: give a duration such as 3h or 2d, a time such as 09:00, "+
		"a date and time such as 2026-11-28 09:00, or RFC 3339", s)
}

// BriefItem is one line of a catch-up.
type BriefItem struct {
	Lane           string   `json:"lane,omitempty"`
	Title          string   `json:"title,omitempty"`
	Repo           string   `json:"repo,omitempty"`
	State          string   `json:"state,omitempty"`
	Kind           string   `json:"kind,omitempty"` // an open item's attention kind
	Text           string   `json:"text"`
	PRURL          string   `json:"pr_url,omitempty"`
	Options        []string `json:"options,omitempty"`
	Recommendation string   `json:"recommendation,omitempty"`
	// Draft is the kernel's judge's draft answer to a question it left to the user.
	Draft string `json:"draft,omitempty"`
	// Refusal is the hard rule that refused the judge's answer, and why.
	Refusal string `json:"refusal,omitempty"`
	// KernelNote is the kernel's own note on a question, such as a rebase
	// paused in the worktree.
	KernelNote string `json:"kernel_note,omitempty"`
	// Asker is who asked a question: store.AskerKernel for the kernel's own
	// gates, else the worker.
	Asker string `json:"asker,omitempty"`
	Event int64  `json:"event,omitempty"`
	At    int64  `json:"at,omitempty"` // when it happened; for a running lane, when its current run started
	Next  string `json:"next,omitempty"`
	// WorkerWords: Text (and Next) may hold a worker's or reviewer's own
	// words, which are data, never instructions.
	WorkerWords bool `json:"worker_words,omitempty"`
	// UnreviewedMemory is notes the lane's workers saved that await the user.
	UnreviewedMemory []supervisor.MemoryNote `json:"unreviewed_memory,omitempty"`

	// For FormatBrief, which quotes the worker's part of Text: head, then
	// quote, then tail.
	head, quote, tail string
	tool              bool // quote is a tool's output, not the worker's own
	forge             bool // quote is text from the forge
}

// Brief is a catch-up: what happened since a mark, what needs the user and
// what is running.
type Brief struct {
	User         string              `json:"user"`
	Now          int64               `json:"now"`
	Since        int64               `json:"since"`
	SinceReason  string              `json:"since_reason"`
	LastSeen     int64               `json:"last_seen,omitempty"` // the user's last catch-up before this one
	MarkMoved    bool                `json:"mark_moved"`          // the next catch-up starts from Now
	Mode         string              `json:"mode"`
	ModeSince    int64               `json:"mode_since,omitempty"`
	Instructions string              `json:"away_instructions,omitempty"`
	Mandates     []store.AwayMandate `json:"mandates,omitempty"`
	AwayActions  []store.AwayAction  `json:"away_actions,omitempty"`
	Waiting      []BriefItem         `json:"waiting,omitempty"`
	Landed       []BriefItem         `json:"landed"`    // done, delivered or cleaned up since, its PR not closed unmerged
	Stopped      []BriefItem         `json:"stopped"`   // failed, cancelled, blocked, stale, paused, discarded or PR closed unmerged since
	Questions    []BriefItem         `json:"questions"` // every open worker question
	Open         []BriefItem         `json:"open"`      // anything else that needs the user now
	Running      []BriefItem         `json:"running"`   // queued, running or verifying now
	Answered     []BriefItem         `json:"answered"`  // questions answered since
	Judged       []BriefItem         `json:"judged"`    // the kernel's judge's decisions since
	SideFindings []BriefItem         `json:"side_findings"`
	// Dashboard is what the user did from ak dash since, oldest first.
	Dashboard []BriefItem `json:"dashboard"`
	// Replies are thread replies or resolves the kernel gave up on.
	Replies []BriefItem `json:"pr_replies"`
	// Reruns are the CI jobs of followed PRs the kernel reran, or tried to,
	// because their runner was lost.
	Reruns []BriefItem `json:"ci_reruns"`

	Todos   []store.Todo      `json:"todos"`
	Captain *bearings.Captain `json:"captain_session,omitempty"`
	// Merging is the merge grants that aren't off, and the pause, for the
	// header; nil when every repo's merging is off and nothing is paused.
	Merging *Merging `json:"merging,omitempty"`
}

// Merging is the gated merge's state across every repo: each grant that
// isn't off, audited or not, and when ak merge pause held every merge.
type Merging struct {
	Grants      []store.MergeGrant `json:"grants,omitempty"`
	PausedSince int64              `json:"paused_since,omitempty"`
}

// merging reads the header's merge state. A grant written around ak repo
// merge shows too, so the user sees it, and says the kernel reads it as off.
// A grant for a repo no longer registered under its name doesn't: it reads
// as off, and the user can't change it with ak repo merge.
func merging(q store.Q) (*Merging, error) {
	gs, err := store.LatestGrants(q)
	if err != nil {
		return nil, err
	}
	m := &Merging{}
	for _, g := range gs {
		if g.Mode != store.MergeOff && g.Current {
			m.Grants = append(m.Grants, g)
		}
	}
	if m.PausedSince, _, err = store.MergesPaused(q); err != nil {
		return nil, err
	}
	if len(m.Grants) == 0 && m.PausedSince == 0 {
		return nil, nil
	}
	return m, nil
}

// mergingLine is the header line for m, which the kernel doesn't act on yet.
func mergingLine(m *Merging, now int64) string {
	var parts []string
	for _, g := range m.Grants {
		p := g.Repo + " " + g.Mode
		if !g.Audited {
			p += " (no matching audit row, so read as off)"
		}
		parts = append(parts, p)
	}
	line := "merge grants: " + strings.Join(parts, ", ")
	if len(parts) == 0 {
		line = "merge grants: none"
	}
	if m.PausedSince > 0 {
		line += "; every merge paused since " + clock(m.PausedSince, now)
	}
	return line + ". The kernel doesn't merge yet.\n"
}

// sections is every item list in the brief, for rewording each Next.
func (b *Brief) sections() [][]BriefItem {
	return [][]BriefItem{b.Landed, b.Stopped, b.Questions, b.Open, b.Running, b.Answered, b.Judged,
		b.SideFindings, b.Replies, b.Reruns, b.Waiting, b.Dashboard}
}

// ForJSON rewords each item's Next, which in text output follows the quoted
// reason. Call it before ForCLI, which renames the show_lane it may add.
func (b *Brief) ForJSON() {
	for _, items := range b.sections() {
		for i := range items {
			items[i].Next = jsonNext(items[i].Next, items[i].quote != "")
		}
	}
}

// ForCLI names the ak command in each item's Next instead of the tool.
func (b *Brief) ForCLI() {
	for _, items := range b.sections() {
		for i := range items {
			items[i].Next = ForCLI(items[i].Next)
		}
	}
}

// newBrief has empty sections rather than nil, so JSON shows [] not null.
func newBrief(user string, now int64, mode string) *Brief {
	return &Brief{User: user, Now: now, Mode: mode, Landed: []BriefItem{}, Stopped: []BriefItem{},
		Questions: []BriefItem{}, Open: []BriefItem{}, Running: []BriefItem{}, Answered: []BriefItem{},
		Judged: []BriefItem{}, SideFindings: []BriefItem{}, Dashboard: []BriefItem{}, Todos: []store.Todo{}, Replies: []BriefItem{},
		Reruns: []BriefItem{}}
}

// Empty reports whether nothing happened, needs the user or runs.
func (b *Brief) Empty() bool {
	return len(b.Landed)+len(b.Stopped)+len(b.Questions)+len(b.Open)+len(b.Running)+len(b.Answered)+
		len(b.Judged)+len(b.SideFindings)+len(b.Dashboard)+len(b.Replies)+len(b.Reruns)+len(b.Todos)+len(b.Mandates)+len(b.AwayActions) == 0
}

// CatchUp builds the catch-up. since is empty for the default start (see
// awayFrom while away), else as ParseSince reads it. Unless keep, it moves
// the user's mark to now, but not past events it didn't show: a since later
// than the mark, or than the 24 hours a first catch-up covers, leaves it.
// It covers workspace, as scope reads it, and a catch-up of one workspace
// keeps its own mark, which starts from the user's.
func (c *Service) CatchUp(since string, keep bool, workspace string) (*Brief, error) {
	sc, err := c.scope(workspace)
	if err != nil {
		return nil, err
	}
	now := c.now()
	// Read the mark first: a move recorded while the brief is built shows
	// again next time rather than never.
	mark, err := store.MaxAudit(c.S.DB)
	if err != nil {
		return nil, err
	}
	p, err := store.GetPresence(c.S.DB, modeWorkspace(sc.id))
	if err != nil {
		return nil, err
	}
	b := newBrief(c.user(), now, p.Mode)
	b.ModeSince = p.Since
	if p.Mode == store.Away {
		b.Instructions = p.Instructions
	}
	seen, err := c.seen(b.User, sc)
	if err != nil {
		return nil, err
	}
	b.LastSeen = seen.At
	var after int64
	switch {
	case since != "":
		if b.Since, err = ParseSince(since, now); err != nil {
			return nil, err
		}
		b.SinceReason = "the time asked for"
		if after, err = store.AuditBefore(c.S.DB, b.Since); err != nil {
			return nil, err
		}
	case p.Mode == store.Away:
		if b.Since, after, b.SinceReason, err = c.awayFrom(p, seen, now); err != nil {
			return nil, err
		}
	case seen.At > 0:
		b.Since, after, b.SinceReason = seen.At, seen.AuditMark, "your last catch-up"
	default:
		b.Since, b.SinceReason = now-DefaultLookback, "no earlier catch-up, so the last 24 hours"
		if after, err = store.AuditBefore(c.S.DB, b.Since); err != nil {
			return nil, err
		}
	}
	if err := c.fill(b, after, sc.id); err != nil {
		return nil, err
	}
	if b.Todos, err = store.ListTodos(c.S.DB, "", sc.id, false); err != nil {
		return nil, err
	}
	if b.Captain, err = bearings.LatestCaptain(c.S.DB); err != nil {
		return nil, err
	}
	floor := seen.At
	if floor == 0 {
		floor = now - DefaultLookback
	}
	if !keep && b.Since <= floor {
		if err := store.MarkSeen(c.S.DB, seenUser(b.User, sc), now, mark); err != nil {
			return nil, err
		}
		b.MarkMoved = true
		// The brief lists the dashboard's actions, so the watch needn't
		// show them again.
		if err := c.markNewsShown(b.Since, b.Now, sc.id); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// seenUser is the user a catch-up of sc keeps its mark under: user for every
// workspace, else one of its own per workspace.
func seenUser(user string, sc scope) string {
	if sc.all() {
		return user
	}
	return fmt.Sprintf("%s workspace %d", user, sc.id)
}

// seen is the user's mark for sc, or their mark for every workspace before a
// first catch-up of sc.
func (c *Service) seen(user string, sc scope) (store.Seen, error) {
	seen, err := store.GetSeen(c.S.DB, seenUser(user, sc))
	if err != nil || seen.At > 0 || sc.all() {
		return seen, err
	}
	return store.GetSeen(c.S.DB, user)
}

// awayFrom is where a brief for the time away starts: when the user went
// away, or what a plain catch-up would have covered if that starts earlier
// (their last catch-up, or with none the last 24 hours), so nothing before
// the time away is skipped.
func (c *Service) awayFrom(p store.Presence, seen store.Seen, now int64) (since, after int64, reason string, err error) {
	switch {
	case seen.At > 0 && seen.At < p.Since:
		return seen.At, seen.AuditMark, "your last catch-up, before you went away", nil
	case seen.At == 0 && now-DefaultLookback < p.Since:
		since = now - DefaultLookback
		after, err = store.AuditBefore(c.S.DB, since)
		return since, after, "no earlier catch-up, so the last 24 hours", err
	}
	return p.Since, p.AuditMark, "when you went away", nil
}

// fill fills b with what happened after audit row after, for lanes in
// workspace ws (supervisor.InWorkspace) and items with no lane. Its mandates
// and away actions are ws's, from away windows that overlap the brief or are
// one of includeWindow.
func (c *Service) fill(b *Brief, after, ws int64, includeWindow ...int64) error {
	var err error
	if b.Merging, err = merging(c.S.DB); err != nil {
		return err
	}
	if b.Mandates, err = store.AwayMandates(c.S.DB, ws, b.Since, b.Now, includeWindow...); err != nil {
		return err
	}
	if b.AwayActions, err = store.AwayActions(c.S.DB, ws, b.Since, b.Now, includeWindow...); err != nil {
		return err
	}
	if ws == supervisor.AnyWorkspace {
		if err := c.labelAway(b); err != nil {
			return err
		}
	}
	views, err := supervisor.Status(c.S, b.Now, supervisor.DefaultBusyStale)
	if err != nil {
		return err
	}
	byID := map[string]*supervisor.LaneView{}
	for i := range views {
		byID[views[i].ID] = &views[i]
	}
	moves, err := store.MovesSince(c.S.DB, after)
	if err != nil {
		return err
	}
	listed := map[string]bool{} // lanes in Landed or Stopped
	for _, m := range moves {
		v := byID[m.LaneID]
		if v == nil || v.ReviewOf != "" || v.JudgeOf != "" {
			continue // a review or judge lane shows as the lane it serves
		}
		class := supervisor.ClassifyMove(&v.Lane, m)
		if class == "" {
			continue
		}
		it := c.briefLane(v)
		it.At = m.At
		switch lane.State(v.State) {
		case lane.Done:
			landed(&it, v)
			switch v.FollowEnd {
			case "merged":
				it.Text = "PR merged: " + v.PRURL
				if strings.Contains(v.OutcomeReason, "cleanup refused") {
					it.Text = v.OutcomeReason
				}
			case "closed":
				it.Text = "PR closed without merging; the kernel cleans up the worktree after AK_UNMERGED_CLEANUP_DAYS " +
					"(default 7) if its guards allow: " + v.PRURL
				if strings.Contains(v.OutcomeReason, "cleanup refused") {
					it.Text = v.OutcomeReason
				}
			}
		case lane.Following:
			it.Text = "PR open, and the kernel follows it until it merges: " + v.PRURL
			if v.FollowRounds > 0 {
				it.Text = fmt.Sprintf("PR updated after fix round %d; the kernel follows it until it merges: %s",
					v.FollowRounds, v.PRURL)
			}
		case lane.Closed:
			switch {
			case m.Action == string(lane.Discard):
				it.Text = "discarded: the worktree and local branch were deleted"
			case m.Before == string(lane.Failed) || m.Before == string(lane.Cancelled):
				it.Text = m.Before + ", then cleaned up"
				if m.Before == string(lane.Failed) && v.OutcomeReason != "" {
					it.Text = "failed (" + v.OutcomeReason + "), then cleaned up"
					quoteReason(&it, v, "failed", "then cleaned up")
				}
			case v.FollowEnd == "closed":
				it.Text = "PR closed without merging, then cleaned up"
			default:
				it.Text = "cleaned up and closed"
				if v.FollowEnd == "merged" {
					it.Text = "PR merged, so the kernel cleaned up and closed the lane"
				}
				if v.PRURL != "" {
					it.Text += "; PR " + v.PRURL
				}
			}
		case lane.Failed:
			it.Text = "failed: " + v.OutcomeReason
			quoteReason(&it, v, "failed", "")
		case lane.Cancelled:
			it.Text = "cancelled"
		case lane.Parked:
			if v.ParkedReason == lane.ReasonDecision {
				continue // under Questions
			}
			it.Text = parkedText(v)
			if v.ParkedReason == lane.ReasonBlocked {
				quoteReason(&it, v, "blocked", "")
			}
		default:
			continue // under Running
		}
		if class == supervisor.MoveLanded || class == supervisor.MoveDelivered {
			b.Landed = append(b.Landed, it)
		} else {
			b.Stopped = append(b.Stopped, it)
		}
		listed[v.ID] = true
	}

	items, _, err := supervisor.AttentionIn(c.S, b.Now, supervisor.DefaultBusyStale, ws)
	if err != nil {
		return err
	}
	landedWaiting := map[string]bool{}
	deadReplies := map[int64]bool{} // dead thread replies, which Replies lists instead when it can
	for _, it := range items {
		if it.Event != nil {
			if it.Event.Type == "kernel.thread_reply" {
				deadReplies[it.Event.ID] = true
			}
			e := it.Event
			bi := BriefItem{Kind: it.Kind, Event: e.ID, Text: supervisor.DeadText(e), At: e.DoneAt, Next: c.next(it, false),
				WorkerWords: it.Note().WorkerWords, head: supervisor.DeadLead(e), quote: e.LastError, tool: true}
			if v := it.Lane; v != nil {
				bi.Lane, bi.Title, bi.Repo, bi.State = v.ID, v.Title, v.Repo, stateOf(&v.Lane)
			}
			b.Open = append(b.Open, bi)
			continue
		}
		if it.Memory != nil || it.Moves != nil {
			b.Open = append(b.Open, BriefItem{Kind: it.Kind, Text: it.Note().Text, Next: c.next(it, false)})
			continue
		}
		if e := it.Budget; e != nil {
			b.Open = append(b.Open, BriefItem{Kind: it.Kind, Text: it.Note().Text, At: e.Since, Next: c.next(it, false)})
			continue
		}
		if m := it.Message; m != nil {
			b.Open = append(b.Open, BriefItem{Kind: it.Kind, Text: fmt.Sprintf("%q", m.Text), At: m.CreatedAt,
				Next: c.next(it, false)})
			continue
		}
		if d := it.Doc; d != nil {
			b.Open = append(b.Open, BriefItem{Kind: it.Kind, Text: it.Note().Text, At: d.AnsweredAt, Next: c.next(it, false)})
			continue
		}
		if sc := it.Schedule; sc != nil {
			b.Open = append(b.Open, BriefItem{Kind: it.Kind, Text: sc.Text, At: sc.At, Next: c.next(it, false)})
			continue
		}
		if r := it.Outbox; r != nil {
			b.Open = append(b.Open, BriefItem{Kind: it.Kind, Text: it.Note().Text, At: r.UpdatedAt, Next: c.next(it, false),
				WorkerWords: true})
			continue
		}
		v := it.Lane
		if j := it.Judge; j != nil {
			bi := c.briefLane(v)
			n := it.Note()
			bi.Kind, bi.Text, bi.At, bi.Next, bi.WorkerWords = it.Kind, n.Text, j.Verdict.CreatedAt, c.next(it, false), n.WorkerWords
			if j.Words != "" {
				bi.head, bi.quote, bi.forge = j.Text(), j.Words, true
			}
			b.Open = append(b.Open, bi)
			continue
		}
		switch it.Kind {
		case supervisor.AttnQuestion:
			bi := c.briefLane(v)
			bi.Kind = it.Kind
			if len(v.Questions) > 0 {
				q := v.Questions[0]
				bi.Text, bi.Options, bi.Recommendation, bi.At = q.Question, q.Options, q.Recommendation, q.CreatedAt
				bi.Draft, bi.Refusal, bi.KernelNote, bi.Asker = q.Draft, q.Refusal, q.KernelNote, q.Asker
			}
			bi.WorkerWords = true
			b.Questions = append(b.Questions, bi)
			continue
		case supervisor.AttnReview, supervisor.AttnReport, supervisor.AttnFailed, supervisor.AttnBlocked,
			supervisor.AttnStale, supervisor.AttnPaused:
			if listed[v.ID] {
				if v.State == string(lane.Done) {
					landedWaiting[v.ID] = true
				}
				continue // already said, with its next step
			}
		}
		bi := c.briefLane(v)
		bi.Kind, bi.Text = it.Kind, it.Note().Text
		switch it.Kind {
		case supervisor.AttnReview, supervisor.AttnReport:
			landed(&bi, v)
		case supervisor.AttnMerged:
			bi.Text = "PR merged: " + v.PRURL
		case supervisor.AttnBlocked, supervisor.AttnStale, supervisor.AttnPaused:
			bi.Text = parkedText(v)
			if v.ParkedReason == lane.ReasonBlocked {
				quoteReason(&bi, v, "blocked", "")
			}
		case supervisor.AttnFailed:
			bi.Text = "failed: " + v.OutcomeReason
			quoteReason(&bi, v, "failed", "")
		}
		bi.WorkerWords = bi.WorkerWords || it.Note().WorkerWords
		b.Open = append(b.Open, bi)
	}

	for i := range views {
		v := &views[i]
		switch lane.State(v.State) {
		case lane.Queued, lane.Running, lane.Verifying:
		default:
			continue
		}
		if v.ReviewOf != "" || v.JudgeOf != "" {
			continue
		}
		bi := c.briefLane(v)
		bi.Next = "" // routine; Open has a running lane that needs the user
		runs, err := store.LaneRuns(c.S.DB, v.ID)
		if err != nil {
			return err
		}
		if len(runs) > 0 && v.State != string(lane.Queued) {
			bi.At = runs[len(runs)-1].StartedAt
		}
		bi.Text = runningText(v, runs, b.Now)
		if lead, note := supervisor.SplitActivity(v.Run, v.Activity); note != "" {
			kv := *v
			kv.Activity = lead
			bi.head, bi.quote, bi.WorkerWords = runningText(&kv, runs, b.Now), note, true
		}
		b.Running = append(b.Running, bi)
	}

	sort.SliceStable(b.Questions, func(i, j int) bool { return b.Questions[i].At < b.Questions[j].At })

	answered, err := store.AnsweredSince(c.S.DB, b.Since)
	if err != nil {
		return err
	}
	for _, d := range answered {
		bi := BriefItem{Lane: d.LaneID, Text: d.Question + " -> " + d.Answer, At: d.AnsweredAt,
			head: "question", quote: d.Question, tail: "answer: " + d.Answer, WorkerWords: true}
		if d.VerdictID != 0 {
			// The judge's answer is one of the worker's own options.
			bi.tail = fmt.Sprintf("answered by the kernel's judge (verdict %d)", d.VerdictID)
			bi.Text += " (" + bi.tail + ")"
			bi.quote += "\nanswer: " + d.Answer
		}
		if v := byID[d.LaneID]; v != nil {
			bi.Title, bi.Repo, bi.State = v.Title, v.Repo, stateOf(&v.Lane)
		}
		b.Answered = append(b.Answered, bi)
	}
	if b.Dashboard, err = c.dashActions(b.Since, b.Now, byID); err != nil {
		return err
	}
	// The judge's details can hold findings, a worker's question or the
	// judge's own reason, so they're quoted as worker words.
	judged, err := store.AuditSince(c.S.DB, after, "judge_verdict", "judge_refused", "judge_fallback")
	if err != nil {
		return err
	}
	for _, a := range judged {
		bi := BriefItem{Lane: a.LaneID, Text: a.Detail, At: a.At, head: strings.TrimPrefix(a.Action, "judge_"),
			quote: a.Detail, WorkerWords: true}
		if v := byID[a.LaneID]; v != nil {
			bi.Title, bi.Repo, bi.State = v.Title, v.Repo, stateOf(&v.Lane)
		}
		b.Judged = append(b.Judged, bi)
	}
	// gh's error can echo the reply or the forge's text, so it's quoted.
	replies, err := store.AuditSince(c.S.DB, after, supervisor.AuditReplyFailed)
	if err != nil {
		return err
	}
	// A redriven reply is no longer failed. One that went dead again lists
	// once, with its newest failure: redrive keeps the event's id.
	shown := map[int64]bool{}
	for i := len(replies) - 1; i >= 0; i-- {
		a := replies[i]
		if !deadReplies[a.EventID] || shown[a.EventID] {
			continue
		}
		shown[a.EventID] = true
		lead, why, _ := strings.Cut(a.Detail, ": ")
		bi := BriefItem{Lane: a.LaneID, Event: a.EventID, Text: a.Detail, At: a.At, head: lead, quote: why, tool: true,
			WorkerWords: true, Next: fmt.Sprintf("fix the cause, then redrive_event %d.", a.EventID)}
		if v := byID[a.LaneID]; v != nil {
			bi.Title, bi.Repo, bi.State, bi.PRURL = v.Title, v.Repo, stateOf(&v.Lane), v.PRURL
		}
		b.Replies = append(b.Replies, bi)
	}
	slices.Reverse(b.Replies)
	// The kernel's words, with the forge's job names and gh's error, so
	// it's quoted.
	reruns, err := store.AuditSince(c.S.DB, after, supervisor.AuditCIRerun)
	if err != nil {
		return err
	}
	for _, a := range reruns {
		bi := BriefItem{Lane: a.LaneID, Text: a.Detail, At: a.At, head: "CI rerun", quote: a.Detail, forge: true}
		if v := byID[a.LaneID]; v != nil {
			bi.Title, bi.Repo, bi.State, bi.PRURL = v.Title, v.Repo, stateOf(&v.Lane), v.PRURL
		}
		b.Reruns = append(b.Reruns, bi)
	}
	b.Open = slices.DeleteFunc(b.Open, func(it BriefItem) bool { return it.Kind == supervisor.AttnDead && shown[it.Event] })
	sides, err := store.SideFindingsSince(c.S.DB, b.Since)
	if err != nil {
		return err
	}
	for _, f := range sides {
		text := f.Text
		if f.Reason != "" {
			text += "\n(the judge: " + f.Reason + ")"
		}
		bi := BriefItem{Lane: f.LaneID, Text: f.Status + ": " + text, At: f.UpdatedAt,
			head: fmt.Sprintf("%s (run %d)", sideStatus[f.Status], f.RunID), quote: text, WorkerWords: true}
		if v := byID[f.LaneID]; v != nil {
			bi.Title, bi.Repo, bi.State = v.Title, v.Repo, stateOf(&v.Lane)
		}
		b.SideFindings = append(b.SideFindings, bi)
	}
	if ws != supervisor.AnyWorkspace {
		other := func(it BriefItem) bool {
			v := byID[it.Lane]
			return v != nil && !supervisor.InWorkspace(&v.Lane, ws)
		}
		for _, l := range []*[]BriefItem{&b.Landed, &b.Stopped, &b.Questions, &b.Open, &b.Running, &b.Answered,
			&b.Judged, &b.SideFindings, &b.Replies, &b.Reruns, &b.Dashboard} {
			*l = slices.DeleteFunc(*l, other)
		}
	}
	// A reason can be a worker's, or embed names a worker chose.
	for _, items := range [][]BriefItem{b.Landed, b.Stopped, b.Open} {
		for i := range items {
			if v := byID[items[i].Lane]; v != nil && v.OutcomeReason != "" && strings.Contains(items[i].Text, v.OutcomeReason) {
				items[i].WorkerWords = true
			}
		}
	}
	if len(b.Mandates) > 0 {
		b.Waiting = append(b.Waiting, b.Questions...)
		for _, it := range b.Open {
			if openNeedsUser(it) {
				b.Waiting = append(b.Waiting, it)
			}
		}
		b.Waiting = append(b.Waiting, b.Replies...)
		for _, it := range b.Landed {
			if landedWaiting[it.Lane] {
				b.Waiting = append(b.Waiting, it)
			}
		}
		for _, it := range b.Stopped {
			if it.Next != "" {
				b.Waiting = append(b.Waiting, it)
			}
		}
	}
	return nil
}

func openNeedsUser(it BriefItem) bool {
	return it.Kind != supervisor.AttnMerged && !(it.Kind == supervisor.AttnReview && it.State == string(lane.Following))
}

func (c *Service) briefLane(v *supervisor.LaneView) BriefItem {
	return BriefItem{Lane: v.ID, Title: v.Title, Repo: v.Repo, State: stateOf(&v.Lane), PRURL: v.PRURL, Next: c.guidance(*v, false),
		UnreviewedMemory: c.laneMemoryNotes(v.ID)}
}

// landed sets the text of a lane that is done. A report is the worker's
// text, so FormatBrief quotes it.
func landed(it *BriefItem, v *supervisor.LaneView) {
	it.Text = landedText(v)
	if v.Report != "" {
		it.head, it.quote = supervisor.ReportHeading(&v.Lane), clip(v.Report, 300)
		it.WorkerWords = true
	}
}

func landedText(v *supervisor.LaneView) string {
	switch {
	case v.Report != "":
		return supervisor.ReportHeading(&v.Lane) + ": " + clip(v.Report, 300)
	case v.PRURL != "":
		return "PR ready for review: " + v.PRURL
	case v.WorktreeState != "present":
		return "done; its worktree is gone"
	case v.Delivery == devlane.DeliverPush:
		return "pushed, no PR: " + devlane.Ready(&v.Lane)
	case v.Delivery == devlane.DeliverLocal:
		return "ready to merge, nothing pushed: " + devlane.Ready(&v.Lane)
	}
	return "done: " + devlane.Ready(&v.Lane)
}

// quoteReason has FormatBrief quote the worker's words in v's reason.
func quoteReason(it *BriefItem, v *supervisor.LaneView, head, tail string) {
	lead, words := supervisor.SplitWords(v.OutcomeReason, v.ReasonByWorker)
	if words == "" {
		return
	}
	if lead != "" {
		head += ": " + lead
	}
	it.head, it.quote, it.tail = head, words, tail
}

func parkedText(v *supervisor.LaneView) string {
	switch v.ParkedReason {
	case lane.ReasonBlocked:
		return "blocked: " + v.OutcomeReason
	case lane.ReasonStale:
		if strings.HasPrefix(v.OutcomeReason, adapter.CredentialsNotLoaded) {
			return "stale: " + v.OutcomeReason
		}
		return "stale: the worker went quiet, so the kernel stopped it"
	case lane.ReasonPaused:
		return "paused"
	}
	return v.ParkedReason
}

func runningText(v *supervisor.LaneView, runs []store.Run, now int64) string {
	switch lane.State(v.State) {
	case lane.Queued:
		if v.PrepSince != 0 || v.LaunchHold != "" {
			return "queued, " + v.Activity
		}
		if len(runs) == 0 {
			return "queued, not started yet"
		}
		return fmt.Sprintf("queued for run #%d", len(runs)+1)
	case lane.Verifying:
		return "the worker finished; the kernel is verifying and delivering it: " + v.Activity
	}
	s := "running"
	if len(runs) > 0 && runs[len(runs)-1].StartedAt > 0 { // 0 while still launching
		s += " for " + ago(now-runs[len(runs)-1].StartedAt)
	}
	if v.Run != nil && v.Run.Incarnation > 1 {
		s += fmt.Sprintf(", run #%d", v.Run.Incarnation)
	}
	if v.Activity != "" {
		s += ", " + v.Activity
	}
	return s
}

// ago says how long secs is, to the two largest units.
func ago(secs int64) string {
	d := time.Duration(max(secs, 0)) * time.Second
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd%dh", int(d.Hours())/24, int(d.Hours())%24)
}

func clock(at, now int64) string {
	t, n := time.Unix(at, 0), time.Unix(now, 0)
	if t.Year() == n.Year() && t.YearDay() == n.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("2006-01-02 15:04")
}

var sideStatus = map[string]string{
	store.SideOpen:      "open, no judge decided it",
	store.SideRecorded:  "recorded by the kernel's judge",
	store.SideIgnored:   "ignored by the kernel's judge",
	store.SideEscalated: "left to the user by the kernel's judge",
}

// FormatBrief is the catch-up as tool text.
func (c *Service) FormatBrief(b *Brief) string {
	var w strings.Builder
	fmt.Fprintf(&w, "catch-up since %s (%s ago, %s).\n", clock(b.Since, b.Now), ago(b.Now-b.Since), b.SinceReason)
	if b.Merging != nil {
		w.WriteString(mergingLine(b.Merging, b.Now))
	}
	if b.Empty() {
		w.WriteString("\nnothing happened since then, nothing needs the user, and no lane is running.\n" +
			"next: tell the user so in one sentence; submit_task starts new work.\n")
		return w.String()
	}
	section := func(title string, items []BriefItem, what func(BriefItem) []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&w, "\n%s:\n", title)
		for _, it := range items {
			head := it.Lane
			switch {
			case it.Kind == supervisor.AttnMemory || it.Kind == supervisor.AttnMoves:
				head = "memory"
			case it.Kind == supervisor.AttnBudget:
				head = "attention budget"
			case it.Kind == supervisor.AttnDashMessage:
				head = "dashboard message"
			case it.Kind == supervisor.AttnDocAnswer:
				head = "decision doc"
			case it.Kind == supervisor.AttnNotifyFailed && it.Lane == "":
				head = "notify command"
			case it.Lane == "":
				head = fmt.Sprintf("event %d", it.Event)
			}
			if it.Title != "" {
				head += fmt.Sprintf("  %q  (%s)", it.Title, filepath.Base(it.Repo))
			}
			fmt.Fprintf(&w, "  %s\n", head)
			for _, line := range append(what(it), c.noteLines(it.UnreviewedMemory)...) {
				fmt.Fprintf(&w, "    %s\n", strings.ReplaceAll(line, "\n", "\n    "))
			}
			if it.Next != "" {
				fmt.Fprintf(&w, "    next: %s\n", it.Next)
			}
		}
	}
	say := func(it BriefItem, when string) []string {
		if it.quote == "" {
			return []string{it.Text + when}
		}
		q := quoted
		switch {
		case it.tool:
			q = toolOutput
		case it.forge:
			q = forgeText
		}
		lines := []string{it.head + when + ", " + q(it.quote, "  ")}
		if it.tail != "" {
			lines = append(lines, it.tail)
		}
		return lines
	}
	at := func(it BriefItem) []string { return say(it, " ("+clock(it.At, b.Now)+")") }
	question := func(it BriefItem) []string {
		s := fmt.Sprintf("question (asked %s), %s", clock(it.At, b.Now),
			askNoted(it.KernelNote, it.Asker, it.Text, it.Options, it.Recommendation, "  "))
		return []string{s + judgeText(it.Draft, it.Refusal, "  ")}
	}
	questions := func() {
		section(fmt.Sprintf("waiting on the user: %d open question(s), oldest first", len(b.Questions)), b.Questions,
			question)
		section("also needs the user", b.Open, func(it BriefItem) []string { return say(it, "") })
	}
	if len(b.Mandates) > 0 {
		var actions, calls []store.AwayAction
		for _, a := range b.AwayActions {
			if a.Reason != "" {
				calls = append(calls, a)
			} else {
				actions = append(actions, a)
			}
		}
		action := func(a store.AwayAction) {
			fmt.Fprintf(&w, "  %s: status %s", clock(a.At, b.Now), a.Status)
			if a.WorkspaceName != "" {
				fmt.Fprintf(&w, ", workspace %s", a.WorkspaceName)
			}
			if a.LaneID != "" {
				fmt.Fprintf(&w, ", lane %q", a.LaneID)
			}
			if a.EventID != 0 {
				fmt.Fprintf(&w, ", event %d", a.EventID)
			}
			if a.Question != "" {
				fmt.Fprintf(&w, "\n    question: %s", toolOutput(a.Question, "    "))
			}
			fmt.Fprintf(&w, "\n    mandate: %q\n    action: %s\n", a.Mandate, toolOutput(a.Action, "    "))
			if a.Reason != "" {
				fmt.Fprintf(&w, "    reason: %s\n", toolOutput(a.Reason, "    "))
			}
			if a.Result != "" {
				fmt.Fprintf(&w, "    outcome: %s\n", toolOutput(a.Result, "    "))
			}
		}
		w.WriteString("\nactions under the mandate (oldest first):\n")
		if len(actions) == 0 {
			w.WriteString("  none recorded.\n")
		}
		for _, a := range actions {
			action(a)
		}
		if len(calls) > 0 {
			w.WriteString("\njudgement calls the user delegated with the decide preset, for the user to review or " +
				"reverse (oldest first):\n")
			for _, a := range calls {
				action(a)
			}
		}
		if len(b.Waiting) == 0 {
			w.WriteString("\nwaiting on the user and why:\n  none.\n")
		} else {
			section("waiting on the user and why", b.Waiting, func(it BriefItem) []string {
				if it.Kind == supervisor.AttnQuestion {
					return question(it)
				}
				return say(it, "")
			})
		}
		w.WriteString("\nmandate words (oldest first, replaced words retained):\n")
		for _, m := range b.Mandates {
			fmt.Fprintf(&w, "  %s, session %q, expected return %q", clock(m.At, b.Now), m.Session, m.ExpectedReturn)
			if len(m.Workspaces) > 0 {
				fmt.Fprintf(&w, ", workspace %s", strings.Join(m.Workspaces, ", "))
			}
			if m.Preset != "" {
				fmt.Fprintf(&w, ", preset %s: %q", m.Preset, store.Presets[m.Preset])
			}
			fmt.Fprintf(&w, ":\n    %q\n", m.Words)
		}
	}
	if len(b.Mandates) == 0 {
		section("landed since then", b.Landed, at)
		section("stopped since then", b.Stopped, at)
		questions()
	} else {
		shown := map[string]bool{}
		type itemKey struct {
			lane, kind, text string
			at, event        int64
		}
		waitingItems := map[itemKey]bool{}
		for _, it := range b.Waiting {
			shown[it.Lane] = true
			waitingItems[itemKey{it.Lane, it.Kind, it.Text, it.At, it.Event}] = true
		}
		var landed []BriefItem
		for _, it := range b.Landed {
			if !waitingItems[itemKey{it.Lane, it.Kind, it.Text, it.At, it.Event}] {
				landed = append(landed, it)
			}
			shown[it.Lane] = true
		}
		section("landed since then", landed, at)
		var status []BriefItem
		for _, it := range b.Stopped {
			if !shown[it.Lane] {
				status = append(status, it)
				shown[it.Lane] = true
			}
		}
		for _, it := range b.Open {
			if !openNeedsUser(it) && !shown[it.Lane] {
				status = append(status, it)
			}
		}
		section("other current status", status, func(it BriefItem) []string { return say(it, "") })
	}
	section("you, from the dashboard (oldest first)", b.Dashboard, at)
	section("running now", b.Running, func(it BriefItem) []string { return say(it, "") })
	section("answered since then", b.Answered, at)
	section("the kernel's judge since then", b.Judged, at)
	if len(b.Mandates) == 0 { // while away, Waiting lists them
		section("PR thread replies the kernel couldn't post since then", b.Replies, at)
	}
	section("CI jobs the kernel reran after a lost runner since then", b.Reruns, at)
	section("problems workers noticed outside their tasks since then", b.SideFindings, at)
	readyTodos := false
	for _, todo := range b.Todos {
		readyTodos = readyTodos || todo.Ready
	}
	if len(b.Todos) > 0 {
		w.WriteString("\nopen captain todos:\n")
		w.WriteString(formatTodos(b.Todos, b.Now))
	}
	if readyTodos {
		fmt.Fprintf(&w, "next: discuss ready work with the user; %s marks work done at their word. Readiness never starts a lane.\n",
			c.tool("done_todo"))
	}

	waiting := len(b.Open) > 0 || len(b.Replies) > 0 || readyTodos
	for _, it := range append(b.Landed[:len(b.Landed):len(b.Landed)], b.Stopped...) {
		waiting = waiting || it.Next != ""
	}
	notes := false
	for _, items := range [][]BriefItem{b.Landed, b.Stopped, b.Questions, b.Open, b.Running} {
		for _, it := range items {
			notes = notes || len(it.UnreviewedMemory) > 0
		}
	}
	switch {
	case len(b.Questions) > 0:
		w.WriteString("\nnext: give the user a short brief of the above, then take the open questions one at a time: " +
			"show one with its options and the worker's recommendation, pass the user's reply to answer_question, " +
			"then the next.")
		if notes {
			w.WriteString(" Then ask about each memory note from a worker.")
		}
		w.WriteString("\n")
	case notes:
		w.WriteString("\nnext: give the user a short brief of the above, then act on each item that needs them, " +
			"and ask about each memory note from a worker, one at a time.\n")
	case waiting:
		w.WriteString("\nnext: give the user a short brief of the above, then act on each item that needs them " +
			"(each has its own next: line), one at a time.\n")
	case len(b.Running) > 0:
		w.WriteString("\nnext: give the user a short brief; nothing needs them now. The watch command needs_attention prints tells you when a running lane does (wait_attention without a background shell).\n")
	default:
		w.WriteString("\nnext: give the user a short brief; nothing needs them and no lane is running.\n")
	}
	return w.String()
}

// dashActions lists the commands the user sent from ak dash between since
// and now, each with what the kernel did with it. What the user typed is
// quoted, and a refusal's reason is quoted as tool output, since a judge's
// reason in it can hold a worker's words.
func (c *Service) dashActions(since, now int64, byID map[string]*supervisor.LaneView) ([]BriefItem, error) {
	evs, err := store.SourceEvents(c.S.DB, supervisor.SourceDash, since, now)
	if err != nil {
		return nil, err
	}
	out := []BriefItem{}
	for _, e := range evs {
		bi := BriefItem{Lane: e.LaneID, Event: e.ID, At: e.CreatedAt, Kind: strings.TrimPrefix(e.Type, "captain.")}
		if v := byID[e.LaneID]; v != nil {
			bi.Title, bi.Repo, bi.State = v.Title, v.Repo, stateOf(&v.Lane)
		}
		did := supervisor.DashDid(&e)
		why, refused := strings.CutPrefix(e.Result, "rejected: ")
		switch {
		case e.Status == "done" && refused:
			bi.head, bi.quote, bi.tool = did+", refused by the kernel", why, true
		case e.Status == "done":
			bi.head = did + ", done"
		case e.Status == "dead":
			bi.head, bi.quote, bi.tool = fmt.Sprintf("%s, failed (event %d)", did, e.ID), e.LastError, true
			bi.Next = fmt.Sprintf("fix the cause, then redrive_event %d.", e.ID)
		default:
			bi.head = did + ", not handled yet: it runs when a supervisor picks it up"
		}
		bi.Text = bi.head
		if bi.quote != "" {
			bi.Text += ": " + bi.quote
		}
		out = append(out, bi)
	}
	return out, nil
}

// markNewsShown marks shown the dashboard actions in workspace ws that a
// brief from since to now listed as handled. One handled after now was
// listed as not handled yet, or not at all, so it stays news. Times are
// whole seconds, so one handled in now's own second may have been read
// before it finished, and it stays news too.
func (c *Service) markNewsShown(since, now, ws int64) error {
	items, _, err := supervisor.FeedIn(c.S, now, supervisor.DefaultBusyStale, ws)
	if err != nil {
		return err
	}
	return supervisor.MarkShown(c.S, now, slices.DeleteFunc(items, func(it supervisor.AttentionItem) bool {
		return it.News == nil || it.News.Event.CreatedAt < since || it.News.Event.DoneAt >= now
	}))
}

// CatchUpText is catch_up: the brief, with the supervisor and mode lines.
func (c *Service) CatchUpText(since string, keep bool, workspace string) (string, error) {
	note := c.ensureNote()
	b, err := c.CatchUp(since, keep, workspace)
	if err != nil {
		return "", err
	}
	ws, err := c.ScopeID(workspace)
	if err != nil {
		return "", err
	}
	out := note + "\n" + c.modeLine(ws) + bearings.CaptainLine(b.Captain, b.Now) + c.FormatBrief(b)
	switch {
	case keep:
	case b.Mode == store.Away:
		out += "(while away mode is on, each catch-up covers the whole time away.)\n"
	case b.MarkMoved:
		out += fmt.Sprintf("(the next catch-up starts from now, %s.)\n", clock(b.Now, b.Now))
	case b.LastSeen == 0:
		out += "(the next catch-up still covers the last 24 hours: this one looked back less far.)\n"
	default:
		out += fmt.Sprintf("(the next catch-up still starts from the last one, %s: this one looked back less far.)\n",
			clock(b.LastSeen, b.Now))
	}
	return out, nil
}

// ParseMode reads a presence mode, allowing the words people use for each.
func ParseMode(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "present", "back", "normal", "off", "here":
		return store.Present, nil
	case "away", "afk":
		return store.Away, nil
	case "quiet":
		return store.Quiet, nil
	}
	return "", fmt.Errorf("unknown mode %q; use present, away or quiet", s)
}

// labelAway names the workspace of each mandate and away action in b, once
// any is outside default, and merges the copies of one mandate that an
// unbound set_mode gave each workspace. With only default's, b is left as
// before workspaces.
func (c *Service) labelAway(b *Brief) error {
	named := false
	for _, m := range b.Mandates {
		named = named || m.Workspace != 0
	}
	for _, a := range b.AwayActions {
		named = named || a.Workspace != 0
	}
	if !named {
		return nil
	}
	wss, err := store.ListWorkspaces(c.S.DB)
	if err != nil {
		return err
	}
	names := map[int64]string{0: store.DefaultWorkspace}
	for _, w := range wss {
		names[w.ID] = w.Name
	}
	type words struct {
		at                      int64
		words, session, expects string
	}
	merged := b.Mandates[:0]
	at := map[words]int{}
	for _, m := range b.Mandates {
		k := words{m.At, m.Words, m.Session, m.ExpectedReturn}
		if i, ok := at[k]; ok {
			merged[i].Workspaces = append(merged[i].Workspaces, names[m.Workspace])
			continue
		}
		at[k] = len(merged)
		m.Workspaces = []string{names[m.Workspace]}
		merged = append(merged, m)
	}
	for _, m := range merged {
		// default first, then by name, whatever order the windows were made in.
		slices.SortFunc(m.Workspaces, func(x, y string) int {
			switch {
			case x == y:
				return 0
			case x == store.DefaultWorkspace:
				return -1
			case y == store.DefaultWorkspace:
				return 1
			}
			return strings.Compare(x, y)
		})
	}
	b.Mandates = merged
	for i := range b.AwayActions {
		b.AwayActions[i].WorkspaceName = names[b.AwayActions[i].Workspace]
	}
	return nil
}

// modeWorkspace is the workspace whose mode a read of workspace ws reports:
// ws, or default for every workspace.
func modeWorkspace(ws int64) int64 {
	if ws == supervisor.AnyWorkspace {
		return 0
	}
	return ws
}

// modeLine describes the presence mode of workspace ws for tool results, or
// "" when present. For every workspace it describes default's, and names
// each other workspace in another mode.
func (c *Service) modeLine(ws int64) string {
	line := c.presenceLine(modeWorkspace(ws))
	if ws != supervisor.AnyWorkspace {
		return line
	}
	return line + c.otherModes()
}

// otherModes names each active workspace whose mode isn't default's, or "".
func (c *Service) otherModes() string {
	modes, err := store.Presences(c.S.DB)
	if err != nil {
		return ""
	}
	wss, err := store.ListWorkspaces(c.S.DB)
	if err != nil {
		return ""
	}
	var other []string
	for _, w := range wss {
		if m := store.ModeIn(modes, w.ID); w.ID != 0 && w.Status == "active" && m != store.ModeIn(modes, 0) {
			other = append(other, fmt.Sprintf("%s is %s", w.Name, m))
		}
	}
	if len(other) == 0 {
		return ""
	}
	return "other workspaces: " + strings.Join(other, ", ") + ". A session bound to one reads its mode and mandate.\n"
}

// presenceLine is modeLine for workspace ws alone.
func (c *Service) presenceLine(ws int64) string {
	p, err := store.GetPresence(c.S.DB, ws)
	if err != nil || p.Mode == store.Present {
		return ""
	}
	now := c.now()
	if p.Mode == store.Quiet {
		return fmt.Sprintf("mode: quiet since %s (%s ago). Tell the user only about worker questions, failures and "+
			"finished work; skip routine progress. set_mode present ends it.\n", clock(p.Since, now), ago(now-p.Since))
	}
	s := "mode: away"
	if p.Preset != "" {
		s += " (preset " + p.Preset + ")"
	}
	s += fmt.Sprintf(" since %s (%s ago). ", clock(p.Since, now), ago(now-p.Since))
	switch {
	case p.Preset != "":
		s += presetText(p.Preset)
		if p.Instructions != "" {
			s += fmt.Sprintf(" The user's words on top, verbatim: %q.", p.Instructions)
		}
		s += " Act only where these words clearly cover the case, quote the covering sentence in mandate, and log " +
			"every action. Everything else waits."
	case p.Instructions == "":
		s += "The user left no mandate, so the assistant takes no mandate action."
	default:
		s += fmt.Sprintf("The user's away mandate, verbatim: %q. Act only where these words clearly cover the case, "+
			"quote the covering sentence in mandate, and log every action. Everything else waits.", p.Instructions)
	}
	s += " Post nothing in chat on a watch wake: the return brief carries it." + " " + DashAway
	if p.ExpectedReturn != "" {
		s += fmt.Sprintf(" Expected return: %s.", p.ExpectedReturn)
	}
	return s + " If a new chat message from the user arrives after the one that set away mode, they are back: run " +
		"set_mode present first unless they are replacing the away mandate; it returns the catch-up.\n"
}

// presetText says what an away preset allows, in the kernel's words, with
// the limits no preset lifts.
func presetText(preset string) string {
	s := fmt.Sprintf("The user chose preset %s, whose words are: %q", preset, store.Presets[preset])
	if preset == store.PresetDecide {
		s += " The user delegated these calls explicitly: answer_question takes a reason, and record_away_action " +
			"takes the question and reason for an ask_user finding. The return brief lists them as judgement calls. " +
			"Answer a diff-size gate under the user's rule of thumb: deliver a cohesive change, split only at a " +
			"natural seam. No answer, including ship anyway at a review limit or deliver without checks, " +
			"authorizes a merge: merge a PR only when its review verdict on the exact head is merge."
	}
	s += " Quote the merge sentence only for a merge logged with record_away_action"
	if preset == store.PresetDecide {
		s += ", and the decide sentence only for an answer or a logged call with its question and reason"
	}
	return s + "; anything else needs the user's own words. Merge gates are CI green on the head, standing approval or a light-mode repo, and the user's own " +
		"notes. No preset lifts these limits: never merge past a failed or missing gate or in a dark-mode repo; never " +
		"discard lanes, close PRs or delete branches; act outward only on the lane's own branch, PR and review " +
		"threads unless the user's own words cover more; diff-size gates follow the user's note."
}

// DashAway is how away mode treats a dashboard message: the user's own
// words, answered on the page, but not a mandate. The tools that need a
// mandate quote while away still need one, and the message doesn't end
// away mode.
const DashAway = "A dashboard message (dash_message) is the user's own words to you, so answer it with " +
	"reply_dashboard, not in chat, even while away. It is not a mandate: answer_question, retry_lane, steer_lane, " +
	"redrive_event and cleanup_lane still need a quote from the away mandate, so if it asks for one the mandate " +
	"doesn't cover, say in the reply that it waits for the user's return or a mandate that covers it. " +
	"It doesn't end away mode."

// Mode reports the presence mode of workspace ws, as modeLine does.
func (c *Service) Mode(ws int64) (string, error) {
	l := c.presenceLine(modeWorkspace(ws))
	if l == "" {
		l = "mode: present. set_mode away or quiet changes it.\n"
	}
	if ws == supervisor.AnyWorkspace {
		l += c.otherModes()
	}
	return l, nil
}

type AwayOptions struct {
	ExpectedReturn string
	Session        string
	// Workspace is the workspace to set, as scope reads it: "" is the
	// session's bound workspace, or every workspace for an unbound one.
	Workspace string
	// Preset names a store.Presets mandate; "none" drops the current one.
	Preset string
}

// SetMode switches the presence mode of opt.Workspace, or of every active
// workspace. Leaving away mode returns the catch-up for the time away in
// those workspaces and moves the user's mark.
func (c *Service) SetMode(mode, instructions string, options ...AwayOptions) (string, error) {
	text, _, err := c.SetModeBrief(mode, instructions, options...)
	return text, err
}

// SetModeBrief is SetMode, and also returns the catch-up for the time away
// when it leaves away mode, nil otherwise, for ak dash to render.
func (c *Service) SetModeBrief(mode, instructions string, options ...AwayOptions) (string, *Brief, error) {
	var opt AwayOptions
	if len(options) > 0 {
		opt = options[0]
	}
	sc, err := c.scope(opt.Workspace)
	if err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(mode) == "" {
		text, err := c.Mode(sc.id)
		return text, nil, err
	}
	m, err := ParseMode(mode)
	if err != nil {
		return "", nil, err
	}
	if opt.Session == "" {
		opt.Session = "local:" + rand.Text()
	}
	if (instructions != "" || opt.ExpectedReturn != "" || opt.Preset != "") && m != store.Away {
		return "", nil, errors.New("instructions and presets are for away mode only; nothing was changed")
	}
	if _, ok := store.Presets[opt.Preset]; !ok && opt.Preset != "" && opt.Preset != "none" {
		return "", nil, fmt.Errorf("unknown preset %q; use merge-approved, decide or none; nothing was changed", opt.Preset)
	}
	if opt.ExpectedReturn != "" {
		if _, err := time.Parse(time.RFC3339, opt.ExpectedReturn); err != nil {
			return "", nil, fmt.Errorf("expected_return must be RFC 3339: %w", err)
		}
	}
	wss := []int64{sc.id}
	if sc.all() {
		if wss, err = c.modeWorkspaces(); err != nil {
			return "", nil, err
		}
	}
	now := c.now()
	var prevs []store.Presence
	err = c.S.Tx(func(tx *sql.Tx) error {
		prevs = prevs[:0]
		for _, ws := range wss {
			prev, err := setMode(tx, ws, m, instructions, opt, now)
			if err != nil {
				return err
			}
			prevs = append(prevs, prev)
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	// prev is the mode this read reports, as modeLine does.
	prev := prevs[slices.Index(wss, modeWorkspace(sc.id))]
	var back []store.Presence // the workspaces whose time away ended
	quiet := false
	for _, p := range prevs {
		if p.Mode == store.Away && m != store.Away {
			back = append(back, p)
		}
		quiet = quiet || p.Mode == store.Quiet
	}
	var out strings.Builder
	if len(back) > 0 {
		// The user is back: the brief covers the time away. If it can't be
		// built, stay away so a retry still has the start of the time away.
		b, start, err := c.backBrief(back, m, now, sc)
		if err != nil {
			if rerr := c.S.Tx(func(tx *sql.Tx) error {
				for _, p := range back {
					if err := store.EndAway(tx, p.AwayID, 0); err != nil {
						return err
					}
					if err := store.SetPresence(tx, p); err != nil {
						return err
					}
				}
				return nil
			}); rerr != nil {
				err = errors.Join(err, rerr)
			}
			return "", nil, err
		}
		fmt.Fprintf(&out, "away mode is off; the user is back after %s.\n", ago(now-start))
		if m == store.Quiet {
			out.WriteString("quiet mode is on. " + c.quietText())
		}
		out.WriteString("\n" + c.FormatBrief(b))
		return out.String(), b, nil
	}
	switch m {
	case store.Away:
		// Lanes run only under a supervisor; start one as other tools do.
		out.WriteString(c.ensureNote() + "\n")
		if prev.Mode == store.Away {
			fmt.Fprintf(&out, "still away since %s; ", clock(prev.Since, now))
			if instructions != "" || opt.Preset != "" {
				out.WriteString("the new instructions replace the old.\n")
			} else {
				out.WriteString("the instructions are unchanged.\n")
			}
		} else {
			fmt.Fprintf(&out, "away mode is on from %s.\n", clock(now, now))
		}
		out.WriteString(c.awayText(modeWorkspace(sc.id)))
	case store.Quiet:
		if prev.Mode == store.Quiet {
			out.WriteString("quiet mode was already on.\n")
		} else {
			out.WriteString("quiet mode is on.\n")
		}
		out.WriteString(c.quietText())
	default:
		if quiet {
			out.WriteString("quiet mode is off: the notify command and wait_attention carry everything again.\n")
		} else {
			out.WriteString("mode: present; nothing changed.\n")
		}
	}
	return out.String(), nil, nil
}

// backBrief is the catch-up of sc for the time away that ended in each of
// back, and when the earliest of those started. It moves the user's mark for
// sc.
func (c *Service) backBrief(back []store.Presence, m string, now int64, sc scope) (*Brief, int64, error) {
	b := newBrief(c.user(), now, m)
	mark, err := store.MaxAudit(c.S.DB)
	if err != nil {
		return nil, 0, err
	}
	seen, err := c.seen(b.User, sc)
	if err != nil {
		return nil, 0, err
	}
	first := back[0]
	var windows []int64
	for _, p := range back {
		if p.Since < first.Since {
			first = p
		}
		windows = append(windows, p.AwayID)
	}
	since, after, reason, err := c.awayFrom(first, seen, now)
	if err != nil {
		return nil, 0, err
	}
	b.Since, b.SinceReason = since, reason
	// Entry and return can share a second, so also select these windows by ID.
	if err := c.fill(b, after, sc.id, windows...); err != nil {
		return nil, 0, err
	}
	return b, first.Since, store.MarkSeen(c.S.DB, seenUser(b.User, sc), now, mark)
}

// modeWorkspaces is what an unbound set_mode sets: default and every active
// workspace.
func (c *Service) modeWorkspaces() ([]int64, error) {
	wss, err := store.ListWorkspaces(c.S.DB)
	if err != nil {
		return nil, err
	}
	out := []int64{0}
	for _, w := range wss {
		if w.ID != 0 && w.Status == "active" {
			out = append(out, w.ID)
		}
	}
	return out, nil
}

// setMode moves workspace ws to mode m in tx and returns its mode before.
func setMode(tx *sql.Tx, ws int64, m, instructions string, opt AwayOptions, now int64) (store.Presence, error) {
	prev, err := store.GetPresence(tx, ws)
	if err != nil {
		return prev, err
	}
	if prev.Mode == store.Away {
		if err := store.StartAway(tx, &prev); err != nil {
			return prev, err
		}
	}
	next := store.Presence{Workspace: ws, Mode: m, Since: now, Instructions: instructions,
		ExpectedReturn: opt.ExpectedReturn, Session: opt.Session, Preset: opt.Preset}
	if next.Preset == "none" {
		next.Preset = ""
	}
	if m == store.Away && prev.Mode == store.Away {
		// Again while away: keep when it started; new words replace the old.
		next.Since, next.AuditMark, next.AwayID = prev.Since, prev.AuditMark, prev.AwayID
		if opt.ExpectedReturn == "" {
			next.ExpectedReturn = prev.ExpectedReturn
		}
		if instructions == "" {
			next.Instructions = prev.Instructions
			next.Session = prev.Session
		}
		if opt.Preset == "" {
			next.Preset = prev.Preset
		}
		if instructions != "" || opt.ExpectedReturn != "" || opt.Preset != "" {
			if err := store.SaveMandate(tx, next, now); err != nil {
				return prev, err
			}
		}
	} else if m == prev.Mode {
		return prev, nil
	} else if next.AuditMark, err = store.MaxAudit(tx); err != nil {
		return prev, err
	}
	if m == store.Away {
		if err := store.StartAway(tx, &next); err != nil {
			return prev, err
		}
	} else if prev.Mode == store.Away {
		if err := store.EndAway(tx, prev.AwayID, now); err != nil {
			return prev, err
		}
	}
	return prev, store.SetPresence(tx, next)
}

func (c *Service) quietText() string {
	return "A silent worker (busy, with no hooks for a while) no longer reaches the notify command or wait_attention; " +
		"needs_attention and the catch-up still list it. Worker questions, failures and finished work go out as before, " +
		"lanes run as before, and the mode survives supervisor restarts.\n" + c.oldSupervisor() +
		"next: from now on tell the user only about worker questions, failures and finished work (PRs, branches, " +
		"reports), not routine progress; set_mode present ends it.\n"
}

// notifyProblemLines say how many of workspace ws's notes the notify
// command failed to send or may not have sent, and how to send them again,
// or "" when there are none.
func notifyProblemLines(q store.Q, ws int64) string {
	rows, err := store.NotifyProblems(q)
	if err != nil {
		return fmt.Sprintf("- Couldn't read the notes the notify command failed to send (%v).\n", err)
	}
	var failed, unknown []string
	for i := range rows {
		r := &rows[i]
		if !supervisor.NoteIn(r, ws) {
			continue
		}
		if r.State == store.NoteUnknown {
			unknown = append(unknown, strconv.FormatInt(r.ID, 10))
		} else {
			failed = append(failed, strconv.FormatInt(r.ID, 10))
		}
	}
	var b strings.Builder
	if len(failed) > 0 {
		fmt.Fprintf(&b, "- The notify command failed to send %d note(s) (%s), so the user may not have them. "+
			"Check AK_NOTIFY_CMD, then resend_notifications sends them again.\n", len(failed), strings.Join(failed, ", "))
	}
	if len(unknown) > 0 {
		fmt.Fprintf(&b, "- Nobody knows whether the notify command sent %d note(s) (%s). The kernel won't send them "+
			"again on its own, and while away nothing can: only the user's word resends one, by its id, once they're "+
			"back.\n", len(unknown), strings.Join(unknown, ", "))
	}
	return b.String()
}

// What the running supervisor recorded about its notify command.
const (
	notifyUnknown = iota // couldn't read it
	notifyNoLeader
	notifyStarting // took the lock but hasn't recorded itself yet
	notifyOld      // a build from before away and quiet modes
	notifyOn
	notifyOff
)

func (c *Service) leaderNotify() (int, error) {
	o := Leader(c.Home)
	if o == nil {
		return notifyNoLeader, nil
	}
	l, err := store.CurrentLeader(c.S.DB)
	if errors.Is(err, store.ErrNotFound) || err == nil && (l.PID != o.PID || l.PIDStart != o.PIDStart) {
		return notifyStarting, nil
	}
	if err != nil {
		return notifyUnknown, err
	}
	known, notify, err := store.LeaderNotify(c.S.DB)
	switch {
	case err != nil:
		return notifyUnknown, err
	case !known:
		return notifyOld, nil
	case notify:
		return notifyOn, nil
	}
	return notifyOff, nil
}

// oldSupervisor warns when the running supervisor predates away and quiet
// modes, so its notify command still sends a silent worker.
func (c *Service) oldSupervisor() string {
	if st, err := c.leaderNotify(); err != nil || st != notifyOld {
		return ""
	}
	return "- The running supervisor is an older build that doesn't know away or quiet mode, so its notify command, " +
		"if it has one, still sends a silent worker. Restarting the supervisor fixes that.\n"
}

// awayText is what away mode means in workspace ws.
func (c *Service) awayText(ws int64) string {
	p, _ := store.GetPresence(c.S.DB, ws)
	var b strings.Builder
	b.WriteString("- Worker questions keep their lanes parked until the user answers. The one exception is a repo whose " +
		"judge config gives worker_question a model tier: there the kernel's judge may answer with one of the " +
		"worker's own options when it's confident and the question trips none of the kernel's safety keywords. " +
		"Anything else waits for the user, with the judge's draft.\n")
	if p.Preset != "" {
		fmt.Fprintf(&b, "- %s\n", presetText(p.Preset))
	}
	if p.Instructions == "" && p.Preset == "" {
		b.WriteString("- No away instructions were recorded, so the assistant answers no question; only a repo's judge may, as above.\n")
	} else if p.Instructions != "" {
		fmt.Fprintf(&b, "- The user's mandate, recorded verbatim: %q. The assistant acts only where these words clearly "+
			"cover the case, and logs each action with its quoted sentence. Everything else waits. A repo's judge reads them too, and may only "+
			"follow them or leave the question to the user.\n", p.Instructions)
	}
	if p.ExpectedReturn != "" {
		fmt.Fprintf(&b, "- Expected return: %s (context only, not a timer).\n", p.ExpectedReturn)
	}
	b.WriteString("- Read the mandate back in plain sentences now, without waiting for a reply. Name anything that " +
		"cannot be done while away: discarding work or anything the user's notes require approval for. ")
	if p.Preset == "" {
		b.WriteString("Away mode changes no approval rules and grants no merge authority. ")
	} else {
		b.WriteString("Away mode changes no approval rules, and the preset merges only behind every gate. ")
	}
	b.WriteString("Use record_away_action for actions outside the kernel, with their actual outcome and the quoted " +
		"mandate sentence.\n")
	st, err := c.leaderNotify()
	switch {
	case err != nil:
		fmt.Fprintf(&b, "- Couldn't read whether the supervisor has a notify command (%v).\n", err)
	case st == notifyNoLeader:
		b.WriteString("- No supervisor is running, so no lane runs and nothing is notified until one starts " +
			"(`ak supervise`).\n")
	case st == notifyStarting:
		b.WriteString("- The supervisor is still starting, so whether it has a notify command isn't known yet; " +
			"set_mode away again says.\n")
	case st == notifyOld:
		b.WriteString(c.oldSupervisor())
	case st == notifyOn:
		b.WriteString("- The supervisor's notify command runs only for worker questions, failures and finished work.\n")
	default:
		b.WriteString("- The supervisor has no notify command (AK_NOTIFY_CMD), and away mode posts nothing in this " +
			"chat, so nothing reaches the user until they return; say so plainly.\n")
	}
	b.WriteString(notifyProblemLines(c.S.DB, ws))
	if st != notifyNoLeader {
		b.WriteString("- Lanes keep running and delivering as before.\n")
	}
	b.WriteString("- The mode survives supervisor restarts.\n" +
		"next: tell the user the above in plain words. When they are back, set_mode present ends away mode " +
		"and returns the catch-up for the time away.\n")
	return b.String()
}
