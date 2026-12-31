package dash

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// The Lanes board's columns.
const (
	ColBlocked = "blocked"
	ColRunning = "running"
	ColChecks  = "checks"
	ColReview  = "review"
	ColQueued  = "queued"
	ColPR      = "propen"
	ColStopped = "stopped"
	ColMerged  = "merged"
)

// boardCols are the columns in reading order, which is the phone's: what
// needs you comes first. Wider screens wrap them into a grid in the same
// order. Each has a tone, an icon and a line for when it's empty.
var boardCols = []boardCol{
	{ColBlocked, "Blocked on you", "red", "alert", "Nothing waits on you. Nice."},
	{ColRunning, "Running", "blue", "play", "No lane is running right now."},
	{ColChecks, "Checks", "teal", "shield", "Nothing in checks right now."},
	{ColReview, "Review", "purple", "eye", "Nothing in review right now."},
	{ColQueued, "Queued", "grey", "clock", "The queue is empty."},
	{ColPR, "PR open", "violet", "pr", "No PR open right now."},
	{ColStopped, "Stopped by you / cleanup", "grey", "pause", "Nothing stopped, nothing to clean up."},
	{ColMerged, "Merged", "green", "spark", "Nothing merged lately."},
}

// MergedShown is how many merged lanes the Merged column keeps, newest
// first. Older ones go to the folded list.
const MergedShown = 20

// boardCol is one board column's fixed facts.
type boardCol struct{ Key, Name, Tone, Icon, Empty string }

// LandedWindow is how long after a merged lane closes the board's Landed
// note names it.
const LandedWindow = 24 * 3600

// Board is the Lanes tab.
type Board struct {
	Columns       []Column
	Folded        []LaneCard // closed and done lanes no column takes, newest first
	Repos, Agents []string   // the filter chips
	Repo, Agent   string     // the filters on, "" for all
	// Workspace is the workspace filter on, "" for all, and Workspaces
	// whether a named workspace exists, so the filter shows.
	Workspace  string
	Workspaces bool
	// Landed is the merged lane that closed last, within LandedWindow, or nil.
	Landed *Landed
}

// Landed is the board's note for the newest merge. The kernel stores no
// merge time, so At is when it saw the lane close.
type Landed struct {
	Card LaneCard
	At   int64
}

// Column is one stage of the board.
type Column struct {
	boardCol
	Cards []LaneCard
	// Scheduled are the active and paused schedules, under the Queued
	// column's cards. The dash only shows them: it has no schedule actions.
	Scheduled []ScheduleRow
}

// ScheduleRow is one line of the Scheduled list: "digest", "daily 08:00",
// "next Fri 1 Jan 08:00 PST" or "paused".
type ScheduleRow struct{ Name, Spec, Upcoming string }

// scheduleRows are the snapshot's schedules in repo, or every repo's for "".
func scheduleRows(snap *Snapshot, repo string) []ScheduleRow {
	var rows []ScheduleRow
	for _, s := range snap.Schedules {
		if repo != "" && s.Repo != repo {
			continue
		}
		r := ScheduleRow{Name: s.Name, Spec: s.Spec, Upcoming: s.Upcoming()}
		if r.Name == "" {
			r.Name = fmt.Sprintf("schedule %d", s.ID)
		}
		rows = append(rows, r)
	}
	return rows
}

// Hello is the line under the title: how many lanes the board shows, how
// many the kernel or a worker moves, and how many owe you their next move.
// A lane waiting on the forge counts as neither.
func (b *Board) Hello() string {
	var n, moving, you int
	for _, col := range b.Columns {
		n += len(col.Cards)
		for _, c := range col.Cards {
			switch c.Owe.Who {
			case OwesKernel, OwesWorker:
				moving++
			case OwesYou:
				you++
			}
		}
	}
	if n == 0 {
		return "No lanes on the board."
	}
	s := fmt.Sprintf("%d lanes, %d of them moving.", n, moving)
	if n == 1 {
		s = fmt.Sprintf("1 lane, %d of them moving.", moving)
	}
	switch you {
	case 0:
		return s + " Nothing needs you."
	case 1:
		return s + " 1 needs you."
	}
	return fmt.Sprintf("%s %d need you.", s, you)
}

// FilterName names the filters on, for the button that opens them.
func (b *Board) FilterName() string {
	repo, agent := "All repos", "All agents"
	if b.Repo != "" {
		repo = b.Repo
	}
	if b.Agent != "" {
		agent = b.Agent
	}
	if !b.Workspaces {
		return repo + " · " + agent
	}
	return cmp.Or(b.Workspace, "All workspaces") + " · " + repo + " · " + agent
}

// LaneCard is one lane on the board and the head of its page.
type LaneCard struct {
	V      *supervisor.LaneView
	Col    string // "" in the folded list
	Age    string // "running 24m"
	Frozen bool   // the age stopped at the last tick, since no supervisor runs
	Agent  string
	Owe    Owe
	PR     *PRRead
	Badge  *Badge
	Serves []*supervisor.LaneView // the review and judge lanes working for it
	Ready  bool                   // a merge recommendation waits on you
	// Workspace names the lane's workspace, "" while default is the only
	// one.
	Workspace string
}

// Idle is whether the lane's worker sits idle at its prompt.
func (c LaneCard) Idle() bool {
	return c.V.State == string(lane.Running) && c.V.Run != nil && c.V.Run.Busy == adapter.HookIdle
}

// Warn is whether the card's face carries the amber dot: an idle worker or
// a failed PR read.
func (c LaneCard) Warn() bool { return c.Idle() || c.PR != nil && c.PR.Failed }

// colOf is the card's column, -1 in the folded list.
func (c LaneCard) colOf() int {
	return slices.IndexFunc(boardCols, func(col boardCol) bool { return col.Key == c.Col })
}

// Tone is the card's colour: its column's, amber when it warns, and green
// for an open PR that waits on your merge. Red, which only Blocked on you
// has, wins.
func (c LaneCard) Tone() string {
	i := c.colOf()
	switch {
	case i < 0:
		return "grey"
	case c.Col == ColBlocked:
		return "red"
	case c.Warn():
		return "amber"
	case c.Col == ColPR && c.Ready:
		return "green"
	}
	return boardCols[i].Tone
}

// Icon is the card's tile icon, by its column and what holds it there.
func (c LaneCard) Icon() string {
	s := lane.State(c.V.State)
	switch c.Col {
	case ColBlocked:
		switch {
		case c.Owe.Why == "open question":
			return "help"
		case strings.HasPrefix(c.Owe.Why, "dead event"):
			return "bolt"
		}
	case ColRunning:
		switch {
		case c.Idle():
			return "pause"
		case c.V.Run != nil && strings.HasPrefix(c.Owe.Why, "declared wait"):
			return "clock"
		}
	case ColPR:
		if c.Ready {
			return "merge"
		}
	case ColStopped:
		switch s {
		case lane.Failed, lane.Cancelled:
			return "x"
		case lane.Done:
			return "check"
		}
	}
	if i := c.colOf(); i >= 0 {
		return boardCols[i].Icon
	}
	return "check"
}

// Stage is how far along queued (1), running, checks, review, PR open and
// merged (6) the lane got, for its progress bar. A blocked or stopped lane
// shows the stage its state is at.
func (c LaneCard) Stage() int {
	v := c.V
	pr := ""
	if c.PR != nil {
		pr = c.PR.State
	}
	switch lane.State(v.State) {
	case lane.Queued:
		return 1
	case lane.Running:
		return 2
	case lane.Parked:
		switch {
		case c.Col == ColReview: // the judge holds its question
			return 4
		case v.ParkedReason == lane.ReasonFollow: // the kernel stopped acting on its PR
			return 5
		case v.VerifyAttempts > 0:
			return 3
		}
		return 2
	case lane.Verifying:
		if v.VerifyStep == "review" || v.VerifyStep == "judge" {
			return 4
		}
		return 3
	case lane.Following:
		return 5
	case lane.Failed, lane.Cancelled:
		if v.VerifyAttempts > 0 {
			return 3
		}
		return 2
	}
	switch { // done or closed
	case v.FollowEnd == "merged" || pr == "MERGED":
		return 6
	case pr == "OPEN":
		return 5
	}
	return 4
}

// Chip is who owes the lane's next move, for the face's status chip.
func (c LaneCard) Chip() string { return c.Owe.Who }

// Status is the face's status line: why the lane waits on whoever the
// chip names, or that its PR read failed. A blocked card keeps its reason,
// since its red tone wins over the failed read's amber.
func (c LaneCard) Status() string {
	if c.PR != nil && c.PR.Failed && c.Col != ColBlocked {
		return "PR read failed " + c.PR.Age + " ago"
	}
	return c.Owe.Why
}

// PRLink is the lane's PR address, only when the kernel stored an https:// URL.
func (c LaneCard) PRLink() string {
	if !strings.HasPrefix(c.V.PRURL, "https://") {
		return ""
	}
	return c.V.PRURL
}

// PRName is "PR #12", or "PR" when the URL doesn't end in a number.
func (c LaneCard) PRName() string {
	n := path.Base(c.V.PRURL)
	if c.V.PRURL == "" || n == "" || strings.Trim(n, "0123456789") != "" {
		return "PR"
	}
	return "PR #" + n
}

// PRRead is a lane's latest PR read.
type PRRead struct {
	State  string // OPEN, MERGED or CLOSED, "" before a good read
	Age    string // since the read, or since the last try when it failed
	Failed bool
}

// Badge links a lane's decision cards. Key is the first card's anchor.
type Badge struct {
	Key      string
	N        int
	Blocking bool
}

// lanePR decodes a lane's PR record.
func lanePR(f *store.ForgePR, now int64) *PRRead {
	if f == nil {
		return nil
	}
	var st devlane.PRStatus
	r := &PRRead{Age: ago(now, f.ReadAt)}
	if f.Status != "" && json.Unmarshal([]byte(f.Status), &st) == nil {
		r.State = st.State
	}
	if f.LastError != "" && f.PolledAt > f.ReadAt {
		r.Failed, r.Age = true, ago(now, f.PolledAt)
	}
	return r
}

// columnOf places a lane, first match wins. "" is the folded list.
func columnOf(v *supervisor.LaneView, prState string, blocking bool, now int64) string {
	s := lane.State(v.State)
	held := len(v.Questions) > 0 && v.Questions[0].HeldUntil > now
	switch {
	case blocking:
		return ColBlocked
	case (s == lane.Done || s == lane.Closed) && (v.FollowEnd == "merged" || prState == "MERGED"):
		return ColMerged
	case s == lane.Parked && v.ParkedReason == lane.ReasonPaused, s == lane.Cancelled, s == lane.Failed:
		return ColStopped
	case s == lane.Following, s == lane.Done && prState == "OPEN":
		return ColPR
	case s == lane.Verifying && (v.VerifyStep == "review" || v.VerifyStep == "judge"), s == lane.Parked && held:
		return ColReview
	case s == lane.Verifying:
		return ColChecks
	case s == lane.Running:
		return ColRunning
	case s == lane.Queued:
		return ColQueued
	case s == lane.Done && v.WorktreeState == "present":
		return ColStopped
	}
	return ""
}

// ageWord is the state name a card's age carries.
func ageWord(v *supervisor.LaneView) string {
	switch {
	case v.State == string(lane.Parked) && v.ParkedReason == lane.ReasonPaused:
		return "paused"
	case v.State == string(lane.Verifying) && (v.VerifyStep == "review" || v.VerifyStep == "judge"):
		return "in review"
	}
	return v.State
}

// oweFacts reads what Owes needs about lane v from the snapshot, and the
// badge to its decision cards. served are the review and judge lanes working
// for it, whose cards count toward its own.
func (snap *Snapshot) oweFacts(v *supervisor.LaneView, served []*supervisor.LaneView, leaderUp bool) (OweFacts, *Badge) {
	f := OweFacts{Items: snap.Items, LeaderUp: leaderUp, Now: snap.Now}
	if pr := lanePR(snap.PRs[v.ID], snap.Now); pr != nil {
		f.PRState = pr.State
	}
	ids := []string{v.ID}
	for _, r := range served {
		ids = append(ids, r.ID)
	}
	var b *Badge
	for _, d := range snap.Decisions {
		if !slices.Contains(ids, d.Lane) {
			continue
		}
		if b == nil {
			b = &Badge{Key: d.Key}
		}
		b.N++
		kind := Card{Decision: d, now: snap.Now}.KindName()
		if d.Group == GroupBlocking && f.Blocking == "" {
			b.Key, b.Blocking, f.Blocking = d.Key, true, kind
		}
		if d.Kind == supervisor.AttnMergeReady && d.Lane == v.ID {
			f.Merge = kind
		}
	}
	return f, b
}

// owe is who owes lane v's next move, as its board card says.
func (snap *Snapshot) owe(v *supervisor.LaneView, leaderUp bool) Owe {
	f, _ := snap.oweFacts(v, nil, leaderUp)
	return Owes(v, f)
}

// laneCard makes one lane's card from the snapshot. served are the review
// and judge lanes working for it, whose cards count toward its own, since
// they have no card of their own on the board.
func laneCard(snap *Snapshot, v *supervisor.LaneView, served []*supervisor.LaneView, leaderUp bool) LaneCard {
	c := LaneCard{V: v, Agent: v.Harness, PR: lanePR(snap.PRs[v.ID], snap.Now), Workspace: snap.workspaceOf(v)}
	if c.Agent == "" {
		c.Agent = "default agent"
	}
	for _, r := range served {
		if r.State != string(lane.Closed) {
			c.Serves = append(c.Serves, r)
		}
	}
	f, badge := snap.oweFacts(v, served, leaderUp)
	c.Badge, c.Ready = badge, f.Merge != ""
	c.Col = columnOf(v, f.PRState, f.Blocking != "", snap.Now)
	c.Owe = Owes(v, f)
	end := snap.Now
	if s := lane.State(v.State); !leaderUp && (s == lane.Running || s == lane.Verifying) && snap.Heartbeat != nil {
		end, c.Frozen = snap.Heartbeat.LastTick, true
	}
	c.Age = ageWord(v) + " " + ago(end, v.UpdatedAt)
	return c
}

// board lays the snapshot's lanes out, filtered by repo and agent.
func board(snap *Snapshot, leaderUp bool, repo, agent string) Board {
	b := Board{Repo: repo, Agent: agent, Workspaces: snap.Workspaces != nil}
	cols := map[string]*Column{}
	for _, c := range boardCols {
		b.Columns = append(b.Columns, Column{boardCol: c})
	}
	for i := range b.Columns {
		cols[b.Columns[i].Key] = &b.Columns[i]
	}
	cols[ColQueued].Scheduled = scheduleRows(snap, repo)
	var cards []LaneCard
	serving := map[string][]*supervisor.LaneView{}
	for i := range snap.Lanes {
		if of := snap.Lanes[i].ReviewOf + snap.Lanes[i].JudgeOf; of != "" {
			serving[of] = append(serving[of], &snap.Lanes[i])
		}
	}
	for i := range snap.Lanes {
		v := &snap.Lanes[i]
		if v.ReviewOf+v.JudgeOf != "" {
			continue // shown inside the card it serves
		}
		c := laneCard(snap, v, serving[v.ID], leaderUp)
		if !slices.Contains(b.Repos, v.Repo) {
			b.Repos = append(b.Repos, v.Repo)
		}
		if !slices.Contains(b.Agents, c.Agent) {
			b.Agents = append(b.Agents, c.Agent)
		}
		if repo != "" && v.Repo != repo || agent != "" && c.Agent != agent {
			continue
		}
		cards = append(cards, c)
	}
	sort.Strings(b.Repos)
	sort.Strings(b.Agents)
	sort.SliceStable(cards, func(i, j int) bool { return cards[i].V.UpdatedAt > cards[j].V.UpdatedAt })
	for _, c := range cards {
		col := cols[c.Col]
		if col == nil || c.Col == ColMerged && len(col.Cards) == MergedShown {
			c.Col = ""
			b.Folded = append(b.Folded, c)
			continue
		}
		col.Cards = append(col.Cards, c)
		if at := snap.Closed[c.V.ID]; c.Col == ColMerged && at >= snap.Now-LandedWindow && (b.Landed == nil || at > b.Landed.At) {
			b.Landed = &Landed{Card: c, At: at}
		}
	}
	return b
}

// LanesView is the Lanes tab's page data.
type LanesView struct {
	View
	Board *Board
}

func (s *Server) lanes(w http.ResponseWriter, r *http.Request, t *Tab) {
	v := LanesView{View: s.view(t, r)}
	if v.Snap != nil {
		q := r.URL.Query()
		b := board(v.Snap, v.Leader, q.Get("repo"), q.Get("agent"))
		b.Workspace = v.Workspace // v.Snap is already that workspace's
		v.Board = &b
	}
	s.render(w, "lanes", v)
}
