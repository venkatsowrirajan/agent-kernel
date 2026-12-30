package dash

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// apiSplit is a real worker question, lane lab463a's ask about the API
// split, with its options and recommendation as the worker sent them.
func apiSplit(t *testing.T) store.Decision {
	t.Helper()
	b, err := os.ReadFile("testdata/question-api-split.json")
	if err != nil {
		t.Fatal(err)
	}
	var d store.Decision
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// longAsk adds a lane parked on the API split question.
func (f *fixture) longAsk() {
	f.t.Helper()
	l := f.lane(f.s.DB, "lab463a", string(lane.Parked), func(l *store.Lane) {
		l.Title, l.Repo, l.ParkedReason = "Clarify and plan: agent-kernel / software-factory-skills API split",
			"/src/agent-kernel", lane.ReasonDecision
	})
	f.moved(l.ID, "running", "parked", now-600)
	d := apiSplit(f.t)
	d.LaneID, d.CreatedAt = l.ID, now-600
	if err := store.InsertDecision(f.s.DB, &d); err != nil {
		f.t.Fatal(err)
	}
}

// render runs one of the layout's templates on data, as a page would.
func render(t *testing.T, name string, data any) string {
	t.Helper()
	pages, err := parsePages()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := pages["decisions"].ExecuteTemplate(&b, name, data); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestProse(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
	}{
		{"one line", "Should I keep it?", `<p>Should I keep it?</p>`},
		{"paragraphs", "First.\n\nSecond\nline two.", `<p>First.</p><p>Second<br>line two.</p>`},
		{"blank line with spaces", "a\n  \nb", `<p>a</p><p>b</p>`},
		{"crlf", "a\r\n\r\nb", `<p>a</p><p>b</p>`},
		{"bullets", "Pick one:\n- keep\n* drop", `<p><b class="hd">Pick one:</b></p><ul class="ql"><li class="bul">keep</li><li class="bul">drop</li></ul>`},
		{"numbers", "1. a\n2) b\n(3) c", `<ul class="ql"><li>1. a</li><li>2) b</li><li>(3) c</li></ul>`},
		{"indented item continues", "- a\n  more\nafter", `<ul class="ql"><li class="bul">a<br>more</li></ul><p>after</p>`},
		{"colon label", "Summary: three layers.", `<p><b class="hd">Summary:</b> three layers.</p>`},
		{"stop label", "Build order. K1 first.", `<p><b class="hd">Build order.</b> K1 first.</p>`},
		{"four word label", "Findings to know us: x", `<p><b class="hd">Findings to know us:</b> x</p>`},
		{"long lead is no label", "The plan is at a path: x", `<p>The plan is at a path: x</p>`},
		{"lone sentence is no label", "Nothing was filed.", `<p>Nothing was filed.</p>`},
		{"label only at paragraph start", "a\nSummary: b", `<p>a<br>Summary: b</p>`},
		{"lowercase lead is no label", "note: b", `<p>note: b</p>`},
		{"code", "run `ak show` now", `<p>run <code>ak show</code> now</p>`},
		{"several spans", "a ` b `c` d `", "<p>a <code> b </code>c<code> d </code></p>"},
		{"odd backtick", "a `b", "<p>a `b</p>"},
		{"code is escaped", "`<b>`", `<p><code>&lt;b&gt;</code></p>`},
		{"decision rows", "D1 where: (a) here [rec] / (b) there\nD2 how: (a) x / (b) y [rec]",
			`<ul class="ql"><li>D1 where: (a) here <span class="rec">[rec]</span> / (b) there</li>` +
				`<li>D2 how: (a) x / (b) y <span class="rec">[rec]</span></li></ul>`},
		{"dashed decision rows", "  - D1 a [rec]\n  - D2 b",
			`<ul class="ql"><li class="bul">D1 a <span class="rec">[rec]</span></li><li class="bul">D2 b</li></ul>`},
		{"Dx in a sentence stays text", "Did it?", `<p>Did it?</p>`},
		{"script", "<script>alert(1)</script>", `<p>&lt;script&gt;alert(1)&lt;/script&gt;</p>`},
		{"javascript link text", "[x](javascript:alert(1)) <a href=\"javascript:x\">y</a>",
			`<p>[x](javascript:alert(1)) &lt;a href=&#34;javascript:x&#34;&gt;y&lt;/a&gt;</p>`},
		{"hostile label", "<img src=x onerror=a>: b", `<p>&lt;img src=x onerror=a&gt;: b</p>`},
		{"hostile item", "- <i>x</i> [rec]", `<ul class="ql"><li class="bul">&lt;i&gt;x&lt;/i&gt; <span class="rec">[rec]</span></li></ul>`},
		{"control characters show", "a\x1b[31mb", "<p>a\u241b[31mb</p>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := render(t, "prose", prose(tc.in)); got != tc.want {
				t.Errorf("prose(%q)\n got %s\nwant %s", tc.in, got, tc.want)
			}
		})
	}
}

// TestMarkdown checks the captain's reply gets bold, links and headings,
// and that a worker's quote with the same text shows it literally: only
// the captain's own words get markup.
func TestMarkdown(t *testing.T) {
	for _, tc := range []struct {
		name, in, md, worker string
	}{
		{"bold", "a **b c** d **e", `<p>a <b>b c</b> d **e</p>`, `<p>a **b c** d **e</p>`},
		{"bold item", "- **Yes**, merged", `<ul class="ql"><li class="bul"><b>Yes</b>, merged</li></ul>`,
			`<ul class="ql"><li class="bul">**Yes**, merged</li></ul>`},
		{"link", "see [PR 12](https://example.com/pr/12?a=1&b=2).",
			`<p>see <a href="https://example.com/pr/12?a=1&amp;b=2" rel="noopener noreferrer nofollow" target="_blank">PR 12</a>.</p>`,
			`<p>see [PR 12](https://example.com/pr/12?a=1&amp;b=2).</p>`},
		{"heading", "## Next\nDo it.", `<p><b class="hd">Next</b></p><p>Do it.</p>`, `<p>## Next<br>Do it.</p>`},
		{"hostile bold", "**<i>x</i>**", `<p><b>&lt;i&gt;x&lt;/i&gt;</b></p>`, `<p>**&lt;i&gt;x&lt;/i&gt;**</p>`},
		{"other schemes stay text", "[x](javascript:alert(1))", `<p>[x](javascript:alert(1))</p>`, `<p>[x](javascript:alert(1))</p>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := render(t, "prose", markdown(tc.in)); got != tc.md {
				t.Errorf("markdown(%q)\n got %s\nwant %s", tc.in, got, tc.md)
			}
			if got := render(t, "prose", prose(tc.in)); got != tc.worker {
				t.Errorf("prose(%q)\n got %s\nwant %s", tc.in, got, tc.worker)
			}
		})
	}
	// A worker's quote on a card, as the "quote" template draws it.
	card := render(t, "quote", Text{Quote: "Merged, see **PR 12** at https://example.com/pr/12 or [it](https://example.com/pr/12)", Who: "worker"})
	if !strings.Contains(card, "Merged, see **PR 12** at https://example.com/pr/12 or [it](https://example.com/pr/12)") ||
		strings.Contains(card, "<a ") || strings.Contains(card, "<b>") {
		t.Errorf("a worker's quote got markup: %s", card)
	}
	// A worker's option label goes through the spans template alone.
	in := "**keep** it, see [PR 12](https://example.com/pr/12)"
	if got := render(t, "spans", spans(in)); got != "**keep** it, see [PR 12](https://example.com/pr/12)" {
		t.Errorf("a worker's option label got markup: %s", got)
	}
}

// TestProseFolds checks that long text keeps its first paragraph open and
// folds the rest behind a <details> that names the section labels.
func TestProseFolds(t *testing.T) {
	long := strings.Repeat("word ", 100)
	got := render(t, "prose", prose("Ask?\n\nSummary: "+long+"\n\nBuild order. x\n\n<b>Hostile</b>: y"))
	want := `<p>Ask?</p><details class="more"><summary><span>Read the rest: <b>Summary</b> · <b>Build order</b></span></summary>` +
		`<p><b class="hd">Summary:</b> ` + strings.TrimSpace(long) + `</p><p><b class="hd">Build order.</b> x</p>` +
		`<p>&lt;b&gt;Hostile&lt;/b&gt;: y</p></details>`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := render(t, "prose", prose(long)); strings.Contains(got, "<details") {
		t.Errorf("one long paragraph folded: %s", got)
	}
}

// TestProseQuestion lays out a real worker question (lane lab463a's API
// split ask) and checks it reads as sections: the ask open, each label
// bold and listed on the fold, the findings as list rows, every word kept.
func TestProseQuestion(t *testing.T) {
	in := apiSplit(t).Question
	got := render(t, "prose", prose(in))
	ask, rest, ok := strings.Cut(got, `<details class="more">`)
	if !ok {
		t.Fatalf("not folded: %s", got)
	}
	if !strings.HasPrefix(ask, "<p>The API split plan is at ~/.cache/ak-briefs/api-split-plan.md.") || strings.Count(ask, "<p>") != 1 {
		t.Errorf("the open part isn't the ask alone: %s", ask)
	}
	for _, want := range []string{
		`<summary><span>Read the rest: <b>Summary</b> · <b>Build order</b> · <b>Findings to know</b> · <b>Overlaps</b></span></summary>`,
		`<p><b class="hd">Summary:</b> there are three layers.`,
		`<p><b class="hd">Build order.</b> These can start now:`,
		`<p><b class="hd">Findings to know:</b></p><ul class="ql"><li>(1) I found no &#34;meta-muse&#34; layer.`,
		`<li>(5) Eval copies the kernel&#39;s hc session tag (signal_test.go:33).</li></ul>`,
		`<code>ak skills contract -json</code>`,
		`<p><b class="hd">Overlaps:</b> K4 and workspaces #382`,
	} {
		if !strings.Contains(rest, want) {
			t.Errorf("missing %s", want)
		}
	}
	if n := strings.Count(rest, "<li>"); n != 5 {
		t.Errorf("%d findings rows, want 5", n)
	}
	if words, kept := strings.Fields(in), strings.Fields(tagless(got)); len(kept) < len(words) {
		t.Errorf("dropped words: %d of %d kept", len(kept), len(words))
	}
}

// TestProseOptionLabels runs the same question's options through the
// row form the template uses, so each [rec] stands out.
func TestProseOptionLabels(t *testing.T) {
	got := render(t, "spans", spans("D3 captain skills: (a) `skill` MCP tool per #12 [rec] / (b) kernel-generated local marketplace plugin"))
	want := `D3 captain skills: (a) <code>skill</code> MCP tool per #12 <span class="rec">[rec]</span> / (b) kernel-generated local marketplace plugin`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// tagless drops the markup prose adds, for a rough word count.
func tagless(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == '<':
			in = true
			b.WriteRune(' ')
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// longAskDriver opens the API split card and reports what shows of its
// question: the one-line ask, whether the whole question shows before
// What's behind this opens, and once it does its section labels, findings
// rows and code, and the [rec] marks in the options' radio labels.
const longAskDriver = `
var card = Array.from(document.querySelectorAll("article.card")).find(function (a) { return a.textContent.indexOf("API split") >= 0; });
card.querySelector(":scope > details").open = true;
var why = card.querySelector("details.why"), q = why.querySelector('blockquote[data-who="the worker\'s full question"]');
function shown(sel) { return Array.from(q.querySelectorAll(sel)).filter(function (e) { return e.checkVisibility(); }).length; }
var out = { ask: card.querySelector("blockquote.ask").textContent.slice(0, 30),
  folded: { labels: shown("b.hd"), rows: shown(".ql li"), list: shown(".wopts"),
    recs: Array.from(card.querySelectorAll("form .pick .rec")).filter(function (e) { return e.checkVisibility(); }).length } };
why.querySelector("summary").click();
await wait(50);
out.open = { labels: shown("b.hd"), rows: shown(".ql li"), code: shown("code") };
done(out);
`

// The API split question leads with its first line, and its whole text,
// laid out with its sections, sits in What's behind this.
func TestLongQuestionInBrowser(t *testing.T) {
	chrome(t)
	srv, ln := demoServer(t, (*fixture).longAsk)
	res, console := browse(t, srv, ln, visit{path: "/", drive: longAskDriver})
	if len(console) > 0 {
		t.Errorf("console: %v", console)
	}
	want := map[string]any{
		"ask":    "The API split plan is at ~/.ca",
		"folded": map[string]any{"labels": 0.0, "rows": 0.0, "list": 0.0, "recs": 7.0},
		"open":   map[string]any{"labels": 4.0, "rows": 5.0, "code": 9.0},
	}
	for k, v := range want {
		if got, _ := json.Marshal(res[k]); string(got) != string(must(json.Marshal(v))) {
			t.Errorf("%s: got %s, want %v", k, got, v)
		}
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}
