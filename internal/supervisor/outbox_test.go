package supervisor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// notes lists the outbox as "kind state attempts", oldest first.
func (e *env) notes() string {
	e.t.Helper()
	var got []string
	q, err := e.sv.S.DB.Query(`SELECT kind || ' ' || state || ' ' || attempts FROM outbox ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer q.Close()
	for q.Next() {
		var s string
		q.Scan(&s)
		got = append(got, s)
	}
	return strings.Join(got, ",")
}

// overBudget puts workspace ws's memory over its budget, which opens a
// memory_budget item with no lane.
func (e *env) overBudget(ws int64) {
	e.t.Helper()
	for i := 0; i < 5; i++ {
		if _, err := memory.Add(e.sv.S.DB, e.clk.Now(), memory.Note{Scope: memory.Workspace, WorkspaceID: ws,
			Text: strings.Repeat(string(rune('a'+i)), 900)}); err != nil {
			e.t.Fatal(err)
		}
	}
}

// question has a new lane ask a question and handles it, without the
// tick's noteAttention.
func (e *env) question(task, q string) {
	e.t.Helper()
	e.submit(task)
	e.tick()
	r := e.ad.Launches()[len(e.ad.Launches())-1]
	e.declare(r, worker.Declaration{Kind: worker.NeedsDecision, Question: q})
	if err := e.sv.drain(10); err != nil {
		e.t.Fatal(err)
	}
}

// A new item is recorded with its note in one step, so a supervisor that
// dies right after sends it on the next start, once. A held item's note
// waits as held.
func TestOutboxEnqueue(t *testing.T) {
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat >> " + out })
	work := e.addWorkspace("work")
	if err := store.SetPresence(e.sv.S.DB, store.Presence{Workspace: work, Mode: store.Away,
		Since: e.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	e.overBudget(work)
	e.question("a", "Which API?")
	if err := e.sv.noteAttention(); err != nil { // then death before dispatchNotes
		t.Fatal(err)
	}
	if got := e.notes(); got != AttnMemory+" held 0,"+AttnQuestion+" pending 0" {
		t.Fatalf("outbox %s", got)
	}
	e.reopen()
	e.tick()
	e.sendNotes()
	e.tick()
	if got := e.notes(); got != AttnMemory+" held 0,"+AttnQuestion+" sent 1" {
		t.Fatalf("outbox %s", got)
	}
	if raw, _ := os.ReadFile(out); strings.Count(string(raw), "Which API?") != 1 || strings.Count(string(raw), "\n") != 1 {
		t.Fatalf("sent:\n%s", raw)
	}
}

// Without a notify command nothing goes in the outbox.
func TestOutboxWithoutCommand(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	e.question("a", "Which API?")
	e.tick()
	if n, _ := store.MaxAttention(e.sv.S.DB); n == 0 {
		t.Fatal("question not recorded")
	}
	if got := e.notes(); got != "" {
		t.Fatalf("outbox %s", got)
	}
}

// More notes than the old 64-slot queue held all go out, in order.
func TestOutboxOrder(t *testing.T) {
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat >> " + out })
	e.tick()
	for i := 0; i < 100; i++ {
		key := fmt.Sprintf("k%d", i)
		if _, _, err := store.EnqueueNote(e.sv.S.DB, e.clk.Now(), store.OutboxRow{Key: key, Kind: "test",
			Body: fmt.Sprint(i), State: store.NotePending}); err != nil {
			t.Fatal(err)
		}
		e.sv.openKeys[key] = true
	}
	if err := e.sv.dispatchNotes(); err != nil {
		t.Fatal(err)
	}
	e.sendNotes()
	raw, _ := os.ReadFile(out)
	lines := strings.Fields(string(raw))
	if len(lines) != 100 {
		t.Fatalf("sent %d notes, want 100", len(lines))
	}
	for i, l := range lines {
		if l != fmt.Sprint(i) {
			t.Fatalf("note %d is %s:\n%s", i, l, raw)
		}
	}
}

// A note whose item closed before its turn isn't news: it is expired, not
// sent.
func TestOutboxExpire(t *testing.T) {
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat >> " + out })
	e.question("a", "Which API?")
	if err := e.sv.noteAttention(); err != nil {
		t.Fatal(err)
	}
	e.sv.openKeys = map[string]bool{} // as if answered by the next tick
	if err := e.sv.dispatchNotes(); err != nil {
		t.Fatal(err)
	}
	if got := e.notes(); got != AttnQuestion+" expired 0" {
		t.Fatalf("outbox %s", got)
	}
	if raw, _ := os.ReadFile(out); len(raw) != 0 {
		t.Fatalf("sent %s", raw)
	}
}

// A send cut off by a stop, or left sending by a crash, may have reached the
// user, so it isn't run again on its own: it is unknown.
func TestOutboxCrashMidSend(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	e := newEnv(t, hooked, func(c *Config) {
		c.NotifyCmd, c.NotifyTimeout = "echo >> "+ran+"; sleep 30", time.Second
	})
	e.question("a", "Which API?")
	e.tick()
	waitFor(t, "the command to start", func() bool { b, _ := os.ReadFile(ran); return len(b) > 0 })
	e.reopen()
	if got := e.notes(); got != AttnQuestion+" unknown 1" {
		t.Fatalf("after a stop mid-send: %s", got)
	}
	// A leader that died mid-send leaves the note sending.
	if _, err := e.sv.S.DB.Exec(`UPDATE outbox SET state = 'sending'`); err != nil {
		t.Fatal(err)
	}
	e.reopen()
	e.tick()
	e.sendNotes()
	r, err := store.GetNote(e.sv.S.DB, 1)
	if err != nil || r.State != store.NoteUnknown || !strings.Contains(r.LastError, "stopped during the send") {
		t.Fatalf("after a crash mid-send: %+v %v", r, err)
	}
	if b, _ := os.ReadFile(ran); strings.Count(string(b), "\n") != 1 {
		t.Fatalf("the command ran %d times", strings.Count(string(b), "\n"))
	}
}

// A note out of attempts is a notify_failed item for the captain, which
// never goes to the notify command itself.
func TestNotifyFailedItem(t *testing.T) {
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "echo no route; exit 1" })
	e.question("a", "Which API?")
	for i := 0; i < 6; i++ {
		e.tick()
		e.sendNotes()
		e.clk.Add(15 * 60)
	}
	e.tick()
	if got := e.notes(); got != AttnQuestion+" failed 6" {
		t.Fatalf("outbox %s", got)
	}
	items, _, err := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale)
	if err != nil {
		t.Fatal(err)
	}
	var failed []Note
	for _, it := range items {
		if it.Kind == AttnNotifyFailed {
			failed = append(failed, it.Note())
		}
	}
	if len(failed) != 1 || !failed[0].WorkerWords ||
		!strings.Contains(failed[0].Text, "failed 6 time(s) to send note 1, the question item") ||
		!strings.HasSuffix(failed[0].Text, "exit status 1: no route") {
		t.Fatalf("notify_failed items %+v", failed)
	}
	var recorded int
	e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM attention WHERE kind = ?`, AttnNotifyFailed).Scan(&recorded)
	if recorded != 1 {
		t.Fatalf("recorded %d notify_failed items, want 1", recorded)
	}
}

// Run sends a burst of notes back to back between ticks, not one per tick.
func TestOutboxRunSendsBurst(t *testing.T) {
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat >> " + out })
	// Three items at once, with no tick in between to send any of them.
	for _, ws := range []string{"w1", "w2", "w3"} {
		e.overBudget(e.addWorkspace(ws))
	}
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan error, 1)
	go func() { ran <- e.sv.Run(ctx, time.Hour) }() // one tick, then only the waits between ticks
	// The command writes the third note a moment before Run records it.
	want := strings.Repeat(AttnMemory+" sent 1,", 2) + AttnMemory + " sent 1"
	waitFor(t, "all three notes sent", func() bool { return e.notes() == want })
	cancel()
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(out); strings.Count(string(raw), "\n") != 3 {
		t.Fatalf("the command got:\n%s", raw)
	}
}

// A note's notify_failed item belongs to its lane's or memory scope's
// workspace, and one with neither to every workspace.
func TestNoteIn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		r    store.OutboxRow
		ws   int64
		want bool
	}{
		{store.OutboxRow{LaneID: "l1", WorkspaceID: 2}, 2, true},
		{store.OutboxRow{LaneID: "l1", WorkspaceID: 2}, 0, false},
		{store.OutboxRow{LaneID: "l1", WorkspaceID: 2}, AnyWorkspace, true},
		{store.OutboxRow{LaneID: "l1"}, 3, false},
		{store.OutboxRow{WorkspaceID: 2}, 3, false},
		{store.OutboxRow{}, 3, true},
	} {
		if got := NoteIn(&c.r, c.ws); got != c.want {
			t.Errorf("NoteIn(%+v, %d) = %v, want %v", c.r, c.ws, got, c.want)
		}
	}
}

// A dashboard message or an answered doc stamped with a workspace puts its
// note in that workspace, so a failed note's item lists only there. An
// unstamped one's note is default's, which every workspace lists.
func TestOutboxDashMessageWorkspace(t *testing.T) {
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat > /dev/null" })
	for _, ws := range []int64{5, store.NoWorkspace} {
		if _, err := store.AddCaptainMessageIn(e.sv.S.DB, fmt.Sprint("to ", ws), ws, e.clk.Now()); err != nil {
			t.Fatal(err)
		}
	}
	d, err := store.AddDoc(e.sv.S.DB, store.Doc{WorkspaceID: 5, Name: "plan.md", Path: "/p/plan.md", Body: "# P\n"},
		e.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AnswerDoc(e.sv.S.DB, d.ID, store.DocAnswers{Sha: d.Sha256, Picks: map[int]int{1: 1}},
		e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.sv.noteAttention(); err != nil {
		t.Fatal(err)
	}
	var got []string
	rows, err := e.sv.S.DB.Query(`SELECT kind || ' ' || workspace_id FROM outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		rows.Scan(&s)
		got = append(got, s)
	}
	rows.Close()
	if g := strings.Join(got, ","); g != AttnDashMessage+" 5,"+AttnDashMessage+" 0,"+AttnDocAnswer+" 5" {
		t.Fatalf("outbox %s", g)
	}
	if _, err := e.sv.S.DB.Exec(`UPDATE outbox SET state = 'failed', attempts = 6, last_error = 'exit status 1'`); err != nil {
		t.Fatal(err)
	}
	for ws, want := range map[int64]int{5: 3, 9: 1, AnyWorkspace: 3} {
		items, _, err := AttentionIn(e.sv.S, e.clk.Now(), DefaultBusyStale, ws)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, it := range items {
			if it.Kind == AttnNotifyFailed {
				n++
			}
		}
		if n != want {
			t.Errorf("workspace %d lists %d notify_failed items, want %d", ws, n, want)
		}
	}
}

// A failed note resent by the captain goes back to pending with a fresh
// attempt budget and is sent on a later tick. A note that isn't failed or
// unknown is refused, and the resend is audited on the note's lane.
func TestResendNote(t *testing.T) {
	dir := t.TempDir()
	up, out := filepath.Join(dir, "up"), filepath.Join(dir, "out")
	e := newEnv(t, hooked, func(c *Config) {
		c.NotifyCmd = fmt.Sprintf("test -e %s || { echo no route; exit 1; }; cat >> %s", up, out)
	})
	e.question("a", "Which API?")
	for i := 0; i < 6; i++ {
		e.tick()
		e.sendNotes()
		e.clk.Add(15 * 60)
	}
	if got := e.notes(); got != AttnQuestion+" failed 6" {
		t.Fatalf("outbox %s", got)
	}
	if res := e.send(CmdResendNote, "", Command{Note: 2}); res != "rejected: no note 2" {
		t.Fatalf("resend of a missing note: %s", res)
	}
	os.WriteFile(up, nil, 0o644)
	if res := e.send(CmdResendNote, "", Command{Note: 1}); res != "note 1 queued to send again" {
		t.Fatalf("resend: %s", res)
	}
	e.sendNotes()
	e.tick()
	if got := e.notes(); got != AttnQuestion+" sent 1" {
		t.Fatalf("outbox after the resend %s", got)
	}
	if b, _ := os.ReadFile(out); !strings.Contains(string(b), "Which API?") {
		t.Fatalf("the command got %q", b)
	}
	if res := e.send(CmdResendNote, "", Command{Note: 1}); res !=
		"rejected: note 1 is sent, only a failed or unknown note can be resent" {
		t.Fatalf("resend of a sent note: %s", res)
	}
	var detail string
	if err := e.sv.S.DB.QueryRow(`SELECT detail FROM audit WHERE action = 'note_resent'`).Scan(&detail); err != nil ||
		detail != "note 1 question queued to send again" {
		t.Fatalf("audit %q, %v", detail, err)
	}
}

// A failed note whose attention item closed isn't news any more, so a
// resend is refused instead of being queued and then expired unsent.
func TestResendClosedNote(t *testing.T) {
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "echo no route; exit 1" })
	e.question("a", "Which API?")
	for i := 0; i < 6; i++ {
		e.tick()
		e.sendNotes()
		e.clk.Add(15 * 60)
	}
	var laneID string
	if err := e.sv.S.DB.QueryRow(`SELECT lane_id FROM outbox WHERE id = 1`).Scan(&laneID); err != nil {
		t.Fatal(err)
	}
	if res := e.send(CmdAnswer, laneID, Command{Answer: "REST"}); !strings.Contains(res, "answered") {
		t.Fatalf("answer: %s", res)
	}
	if res := e.send(CmdResendNote, "", Command{Note: 1}); res !=
		"rejected: note 1's question item closed, so it isn't news any more; nothing was queued" {
		t.Fatalf("resend of a closed item's note: %s", res)
	}
	if got := e.notes(); got != AttnQuestion+" failed 6" {
		t.Fatalf("outbox %s", got)
	}
}

// A redrive of a dead resend_note event can't resend a note with an unknown
// outcome while away mode is on, since no mandate stands in for the user's
// word. Once the user is present, the same redrive resends it.
func TestRedriveUnknownResendWhileAway(t *testing.T) {
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "echo no route; exit 1" })
	e.question("a", "Which API?")
	e.tick()
	e.sendNotes()
	if _, err := e.sv.S.DB.Exec(`UPDATE outbox SET state = 'unknown' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	// dead queues a resend_note for note 1 while present, then marks it dead
	// as a run of handler errors would.
	dead := func() int64 {
		t.Helper()
		id, err := Send(e.sv.S, e.clk.Now(), CmdResendNote, "", Command{Note: 1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.sv.S.DB.Exec(`UPDATE events SET status = 'dead', last_error = 'x' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	away := dead()
	if err := store.SetPresence(e.sv.S.DB, store.Presence{Mode: store.Away, Since: e.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	if res := e.send(CmdRedrive, "", Command{Event: away}); !strings.Contains(res, "requeued") {
		t.Fatalf("redrive: %s", res)
	}
	e.tick()
	if ev, _ := store.GetEvent(e.sv.S.DB, away); !strings.Contains(ev.Result, "away mode is on") {
		t.Fatalf("the redriven resend while away: %s %s", ev.Status, ev.Result)
	}
	if got := e.notes(); got != AttnQuestion+" unknown 1" {
		t.Fatalf("outbox after a redrive while away %s", got)
	}
	if err := store.SetPresence(e.sv.S.DB, store.Presence{Mode: store.Present, Since: e.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	present := dead()
	if res := e.send(CmdRedrive, "", Command{Event: present}); !strings.Contains(res, "requeued") {
		t.Fatalf("redrive: %s", res)
	}
	e.tick()
	if ev, _ := store.GetEvent(e.sv.S.DB, present); ev.Result != "note 1 queued to send again" {
		t.Fatalf("the redriven resend while present: %s %s", ev.Status, ev.Result)
	}
}

// An item that is no longer open gets the time it cleared and keeps it. A
// row from before cleared_at existed keeps -1.
func TestClearAttention(t *testing.T) {
	e := newEnv(t, hooked, nil)
	if _, err := e.sv.S.DB.Exec(`INSERT INTO attention (key, kind, created_at, cleared_at) VALUES ('old', 'dead', 1, -1)`); err != nil {
		t.Fatal(err)
	}
	e.question("a", "Which API?")
	if err := e.sv.noteAttention(); err != nil {
		t.Fatal(err)
	}
	row := func(kind string) (laneID, grp string, created, cleared int64) {
		t.Helper()
		if err := e.sv.S.DB.QueryRow(`SELECT lane_id, grp, created_at, cleared_at FROM attention WHERE kind = ?`, kind).
			Scan(&laneID, &grp, &created, &cleared); err != nil {
			t.Fatal(err)
		}
		return
	}
	laneID, grp, created, cleared := row(AttnQuestion)
	if grp != GroupBlocking || cleared != 0 {
		t.Fatalf("open question: group %q, cleared_at %d", grp, cleared)
	}
	e.clk.Add(90)
	if res := e.send(CmdAnswer, laneID, Command{Answer: "REST"}); !strings.Contains(res, "answered") {
		t.Fatalf("answer: %s", res)
	}
	if err := e.sv.noteAttention(); err != nil {
		t.Fatal(err)
	}
	_, _, _, cleared = row(AttnQuestion)
	if cleared != created+90 {
		t.Fatalf("cleared_at %d, want %d", cleared, created+90)
	}
	e.clk.Add(30)
	if err := e.sv.noteAttention(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, again := row(AttnQuestion); again != cleared {
		t.Fatalf("cleared_at moved from %d to %d", cleared, again)
	}
	if _, _, _, old := row("dead"); old != -1 {
		t.Fatalf("old row cleared_at %d, want -1", old)
	}
}
