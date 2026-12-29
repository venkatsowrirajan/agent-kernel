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

// What the Captain tab brought to Decisions: the Captain-style answer
// form, Running now with a note for each live lane, and Sent from here. It
// reads the same snapshot as the other tabs and acts only through POST
// /lanes/act.

// RecentFromHere is how many of the dashboard's own events Sent from here
// lists.
const RecentFromHere = 20

// QuietNote is how long a running worker can go without a progress note
// before Running now suggests asking where it is.
const QuietNote = 14 * 60 // seconds

// tellStates are the states of the lanes Running now lists, in its order.
var tellStates = []lane.State{lane.Running, lane.Verifying, lane.Following}

// captainRead is what Decisions reads for Running now, Sent from here and
// the header beside the cards' snapshot.
type captainRead struct {
	Progress map[string]Progress // each live lane's newest progress note in its current run
	Moved    map[string][2]int64 // each live lane's last move and when it entered its state
	Recent   []store.Event       // the dashboard's own events, newest first
	Repos    []TaskRepo          // the registered repos, for the New task form
}

// TaskRepo is a repo the New task form offers. Origin is its origin's key,
// such as github.com/acme/app, which the form's preview line checks a PR
// link against.
type TaskRepo struct{ Name, Origin string }

// Progress is a worker's newest progress note and when it sent it.
type Progress struct {
	At   int64
	Note string
}

func readCaptain(q store.Q, views []supervisor.LaneView) (captainRead, error) {
	c := captainRead{Progress: map[string]Progress{}, Moved: map[string][2]int64{}}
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
	repos, err := store.ListRepos(q)
	for _, r := range repos {
		c.Repos = append(c.Repos, TaskRepo{r.Name, store.MemoryOriginKey(r.Origin, r.Path)})
	}
	return c, err
}

// CaptainView is what Decisions shows beside its cards.
type CaptainView struct {
	Running []CapCard // the live lanes, a Tell form on those a note can reach
	Recent  []RecentRow
	Repos   []TaskRepo // the New task form's repos
	// Workspace is the workspace filter on, the one a New task goes in,
	// "" for the repo's home.
	Workspace string
}

// CapCard is a card's answer form as the Captain tab drew it: the choices
// in full, "Write your own", one primary button and quiet secondary ones.
// Its form carries the same guards as a Decisions card's.
type CapCard struct {
	Card
	ChipName, ChipTone string // a Running now card's chip, from tellChip
	Choices            []Choice
	Own                bool     // a "Write your own" choice with a text box
	Worker             bool     // the choices are a worker's options, in its words
	Input              string   // InputAnswer or InputSteer when the card takes text
	Primary, Label     string   // the card's one primary button
	Buttons            []Button // the secondary actions, as plain text buttons
	Discard            *Discard // the lane's Discard step, nil when it has none
	Later              bool     // whether Later can move the card to its section's end
	Last               *Progress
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

// Captain builds Running now and Sent from here from the snapshot. leader
// says whether a supervisor runs, for the status of the page's own events.
func (s *Snapshot) Captain(leader bool) CaptainView {
	cv := CaptainView{Repos: s.Cap.Repos}
	for _, st := range tellStates {
		for i := range s.Lanes {
			v := &s.Lanes[i]
			if lane.State(v.State) != st || reviewOrJudge(v) {
				continue
			}
			c := s.tellCard(v)
			if !slices.Contains(buttons(v), ActSteer) {
				c.Primary = "" // no note reaches it, so no form
			}
			cv.Running = append(cv.Running, c)
		}
	}
	for i := range s.Cap.Recent {
		cv.Recent = append(cv.Recent, recentRow(&s.Cap.Recent[i], s.Now, leader))
	}
	return cv
}

// Cap is the card's answer form in the Captain tab's shape, or nil when
// the card keeps the Decisions form: a PR ready to merge, whose action is
// the Open PR button, notes to review, items whose actions stay in chat,
// and a dead event, whose redrive has its own confirm step.
func (c Card) Cap() *CapCard {
	cc, ok := needsCard(c)
	if !ok {
		return nil
	}
	return &cc
}

// needsCard turns a Decisions card into a Captain-style card, or reports
// false when it has nothing that form sends, or when it is a merge card,
// whose facts and kernel-won't-merge line only the Decisions body shows.
func needsCard(c Card) (CapCard, bool) {
	cc := CapCard{Card: c, Later: true}
	f := c.Form()
	if f == nil || c.Kind == supervisor.AttnDead || c.Kind == supervisor.AttnMergeReady {
		return cc, false
	}
	for _, p := range f.Picks {
		cc.Choices = append(cc.Choices, Choice{N: p.N, Label: p.Label, By: p.By})
	}
	cc.Worker, cc.Discard = f.Worker, f.Discard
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

// Version is what Later remembers a card by: its question's id, or its
// lane's last move, so a card whose item changed comes back to its place.
func (c Card) Version() string {
	v := c.DecisionID
	if v == 0 {
		v = c.AtMove
	}
	return strconv.FormatInt(v, 10)
}

// Ask is a worker question's one-line ask: its first line, and whether
// the question says more than that.
type Ask struct {
	Line string
	More bool
}

// Ask is the card's one-line ask, the first line of a worker's question,
// or the zero Ask for any other card.
func (c Card) Ask() Ask {
	if c.Kind != supervisor.AttnQuestion || c.Question.Who != ByWorker {
		return Ask{}
	}
	q := strings.TrimSpace(c.Question.Quote)
	line, rest, _ := strings.Cut(q, "\n")
	return Ask{Line: strings.TrimSpace(line), More: strings.TrimSpace(rest) != ""}
}

// tellCard is a live lane's Running now card: the kernel's fixed notes
// for its state, the one a rule on stored facts suggests, and the lane's
// other buttons.
func (s *Snapshot) tellCard(v *supervisor.LaneView) CapCard {
	m := s.Cap.Moved[v.ID]
	c := CapCard{Card: Card{Decision: Decision{Key: "tell:" + v.ID, Lane: v.ID, AtMove: m[0], Since: m[1], Rec: -1},
		L: v, Workspace: s.workspaceOf(v), now: s.Now}, Input: InputSteer, Own: true, Primary: ActSteer, Label: "Send"}
	if c.Since == 0 {
		c.Since = v.UpdatedAt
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

// tellNotes are the Running now notes for each state, in the kernel's words.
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

// FlightIcon is a Running now card's icon: play running, shield checks, the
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
