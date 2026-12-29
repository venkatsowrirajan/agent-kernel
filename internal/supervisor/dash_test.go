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
	// With no question open, an answer to A says the lane asks nothing now.
	if res := e.dashSend(CmdAnswer, id, Command{Answer: "v1", Decision: a, AtMove: e.atMove(id)}); res !=
		fmt.Sprintf("rejected: lane %s's question %d is no longer open, and it asks nothing now", id, a) {
		t.Fatalf("answer with nothing open: %q", res)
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
		{CmdMarkSent, "0123456789abcdef4", Command{Event: 7}},
		{CmdMarkSent, "0123456789abcdef5", Command{Effect: 7}},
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

	// A lane already on a round for its PR isn't waiting to be sent back.
	if res := e.dashSend(CmdFollow, l.ID, Command{Follow: devlane.FollowOn, Text: "again", AtMove: e.atMove(l.ID)}); res !=
		"rejected: lane "+l.ID+" is running on a round for its PR, so it isn't waiting to be sent back; steer it instead" {
		t.Fatalf("note mid round: %q", res)
	}

	// A note with follow off, or on a lane that hasn't delivered, isn't sent back.
	id := e.submit("task two")
	e.tick()
	if res := e.send(CmdFollow, id, Command{Follow: devlane.FollowOn, Text: "a note"}); !strings.Contains(res, "steer it instead") {
		t.Fatalf("early note: %q", res)
	}
}

// An adopted lane's adoption is its first move, so the dashboard's commands
// for it carry a last move the guard checks.
func TestDashGuardsAdoptedLane(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	git(t, e.repo, "checkout", "-b", "hand-opened")
	git(t, e.repo, "push", "origin", "hand-opened")
	head := git(t, e.repo, "rev-parse", "HEAD")
	git(t, e.repo, "checkout", "main")
	f := &adoptForge{threadForge: &threadForge{followForge: ff}, pr: devlane.ExistingPR{
		PR:    devlane.PR{Number: 81, URL: "https://github.com/o/r/pull/81", State: "OPEN", HeadRefOid: head},
		Title: "Hand opened", Body: "Keep the accepted behavior.", Branch: "hand-opened", Base: "main",
	}}
	e.sv.cfg.Forge, e.cfg.Forge = f, f
	id, _, err := Adopt(e.sv.S, e.clk.Now(), Command{Repo: e.repo, PR: 81})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.want(id, "following")
	at := e.atMove(id)
	if at == 0 {
		t.Fatal("adoption left the lane with no last move")
	}
	var steer int64
	for i, c := range []struct {
		kind string
		c    Command
	}{
		{CmdSteer, Command{Text: "keep the old name", AtMove: at}},
		{CmdFollow, Command{Follow: devlane.FollowOff, AtMove: at}},
		{CmdDiscard, Command{AtMove: at}},
	} {
		ev, _, err := SendDash(e.sv.S, e.clk.Now(), c.kind, id, fmt.Sprintf("adopted-%016d", i), c.c)
		if err != nil {
			t.Fatalf("%s: %v", c.kind, err)
		}
		if i == 0 {
			steer = ev
		}
	}
	e.tick()
	if ev, err := store.GetEvent(e.sv.S.DB, steer); err != nil || ev.Result != "message queued; the worker resumes on the PR with it" {
		t.Fatalf("steer on the adopted lane: %+v, %v", ev, err)
	}
}

// A dashboard answer to a question the judge already answered says what the
// judge did.
func TestDashAnswerAfterJudge(t *testing.T) {
	parallelForgeTest(t)
	e, id, _, q := askJudged(t, []string{"rule", "strong"}, whichAPI)
	at := e.atMove(id)
	e.verdict(id+"-j1", worker.Judgement{Action: "answer", Answer: 2, Confidence: "high", Reason: "v2 is current"})
	e.want(id, "running")
	res := e.dashSend(CmdAnswer, id, Command{Answer: "v1", Decision: q.ID, AtMove: at})
	if !strings.HasPrefix(res, fmt.Sprintf("rejected: the kernel's judge already answered lane %s's question %d", id, q.ID)) {
		t.Fatalf("answer after the judge: %q", res)
	}
}

// Send-back is refused once the lane's PR closed, and still works on a lane
// parked for its PR.
func TestSendBackClosedAndParked(t *testing.T) {
	parallelForgeTest(t)
	t.Run("closed", func(t *testing.T) {
		e, ff := newFollowEnv(t)
		l, head, _ := e.following(ff)
		st := green(l, head)
		st.State = "CLOSED"
		ff.set(l.PRURL, st)
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
		e.tick()
		if v := e.want(l.ID, "done"); v.FollowEnd != "closed" {
			t.Fatalf("lane %+v", v)
		}
		res := e.dashSend(CmdFollow, l.ID, Command{Follow: devlane.FollowOn, Text: "fix it", AtMove: e.atMove(l.ID)})
		if !strings.HasPrefix(res, "rejected: lane "+l.ID+"'s PR is closed") {
			t.Fatalf("send back to a closed PR: %q", res)
		}
		e.want(l.ID, "done")
	})
	t.Run("parked", func(t *testing.T) {
		e, ff := newFollowEnv(t)
		e.repoChecks(devlane.RepoConfig{FollowRounds: 1})
		l, head, _ := e.following(ff)
		st := green(l, head)
		st.Comments = []devlane.PRNote{{ID: 1, Author: "a", Body: "one"}}
		ff.set(l.PRURL, st)
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
		head2 := e.round(ff, l, e.launches(2), "one.txt", "Did one.")
		st = green(l, head2)
		st.Comments = []devlane.PRNote{{ID: 1, Author: "a", Body: "one"}, {ID: 2, Author: "a", Body: "two"}}
		ff.set(l.PRURL, st)
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
		e.want(l.ID, "parked/follow")
		res := e.dashSend(CmdFollow, l.ID, Command{Follow: devlane.FollowOn, Text: "rename one.txt", AtMove: e.atMove(l.ID)})
		if res != "sent back with your note; the worker resumes on "+l.PRURL {
			t.Fatalf("send back from parked: %q", res)
		}
		if r := e.launches(3); !strings.Contains(r.Spec.Prompt, "rename one.txt") {
			t.Fatalf("prompt:\n%s", r.Spec.Prompt)
		}
	})
}

// A page submit carries its nonce: a double click or a retry after a lost
// reply makes one event and one lane, recorded as the dashboard's.
func TestSubmitDashMakesOneLane(t *testing.T) {
	e := newEnv(t, hooked, nil)
	ids := []string{"lsame", "lsame", "lother"}
	t.Cleanup(func(f func() string) func() { return func() { newLaneID = f } }(newLaneID))
	draw := newLaneID
	newLaneID = func() string {
		if len(ids) == 0 {
			return draw()
		}
		id := ids[0]
		ids = ids[1:]
		return id
	}
	e.submit("chat's own") // takes lsame, so the page's first draw is taken
	c := Command{Task: "page task\nmore", Repo: e.repo}
	var evs []int64
	for i := range 3 {
		id, ev, inserted, err := SubmitDash(e.sv.S, e.clk.Now(), "", "0123456789abcdef", c)
		if err != nil || inserted != (i == 0) || id != "lother" {
			t.Fatalf("submit %d: %s inserted %v, %v", i, id, inserted, err)
		}
		evs = append(evs, ev)
	}
	if evs[0] != evs[1] || evs[1] != evs[2] {
		t.Fatalf("events %v", evs)
	}
	ev, err := store.GetEvent(e.sv.S.DB, evs[0])
	if err != nil || ev.Source != SourceDash || ev.Type != "captain."+CmdSubmit || ev.DedupKey != "dash:submit::0123456789abcdef" {
		t.Fatalf("event %+v, %v", ev, err)
	}
	e.tick()
	if l := e.lane("lother"); l.Title != "page task" {
		t.Fatalf("lane %+v", l)
	}
	var n int
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM lanes`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d lanes, %v", n, err)
	}
	for _, bad := range []struct {
		nonce string
		c     Command
	}{
		{"short", c},
		{"0123456789abcdef1", Command{Task: "token ghp_" + strings.Repeat("a1B2", 9), Repo: e.repo}},
		{"0123456789abcdef2", Command{Task: "x", Repo: "nosuchrepo"}},
	} {
		if _, _, _, err := SubmitDash(e.sv.S, e.clk.Now(), "", bad.nonce, bad.c); err == nil {
			t.Errorf("%q %+v submitted", bad.nonce, bad.c)
		}
	}
}
