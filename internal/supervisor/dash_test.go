package supervisor

import (
	"fmt"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// dashSend sends c from the dashboard with a fresh nonce and ticks, and
// returns the event's result.
func (e *env) dashSend(kind, laneID string, c Command) string {
	e.t.Helper()
	e.nonce++
	id, _, err := SendDash(e.sv.S, e.clk.Now(), kind, laneID, fmt.Sprintf("nonce-%016d", e.nonce), c)
	if err != nil {
		e.t.Fatal(err)
	}
	e.tick()
	ev, err := store.GetEvent(e.sv.S.DB, id)
	if err != nil {
		e.t.Fatal(err)
	}
	if ev.Source != SourceDash || ev.Type != "captain."+kind {
		e.t.Fatalf("event %+v", ev)
	}
	return ev.Result
}

func (e *env) atMove(id string) int64 {
	e.t.Helper()
	at, err := store.LastMove(e.sv.S.DB, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return at
}

func (e *env) openQuestion(id string) int64 {
	e.t.Helper()
	qs, err := store.Decisions(e.sv.S.DB, id, true)
	if err != nil || len(qs) != 1 {
		e.t.Fatalf("open questions %+v, %v", qs, err)
	}
	return qs[0].ID
}

// The leader says it handles the dashboard's guards, for its own epoch.
func TestDashGuardsMeta(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	l, err := store.CurrentLeader(e.sv.S.DB)
	if err != nil {
		t.Fatal(err)
	}
	v, ok, err := store.MetaValue(e.sv.S.DB, store.DashGuardsMeta)
	if err != nil || !ok || v != fmt.Sprintf("%d:%d", l.Epoch, DashGuardsVersion) {
		t.Fatalf("dash_guards %q %v %v, epoch %d", v, ok, err, l.Epoch)
	}
}

// Answering question A after chat answered it and the worker asked B is
// rejected, and B stays open. An answer to the open question applies.
func TestDashStaleAnswerRejected(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	e.hook(r1, adapter.HookBusy)
	e.declare(r1, worker.Declaration{Kind: worker.NeedsDecision, Question: "Which API?", Options: []string{"v1", "v2"}})
	e.tick()
	a, atA := e.openQuestion(id), e.atMove(id)
	if res := e.send(CmdAnswer, id, Command{Answer: "v2"}); res != "answered; lane requeued" {
		t.Fatalf("chat's answer: %q", res)
	}
	r2 := e.launches(2)
	e.hook(r2, adapter.HookBusy)
	e.declare(r2, worker.Declaration{Kind: worker.NeedsDecision, Question: "Which port?", Options: []string{"80", "8080"}})
	e.tick()
	b := e.openQuestion(id)

	res := e.dashSend(CmdAnswer, id, Command{Answer: "v1", Decision: a, AtMove: atA})
	want := fmt.Sprintf("rejected: lane %s's question %d is no longer open, and it now asks question %d", id, a, b)
	if res != want {
		t.Fatalf("stale answer: %q, want %q", res, want)
	}
	if e.openQuestion(id) != b {
		t.Fatal("question B closed")
	}
	e.want(id, "parked/decision")

	// The right question but an old move is still refused.
	if res := e.dashSend(CmdAnswer, id, Command{Answer: "8080", Decision: b, AtMove: atA}); !strings.Contains(res, "moved since you looked") {
		t.Fatalf("old move: %q", res)
	}
	if res := e.dashSend(CmdAnswer, id, Command{Answer: "8080", Decision: b, AtMove: e.atMove(id)}); res != "answered; lane requeued" {
		t.Fatalf("answer: %q", res)
	}
	e.want(id, "running")
}

// A pause sent for a running lane that parked meanwhile is rejected.
func TestDashPauseAfterParkRejected(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	id := e.submit("task")
	e.tick()
	r1 := e.launches(1)
	e.hook(r1, adapter.HookBusy)
	at := e.atMove(id)
	e.dashSend(CmdPause, id, Command{AtMove: at})
	e.want(id, "parked/paused")
	e.send(CmdResume, id, Command{})
	r2 := e.launches(2)
	e.hook(r2, adapter.HookBusy)
	at = e.atMove(id)
	e.declare(r2, worker.Declaration{Kind: worker.NeedsDecision, Question: "Which API?"})
	e.tick()
	if res := e.dashSend(CmdPause, id, Command{AtMove: at}); res != "rejected: lane "+id+" moved since you looked: it is parked now" {
		t.Fatalf("pause: %q", res)
	}
	e.want(id, "parked/decision")
}

// Two quick clicks and a retry carry one nonce and make one event.
func TestDashNonceMakesOneEvent(t *testing.T) {
	t.Parallel()
	e := newEnv(t, hooked, nil)
	id := e.submit("task")
	e.tick()
	at := e.atMove(id)
	var ids []int64
	for i := range 3 {
		ev, inserted, err := SendDash(e.sv.S, e.clk.Now(), CmdSteer, id, "0123456789abcdef", Command{Text: "use v2", AtMove: at})
		if err != nil || inserted != (i == 0) {
			t.Fatalf("send %d: inserted %v, %v", i, inserted, err)
		}
		ids = append(ids, ev)
	}
	if ids[0] != ids[1] || ids[1] != ids[2] {
		t.Fatalf("events %v", ids)
	}
	var n int
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE source = 'dash'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d dash events, %v", n, err)
	}
	for _, bad := range []struct {
		kind, nonce string
		c           Command
	}{
		{CmdCleanup, "0123456789abcdef", Command{AtMove: at}},
		{CmdSteer, "short", Command{Text: "x", AtMove: at}},
		{CmdSteer, "0123456789abcdef1", Command{Text: "x"}},
		{CmdAnswer, "0123456789abcdef2", Command{Answer: "x", AtMove: at}},
		{CmdSteer, "0123456789abcdef3", Command{Text: " ", AtMove: at}},
	} {
		if _, _, err := SendDash(e.sv.S, e.clk.Now(), bad.kind, id, bad.nonce, bad.c); err == nil {
			t.Errorf("%s %+v sent", bad.kind, bad.c)
		}
	}
}

// CheckCommand refuses empty text and secrets for every command that carries
// text, follow's note included.
func TestCheckCommand(t *testing.T) {
	key := "ghp_" + strings.Repeat("a1B2", 9)
	for _, c := range []struct {
		kind string
		c    Command
	}{
		{CmdSteer, Command{Text: " "}},
		{CmdAnswer, Command{}},
		{CmdFollow, Command{Text: " "}},
		{CmdFollow, Command{Text: "x", Follow: devlane.FollowOff}},
		{CmdSteer, Command{Text: "use " + key}},
		{CmdAnswer, Command{Answer: key}},
		{CmdFollow, Command{Text: "token " + key}},
	} {
		if CheckCommand(c.kind, c.c) == nil {
			t.Errorf("%s %+v passed", c.kind, c.c)
		}
	}
	for _, c := range []struct {
		kind string
		c    Command
	}{{CmdFollow, Command{}}, {CmdFollow, Command{Text: "fix the nit"}}, {CmdPause, Command{}}} {
		if err := CheckCommand(c.kind, c.c); err != nil {
			t.Errorf("%s %+v: %v", c.kind, c.c, err)
		}
	}
}

// Send-back on a done lane is a follow carrying a note: the lane follows its
// PR again and the worker runs on the note at once.
func TestSendBackRunsOnNote(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOff})
	e.want(l.ID, "done")
	res := e.dashSend(CmdFollow, l.ID, Command{Follow: devlane.FollowOn, Text: "rename hello.txt to hi.txt",
		AtMove: e.atMove(l.ID)})
	if res != "sent back with your note; the worker resumes on "+l.PRURL {
		t.Fatalf("send back: %q", res)
	}
	v := e.want(l.ID, "running")
	if v.Follow != devlane.FollowOn || v.FollowRound != devlane.RoundSteer {
		t.Fatalf("lane %+v", v)
	}
	if r := e.launches(2); !strings.Contains(r.Spec.Prompt, "rename hello.txt to hi.txt") {
		t.Fatalf("prompt:\n%s", r.Spec.Prompt)
	}

	// A note with follow off, or on a lane that hasn't delivered, isn't sent back.
	id := e.submit("task two")
	e.tick()
	if res := e.send(CmdFollow, id, Command{Follow: devlane.FollowOn, Text: "a note"}); !strings.Contains(res, "steer it instead") {
		t.Fatalf("early note: %q", res)
	}
}
