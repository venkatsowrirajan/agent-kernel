package supervisor

import (
	"errors"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

const actionsID = 15368

// job is a GitHub Actions job's check run in suite.
func job(name string, suite int64, result string) devlane.CICheck {
	return devlane.CICheck{Name: name, App: devlane.ActionsApp, AppID: actionsID, SuiteID: suite, Result: result}
}

// lintCheck is a check run of another app, named lint.
func lintCheck(result string) devlane.CICheck {
	return devlane.CICheck{Name: "lint", App: "lint-bot", AppID: 5, Result: result}
}

// baseOf is a base commit where workflow test's job test and the lint app's
// check have these results.
func baseOf(test, lint string) baseCommit {
	return baseCommit{runs: []devlane.CIRun{{ID: 900, Attempt: 1, Name: "test", Event: "push", SuiteID: 900, Result: test}},
		checks: []devlane.CICheck{job("test", 900, test), lintCheck(lint)}}
}

// failing is l's PR at head with workflow run 7 (attempt attempt, workflow
// test, suite 70) failing, and checks.
func failing(l *store.Lane, head string, attempt int, checks ...devlane.CICheck) devlane.PRStatus {
	st := green(l, head)
	st.Runs[0].Result, st.Runs[0].SuiteID, st.Runs[0].Attempt = devlane.CIFail, 70, attempt
	st.Checks = checks
	return st
}

// redHead is a following lane's PR at head with check lint and workflow run
// 7's job test failing.
func redHead(e *env, ff *followForge) (*store.Lane, string, *stub.Run, func()) {
	l, head, r := e.following(ff)
	ff.logs[7] = "FAIL pkg/b"
	ff.set(l.PRURL, failing(l, head, 1, job("test", 70, devlane.CIFail), lintCheck(devlane.CIFail)))
	read := func() {
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
	}
	return l, head, r, read
}

func baseRedNote(e *env, laneID string) *AttentionItem {
	e.t.Helper()
	for _, it := range e.forgeItems() {
		if it.Kind == AttnBaseRed && it.Lane.ID == laneID {
			return &it
		}
	}
	return nil
}

// The same checks red on the PR's head and its base start no round: the
// captain gets one note and the PR never reads green.
func TestFollowBaseRedNoRound(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.setBase("b1", baseOf(devlane.CIFail, devlane.CIFail))
	l, _, _, read := redHead(e, ff)
	read()
	e.launches(1)
	v := e.want(l.ID, "following")
	if v.FollowRounds != 0 {
		t.Fatalf("%d rounds", v.FollowRounds)
	}
	if n := e.recorded(AttnBaseRed, l.ID); n != 1 {
		t.Fatalf("%d base-red notes, want 1", n)
	}
	note := baseRedNote(e, l.ID)
	if note == nil || !strings.Contains(note.Note().Text, "also fail on main at b1") ||
		!strings.Contains(note.Note().Text, "lint, test") {
		t.Fatalf("note %+v", note)
	}
	if txt, err := ForgeText(e.sv.S.DB, v, e.clk.Now()); err != nil || strings.Contains(txt, "green") ||
		!strings.Contains(txt, "failing check") {
		t.Fatalf("forge text %q: %v", txt, err)
	}
	// Nothing new on later reads: no second note.
	read()
	read()
	e.launches(1)
	if n := e.recorded(AttnBaseRed, l.ID); n != 1 || baseRedNote(e, l.ID) == nil {
		t.Fatalf("%d base-red notes after rereads, want 1 still listed", n)
	}
	if n := ff.baseReadCount(); n != 1 {
		t.Fatalf("base read %d times, want 1", n)
	}
}

// Red on the head but green on the base starts the round as before.
func TestFollowBaseGreenRound(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.setBase("b1", baseOf(devlane.CIPass, devlane.CIPass))
	l, _, _, read := redHead(e, ff)
	read()
	p := e.launches(2).Spec.Prompt
	for _, w := range []string{"Workflow run 7, > test", "Check > lint", "> FAIL pkg/b"} {
		if !strings.Contains(p, w) {
			t.Errorf("prompt lacks %q:\n%s", w, p)
		}
	}
	if strings.Contains(p, "Also failing on") {
		t.Errorf("prompt tags a base-green check:\n%s", p)
	}
	if n := e.recorded(AttnBaseRed, l.ID); n != 0 {
		t.Fatalf("%d base-red notes", n)
	}
}

// One base-red failure beside one the PR brought: the round starts and the
// brief tags the base-red one only.
func TestFollowBaseRedMixed(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.setBase("b1", baseOf(devlane.CIPass, devlane.CIFail))
	l, _, _, read := redHead(e, ff)
	read()
	p := e.launches(2).Spec.Prompt
	if !strings.Contains(p, "Check > lint:\n\nAlso failing on main at b1, so this PR may not have caused it.") {
		t.Errorf("prompt doesn't tag lint:\n%s", p)
	}
	if strings.Count(p, "Also failing on") != 1 {
		t.Errorf("prompt tags more than lint:\n%s", p)
	}
	if n := e.recorded(AttnBaseRed, l.ID); n != 0 {
		t.Fatalf("%d base-red notes", n)
	}
}

// A base read that fails starts the round as before, with no tags.
func TestFollowBaseReadFails(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.setBase("b1", baseOf(devlane.CIFail, devlane.CIFail))
	ff.baseErr = errors.New("HTTP 502")
	l, _, _, read := redHead(e, ff)
	read()
	p := e.launches(2).Spec.Prompt
	if !strings.Contains(p, "Check > lint") || strings.Contains(p, "Also failing on") {
		t.Errorf("prompt:\n%s", p)
	}
	if ff.baseReadCount() != 1 || e.recorded(AttnBaseRed, l.ID) != 0 {
		t.Fatalf("base reads %d, notes %d", ff.baseReadCount(), e.recorded(AttnBaseRed, l.ID))
	}
}

// A job named like one red on the base, but in another workflow, isn't
// the base's failure.
func TestFollowBaseRedOtherWorkflow(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.setBase("b1", baseCommit{
		runs: []devlane.CIRun{{ID: 901, Name: "Docs", SuiteID: 901, Result: devlane.CIFail},
			{ID: 902, Name: "CI", SuiteID: 902, Result: devlane.CIPass}},
		checks: []devlane.CICheck{job("build", 901, devlane.CIFail), job("build", 902, devlane.CIPass)}})
	l, head, _ := e.following(ff)
	st := failing(l, head, 1, job("build", 70, devlane.CIFail))
	st.Runs[0].Name = "CI"
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	p := e.launches(2).Spec.Prompt
	if !strings.Contains(p, "Workflow run 7, > CI") || strings.Contains(p, "Also failing on") {
		t.Fatalf("prompt:\n%s", p)
	}
}

// A run fails on the base only when each of its failed jobs does.
func TestFollowBaseRedEachJob(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	b := baseOf(devlane.CIFail, devlane.CIPass)
	b.checks = append(b.checks, job("build", 900, devlane.CIPass))
	ff.setBase("b1", b)
	l, head, _ := e.following(ff)
	ff.set(l.PRURL, failing(l, head, 1, job("test", 70, devlane.CIFail), job("build", 70, devlane.CIFail)))
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	p := e.launches(2).Spec.Prompt
	if !strings.Contains(p, "Workflow run 7, > test") || strings.Contains(p, "Also failing on") {
		t.Fatalf("prompt:\n%s", p)
	}
}

// A red base is read again, so a rerun that turned it green lets the next
// failure start a round. The round clears the note.
func TestFollowBaseRedRerunGreen(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.setBase("b1", baseOf(devlane.CIFail, devlane.CIFail))
	l, head, _, read := redHead(e, ff)
	read()
	e.launches(1)
	if baseRedNote(e, l.ID) == nil {
		t.Fatal("no base-red note")
	}
	ff.setBase("b1", baseOf(devlane.CIPass, devlane.CIFail))
	ff.set(l.PRURL, failing(l, head, 2, job("test", 70, devlane.CIFail), lintCheck(devlane.CIFail)))
	read()
	p := e.launches(2).Spec.Prompt
	if !strings.Contains(p, "Workflow run 7, > test") || strings.Contains(p, "Also failing on") {
		t.Fatalf("prompt:\n%s", p)
	}
	if n := ff.baseReadCount(); n != 2 {
		t.Fatalf("base read %d times, want 2", n)
	}
	if baseRedNote(e, l.ID) != nil || devlane.DecodeFollowSeen(e.lane(l.ID).FollowSeen).BaseRed != nil {
		t.Fatal("the base-red note outlived the round")
	}
}

// The note lasts only while its checks fail on the head.
func TestFollowBaseRedNoteClears(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.setBase("b1", baseOf(devlane.CIFail, devlane.CIFail))
	l, head, _, read := redHead(e, ff)
	read()
	if baseRedNote(e, l.ID) == nil {
		t.Fatal("no base-red note")
	}
	// lint passes on a rerun: the note keeps test only.
	ff.set(l.PRURL, failing(l, head, 1, job("test", 70, devlane.CIFail), lintCheck(devlane.CIPass)))
	read()
	if n := baseRedNote(e, l.ID); n == nil || n.Judge.Words != "test" {
		t.Fatalf("note %+v", n)
	}
	ff.set(l.PRURL, green(l, head))
	read()
	e.launches(1)
	if baseRedNote(e, l.ID) != nil {
		t.Fatal("the base-red note outlived its checks")
	}
	if n := e.recorded(AttnBaseRed, l.ID); n != 1 {
		t.Fatalf("%d base-red notes", n)
	}
}

// An empty or pending base isn't cached, a settled green one is: later
// heads on the same base SHA don't read it again.
func TestFollowBaseCache(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, r := e.following(ff)
	n := 1
	fail := func(base baseCommit, reads int) {
		t.Helper()
		ff.setBase("b1", base)
		ff.set(l.PRURL, failing(l, head, 1, lintCheck(devlane.CIFail)))
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
		n++
		r = e.launches(n)
		if got := ff.baseReadCount(); got != reads {
			t.Fatalf("round %d: base read %d times, want %d", n-1, got, reads)
		}
		head = e.round(ff, l, r, "fix"+string(rune('0'+n))+".txt", "Fixed lint.")
	}
	fail(baseCommit{}, 1)
	fail(baseOf(devlane.CIPending, devlane.CIPass), 2)
	fail(baseOf(devlane.CIPass, devlane.CIPass), 3)
	fail(baseOf(devlane.CIFail, devlane.CIFail), 3) // cached green: not read, so not tagged
	if p := r.Spec.Prompt; strings.Contains(p, "Also failing on") {
		t.Fatalf("prompt:\n%s", p)
	}
}

// A commit status is never compared with the base's check runs.
func TestFollowBaseRedStatusUntagged(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	// Even a base check run whose key a status would match.
	b := baseOf(devlane.CIPass, devlane.CIFail)
	b.checks[1].AppID = 0
	ff.setBase("b1", b)
	l, head, _ := e.following(ff)
	st := green(l, head)
	st.Checks = []devlane.CICheck{{Name: "lint", Result: devlane.CIFail}}
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	p := e.launches(2).Spec.Prompt
	if !strings.Contains(p, "Check > lint") || strings.Contains(p, "Also failing on") {
		t.Fatalf("prompt:\n%s", p)
	}
}

// A base-red check that runs again stays in the note while it runs, and
// fails into it again. Once it passes, it leaves the note, and a later
// failure is compared with the base again.
func TestFollowBaseRedRerun(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.setBase("b1", baseOf(devlane.CIPass, devlane.CIFail))
	l, head, _ := e.following(ff)
	read := func(lint, step string) {
		t.Helper()
		st := green(l, head)
		st.Checks = []devlane.CICheck{lintCheck(lint)}
		ff.set(l.PRURL, st)
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
		e.launches(1)
		if n := baseRedNote(e, l.ID); (n != nil) != (step != "passed") {
			t.Fatalf("%s: note %+v", step, n)
		}
	}
	read(devlane.CIFail, "failed")
	read(devlane.CIPending, "rerun")
	read(devlane.CIFail, "failed again")
	if n := ff.baseReadCount(); n != 1 {
		t.Fatalf("base read %d times, want 1", n)
	}
	read(devlane.CIPass, "passed")
	read(devlane.CIFail, "failed after passing")
	if n := ff.baseReadCount(); n != 2 {
		t.Fatalf("base read %d times, want 2", n)
	}
	if n := e.recorded(AttnBaseRed, l.ID); n != 1 {
		t.Fatalf("%d base-red notes, want 1", n)
	}
}

// A base-red failure next to a new review comment goes to the worker,
// tagged, in the comment's round.
func TestFollowBaseRedWithComment(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.setBase("b1", baseOf(devlane.CIFail, devlane.CIFail))
	l, head, _ := e.following(ff)
	st := failing(l, head, 1, job("test", 70, devlane.CIFail), lintCheck(devlane.CIFail))
	st.Comments = []devlane.PRNote{{ID: 5, Author: "reviewer", Body: "Please rename this."}}
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	p := e.launches(2).Spec.Prompt
	if !strings.Contains(p, "> Please rename this.") || strings.Count(p, "Also failing on main at b1") != 2 {
		t.Fatalf("prompt:\n%s", p)
	}
	if baseRedNote(e, l.ID) != nil || e.recorded(AttnBaseRed, l.ID) != 0 {
		t.Fatal("a base-red note beside a round")
	}
}

func TestNewBaseRead(t *testing.T) {
	runs := []devlane.CIRun{{Name: "CI", SuiteID: 1, Result: devlane.CIFail}}
	b, settled := newBaseRead("b1", []devlane.CICheck{
		job("build", 1, devlane.CIFail), job("build", 1, devlane.CIPass), // mixed: not red
		job("vet", 1, devlane.CIPass), job("vet", 1, devlane.CIFail), // mixed the other way: not red
		job("test", 1, devlane.CIFail),
		job("orphan", 2, devlane.CIFail), // no run names suite 2
		lintCheck(devlane.CIFail),
	}, runs)
	want := map[baseKey]bool{{app: actionsID, workflow: "CI", name: "test"}: true, {app: 5, name: "lint"}: true}
	if !settled || len(b.red) != len(want) {
		t.Fatalf("settled %v, red %v", settled, b.red)
	}
	for k := range want {
		if !b.red[k] {
			t.Fatalf("red %v lacks %v", b.red, k)
		}
	}
	if _, settled := newBaseRead("b1", []devlane.CICheck{lintCheck(devlane.CIPending)}, nil); settled {
		t.Fatal("a pending check is settled")
	}
	if _, settled := newBaseRead("b1", nil, []devlane.CIRun{{Name: "CI", SuiteID: 1, Result: devlane.CIPending}}); settled {
		t.Fatal("a pending run is settled")
	}
}
