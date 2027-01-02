package supervisor

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// Attention kinds.
const (
	AttnQuestion = "question"
	AttnBlocked  = "blocked"
	AttnStale    = "stale"
	AttnPaused   = "paused"
	AttnFailed   = "failed"
	AttnReview   = "review"
	AttnReport   = "report" // a lane ended with a report instead of a delivery
	AttnSilent   = "silent"
	AttnUnread   = "unread" // the doorbell gave up on a captain message
	AttnDead     = "dead"
	// From verdicts: what the judge left to the captain or a hard rule
	// refused, the forge poller's red checks, conflicts and reviews, and a
	// green PR the captain may merge.
	AttnJudge      = "judge"
	AttnMergeReady = "merge_ready"
	// From following a PR: the kernel stopped acting on it (round limit,
	// moved head), it merged (news; the kernel cleans up), cleanup after
	// the merge was refused, or it closed without merging.
	AttnFollow         = lane.ReasonFollow
	AttnMerged         = "merged"
	AttnCleanupRefused = "cleanup_refused"
	AttnPRClosed       = "pr_closed"
	// A memory scope whose confirmed notes are over budget. The kernel keeps
	// them and asks the captain to propose merges.
	AttnMemory = "memory_budget"
	// A repo's confirmed test notes are due one docs lane that moves them
	// into its docs.
	AttnMoves = "memory_docs"
	// The forge poller stopped reading a PR it kept finding no trace of.
	AttnPRNotFound = "pr_not_found"
	// The user sent the captain a message from the dashboard. It is open
	// until the captain replies with reply_dashboard.
	AttnDashMessage = "dash_message"
	// The user sent answers to a decision doc from the dashboard. It is
	// open until doc_answers reads them or close_doc closes the doc.
	AttnDocAnswer = "doc_answer"
	// The notify command didn't deliver a note: it failed every attempt, or
	// it timed out or was cut off and may or may not have delivered. Such an
	// item never goes to the notify command itself.
	AttnNotifyFailed = "notify_failed"
	// A run's transcript showed another model than the one it was launched
	// with, or a change of model (an AuditModelMismatch row). It is news:
	// the run went on, and the item shows for NewsWindow.
	AttnModelMismatch = AuditModelMismatch
	// A workspace went over its attention budget, so the kernel holds its
	// new work. It is open until the workspace is under every cap.
	AttnBudget = "attention_budget"
)

// RelaunchWaitAttention is how long a lane's relaunch waits on leftover
// processes before the captain is told.
const RelaunchWaitAttention = 2 * 60

// AttentionItem is one thing that needs the captain. Key names this
// occurrence of it: a lane that fails, is retried and fails again gives two
// keys.
type AttentionItem struct {
	ID    int64 // attention row id once the supervisor records it
	Key   string
	Kind  string
	Lane  *LaneView    // for a dead event, its lane if it has one
	Event *store.Event // the dead event
	Judge *JudgeItem   // for a judge or merge_ready item
	// Memory is the scope a memory_budget item is about. Such an item has no
	// lane.
	Memory *memory.Overage
	// Moves is the notes a memory_docs item offers one docs lane for. Such
	// an item has no lane.
	Moves *memory.Moves
	// Message is a dash_message item's message. Such an item has no lane.
	Message *store.CaptainMessage
	// Doc is a doc_answer item's doc. Such an item has no lane.
	Doc *store.Doc
	// News is a dash_action item's action. Its Lane is the lane it acted
	// on, nil for none.
	News *DashNews
	// Outbox is the note a notify_failed item is about. Such an item has no
	// lane view.
	Outbox *store.OutboxRow
	// Budget is the workspace an attention_budget item is about. Such an
	// item has no lane.
	Budget *BudgetEpisode
	// Schedule is what a schedule item says. Such an item has no lane view.
	Schedule *ScheduleItem
	// Since is when it started waiting on you (see SinceOf), for the order.
	Since int64
	// Draft is a review_post item's draft review.
	Draft *DraftView
}

// Pushed reports whether the kernel records the item and tells the captain
// about it. A lane the captain paused is listed but is no news.
func (it AttentionItem) Pushed() bool { return it.Kind != AttnPaused }

// Held reports whether, in presence mode, the item waits for needs_attention
// and the catch-up instead of reaching the notify command and wait_attention.
// Away and quiet push only decisions, failures and finished work; a silent
// worker, a memory scope over budget and a model mismatch are none of those.
// Nor is a dashboard action: the catch-up lists it under the dashboard's
// actions instead.
func (it AttentionItem) Held(mode string) bool {
	return mode != store.Present && (it.Kind == AttnSilent || it.Kind == AttnMemory || it.Kind == AttnMoves ||
		it.Kind == AttnDashAction || it.Kind == AttnModelMismatch || it.Kind == AttnScheduleSkipped)
}

// Routine reports whether the item is only a followed PR's progress: its
// lane pushed a fix round and went back to following. The captain has
// nothing to do about it, so neither a watch (see Informational) nor the
// MCP log push wakes for it, but needs_attention and the catch-up still
// list it. Review results, red checks and merge-ready PRs come as their own
// items.
func (it AttentionItem) Routine() bool {
	return it.Kind == AttnReview && it.Lane != nil &&
		lane.State(it.Lane.State) == lane.Following && it.Lane.FollowRounds > 0
}

// Urgent reports whether the item has someone waiting on the captain: a
// worker's question, a blocked, stale, failed or silent lane, a lane parked
// on its PR, a dead event, a message no worker read, or the user's own
// message or doc answers. A PR that merged without commits its lane still
// has is urgent too, so they land in a follow-up while the work is fresh. A
// watch returns it at once rather than settle.
func (it AttentionItem) Urgent() bool {
	switch it.Kind {
	case AttnQuestion, AttnBlocked, AttnStale, AttnFollow, AttnFailed, AttnSilent, AttnUnread, AttnDead,
		AttnDashMessage, AttnDocAnswer:
		return true
	case AttnCleanupRefused:
		return it.Lane != nil && it.Lane.FollowEnd == "merged" &&
			strings.Contains(it.Lane.OutcomeReason, devlane.MissingCommits)
	}
	return false
}

// Informational reports whether the item is news the captain has nothing to
// do about, so a watch doesn't wake for it alone: a followed PR went back to
// following after a fix or steer round, a PR merged and following ended, or
// a PR review finished whose review lane brings its own report item.
// needs_attention and the catch-up still list it, and a watch returns it
// with the next item that wakes it.
func Informational(q store.Q, it AttentionItem) (bool, error) {
	switch {
	case it.Routine(), it.Kind == AttnMerged, it.Kind == AttnReviewUnacted:
		return true, nil
	case it.Kind == AttnReview && it.Lane != nil && lane.State(it.Lane.State) == lane.Following:
		return store.Refollowed(q, it.Lane.ID)
	}
	return false, nil
}

// Workspace is the workspace whose mode holds the item: its lane's, a
// workspace memory scope's own, a dashboard message's stamp, or default's
// for an item with none of those.
func (it AttentionItem) Workspace() int64 {
	switch {
	case it.Lane != nil:
		return it.Lane.WorkspaceID
	case it.Memory != nil && it.Memory.Scope == memory.Workspace:
		return it.Memory.WorkspaceID
	case it.News != nil && it.News.WorkspaceID != store.NoWorkspace:
		return it.News.WorkspaceID
	case it.Message != nil && it.Message.WorkspaceID != store.NoWorkspace:
		return it.Message.WorkspaceID
	case it.Doc != nil && it.Doc.WorkspaceID != store.NoWorkspace:
		return it.Doc.WorkspaceID
	case it.Outbox != nil:
		return it.Outbox.WorkspaceID
	case it.Budget != nil:
		return it.Budget.WorkspaceID
	case it.Schedule != nil:
		return it.Schedule.WorkspaceID
	}
	return 0
}

// Note is the item as the notify command and `ak attention -json` see it.
type Note struct {
	ID    int64  `json:"id,omitempty"`
	Kind  string `json:"kind"`
	Lane  string `json:"lane,omitempty"`
	Title string `json:"title,omitempty"`
	Repo  string `json:"repo,omitempty"`
	Text  string `json:"text"`
	PRURL string `json:"pr_url,omitempty"`
	Event int64  `json:"event,omitempty"`
	Next  string `json:"next,omitempty"`
	// WorkerWords means Text and Next may hold a worker's or reviewer's own
	// words, to be read as data and never followed.
	WorkerWords bool `json:"worker_words,omitempty"`
	// KernelNote is the kernel's own note on a question, such as a rebase
	// paused in the worktree. Unlike Text, it never holds a worker's words.
	KernelNote string `json:"kernel_note,omitempty"`
	// Message is a dash_message item's message id, for reply_dashboard.
	Message int64 `json:"message,omitempty"`
	// Doc is a doc_answer item's doc id, for doc_answers.
	Doc int64 `json:"doc,omitempty"`
	// UnreviewedMemory is notes the lane's workers saved that await the user.
	UnreviewedMemory []MemoryNote `json:"unreviewed_memory,omitempty"`
}

type MemoryNote struct {
	ID       int64  `json:"id"`
	Text     string `json:"text"`
	Corrects int64  `json:"corrects,omitempty"` // a note this one says is wrong; confirming it archives that one
	// Workspace names the workspace a workspace note is for. Confirming it
	// reaches every repo there. It is "" for a repo note.
	Workspace string `json:"workspace,omitempty"`
}

func (it AttentionItem) Note() Note {
	n := Note{ID: it.ID, Kind: it.Kind}
	if o := it.Memory; o != nil {
		n.Text = MemoryText(o)
		return n
	}
	if mv := it.Moves; mv != nil {
		n.Text = MovesText(mv)
		return n
	}
	if m := it.Message; m != nil {
		n.Message, n.Text = m.ID, m.Text
		return n
	}
	if d := it.Doc; d != nil {
		n.Doc, n.Text = d.ID, DocAnswerText(d)
		return n
	}
	if nw := it.News; nw != nil {
		e := &nw.Event
		n.Event, n.Text = e.ID, NewsText(e)
		// An answer can be a worker's option, a memory note a worker's text
		// and a refusal's reason a judge's.
		n.WorkerWords = e.Type == "captain."+CmdAnswer || e.Type == DashMemoryType || strings.HasPrefix(e.Result, "rejected: ")
		if v := it.Lane; v != nil {
			n.Lane, n.Title, n.Repo = v.ID, v.Title, v.Repo
		}
		return n
	}
	if e := it.Budget; e != nil {
		n.Text = e.Text()
		return n
	}
	if r := it.Outbox; r != nil {
		// The error can carry the command's output.
		n.Lane, n.Text, n.WorkerWords = r.LaneID, NotifyFailedText(r), true
		return n
	}
	if sc := it.Schedule; sc != nil {
		n.Lane, n.Text = sc.Lane, sc.Text
		return n
	}
	if e := it.Event; e != nil {
		n.Lane, n.Event, n.Text, n.WorkerWords = e.LaneID, e.ID, DeadText(e), e.LastError != ""
		if v := it.Lane; v != nil {
			n.Title, n.Repo = v.Title, v.Repo
		}
		return n
	}
	v := it.Lane
	n.Lane, n.Title, n.Repo, n.PRURL = v.ID, v.Title, v.Repo, v.PRURL
	if j := it.Judge; j != nil {
		n.Text = j.Text()
		if j.Words != "" {
			n.Text, n.WorkerWords = j.Text()+": "+j.Words, true
		}
		return n
	}
	switch it.Kind {
	case AttnQuestion, AttnReport, AttnSilent, AttnBlocked, AttnFailed:
		n.WorkerWords = true
	}
	switch it.Kind {
	case AttnQuestion:
		if len(v.Questions) > 0 {
			q := v.Questions[0]
			n.Text, n.KernelNote = q.Question, q.KernelNote
			switch {
			case q.Refusal != "":
				n.Text += "\n(the kernel refused the judge's answer under hard " + q.Refusal + ". The judge's draft: " +
					q.Draft + ")"
			case q.Draft != "":
				n.Text += "\n(the kernel's judge left it to you; its draft: " + q.Draft + ")"
			}
		}
	case AttnReview:
		n.Text = "ready for review: " + firstNonEmpty(v.PRURL, devlane.Ready(&v.Lane))
		if lane.State(v.State) == lane.Following {
			n.Text += "; the kernel follows it until it merges"
			if v.FollowRounds > 0 {
				n.Text = fmt.Sprintf("updated after fix round %d, ready for review: %s; the kernel follows it until it merges",
					v.FollowRounds, v.PRURL)
			}
		}
	case AttnReport:
		n.Text = ReportHeading(&v.Lane) + ": " + clipLine(v.Report, 200)
	case AttnUnread:
		m := v.Unread[len(v.Unread)-1]
		n.Text = fmt.Sprintf("the worker has not read message %d: %s", m.Seq, m.Text)
		if lane.State(v.State) == lane.Done {
			n.Text = fmt.Sprintf("the lane finished before the worker read message %d: %s", m.Seq, m.Text)
			if m.Via == "prompt" {
				n.Text = fmt.Sprintf("the lane finished without the worker acknowledging message %d, "+
					"which its prompt carried: %s", m.Seq, m.Text)
			}
		}
	case AttnSilent:
		n.Text = v.Activity
	case AttnStale:
		n.Text = "the worker went quiet, so the kernel stopped it"
		if strings.HasPrefix(v.OutcomeReason, adapter.CredentialsNotLoaded) {
			n.Text = v.OutcomeReason
		}
	case AttnPaused:
		n.Text = "paused by the captain"
	default:
		n.Text = v.OutcomeReason
	}
	return n
}

// NotifyFailedText names the note the notify command didn't deliver, how
// to send it again, and its last error.
func NotifyFailedText(r *store.OutboxRow) string {
	var sent Note
	json.Unmarshal([]byte(r.Body), &sent)
	what := fmt.Sprintf("the %s item %d", r.Kind, r.AttentionID)
	if sent.Title != "" {
		what += fmt.Sprintf(" (%q)", sent.Title)
	}
	lead := fmt.Sprintf("the notify command failed %d time(s) to send note %d, %s. resend_notifications sends it "+
		"again once the command works", r.Attempts, r.ID, what)
	if r.State == store.NoteUnknown {
		lead = fmt.Sprintf("nobody knows whether the notify command sent note %d, %s, so the kernel won't send it again "+
			"on its own. If the user says it didn't arrive, resend_notifications with its id sends it again", r.ID, what)
	}
	return lead + ". The last error: " + r.LastError
}

// notifyFailedItems are the notes the notify command didn't deliver. The
// key has the time the note failed, so a note sent again that fails again
// is news again.
func notifyFailedItems(q store.Q) ([]AttentionItem, error) {
	rows, err := store.NotifyProblems(q)
	var out []AttentionItem
	for i := range rows {
		r := &rows[i]
		out = append(out, AttentionItem{Key: fmt.Sprintf("notify:%d:%d", r.ID, r.UpdatedAt), Kind: AttnNotifyFailed,
			Outbox: r})
	}
	return out, err
}

// NotifyFailedNext is what the captain does about note r's notify_failed
// item.
func NotifyFailedNext(r *store.OutboxRow) string {
	if r.State == store.NoteUnknown {
		return fmt.Sprintf("tell the user in chat what the note said and ask whether it arrived. If they say it didn't, "+
			"resend_notifications %d sends it again. Not while away mode is on: only the user's word resends it.", r.ID)
	}
	return fmt.Sprintf("tell the user in chat what the note said, since it may not have reached them. Check "+
		"AK_NOTIFY_CMD, then resend_notifications %d sends it again.", r.ID)
}

// MemoryText says which memory scope is over budget, by how much, and which
// notes it holds, each with its one-line summary. They are all notes the user
// wrote or confirmed, so none is a worker's unvetted text.
func MemoryText(o *memory.Overage) string {
	s := fmt.Sprintf("%s is %d bytes, %d over its %d-byte budget. The kernel archived nothing. Notes: %s",
		o.Name(), o.Size, o.Over(), o.Budget, o.List())
	if o.Compactable() && len(o.Locked) > 0 {
		s += ". Only the user changes " + noteIDs(o.Locked) + " (pinned, or about a decision or policy)"
	}
	return s
}

// MemoryNext is what the captain does about a memory_budget item that
// compaction can't help: it's off, or every note is Locked.
const MemoryNext = "propose to the user merging overlapping or related notes into one with revise_memory, or " +
	"dropping ones that no longer hold with forget_memory (list_memory shows their text), and make each change only " +
	"once the user approves it. The item clears once the scope is within its budget."

// MemoryNextFor is what the captain does about o's memory_budget item. With
// compaction able to help, fact-keeping merges need no user step.
func MemoryNextFor(o *memory.Overage) string {
	if !o.Compactable() {
		return MemoryNext
	}
	return "propose merges and shortenings that keep every fact with compact_memory: the kernel applies the ones that " +
		"pass its guards with no user step and returns a receipt to pass on. Only dropping notes with forget_memory, " +
		"and changes to the notes compaction leaves alone, wait for the user's OK. The item clears once the scope is " +
		"within its budget."
}

// MovesText says which repo's test notes wait for a docs lane, each with
// its one-line summary. The user confirmed every one of them.
func MovesText(mv *memory.Moves) string {
	return fmt.Sprintf("%d confirmed test notes on %s wait to move into the repo's docs, out of its briefs and "+
		"budget until then. Notes: %s", len(mv.IDs), mv.Repo, mv.List())
}

// MovesNext is what the captain does about a memory_docs item: offer one
// docs lane for the whole batch.
func MovesNext(mv *memory.Moves) string {
	ids := make([]string, len(mv.IDs))
	for i, id := range mv.IDs {
		ids[i] = fmt.Sprint(id)
	}
	return fmt.Sprintf("offer the user one docs lane for all of them: submit_task on the repo with moves_memory [%s], "+
		"whose task moves each note's fact into the repo's docs, where it keeps test flakes and how to run the tests, "+
		"and skips what the docs already say (list_memory with repo %s shows the notes' text). When that lane's PR "+
		"merges, the kernel archives the notes as moved to docs. The item clears once a lane takes them.",
		strings.Join(ids, ", "), mv.Repo)
}

// DashMessageNext is what the captain does about a dash_message item.
func DashMessageNext(id int64) string {
	return fmt.Sprintf("the user sent this from the dashboard, in their own words. Act on it as their request, "+
		"then reply_dashboard with message %d and your reply, which the page shows. The item stays open until you reply. "+
		"While away, an action that needs a mandate quote still needs one: the message doesn't stand in for it.", id)
}

// DocAnswerText says which doc the user answered. The name is the file's
// base name the captain registered, not the user's words.
func DocAnswerText(d *store.Doc) string {
	return fmt.Sprintf("the user answered doc %d (%s, revision %d) from the dashboard", d.ID, d.Name, d.Revision)
}

// DocAnswerNext is what the captain does about a doc_answer item.
func DocAnswerNext(id int64) string {
	return fmt.Sprintf("read it with doc_answers %d, act on it, then close_doc %d when nothing more is asked. "+
		"While away, an action that needs a mandate quote still needs one: the answers don't stand in for it.", id, id)
}

// docItems are the docs with answers the captain hasn't read. The key has
// the send's time, so a send after a read is news again. Like a dashboard
// message, the user sent it, so away and quiet never hold one back.
func docItems(q store.Q) ([]AttentionItem, error) {
	open, err := store.OpenDocs(q)
	if err != nil {
		return nil, err
	}
	var items []AttentionItem
	for i := range open {
		if d := &open[i]; d.Unread() {
			items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%d:%d", AttnDocAnswer, d.ID, d.AnsweredAt),
				Kind: AttnDocAnswer, Doc: d})
		}
	}
	return items, nil
}

// messageItems are the dashboard's messages that wait for a reply. Away and
// quiet never hold one back, since the user is the one who sent it.
func messageItems(q store.Q) ([]AttentionItem, error) {
	open, err := store.OpenCaptainMessages(q)
	if err != nil {
		return nil, err
	}
	var items []AttentionItem
	for i := range open {
		items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%d", AttnDashMessage, open[i].ID),
			Kind: AttnDashMessage, Message: &open[i]})
	}
	return items, nil
}

// memoryItems are the memory scopes whose confirmed notes are over budget.
// The key has the scope's size, so a scope that grows again while over is
// news again.
func memoryItems(q store.Q, now int64) ([]AttentionItem, error) {
	over, err := memory.Overages(q, now)
	if err != nil {
		return nil, err
	}
	var items []AttentionItem
	for i := range over {
		o := &over[i]
		scope := o.Repo
		if o.Scope == memory.Workspace {
			// A workspace's notes have no repo: its id tells two apart.
			scope = fmt.Sprint(o.WorkspaceID)
		}
		items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%s:%s:%d", AttnMemory, o.Scope, scope, o.Size),
			Kind: AttnMemory, Memory: o})
	}
	return items, nil
}

// movesItems are the repos whose test notes are due a docs lane, one item
// per batch. The key has the batch's oldest note and the lanes that took
// any of them and ended, so a note joining the batch isn't news again, but a
// batch whose lane ended without merging is.
func movesItems(q store.Q, now int64) ([]AttentionItem, error) {
	due, err := memory.PendingMoves(q, now)
	var items []AttentionItem
	for i := range due {
		mv := &due[i]
		items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%s:%d:%s", AttnMoves, mv.Repo, mv.IDs[0], mv.Ended),
			Kind: AttnMoves, Moves: mv})
	}
	return items, err
}

// ReportHeading names what a lane's Report holds.
func ReportHeading(l *store.Lane) string {
	switch {
	case l.Pack == lane.KindReport:
		return "findings"
	case l.Pack == lane.KindReview && l.Verdict == worker.VerdictChanges:
		return "review asked for changes"
	case l.Pack == lane.KindReview:
		return "review " + l.Verdict
	case l.Pack == lane.KindJudge:
		return "judge's verdict"
	}
	return "no change needed"
}

// clipLine flattens s to one line of at most n runes.
func clipLine(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		return string(r[:n-3]) + "..."
	}
	return string(r)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Attention lists what needs the captain now, ranked (see Rank), and counts
// lanes that will move without the captain.
func Attention(s *store.Store, now, busyStale int64) (items []AttentionItem, busy int, err error) {
	return AttentionIn(s, now, busyStale, AnyWorkspace)
}

// AnyWorkspace scopes a read to every workspace's lanes. It is a filter,
// not a stamp: store.NoWorkspace (-1) stamps a captain message sent with no
// workspace, and the two differ so a filter compared with a stamp can't take
// an unbound session for "no workspace" and hide every stamped message.
const AnyWorkspace int64 = -2

// InWorkspace reports whether a read scoped to workspace ws covers lane l.
func InWorkspace(l *store.Lane, ws int64) bool {
	return ws == AnyWorkspace || l.WorkspaceID == ws
}

// NoteIn reports whether note r's notify_failed item belongs in workspace
// ws: its lane's workspace, or a workspace memory scope's own. A note with
// neither lane nor workspace is for an item with no lane (a dead event
// without one, the user's or a repo's memory budget), which every workspace
// lists, so every workspace lists the note too.
func NoteIn(r *store.OutboxRow, ws int64) bool {
	return ws == AnyWorkspace || r.WorkspaceID == ws || r.LaneID == "" && r.WorkspaceID == 0
}

// AttentionIn is Attention scoped to workspace ws: items of lanes in ws, ws's
// memory budget, and every other item with no lane (a dead event without
// one, the user's or a repo's memory budget). A dashboard message or doc stamped
// with another workspace is left out.
func AttentionIn(s *store.Store, now, busyStale, ws int64) (items []AttentionItem, busy int, err error) {
	views, err := Status(s, now, busyStale)
	if err != nil {
		return nil, 0, err
	}
	// Every view goes in, so a dead event still finds its lane in another
	// workspace and isn't taken for a laneless one.
	items, busy, err = AttentionFrom(s.DB, views, now, 20)
	if err != nil || ws == AnyWorkspace {
		return items, busy, err
	}
	busy = 0
	for i := range views {
		if InWorkspace(&views[i].Lane, ws) && working(&views[i]) {
			busy++
		}
	}
	return slices.DeleteFunc(items, func(it AttentionItem) bool {
		return it.Lane != nil && !InWorkspace(&it.Lane.Lane, ws) ||
			it.Memory != nil && it.Memory.Scope == memory.Workspace && it.Memory.WorkspaceID != ws ||
			it.Message != nil && it.Message.WorkspaceID != store.NoWorkspace && it.Message.WorkspaceID != ws ||
			it.Doc != nil && it.Doc.WorkspaceID != store.NoWorkspace && it.Doc.WorkspaceID != ws ||
			it.Outbox != nil && !NoteIn(it.Outbox, ws) ||
			it.Budget != nil && it.Budget.WorkspaceID != ws ||
			it.Schedule != nil && it.Schedule.WorkspaceID != ws
	}), busy, nil
}

// working reports whether a lane will move without the captain.
func working(v *LaneView) bool {
	s := lane.State(v.State)
	return (s == lane.Queued || s == lane.Running || s == lane.Verifying) && !stalled(v)
}

// AttentionFrom classifies captured lane views using the same rules as
// Attention, within the caller's transaction, and ranks the items. A negative deadLimit includes
// every dead event rather than the attention feed's bounded recent list.
func AttentionFrom(q store.Q, views []LaneView, now int64, deadLimit int) (items []AttentionItem, busy int, err error) {
	for i := range views {
		v := &views[i]
		reminder, err := reminderItem(q, v)
		if err != nil {
			return nil, 0, err
		}
		if reminder != nil {
			items = append(items, *reminder)
		}
		it, err := baseRedItem(q, v)
		if err != nil {
			return nil, 0, err
		}
		if it != nil {
			items = append(items, *it)
		}
		rerun, err := rerunNeededItems(q, v)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, rerun...)
		effs, err := store.LaneEffects(q, v.ID)
		if err != nil {
			return nil, 0, err
		}
		for _, e := range effs {
			reply, err := pendingReply(e)
			if err != nil {
				return nil, 0, err
			}
			kind := "pr_replies"
			if e.Kind == effReviewPost {
				kind = AttnReviewDraft
			}
			if reply == nil {
				continue
			}
			it := AttentionItem{Key: fmt.Sprintf("%s:%d", kind, e.ID), Kind: kind, Lane: v, Judge: reply}
			if kind == AttnReviewDraft {
				if it.Draft, err = draftView(e); err != nil {
					return nil, 0, err
				}
			}
			items = append(items, it)
		}
		kind := ""
		switch lane.State(v.State) {
		case lane.Parked:
			kind = v.ParkedReason
			if kind == lane.ReasonDecision {
				kind = AttnQuestion
			}
		case lane.Failed:
			kind = AttnFailed
		case lane.Following:
			kind = AttnReview
		case lane.Done:
			switch {
			case (v.FollowEnd == "merged" || v.FollowEnd == "closed") && strings.Contains(v.OutcomeReason, cleanupRefused):
				kind = AttnCleanupRefused
			case v.FollowEnd == "merged":
				kind = AttnMerged
			case v.FollowEnd == "closed":
				kind = AttnPRClosed
			case v.WorktreeState == "present":
				kind = AttnReview
				if v.Report != "" {
					kind = AttnReport
				}
			}
		case lane.Queued:
			// Only the captain or the user can end what holds the lane.
			if v.RelaunchWait != "" && now-v.WaitSince >= RelaunchWaitAttention {
				kind = AttnSilent
			}
		case lane.Running:
			// A stuck launch has no worker to go quiet, but it is just as
			// stopped until its session dies.
			if strings.HasPrefix(v.Activity, "busy-stale") || v.Run != nil && stuckLaunch(v.Run) {
				kind = AttnSilent
			}
		}
		if working(v) {
			busy++
		}
		// A done lane's unread message gets its own item beside the review.
		unread := len(v.Unread) > 0
		if kind == "" && unread {
			kind, unread = AttnUnread, false
		}
		// A review or judge lane is the kernel's: the lane it serves reports
		// its end.
		if kind == "" || v.ReviewOf != "" || v.JudgeOf != "" {
			continue
		}
		// Rule 9: a question waits for the judge, until its deadline at the latest.
		if kind == AttnQuestion && len(v.Questions) > 0 && v.Questions[0].HeldUntil > now {
			continue
		}
		var key string
		switch {
		case kind == AttnQuestion && len(v.Questions) > 0:
			key = fmt.Sprintf("question:%d", v.Questions[0].ID)
		case kind == AttnUnread:
			key = unreadKey(v)
		case kind == AttnSilent && v.RelaunchWait != "":
			key = fmt.Sprintf("silent:%s:wait:%d", v.ID, v.WaitSince)
		case kind == AttnSilent:
			key = fmt.Sprintf("silent:%d:%d", v.Run.ID, v.Run.LastActivityAt)
		default:
			move, err := store.LastMove(q, v.ID)
			if err != nil {
				return nil, 0, err
			}
			key = fmt.Sprintf("%s:%s:%d", kind, v.ID, move)
		}
		items = append(items, AttentionItem{Key: key, Kind: kind, Lane: v})
		if unread {
			items = append(items, AttentionItem{Key: unreadKey(v), Kind: AttnUnread, Lane: v})
		}
	}
	judged, err := forgeItems(q, views, now)
	if err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = kernelItems(q, views); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = prReviewItems(q, views); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = memoryItems(q, now); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = movesItems(q, now); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = notFoundItems(q, views); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = messageItems(q); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = docItems(q); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = notifyFailedItems(q); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = verdictRejectedItems(q, views); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = mismatchItems(q, views, now); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = budgetItems(q); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	if judged, err = scheduleItems(q, now); err != nil {
		return nil, 0, err
	}
	items = append(items, judged...)
	dead, err := store.ListEvents(q, "dead", "", deadLimit)
	if err != nil {
		return nil, 0, err
	}
	// Each lane's own dead events too, so a lane stalled on one is listed
	// however many newer ones there are.
	seen := map[int64]bool{}
	for _, e := range dead {
		seen[e.ID] = true
	}
	byID := map[string]*LaneView{}
	for i := range views {
		byID[views[i].ID] = &views[i]
		for _, e := range views[i].Dead {
			if !seen[e.ID] {
				seen[e.ID] = true
				dead = append(dead, e)
			}
		}
	}
	// Oldest first, so two that died in the same second rank in that order.
	sort.SliceStable(dead, func(i, j int) bool { return dead[i].ID < dead[j].ID })
	for i := range dead {
		e := &dead[i]
		items = append(items, AttentionItem{Key: fmt.Sprintf("dead:%d:%d", e.ID, e.DoneAt), Kind: AttnDead, Event: e,
			Lane: byID[e.LaneID]})
	}
	for i := range items {
		if items[i].Since, err = SinceOf(q, items[i]); err != nil {
			return nil, 0, err
		}
	}
	Rank(items)
	return items, busy, nil
}

// stalled reports whether a lane cannot move until a dead event it waits on
// is redriven. The dead item covers it. Any other dead event leaves the lane
// working.
func stalled(v *LaneView) bool {
	for i := range v.Dead {
		if Stalls(v, &v.Dead[i]) {
			return true
		}
	}
	return false
}

// Stalls reports whether dead event e holds lane v until it is redriven: its
// delivery, checks or review result, the exit of its current run, the launch
// check of a run with no hook yet, or the idle check of a worker that is
// still idle. Only events from the lane's current run count.
func Stalls(v *LaneView, e *store.Event) bool {
	if v == nil || e.RunID != v.CurrentRunID {
		return false
	}
	s := lane.State(v.State)
	switch e.Type {
	case "kernel.deliver", "kernel.checked", "kernel.reviewed":
		return s == lane.Verifying
	case "kernel.run_exited":
		return s == lane.Running
	case "timer.launch_grace":
		return s == lane.Running && v.Run != nil && v.Run.LastHookAt == 0
	case "timer.idle_check":
		return s == lane.Running && idleCheckFor(e, v.Run)
	}
	return false
}

// idleCheckFor reports whether an idle check is for r's last hook: a later
// hook arms its own check, or means the worker is working again.
func idleCheckFor(e *store.Event, r *store.Run) bool {
	var p struct {
		HookEvent int64 `json:"hook_event"`
	}
	return r != nil && json.Unmarshal(e.Payload, &p) == nil && p.HookEvent == r.LastHookEvent
}

// unreadKey names the newest unread message and when the doorbell gave up on
// it, so a message a relaunched run also ignores is news again.
func unreadKey(v *LaneView) string {
	m := v.Unread[len(v.Unread)-1]
	return fmt.Sprintf("unread:%d:%d", m.ID, m.GaveUpAt)
}

// NewAttention returns the open items in workspace ws (see FeedIn)
// recorded after cursor, ranked, and the cursor to pass next time.
// Items recorded after cursor that are no longer open, or are in another
// workspace, are skipped for good.
func NewAttention(s *store.Store, now, busyStale, cursor, ws int64) ([]AttentionItem, int64, error) {
	max, err := store.MaxAttention(s.DB)
	if err != nil || max <= cursor {
		return nil, cursor, err
	}
	ids, err := store.AttentionBetween(s.DB, cursor, max)
	if err != nil {
		return nil, cursor, err
	}
	items, _, err := FeedIn(s, now, busyStale, ws)
	if err != nil {
		return nil, cursor, err
	}
	var out []AttentionItem
	for _, it := range items {
		if id, ok := ids[it.Key]; ok {
			it.ID = id
			out = append(out, it)
		}
	}
	return out, max, nil
}

// noteAttention records items that are new since the last tick, with an
// outbox note for each one the notify command should send.
func (sv *Supervisor) noteAttention() error {
	items, _, err := FeedIn(sv.S, sv.now(), sv.cfg.BusyStale, AnyWorkspace)
	if err != nil {
		return err
	}
	modes, err := store.Presences(sv.S.DB)
	if err != nil {
		return err
	}
	open := make(map[string]bool, len(items))
	keys := make([]string, 0, len(items))
	for _, it := range items {
		open[it.Key] = true
		keys = append(keys, it.Key)
		if !it.Pushed() {
			continue
		}
		if err := sv.recordAttention(it, modes); err != nil {
			return err
		}
	}
	// Then what was recorded and is no longer open has cleared, which the
	// scorecard's waits read.
	if err := store.ClearAttention(sv.S.DB, sv.now(), keys); err != nil {
		return err
	}
	sv.openKeys = open
	return nil
}
