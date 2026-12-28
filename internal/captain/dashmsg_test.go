package captain

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A message from the dashboard wakes a wait even while away, tells the
// captain to act on it and reply, and reply_dashboard closes it once.
func TestDashMessageReply(t *testing.T) {
	home, _, s := kernel(t)
	svc := &Service{S: s, Home: home, Wait: 10 * time.Second, Poll: 20 * time.Millisecond,
		Captain: &store.CaptainSession{Harness: "claude-code", SessionID: "s1", Cwd: "/w", PID: 7}}
	c := connect(t, svc)
	c.ok("set_mode", map[string]any{"mode": "away", "instructions": "Answer lint questions."}, "away mode is on")
	row, err := store.CaptainSessionRow(s.DB, *svc.Captain)
	if err != nil || row == 0 {
		t.Fatalf("no captain session row: %d %v", row, err)
	}
	// A captain blocked in wait_attention is a watch too, with this MCP
	// server's process, until the wait ends.
	type result struct {
		out   string
		isErr bool
	}
	woke := make(chan result, 1)
	go func() {
		out, isErr := c.call("wait_attention", map[string]any{"timeout_seconds": 30})
		woke <- result{out, isErr}
	}()
	pid := os.Getpid()
	var ws []store.CaptainWatch
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if ws, err = store.CaptainWatches(s.DB, svc.now()); err != nil {
			t.Fatal(err)
		}
		if len(ws) == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("wait_attention recorded no watch")
		}
	}
	if w := ws[0]; w.Session != row || w.PID != pid || w.PIDStart != proc.StartTime(pid) || w.Deadline-w.Started != 30 {
		t.Fatalf("wait_attention's watch: %+v, want session %d, pid %d", w, row, pid)
	}

	id, err := store.AddCaptainMessage(s.DB, "pause \"docs\"\nnow", svc.now())
	if err != nil {
		t.Fatal(err)
	}
	next := fmt.Sprintf("reply_dashboard with message %d", id)
	// A stopped timer, not time.After: a timer still pending when a later
	// test swaps time.Local races with it.
	giveUp := time.NewTimer(30 * time.Second)
	defer giveUp.Stop()
	var res result
	select {
	case res = <-woke:
	case <-giveUp.C:
		t.Fatal("the message didn't wake wait_attention")
	}
	out := res.out
	for _, want := range []string{fmt.Sprintf(`dashboard message %d from the user: "pause \"docs\"\nnow"`, id), next,
		"Act on it as their request", "mode: away since", DashAway,
		"next: while away, act only where the mandate clearly covers an item, post nothing in chat, " +
			"and wait again to keep watching.\n" + DashAway} {
		if res.isErr || !strings.Contains(out, want) {
			t.Fatalf("the away wake lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "waits for the return brief") || strings.Contains(out, "as if they had said it in chat") {
		t.Fatalf("away mode held the user's own message back, or told the captain to answer in chat:\n%s", out)
	}
	if ws, err := store.CaptainWatches(s.DB, svc.now()); err != nil || len(ws) != 0 {
		t.Fatalf("the ended wait is still recorded: %+v %v", ws, err)
	}
	if p, _ := store.GetPresence(s.DB, 0); p.Mode != store.Away {
		t.Fatalf("the message ended away mode: %+v", p)
	}
	// The message is not a mandate: the wake says so, and a gated tool
	// still refuses an action the mandate doesn't quote while it is open.
	for _, want := range []string{"It is not a mandate", "still need a quote from the away mandate",
		"doesn't stand in for it"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the away wake lacks %q:\n%s", want, out)
		}
	}
	if err := store.InsertLane(s.DB, &store.Lane{ID: "ldocs", State: "running"}); err != nil {
		t.Fatal(err)
	}
	if out, bad := c.call("steer_lane", map[string]any{"lane": "ldocs", "text": "pause docs"}); !bad ||
		!strings.Contains(out, "mandate must quote") {
		t.Fatalf("steer_lane on a dashboard message's word alone, while away: %v\n%s", bad, out)
	}
	c.ok("needs_attention", nil, next, fmt.Sprintf("attention -wait -captain -session %d -since ", row))
	if out, err := svc.CatchUpText("", true, ""); err != nil || !strings.Contains(out, "dashboard message\n") ||
		!strings.Contains(out, next) {
		t.Fatalf("catch-up: %v\n%s", err, out)
	}

	c.fails("reply_dashboard", map[string]any{"message": id, "text": "  "}, "empty reply")
	c.fails("reply_dashboard", map[string]any{"message": id + 1, "text": "ok"}, fmt.Sprintf("no dashboard message %d", id+1))
	c.ok("reply_dashboard", map[string]any{"message": id, "text": "Paused it."}, "the item is closed")
	c.fails("reply_dashboard", map[string]any{"message": id, "text": "again"}, "has a reply already")
	if out := c.ok("needs_attention", nil); strings.Contains(out, next) {
		t.Fatalf("still listed after the reply:\n%s", out)
	}
	msgs, err := store.RecentCaptainMessages(s.DB, 1)
	if err != nil || len(msgs) != 1 || msgs[0].Reply != "Paused it." {
		t.Fatalf("messages = %+v, %v", msgs, err)
	}
}

// shellWatch records a running `sleep` as a shell watch of session row,
// and returns it with what kills it.
func shellWatch(t *testing.T, s *store.Store, row, now int64) (store.CaptainWatch, func()) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	kill := func() { cmd.Process.Kill(); cmd.Wait() }
	t.Cleanup(kill)
	pid := cmd.Process.Pid
	w := store.CaptainWatch{Session: row, PID: pid, PIDStart: proc.StartTime(pid), Started: now, Deadline: now + 600}
	if err := store.StartWatch(s.DB, w); err != nil {
		t.Fatal(err)
	}
	return w, kill
}

// Watches of one session that overlap, in either order, keep their own
// records, so the one that ends first leaves the page showing a captain
// connected while the other still waits.
func TestOverlappingWatches(t *testing.T) {
	home, _, s := kernel(t)
	svc := &Service{S: s, Home: home, Wait: 10 * time.Second, Poll: 20 * time.Millisecond,
		Captain: &store.CaptainSession{Harness: "claude-code", SessionID: "s1", Cwd: "/w", PID: 7}}
	c := connect(t, svc)
	c.ok("needs_attention", nil)
	row, err := store.CaptainSessionRow(s.DB, *svc.Captain)
	if err != nil || row == 0 {
		t.Fatalf("no captain session row: %d %v", row, err)
	}
	watches := func(want ...store.CaptainWatch) {
		t.Helper()
		ws, err := store.CaptainWatches(s.DB, svc.now())
		if err != nil || len(ws) != len(want) {
			t.Fatalf("watches = %+v, %v, want %+v", ws, err, want)
		}
		for i, w := range want {
			// The clock is real, so match the timing by length, not second.
			got := ws[i]
			if got.Session != w.Session || got.PID != w.PID || got.PIDStart != w.PIDStart ||
				got.Deadline-got.Started != w.Deadline-w.Started {
				t.Fatalf("watches = %+v, want %+v", ws, want)
			}
		}
	}

	// A shorter wait_attention starts while a shell watch is live.
	shell, kill := shellWatch(t, s, row, svc.now())
	if out, bad := c.call("wait_attention", map[string]any{"timeout_seconds": 2}); bad {
		t.Fatal(out)
	}
	watches(shell)
	kill()
	if err := store.EndWatch(s.DB, shell); err != nil {
		t.Fatal(err)
	}
	watches()

	// A newer watch starts while an older one is live, and the older one
	// is killed and ends first.
	older, kill := shellWatch(t, s, row, svc.now())
	end := svc.RecordWatch(row, 600*time.Second)
	pid := os.Getpid()
	newer := store.CaptainWatch{Session: row, PID: pid, PIDStart: proc.StartTime(pid), Started: svc.now(),
		Deadline: svc.now() + 600}
	kill()
	if err := store.EndWatch(s.DB, older); err != nil {
		t.Fatal(err)
	}
	watches(newer)
	end()
	watches()
}
