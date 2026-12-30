package supervisor

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// AttnDashAction is news for the captain: the user acted from the
// dashboard, so something the captain tracks may have changed. It needs no
// action and isn't a decision, so it counts toward nothing and clears once
// a captain read shows it.
const AttnDashAction = "dash_action"

// DashMemoryType is the event type of a memory action from the dashboard.
// The page changes the note itself, so the event is born done: it is only
// the record the captain's feed and catch-up read.
const DashMemoryType = "dash.memory"

// DashMemory is a dash.memory event's payload.
type DashMemory struct {
	Verb string `json:"verb"` // confirm, revise, forget or restore
	Note int64  `json:"note"`
	Text string `json:"text,omitempty"` // the note's text, or a revise's new text
}

// NewsWindow bounds how far back the feed looks for dashboard actions, so
// the first read after an upgrade doesn't list months of them.
const NewsWindow = 24 * 60 * 60

// DashNews is a dash_action item's action.
type DashNews struct {
	Event store.Event
	// WorkspaceID is the workspace whose captain hears of it: its lane's, a
	// workspace note's, or store.NoWorkspace for one with neither.
	WorkspaceID int64
}

// shownPrefix starts the meta key that marks one dashboard action shown,
// followed by its event id. Each action has its own key because actions
// finish out of order: a high-water mark would drop an earlier action that
// finished after a later one was shown.
const shownPrefix = "dash_news_shown:"

// shownNews is the set of dashboard action event ids a captain read showed.
func shownNews(q store.Q) (map[int64]bool, error) {
	keys, err := store.MetaKeys(q, shownPrefix)
	if err != nil {
		return nil, err
	}
	shown := map[int64]bool{}
	for _, k := range keys {
		if id, err := strconv.ParseInt(strings.TrimPrefix(k, shownPrefix), 10, 64); err == nil {
			shown[id] = true
		}
	}
	return shown, nil
}

// newsItems are the dashboard's handled actions of the last NewsWindow that
// no captain read has shown yet. The captain's own commands have source
// captain, so they never come back to it as news. A dead one is already a
// dead item.
func newsItems(q store.Q, views []LaneView, now int64) ([]AttentionItem, error) {
	evs, err := store.SourceEvents(q, SourceDash, now-NewsWindow, now)
	if err != nil {
		return nil, err
	}
	byID := map[string]*LaneView{}
	for i := range views {
		byID[views[i].ID] = &views[i]
	}
	shown, err := shownNews(q)
	if err != nil {
		return nil, err
	}
	var items []AttentionItem
	for _, e := range evs {
		if e.Status != "done" || shown[e.ID] {
			continue
		}
		laneID, ws, err := newsScope(q, &e)
		if err != nil {
			return nil, err
		}
		v := byID[laneID]
		if v != nil {
			ws = v.WorkspaceID
		}
		items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%d", AttnDashAction, e.ID), Kind: AttnDashAction,
			Lane: v, News: &DashNews{Event: e, WorkspaceID: ws}})
	}
	return items, nil
}

// newsScope is the lane an action was on, if any, and the workspace of a
// workspace note it changed, else store.NoWorkspace. A redrive's or
// mark_sent's event names its lane.
func newsScope(q store.Q, e *store.Event) (laneID string, ws int64, err error) {
	laneID, ws = e.LaneID, store.NoWorkspace
	switch {
	case e.Type == DashMemoryType:
		var m DashMemory
		if json.Unmarshal(e.Payload, &m) == nil {
			if n, err := store.GetMemory(q, m.Note); err == nil && n.WorkspaceID != 0 {
				ws = n.WorkspaceID
			}
		}
	case laneID == "":
		var c Command
		if json.Unmarshal(e.Payload, &c) != nil || c.Event == 0 {
			break
		}
		t, err := store.GetEvent(q, c.Event)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return "", 0, err
		}
		if t != nil {
			laneID = t.LaneID
		}
	}
	return laneID, ws, nil
}

// FeedIn is what a captain's watch and needs_attention read for workspace
// ws: AttentionIn's items and the dashboard actions no captain read has
// shown yet, ranked together. The dashboard and the counts read AttentionIn, so news is never
// a decision there.
func FeedIn(s *store.Store, now, busyStale, ws int64) (items []AttentionItem, busy int, err error) {
	items, busy, err = AttentionIn(s, now, busyStale, ws)
	if err != nil {
		return nil, 0, err
	}
	views, err := Status(s, now, busyStale)
	if err != nil {
		return nil, 0, err
	}
	news, err := newsItems(s.DB, views, now)
	if err != nil {
		return nil, 0, err
	}
	news = slices.DeleteFunc(news, func(it AttentionItem) bool {
		return ws != AnyWorkspace && it.News.WorkspaceID != store.NoWorkspace && it.News.WorkspaceID != ws
	})
	for i := range news {
		news[i].Since = news[i].News.Event.CreatedAt
	}
	items = append(items, news...)
	Rank(items)
	return items, busy, nil
}

// MarkShown records that a captain read showed the news among items, so
// the feed drops it. It also clears the marks of actions now older than
// NewsWindow, which the feed no longer reads.
func MarkShown(s *store.Store, now int64, items []AttentionItem) error {
	var ids []int64
	for _, it := range items {
		if it.News != nil {
			ids = append(ids, it.News.Event.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return s.Tx(func(tx *sql.Tx) error {
		for _, id := range ids {
			if err := store.SetMeta(tx, shownPrefix+strconv.FormatInt(id, 10), "1"); err != nil {
				return err
			}
		}
		var floor sql.NullInt64
		if err := tx.QueryRow(`SELECT MIN(id) FROM events WHERE source = ? AND created_at >= ?`, SourceDash,
			now-NewsWindow).Scan(&floor); err != nil {
			return err
		}
		shown, err := shownNews(tx)
		if err != nil {
			return err
		}
		for id := range shown {
			if !floor.Valid || id < floor.Int64 {
				if err := store.ClearMeta(tx, shownPrefix+strconv.FormatInt(id, 10)); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// NewsText says what the user did from the dashboard and what came of it.
func NewsText(e *store.Event) string {
	where := "From the dashboard"
	if e.LaneID != "" && e.Type != DashMemoryType {
		where += ", on lane " + e.LaneID
	}
	t := where + ": you " + DashDid(e)
	if why, refused := strings.CutPrefix(e.Result, "rejected: "); refused {
		return t + ". The kernel refused it: " + why
	}
	return t + "."
}

// NewsNext is what the captain does about a dash_action item.
const NewsNext = "nothing: the user did this themselves, so drop it from what you list as waiting on them. " +
	"It is shown once."

// DashDid says in kernel words what an action from ak dash asked for.
func DashDid(e *store.Event) string {
	if e.Type == DashMemoryType {
		var m DashMemory
		_ = json.Unmarshal(e.Payload, &m)
		text := clipLine(m.Text, 200)
		switch m.Verb {
		case "confirm":
			return fmt.Sprintf("confirmed memory note %d (%q)", m.Note, text)
		case "revise":
			return fmt.Sprintf("revised memory note %d to %q", m.Note, text)
		case "forget":
			return fmt.Sprintf("forgot memory note %d (%q)", m.Note, text)
		case "restore":
			return fmt.Sprintf("restored memory note %d (%q)", m.Note, text)
		}
		return fmt.Sprintf("changed memory note %d", m.Note)
	}
	var c Command
	_ = json.Unmarshal(e.Payload, &c)
	kind := strings.TrimPrefix(e.Type, "captain.")
	switch kind {
	case CmdAnswer:
		return fmt.Sprintf("answered question %d with your words %q", c.Decision, c.Answer)
	case CmdSteer:
		return fmt.Sprintf("sent the worker your words %q", c.Text)
	case CmdRedrive:
		return fmt.Sprintf("redrove event %d", c.Event)
	case CmdMarkSent:
		return fmt.Sprintf("marked effect %d as sent (event %d)", c.Effect, c.Event)
	case CmdSubmit:
		return fmt.Sprintf("submitted a task, %q", c.Title)
	case CmdFollow:
		if c.Follow == devlane.FollowOff {
			return "stopped following the PR"
		}
		return "started following the PR"
	case CmdPause:
		return "paused the lane"
	case CmdResume:
		return "resumed the lane"
	case CmdCancel:
		return "cancelled the lane"
	case CmdRetry:
		return "retried the lane"
	case CmdDiscard:
		return "discarded the lane"
	case CmdPostReview:
		return "OK'd posting its draft review on the PR"
	}
	return "sent " + kind
}
