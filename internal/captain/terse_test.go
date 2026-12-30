package captain

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/venkatsowrirajan/agent-kernel/internal/bearings"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lock"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

const fixtureNow = 1_800_000_000

// fixtureReport is a factory-reviewer report as a PR report lane ends with:
// prose, then the typed verdict block.
var fixtureReport = strings.Repeat("The change threads the new option through the service and its CLI. "+
	"Most of it reads well, and the tests cover the main paths. ", 12) + `

Blocking: internal/foo/bar.go:42 drops the error from Save, so a failed write reports success.
Should fix: internal/foo/bar.go:80 clips on bytes and can split a rune.
Should fix: cmd/ak/main.go:300 ignores -detail with -json.
Nits: naming in three places, a stale comment, a test name.

` + "```json review-verdict\n" + `{"schema":1,"head_sha":"` + strings.Repeat("a", 40) + `","base_sha":"` + strings.Repeat("b", 40) + `",` +
	`"verdict":"request_changes","intent":"stated","risk":{"level":"medium","reason":"touches every captain output"},` +
	`"findings":[` +
	`{"severity":"blocking","where":"internal/foo/bar.go:42","text":"Save's error is dropped, so a failed write reports success.","confidence":95},` +
	`{"severity":"should_fix","where":"internal/foo/bar.go:80","text":"clip cuts on bytes and can split a multi-byte rune.","confidence":85},` +
	`{"severity":"should_fix","where":"cmd/ak/main.go:300","text":"-detail is ignored when -json is set.","confidence":80},` +
	`{"severity":"nit","where":"internal/foo/bar.go:10","text":"name the helper for what it returns.","confidence":80},` +
	`{"severity":"nit","where":"internal/foo/bar.go:20","text":"this comment describes the old behavior.","confidence":80},` +
	`{"severity":"nit","where":"internal/foo/bar_test.go:5","text":"the test name doesn't say what it checks.","confidence":80}],` +
	`"coverage":{"reviewed":["internal/foo/bar.go","cmd/ak/main.go"],"unreviewed":[]}}` + "\n```\n"

func fixtureVerdict() store.PRVerdict {
	sha := strings.Repeat("a", 40)
	return store.PRVerdict{Schema: 1, HeadSHA: sha, BaseSHA: strings.Repeat("b", 40), Verdict: "request_changes",
		Intent: "stated", Risk: &store.PRRisk{Level: "medium", Reason: "touches every captain output"},
		Findings: []store.PRFinding{
			{Severity: "blocking", Where: "internal/foo/bar.go:42", Text: "Save's error is dropped, so a failed write reports success."},
			{Severity: "should_fix", Where: "internal/foo/bar.go:80", Text: "clip cuts on bytes and can split a multi-byte rune."},
			{Severity: "should_fix", Where: "cmd/ak/main.go:300", Text: "-detail is ignored when -json is set."},
			{Severity: "ask_user", Where: "docs/x.md:3", Text: "should the default stay terse for people at a terminal?"},
			{Severity: "nit", Where: "internal/foo/bar.go:10", Text: "name the helper for what it returns."},
			{Severity: "nit", Where: "internal/foo/bar.go:20", Text: "this comment describes the old behavior."},
			{Severity: "nit", Where: "internal/foo/bar_test.go:5", Text: "the test name doesn't say what it checks."},
		},
		Coverage: &store.PRCoverage{Reviewed: []string{"internal/foo/bar.go", "cmd/ak/main.go"}}}
}

// inventory builds a store shaped like a busy captain's: three lanes
// following PRs, a finished PR report, a worker question, a running worker,
// a failed lane and a delivered PR the kernel doesn't follow. With leader set,
// the test process holds the supervisor lock, so watch lines show the command.
func inventory(t *testing.T, leader bool) *Service {
	t.Helper()
	home := t.TempDir()
	s, err := store.Open(filepath.Join(home, "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if leader {
		l, err := lock.Acquire(supervisor.LockPath(home), fixtureNow)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Release() })
	}
	repo := "/home/u/git/widget"
	add := func(l store.Lane, runs int, audit int) {
		t.Helper()
		l.Repo, l.BaseBranch, l.Branch = repo, "main", "ak/"+l.ID
		l.Worktree, l.WorktreeState = "/home/u/.agent-kernel/worktrees/"+l.ID, "present"
		if l.Pack == "" {
			l.Pack = lane.KindDev
		}
		if l.Delivery == "" && l.Pack == lane.KindDev {
			l.Delivery = "pr"
		}
		if err := store.InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= runs; i++ {
			r := &store.Run{LaneID: l.ID, Incarnation: i, Token: fmt.Sprintf("%s-%d", l.ID, i), Adapter: "claude",
				AdapterVersion: "2.1.0", Phase: store.PhaseExited, EndCause: "worker reported complete",
				StartedAt: fixtureNow - 3600, LastActivityAt: fixtureNow - 60}
			if i == runs && l.State == string(lane.Running) {
				r.Phase, r.EndCause, r.Busy = store.PhaseLive, "", "busy"
			}
			if err := store.InsertRun(s.DB, r); err != nil {
				t.Fatal(err)
			}
			l.CurrentRunID = r.ID
		}
		if err := store.SaveLane(s.DB, &l, fixtureNow-30); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < audit; i++ {
			if err := store.Audit(s.DB, store.AuditRow{At: fixtureNow - int64(600-i), Actor: "kernel", LaneID: l.ID,
				Action: "follow_round", Before: l.State, After: l.State,
				Detail: "the kernel read the PR: 1 new review comment, checks green, no conflict"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, title := range []string{"Add retry to the uploader", "Fix the flaky clock test", "Document the CLI flags"} {
		add(store.Lane{ID: fmt.Sprintf("lfol%d", i), Title: title, State: string(lane.Following), Follow: "on",
			Task:  strings.Repeat("Make the uploader retry on 5xx. ", 20),
			PRURL: fmt.Sprintf("https://github.com/acme/widget/pull/%d", 40+i)}, 2, 20)
	}
	add(store.Lane{ID: "lrep", Pack: lane.KindReport, Title: "Review PR #41", State: string(lane.Done), PR: 41,
		Task: "Review PR #41 with factory-reviewer.", Report: fixtureReport}, 1, 20)
	if err := store.SavePRVerdict(s.DB, "lrep", repo, 41, strings.Repeat("a", 40), fixtureVerdict(), fixtureNow-30); err != nil {
		t.Fatal(err)
	}
	add(store.Lane{ID: "lask", Title: "Pick a greeting", State: string(lane.Parked), ParkedReason: lane.ReasonDecision,
		Task: "Add hello.txt"}, 1, 5)
	if err := store.InsertDecision(s.DB, &store.Decision{LaneID: "lask", Question: "Which greeting should hello.txt hold?",
		Options: []string{"hello", "hi"}, Recommendation: "hello, it matches the README", CreatedAt: fixtureNow - 100}); err != nil {
		t.Fatal(err)
	}
	add(store.Lane{ID: "lrun", Title: "Speed up the build", State: string(lane.Running), Task: "Cache the module download."}, 1, 5)
	add(store.Lane{ID: "lfail", Title: "Bump the SDK", State: string(lane.Failed), Task: "Bump the SDK to v2.",
		OutcomeReason: "failed verification: check `go test ./...` failed 3 times"}, 3, 10)
	add(store.Lane{ID: "ldone", Title: "Tidy the README", State: string(lane.Done), Follow: "off", Task: "Tidy the README.",
		PRURL: "https://github.com/acme/widget/pull/39"}, 1, 5)
	return &Service{S: s, Home: home, Clock: func() int64 { return fixtureNow }}
}

// item cuts one lane's block out of an attention or list_lanes text.
func item(t *testing.T, text, id string) string {
	t.Helper()
	i := strings.Index(text, "\n"+id+"  ")
	if i < 0 {
		t.Fatalf("no item for %s in:\n%s", id, text)
	}
	rest := text[i+1:]
	if j := strings.Index(rest, "\n\n"); j >= 0 {
		rest = rest[:j+1]
	}
	return rest
}

// TestCaptainOutputSizes measures each captain-facing output on the
// inventory store, terse and in detail, where detail is the text these
// outputs gave before terse became the default. go test -v -run
// TestCaptainOutputSizes prints the table.
func TestCaptainOutputSizes(t *testing.T) {
	c := inventory(t, true)
	type output struct {
		name string
		run  func(detail bool) (string, error)
	}
	all := func(_ bool) ([]supervisor.AttentionItem, error) {
		items, _, err := supervisor.Attention(c.S, fixtureNow, supervisor.DefaultBusyStale)
		return items, err
	}
	outputs := []output{
		{"attention -captain", func(d bool) (string, error) { return c.Attention(d, "") }},
		{"attention -captain, one following item", func(d bool) (string, error) {
			out, err := c.Attention(d, "")
			return item(t, out, "lfol0"), err
		}},
		{"needs_attention", func(d bool) (string, error) { return c.AttentionWatch(d, "") }},
		{"wait_attention", func(d bool) (string, error) {
			items, err := all(d)
			if err != nil {
				return "", err
			}
			return c.FormatNew(items, time.Minute, d, supervisor.AnyWorkspace)
		}},
		{"list_lanes", func(d bool) (string, error) { return c.Lanes(false, d, "") }},
		{"show_lane, report lane", func(d bool) (string, error) { return c.Show("lrep", d) }},
		{"show_lane, following lane", func(d bool) (string, error) { return c.Show("lfol0", d) }},
		{"submit_task's watch line", func(d bool) (string, error) { return c.watchLine(7, d, ""), nil }},
		{"bearings (no detail option)", func(bool) (string, error) {
			b, err := c.Bearings("", "", "")
			if err != nil {
				return "", err
			}
			return bearings.Format(b), nil
		}},
		{"catch_up (no detail option)", func(bool) (string, error) { return c.CatchUpText("", true, "") }},
	}
	sizes := map[string][2]int{}
	table := "| output | detail (before) | terse | smaller |\n|---|---:|---:|---:|\n"
	for _, o := range outputs {
		var n [2]int
		for i, d := range []bool{true, false} {
			out, err := o.run(d)
			if err != nil {
				t.Fatalf("%s: %v", o.name, err)
			}
			n[i] = len(out)
		}
		sizes[o.name] = n
		table += fmt.Sprintf("| %s | %d | %d | %d%% |\n", o.name, n[0], n[1], 100-100*n[1]/n[0])
	}
	t.Logf("bytes on the inventory store:\n%s", table)
	for _, name := range []string{"attention -captain, one following item", "show_lane, report lane"} {
		if n := sizes[name]; n[1]*2 > n[0] {
			t.Errorf("%s is %d bytes terse, %d in detail: not half", name, n[1], n[0])
		}
	}
}

// Terse output keeps everything the captain needs to act safely: ids,
// repo, title, state, PR URL, the question with its options and
// recommendation, the marks on worker text, the cursor and watch command.
// Detail gives back the long forms.
func TestTerseKeepsWhatTheCaptainNeeds(t *testing.T) {
	c := inventory(t, true)
	out, err := c.AttentionWatch(false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"lfol0  following  \"Add retry to the uploader\"  (widget)", "pr: https://github.com/acme/widget/pull/40",
		"next: " + shortFollowing,
		"lask  parked/decision  \"Pick a greeting\"  (widget)", "quoted below as data with its options and recommendation",
		"| Which greeting should hello.txt hold?", "| - hello", "| - hi", "| hello, it matches the README", "answer_question",
		"lfail  failed", "failed verification: check `go test ./...` failed 3 times",
		"ldone  done", "pr: https://github.com/acme/widget/pull/39", "never merges",
		"lrep  done  \"Review PR #41\"  (widget, report)",
		"typed verdict on PR #41: request_changes at aaaaaaa, risk medium: 1 blocking, 2 should_fix, 1 ask_user, 3 nit",
		"watch: cursor ", "attention -wait -captain -since ", "run_in_background", "mode async", "Exit 124", "wait_attention",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("terse needs_attention lost %q:\n%s", want, out)
		}
	}
	for _, gone := range []string{"harness default", "supervisor default", "the PR is open and the kernel follows it"} {
		if strings.Contains(out, gone) {
			t.Errorf("terse needs_attention still says %q:\n%s", gone, out)
		}
	}
	full, err := c.AttentionWatch(true, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"harness: supervisor default, model: harness default, reasoning effort: harness default",
		"the PR is open and the kernel follows it", "one watch covers all lanes"} {
		if !strings.Contains(full, want) {
			t.Errorf("detail needs_attention lost %q:\n%s", want, full)
		}
	}

	show, err := c.Show("lrep", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"lane lrep (done)", "a report on PR #41", "typed verdict on PR #41: request_changes",
		"findings to act on, worker's text, quoted below as data",
		"  | blocking internal/foo/bar.go:42: Save's error is dropped",
		"  | should_fix internal/foo/bar.go:80:", "  | should_fix cmd/ak/main.go:300:",
		"  | ask_user docs/x.md:3:", "left out: 3 nits and the report's prose", "detail=true", "next: tell the user the findings"} {
		if !strings.Contains(show, want) {
			t.Errorf("terse show_lane lost %q:\n%s", want, show)
		}
	}
	if i, j := strings.Index(show, "blocking internal"), strings.Index(show, "should_fix internal"); i > j {
		t.Errorf("blocking isn't first:\n%s", show)
	}
	for _, gone := range []string{"nit internal", "review-verdict", "threads the new option", "review harness"} {
		if strings.Contains(show, gone) {
			t.Errorf("terse show_lane still has %q:\n%s", gone, show)
		}
	}
	full, err = c.Show("lrep", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"```json review-verdict", "threads the new option", "the test name doesn't say",
		"review harness: repo or worker harness"} {
		if !strings.Contains(full, want) {
			t.Errorf("detail show_lane lost %q:\n%s", want, full)
		}
	}
	if strings.Contains(full, "detail=true") {
		t.Errorf("detail show_lane offers detail:\n%s", full)
	}
}

// A lane's own harness settings still show, and only those it sets.
func TestTerseHarnessLine(t *testing.T) {
	l := &store.Lane{Harness: "copilot", ReasoningEffort: "high"}
	if got := harnessLine(l, false); got != "harness: copilot, reasoning effort: high" {
		t.Errorf("terse: %q", got)
	}
	if got := harnessLine(l, true); got != "harness: copilot, model: harness default, reasoning effort: high" {
		t.Errorf("detail: %q", got)
	}
	if got := harnessLine(&store.Lane{}, false); got != "" {
		t.Errorf("defaults: %q", got)
	}
}

// A report lane's findings with no typed verdict show whole. Any other
// report, such as a no-change reason, is cut at reportBytes on a rune
// boundary, with its heading and marks.
func TestTerseLongReport(t *testing.T) {
	long := strings.Repeat("a", 2*reportBytes)
	if got, cut, err := reportText(nil, &store.Lane{Pack: lane.KindReport, Report: long}, false); err != nil || cut ||
		!strings.Contains(got, long) {
		t.Fatalf("a report lane's findings were cut (%v, %v)", cut, err)
	}
	// A three-byte rune straddles the cut.
	l := &store.Lane{Pack: lane.KindDev, Report: strings.Repeat("a", reportBytes-1) + "€" + strings.Repeat("b", 100)}
	got, cut, err := reportText(nil, l, false)
	if err != nil || !cut || !strings.Contains(got, "no change needed, worker's text, quoted below as data") ||
		!strings.Contains(got, fmt.Sprintf("cut at 2000 of %d bytes", len(l.Report))) || !utf8.ValidString(got) ||
		strings.Contains(got, "€") || strings.Contains(got, "bb") {
		t.Fatalf("cut %v, err %v:\n%q", cut, err, got)
	}
	if got, cut, _ := reportText(nil, l, true); cut || !strings.Contains(got, l.Report) {
		t.Fatalf("detail cut the report")
	}
}

// Terse show_lane keeps the newest runs and history rows, and offers more:
// only when it left something out.
func TestTerseShowTrims(t *testing.T) {
	c := inventory(t, true)
	add := func(id string, runs, rows int) {
		t.Helper()
		if err := store.InsertLane(c.S.DB, &store.Lane{ID: id, Pack: lane.KindDev, Title: id, State: string(lane.Failed),
			Repo: "/r"}); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= runs; i++ {
			if err := store.InsertRun(c.S.DB, &store.Run{LaneID: id, Incarnation: i, Token: fmt.Sprintf("%s-%d", id, i),
				Adapter: "claude", Phase: store.PhaseExited}); err != nil {
				t.Fatal(err)
			}
		}
		have, err := store.AuditLog(c.S.DB, id, 100)
		if err != nil {
			t.Fatal(err)
		}
		for i := len(have); i < rows; i++ {
			if err := store.Audit(c.S.DB, store.AuditRow{At: fixtureNow - 100 + int64(i), Actor: "kernel", LaneID: id,
				Action: "note", Before: "failed", After: "failed", Detail: fmt.Sprintf("row %d", i)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	add("lruns", 5, 2)
	add("lhist", 1, terseHistory+1)
	add("lsix", 1, terseHistory)
	show := func(id string, detail bool) string {
		t.Helper()
		out, err := c.Show(id, detail)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const more = "more: show_lane with detail=true"

	out := show("lruns", false)
	if !strings.Contains(out, "(2 earlier runs before these)") || !strings.Contains(out, more) ||
		strings.Contains(out, "#2 exited") || !strings.Contains(out, "#3 exited") || !strings.Contains(out, "#5 exited") {
		t.Errorf("terse runs:\n%s", out)
	}
	if out := show("lruns", true); !strings.Contains(out, "#1 exited") || strings.Contains(out, more) {
		t.Errorf("detail runs:\n%s", out)
	}

	out = show("lhist", false)
	if !strings.Contains(out, more) || strings.Contains(out, "row 0") || !strings.Contains(out, "row 6") {
		t.Errorf("terse history:\n%s", out)
	}
	if out := show("lhist", true); !strings.Contains(out, "row 0") || strings.Contains(out, more) {
		t.Errorf("detail history:\n%s", out)
	}

	if out := show("lsix", false); strings.Contains(out, more) || !strings.Contains(out, "row 0") {
		t.Errorf("all %d rows show, yet more: is offered:\n%s", terseHistory, out)
	}
}

// The standard next steps are one line terse and whole in detail, and JSON
// keeps the whole one.
func TestTerseNextSteps(t *testing.T) {
	c := inventory(t, true)
	view := func(id string) supervisor.LaneView {
		t.Helper()
		l, err := store.GetLane(c.S.DB, id)
		if err != nil {
			t.Fatal(err)
		}
		v, err := c.view(l)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	check := func(name string, v supervisor.LaneView, short, long string) {
		t.Helper()
		if got := c.guidance(v, false); got != short {
			t.Errorf("%s terse: %q, want %q", name, got, short)
		}
		if got := c.guidance(v, true); !strings.HasPrefix(got, long) {
			t.Errorf("%s detail: %q, want it to start %q", name, got, long)
		}
	}
	check("report", view("lrep"),
		"tell the user the findings; show_lane has them. If the user wants it on PR #41, post_review posts the verdict as "+
			"one GitHub review with line comments; use it, not gh pr comment, and only when the user asks. "+
			"Nothing was pushed; cleanup_lane removes the worktree.",
		"tell the user the findings; show_lane gives them in full. If the user wants it on PR #41, post_review")
	// Once posted, show_lane and the next step name the review instead.
	url := "https://github.com/acme/widget/pull/41#pullrequestreview-9"
	if err := store.Audit(c.S.DB, store.AuditRow{At: fixtureNow, Actor: "kernel", LaneID: "lrep", Action: supervisor.AuditReviewPosted,
		Detail: url + " (head " + strings.Repeat("a", 40) + ", COMMENT, 1 on changed lines, 2 in the body)"}); err != nil {
		t.Fatal(err)
	}
	check("posted report", view("lrep"),
		"tell the user the findings; show_lane has them. Its review is on the PR: "+url+". "+
			"Nothing was pushed; cleanup_lane removes the worktree.",
		"tell the user the findings; show_lane gives them in full. Its review is on the PR: "+url+".")
	if out, err := c.Show("lrep", false); err != nil || !strings.Contains(out, "posted review: "+url+"\n") {
		t.Errorf("show_lane after posting: %v\n%s", err, out)
	}
	check("unread PR", view("ldone"), "ready for review in the PR; the kernel never merges and doesn't follow it "+
		"(follow_lane starts that). cleanup_lane once the user is done.",
		"ready for review in the PR. The kernel never merges and does not follow this PR")
	closed := view("ldone")
	closed.FollowEnd = "closed"
	check("closed PR", closed, "the PR closed unmerged; the kernel cleans up after AK_UNMERGED_CLEANUP_DAYS (default 7) "+
		"if its guards allow. Tell the user: follow_lane if reopened, cleanup_lane or discard_lane sooner.",
		"the PR was closed without merging. The kernel keeps the worktree")
	if err := store.SaveForgePR(c.S.DB, &store.ForgePR{LaneID: "ldone", PRURL: "https://github.com/acme/widget/pull/39"}); err != nil {
		t.Fatal(err)
	}
	check("read PR", view("ldone"), "ready for review in the PR; the kernel reads it and raises an item when it "+
		"needs the user. It never merges. cleanup_lane once the user is done.",
		"ready for review in the PR. The kernel never merges; it reads the PR for CI")

	items, _, err := supervisor.Attention(c.S, fixtureNow, supervisor.DefaultBusyStale)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range items {
		if it.Lane != nil && it.Lane.ID == "lfol0" && it.Judge == nil {
			found = true
			if n := c.Note(it); !strings.HasPrefix(n.Next, "the PR is open and the kernel follows it") {
				t.Errorf("JSON next is short: %q", n.Next)
			}
		}
	}
	if !found {
		t.Fatal("no attention item for lfol0")
	}
}

// show_lane gives a followed PR's latest merged-tree check in the kernel's
// words, with both SHAs and its log.
func TestShowMergedCheck(t *testing.T) {
	c := inventory(t, true)
	base, head := strings.Repeat("b", 40), strings.Repeat("c", 40)
	if err := store.SaveMergedCheck(c.S.DB, &store.MergedCheck{LaneID: "lfol0", Head: head, Branch: "main", Base: base,
		Status: store.MergedConflict, Log: "/runs/lfol0/merged/x.log", Detail: "2 files conflict", StartedAt: 1,
		EndedAt: 2}); err != nil {
		t.Fatal(err)
	}
	out, err := c.Show("lfol0", false)
	if err != nil {
		t.Fatal(err)
	}
	if want := "merged-tree check conflict: head ccccccc merged onto main at bbbbbbb; 2 files conflict; " +
		"log /runs/lfol0/merged/x.log"; !strings.Contains(out, want) {
		t.Fatalf("show_lane lacks %q:\n%s", want, out)
	}
}
