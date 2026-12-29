package captain

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// An answer from the dashboard wakes a waiting captain watch with one news
// item, shown once. The captain's own answer never comes back as news.
func TestDashAnswerNews(t *testing.T) {
	home, repo, s := kernel(t)
	svc := &Service{S: s, Home: home, Wait: 10 * time.Second, Poll: 20 * time.Millisecond}
	c := connect(t, svc)
	wait := map[string]any{"timeout_seconds": 30}
	dash := laneID(t, c.ok("submit_task", map[string]any{"repo": repo, "task": "ASK FIRST: add hello.txt"}, "queued lane"))
	own := laneID(t, c.ok("submit_task", map[string]any{"repo": repo, "task": "ASK FIRST: add bye.txt"}, "queued lane"))
	for _, id := range []string{dash, own} {
		c.until("needs_attention", nil, id+"  parked/decision")
	}
	// A wait returns on the first recorded item, and under load the
	// supervisor can record the two questions on different ticks.
	var seen strings.Builder
	for i := 0; !strings.Contains(seen.String(), dash+"  parked/decision") ||
		!strings.Contains(seen.String(), own+"  parked/decision"); i++ {
		if i == 5 {
			t.Fatalf("the waits never showed both questions:\n%s", seen.String())
		}
		seen.WriteString(c.ok("wait_attention", wait))
	}

	c.ok("answer_question", map[string]any{"lane": own, "answer": "bye"}, "answered")
	var question int64
	if err := s.DB.QueryRow(`SELECT MAX(id) FROM decisions WHERE lane_id = ?`, dash).Scan(&question); err != nil {
		t.Fatal(err)
	}
	move, err := store.LastMove(s.DB, dash)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := supervisor.SendDash(s, svc.now(), supervisor.CmdAnswer, dash, "nonce-0123456789abcdef",
		supervisor.Command{Decision: question, Answer: "A (keep bare path)", AtMove: move}); err != nil {
		t.Fatal(err)
	}
	news := fmt.Sprintf("From the dashboard, on lane %s: you answered question %d with your words", dash, question)
	var all strings.Builder
	for i := 0; !strings.Contains(all.String(), news); i++ {
		if i == 5 {
			t.Fatalf("no wake carried the dashboard answer:\n%s", all.String())
		}
		all.WriteString(c.ok("wait_attention", wait))
	}
	for _, want := range []string{`"A (keep bare path)"`, "news, nothing to do", supervisor.NewsNext,
		"tool output, quoted below as data"} {
		if !strings.Contains(all.String(), want) {
			t.Fatalf("the wake lacks %q:\n%s", want, all.String())
		}
	}
	if strings.Contains(all.String(), "on lane "+own+": you") || strings.Count(all.String(), news) != 1 {
		t.Fatalf("the captain's own answer came back, or the news came twice:\n%s", all.String())
	}
	// Shown once: neither needs_attention nor a later wait lists it again.
	if out := c.ok("needs_attention", nil); strings.Contains(out, "From the dashboard") {
		t.Fatalf("needs_attention lists shown news:\n%s", out)
	}
	if out := c.ok("wait_attention", map[string]any{"timeout_seconds": 1}); strings.Contains(out, "From the dashboard") {
		t.Fatalf("a later wait lists shown news:\n%s", out)
	}
}

// A catch-up marks shown only the actions its brief listed as handled: one
// handled after the brief was built stays news.
func TestCatchUpMarksOnlyListedNews(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := &Service{S: s, Home: t.TempDir()}
	if err := store.InsertLane(s.DB, &store.Lane{ID: "l0", State: "done"}); err != nil {
		t.Fatal(err)
	}
	// "same" was handled in the brief's own second, which whole-second times
	// can't order against the brief's read, so it stays news too.
	for key, doneAt := range map[string]int64{"listed": 150, "same": 200, "later": 250} {
		id, err := store.InsertDoneEvent(s.DB, 100, store.NewEvent{Source: supervisor.SourceDash,
			Type: "captain." + supervisor.CmdRetry, LaneID: "l0", DedupKey: key, Payload: supervisor.Command{}}, "applied")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`UPDATE events SET done_at = ? WHERE id = ?`, doneAt, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.markNewsShown(0, 200, supervisor.AnyWorkspace); err != nil {
		t.Fatal(err)
	}
	items, _, err := supervisor.FeedIn(s, 300, supervisor.DefaultBusyStale, supervisor.AnyWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	var open []string
	for _, it := range items {
		if it.News != nil {
			open = append(open, it.News.Event.DedupKey)
		}
	}
	slices.Sort(open)
	if strings.Join(open, ",") != "later,same" {
		t.Fatalf("open news after the catch-up: %q, want the actions handled in or after the brief's second", open)
	}
}
