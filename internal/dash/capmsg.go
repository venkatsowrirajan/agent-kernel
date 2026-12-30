package dash

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// The message box behind Decisions' Message captain button: the user
// writes to the terminal captain, whose watch wakes on the message, and the
// captain's reply shows here. ak dash never starts a model of its own.

// MessagesShown is how many messages the box lists, newest first.
const MessagesShown = 10

// messagesRead is how many messages the snapshot keeps, so a workspace's
// view still finds MessagesShown of its own among the others'.
const messagesRead = 100

// MaxMessage bounds a message's text in bytes.
const MaxMessage = 4000

// msgRead is what the message box reads beside the other tabs' snapshot.
type msgRead struct {
	Messages []store.CaptainMessage // newest first
	// Watches are the captain sessions' watches whose process runs and
	// whose deadline hasn't passed. They are read with the snapshot, so a
	// watch that dies shows on the next slow refresh.
	Watches  []store.CaptainWatch
	Sessions []store.CaptainSession // most recently seen first
}

func readMessages(q store.Q, now int64) (msgRead, error) {
	var m msgRead
	var err error
	if m.Messages, err = store.ShownCaptainMessages(q, messagesRead); err != nil {
		return m, err
	}
	if m.Sessions, err = store.CaptainSessions(q); err != nil {
		return m, err
	}
	ws, err := store.CaptainWatches(q, now)
	for _, w := range ws {
		if proc.Alive(w.PID, w.PIDStart) {
			m.Watches = append(m.Watches, w)
		}
	}
	return m, err
}

// in is the box as workspace ws sees it: the messages stamped with ws or
// with none, and the watches and sessions of captains that hear them, those
// bound to ws or to none.
func (m msgRead) in(ws int64) msgRead {
	hears := func(bound int64) bool { return bound == 0 || bound == ws }
	return msgRead{
		Messages: slices.DeleteFunc(slices.Clone(m.Messages), func(c store.CaptainMessage) bool {
			return c.WorkspaceID != store.NoWorkspace && c.WorkspaceID != ws
		}),
		Watches:  slices.DeleteFunc(slices.Clone(m.Watches), func(w store.CaptainWatch) bool { return !hears(w.Workspace) }),
		Sessions: slices.DeleteFunc(slices.Clone(m.Sessions), func(c store.CaptainSession) bool { return !hears(c.WorkspaceID) }),
	}
}

// Link is the connection line's state: LinkOn when a captain watches,
// LinkOff when none does, LinkNoSupervisor when no supervisor runs to
// record the message as news.
const (
	LinkOn           = "on"
	LinkOff          = "off"
	LinkNoSupervisor = "none"
)

// MessageBox is the message box and its connection line.
type MessageBox struct {
	Link     string
	Seen     *store.CaptainSession  // the newest captain session, nil for none
	Messages []store.CaptainMessage // newest first
	Can      bool                   // whether this ak dash can send a message
	Max      int                    // MaxMessage, for the text box
	Now      int64
	// Workspace is the workspace filter on, "" for none. A message sent
	// with it on goes only to that workspace's captain.
	Workspace string
}

// Waiting counts the messages the captain hasn't replied to yet.
func (b MessageBox) Waiting() int {
	n := 0
	for _, m := range b.Messages {
		if m.RepliedAt == 0 {
			n++
		}
	}
	return n
}

// Answered is the ids of the listed messages the captain has replied to,
// comma-separated, "" for none. Clear sends them back, so it hides only
// the replies this page showed, never one that came after it rendered.
func (b MessageBox) Answered() string {
	var ids []string
	for _, m := range b.Messages {
		if m.RepliedAt != 0 {
			ids = append(ids, strconv.FormatInt(m.ID, 10))
		}
	}
	return strings.Join(ids, ",")
}

// Messages is the message box, nil before the first read.
func (v View) Messages() *MessageBox {
	if v.Snap == nil {
		return nil
	}
	m := v.Snap.Msg
	b := &MessageBox{Link: LinkOff, Can: v.Write && v.Schema == "", Max: MaxMessage, Now: v.Now,
		Messages: m.Messages[:min(len(m.Messages), MessagesShown)], Workspace: v.Workspace}
	if len(m.Sessions) > 0 {
		b.Seen = &m.Sessions[0]
	}
	switch {
	case !v.Leader:
		b.Link = LinkNoSupervisor
	case len(m.Watches) > 0:
		b.Link = LinkOn
	}
	return b
}

// messageRefusal is why text can't be sent, "" when it can. A message goes
// into the captain's chat and the kernel's history, so the steer rule's
// secret check applies.
func messageRefusal(text string) string {
	if len(text) > MaxMessage {
		return fmt.Sprintf("the message is %d bytes; keep it under %d.", len(text), MaxMessage)
	}
	if err := supervisor.CheckCommand(supervisor.CmdSteer, supervisor.Command{Text: text}); err != nil {
		return strings.TrimPrefix(err.Error(), "not sent: ")
	}
	return ""
}

// captainMessage saves a message to the captain in one write transaction.
// It isn't lane state, so it skips the lane event path: the supervisor
// raises it as a dash_message item on its next tick. It answers 200, or
// 409 with why nothing was saved.
func (s *Server) captainMessage(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Write == nil {
		http.Error(w, "this ak dash can't send messages", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxActionBody)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	text := strings.TrimSpace(r.PostForm.Get("text"))
	if why := messageRefusal(text); why != "" {
		refuse(w, "Not sent: "+why)
		return
	}
	name := r.PostForm.Get("workspace")
	gone, err := s.inWorkspace(name, func(tx *sql.Tx, ws int64) error {
		_, err := store.AddCaptainMessageIn(tx, text, ws, s.cfg.Now().Unix())
		return err
	})
	if gone {
		refuse(w, "Not sent: workspace "+name+" doesn't exist any more. Pick another workspace, or All.")
		return
	}
	if err != nil {
		http.Error(w, "ak dash couldn't save the message: "+strings.TrimSpace(err.Error()), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, "Sent.")
}

// clearMessages hides the answered messages the page showed, the ids in
// its form, within its view. The kernel keeps their rows, and a message
// still waiting for the captain stays listed, as does one whose reply came
// after the page rendered. It answers 200 with what it did, or 409.
func (s *Server) clearMessages(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Write == nil {
		http.Error(w, "this ak dash can't clear messages", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxActionBody)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	var ids []int64
	if raw := r.PostForm.Get("ids"); raw != "" {
		for f := range strings.SplitSeq(raw, ",") {
			id, err := strconv.ParseInt(f, 10, 64)
			if err != nil || len(ids) == messagesRead {
				http.Error(w, "bad ids", http.StatusBadRequest)
				return
			}
			ids = append(ids, id)
		}
	}
	name := r.PostForm.Get("workspace")
	var n int64
	gone, err := s.inWorkspace(name, func(tx *sql.Tx, ws int64) (err error) {
		n, err = store.ClearCaptainMessages(tx, ws, ids, s.cfg.Now().Unix())
		return err
	})
	if gone {
		refuse(w, "Not cleared: workspace "+name+" doesn't exist any more.")
		return
	}
	if err != nil {
		http.Error(w, "ak dash couldn't clear the messages: "+strings.TrimSpace(err.Error()), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if n == 0 {
		fmt.Fprint(w, "Nothing answered to clear.")
		return
	}
	fmt.Fprint(w, "Cleared.")
}

// inWorkspace runs f in one write transaction with the id of workspace
// name: store.NoWorkspace for "", 0 for the default. gone reports a
// workspace that no longer exists, and then f doesn't run.
func (s *Server) inWorkspace(name string, f func(tx *sql.Tx, ws int64) error) (gone bool, err error) {
	err = s.cfg.Write(func(tx *sql.Tx) error {
		if err := store.CheckSchemaGen(tx); err != nil {
			return err
		}
		ws := store.NoWorkspace
		switch name {
		case "":
		case store.DefaultWorkspace:
			ws = 0
		default:
			wk, err := store.WorkspaceByName(tx, name)
			if errors.Is(err, store.ErrNotFound) {
				gone = true
				return nil
			}
			if err != nil {
				return err
			}
			ws = wk.ID
		}
		return f(tx, ws)
	})
	return gone, err
}
