package captain

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// failNote adds an outbox note for a memory_budget item and leaves it in
// state, with err as its last error, as the notify command left it.
func failNote(t *testing.T, s *store.Store, key, state, err string) int64 {
	t.Helper()
	id, _, e := store.EnqueueNote(s.DB, 10, store.OutboxRow{Key: key, Kind: supervisor.AttnMemory, Body: "{}",
		State: store.NotePending})
	if e != nil {
		t.Fatal(e)
	}
	if _, e := s.DB.Exec(`UPDATE outbox SET state = ?, attempts = 6, last_error = ? WHERE id = ?`, state, err, id); e != nil {
		t.Fatal(e)
	}
	return id
}

// resends lists the notes of the queued resend_note commands, oldest first.
func resends(t *testing.T, s *store.Store) []int64 {
	t.Helper()
	evs, err := store.ListEvents(s.DB, "", "", 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []int64
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Type != "captain."+supervisor.CmdResendNote {
			continue
		}
		var c supervisor.Command
		json.Unmarshal(evs[i].Payload, &c)
		out = append(out, c.Note)
	}
	return out
}

// resend_notifications sends one resend_note command per note it names, or
// per failed note with all, and takes a mandate while away. A note with an
// unknown outcome is resent only by naming it, and never while away.
func TestResendNotifications(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := connect(t, &Service{S: s, Home: t.TempDir(), Clock: func() int64 { return 100 }})
	failed := failNote(t, s, "memory_budget:a", store.NoteFailed, "exit status 1: no route")
	unknown := failNote(t, s, "memory_budget:b", store.NoteUnknown, "outcome unknown: timed out after 10s")
	failNote(t, s, "memory_budget:c", store.NoteSent, "")
	if _, bad := c.call("resend_notifications", map[string]any{}); !bad {
		t.Fatal("a resend naming no note was sent")
	}
	if _, bad := c.call("resend_notifications", map[string]any{"notes": []int64{failed}, "all": true}); !bad {
		t.Fatal("a resend naming notes and all was sent")
	}
	c.ok("resend_notifications", map[string]any{"notes": []int64{unknown}}, "note 2: ")
	// all leaves out a note with an unknown outcome: only naming it resends it.
	if out := c.ok("resend_notifications", map[string]any{"all": true}, "note 1: "); strings.Contains(out, "note 2") {
		t.Fatalf("all resent the unknown note:\n%s", out)
	}
	if got := resends(t, s); len(got) != 2 || got[0] != unknown || got[1] != failed {
		t.Fatalf("resent notes %v", got)
	}
	c.ok("set_mode", map[string]any{"mode": "away", "instructions": "Resend failed pushes."})
	if _, bad := c.call("resend_notifications", map[string]any{"notes": []int64{failed}}); !bad {
		t.Fatal("a resend while away without a mandate was sent")
	}
	c.ok("resend_notifications", map[string]any{"notes": []int64{failed}, "mandate": "Resend failed pushes."})
	// A mandate never resends a note with an unknown outcome.
	if out, bad := c.call("resend_notifications", map[string]any{"notes": []int64{unknown},
		"mandate": "Resend failed pushes."}); !bad || !strings.Contains(out, "away mode is on") {
		t.Fatalf("an unknown note resent while away: %s", out)
	}
	b, err := (&Service{S: s, Home: t.TempDir()}).CatchUp("", true, "")
	if err != nil || len(b.AwayActions) != 1 || b.AwayActions[0].Action != "resend_note note 1" {
		t.Fatalf("away actions %+v, %v", b.AwayActions, err)
	}
}

// A note the notify command didn't deliver shows in the catch-up, with
// resend_notifications as the way to send it again, and going away says
// the notify command failed.
func TestCatchUpNotifyFailed(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := &Service{S: s, Home: t.TempDir(), User: "ann"}
	c := connect(t, svc)
	failNote(t, s, "memory_budget:a", store.NoteFailed, "exit status 1: no route")
	out := c.ok("catch_up", nil, "  notify command\n", "failed 6 time(s) to send note 1", "no route",
		"next: tell the user in chat what the note said")
	if strings.Contains(out, "event 0") || !strings.Contains(out, "resend_notifications 1 sends it again") {
		t.Fatalf("catch-up:\n%s", out)
	}
	c.ok("set_mode", map[string]any{"mode": "away"}, "The notify command failed to send 1 note(s) (1)",
		"resend_notifications")
}
