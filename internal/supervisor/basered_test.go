package supervisor

import (
	"errors"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
)

// redHead is a following lane's PR at head with check lint (a non-Actions
// check) and workflow run 7's job test failing.
func redHead(e *env, ff *followForge) (string, devlane.PRStatus, func()) {
	l, head, _ := e.following(ff)
	st := green(l, head)
	st.Runs[0].Result, st.Runs[0].SuiteID = devlane.CIFail, 70
	st.Checks = []devlane.CICheck{
		{Name: "test", App: devlane.ActionsApp, SuiteID: 70, Result: devlane.CIFail},
		{Name: "lint", App: "lint-bot", AppID: 5, Result: devlane.CIFail},
	}
	ff.logs[7] = "FAIL pkg/b"
	ff.set(l.PRURL, st)
	read := func() {
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
	}
	return l.ID, st, read
}

// The same checks red on the PR's head and its base start no round: the
// captain gets one note, the PR never reads green, and the base is read
// once per SHA.
func TestFollowBaseRedNoRound(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.base = map[string][]devlane.CICheck{"b1": {
		{Name: "test", App: devlane.ActionsApp, Result: devlane.CIFail},
		{Name: "lint", App: "lint-bot", Result: devlane.CIFail},
		{Name: "vet", App: devlane.ActionsApp, Result: devlane.CIPass},
	}}
	id, _, read := redHead(e, ff)
	read()
	e.launches(1)
	l := e.want(id, "following")
	if l.FollowRounds != 0 {
		t.Fatalf("%d rounds", l.FollowRounds)
	}
	if n := e.recorded(AttnBaseRed, id); n != 1 {
		t.Fatalf("%d base-red notes, want 1", n)
	}
	var note *AttentionItem
	for _, it := range e.forgeItems() {
		if it.Kind == AttnBaseRed {
			note = &it
		}
	}
	if note == nil || !strings.Contains(note.Note().Text, "also fail on main at b1") ||
		!strings.Contains(note.Note().Text, "lint, test") {
		t.Fatalf("note %+v", note)
	}
	if txt, err := ForgeText(e.sv.S.DB, l, e.clk.Now()); err != nil || strings.Contains(txt, "green") ||
		!strings.Contains(txt, "failing check") {
		t.Fatalf("forge text %q: %v", txt, err)
	}

	// Read again: nothing new, no second note, the base read is cached.
	read()
	read()
	e.launches(1)
	if n := e.recorded(AttnBaseRed, id); n != 1 {
		t.Fatalf("%d base-red notes after rereads, want 1", n)
	}
	if ff.baseReads != 1 {
		t.Fatalf("base read %d times, want 1", ff.baseReads)
	}
}

// Red on the head but green on the base starts the round as before.
func TestFollowBaseGreenRound(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.base = map[string][]devlane.CICheck{"b1": {
		{Name: "test", App: devlane.ActionsApp, Result: devlane.CIPass},
		{Name: "lint", App: "lint-bot", Result: devlane.CIPass},
	}}
	id, _, read := redHead(e, ff)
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
	if n := e.recorded(AttnBaseRed, id); n != 0 {
		t.Fatalf("%d base-red notes", n)
	}
}

// One base-red failure beside one the PR brought: the round starts and the
// brief tags the base-red one only.
func TestFollowBaseRedMixed(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.base = map[string][]devlane.CICheck{"b1": {
		{Name: "test", App: devlane.ActionsApp, Result: devlane.CIPass},
		{Name: "lint", App: "lint-bot", Result: devlane.CIFail},
	}}
	id, _, read := redHead(e, ff)
	read()
	p := e.launches(2).Spec.Prompt
	if !strings.Contains(p, "Check > lint:\n\nAlso failing on main at b1, so this PR may not have caused it.") {
		t.Errorf("prompt doesn't tag lint:\n%s", p)
	}
	if strings.Count(p, "Also failing on") != 1 {
		t.Errorf("prompt tags more than lint:\n%s", p)
	}
	if n := e.recorded(AttnBaseRed, id); n != 0 {
		t.Fatalf("%d base-red notes", n)
	}
}

// A base read that fails starts the round as before, with no tags.
func TestFollowBaseReadFails(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.base = map[string][]devlane.CICheck{"b1": {{Name: "lint", App: "lint-bot", Result: devlane.CIFail}}}
	ff.baseErr = errors.New("HTTP 502")
	id, _, read := redHead(e, ff)
	read()
	p := e.launches(2).Spec.Prompt
	if !strings.Contains(p, "Check > lint") || strings.Contains(p, "Also failing on") {
		t.Errorf("prompt:\n%s", p)
	}
	if ff.baseReads != 1 || e.recorded(AttnBaseRed, id) != 0 {
		t.Fatalf("base reads %d, notes %d", ff.baseReads, e.recorded(AttnBaseRed, id))
	}
}
