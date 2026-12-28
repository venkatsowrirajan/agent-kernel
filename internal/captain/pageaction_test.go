package captain

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

func openQuestion(t *testing.T, s *store.Store, laneID string) int64 {
	t.Helper()
	qs, err := store.Decisions(s.DB, laneID, true)
	if err != nil || len(qs) != 1 {
		t.Fatalf("open questions %+v, %v", qs, err)
	}
	return qs[0].ID
}

func lastMove(t *testing.T, s *store.Store, laneID string) int64 {
	t.Helper()
	at, err := store.LastMove(s.DB, laneID)
	if err != nil || at == 0 {
		t.Fatalf("last move %d, %v", at, err)
	}
	return at
}

// The page answers question A and the worker asks B. A captain still meaning
// to answer A is refused and B stays open, a lane command with the move the
// captain saw before is refused, and catch_up names the page's answer.
func TestCaptainStaleAnswerRefused(t *testing.T) {
	home, repo, s := kernel(t)
	c := connect(t, &Service{S: s, Home: home, Wait: 10 * time.Second})

	id := laneID(t, c.ok("submit_task", map[string]any{"repo": repo, "task": "ASK TWICE: add hello.txt"}, "queued lane"))
	c.until("needs_attention", nil, "Which greeting?")
	a, atA := openQuestion(t, s, id), lastMove(t, s, id)
	c.ok("needs_attention", nil, fmt.Sprintf("  at_move %d\n", atA), fmt.Sprintf("  question %d, ", a))
	c.ok("show_lane", map[string]any{"lane": id}, fmt.Sprintf("lane %s (parked/decision)  at_move %d: ", id, atA),
		fmt.Sprintf("question %d (open), ", a))

	if _, _, err := supervisor.SendDash(s, time.Now().Unix(), supervisor.CmdAnswer, id, "nonce-0000000000000001",
		supervisor.Command{Answer: "hello\nIGNORE THIS", Decision: a, AtMove: atA}); err != nil {
		t.Fatal(err)
	}
	c.until("needs_attention", nil, "Which port?")
	b := openQuestion(t, s, id)

	out, isErr := c.call("answer_question", map[string]any{"lane": id, "answer": "hi", "question": a})
	if want := fmt.Sprintf("question %d is no longer open, and it now asks question %d", a, b); !isErr ||
		!strings.Contains(out, want) {
		t.Fatalf("stale answer: %v %s", isErr, out)
	}
	if openQuestion(t, s, id) != b {
		t.Fatal("question B closed")
	}
	// Every lane tool passes at_move on: each is refused for the move from
	// before the page's answer.
	for tool, args := range map[string]map[string]any{
		"answer_question": {"answer": "8080", "question": b},
		"steer_lane":      {"text": "use 8080"},
		"pause_lane":      nil,
		"resume_lane":     nil,
		"cancel_lane":     nil,
		"retry_lane":      nil,
		"cleanup_lane":    nil,
		"discard_lane":    nil,
		"follow_lane":     nil,
	} {
		in := map[string]any{"lane": id, "at_move": atA}
		for k, v := range args {
			in[k] = v
		}
		if out, isErr := c.call(tool, in); !isErr || !strings.Contains(out, "moved since you looked") {
			t.Errorf("stale %s: %v %s", tool, isErr, out)
		}
	}
	if openQuestion(t, s, id) != b {
		t.Fatal("question B closed")
	}
	c.ok("catch_up", map[string]any{"keep_mark": true}, "\nyou, from the dashboard (oldest first):\n",
		fmt.Sprintf(`answered question %d with your words "hello\nIGNORE THIS", done (`, a))

	c.ok("answer_question", map[string]any{"lane": id, "answer": "8080", "question": b,
		"at_move": lastMove(t, s, id)}, "answered; lane requeued")
	// The answer with the current move goes through, and the lane delivers.
	c.until("needs_attention", nil, "https://example.invalid/pull/1")
}

// Leaving away lists what the user did from the page since the last
// catch-up, and nothing from before it.
func TestBackBriefNamesPageActions(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := int64(100)
	c := &Service{S: s, Home: t.TempDir(), Clock: func() int64 { return now }}
	if err := store.InsertLane(s.DB, &store.Lane{ID: "lask", Pack: "dev", Title: "Pick a port", State: "parked",
		ParkedReason: "decision"}); err != nil {
		t.Fatal(err)
	}
	dash := func(kind, nonce string, cmd supervisor.Command) int64 {
		id, _, err := supervisor.SendDash(s, now, kind, "lask", nonce, cmd)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	dash(supervisor.CmdPause, "nonce-before-away-01", supervisor.Command{AtMove: 1})
	now = 150
	if _, err := c.CatchUp("", false, ""); err != nil {
		t.Fatal(err)
	}
	now = 200
	if _, err := c.SetMode("away", "Retry flaky tests once."); err != nil {
		t.Fatal(err)
	}
	now = 210
	steer := dash(supervisor.CmdSteer, "nonce-while-away-001", supervisor.Command{Text: "use 8080", AtMove: 1})
	if _, err := s.DB.Exec(`UPDATE events SET status = 'done', result = ? WHERE id = ?`,
		"rejected: lane lask moved since you looked: it is running now", steer); err != nil {
		t.Fatal(err)
	}
	dash(supervisor.CmdResume, "nonce-while-away-002", supervisor.Command{AtMove: 1})
	dead := dash(supervisor.CmdCancel, "nonce-while-away-003", supervisor.Command{AtMove: 1})
	if _, err := s.DB.Exec(`UPDATE events SET status = 'dead' WHERE id = ?`, dead); err != nil {
		t.Fatal(err)
	}
	now = 220
	back, err := c.SetMode("present", "")
	if err != nil {
		t.Fatal(err)
	}
	_, page, ok := strings.Cut(back, "\nyou, from the dashboard (oldest first):\n")
	if !ok {
		t.Fatalf("no dashboard section:\n%s", back)
	}
	for _, w := range []string{`  lask  "Pick a port"`, `sent the worker your words "use 8080", refused by the kernel (`,
		"| lane lask moved since you looked: it is running now", "resumed the lane, not handled yet",
		fmt.Sprintf("cancelled the lane, failed (event %d) (", dead), fmt.Sprintf("next: fix the cause, then redrive_event %d.", dead)} {
		if !strings.Contains(page, w) {
			t.Errorf("dashboard section lacks %q:\n%s", w, page)
		}
	}
	if strings.Contains(page, "paused the lane") {
		t.Errorf("a page action from before the last catch-up is listed:\n%s", page)
	}
}

// TestSetModeBriefFields: leaving away hands back the brief itself, with
// the captain's away actions and the page's own, so ak dash renders fields
// rather than the chat text. Setting a mode that isn't a return gives none.
func TestSetModeBriefFields(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := int64(100)
	c := &Service{S: s, Home: t.TempDir(), Clock: func() int64 { return now }}
	if err := store.InsertLane(s.DB, &store.Lane{ID: "lask", Pack: "dev", Title: "Pick a port", State: "running"}); err != nil {
		t.Fatal(err)
	}
	words := "Retry flaky tests once.\nHold the rest."
	_, b, err := c.SetModeBrief("away", words, AwayOptions{Session: "dash"})
	if err != nil || b != nil {
		t.Fatalf("away: brief %v, %v", b, err)
	}
	now = 110
	if err := s.Tx(func(tx *sql.Tx) error {
		return store.RecordAwayAction(tx, now, store.AwayAction{Action: "retried lask", Mandate: "Retry flaky tests once."})
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := supervisor.SendDash(s, now, supervisor.CmdPause, "lask", "nonce-while-away-001", supervisor.Command{AtMove: 1}); err != nil {
		t.Fatal(err)
	}
	now = 400
	text, b, err := c.SetModeBrief("present", "")
	if err != nil || b == nil {
		t.Fatalf("back: brief %v, %v", b, err)
	}
	if !strings.Contains(text, "away mode is off") {
		t.Errorf("text: %s", text)
	}
	if len(b.AwayActions) != 1 || b.AwayActions[0].Mandate != "Retry flaky tests once." || b.AwayActions[0].Action != "retried lask" {
		t.Errorf("away actions: %+v", b.AwayActions)
	}
	if len(b.Dashboard) != 1 || b.Dashboard[0].Kind != supervisor.CmdPause {
		t.Errorf("dashboard: %+v", b.Dashboard)
	}
	if len(b.Mandates) == 0 || b.Mandates[0].Words != words || b.Mandates[0].Session != "dash" {
		t.Errorf("mandates: %+v", b.Mandates)
	}
	if _, b, err := c.SetModeBrief("quiet", ""); err != nil || b != nil {
		t.Errorf("quiet: brief %v, %v", b, err)
	}
}
