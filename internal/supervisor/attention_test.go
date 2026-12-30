package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

func (e *env) fresh(cursor int64) ([]AttentionItem, int64) {
	e.t.Helper()
	items, next, err := NewAttention(e.sv.S, e.clk.Now(), DefaultBusyStale, cursor, AnyWorkspace)
	if err != nil {
		e.t.Fatal(err)
	}
	return items, next
}

func kinds(items []AttentionItem) string {
	var k []string
	for _, it := range items {
		k = append(k, it.Kind+":"+it.Note().Text)
	}
	return strings.Join(k, ",")
}

func TestAttentionCursor(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	e.hook(r1, adapter.HookBusy)
	if items, _ := e.fresh(0); len(items) != 0 {
		t.Fatalf("a running lane needs attention: %s", kinds(items))
	}
	e.declare(r1, worker.Declaration{Kind: worker.NeedsDecision, Question: "Which API?"})
	e.tick()
	e.tick()
	items, cur := e.fresh(0)
	if kinds(items) != "question:Which API?" || items[0].Lane.ID != id || items[0].ID != cur {
		t.Fatalf("first call: %s (cursor %d)", kinds(items), cur)
	}
	if items, again := e.fresh(cur); len(items) != 0 || again != cur {
		t.Fatalf("the same question came back: %s", kinds(items))
	}

	// Answered, relaunched and failed: the fail is new, the answered question
	// is gone.
	e.send(CmdAnswer, id, Command{Answer: "v2"})
	r2 := e.launches(2)
	e.declare(r2, worker.Declaration{Kind: worker.Fail, Note: "tests broke"})
	e.tick()
	items, cur = e.fresh(cur)
	if kinds(items) != "failed:tests broke" {
		t.Fatalf("after the fail: %s", kinds(items))
	}

	// A retry that fails again is a new occurrence, not the same item.
	e.send(CmdRetry, id, Command{})
	e.declare(e.launches(3), worker.Declaration{Kind: worker.Fail, Note: "tests broke"})
	e.tick()
	if items, _ = e.fresh(cur); kinds(items) != "failed:tests broke" {
		t.Fatalf("second fail: %s", kinds(items))
	}

	// A paused lane is listed but never recorded.
	other := e.submit("other")
	e.tick()
	e.send(CmdPause, other, Command{})
	all, _, _ := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale)
	var n int
	e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM attention WHERE lane_id = ?`, other).Scan(&n)
	if k := kinds(all); len(all) != 2 || !strings.Contains(k, "paused:") || n != 0 {
		t.Fatalf("paused: %s, %d recorded", kinds(all), n)
	}
}

// syncBuf is a log sink the notifier goroutine can write while the test reads.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	waitWithin(t, 5*time.Second, what, cond)
}

func waitWithin(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(d); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestNotifyCommand(t *testing.T) {
	dir := t.TempDir()
	out, slow := filepath.Join(dir, "notes"), filepath.Join(dir, "slow")
	os.WriteFile(slow, nil, 0o644)
	logs := &syncBuf{}
	// The first item hangs past the timeout; the rest append to out and fail.
	cmd := `if [ -e ` + slow + ` ]; then rm ` + slow + `; sleep 30; fi; cat >> ` + out + `; exit 3`
	e := newEnv(t, hooked, func(c *Config) {
		c.NotifyCmd, c.NotifyTimeout, c.Log = cmd, 3*time.Second, log.New(logs, "", 0)
	})
	e.submit("a")
	e.submit("b")
	e.tick()
	// Lanes submitted in the same second launch in either order.
	ra, rb := e.launches(2), e.ad.Launches()[0]
	a, b := ra.Spec.LaneID, rb.Spec.LaneID
	e.declare(rb, worker.Declaration{Kind: worker.Blocked, Note: "no creds"})
	start := time.Now()
	e.tick()
	// The hung command would hold a synchronous notify for the whole 3s
	// timeout. A loaded machine can make the tick itself take a second.
	if d := time.Since(start); d > 2500*time.Millisecond {
		t.Fatalf("tick waited %s on the notify command", d)
	}
	e.declare(ra, worker.Declaration{Kind: worker.NeedsDecision, Question: "Which API?"})
	e.tick()
	e.tick()

	// The second note waits out the first one's 3s timeout, and a loaded
	// machine can add seconds to that.
	waitWithin(t, 20*time.Second, "the second note", func() bool { b, _ := os.ReadFile(out); return len(b) > 0 })
	waitFor(t, "the failure logs", func() bool { return strings.Count(logs.String(), "notify: attention item") == 2 })
	raw, _ := os.ReadFile(out)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("want one note after the timed-out one, got %q", raw)
	}
	var n Note
	if err := json.Unmarshal([]byte(lines[0]), &n); err != nil || n.Kind != AttnQuestion || n.Lane != a ||
		n.Text != "Which API?" || !n.WorkerWords || n.ID == 0 {
		t.Fatalf("note %+v (%v)", n, err)
	}
	if !strings.Contains(logs.String(), "signal: killed") || !strings.Contains(logs.String(), "exit status 3") {
		t.Fatalf("logs:\n%s", logs)
	}
	var recorded []string
	rows, _ := e.sv.S.DB.Query(`SELECT lane_id || ' ' || kind FROM attention ORDER BY id`)
	for rows.Next() {
		var s string
		rows.Scan(&s)
		recorded = append(recorded, s)
	}
	rows.Close()
	if got := strings.Join(recorded, ","); got != b+" blocked,"+a+" question" {
		t.Fatalf("recorded %s", got)
	}
}

func TestAttentionSilentWorker(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.submit("task")
	e.tick()
	r := e.launches(1)
	e.hook(r, adapter.HookBusy)
	e.clk.Add(DefaultBusyStale + 60)
	e.tick()
	items, cur := e.fresh(0)
	if len(items) != 1 || items[0].Kind != AttnSilent {
		t.Fatalf("silent worker: %s", kinds(items))
	}
	// Activity and then a second silence is a new item.
	e.hook(r, adapter.HookBusy)
	e.tick()
	e.clk.Add(DefaultBusyStale + 60)
	e.tick()
	if items, _ = e.fresh(cur); len(items) != 1 || items[0].Kind != AttnSilent {
		t.Fatalf("second silence: %s", kinds(items))
	}
}

func TestAttentionUnreadMessage(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.submit("task")
	e.tick()
	r := e.launches(1)
	e.hook(r, adapter.HookBusy)
	_, cur := e.fresh(0)
	e.send(CmdSteer, r.Spec.LaneID, Command{Text: "stop and rebase"})
	for i := 0; i < 4; i++ {
		e.tick()
		if all, _, _ := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale); i < 3 && len(all) != 0 {
			t.Fatalf("listed after %d doorbell(s): %s", i+1, kinds(all))
		}
		e.clk.Add(120)
		e.tick()
	}
	items, cur := e.fresh(cur)
	if kinds(items) != "unread:the worker has not read message 1: stop and rebase" {
		t.Fatalf("after the doorbell gave up: %s", kinds(items))
	}
	worker.ReadMessages(e.sv.S, e.clk.Now(), r.Spec.Token)
	e.tick()
	if all, _, _ := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale); len(all) != 0 {
		t.Fatalf("still listed after the read: %s", kinds(all))
	}
	if items, _ := e.fresh(cur); len(items) != 0 {
		t.Fatalf("came back: %s", kinds(items))
	}
}

func TestAttentionLocalBranchReady(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitDelivery("task", devlane.DeliverLocal)
	e.tick()
	r := e.launches(1)
	e.commit(r, "a.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete})
	e.tick()
	l := e.want(id, "done")
	e.tick()
	items, _ := e.fresh(0)
	if want := "review:ready for review: branch " + l.Branch + " in " + e.repo; kinds(items) != want {
		t.Fatalf("got %s, want %s", kinds(items), want)
	}
}

// A lane whose delivery went dead is not busy: its dead event is the item,
// and the item names the lane.
func TestAttentionDeadDelivery(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, func(c *Config) { c.MaxAttempts = 1 })
	id := e.submit("task")
	e.tick()
	r := e.launches(1)
	e.commit(r, "a.txt")
	e.fg.fail = errors.New("forge down")
	e.declare(r, worker.Declaration{Kind: worker.Complete})
	e.tick()
	e.want(id, "verifying")
	items, busy, err := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale)
	if err != nil || busy != 0 || len(items) != 1 {
		t.Fatalf("busy %d, items %s, %v", busy, kinds(items), err)
	}
	n := items[0].Note()
	if items[0].Kind != AttnDead || items[0].Lane == nil || n.Lane != id || n.Title != "task" || !n.WorkerWords ||
		!strings.Contains(n.Text, "kernel.deliver went dead after 1 attempts: ") || !strings.Contains(n.Text, "forge down") {
		t.Fatalf("item %+v", n)
	}
	views, _ := Status(e.sv.S, e.clk.Now(), DefaultBusyStale)
	if len(views) != 1 || len(views[0].Dead) != 1 || views[0].Dead[0].ID != n.Event {
		t.Fatalf("status %+v", views)
	}
}

// A message the worker never read before its lane finished is shown, not lost,
// and nothing more can be sent to the done lane.
func TestAttentionUnreadWhenLaneFinishes(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitReport("Why?")
	e.tick()
	r := e.launches(1)
	e.hook(r, adapter.HookBusy)
	_, cur := e.fresh(0)
	e.send(CmdSteer, id, Command{Text: "also check X"})
	e.tick()
	if items, _ := e.fresh(cur); len(items) != 0 {
		t.Fatalf("listed before the lane ended: %s", kinds(items))
	}
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "the findings"})
	e.tick()
	e.want(id, "done")
	items, _ := e.fresh(cur)
	if got := kinds(items); got != "report:findings: the findings,unread:the lane finished before the worker read message 1: also check X" {
		t.Fatalf("items: %s", got)
	}
	if res := e.send(CmdSteer, id, Command{Text: "y"}); !strings.Contains(res, "no worker will run on it again") {
		t.Fatalf("steer a done lane: %q", res)
	}
}

// A message the doorbell gave up on stops being an item once its lane is
// closed: nothing can be done about it any more.
func TestAttentionUnreadOnClosedLane(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitReport("Why?")
	e.tick()
	r := e.launches(1)
	e.hook(r, adapter.HookBusy)
	e.send(CmdSteer, id, Command{Text: "also check X"})
	for i := 0; i <= e.sv.cfg.MaxRings; i++ {
		e.tick()
		e.clk.Add(e.sv.cfg.RingEvery)
		e.tick()
	}
	e.hook(r, adapter.HookBusy)
	if items, _, _ := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale); kinds(items) == "" {
		t.Fatal("no unread item while running")
	}
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "the findings"})
	e.tick()
	e.send(CmdCleanup, id, Command{})
	e.want(id, "closed")
	if items, _, _ := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale); len(items) != 0 {
		t.Fatalf("closed lane: %s", kinds(items))
	}
}

// A message the run's prompt carried was seen, only never acknowledged.
func TestAttentionUnacknowledgedPromptMessage(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitReport("Why?")
	if _, err := Send(e.sv.S, e.clk.Now(), CmdSteer, id, Command{Text: "also check X"}); err != nil {
		t.Fatal(err)
	}
	e.tick()
	r := e.launches(1)
	if !strings.Contains(r.Spec.Prompt, "also check X") {
		t.Fatalf("prompt %q", r.Spec.Prompt)
	}
	e.hook(r, adapter.HookBusy)
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "the findings"})
	e.tick()
	e.want(id, "done")
	items, _ := e.fresh(0)
	if got := kinds(items); got != "report:findings: the findings,unread:the lane finished without the worker "+
		"acknowledging message 1, which its prompt carried: also check X" {
		t.Fatalf("items: %s", got)
	}
}

// A message a relaunched run also ignores is news again.
func TestAttentionUnreadAgainAfterRelaunch(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	e.hook(r1, adapter.HookBusy)
	e.send(CmdSteer, id, Command{Text: "rebase"})
	ignore := func() {
		for i := 0; i < 5; i++ {
			e.tick()
			e.clk.Add(120)
			e.tick()
		}
	}
	ignore()
	items, cur := e.fresh(0)
	if len(items) != 1 || items[0].Kind != AttnUnread {
		t.Fatalf("first give-up: %s", kinds(items))
	}
	crash(t, r1)
	e.tick()
	e.tick()
	e.clk.Add(30)
	e.tick()
	r2 := e.launches(2)
	e.hook(r2, adapter.HookBusy)
	if items, _ := e.fresh(cur); len(items) != 0 {
		t.Fatalf("listed while the new run has the message: %s", kinds(items))
	}
	ignore()
	if items, _ := e.fresh(cur); len(items) != 1 || items[0].Kind != AttnUnread {
		t.Fatalf("second give-up: %s", kinds(items))
	}
}

// killEvent stores an event for the lane that has gone dead.
func (e *env) killEvent(laneID string, runID int64, key string) int64 {
	e.t.Helper()
	return e.killEventType(laneID, runID, "kernel.ring", key)
}

func (e *env) killEventType(laneID string, runID int64, typ, key string) int64 {
	e.t.Helper()
	id, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "kernel", Type: typ,
		LaneID: laneID, RunID: runID, DedupKey: key})
	if err == nil {
		_, err = e.sv.S.DB.Exec(`UPDATE events SET status = 'dead', attempts = 5, last_error = 'boom', done_at = ?
			WHERE id = ?`, e.clk.Now(), id)
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// A dead event does not hide a lane whose worker is still running, and a
// lane's dead event is listed however many newer ones other lanes have.
func TestAttentionDeadEventOnLiveLane(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submit("task")
	e.tick()
	r := e.launches(1)
	e.hook(r, adapter.HookBusy)
	mine := e.killEvent(id, e.lane(id).CurrentRunID, "old-ring")
	for i := 0; i < 25; i++ {
		e.killEvent("", 0, fmt.Sprintf("other-%d", i))
	}
	items, busy, err := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale)
	if err != nil || busy != 1 {
		t.Fatalf("busy %d, %v", busy, err)
	}
	found := false
	for _, it := range items {
		found = found || it.Event != nil && it.Event.ID == mine
	}
	if len(items) != 21 || !found {
		t.Fatalf("%d items, lane's dead event listed: %v", len(items), found)
	}
}

// The first supervisor on a database from before the attention table records
// what is already open without notifying it; later items notify, and ones
// queued at shutdown still run.
func TestNotifyFirstStartAndShutdown(t *testing.T) {
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "sleep 0.3; cat >> " + out })
	a := e.submit("a")
	e.tick()
	e.declare(e.launches(1), worker.Declaration{Kind: worker.Blocked, Note: "no creds"})
	e.tick()
	e.want(a, "parked/blocked")
	waitFor(t, "the first note", func() bool { b, _ := os.ReadFile(out); return len(b) > 0 })
	os.Remove(out)
	if _, err := e.sv.S.DB.Exec(`DROP TABLE attention`); err != nil { // as before the table existed
		t.Fatal(err)
	}
	e.reopen()
	e.tick()
	if items, _, _ := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale); len(items) != 1 {
		t.Fatalf("items %s", kinds(items))
	}
	if n, _ := store.MaxAttention(e.sv.S.DB); n == 0 {
		t.Fatal("open item not recorded")
	}
	b := e.submit("b")
	e.tick()
	e.declare(e.launches(2), worker.Declaration{Kind: worker.Blocked, Note: "no disk"})
	e.tick()
	e.want(b, "parked/blocked")
	e.sv.Close() // must wait for the queued note
	raw, _ := os.ReadFile(out)
	e.open()
	if lines := strings.Split(strings.TrimSpace(string(raw)), "\n"); len(lines) != 1 || !strings.Contains(lines[0], "no disk") {
		t.Fatalf("notes %q", raw)
	}
}

// A delivery that goes dead again after a redrive is a new item.
func TestAttentionDeadAgainAfterRedrive(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, func(c *Config) { c.MaxAttempts = 1 })
	id := e.submit("task")
	e.tick()
	r := e.launches(1)
	e.commit(r, "a.txt")
	e.fg.fail = errors.New("forge down")
	e.declare(r, worker.Declaration{Kind: worker.Complete})
	e.tick()
	items, cur := e.fresh(0)
	if len(items) != 1 || items[0].Kind != AttnDead {
		t.Fatalf("first death: %s", kinds(items))
	}
	e.clk.Add(10)
	e.send(CmdRedrive, "", Command{Event: items[0].Event.ID})
	e.tick()
	e.want(id, "verifying")
	if items, _ = e.fresh(cur); len(items) != 1 || items[0].Kind != AttnDead {
		t.Fatalf("second death: %s", kinds(items))
	}
}

// A new home whose supervisor dies before recording its first item still
// notifies it: only a database from before the attention table is seeded.
func TestNotifyFirstItemAfterCrash(t *testing.T) {
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat >> " + out })
	a := e.submit("a")
	e.tick()
	e.declare(e.launches(1), worker.Declaration{Kind: worker.Blocked, Note: "no creds"})
	if err := e.sv.drain(10); err != nil { // the tick's work, then death before its noteAttention
		t.Fatal(err)
	}
	e.want(a, "parked/blocked")
	e.reopen()
	e.tick()
	waitFor(t, "the note", func() bool { b, _ := os.ReadFile(out); return strings.Contains(string(b), "no creds") })
}

// Busy counts lanes that will move without the captain, whatever items they
// also have, and leaves out only a lane stuck on the dead event it waits on.
func TestAttentionBusyCount(t *testing.T) {
	parallelForgeTest(t)
	busy := func(e *env) int {
		e.t.Helper()
		_, n, err := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale)
		if err != nil {
			e.t.Fatal(err)
		}
		return n
	}
	t.Run("old dead event while delivery retries", func(t *testing.T) {
		e := newEnv(t, hooked, nil)
		id := e.submit("task")
		e.tick()
		r := e.launches(1)
		e.killEvent(id, e.lane(id).CurrentRunID, "old-ring")
		e.commit(r, "a.txt")
		e.fg.fail = errors.New("forge blip")
		e.declare(r, worker.Declaration{Kind: worker.Complete})
		e.tick()
		e.want(id, "verifying")
		if n := busy(e); n != 1 {
			t.Fatalf("busy %d", n)
		}
	})
	t.Run("dead run exit", func(t *testing.T) {
		e := newEnv(t, hooked, nil)
		id := e.submit("task")
		e.tick()
		e.launches(1)
		run := e.lane(id).CurrentRunID
		evID, _, err := store.InsertEvent(e.sv.S.DB, e.clk.Now(), store.NewEvent{Source: "kernel",
			Type: "kernel.run_exited", LaneID: id, RunID: run, DedupKey: fmt.Sprintf("exited:%d", run)})
		if err == nil {
			_, err = e.sv.S.DB.Exec(`UPDATE events SET status = 'dead', done_at = 1 WHERE id = ?`, evID)
		}
		if err != nil {
			t.Fatal(err)
		}
		if n := busy(e); n != 0 {
			t.Fatalf("busy %d", n)
		}
	})
	t.Run("queued lane", func(t *testing.T) {
		e := newEnv(t, hooked, func(c *Config) { c.MaxLive = 1 })
		e.submit("one")
		e.submit("two")
		e.tick()
		e.launches(1)
		if n := busy(e); n != 2 {
			t.Fatalf("busy %d", n)
		}
	})
	// Only a dead delivery while verifying, or a dead exit of the current run
	// while running, stalls a lane.
	for _, c := range []struct {
		name, typ string
		verifying bool
		oldRun    bool
	}{
		{"dead exit of an earlier run", "kernel.run_exited", false, true},
		{"dead delivery while running", "kernel.deliver", false, false},
		{"dead run exit while verifying", "kernel.run_exited", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, hooked, nil)
			id := e.submit("task")
			e.tick()
			r := e.launches(1)
			if c.verifying {
				e.commit(r, "a.txt")
				e.fg.fail = errors.New("forge blip")
				e.declare(r, worker.Declaration{Kind: worker.Complete})
				e.tick()
				e.want(id, "verifying")
			}
			run := e.lane(id).CurrentRunID
			if c.oldRun {
				run--
			}
			e.killEventType(id, run, c.typ, "dead-"+c.typ)
			if n := busy(e); n != 1 {
				t.Fatalf("busy %d", n)
			}
		})
	}
	for _, working := range []bool{false, true} {
		t.Run(fmt.Sprintf("dead idle check, worker busy again %v", working), func(t *testing.T) {
			e := newEnv(t, hooked, nil)
			id := e.submit("task")
			e.tick()
			r := e.launches(1)
			e.hook(r, adapter.HookBusy)
			e.hook(r, adapter.HookIdle)
			e.tick()
			run := e.run(e.lane(id).CurrentRunID)
			dead := e.killEventType(id, run.ID, "timer.idle_check", "dead-idle")
			if _, err := e.sv.S.DB.Exec(`UPDATE events SET payload = ? WHERE id = ?`,
				fmt.Sprintf(`{"hook_event":%d}`, run.LastHookEvent), dead); err != nil {
				t.Fatal(err)
			}
			if working {
				e.hook(r, adapter.HookBusy)
				e.tick()
			}
			if n, want := busy(e), map[bool]int{false: 0, true: 1}[working]; n != want {
				t.Fatalf("busy %d, want %d", n, want)
			}
		})
	}
	for _, seen := range []bool{false, true} {
		t.Run(fmt.Sprintf("dead launch check, hook seen %v", seen), func(t *testing.T) {
			e := newEnv(t, hooked, nil)
			id := e.submit("task")
			e.tick()
			r := e.launches(1)
			e.killEventType(id, e.lane(id).CurrentRunID, "timer.launch_grace", "dead-grace")
			if seen {
				e.hook(r, adapter.HookBusy)
				e.tick()
			}
			if n, want := busy(e), map[bool]int{false: 0, true: 1}[seen]; n != want {
				t.Fatalf("busy %d, want %d", n, want)
			}
		})
	}
	t.Run("running worker with an unread message", func(t *testing.T) {
		e := newEnv(t, hooked, nil)
		id := e.submit("task")
		e.tick()
		r := e.launches(1)
		e.hook(r, adapter.HookBusy)
		e.send(CmdSteer, id, Command{Text: "rebase"})
		for i := 0; i <= e.sv.cfg.MaxRings; i++ {
			e.tick()
			e.clk.Add(e.sv.cfg.RingEvery)
			e.tick()
		}
		e.hook(r, adapter.HookBusy)
		e.want(id, "running")
		items, n, _ := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale)
		if kinds(items) == "" || items[0].Kind != AttnUnread || n != 1 {
			t.Fatalf("busy %d, items %s", n, kinds(items))
		}
	})
}

// exited reports whether pid is gone or a zombie waiting to be reaped.
func exited(pid string) bool {
	b, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return true
	}
	f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	return len(f) == 0 || f[0] == "Z"
}

func TestNotifyStopBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &syncBuf{}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		n := &notifier{timeout: 500 * time.Millisecond, logf: log.New(logs, "", 0).Printf,
			queue: make(chan Note, 64), done: make(chan struct{}), ctx: ctx, cancel: cancel}
		var ran []int64
		go n.serve(func(note Note) {
			ran = append(ran, note.ID)
			<-n.ctx.Done()
		})
		for i := int64(1); i <= 4; i++ {
			n.send(Note{ID: i})
		}
		synctest.Wait()
		start := time.Now()
		n.stop()
		if d := time.Since(start); d != n.timeout {
			t.Fatalf("stop took %s, want exactly %s", d, n.timeout)
		}
		if len(ran) != 1 || ran[0] != 1 {
			t.Fatalf("ran %v, want only the first note", ran)
		}
		if !strings.Contains(logs.String(), "3 attention item(s) not sent") {
			t.Fatalf("logs %q", logs.String())
		}
		select {
		case <-n.done:
		default:
			t.Fatal("stop returned before the notifier finished")
		}
	})
}

// Keep real process cleanup separate from the virtual-time stop budget.
func TestNotifyTimeoutKillsGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	logs := &syncBuf{}
	logf := log.New(logs, "", 0).Printf
	n := startNotifier("sleep 30 & echo $! > "+pidFile+"; sleep 30", 500*time.Millisecond, func(format string, args ...any) {
		if strings.Contains(format, "attention item %d:") {
			// A slow log write must not count against the stop budget assertion.
			time.Sleep(1200 * time.Millisecond)
		}
		logf(format, args...)
	})
	for i := int64(1); i <= 4; i++ {
		n.send(Note{ID: i})
	}
	waitFor(t, "the first command's child", func() bool { b, _ := os.ReadFile(pidFile); return len(b) > 0 })
	b, _ := os.ReadFile(pidFile)
	child := strings.TrimSpace(string(b))
	stopped := make(chan struct{})
	go func() {
		n.stop()
		close(stopped)
	}()
	waitFor(t, "the notifier to stop after logging", func() bool {
		select {
		case <-stopped:
			return true
		default:
			return false
		}
	})
	if !strings.Contains(logs.String(), "not sent") {
		t.Fatalf("logs %q", logs.String())
	}
	waitFor(t, "the child of the timed-out command to die", func() bool { return exited(child) })
}

// No notify command outlives stop: the supervisor exits right after it, and
// nothing would then kill a command at its timeout.
func TestNotifyStopKillsRunning(t *testing.T) {
	dir := t.TempDir()
	pids, release := filepath.Join(dir, "pids"), filepath.Join(dir, "release")
	// The first command waits for the test's release, given once stop has
	// begun, so the second starts during stop's wait and its own timeout
	// falls after stop's: only stop can end it in time. Fixed sleeps here
	// raced the 2s wait on a loaded machine.
	logs := &syncBuf{}
	n := startNotifier("echo $$ >> "+pids+`; if [ "$(wc -l < `+pids+`)" -eq 1 ]; then `+
		`while [ ! -e `+release+` ]; do sleep 0.02; done; else sleep 30; fi`,
		3*time.Second, func(f string, a ...any) { fmt.Fprintf(logs, f+"\n", a...) })
	for i := int64(1); i <= 4; i++ {
		n.send(Note{ID: i})
	}
	waitFor(t, "the first command to start", func() bool {
		b, _ := os.ReadFile(pids)
		return len(strings.Fields(string(b))) == 1
	})
	stopped := make(chan struct{})
	go func() {
		n.stop()
		close(stopped)
	}()
	time.Sleep(100 * time.Millisecond) // let stop close the queue and start its wait
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second command to start", func() bool {
		b, _ := os.ReadFile(pids)
		return len(strings.Fields(string(b))) == 2
	})
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("stop never returned")
	}
	select {
	case <-n.done:
	default:
		t.Fatal("stop returned before the running command was reaped")
	}
	if !strings.Contains(logs.String(), "not sent") {
		t.Fatalf("stop didn't end its wait by killing the command: %q", logs.String())
	}
	b, _ := os.ReadFile(pids)
	if len(strings.Fields(string(b))) != 2 {
		t.Fatalf("ran %q, want 2 commands", b)
	}
	for _, pid := range strings.Fields(string(b)) {
		if !exited(pid) {
			t.Fatalf("command %s still runs after stop (ran %q)", pid, b)
		}
	}
}

// NewAttention returns items in the order they were recorded, though
// Attention lists dead events newest first.
func TestNewAttentionOldestFirst(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	first := e.killEvent("", 0, "first")
	e.tick()
	second := e.killEvent("", 0, "second")
	e.tick()
	items, _, err := NewAttention(e.sv.S, e.clk.Now(), DefaultBusyStale, 0, AnyWorkspace)
	if err != nil || len(items) != 2 || items[0].Event.ID != first || items[1].Event.ID != second {
		t.Fatalf("%v %s", err, kinds(items))
	}
}

// Away and quiet modes keep a silent worker from the notify command; it is
// recorded all the same, so it never arrives late. The mode lives in the
// store, so a restarted supervisor keeps it.
func TestNotifyHoldsSilentWhileAway(t *testing.T) {
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat >> " + out })
	if known, on, err := store.LeaderNotify(e.sv.S.DB); err != nil || !known || !on {
		t.Fatalf("notify meta: %v %v %v", known, on, err)
	}
	if err := store.SetPresence(e.sv.S.DB, store.Presence{Mode: store.Away, Since: e.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	e.submit("quiet one")
	e.submit("asks")
	e.tick()
	ra, rb := e.launches(2), e.ad.Launches()[0]
	silent, ask := ra, rb
	if strings.Contains(ra.Spec.Prompt, "asks") {
		silent, ask = rb, ra
	}
	e.declare(ask, worker.Declaration{Kind: worker.NeedsDecision, Question: "Which API?"})
	e.tick()
	e.hook(silent, adapter.HookBusy)
	e.clk.Add(DefaultBusyStale + 60)
	e.tick()
	waitFor(t, "the question", func() bool { b, _ := os.ReadFile(out); return strings.Contains(string(b), "Which API?") })

	e.reopen()
	e.hook(silent, adapter.HookBusy)
	e.tick()
	e.clk.Add(DefaultBusyStale + 60)
	e.tick()
	if err := store.SetPresence(e.sv.S.DB, store.Presence{Mode: store.Present}); err != nil {
		t.Fatal(err)
	}
	e.hook(silent, adapter.HookBusy)
	e.tick()
	e.clk.Add(DefaultBusyStale + 60)
	e.tick()
	waitFor(t, "the silence after the user is back", func() bool {
		b, _ := os.ReadFile(out)
		return strings.Contains(string(b), `"kind":"silent"`)
	})
	raw, _ := os.ReadFile(out)
	if n := strings.Count(string(raw), `"kind":"silent"`); n != 1 || strings.Count(string(raw), "\n") != 2 {
		t.Fatalf("want the question and one silence, got:\n%s", raw)
	}
	var silences int
	e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM attention WHERE kind = 'silent'`).Scan(&silences)
	if silences != 3 {
		t.Fatalf("recorded %d silences, want 3", silences)
	}
}

// Away in one workspace holds only its own silent workers: another
// workspace's still reach the notify command.
func TestNotifyHoldsSilentPerWorkspace(t *testing.T) {
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat >> " + out })
	e.submit("mai work")
	e.submit("oss work")
	e.tick()
	ra, rb := e.launches(2), e.ad.Launches()[0]
	mai, oss := ra, rb
	if strings.Contains(rb.Spec.Prompt, "mai work") {
		mai, oss = rb, ra
	}
	for ws, r := range map[int64]*stub.Run{1: mai, 2: oss} {
		if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET workspace_id = ? WHERE id = ?`, ws, r.Spec.LaneID); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetPresence(e.sv.S.DB, store.Presence{Workspace: 1, Mode: store.Away, Since: e.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	e.hook(mai, adapter.HookBusy)
	e.hook(oss, adapter.HookBusy)
	e.clk.Add(DefaultBusyStale + 60)
	e.tick()
	waitFor(t, "oss's silence", func() bool { b, _ := os.ReadFile(out); return strings.Contains(string(b), oss.Spec.LaneID) })
	var silences int
	e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM attention WHERE kind = 'silent'`).Scan(&silences)
	if raw, _ := os.ReadFile(out); silences != 2 || strings.Contains(string(raw), mai.Spec.LaneID) {
		t.Fatalf("recorded %d silences, want 2, and sent only oss's:\n%s", silences, raw)
	}
}

// A workspace's memory over budget follows that workspace's mode, not
// default's: mai away holds mai's item, and default away doesn't.
func TestNotifyHoldsMemoryPerWorkspace(t *testing.T) {
	for _, away := range []string{"mai", "default"} {
		t.Run(away+" away", func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "notes")
			e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat >> " + out })
			ids := map[string]int64{"default": 0, "mai": e.addWorkspace("mai"), "oss": e.addWorkspace("oss")}
			if err := store.SetPresence(e.sv.S.DB, store.Presence{Workspace: ids[away], Mode: store.Away,
				Since: e.clk.Now()}); err != nil {
				t.Fatal(err)
			}
			// oss is present, so its item is sent either way: once it arrives,
			// mai's has been decided too.
			for _, ws := range []string{"mai", "oss"} {
				for i := 0; i < 5; i++ {
					if _, err := memory.Add(e.sv.S.DB, e.clk.Now(), memory.Note{Scope: memory.Workspace,
						WorkspaceID: ids[ws], Text: ws + strings.Repeat(string(rune('a'+i)), 900)}); err != nil {
						t.Fatal(err)
					}
				}
			}
			e.tick()
			sent := func() int {
				b, _ := os.ReadFile(out)
				return strings.Count(string(b), `"kind":"`+AttnMemory+`"`)
			}
			want := map[string]int{"mai": 1, "default": 2}[away]
			waitFor(t, "the memory items", func() bool { return sent() >= want })
			var recorded int
			e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM attention WHERE kind = ?`, AttnMemory).Scan(&recorded)
			if raw, _ := os.ReadFile(out); recorded != 2 || sent() != want {
				t.Fatalf("recorded %d memory items, want 2, and sent %d, want %d:\n%s", recorded, sent(), want, raw)
			}
		})
	}
}

// Every supervisor records whether it has a notify command, so captain tools
// can tell one that knows away mode from an older build.
func TestNotifyMetaWithoutCommand(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	if known, on, err := store.LeaderNotify(e.sv.S.DB); err != nil || !known || on {
		t.Fatalf("notify meta: %v %v %v", known, on, err)
	}
	// A later leader that writes nothing (an older build) is not this one.
	store.BumpEpoch(e.sv.S.DB, store.Leader{PID: 1})
	if known, _, err := store.LeaderNotify(e.sv.S.DB); err != nil || known {
		t.Fatalf("an older leader taken for this one: %v %v", known, err)
	}
}

// A message from the dashboard is an item the next tick records, pushed even
// in away and quiet mode since the user sent it, and the reply closes it.
func TestDashMessageAttention(t *testing.T) {
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat >> " + out })
	for _, mode := range []string{store.Away, store.Quiet} {
		if it := (AttentionItem{Kind: AttnDashMessage}); it.Held(mode) {
			t.Fatalf("a dash message is held in %s mode", mode)
		}
	}
	if err := store.SetPresence(e.sv.S.DB, store.Presence{Mode: store.Away, Since: e.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	id, err := store.AddCaptainMessage(e.sv.S.DB, "pause the docs lane", e.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	items, cur := e.fresh(0)
	if kinds(items) != "dash_message:pause the docs lane" || items[0].Message.ID != id || items[0].Lane != nil {
		t.Fatalf("after the message: %s", kinds(items))
	}
	if n := items[0].Note(); n.Message != id || n.WorkerWords {
		t.Fatalf("note = %+v", n)
	}
	waitFor(t, "the message in away mode", func() bool {
		b, _ := os.ReadFile(out)
		return strings.Contains(string(b), `"kind":"dash_message"`)
	})
	if err := store.ReplyCaptainMessage(e.sv.S.DB, id, "paused it", e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if items, _ := e.fresh(0); len(items) != 0 {
		t.Fatalf("still open after the reply: %s", kinds(items))
	}
	if items, _ := e.fresh(cur); len(items) != 0 {
		t.Fatalf("new after the reply: %s", kinds(items))
	}
}

// An unbound session reads with AnyWorkspace and sees every message,
// stamped with a workspace or with none. AnyWorkspace is a filter and
// store.NoWorkspace a stamp: if they were equal again, a filter that compared
// a stamp with ws would take an unbound session for "no workspace" and hide
// every stamped message from it.
func TestAnyWorkspaceIsNotNoWorkspace(t *testing.T) {
	if AnyWorkspace == store.NoWorkspace {
		t.Fatalf("AnyWorkspace and store.NoWorkspace are both %d", AnyWorkspace)
	}
	e := newEnv(t, hooked, nil)
	for ws, text := range map[int64]string{store.NoWorkspace: "to all", 0: "to default", 5: "to five"} {
		if _, err := store.AddCaptainMessageIn(e.sv.S.DB, text, ws, e.clk.Now()); err != nil {
			t.Fatal(err)
		}
	}
	items, _, err := AttentionIn(e.sv.S, e.clk.Now(), DefaultBusyStale, AnyWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		if it.Message != nil {
			got = append(got, it.Message.Text)
		}
	}
	slices.Sort(got)
	if want := []string{"to all", "to default", "to five"}; !slices.Equal(got, want) {
		t.Errorf("an unbound session sees messages %q, want %q", got, want)
	}
}

// A message stamped with a workspace wakes only a watch of that workspace
// or of every workspace. An unstamped one wakes every watch.
func TestDashMessageWorkspace(t *testing.T) {
	e := newEnv(t, hooked, nil)
	for _, m := range []struct {
		text string
		ws   int64
	}{{"to all", store.NoWorkspace}, {"to default", 0}, {"to five", 5}} {
		if _, err := store.AddCaptainMessageIn(e.sv.S.DB, m.text, m.ws, e.clk.Now()); err != nil {
			t.Fatal(err)
		}
	}
	e.tick()
	for ws, want := range map[int64]string{
		AnyWorkspace: "dash_message:to all,dash_message:to default,dash_message:to five",
		0:            "dash_message:to all,dash_message:to default",
		5:            "dash_message:to all,dash_message:to five",
		9:            "dash_message:to all",
	} {
		items, _, err := NewAttention(e.sv.S, e.clk.Now(), DefaultBusyStale, 0, ws)
		if err != nil {
			t.Fatal(err)
		}
		if got := kinds(items); got != want {
			t.Errorf("watch of workspace %d wakes on %q, want %q", ws, got, want)
		}
	}
}

// Answers to a doc raise one item per send, pushed in away mode, that a
// read closes. A send after the read is news again, and a doc stamped with
// another workspace stays out of that workspace's watch.
func TestDocAnswerAttention(t *testing.T) {
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat >> " + out })
	if err := store.SetPresence(e.sv.S.DB, store.Presence{Mode: store.Away, Since: e.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	d, err := store.AddDoc(e.sv.S.DB, store.Doc{WorkspaceID: 5, Name: "plan.md", Path: "/p/plan.md", Body: "# P\n"},
		e.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	if items, _ := e.fresh(0); len(items) != 0 {
		t.Fatalf("unanswered doc: %s", kinds(items))
	}
	send := func() {
		t.Helper()
		if err := store.AnswerDoc(e.sv.S.DB, d.ID, store.DocAnswers{Sha: d.Sha256, Picks: map[int]int{1: 1}},
			e.clk.Now()); err != nil {
			t.Fatal(err)
		}
		e.tick()
	}
	send()
	items, cur := e.fresh(0)
	want := "doc_answer:the user answered doc 1 (plan.md, revision 1) from the dashboard"
	if kinds(items) != want || items[0].Doc.ID != d.ID || items[0].Lane != nil {
		t.Fatalf("after the send: %s", kinds(items))
	}
	if n := items[0].Note(); n.Doc != d.ID || n.WorkerWords {
		t.Fatalf("note = %+v", n)
	}
	waitFor(t, "the doc answer in away mode", func() bool {
		b, _ := os.ReadFile(out)
		return strings.Contains(string(b), `"kind":"doc_answer"`)
	})
	for ws, n := range map[int64]int{AnyWorkspace: 1, 5: 1, 0: 0} {
		if got, _, _ := AttentionIn(e.sv.S, e.clk.Now(), DefaultBusyStale, ws); len(got) != n {
			t.Errorf("workspace %d sees %s, want %d item(s)", ws, kinds(got), n)
		}
	}
	got, _ := store.GetDoc(e.sv.S.DB, d.ID)
	if err := store.MarkDocRead(e.sv.S.DB, d.ID, got.AnsweredAt); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if items, _ := e.fresh(0); len(items) != 0 {
		t.Fatalf("still open after the read: %s", kinds(items))
	}
	send()
	if items, _ := e.fresh(cur); kinds(items) != want {
		t.Fatalf("a send after the read: %s", kinds(items))
	}
}
