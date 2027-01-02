package dash

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// SendFunc queues one dashboard command. ak dash wires it to
// supervisor.SendDash on a write handle, the same send core the MCP tools
// reach through supervisor.Send.
type SendFunc func(now int64, kind, laneID, nonce string, c supervisor.Command) (id int64, inserted bool, err error)

// pageKinds are the actions a card's buttons post, and the captain command
// each one sends.
var pageKinds = map[string]string{
	ActAnswer: supervisor.CmdAnswer, ActSteer: supervisor.CmdSteer, ActPause: supervisor.CmdPause,
	ActResume: supervisor.CmdResume, ActCancel: supervisor.CmdCancel, ActRetry: supervisor.CmdRetry,
	ActDiscard: supervisor.CmdDiscard, ActRedrive: supervisor.CmdRedrive, ActFollow: supervisor.CmdFollow,
	ActUnfollow: supervisor.CmdFollow, ActMarkSent: supervisor.CmdMarkSent, ActPostReview: supervisor.CmdPostReview,
}

// buttons are the commands a lane's card offers in its state, in order, by
// the list in usage.md's Dashboard section, under Acting from the page. Each
// is a lane.Table rule with actor Captain from the lane's state, or steer.
// Review and judge lanes get none, since they are the kernel's own.
func buttons(v *supervisor.LaneView) []string {
	if v == nil || reviewOrJudge(v) {
		return nil
	}
	s := lane.State(v.State)
	var out []string
	if s == lane.Parked && len(v.Questions) > 0 {
		out = append(out, ActAnswer)
	}
	// The supervisor refuses a steer while a gate's question is open.
	if s != lane.Done && s != lane.Closed && !v.ReviewCycle.Pending && !v.SizeGate.Pending && !v.ChecksGate.Pending &&
		v.ReviewCycle.RefusedHead == "" && !(s == lane.Parked && v.AfterState == store.AfterAsked) {
		out = append(out, ActSteer)
	}
	forPR := s != lane.Parked || v.ParkedReason == lane.ReasonFollow
	for _, c := range laneCmds {
		if !captainRule(s, c.ev) {
			continue
		}
		// Following needs a PR that hasn't merged, and answering resumes a
		// question. Resuming a lane parked on its PR follows it again, which
		// the follow button already offers.
		if c.ev == lane.Follow && (v.PRURL == "" || v.FollowEnd == "merged" || !forPR) ||
			c.ev == lane.Unfollow && !forPR ||
			c.ev == lane.Resume && (v.ParkedReason == lane.ReasonDecision || v.ParkedReason == lane.ReasonFollow) {
			continue
		}
		out = append(out, c.kind)
	}
	return out
}

func captainRule(s lane.State, ev lane.Event) bool {
	return slices.ContainsFunc(lane.Table, func(r lane.Rule) bool {
		return r.From == s && r.Event == ev && r.Actor == lane.Captain
	})
}

// ActForm is what a card's action form shows: the answers to pick from,
// the free text box, the primary button, the other buttons and, when the
// card offers discard, its typed confirm step. Worker says the picks are a
// worker's options in its own words.
type ActForm struct {
	Picks          []Pick
	Worker         bool
	Input          string // InputAnswer, InputSteer or ""
	Primary, Label string // the primary button's action and label, "" for none
	Buttons        []Button
	Discard        *Discard
}

// Pick is one answer to choose, by its place among the question's options
// from 1. The page sends the place, never the text. A worker's option shows
// its own words as the label, escaped, under a legend that says whose they
// are. By names who recommends it, "" for no one.
type Pick struct {
	N       int
	Label   string
	Checked bool
	By      string
}

// Button is one secondary action. Event is a redrive's dead event.
type Button struct {
	Kind, Label string
	Event       int64
}

// Discard is what discarding a lane deletes, as Release with force does.
type Discard struct{ Lane, Branch, Worktree string }

// Form is the card's action form, nil when the card offers nothing the
// page can send.
func (c Card) Form() *ActForm {
	if c.ReadOnly {
		return nil
	}
	f := &ActForm{Input: c.Input}
	for i, o := range c.Options {
		k := o.Action.Kind
		switch {
		case o.Action.Answer != "":
			p := Pick{N: i + 1, Label: sentence(o.Label.Kernel), Checked: c.Recommended(i)}
			if o.Label.Quote != "" {
				p.Label, f.Worker = visible(o.Label.Quote), true
			}
			switch {
			case c.Recommended(i) && c.RecBy == RecJudge:
				p.By = "judge's pick"
			case c.Recommended(i):
				p.By = "kernel rule's pick"
			case c.WorkerPick() == i+1:
				p.By = "worker's pick"
			}
			f.Picks = append(f.Picks, p)
		case c.Effect != 0 && (k == ActRedrive || k == ActMarkSent):
			// A stuck reply's answers, in full: the form carries its
			// event and effect.
			f.Buttons = append(f.Buttons, Button{Kind: k, Label: sentence(o.Label.Kernel)})
		case k == ActRedrive:
			f.Buttons = append(f.Buttons, Button{Kind: k, Label: "Redrive event " + strconv.FormatInt(o.Action.Event, 10),
				Event: o.Action.Event})
		case k == ActPostReview:
			f.Buttons = append(f.Buttons, Button{Kind: k, Label: sentence(o.Label.Kernel)})
		case k == ActDiscard && c.L != nil:
			f.Discard = &Discard{Lane: c.L.ID, Branch: c.L.Branch, Worktree: c.L.Worktree}
		case slices.ContainsFunc(laneCmds, func(c laneCmd) bool { return c.kind == k }):
			f.Buttons = append(f.Buttons, Button{Kind: k, Label: sentence(o.Label.Kernel)})
		}
	}
	switch {
	case len(f.Picks) > 0 || f.Input == InputAnswer:
		f.Primary, f.Label = ActAnswer, "Answer"
	case f.Input == InputSteer:
		f.Primary, f.Label = ActSteer, "Send note"
	}
	if f.Primary == "" && len(f.Buttons) == 0 && f.Discard == nil {
		return nil
	}
	return f
}

// guardsOff says why lane buttons are off because of the supervisor: the
// leader ak.db last recorded didn't say it checks the dashboard's guards,
// so a click could act on a lane that moved since the page rendered. ""
// when it did.
func guardsOff(q store.Q) (string, error) {
	v, known, err := store.LeaderBoard(q, store.DashGuardsMeta)
	if err != nil {
		return "", err
	}
	if n, err := strconv.Atoi(v); known && err == nil && n >= supervisor.DashGuardsVersion {
		return "", nil
	}
	return "The supervisor ak.db last recorded doesn't check the dashboard's guards, so a click could act on a " +
		"lane that moved since you looked. Start or restart ak supervise with this ak to turn them on.", nil
}

// ActOff is why lane buttons are off, "" when they're on.
func (v View) ActOff() string {
	switch {
	case !v.Send:
		return "This ak dash can't act on lanes."
	}
	return v.readOff()
}

// readOff is why the page can't act on what it read, "" when it can: the
// schema doesn't match, the read failed or hasn't happened, or the leader
// doesn't check the dashboard's guards.
func (v View) readOff() string {
	switch {
	case v.Schema != "":
		return v.Schema
	case v.Err != "":
		return v.Err
	case v.Snap == nil:
		return "ak dash hasn't read ak.db yet."
	}
	return v.Snap.Guards
}

// laneAction queues one lane command through Config.Send and answers 303
// to the event's status, so a reload never sends it again. The POST checks
// (Host, Origin, cookie and action secret) ran in ServeHTTP. A refusal
// before anything is queued answers 409 with the reason.
func (s *Server) laneAction(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Send == nil {
		http.Error(w, "Not sent: this ak dash can't act on lanes.", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxActionBody)
	if err := r.ParseForm(); err != nil {
		why := "Not sent: the page sent a form ak dash can't read."
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			why = fmt.Sprintf("Not sent: an action's form is at most %d KiB, and this one is longer. Shorten the text.",
				MaxActionBody>>10)
		}
		http.Error(w, why, http.StatusBadRequest)
		return
	}
	f := r.PostForm
	act := f.Get("kind")
	var err error
	kind, ok := pageKinds[act]
	if !ok {
		http.Error(w, "Not sent: unknown lane action.", http.StatusBadRequest)
		return
	}
	// A retry of an action whose reply was lost finds its event here, before
	// any refusal below could say it wasn't sent.
	laneID := f.Get("lane")
	if act == ActRedrive || act == ActMarkSent {
		laneID = "" // the event names its lane
	}
	switch id, err := s.queued(supervisor.DashDedupKey(kind, laneID, f.Get("nonce"))); {
	case err != nil:
		// Not a refusal: the action may have queued, so the page keeps its
		// nonce and a retry still finds the one event.
		http.Error(w, "Not sure it was sent: ak dash couldn't check ak.db for it. Try again.",
			http.StatusInternalServerError)
		return
	case id != 0:
		http.Redirect(w, r, "/events/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
		return
	}
	if why := s.view(&tabs[0], r).ActOff(); why != "" {
		refuse(w, "Not sent: lane buttons are off. "+why)
		return
	}
	var c supervisor.Command
	var bad bool
	num := func(name string) int64 {
		if f.Get(name) == "" {
			return 0
		}
		n, err := strconv.ParseInt(f.Get(name), 10, 64)
		bad = bad || err != nil || n < 0
		return n
	}
	c.AtMove, c.Decision, c.Event, c.Effect = num("at_move"), num("decision"), num("event"), num("effect")
	if bad {
		http.Error(w, "Not sent: at_move, decision, event and effect are numbers.", http.StatusBadRequest)
		return
	}
	text := f.Get("text")
	switch act {
	case ActAnswer:
		c.Answer = text
		if p := f.Get("pick"); p != "" {
			if c.Answer, err = s.option(laneID, c.Decision, p); err != nil {
				refuse(w, "Not sent: "+err.Error())
				return
			}
		}
	case ActSteer:
		c.Text = text
	case ActFollow:
		c.Follow = devlane.FollowOn
	case ActUnfollow:
		c.Follow = devlane.FollowOff
	case ActRedrive, ActMarkSent:
		c.AtMove = 0 // as redrive_lane sends it: the event names its lane
	case ActDiscard:
		if laneID == "" || f.Get("confirm") != laneID {
			refuse(w, "Not sent: type the lane id to discard it.")
			return
		}
	}
	id, _, err := s.cfg.Send(s.cfg.Now().Unix(), kind, laneID, f.Get("nonce"), c)
	if err != nil {
		refuse(w, "Not sent: "+err.Error())
		return
	}
	s.wakeRun()
	http.Redirect(w, r, "/events/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// queued is the event an action's dedup key already made, or 0 when
// there's none. It reads through the read handle, and through Config.Write
// when the read handle is gone or its read fails, as after readFailed. An
// error means neither could say, and the action may have queued.
func (s *Server) queued(key string) (int64, error) {
	const q = `SELECT id FROM events WHERE dedup_key = ?`
	var id int64
	if ro, _ := s.reader(); ro != nil {
		err := ro.DB.QueryRow(q, key).Scan(&id)
		if err == nil || errors.Is(err, sql.ErrNoRows) {
			return id, nil
		}
	}
	if s.cfg.Write == nil {
		return 0, errors.New("no write handle")
	}
	err := s.cfg.Write(func(tx *sql.Tx) error { return tx.QueryRow(q, key).Scan(&id) })
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// option is the text of option pick (from 1) of the lane's question
// decision.
func (s *Server) option(laneID string, decision int64, pick string) (string, error) {
	n, err := strconv.Atoi(pick)
	ro, _ := s.reader()
	if err != nil || ro == nil {
		return "", errors.New("ak dash couldn't read the question's options")
	}
	d, err := store.GetDecision(ro.DB, decision)
	switch {
	case errors.Is(err, store.ErrNotFound) || err == nil && d.LaneID != laneID:
		return "", fmt.Errorf("lane %s has no question %d", laneID, decision)
	case err != nil:
		return "", errors.New("ak dash couldn't read the question's options")
	case n < 1 || n > len(d.Options):
		return "", fmt.Errorf("question %d has no option %d", decision, n)
	}
	return d.Options[n-1], nil
}

// reader is the read handle and whether a supervisor runs. Run may close
// the handle meanwhile, and a read through it then fails.
func (s *Server) reader() (*store.Store, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live.ro, s.leader
}

func refuse(w http.ResponseWriter, why string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusConflict)
	fmt.Fprint(w, why)
}

// Event states, as the page's pending row shows them.
const (
	EvPending = "pending" // a supervisor runs and hasn't applied it yet
	EvQueued  = "queued"  // no supervisor runs
	EvApplied = "applied"
	EvIgnored = "ignored" // applied, and it changed nothing
	EvRefused = "refused"
	EvFailed  = "failed" // dead after its retries
)

// EventView is one dashboard event's status.
type EventView struct {
	ID    int64
	State string
	Text  Text
}

// Final says whether the event's state won't change.
func (e EventView) Final() bool { return e.State != EvPending && e.State != EvQueued }

func eventView(e *store.Event, leader bool) EventView {
	v := EventView{ID: e.ID}
	n := strconv.FormatInt(e.ID, 10)
	switch e.Status {
	case "done":
		// A reason can quote a question or answer, so it renders quoted.
		if why, ok := strings.CutPrefix(e.Result, "rejected:"); ok {
			v.State, v.Text = EvRefused, Text{Kernel: "Not done. The supervisor refused event " + n + ".",
				Quote: strings.TrimSpace(why), Who: ByUnknown}
		} else if why, ok := strings.CutPrefix(e.Result, "ignored:"); ok {
			v.State, v.Text = EvIgnored, Text{Kernel: "Event " + n + " changed nothing.",
				Quote: strings.TrimSpace(why), Who: ByUnknown}
		} else if e.Type == "captain."+supervisor.CmdSubmit {
			v.State, v.Text = EvApplied, kernel("Done. Event "+n+" queued lane "+e.LaneID+".")
		} else {
			v.State, v.Text = EvApplied, kernel("Done. The supervisor applied event "+n+".")
		}
	case "dead":
		v.State, v.Text = EvFailed, Text{Kernel: "Event " + n + " failed after its retries.", Quote: e.LastError,
			Who: ByError}
	default:
		if leader {
			v.State, v.Text = EvPending, kernel("Sent as event "+n+". Waiting for the supervisor to apply it.")
		} else {
			v.State, v.Text = EvQueued, kernel("Queued as event "+n+". No supervisor runs, so it applies when one starts.")
		}
	}
	return v
}

// event shows a dashboard event's status: /events/<id>, where a lane
// action's POST lands. It shows only the dashboard's own events.
func (s *Server) event(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/events/"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	ro, leader := s.reader()
	if ro == nil {
		http.Error(w, "ak dash hasn't opened ak.db yet", http.StatusServiceUnavailable)
		return
	}
	e, err := store.GetEvent(ro.DB, id)
	switch {
	case errors.Is(err, store.ErrNotFound) || err == nil && e.Source != supervisor.SourceDash:
		http.NotFound(w, r)
		return
	case err != nil:
		http.Error(w, "ak dash couldn't read the event", http.StatusServiceUnavailable)
		return
	}
	s.render(w, "event", eventView(e, leader))
}
