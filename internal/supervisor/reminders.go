package supervisor

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func threadAnswered(t devlane.PRThread, login string, replies []threadReply) bool {
	if len(t.Comments) == 0 || !t.Comments[len(t.Comments)-1].Ours(login) {
		return false
	}
	token := t.WithoutReplies(login).Token()
	for _, p := range replies {
		if p.Thread == t.ID && p.Token == token && t.Comments[len(t.Comments)-1].IsReply(p.Body, login) {
			return true
		}
	}
	return false
}

func pruneThreadRaises(st *devlane.PRStatus, seen *devlane.FollowSeen, login string, replies []threadReply) {
	live := map[string]bool{}
	ids := map[string]bool{}
	for _, t := range st.Threads {
		if !t.Resolved && len(t.Comments) > 0 && !threadAnswered(t, login, replies) {
			t = t.WithoutReplies(login)
			live[t.Token()], ids[t.ID] = true, true
		}
	}
	for token := range seen.Raised {
		if !live[token] {
			delete(seen.Raised, token)
		}
	}
	seen.ReminderThreads = slices.DeleteFunc(seen.ReminderThreads, func(id string) bool { return !ids[id] })
	if len(seen.ReminderThreads) == 0 {
		seen.ReminderAt = 0
	}
}

func recordedThreadReplies(q store.Q, laneID string) ([]threadReply, error) {
	effects, err := store.LaneEffects(q, laneID)
	if err != nil {
		return nil, err
	}
	var replies []threadReply
	for _, e := range effects {
		if e.Kind != "thread_reply" || e.Detail == "" {
			continue
		}
		var p threadReply
		if err := json.Unmarshal([]byte(e.Detail), &p); err != nil {
			return nil, fmt.Errorf("read thread reply %d: %w", e.ID, err)
		}
		replies = append(replies, p)
	}
	return replies, nil
}

func (sv *Supervisor) remindHeldThreads(q store.Q, l *store.Lane, st *devlane.PRStatus, login string) error {
	rc, err := devlane.LoadRepoConfig(q, l.Repo)
	if err != nil {
		return err
	}
	seen := devlane.DecodeFollowSeen(l.FollowSeen)
	replies, err := recordedThreadReplies(q, l.ID)
	if err != nil {
		return err
	}
	pruneThreadRaises(st, &seen, login, replies)
	if rc.ReplyAgeSeconds <= 0 {
		seen.ReminderAt, seen.ReminderThreads = 0, nil
		l.FollowSeen = seen.Encode()
		return store.SaveLane(q, l, sv.now())
	}
	var due []string
	for _, t := range st.Threads {
		if t.Resolved || len(t.Comments) == 0 || threadAnswered(t, login, replies) {
			continue
		}
		t = t.WithoutReplies(login)
		at := seen.Raised[t.Token()]
		if at > 0 && sv.now()-at >= rc.ReplyAgeSeconds {
			due = append(due, t.ID)
			seen.Raised[t.Token()] = sv.now()
		}
	}
	if len(due) == 0 {
		l.FollowSeen = seen.Encode()
		return store.SaveLane(q, l, sv.now())
	}
	seen.ReminderAt, seen.ReminderThreads = sv.now(), due
	l.FollowSeen = seen.Encode()
	return store.SaveLane(q, l, sv.now())
}

func reminderItem(q store.Q, v *LaneView) (*AttentionItem, error) {
	seen := devlane.DecodeFollowSeen(v.FollowSeen)
	if seen.ReminderAt == 0 || len(seen.ReminderThreads) == 0 {
		return nil, nil
	}
	rc, err := devlane.LoadRepoConfig(q, v.Repo)
	if err != nil || rc.ReplyAgeSeconds <= 0 {
		return nil, err
	}
	return &AttentionItem{Key: fmt.Sprintf("pr_reminder:%s:%d", v.ID, seen.ReminderAt), Kind: "pr_reminder", Lane: v,
		Judge: &JudgeItem{Lead: "unanswered review threads still await attention",
			Words: strings.Join(seen.ReminderThreads, ", ")}}, nil
}
