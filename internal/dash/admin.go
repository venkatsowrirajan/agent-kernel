package dash

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// outboxLimit is how many effect rows the Admin outbox lists, unfinished
// ones first.
const outboxLimit = 50

// adminRead is what the Admin tab needs from the snapshot's transaction
// beyond the lanes and their attention.
type adminRead struct {
	Leader  *store.Leader // nil when no supervisor ever ran
	Effects []store.Effect
	// Total and Open count every effect row and the unfinished ones, past
	// the outbox's limit.
	Total, Open int
	// ReplyFailed is each dead thread reply's newest pr_reply_failed detail.
	ReplyFailed map[int64]string
}

// unfinished are the effect statuses that leave work outstanding.
const unfinished = `status IN ('intent', 'posted', 'approval', 'approved')`

func readAdmin(q store.Q, items []supervisor.AttentionItem) (adminRead, error) {
	a := adminRead{ReplyFailed: map[int64]string{}}
	l, err := store.CurrentLeader(q)
	switch {
	case err == nil:
		a.Leader = l
	case err != store.ErrNotFound:
		return a, err
	}
	if err := q.QueryRow(`SELECT COUNT(*), COALESCE(SUM(`+unfinished+`), 0) FROM effects`).Scan(&a.Total, &a.Open); err != nil {
		return a, err
	}
	rows, err := q.Query(`SELECT id, lane_id, kind, idem_key, status, external_id, detail, created_at, updated_at
		FROM effects ORDER BY `+unfinished+` DESC, updated_at DESC, id DESC LIMIT ?`, outboxLimit)
	if err != nil {
		return a, err
	}
	defer rows.Close()
	for rows.Next() {
		var e store.Effect
		if err := rows.Scan(&e.ID, &e.LaneID, &e.Kind, &e.IdemKey, &e.Status, &e.ExternalID, &e.Detail,
			&e.CreatedAt, &e.UpdatedAt); err != nil {
			return a, err
		}
		a.Effects = append(a.Effects, e)
	}
	if err := rows.Err(); err != nil {
		return a, err
	}
	// One lookup per dead thread reply, through the audit_lane index.
	for _, it := range items {
		ev := it.Event
		if it.Kind != supervisor.AttnDead || ev == nil || ev.Type != "kernel.thread_reply" || ev.LaneID == "" {
			continue
		}
		var d string
		err := q.QueryRow(`SELECT detail FROM audit WHERE lane_id = ? AND event_id = ? AND action = ?
			ORDER BY id DESC LIMIT 1`, ev.LaneID, ev.ID, supervisor.AuditReplyFailed).Scan(&d)
		switch {
		case err == nil:
			a.ReplyFailed[ev.ID] = d
		case !errors.Is(err, sql.ErrNoRows):
			return a, err
		}
	}
	return a, nil
}

// SupFact is one line of the supervisor card. Warn draws Text amber.
type SupFact struct {
	Name, Text string
	Warn       bool
	Ago        *Ago   // an age after Text, nil for none
	After      string // after the age
}

// Ago is an age as it rendered, and the time it counts from, for a page
// script that ticks it.
type Ago struct {
	At   int64
	Text string
}

func since(now, at int64) *Ago { return &Ago{at, span(now - at)} }

// WorkerRow is one live run.
type WorkerRow struct {
	Lane, Title, Agent, Repo, Phase string
	Age                             *Ago
	Busy                            string // "busy · activity", "idle · idle" or "no · no hook yet"
	Idle                            bool   // drawn amber
	Hook                            *Ago   // nil when no hook came yet
	Activity                        string // the kernel's words for the run's state
	Note                            string // the worker's note on a declared wait, quoted
	Owe                             Owe
}

// FailedRow is a failed lane. Reason is its outcome reason split as the
// Decisions card splits it: the kernel's lead and the words it quotes.
type FailedRow struct {
	Lane, Title, Repo string
	Reason            Text
	Label             string // whose words Reason.Quote holds
	Ago               *Ago
}

// DeadRow is a dead event. Lead is the kernel's own words from its newest
// pr_reply_failed row, Error is quoted.
type DeadRow struct {
	ID              int64
	Type, Lane      string
	Title, Repo     string
	Attempts        int
	Ago             *Ago
	Lead, Error     string
	Card            string // its Decisions card's anchor
	LaneKeepsMoving bool
}

// EffectRow is one effects row. State is the kernel's words, Result says
// what it left.
type EffectRow struct {
	ID            int64
	Kind, Lane    string
	State, Result string
	Warn          bool
	Ago           *Ago   // an age after State, nil for none
	After         string // after the age
	Dead          int64  // the dead event a thread_reply shares its key with
	Error         string // that event's error when no pr_reply_failed row says more, quoted
	External      string // an id or URL the forge gave back, quoted
}

// NoteRow is an attention item the notifier was handed.
type NoteRow struct{ Kind, Lane, Title string }

// Admin is the Admin tab's model.
type Admin struct {
	Running    bool
	Supervisor []SupFact
	Degraded   bool
	Workers    []WorkerRow
	BusyCount  int
	Failed     []FailedRow
	Dead       []DeadRow
	Outbox     []EffectRow
	Open       int // effects not finished, past the outbox's limit too
	Total      int // effects recorded, of which Outbox shows the first
	Notes      []NoteRow
}

// Admin builds the Admin tab from the snapshot and the leader poll.
func (v View) Admin() *Admin {
	s := v.Snap
	if s == nil {
		return nil
	}
	a := &Admin{Running: v.Leader, Open: s.Admin.Open, Total: s.Admin.Total}
	a.Supervisor, a.Degraded = supervisorFacts(s, v.Leader, v.Err)
	titles := map[string]*supervisor.LaneView{}
	for i := range s.Lanes {
		l := &s.Lanes[i]
		titles[l.ID] = l
		if r := l.Run; r != nil && r.EndedAt == 0 {
			a.Workers = append(a.Workers, workerRow(s, l, v.Leader))
			if r.Busy == adapter.HookBusy || r.Busy == adapter.HookActivity {
				a.BusyCount++
			}
		}
		if lane.State(l.State) == lane.Failed {
			why := failedReason(l)
			a.Failed = append(a.Failed, FailedRow{Lane: l.ID, Title: printable(l.Title), Repo: repoName(l.Repo),
				Reason: why, Label: quoteLabel(why.Who), Ago: since(s.Now, l.UpdatedAt)})
		}
	}
	dead := map[string]*store.Event{} // a dead event's key, less ":approved", to it
	for _, it := range s.Items {
		if it.Kind == supervisor.AttnDead && it.Event != nil {
			a.Dead = append(a.Dead, deadRow(s, it, titles[it.Event.LaneID]))
			dead[strings.TrimSuffix(it.Event.DedupKey, ":approved")] = it.Event
			continue
		}
		if it.Pushed() {
			n := it.Note()
			a.Notes = append(a.Notes, NoteRow{Kind: n.Kind, Lane: n.Lane, Title: printable(n.Title)})
		}
	}
	for _, e := range s.Admin.Effects {
		r := effectRow(s, e)
		if e.Kind == "thread_reply" {
			if ev, ok := dead[e.IdemKey]; ok {
				r.Dead = ev.ID
				lead, _, ok := strings.Cut(s.Admin.ReplyFailed[ev.ID], ": ")
				switch {
				case e.Status != "intent" && e.Status != "posted":
					// The kernel retired it (skipped, superseded), so the
					// lead no longer says what's left.
				case ok:
					// The lead says which step stopped, so it wins over the
					// status, and the age reads after it.
					state, result := replyState(lead)
					r.State, r.Result, r.Warn, r.After = state+" · not finished for ", result, true, ""
					r.Ago = since(s.Now, e.UpdatedAt)
				default:
					r.Error = printable(ev.LastError)
				}
			}
		}
		a.Outbox = append(a.Outbox, r)
	}
	return a
}

func supervisorFacts(s *Snapshot, up bool, readErr string) ([]SupFact, bool) {
	running := SupFact{Name: "Running", Text: "yes"}
	if !up {
		running = SupFact{Name: "Running", Text: "no", Warn: true}
	}
	tick := SupFact{Name: "Last tick"}
	hb := s.Heartbeat
	degraded := !up
	switch {
	case hb == nil:
		tick.Text = "unknown · this supervisor records no heartbeat, so it is never called stuck"
	case !up:
		tick.Ago, tick.After = since(s.Now, hb.LastTick), " ago, as the last supervisor left it"
	case hb.Stuck:
		tick.Text, tick.Warn, tick.Ago, tick.After = "stuck · ", true, since(s.Now, hb.LastTick), " ago"
		if !hb.Ticked {
			tick.After = " ago since it started, no tick yet"
		}
		degraded = true
	default:
		tick.Warn = hb.AgeSeconds > hb.Limit/2
		tick.Ago, tick.After = since(s.Now, hb.LastTick), " ago"
		if !hb.Ticked {
			tick.Text, tick.After = "started ", " ago, no tick yet"
		}
		degraded = degraded || tick.Warn
	}
	epoch := SupFact{Name: "Epoch", Text: "none recorded"}
	if l := s.Admin.Leader; l != nil && up {
		epoch = SupFact{Name: "Epoch", Text: fmt.Sprintf("%d · started ", l.Epoch), Ago: since(s.Now, l.AcquiredAt), After: " ago"}
	} else if l != nil {
		epoch.Text = fmt.Sprintf("%d, last recorded", l.Epoch)
	}
	schema := SupFact{Name: "Schema", Text: fmt.Sprintf("gen %d · this ak %d · match", store.SchemaGen, store.SchemaGen)}
	if readErr != "" {
		schema = SupFact{Name: "Schema", Text: "not read now: " + readErr, Warn: true}
	}
	guards := SupFact{Name: "Dash guards", Text: "not read yet, this ak predates them"}
	return []SupFact{running, tick, epoch, schema, guards}, degraded
}

func workerRow(s *Snapshot, l *supervisor.LaneView, up bool) WorkerRow {
	r := l.Run
	lead, note := supervisor.SplitActivity(r, l.Activity)
	w := WorkerRow{Lane: l.ID, Title: printable(l.Title), Agent: r.Adapter, Repo: repoName(l.Repo), Phase: r.Phase,
		Age: since(s.Now, r.StartedAt), Activity: printable(lead), Note: printable(note), Owe: Owes(l, s.Items, up)}
	switch {
	case r.LastHookAt == 0:
		w.Busy = "no · no hook yet"
	case r.Busy == adapter.HookBusy || r.Busy == adapter.HookActivity:
		w.Busy, w.Hook = "busy · "+r.LastHook+" ", since(s.Now, r.LastHookAt)
	default:
		w.Busy, w.Hook = r.Busy+" · "+r.LastHook+" ", since(s.Now, r.LastHookAt)
		w.Idle = r.Busy == adapter.HookIdle
	}
	return w
}

func deadRow(s *Snapshot, it supervisor.AttentionItem, l *supervisor.LaneView) DeadRow {
	ev := it.Event
	d := DeadRow{ID: ev.ID, Type: ev.Type, Lane: ev.LaneID, Attempts: ev.Attempts, Ago: since(s.Now, ev.DoneAt),
		Error: printable(ev.LastError), Card: it.Key}
	if l != nil {
		d.Title, d.Repo = printable(l.Title), repoName(l.Repo)
	}
	if lead, why, ok := strings.Cut(s.Admin.ReplyFailed[ev.ID], ": "); ok {
		d.Lead, d.Error = printable(lead), printable(why)
	}
	// A thread reply never stalls its lane, so a live lane with one keeps
	// working.
	if l != nil && ev.Type == "kernel.thread_reply" {
		switch lane.State(l.State) {
		case lane.Running, lane.Verifying, lane.Following:
			d.LaneKeepsMoving = true
		}
	}
	return d
}

func effectRow(s *Snapshot, e store.Effect) EffectRow {
	r := EffectRow{ID: e.ID, Kind: e.Kind, Lane: e.LaneID}
	switch e.Status {
	case "intent", "posted":
		// RunEffect records the intent first and finishes it only on
		// success, so an old intent may or may not have happened.
		r.State, r.Warn, r.Ago = "not finished for ", true, since(s.Now, e.UpdatedAt)
		r.Result = "intent recorded, no result yet"
		if e.Status == "posted" {
			r.State, r.Result = "reply posted, resolve not finished for ", "reply posted"
		}
	case "approval":
		r.State, r.Warn = "waits for your approval", true
	case "approved":
		// You approved it, and the kernel posts it on a later tick.
		r.State, r.Warn, r.Ago = "approved, not posted for ", true, since(s.Now, e.UpdatedAt)
		r.Result = "approved, no reply posted yet"
	default:
		r.State, r.Ago, r.After = e.Status+" · ", since(s.Now, e.UpdatedAt), " ago"
	}
	if e.Kind == "thread_reply" && e.Status == "done" {
		var p struct {
			KeepOpen bool `json:"keep_open"`
		}
		_ = json.Unmarshal([]byte(e.Detail), &p)
		r.Result = "reply posted, thread resolved"
		if p.KeepOpen {
			r.Result = "reply posted, the kernel left the thread open"
		}
	} else if e.Status != "intent" && e.Status != "posted" {
		r.External = printable(e.ExternalID)
	}
	return r
}

// replyState words a pr_reply_failed lead for the outbox's State and
// Result cells.
func replyState(lead string) (state, result string) {
	switch {
	case strings.HasSuffix(lead, " reply posted, not recorded"):
		return "reply posted, not recorded", "reply on the thread, its record not written"
	case strings.HasSuffix(lead, " not resolved"):
		return "reply posted, resolve not finished", "reply posted, thread not resolved"
	case strings.HasSuffix(lead, " not posted"):
		return "reply not posted", "no reply on the thread"
	}
	return lead, ""
}

// sameAdmin compares what the Admin tab shows that moves with the clock and
// commits nothing: the heartbeat's state and each run's activity, with its
// counters left out, so an idle worker's seconds don't refresh every page.
func sameAdmin(a, b *Snapshot) bool {
	if len(a.Lanes) != len(b.Lanes) || !sameBeat(a.Heartbeat, b.Heartbeat) {
		return false
	}
	for i := range a.Lanes {
		if a.Lanes[i].ID != b.Lanes[i].ID || uncounted(a.Lanes[i].Activity) != uncounted(b.Lanes[i].Activity) {
			return false
		}
	}
	return true
}

var counters = regexp.MustCompile(`[0-9]+`)

// uncounted is an activity with its numbers left out: "idle 12s, nudged 1"
// reads "idle #s, nudged #".
func uncounted(activity string) string { return counters.ReplaceAllString(activity, "#") }

// failedReason splits a failed lane's reason as the Decisions card does, so
// a reviewer's, judge's or check's words inside it stay quoted.
func failedReason(l *supervisor.LaneView) Text {
	lead, words := supervisor.SplitWords(l.OutcomeReason, l.ReasonByWorker)
	switch {
	case l.ReasonByWorker || strings.HasPrefix(lead, "harness process exited"):
		return Text{Kernel: lead, Quote: printable(words), Who: ByWorker}
	case words != "":
		return Text{Kernel: lead, Quote: printable(words), Who: ByReviewer}
	case lead == "":
		return Text{}
	}
	return Text{Kernel: "the lane's reason", Quote: printable(l.OutcomeReason), Who: ByUnknown}
}

// quoteLabel names whose words a quote holds.
func quoteLabel(who string) string {
	switch who {
	case ByWorker:
		return "worker's words"
	case ByReviewer:
		return "a reviewer's words"
	}
	return "may hold others' words"
}

func repoName(p string) string { return filepath.Base(p) }

// span reads secs as "8s", "12m" or "3h 12m".
func span(secs int64) string {
	switch secs = max(secs, 0); {
	case secs < 60:
		return fmt.Sprintf("%ds", secs)
	case secs < 3600:
		return fmt.Sprintf("%dm", secs/60)
	case secs < 86400:
		return fmt.Sprintf("%dh %dm", secs/3600, secs%3600/60)
	}
	return fmt.Sprintf("%dd %dh", secs/86400, secs%86400/3600)
}

// printable shows control characters in quoted text as their Unicode
// pictures, so an ANSI escape or a carriage return can't hide or rewrite
// what's around it, and shows C1 controls, bidi overrides and line or
// paragraph separators as U+FFFD. Newlines and tabs stay.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < 0x20:
			return 0x2400 + r
		case r == 0x7f:
			return 0x2421
		case r >= 0x80 && r <= 0x9f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069,
			r == 0x2028, r == 0x2029:
			return 0xfffd
		}
		return r
	}, s)
}

// Failures counts failed lanes and dead events.
func (a *Admin) Failures() int { return len(a.Failed) + len(a.Dead) }
