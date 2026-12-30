package docmd

import (
	"os"
	"strings"
	"testing"
)

func plan(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile("testdata/plan.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(src)
}

func TestParsePlan(t *testing.T) {
	d := Parse([]byte(plan(t)))
	if len(d.Problems) != 0 {
		t.Fatalf("problems: %v", d.Problems)
	}
	if got := d.Title.String(); got != "Decision docs in dash" {
		t.Errorf("title %q", got)
	}
	if p := d.Section(SecProblem); p == nil || !strings.HasPrefix(p.Blocks[0].Spans.String(), "The captain builds HTML") {
		t.Errorf("problem %+v", p)
	}
	if r := d.Section(SecRecommendation); r == nil || len(r.Blocks) != 1 {
		t.Errorf("recommendation %+v", r)
	}
	if d.PRs == nil || len(d.PRs.Rows) != 5 || d.PRs.Rows[0][1][0].Text != "internal/docmd" || !d.PRs.Rows[0][1][0].Code {
		t.Fatalf("PRs %+v", d.PRs)
	}
	if len(d.Decisions) != 7 {
		t.Fatalf("%d decisions", len(d.Decisions))
	}
	for i, dec := range d.Decisions {
		recs := 0
		for _, o := range dec.Options {
			if o.Rec {
				recs++
			}
		}
		if dec.Num != i+1 || len(dec.Options) < 2 || len(dec.Options) > 3 || recs != 1 {
			t.Errorf("decision %d: num %d, %d options, %d recs", i+1, dec.Num, len(dec.Options), recs)
		}
	}
	first := d.Decisions[0]
	rec := first.Options[first.Rec()]
	if first.Question.String() != "Does lavish-axi stay?" ||
		rec.Label.String() != "Only for visual one-offs you ask for, like a diagram or a mock" ||
		rec.Why.String() != "it can't take markdown and publishes to a third-party host on share" {
		t.Errorf("decision 1: %q, %q, %q", first.Question, rec.Label, rec.Why)
	}
	if d.Decisions[4].Options[0].Why != nil {
		t.Errorf("decision 5's [rec] has no reason, got %q", d.Decisions[4].Options[0].Why)
	}
	if d.Appendix != "decision-docs-plan-appendix.md" || d.AppendixLine != 53 {
		t.Errorf("appendix %q at %d", d.Appendix, d.AppendixLine)
	}
}

// TestParseBroken edits plan.md to break one rule at a time. at is the start
// of the line the problem must name.
func TestParseBroken(t *testing.T) {
	const (
		title   = "# Decision docs in dash\n"
		option  = "   - Store the path and read the file on each page load\n"
		problem = "## Problem\n\nThe captain builds HTML with lavish-axi every time it needs a decision from you, and your picks come back through `lavish-axi poll`, outside kernel state.\nSo a restart loses the wait, nothing shows in dash, and the page is a one-off design job each time.\n\n"
		appx    = "Appendix: decision-docs-plan-appendix.md\n"
	)
	for _, tc := range []struct {
		name, old, new string
		hard           bool
		at, rule       string
	}{
		{"no title", title, "Decision docs in dash\n", true, "Decision docs", "the first line must be the # title"},
		{"text before title", title, "Draft.\n\n" + title, true, "Draft.", "the first line must be the # title"},
		{"one option", option, "", true, "3. Does", "decision 3 has 1 options, not 2 to 6"},
		{"seven options", option, strings.Repeat("   - Another\n", 6), true, "3. Does", "decision 3 has 7 options, not 2 to 6"},
		{"two rec", option, "   - Store the path [rec] fresher\n", true, "3. Does", "decision 3 has more than one [rec]"},
		{"paragraph in decisions", "3. Does", "\nA paragraph.\n\n3. Does", true, "A paragraph.", "a block that is not the numbered list inside Decisions"},
		{"bullet decisions", "1. Does", "- Does", true, "- Does", "a block that is not the numbered list inside Decisions"},
		// A line after Appendix makes the Appendix line a paragraph in
		// Decisions. The plan as saved had one.
		{"text after appendix", appx, appx + "\nUser decision (2026-12-29): all 7 recommendations accepted.\n", true, "Appendix:", "a block that is not the numbered list inside Decisions"},
		{"duplicate section", "## PRs", "## Problem\n\nAgain.\n\n## PRs", true, "## Problem\n\nAgain", "a second ## Problem section"},
		{"out of order", "## PRs", "## Decisions\n\n## PRs", true, "## PRs", "## PRs must come before ## Decisions"},
		{"misnumbered", "4. How", "5. How", true, "5. How", "decision 4 is not numbered 4"},
		{"two-line question", "1. Does lavish-axi stay?\n", "1. Does lavish-axi stay?\n   Or go?\n", true, "1. Does", "a decision's question must be one line"},
		{"two-line option", "entirely\n", "entirely\n     and from the docs\n", true, "   - Drop", "an option must be one line"},
		// goldmark drops a row's cells past the header's count.
		{"extra table cell", "| ~450 lines | none |", "| ~450 lines | none | stray |", true, "| 1 |", "text on this line is missing from the parse"},
		{"long problem", "each time.", "each time. A third. A fourth.", false, "## Problem", "Problem is longer than one paragraph of 2 sentences on 2 lines"},
		{"no problem", problem, "", false, title, "no ## Problem section"},
		{"unknown section", "## Decisions", "## Risks\n\nNone.\n\n## Decisions", false, "## Risks", "section not in the shape"},
		{"PR table column", "| Depends on |", "| Needs |", false, "| # |", "the PR table's columns must be #, What it lands, Size (estimate), Depends on"},
		{"text before section", title, title + "\nA note.\n", false, "A note.", "text before the first ## section"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Replace(plan(t), tc.old, tc.new, 1)
			if src == plan(t) {
				t.Fatal("the edit changed nothing")
			}
			d := Parse([]byte(src))
			if d.Raw != src {
				t.Fatal("Raw is not the source")
			}
			if d.Broken() != tc.hard {
				t.Fatalf("Broken() = %v, problems %v", d.Broken(), d.Problems)
			}
			want := Problem{Line: lineOf(t, src, tc.at), Rule: tc.rule, Hard: tc.hard}
			// A hard case's first hard problem is the one it breaks. A soft
			// case lists its warning.
			for _, p := range d.Problems {
				if p == want {
					return
				}
				if p.Hard {
					break
				}
			}
			t.Fatalf("problems %v, want %v", d.Problems, want)
		})
	}
}

// lineOf returns the line where prefix starts in src.
func lineOf(t *testing.T, src, prefix string) int {
	t.Helper()
	i := strings.Index(src, "\n"+prefix)
	if strings.HasPrefix(src, prefix) {
		i = -1
	} else if i < 0 {
		t.Fatalf("no line starts with %q", prefix)
	}
	return strings.Count(src[:i+1], "\n") + 1
}

func TestParseNotUTF8(t *testing.T) {
	d := Parse([]byte("# T\n\n## Problem\n\nbad \xff byte\n"))
	if !d.Broken() || d.Problems[0].String() != "line 5, the doc is not UTF-8" || d.Raw != "# T\n\n## Problem\n\nbad \xff byte\n" {
		t.Fatalf("%v, raw %q", d.Problems, d.Raw)
	}
}

func TestParseTooBig(t *testing.T) {
	src := "# T\n\n" + strings.Repeat("x\n", MaxSize)
	d := Parse([]byte(src))
	if !d.Broken() || d.Problems[0].Rule != "the doc is over 64 KiB" || d.Raw != src {
		t.Fatalf("%v", d.Problems)
	}
}

// TestParseUntrusted checks that links, raw HTML and reference definitions
// stay text in the tree and are not dropped.
func TestParseUntrusted(t *testing.T) {
	src := "# T <b>x</b>\n\n## Problem\n\nSee <script>alert(1)</script>, [the site](https://example.com \"Home\") and <https://example.org>.\n\n" +
		"## Recommendation\n\n<div onclick=\"x()\">Raw</div>\n\n[ref]: https://example.net\n\n" +
		"## Decisions\n\n1. Click <a href=\"u\">here</a>?\n   - Yes, open `<script>` [rec] because <b>bold</b>\n   - No, [go](javascript:alert(1)) away\n"
	d := Parse([]byte(src))
	if len(d.Problems) != 0 {
		t.Fatalf("problems %v", d.Problems)
	}
	rec := d.Section(SecRecommendation).Blocks
	for _, c := range []struct{ got, want string }{
		{d.Title.String(), "T <b>x</b>"},
		{d.Section(SecProblem).Blocks[0].Spans.String(), `See <script>alert(1)</script>, the site (https://example.com "Home") and https://example.org.`},
		{rec[0].Text, "<div onclick=\"x()\">Raw</div>\n"},
		{rec[1].Spans.String(), "[ref]: https://example.net"},
		{d.Decisions[0].Question.String(), `Click <a href="u">here</a>?`},
		{d.Decisions[0].Options[0].Label.String(), "Yes, open <script>"},
		{d.Decisions[0].Options[0].Why.String(), "because <b>bold</b>"},
		{d.Decisions[0].Options[1].Label.String(), "No, go (javascript:alert(1)) away"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	if rec[0].Kind != HTML || !d.Decisions[0].Options[0].Label[1].Code {
		t.Errorf("kinds: %+v %+v", rec[0], d.Decisions[0].Options[0].Label)
	}
}

// ParseProse holds a doc to none of the shape's rules: an appendix with no
// title, a second Problem or prose inside Decisions parses whole, with
// every line's text in the tree. Lost text, bad UTF-8 and size still make
// it raw.
func TestParseProse(t *testing.T) {
	for name, src := range map[string]string{
		"no title":                "Evidence first.\n\n## Evidence\n\n- one\n- two\n",
		"second problem":          "# A\n\n## Problem\n\nOne.\n\n## Problem\n\nTwo.\n",
		"prose in decisions":      "# A\n\n## Decisions\n\nA paragraph, not a list.\n\n- Arrow [rec] columnar\n",
		"plan with extra section": strings.Replace(plan(t), "## Decisions", "## Notes\n\nKept.\n\n## Decisions", 1),
	} {
		t.Run(name, func(t *testing.T) {
			d := ParseProse([]byte(src))
			if d.Broken() || len(d.Problems) > 0 {
				t.Fatalf("problems %v", d.Problems)
			}
			if Parse([]byte(src)).Problems == nil {
				t.Fatal("Parse finds nothing wrong either, so the case tests nothing")
			}
		})
	}
	lost := strings.Replace(plan(t), "| ~450 lines | none |", "| ~450 lines | none | stray |", 1)
	if d := ParseProse([]byte(lost)); !d.Broken() || d.Problems[0].Rule != "text on this line is missing from the parse" {
		t.Errorf("lost text: %v", d.Problems)
	}
	if d := ParseProse([]byte("# A\n\xff\n")); !d.Broken() || d.Problems[0].Rule != "the doc is not UTF-8" {
		t.Errorf("bad UTF-8: %v", d.Problems)
	}
}
