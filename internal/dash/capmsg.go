package dash

import (
	"database/sql"
	"fmt"
	"net/http"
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

// MaxMessage bounds a message's text in bytes.
const MaxMessage = 4000

// messagesRead is what the message box reads beside the other tabs'
// snapshot.
type messagesRead struct {
	Messages []store.CaptainMessage // newest first
	// Watching is whether a captain session has a watch whose process runs
	// and whose deadline hasn't passed. It is read with the snapshot, so a
	// watch that dies shows on the next slow refresh.
	Watching bool
}

func readMessages(q store.Q, now int64) (messagesRead, error) {
	var m messagesRead
	var err error
	if m.Messages, err = store.RecentCaptainMessages(q, MessagesShown); err != nil {
		return m, err
	}
	ws, err := store.CaptainWatches(q, now)
	for _, w := range ws {
		m.Watching = m.Watching || proc.Alive(w.PID, w.PIDStart)
	}
	return m, err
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

// Messages is the message box, nil before the first read.
func (v View) Messages() *MessageBox {
	if v.Snap == nil {
		return nil
	}
	b := &MessageBox{Link: LinkOff, Seen: v.Snap.Cap.Session, Can: v.Write && v.Schema == "",
		Max: MaxMessage, Now: v.Now, Messages: v.Snap.Msg.Messages}
	switch {
	case !v.Leader:
		b.Link = LinkNoSupervisor
	case v.Snap.Msg.Watching:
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
	err := s.cfg.Write(func(tx *sql.Tx) error {
		if err := store.CheckSchemaGen(tx); err != nil {
			return err
		}
		_, err := store.AddCaptainMessage(tx, text, s.cfg.Now().Unix())
		return err
	})
	if err != nil {
		http.Error(w, "ak dash couldn't save the message: "+strings.TrimSpace(err.Error()), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, "Sent.")
}
