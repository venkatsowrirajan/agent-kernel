package dash

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// docAppendix is the appendix the plan fixture registers with.
const docAppendix = `# Decision docs in dash: appendix

Evidence behind the plan. <script>alert(1)</script>

## Evidence

- ` + "`internal/dash/capmsg.go:110`" + ` posts a message through ` + "`Config.Write`" + `.
- See [the design](https://example.com/design) for more.
`

// brokenDoc breaks the shape: its first decision has one option.
const brokenDoc = `# Pick a loader

## Problem

The loader is slow. <img src=x onerror="alert(1)">

## Decisions

1. Which loader?
   - Arrow [rec] it's columnar
`

// readDoc has no decisions, so it's only to read.
const readDoc = `# Weekly catch-up

## Problem

Three lanes landed and one waits on CI.

## Recommendation

Nothing for you to decide.
`

// addDoc registers body as name in the fixture's store and returns its id.
func (f *fixture) addDoc(name, body, appendix string, at int64) int64 {
	f.t.Helper()
	d, err := store.AddDoc(f.s.DB, store.Doc{WorkspaceID: store.NoWorkspace, Name: name, Path: "/plans/" + name,
		Body: body, Appendix: appendix}, at)
	if err != nil {
		f.t.Fatal(err)
	}
	return d.ID
}

// planDoc is the decision-docs plan, docmd's own fixture.
func planDoc(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../docmd/testdata/plan.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// docs registers three docs: the plan with its appendix, a doc that
// breaks the shape and one with nothing to decide.
func (f *fixture) docs() {
	f.t.Helper()
	f.addDoc("decision-docs-plan.md", planDoc(f.t), docAppendix, now-600)
	f.addDoc("loader.md", brokenDoc, "", now-300)
	f.addDoc("catch-up.md", readDoc, "", now-120)
}

func docRig(t *testing.T, more ...func(*fixture)) (*rig, *fixture) {
	t.Helper()
	f := newFixture(t)
	f.docs()
	for _, m := range more {
		m(f)
	}
	r := newRig(t)
	r.leader.Store(true)
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap, r.srv.live.ro = snap, f.reader()
	return r, f
}

// docCards are the snapshot's doc cards by key.
func docCards(s *Snapshot) map[string]Decision {
	out := map[string]Decision{}
	for _, d := range s.Decisions {
		if d.Kind == KindDoc {
			out[d.Key] = d
		}
	}
	return out
}

// A doc with a decision left blank needs you, a broken one does until you
// send a note, and one with nothing to decide is ready for you.
func TestDocCardGroups(t *testing.T) {
	r, f := docRig(t)
	cards := docCards(r.srv.live.snap)
	want := map[string]string{"doc:1:1": GroupBlocking, "doc:2:1": GroupBlocking, "doc:3:1": GroupReady}
	if len(cards) != len(want) {
		t.Fatalf("doc cards %v", cards)
	}
	for k, g := range want {
		if cards[k].Group != g {
			t.Errorf("%s in %s, want %s", k, cards[k].Group, g)
		}
	}
	plan := Card{Decision: cards["doc:1:1"]}
	if plan.Title() != "Decision docs in dash" || plan.Chip() != "7 picks wait" || plan.Icon() != "note" ||
		plan.Status() != "Decision doc · sent" {
		t.Errorf("plan card: %q %q %q %q", plan.Title(), plan.Chip(), plan.Icon(), plan.Status())
	}
	if c := (Card{Decision: cards["doc:3:1"]}); c.Chip() != "To read" || c.Tone() != "green" {
		t.Errorf("catch-up card: %q %q", c.Chip(), c.Tone())
	}

	// Picking every decision moves the plan to Ready for you, and picking
	// some leaves it needing the rest.
	d, err := store.GetDoc(f.s.DB, 1)
	if err != nil {
		t.Fatal(err)
	}
	picks := map[int]int{}
	for i := 1; i <= 6; i++ {
		picks[i] = 1
	}
	if err := store.AnswerDoc(f.s.DB, 1, store.DocAnswers{Sha: d.Sha256, Picks: picks, Note: "go"}, now); err != nil {
		t.Fatal(err)
	}
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	if c := (Card{Decision: docCards(snap)["doc:1:1"]}); c.Group != GroupBlocking || c.Chip() != "1 pick waits" {
		t.Errorf("six picks: %s %q", c.Group, c.Chip())
	}
	picks[7] = 2
	if err := store.AnswerDoc(f.s.DB, 1, store.DocAnswers{Sha: d.Sha256, Picks: picks}, now); err != nil {
		t.Fatal(err)
	}
	if snap, err = Collect(context.Background(), f.reader(), now, stale); err != nil {
		t.Fatal(err)
	}
	if c := (Card{Decision: docCards(snap)["doc:1:1"]}); c.Group != GroupReady || c.Chip() != "Answered" {
		t.Errorf("seven picks: %s %q", c.Group, c.Chip())
	}
}

// cardHTML is the article whose id is key on page body.
func cardHTML(t *testing.T, body, key string) string {
	t.Helper()
	i := strings.Index(body, `<article class="card doc`)
	for i >= 0 && !strings.HasPrefix(body[i:], `<article class="card doc red" id="`+key+`"`) &&
		!strings.HasPrefix(body[i:], `<article class="card doc green" id="`+key+`"`) {
		j := strings.Index(body[i+1:], `<article class="card doc`)
		if j < 0 {
			i = -1
			break
		}
		i += 1 + j
	}
	if i < 0 {
		t.Fatalf("no card %s on the page", key)
	}
	return body[i : i+strings.Index(body[i:], "</article>")]
}

// The plan's card leads with its problem, shows each option by its full
// text with the recommended one marked, keeps the rest folded, and links
// the whole doc in a new tab. Send ships off.
func TestDocCardPage(t *testing.T) {
	r, _ := docRig(t)
	card := cardHTML(t, r.page("/"), "doc:1:1")
	for _, s := range []string{
		`data-who="The captain asks"><p>The captain builds HTML with lavish-axi every time it needs a decision from you, and your picks come back through <code>lavish-axi poll</code>, outside kernel state.</p><p class="more">So a restart loses`,
		`<code>lavish-axi poll</code>`,
		`data-who="The captain recommends"><p>The captain writes plain markdown in one fixed shape (this file is the first example and the first test fixture) and registers it with <code>register_doc</code>.</p></blockquote>`,
		`data-who="The rest of the recommendation"><p>Dash Decisions shows it as a v2 card:`,
		`<legend><b>3</b> Does registering copy the file or point at it?</legend>`,
		`<input type="radio" name="pick.3" value="1"><span>Copy the text and its sha256 into the store at register time<small><em>Recommended</em> · dash never reads files and an edit can&#39;t change what you answered</small></span></label>`,
		`<input type="radio" name="pick.3" value="2"><span>Store the path and read the file on each page load</span></label>`,
		`<textarea name="note" rows="2"></textarea>`,
		`data-kind="doc_answer" disabled>Send</button>`,
		`What's behind this</summary>`,
		`data-who="The PRs, sizes estimated"><div class="dtable"`,
		`<a class="btn" href="/docs/1" target="_blank" rel="noopener noreferrer">Open doc</a>`,
	} {
		if !strings.Contains(card, s) {
			t.Errorf("the plan's card lacks %s\n%s", s, card)
		}
	}
	if n := strings.Count(card, `<fieldset class="choices docq">`); n != 7 {
		t.Errorf("%d decisions, want 7", n)
	}
	if n := strings.Count(card, "<em>Recommended</em>"); n != 7 {
		t.Errorf("%d recommended marks, want 7", n)
	}
	if strings.Contains(card, " checked") {
		t.Error("an option starts checked before any send")
	}
}

// A doc that breaks the shape shows its whole text, escaped, under a
// warning naming the line, and still takes a note and Send.
func TestDocCardBroken(t *testing.T) {
	r, _ := docRig(t)
	card := cardHTML(t, r.page("/"), "doc:2:1")
	for _, s := range []string{
		`<p class="docwarn" role="note">This doc doesn&#39;t follow the shape: line 9, `,
		`It shows as written.</p>`,
		`&lt;img src=x onerror=&#34;alert(1)&#34;&gt;`,
		`   - Arrow [rec] it&#39;s columnar`,
		`<textarea name="note"`,
		`>Send</button>`,
	} {
		if !strings.Contains(card, s) {
			t.Errorf("the broken card lacks %s\n%s", s, card)
		}
	}
	if strings.Contains(card, "<img") || strings.Contains(card, "<fieldset") {
		t.Errorf("the broken card renders markup or options:\n%s", card)
	}
}

// A send shows on the card: the picks checked, the note in its box and
// when it went.
func TestDocCardAnswered(t *testing.T) {
	r, _ := docRig(t, func(f *fixture) {
		d, err := store.GetDoc(f.s.DB, 1)
		if err == nil {
			err = store.AnswerDoc(f.s.DB, 1, store.DocAnswers{Sha: d.Sha256, Picks: map[int]int{2: 3},
				Note: "ship <it>"}, now-30)
		}
		if err != nil {
			f.t.Fatal(err)
		}
	})
	card := cardHTML(t, r.page("/"), "doc:1:1")
	for _, s := range []string{
		`<input type="radio" name="pick.2" value="3" checked>`,
		`<textarea name="note" rows="2">ship &lt;it&gt;</textarea>`,
		`You sent an answer <span class="age" data-at="`,
	} {
		if !strings.Contains(card, s) {
			t.Errorf("the answered card lacks %s", s)
		}
	}
	if n := strings.Count(card, " checked"); n != 1 {
		t.Errorf("%d options checked, want 1", n)
	}
}

// The doc with nothing to decide offers Got it, not Send.
func TestDocCardToRead(t *testing.T) {
	r, _ := docRig(t)
	card := cardHTML(t, r.page("/"), "doc:3:1")
	if !strings.Contains(card, `>Got it</button>`) || strings.Contains(card, "<fieldset") {
		t.Errorf("the catch-up card:\n%s", card)
	}
}

var tag = regexp.MustCompile(`<[^>]*>`)

// pageWords are the words a reader sees in body, tags stripped and
// entities decoded.
func pageWords(body string) map[string]bool {
	out := map[string]bool{}
	for _, w := range docWords(html.UnescapeString(tag.ReplaceAllString(body, " "))) {
		out[w] = true
	}
	return out
}

func docWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// /docs/<id> shows the whole doc and its appendix: every word of every
// line, with links and raw HTML as escaped text. A broken doc shows raw
// with its warning. An unknown or bad id is a 404.
func TestDocPage(t *testing.T) {
	r, _ := docRig(t)
	body := r.page("/docs/1")
	words := pageWords(body)
	for _, src := range []string{planDoc(t), docAppendix} {
		for n, line := range strings.Split(src, "\n") {
			for _, w := range docWords(strings.ReplaceAll(line, "[rec]", "")) { // the mark shows as "recommended"
				if !words[w] {
					t.Errorf("the page drops %q from line %d: %s", w, n+1, line)
				}
			}
		}
	}
	for _, s := range []string{
		`<h1>Decision docs in dash</h1>`,
		`<h2 id="app-h" class="eyebrow">Appendix</h2>`,
		`&lt;script&gt;alert(1)&lt;/script&gt;`,
		`See the design (https://example.com/design) for more.`,
		`<li class="rec"><span>A new <code>docs</code> table, with the answers as JSON on the doc&#39;s row</span> <em>recommended</em>`,
		`<th>Size (estimate)</th>`,
	} {
		if !strings.Contains(body, s) {
			t.Errorf("the doc page lacks %s", s)
		}
	}
	if strings.Contains(body, "<script>alert") || strings.Contains(body, `href="https://example.com`) {
		t.Error("the doc page renders doc text as markup")
	}
	broken := r.page("/docs/2")
	if !strings.Contains(broken, `class="docwarn"`) || !strings.Contains(broken, `&lt;img src=x`) {
		t.Errorf("the broken doc's page:\n%s", broken)
	}
	for _, p := range []string{"/docs/9", "/docs/x", "/docs/0", "/docs/"} {
		if w := r.do(req{method: "GET", path: p}); w.Code != 404 {
			t.Errorf("GET %s: %d", p, w.Code)
		}
	}
}

// With the workspace filter on, a doc shows in its own workspace and in
// none other, and a doc with no workspace shows in all.
func TestDocCardWorkspace(t *testing.T) {
	f := newFixture(t)
	f.workspaces()
	ws, err := store.ListWorkspaces(f.s.DB)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, w := range ws {
		ids[w.Name] = w.ID
	}
	if _, err := store.AddDoc(f.s.DB, store.Doc{WorkspaceID: ids["work"], Name: "work.md", Body: readDoc}, now); err != nil {
		t.Fatal(err)
	}
	f.addDoc("all.md", readDoc, "", now)
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"work": "[doc:1:1 doc:2:1]", "default": "[doc:2:1]"} {
		in, ok := snap.In(name)
		if !ok {
			t.Fatalf("no workspace %s", name)
		}
		var keys []string
		for _, d := range in.Decisions {
			if d.Kind == KindDoc {
				keys = append(keys, d.Key)
			}
		}
		if got := fmt.Sprint(keys); got != want {
			t.Errorf("%s shows %s, want %s", name, got, want)
		}
	}
}

// An appendix is prose, so breaking the doc shape doesn't send it raw:
// one with no title, a second Problem and a paragraph in Decisions shows
// every word as parsed, with no warning.
func TestDocPageAppendixShape(t *testing.T) {
	app := "Evidence first, no title.\n\n## Problem\n\nOne.\n\n## Problem\n\nTwo.\n\n## Decisions\n\n" +
		"A paragraph, not a list.\n\n- Arrow [rec] columnar\n"
	r, f := docRig(t)
	id := f.addDoc("untitled.md", readDoc, app, now)
	snapRig(t, r, f)
	body := r.page(fmt.Sprintf("/docs/%d", id))
	if strings.Contains(body, `class="docwarn"`) || strings.Contains(body, `aria-label="The appendix, as written"`) {
		t.Errorf("the appendix shows raw:\n%s", body)
	}
	for _, s := range []string{
		`<article class="docmd docbody" aria-label="The appendix"><p>Evidence first, no title.</p>`,
		`<h2>Decisions</h2><p>A paragraph, not a list.</p><ul class="dl"><li><p>Arrow [rec] columnar</p></li></ul>`,
		`<h2>Problem</h2><p>Two.</p>`,
	} {
		if !strings.Contains(body, s) {
			t.Errorf("the appendix lacks %s", s)
		}
	}

	// Text the parse loses still sends it raw, with the line named.
	lost := "# Lost\n\n| a | b |\n|---|---|\n| 1 | 2 | stray |\n"
	id = f.addDoc("lost.md", readDoc, lost, now)
	body = r.page(fmt.Sprintf("/docs/%d", id))
	if !strings.Contains(body, `<p class="docwarn" role="note">The appendix can&#39;t show as parsed: line 5, text on this line is missing from the parse. It shows as written.</p>`) ||
		!strings.Contains(body, "| 1 | 2 | stray |") {
		t.Errorf("the lost appendix:\n%s", body)
	}
}

// A Problem or Recommendation that opens with a list, not a paragraph,
// still leads the card: the block shows whole.
func TestDocCardLeadNotParagraph(t *testing.T) {
	doc := "# Pick a loader\n\n## Problem\n\n- The loader is slow.\n- It drops rows.\n\n## Recommendation\n\n" +
		"- Use Arrow.\n- Keep CSV for exports.\n\n## Decisions\n\n1. Which loader?\n   - Arrow [rec]\n   - CSV\n"
	r, f := docRig(t)
	id := f.addDoc("list.md", doc, "", now)
	snapRig(t, r, f)
	card := cardHTML(t, r.page("/"), fmt.Sprintf("doc:%d:1", id))
	for _, s := range []string{
		`data-who="The captain asks"><ul class="dl"><li><p>The loader is slow.</p></li><li><p>It drops rows.</p></li></ul></blockquote>`,
		`data-who="The captain recommends"><ul class="dl"><li><p>Use Arrow.</p></li><li><p>Keep CSV for exports.</p></li></ul></blockquote>`,
	} {
		if !strings.Contains(card, s) {
			t.Errorf("the card lacks %s\n%s", s, card)
		}
	}
	if strings.Contains(card, "The rest of the recommendation") {
		t.Error("the recommendation shows twice")
	}
}

// snapRig takes a new snapshot for r after f changed.
func snapRig(t *testing.T, r *rig, f *fixture) {
	t.Helper()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
}

// POST /docs/answer saves picks by place and the note on the doc's row,
// and refuses a stale sha, a closed doc, a pick out of range, an empty
// send on a doc that asks something, and a note that looks like a secret,
// saving nothing for any of them.
func TestDocAnswer(t *testing.T) {
	r, f := docRig(t)
	r.srv.cfg.Write = f.s.Tx
	sha := func(id int64) string {
		d, err := store.GetDoc(f.s.DB, id)
		if err != nil {
			t.Fatal(err)
		}
		return d.Sha256
	}
	post := func(form url.Values) (int, string) {
		t.Helper()
		w := r.do(req{method: "POST", path: "/docs/answer", form: form})
		return w.Code, w.Body.String()
	}
	answers := func(id int64) string {
		t.Helper()
		d, err := store.GetDoc(f.s.DB, id)
		if err != nil {
			t.Fatal(err)
		}
		return d.Answers
	}

	for _, c := range []struct {
		name string
		form url.Values
		code int
		want string
	}{
		{"stale sha", url.Values{"doc": {"1"}, "sha": {"old"}, "pick.1": {"1"}}, 409,
			"Not sent: this doc changed since you looked."},
		{"no such decision", url.Values{"doc": {"1"}, "sha": {sha(1)}, "pick.8": {"1"}}, 409,
			"Not sent: the doc has no decision 8."},
		{"no such option", url.Values{"doc": {"1"}, "sha": {sha(1)}, "pick.1": {"4"}}, 409,
			"Not sent: decision 1 has no option 4."},
		{"option zero", url.Values{"doc": {"1"}, "sha": {sha(1)}, "pick.1": {"0"}}, 409,
			"Not sent: decision 1 has no option 0."},
		{"nothing sent", url.Values{"doc": {"1"}, "sha": {sha(1)}}, 409,
			"Not sent: pick an option or write a note first."},
		{"broken doc, no note", url.Values{"doc": {"2"}, "sha": {sha(2)}}, 409,
			"Not sent: pick an option or write a note first."},
		{"broken doc takes no picks", url.Values{"doc": {"2"}, "sha": {sha(2)}, "pick.1": {"1"}}, 409,
			"Not sent: the doc has no decision 1."},
		{"secret note", url.Values{"doc": {"1"}, "sha": {sha(1)}, "note": {"use ghp_" + strings.Repeat("a", 36)}}, 409,
			"Not sent: the text looks like it holds a secret"},
		{"no doc", url.Values{"doc": {"9"}, "sha": {"x"}, "note": {"hi"}}, 409, "Not sent: there is no doc 9."},
		{"bad doc", url.Values{"doc": {"x"}}, 400, "bad form"},
		{"bad pick", url.Values{"doc": {"1"}, "sha": {sha(1)}, "pick.x": {"1"}}, 400, "bad form: pick.x"},
		{"two picks for one decision", url.Values{"doc": {"1"}, "sha": {sha(1)}, "pick.1": {"1", "2"}}, 400,
			"bad form: pick.1"},
	} {
		code, body := post(c.form)
		if code != c.code || !strings.HasPrefix(body, c.want) {
			t.Errorf("%s: %d %q, want %d %q", c.name, code, body, c.code, c.want)
		}
	}
	for id := int64(1); id <= 3; id++ {
		if a := answers(id); a != "" {
			t.Fatalf("a refused send saved doc %d's answers %s", id, a)
		}
	}

	code, body := post(url.Values{"doc": {"1"}, "sha": {sha(1)}, "pick.3": {"1"}, "pick.7": {"2"}, "note": {" ship it "}})
	if code != 200 || body != "Sent. The captain will see it." {
		t.Fatalf("send: %d %q", code, body)
	}
	if got, want := answers(1), `{"sha":"`+sha(1)+`","picks":{"3":1,"7":2},"note":"ship it"}`; got != want {
		t.Errorf("answers %s, want %s", got, want)
	}
	d, err := store.GetDoc(f.s.DB, 1)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != store.DocAnswered || d.AnsweredAt != r.clock.Unix() || !d.Unread() {
		t.Errorf("after the send: status %s, answered_at %d, unread %v", d.Status, d.AnsweredAt, d.Unread())
	}

	// Got it on a doc that asks nothing, and a note on a broken one.
	if code, body := post(url.Values{"doc": {"3"}, "sha": {sha(3)}}); code != 200 {
		t.Errorf("Got it: %d %q", code, body)
	}
	if code, body := post(url.Values{"doc": {"2"}, "sha": {sha(2)}, "note": {"use Arrow"}}); code != 200 {
		t.Errorf("a note on the broken doc: %d %q", code, body)
	}

	// Registering the plan again closes doc 1 for a new revision, and a
	// send from the old card says the doc changed.
	old := sha(1)
	f.addDoc("decision-docs-plan.md", planDoc(t)+"\nOne more line.\n", docAppendix, now)
	if code, body := post(url.Values{"doc": {"1"}, "sha": {old}, "note": {"again"}}); code != 409 ||
		!strings.HasPrefix(body, "Not sent: this doc changed since you looked.") {
		t.Errorf("replaced doc: %d %q", code, body)
	}

	// A closed doc takes nothing more.
	if err := store.CloseDoc(f.s.DB, 3, now); err != nil {
		t.Fatal(err)
	}
	if code, body := post(url.Values{"doc": {"3"}, "sha": {sha(3)}}); code != 409 ||
		body != "Not sent: the captain closed this doc, so nothing more is asked." {
		t.Errorf("closed doc: %d %q", code, body)
	}

	// Without the action secret nothing is saved.
	if w := r.do(req{method: "POST", path: "/docs/answer", secret: "-",
		form: url.Values{"doc": {"1"}, "sha": {sha(1)}, "note": {"again"}}}); w.Code != 403 {
		t.Errorf("no secret: %d", w.Code)
	}
	if !strings.Contains(answers(1), `"note":"ship it"`) {
		t.Errorf("a refused post changed the answers: %s", answers(1))
	}
}
