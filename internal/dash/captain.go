package dash

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// The Captain tab: where the user works through what needs them one card
// at a time, and tells workers what to do. It reads the same snapshot as
// the other tabs and acts only through POST /lanes/act.

// RecentFromHere is how many of the dashboard's own events the tab lists.
const RecentFromHere = 20

// QuietNote is how long a running worker can go without a progress note
// before the tab suggests asking where it is.
const QuietNote = 14 * 60 // seconds

// tellStates are the states of the lanes a note can reach, in the order
// the Tell a worker queue lists them.
var tellStates = []lane.State{lane.Running, lane.Verifying, lane.Following}

// captainRead is what the Captain tab reads beside the other tabs' snapshot.
type captainRead struct {
	Progress map[string]Progress // each live lane's newest progress note in its current run
	Moved    map[string][2]int64 // each live lane's last move and when it entered its state
	Steered  map[string]int64    // each live lane's newest note from the dashboard, by event id
	Recent   []store.Event       // the dashboard's own events, newest first
	Session  *store.CaptainSession
	Repos    []string // the registered repos' names, for the New task form
}

// Progress is a worker's newest progress note and when it sent it.
type Progress struct {
	At   int64
	Note string
}

func readCaptain(q store.Q, views []supervisor.LaneView) (captainRead, error) {
	c := captainRead{Progress: map[string]Progress{}, Moved: map[string][2]int64{}, Steered: map[string]int64{}}
	for i := range views {
		v := &views[i]
		if !slices.Contains(tellStates, lane.State(v.State)) {
			continue
		}
		move, at, err := store.LastMoveAt(q, v.ID)
		if err != nil {
			return c, err
		}
		c.Moved[v.ID] = [2]int64{move, at}
		steers, err := store.EventsKeyed(q, supervisor.DashDedupKey(supervisor.CmdSteer, v.ID, ""), 1)
		if err != nil {
			return c, err
		}
		if len(steers) > 0 {
			c.Steered[v.ID] = steers[0].ID
		}
		if v.Run == nil {
			continue
		}
		// Only the current run's note counts: after a retry or resume an
		// earlier run's note would make a run that just started look quiet.
		var p Progress
		err = q.QueryRow(`SELECT at, detail FROM audit WHERE lane_id = ? AND run_id = ? AND actor = ? AND action = ?
			ORDER BY id DESC LIMIT 1`, v.ID, v.Run.ID, string(lane.Worker), string(lane.Progress)).Scan(&p.At, &p.Note)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return c, err
		default:
			c.Progress[v.ID] = p
		}
	}
	evs, err := store.EventsKeyed(q, supervisor.SourceDash+":", RecentFromHere)
	if err != nil {
		return c, err
	}
	for _, e := range evs {
		if e.Source == supervisor.SourceDash {
			c.Recent = append(c.Recent, e)
		}
	}
	if c.Session, err = store.LatestCaptainSession(q); err != nil {
		return c, err
	}
	repos, err := store.ListRepos(q)
	for _, r := range repos {
		c.Repos = append(c.Repos, r.Name)
	}
	return c, err
}

// CaptainView is what the Captain tab shows.
type CaptainView struct {
	Needs  []CapCard // what needs you, most urgent first
	Tell   []CapCard // the live lanes a note can reach
	Flight []CapCard // the same lanes, as folded cards
	Recent []RecentRow
	// Elsewhere counts the Decisions cards this tab leaves to that tab:
	// notes to review, side findings and items whose actions stay in chat.
	Elsewhere int
	Seen      *store.CaptainSession // the newest captain session, nil for none
	Repos     []string              // the New task form's repos, by registered name
}

// CapCard is one card of a Captain queue. Its form carries the same guards
// as a Decisions card's.
type CapCard struct {
	Card
	Deck string // "needs" or "tell"
	// Version is what a skip remembers: the question's id, or the lane's
	// last move, and for a Tell card its newest note from here too, so a
	// card comes back once its note is sent.
	Version            string
	ChipName, ChipTone string
	Choices            []Choice
	Own                bool   // a "Write your own" choice with a text box
	Input              string // InputAnswer or InputSteer when the card takes text
	// Primary is the card's one primary button: an action, or PrimaryURL
	// for a PR to open.
	Primary, Label, PrimaryURL string
	Buttons                    []Button // the secondary actions, as plain text buttons
	Last                       *Progress
}

// Choice is one radio on a card: an answer by its place among the
// question's options (N from 1), or one of the kernel's fixed notes
// (Note). By names who recommends it, "" for no one.
type Choice struct {
	N     int
	Label string
	Note  string
	By    string
}

// Waited is the kind line's age: how long the card has waited.
func (c CapCard) Waited() string {
	if c.Deck == "tell" {
		return c.AgeWordState() + " "
	}
	return "waiting "
}

// Captain builds the tab from the snapshot. leader says whether a
// supervisor runs, for the status of the page's own events.
func (s *Snapshot) Captain(leader bool) CaptainView {
	cv := CaptainView{Seen: s.Cap.Session, Repos: s.Cap.Repos}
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
	for _, d := range s.Decisions {
		c, ok := needsCard(Card{Decision: d, L: lanes[d.Lane], Ev: events[d.Key], Workspace: s.workspaceOf(lanes[d.Lane]), now: s.Now})
		if !ok {
			cv.Elsewhere++
			continue
		}
		cv.Needs = append(cv.Needs, c)
	}
	for _, st := range tellStates {
		for i := range s.Lanes {
			v := &s.Lanes[i]
			if lane.State(v.State) != st || reviewOrJudge(v) {
				continue
			}
			c := s.tellCard(v)
			cv.Flight = append(cv.Flight, c)
			if slices.Contains(buttons(v), ActSteer) {
				cv.Tell = append(cv.Tell, c)
			}
		}
	}
	for i := range s.Cap.Recent {
		cv.Recent = append(cv.Recent, recentRow(&s.Cap.Recent[i], s.Now, leader))
	}
	return cv
}

// needsCard turns a Decisions card into a Needs you card, or reports false
// when the card has nothing this tab sends: notes to review and items whose
// actions stay in chat. A dead event's card stays on Decisions too, since
// its action is a redrive, which stays there and on the lane page, as
// discard does, with their confirm steps.
func needsCard(c Card) (CapCard, bool) {
	v := c.DecisionID
	if v == 0 {
		v = c.AtMove
	}
	cc := CapCard{Card: c, Deck: "needs", Version: strconv.FormatInt(v, 10), ChipName: c.Chip(), ChipTone: c.Tone()}
	if c.Kind == supervisor.AttnMergeReady && c.PR() != "" {
		cc.PrimaryURL, cc.Label = c.PR(), "Open "+c.PRName()
		return cc, true
	}
	f := c.Form()
	if f == nil || c.Kind == supervisor.AttnDead {
		return cc, false
	}
	for _, p := range f.Picks {
		ch := Choice{N: p.N, Label: p.Label}
		switch {
		case c.Recommended(p.N-1) && c.RecBy == RecJudge:
			ch.By = "judge's pick"
		case c.Recommended(p.N - 1):
			ch.By = "kernel rule's pick"
		case c.WorkerPick() == p.N:
			ch.By = "worker's pick"
		}
		cc.Choices = append(cc.Choices, ch)
	}
	cc.Input, cc.Own = f.Input, f.Input != ""
	cc.Primary, cc.Label = f.Primary, f.Label
	for _, b := range f.Buttons {
		b.Label = sentenceCase(b.Label)
		if cc.Primary == "" {
			cc.Primary, cc.Label = b.Kind, b.Label
			continue
		}
		cc.Buttons = append(cc.Buttons, b)
	}
	return cc, cc.Primary != ""
}

// tellCard is a live lane's Tell a worker card: the kernel's fixed notes
// for its state, the one a rule on stored facts suggests, and the lane's
// other buttons.
func (s *Snapshot) tellCard(v *supervisor.LaneView) CapCard {
	m := s.Cap.Moved[v.ID]
	c := CapCard{Card: Card{Decision: Decision{Key: "tell:" + v.ID, Lane: v.ID, AtMove: m[0], Since: m[1], Rec: -1},
		L: v, Workspace: s.workspaceOf(v), now: s.Now}, Deck: "tell", Version: strconv.FormatInt(m[0], 10), Input: InputSteer, Own: true,
		Primary: ActSteer, Label: "Send"}
	if c.Since == 0 {
		c.Since = v.UpdatedAt
	}
	if n := s.Cap.Steered[v.ID]; n != 0 {
		c.Version += "." + strconv.FormatInt(n, 10)
	}
	if p, ok := s.Cap.Progress[v.ID]; ok {
		c.Last = &p
	}
	c.ChipName, c.ChipTone = tellChip(v)
	suggest := quiet(v, c.Last, s.Now)
	for i, n := range tellNotes[lane.State(v.State)] {
		ch := Choice{N: i + 1, Label: n, Note: n}
		if i == 0 && suggest {
			ch.By = "suggested"
		}
		c.Choices = append(c.Choices, ch)
	}
	for _, k := range buttons(v) {
		i := slices.IndexFunc(laneCmds, func(c laneCmd) bool { return c.kind == k })
		if i < 0 || k == ActDiscard {
			continue
		}
		c.Buttons = append(c.Buttons, Button{Kind: k, Label: sentenceCase(laneCmds[i].label)})
	}
	return c
}

// tellNotes are the Tell a worker notes for each state, in the kernel's words.
// A note's text is what the steer sends.
var tellNotes = map[lane.State][]string{
	lane.Running: {
		"Say where you are, then keep going.",
		"Wrap up what you have and deliver it.",
		"Stop and ask me before you go further.",
	},
	lane.Following: {
		"Answer the open review comments on the PR.",
		"Rebase onto the base branch and push.",
	},
}

// quiet is the one rule that suggests a note: a running worker that has
// sent no progress note for QuietNote, counted from its run's start when
// its current run sent none.
func quiet(v *supervisor.LaneView, last *Progress, now int64) bool {
	if lane.State(v.State) != lane.Running {
		return false
	}
	since := int64(0)
	switch {
	case last != nil:
		since = last.At
	case v.Run != nil:
		since = v.Run.StartedAt
	}
	return since > 0 && now-since >= QuietNote
}

// tellChip is a live lane's chip and tone: blue running, teal checks,
// violet an open PR.
func tellChip(v *supervisor.LaneView) (string, string) {
	switch lane.State(v.State) {
	case lane.Running:
		return "Running", "blue"
	case lane.Verifying:
		return "Checks", "teal"
	}
	return "PR open", "violet"
}

// Reach says what a note does to a lane in its state, when that isn't
// "the worker reads it".
func (c CapCard) Reach() string {
	switch lane.State(c.L.State) {
	case lane.Verifying:
		return "a note reaches the worker only if checks send it back"
	case lane.Following:
		return "a note sends the worker back to the PR with it"
	}
	return ""
}

// sentenceCase capitalises s with no full stop, for a button.
func sentenceCase(s string) string { return strings.TrimSuffix(sentence(s), ".") }

// RecentRow is one of the dashboard's own events: what it asked, and its
// status as the event page shows it.
type RecentRow struct {
	What string
	At   int64
	Ev   EventView
	now  int64
}

// Ago is how long ago the event was sent.
func (r RecentRow) Ago() string { return ago(r.now, r.At) }

// verbs say what each dashboard command asked, before the lane's id.
var verbs = map[string]string{
	supervisor.CmdAnswer: "Answered", supervisor.CmdSteer: "Sent a note to", supervisor.CmdPause: "Paused",
	supervisor.CmdResume: "Resumed", supervisor.CmdCancel: "Cancelled", supervisor.CmdRetry: "Retried",
	supervisor.CmdDiscard: "Discarded", supervisor.CmdRedrive: "Redrove event", supervisor.CmdSubmit: "Started lane",
}

func recentRow(e *store.Event, now int64, leader bool) RecentRow {
	kind := strings.TrimPrefix(e.Type, "captain.")
	var c supervisor.Command
	_ = json.Unmarshal(e.Payload, &c) // a bad payload reads as an empty command
	what, ok := verbs[kind]
	switch {
	case kind == supervisor.CmdFollow && c.Follow == devlane.FollowOff:
		what = "Stopped following the PR of"
	case kind == supervisor.CmdFollow:
		what = "Followed the PR of"
	case !ok:
		what = "Sent " + kind + " to"
	}
	subject := e.LaneID
	if kind == supervisor.CmdRedrive {
		subject = strconv.FormatInt(c.Event, 10)
	}
	return RecentRow{What: what + " " + subject, At: e.CreatedAt, Ev: eventView(e, leader), now: now}
}

// FlightIcon is an In flight card's icon: play running, shield checks, the
// PR mark following.
func (c CapCard) FlightIcon() string {
	switch lane.State(c.L.State) {
	case lane.Running:
		return "play"
	case lane.Verifying:
		return "shield"
	}
	return "pr"
}
