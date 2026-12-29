package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

// ak show lists a typed PR review's findings to act on, and -detail prints
// the whole report.
func TestShowReportTerse(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	l := &store.Lane{ID: "lrep", Pack: lane.KindReport, PR: 41, Report: "Long prose.\n```json review-verdict\n{}\n```"}
	sha := strings.Repeat("a", 40)
	v := store.PRVerdict{Schema: 1, HeadSHA: sha, Verdict: "request_changes", Findings: []store.PRFinding{
		{Severity: "nit", Where: "a.go:1", Text: "rename"},
		{Severity: "should_fix", Where: "b.go:2", Text: "clips a rune"},
		{Severity: "blocking", Where: "c.go:3", Text: "drops an error"},
	}}
	if err := store.SavePRVerdict(s.DB, l.ID, "/r", 41, sha, v, 1); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := showReport(&b, s.DB, l, false); err != nil {
		t.Fatal(err)
	}
	want := "\nfindings to act on:\n  blocking c.go:3: drops an error\n  should_fix b.go:2: clips a rune\n" +
		"left out: 1 nit(s) and the report's prose; ak show -detail lrep prints them.\n"
	if b.String() != want {
		t.Fatalf("terse:\n%s\nwant:\n%s", b.String(), want)
	}
	b.Reset()
	if err := showReport(&b, s.DB, l, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "Long prose.") || !strings.Contains(b.String(), "review-verdict") {
		t.Fatalf("detail:\n%s", b.String())
	}
	// A verdict with only nits has no findings to act on, so no heading.
	nits := store.PRVerdict{Schema: 1, HeadSHA: sha, Verdict: "approve", Findings: []store.PRFinding{
		{Severity: "nit", Where: "a.go:1", Text: "rename"}}}
	if err := store.SavePRVerdict(s.DB, "lnit", "/r", 42, sha, nits, 1); err != nil {
		t.Fatal(err)
	}
	b.Reset()
	if err := showReport(&b, s.DB, &store.Lane{ID: "lnit", Pack: lane.KindReport, PR: 42, Report: "ok"}, false); err != nil {
		t.Fatal(err)
	}
	if want := "left out: 1 nit(s) and the report's prose; ak show -detail lnit prints them.\n"; b.String() != want {
		t.Fatalf("nits only: %q, want %q", b.String(), want)
	}
	// A report with no typed verdict prints in full.
	b.Reset()
	if err := showReport(&b, s.DB, &store.Lane{ID: "lx", Pack: lane.KindReport, Report: "Just prose."}, false); err != nil {
		t.Fatal(err)
	}
	if b.String() != "\nfindings:\nJust prose.\n" {
		t.Fatalf("untyped: %q", b.String())
	}
}

// ak show prints a lane's latest merged-tree check.
func TestShowMergedCheckCLI(t *testing.T) {
	h := testenv.NewHome(t)
	path := supervisor.DBPath(h.Dir)
	h.CheckDB(t, path)
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertLane(s.DB, &store.Lane{ID: "l1", State: "following"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveMergedCheck(s.DB, &store.MergedCheck{LaneID: "l1", Head: strings.Repeat("c", 40),
		Branch: "main", Base: strings.Repeat("b", 40), Status: store.MergedPassed, Log: "/m.log",
		Detail: "checks passed in 9s; log /m.log", StartedAt: 1, EndedAt: 2}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	out, stderr, code := ak(t, []string{h.Env()}, "", "show", "l1")
	want := "merged    merged-tree check passed: head ccccccc merged onto main at bbbbbbb; checks passed in 9s; log /m.log\n"
	if code != 0 || !strings.Contains(out, want) {
		t.Fatalf("show: code %d %s\n%s", code, stderr, out)
	}
}

// ak skills next prints the pinned graph's moves after a skill and outcome,
// even in a worker run, and ak show prints the moves after a dev lane's
// last review from the lane's own pack.
func TestSkillsNextCommand(t *testing.T) {
	home := t.TempDir()
	env := []string{"AK_HOME=" + home, "AK_TOKEN=", "AK_REVIEW_ROUNDS="}
	if out, stderr, code := ak(t, env, "", "skills", "next", "plan"); code != 0 || out != "skills: no skills pack pinned, so there is no skill graph to read.\n" {
		t.Fatalf("next with no pin: %d %q %s", code, out, stderr)
	}
	s, err := store.Open(supervisor.DBPath(home))
	if err != nil {
		t.Fatal(err)
	}
	url, sha := skillstest.GraphRepo(t, skillstest.Registry)
	if _, err := skills.PinTag(s.DB, home, url, "graph"); err != nil {
		t.Fatal(err)
	}
	l := &store.Lane{ID: "l1", Pack: lane.KindDev, State: "running", Skills: "graph@" + sha,
		ReviewCycle: store.ReviewCycle{History: []store.ReviewRound{{Lane: "r1", Verdict: "changes"}}}}
	if err := store.InsertLane(s.DB, l); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if out, stderr, code := ak(t, append(env, "AK_TOKEN="+testenv.Token(t)), "", "skills", "next", "diagnostic-reasoning", "done"); code != 0 ||
		!strings.Contains(out, "after diagnostic-reasoning done\n  user (default)\n  implement [needs user]\n") {
		t.Fatalf("next: %d %s %s", code, out, stderr)
	}
	for _, args := range [][]string{{"next"}, {"next", "plan", "done", "extra"}, {"next", "-repo", url, "plan"}} {
		if _, stderr, code := ak(t, env, "", append([]string{"skills"}, args...)...); code == 0 || !strings.Contains(stderr, "usage: ak skills") {
			t.Errorf("skills %v: %d %s", args, code, stderr)
		}
	}
	if out, stderr, code := ak(t, env, "", "show", "l1"); code != 0 ||
		!strings.Contains(out, "\nnext      implement (default) [review round 1 of 4], plan [needs user]\n") {
		t.Fatalf("show: %d %s %s", code, out, stderr)
	}
}

// ak show reports the cap of the pack's review changes move for the lane's
// state when the move sets its own limit.
func TestShowMoveCap(t *testing.T) {
	home := t.TempDir()
	env := []string{"AK_HOME=" + home, "AK_TOKEN=", "AK_REVIEW_ROUNDS="}
	s, err := store.Open(supervisor.DBPath(home))
	if err != nil {
		t.Fatal(err)
	}
	url, sha := skillstest.GraphRepo(t, strings.Replace(skillstest.Registry, `"when": "undelivered", "default": true, "loop": true}`,
		`"when": "undelivered", "default": true, "loop": true, "limit": 2}`, 1))
	if _, err := skills.PinTag(s.DB, home, url, "graph"); err != nil {
		t.Fatal(err)
	}
	l := &store.Lane{ID: "l1", Pack: lane.KindDev, State: "running", Skills: "graph@" + sha,
		ReviewCycle: store.ReviewCycle{History: []store.ReviewRound{{Lane: "r1", Verdict: "changes"}}}}
	if err := store.InsertLane(s.DB, l); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if out, stderr, code := ak(t, env, "", "show", "l1"); code != 0 ||
		!strings.Contains(out, "\nnext      implement (default) [review round 1 of 2], plan [needs user]\n") {
		t.Fatalf("show: %d %s %s", code, out, stderr)
	}
}
