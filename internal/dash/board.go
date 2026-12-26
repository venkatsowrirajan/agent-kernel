package dash

import (
	"encoding/json"
	"net/http"
	"slices"
	"sort"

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
// needs you comes first. Wide screens place each by its class.
var boardCols = []struct{ Key, Name string }{
	{ColBlocked, "Blocked on you"}, {ColRunning, "Running"}, {ColChecks, "Checks"}, {ColReview, "Review"},
	{ColQueued, "Queued"}, {ColPR, "PR open"}, {ColStopped, "Stopped by you / cleanup"}, {ColMerged, "Merged"},
}

// MergedShown is how many merged lanes the Merged column keeps, newest
// first. Older ones go to the folded list.
const MergedShown = 20

// Board is the Lanes tab.
type Board struct {
	Columns       []Column
	Folded        []LaneCard // closed and done lanes no column takes, newest first
	Repos, Agents []string   // the filter chips
	Repo, Agent   string     // the filters on, "" for all
}

// Column is one stage of the board.
type Column struct {
	Key, Name string
	Cards     []LaneCard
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

// prRead decodes a lane's PR record.
func prRead(f *store.ForgePR, now int64) *PRRead {
	if f == nil {
		return nil
	}
	var st devlane.PRStatus
	r := &PRRead{Age: ago(now - f.ReadAt)}
	if f.Status != "" && json.Unmarshal([]byte(f.Status), &st) == nil {
		r.State = st.State
	}
	if f.LastError != "" && f.PolledAt > f.ReadAt {
		r.Failed, r.Age = true, ago(now-f.PolledAt)
	}
	return r
}

// blocks reports whether an item is in Decisions' "Blocking a lane" group.
// It mirrors phase 3b's groupOf, to fold into it once both land.
func blocks(it supervisor.AttentionItem) bool {
	v := it.Lane
	working := v != nil && slices.Contains([]lane.State{lane.Queued, lane.Running, lane.Parked, lane.Verifying,
		lane.Following}, lane.State(v.State))
	switch it.Kind {
	case supervisor.AttnQuestion, supervisor.AttnBlocked, supervisor.AttnStale, supervisor.AttnSilent,
		supervisor.AttnFollow:
		return true
	case supervisor.AttnDead:
		return supervisor.Stalls(v, it.Event)
	case supervisor.AttnJudge:
		return working && (it.Judge == nil || it.Judge.Verdict.Class != supervisor.ClassSideFinding)
	case supervisor.AttnUnread:
		return working
	}
	return false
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

// laneCard makes one lane's card from the snapshot.
func laneCard(snap *Snapshot, v *supervisor.LaneView, leaderUp bool) LaneCard {
	c := LaneCard{V: v, Agent: v.Harness, PR: prRead(snap.PRs[v.ID], snap.Now)}
	if c.Agent == "" {
		c.Agent = "default agent"
	}
	var prState string
	if c.PR != nil {
		prState = c.PR.State
	}
	blocking := false
	for _, it := range snap.Items {
		if (it.Lane != nil && it.Lane.ID == v.ID || it.Event != nil && it.Event.LaneID == v.ID) && blocks(it) {
			blocking = true
		}
	}
	for _, d := range snap.Decisions {
		if d.Lane != v.ID {
			continue
		}
		if c.Badge == nil {
			c.Badge = &Badge{Key: d.Key}
		}
		c.Badge.N++
	}
	if c.Badge != nil {
		c.Badge.Blocking = blocking
	}
	c.Col = columnOf(v, prState, blocking, snap.Now)
	c.Owe = Owes(v, snap.Items, leaderUp, snap.Now, prState)
	end := snap.Now
	if s := lane.State(v.State); !leaderUp && (s == lane.Running || s == lane.Verifying) && snap.Heartbeat != nil {
		end, c.Frozen = snap.Heartbeat.LastTick, true
	}
	c.Age = ageWord(v) + " " + ago(end-v.UpdatedAt)
	return c
}

// board lays the snapshot's lanes out, filtered by repo and agent.
func board(snap *Snapshot, leaderUp bool, repo, agent string) Board {
	b := Board{Repo: repo, Agent: agent}
	cols := map[string]*Column{}
	for _, c := range boardCols {
		b.Columns = append(b.Columns, Column{Key: c.Key, Name: c.Name})
	}
	for i := range b.Columns {
		cols[b.Columns[i].Key] = &b.Columns[i]
	}
	var cards []LaneCard
	serving := map[string][]*supervisor.LaneView{}
	for i := range snap.Lanes {
		v := &snap.Lanes[i]
		if of := v.ReviewOf + v.JudgeOf; of != "" {
			if v.State != string(lane.Closed) {
				serving[of] = append(serving[of], v)
			}
			continue // shown inside the card it serves
		}
		c := laneCard(snap, v, leaderUp)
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
		c.Serves = serving[c.V.ID]
		col := cols[c.Col]
		if col == nil || c.Col == ColMerged && len(col.Cards) == MergedShown {
			c.Col = ""
			b.Folded = append(b.Folded, c)
			continue
		}
		col.Cards = append(col.Cards, c)
	}
	return b
}

// LanesView is the Lanes tab's page data.
type LanesView struct {
	View
	Board *Board
}

func (s *Server) lanes(w http.ResponseWriter, r *http.Request, t *Tab) {
	v := LanesView{View: s.view(t)}
	if v.Snap != nil {
		q := r.URL.Query()
		b := board(v.Snap, v.Leader, q.Get("repo"), q.Get("agent"))
		v.Board = &b
	}
	s.render(w, "lanes", v)
}
