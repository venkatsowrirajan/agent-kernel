package supervisor

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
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
		items := e.forgeItems()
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

	if err := store.SavePRVerdict(e.sv.S.DB, "rpt", l.Repo, n, head, v, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	summary := "approve (clean) at " + head[:7] + ", risk low: 0 blocking, 0 should_fix, 0 ask_user, 1 nit"
	check("; review verdict by lane rpt: "+summary, "review verdict by lane rpt: "+summary)
}
