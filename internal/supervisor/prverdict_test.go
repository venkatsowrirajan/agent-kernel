package supervisor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A lane that delivered a PR shows the newest typed verdict on its delivered
// head, in show_lane's line and on the merge_ready item, or says none is
// stored. Neither changes readiness.
func TestMergeReadyVerdict(t *testing.T) {
	e, pf := newForgeEnv(t)
	e.forgeOn(true)
	pf.forge.urlBase = "https://github.com/o/r"
	l, head := e.delivered()
	_, _, n, err := devlane.ParsePRURL(l.PRURL)
	if err != nil {
		t.Fatal(err)
	}
	pf.set(l.PRURL, green(l, head))
	e.forgeTick()
	check := func(lead, line string) {
		t.Helper()
		// The fork's checkout below isn't a git repo, so git can't find its
		// base and the kernel rejects its verdict, in an item of its own.
		items := slices.DeleteFunc(e.forgeItems(), func(it AttentionItem) bool { return it.Kind == AttnVerdictRejected })
		if len(items) != 1 || items[0].Kind != AttnMergeReady || !strings.HasSuffix(items[0].Note().Text, lead) {
			t.Fatalf("items %q, want a merge_ready lead ending %q", itemText(items), lead)
		}
		got, err := PRVerdictLine(e.sv.S.DB, l)
		if err != nil || got != line {
			t.Fatalf("verdict line %q %v, want %q", got, err, line)
		}
	}
	check("; no typed review verdict is stored on this head",
		"review verdict: none stored on the delivered head "+short(head))

	conf := 90
	v := store.PRVerdict{Schema: 1, HeadSHA: head, Verdict: "approve", Risk: &store.PRRisk{Level: "low", Reason: "r"},
		Findings: []store.PRFinding{{Severity: "nit", Where: "a.go", Text: "t", Confidence: &conf}},
		Coverage: &store.PRCoverage{Reviewed: []string{"hello.txt"}, Unreviewed: []string{}}}
	// A verdict on another head, or another PR, says nothing of this one.
	if err := store.SavePRVerdict(e.sv.S.DB, "other", l.Repo, n, strings.Repeat("a", 40), v, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.SavePRVerdict(e.sv.S.DB, "elsewhere", l.Repo, n+1, head, v, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	check("; no typed review verdict is stored on this head",
		"review verdict: none stored on the delivered head "+short(head))

	// A review lane from another checkout of the same origin, such as a
	// worktree of the repo, stores the verdict the PR lane reads. A review of
	// another repo's PR with the same number and head does not.
	v.BaseSHA, v.Intent = head, "stated"
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	report := "```json review-verdict\n" + string(b) + "\n```\n"
	// The kernel asks git in the review lane's checkout for the base.
	wt := filepath.Join(l.Repo, ".claude", "worktrees", "x")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*store.Lane{
		{ID: "fork", Pack: lane.KindReport, State: "done", Repo: t.TempDir(), OriginURL: "git@github.com:p/r.git", PR: n, StartAt: head},
		{ID: "rpt", Pack: lane.KindReport, State: "done", Repo: wt,
			OriginURL: l.OriginURL, PR: n, StartAt: head},
	} {
		if err := store.InsertLane(e.sv.S.DB, r); err != nil {
			t.Fatal(err)
		}
		if err := e.sv.recordPRVerdict(e.sv.S.DB, r, 0, 0, report); err != nil {
			t.Fatal(err)
		}
		if r.ID == "fork" {
			check("; no typed review verdict is stored on this head",
				"review verdict: none stored on the delivered head "+short(head))
		}
	}
	summary := "approve (clean) at " + head[:7] + ", risk low: 0 blocking, 0 should_fix, 0 ask_user, 1 nit"
	check("; review verdict by lane rpt: "+summary, "review verdict by lane rpt: "+summary)
}

// A review lane that finished on the PR's head with no typed verdict holds
// the merge, and every surface says so with the audit's reason: the
// merge_ready item, show_lane's lines for both lanes and the review gate.
func TestMergeReadyNoVerdict(t *testing.T) {
	e, pf := newForgeEnv(t)
	e.forgeOn(true)
	pf.forge.urlBase = "https://github.com/o/r"
	l, head := e.delivered()
	_, _, n, err := devlane.ParsePRURL(l.PRURL)
	if err != nil {
		t.Fatal(err)
	}
	pf.set(l.PRURL, green(l, head))
	e.forgeTick()
	r := &store.Lane{ID: "rpt", Pack: lane.KindReport, State: "done", Repo: l.Repo, OriginURL: l.OriginURL, PR: n,
		StartAt: head, Report: "findings"}
	if err := store.InsertLane(e.sv.S.DB, r); err != nil {
		t.Fatal(err)
	}
	if err := e.sv.recordPRVerdict(e.sv.S.DB, r, 0, 0, "```json review-verdict\n{\"schema\":1}\n```\n"); err != nil {
		t.Fatal(err)
	}
	parseErr := `malformed verdict block: head_sha "" isn't a lowercase hex commit of 7 to 40 digits`
	why := strconv.Quote(parseErr)
	words := "review ran, no verdict recorded for " + short(head) + " (lane rpt: " + why + ")"
	items := e.forgeItems()
	slices.SortFunc(items, func(a, b AttentionItem) int { return strings.Compare(a.Kind, b.Kind) })
	if len(items) != 2 || items[0].Kind != AttnMergeReady || !strings.HasSuffix(items[0].Note().Text, "; "+words) ||
		items[0].Judge.NoVerdict == nil || items[0].Judge.Hold != GreenNoVerdict {
		t.Fatalf("items %q, want a merge_ready lead ending %q", itemText(items), words)
	}
	// The rejection is an item of its own too, naming the review lane, the
	// PR and the whole parse error, so the captain can review again.
	rejected := "review lane rpt of PR #" + strconv.Itoa(n) + " at " + short(head) +
		" stored no typed verdict: the kernel rejected its block: " + parseErr
	if it := items[1]; it.Kind != AttnVerdictRejected || it.Lane.ID != "rpt" || it.Note().Text != rejected ||
		!it.Note().WorkerWords {
		t.Fatalf("items %q, want a %s item %q", itemText(items), AttnVerdictRejected, rejected)
	}
	if got, err := PRVerdictLine(e.sv.S.DB, l); err != nil || got != "review verdict: "+words {
		t.Fatalf("PR lane's verdict line %q %v", got, err)
	}
	if got, err := PRVerdictLine(e.sv.S.DB, r); err != nil || got != "typed verdict: "+words {
		t.Fatalf("review lane's verdict line %q %v", got, err)
	}
	gs, err := MergeGates(e.sv.S.DB, MergeInput{Lane: l})
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range gs {
		if g.Name == GateReview && (g.Holds || !g.NoVerdict || g.Value != words) {
			t.Fatalf("review gate %+v, want held with %q", g, words)
		}
	}
	// A report with no block at all gives the audit's missing reason.
	if err := e.sv.recordPRVerdict(e.sv.S.DB, r, 0, 0, "prose only"); err != nil {
		t.Fatal(err)
	}
	words = "review ran, no verdict recorded for " + short(head) + ` (lane rpt: "the report has no typed verdict block")`
	if got, err := PRVerdictLine(e.sv.S.DB, l); err != nil || got != "review verdict: "+words {
		t.Fatalf("PR lane's verdict line %q %v", got, err)
	}
	for _, it := range e.forgeItems() {
		if it.Kind == AttnVerdictRejected {
			t.Fatalf("a report with no block still has a %s item: %q", AttnVerdictRejected, it.Note().Text)
		}
	}
}

// cleanReview stores a clean typed verdict on head of l's PR from a PR
// review lane, as a factory-reviewer round would.
func (e *env) cleanReview(l *store.Lane, id, head string) { e.review(l, id, head, true) }

// review stores a typed verdict on head of l's PR from a PR review lane:
// clean, or request_changes with a should_fix finding.
func (e *env) review(l *store.Lane, id, head string, clean bool) {
	e.t.Helper()
	_, _, n, err := devlane.ParsePRURL(l.PRURL)
	if err != nil {
		e.t.Fatal(err)
	}
	// The base is a commit git finds in the repo, as the kernel checks.
	base := git(e.t, l.Repo, "rev-parse", "main")
	v := store.PRVerdict{Schema: 1, HeadSHA: head, BaseSHA: base, Verdict: "approve", Intent: "stated",
		Risk: &store.PRRisk{Level: "low", Reason: "r"}, Findings: []store.PRFinding{},
		Coverage: &store.PRCoverage{Reviewed: []string{"hello.txt"}, Unreviewed: []string{}}}
	if !clean {
		conf := 90
		v.Verdict = "request_changes"
		v.Findings = []store.PRFinding{{Severity: "should_fix", Where: "hello.txt", Text: "t", Confidence: &conf}}
	}
	b, err := json.Marshal(v)
	if err != nil {
		e.t.Fatal(err)
	}
	r := &store.Lane{ID: id, Pack: lane.KindReport, State: "done", Repo: l.Repo, OriginURL: l.OriginURL, PR: n,
		StartAt: head}
	if err := store.InsertLane(e.sv.S.DB, r); err != nil {
		e.t.Fatal(err)
	}
	if err := e.sv.recordPRVerdict(e.sv.S.DB, r, 0, 0, "```json review-verdict\n"+string(b)+"\n```\n"); err != nil {
		e.t.Fatal(err)
	}
}

// A green PR gets the kernel's merge recommendation only with a clean typed
// review verdict on its exact head. Without one, its merge_ready item leads
// with the dashboard's words for why.
func TestMergeReadyNeedsReview(t *testing.T) {
	lead := func(head string) string {
		return "CI is green on the delivered head " + short(head) + ", the PR merges cleanly into main and no " +
			"changes request is outstanding"
	}
	item := func(e *env) AttentionItem {
		t.Helper()
		items := e.forgeItems()
		if len(items) != 1 || items[0].Kind != AttnMergeReady {
			t.Fatalf("items %q, want one merge_ready", itemText(items))
		}
		return items[0]
	}
	cases := []struct {
		name, review, action, hold string
	}{
		{"no review", "", "escalate", GreenNoReview},
		{"clean review of this head", "head", "recommend_merge", ""},
		{"clean review of an older head", "old", "escalate", GreenNoReview},
		{"unclean review of this head", "unclean", "escalate", GreenUnclean},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, pf := newForgeEnv(t)
			e.forgeOn(true)
			pf.forge.urlBase = "https://github.com/o/r"
			l, head := e.delivered()
			switch c.review {
			case "head":
				e.cleanReview(l, "rpt", head)
			case "old":
				e.cleanReview(l, "rpt", strings.Repeat("a", 40))
			case "unclean":
				e.review(l, "rpt", head, false)
			}
			pf.set(l.PRURL, green(l, head))
			e.forgeTick()
			it := item(e)
			text := it.Note().Text
			if it.Judge.Verdict.Action != c.action || it.Judge.Hold != c.hold {
				t.Fatalf("verdict %s, hold %q; want %s, %q", it.Judge.Verdict.Action, it.Judge.Hold, c.action, c.hold)
			}
			if c.hold == "" {
				if !strings.HasPrefix(text, lead(head)+"; review verdict by lane rpt: approve (clean)") {
					t.Fatalf("text %q", text)
				}
				return
			}
			if !strings.HasPrefix(text, c.hold+": "+lead(head)) || strings.Contains(it.Judge.Verdict.Reason, "the captain merges") {
				t.Fatalf("text %q, reason %q", text, it.Judge.Verdict.Reason)
			}
			// The item reads the gate again on each render: a clean review
			// that lands later on this head lifts the hold, though the
			// verdict recorded when CI went green stays.
			e.cleanReview(l, "rpt2", head)
			if it := item(e); it.Judge.Hold != "" || !strings.HasPrefix(it.Note().Text, lead(head)) {
				t.Fatalf("after a clean review: hold %q, text %q", it.Judge.Hold, it.Note().Text)
			}
		})
	}
}

// A reviewer's slip in a kernel-known SHA doesn't lose the verdict. A head
// prefix is read as the head the lane reviewed, and a base prefix, or one
// padded with zeros, as the one commit git finds for it. A SHA naming
// another commit is still rejected, with an item that says why.
func TestRecordPRVerdictSHAs(t *testing.T) {
	e, pf := newForgeEnv(t)
	pf.forge.urlBase = "https://github.com/o/r"
	l, head := e.delivered()
	_, _, n, err := devlane.ParsePRURL(l.PRURL)
	if err != nil {
		t.Fatal(err)
	}
	base := git(t, l.Repo, "rev-parse", "main")
	r := &store.Lane{ID: "rpt", Pack: lane.KindReport, State: "done", Repo: l.Repo, OriginURL: l.OriginURL, PR: n,
		StartAt: head, Report: "findings"}
	if err := store.InsertLane(e.sv.S.DB, r); err != nil {
		t.Fatal(err)
	}
	report := func(h, b string) string {
		return "```json review-verdict\n" + `{"schema":1,"head_sha":"` + h + `","base_sha":"` + b +
			`","verdict":"approve","intent":"stated","risk":{"level":"low","reason":"r"},"findings":[],` +
			`"coverage":{"reviewed":["hello.txt"]}}` + "\n```\n"
	}
	rejected := func() []AttentionItem {
		var out []AttentionItem
		for _, it := range e.forgeItems() {
			if it.Kind == AttnVerdictRejected {
				out = append(out, it)
			}
		}
		return out
	}
	padded := base[:8] + strings.Repeat("0", 32)
	for _, c := range [][2]string{{head, padded}, {head[:7], base[:10]}, {head[:9] + strings.Repeat("0", 31), base}} {
		if err := e.sv.recordPRVerdict(e.sv.S.DB, r, 0, 0, report(c[0], c[1])); err != nil {
			t.Fatal(err)
		}
		v, err := HeadVerdict(e.sv.S.DB, l, n, head)
		if err != nil || v == nil || v.Verdict.HeadSHA != head || v.Verdict.BaseSHA != base {
			t.Fatalf("head %s, base %s: stored %+v %v, want head %s and base %s", c[0], c[1], v, err, head, base)
		}
		if items := rejected(); len(items) != 0 {
			t.Fatalf("head %s, base %s: items %q", c[0], c[1], itemText(items))
		}
	}
	for _, c := range []struct{ head, base, want string }{
		{strings.Repeat("a", 40), base, "but the lane reviewed " + head},
		{head, strings.Repeat("f", 40), "names no single commit"},
		{head, "fedcba9", "names no single commit"},
	} {
		if err := e.sv.recordPRVerdict(e.sv.S.DB, r, 0, 0, report(c.head, c.base)); err != nil {
			t.Fatal(err)
		}
		if v, err := HeadVerdict(e.sv.S.DB, l, n, head); v != nil || err != nil {
			t.Fatalf("head %s, base %s: stored %+v %v", c.head, c.base, v, err)
		}
		items := rejected()
		if len(items) != 1 || !strings.Contains(items[0].Note().Text, "review lane rpt of PR #"+strconv.Itoa(n)) ||
			!strings.Contains(items[0].Note().Text, c.want) {
			t.Fatalf("head %s, base %s: items %q, want one naming lane rpt and %q", c.head, c.base, itemText(items), c.want)
		}
	}
	// Cleanup closes the lane, which ends the item.
	r.State = string(lane.Closed)
	if err := store.SaveLane(e.sv.S.DB, r, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	if items := rejected(); len(items) != 0 {
		t.Fatalf("closed lane: items %q", itemText(items))
	}
}
