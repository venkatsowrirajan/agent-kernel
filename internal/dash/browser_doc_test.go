package dash

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// docDriver opens the plan's card on Decisions and reports what a reader
// sees of it and of the broken doc's card: the lead, every option by its
// full text, the recommended marks, Send on, the folded detail, the raw
// fallback with its warning, the doc link's target, and no sideways scroll
// or small tap targets with the cards open.
const docDriver = `
await document.fonts.ready;
var out = {};
var plan = document.getElementById("doc:1:1"), broken = document.getElementById("doc:2:1");
plan.querySelector("details").open = true;
broken.querySelector("details").open = true;
await wait(100);
out.lead = plan.querySelector("blockquote.ask").checkVisibility() ? plan.querySelector("blockquote.ask p").textContent : "";
out.options = Array.from(plan.querySelectorAll("fieldset.docq label.pick")).filter(function (l) { return l.checkVisibility(); }).length;
var rec = plan.querySelector('input[name="pick.3"]').closest("label");
out.rec = rec.classList.contains("rec") + " | " + rec.querySelector("em").textContent + " | " + rec.querySelector("small").textContent;
out.full = plan.querySelector('input[name="pick.4"][value="2"]').closest("label").textContent;
out.send = plan.querySelector('button[data-kind="doc_answer"]').disabled;
out.behind = plan.querySelector("details.why").open;
var link = plan.querySelector(".act a");
out.link = link.getAttribute("href") + " " + link.target + " " + link.rel;
out.warn = broken.querySelector(".docwarn").checkVisibility() ? broken.querySelector(".docwarn").textContent : "";
out.raw = broken.querySelector("pre.docraw").textContent.indexOf("<img src=x") >= 0;
out.img = !!document.querySelector("main img");
out.over = document.documentElement.scrollWidth - innerWidth;
out.small = Array.from(document.querySelectorAll("article.doc :is(a,button,summary,label)")).filter(function (e) {
  return e.checkVisibility() && e.getBoundingClientRect().height < 44;
}).map(function (e) { return e.tagName + " " + e.textContent.trim().slice(0, 40); });
done(out);
`

// The doc cards on Decisions in headless Chrome, at desktop and phone
// widths: what TestDocCardPage checks in the HTML, as a reader sees it.
func TestDocCardInBrowser(t *testing.T) {
	chrome(t)
	for _, w := range []int{1280, 390} {
		srv, ln := demoServer(t, (*fixture).docs)
		res, console := browse(t, srv, ln, visit{path: "/", width: w, height: heights[w], drive: docDriver})
		if len(console) > 0 {
			t.Errorf("%d px: Chrome's console:\n%s", w, strings.Join(console, "\n"))
		}
		want := map[string]any{
			"lead": "The captain builds HTML with lavish-axi every time it needs a decision from you, and your " +
				"picks come back through lavish-axi poll, outside kernel state.",
			"options": 16.0,
			"rec":     "true | Recommended | Recommended · dash never reads files and an edit can't change what you answered",
			"full":    "A closed <details> inside the card",
			"send":    false, // doc.js turns Send on
			"behind":  false,
			"link":    "/docs/1 _blank noopener noreferrer",
			"warn":    "This doc doesn't follow the shape: line 9, decision 1 has 1 options, not 2 to 6. It shows as written.",
			"raw":     true,
			"img":     false,
			"over":    0.0,
		}
		for k, v := range want {
			if res[k] != v {
				t.Errorf("%d px: %s = %#v, want %#v", w, k, res[k], v)
			}
		}
		if small, _ := res["small"].([]any); w < 1280 && len(small) > 0 {
			t.Errorf("%d px: tap targets under 44 px: %v", w, small)
		}
	}
}

// The doc's page in headless Chrome: the whole doc and the appendix show,
// doc text stays text, and the page fits a phone.
func TestDocPageInBrowser(t *testing.T) {
	chrome(t)
	for _, w := range []int{1280, 390} {
		srv, ln := demoServer(t, (*fixture).docs, func(f *fixture) { f.serveRO = true })
		res, console := browse(t, srv, ln, visit{path: "/docs/1", width: w, height: heights[w], drive: `
await document.fonts.ready;
var main = document.getElementById("main");
done({
  title: main.querySelector("h1").textContent,
  sections: Array.from(main.querySelectorAll(".docbody .dsec > h2")).map(function (h) { return h.textContent; }).join(", "),
  decisions: main.querySelectorAll(".ddecs > li").length,
  recs: main.querySelectorAll(".ddecs li.rec").length,
  appendix: main.querySelector(".docapp").checkVisibility() && main.querySelector(".docapp").textContent.indexOf("<script>alert(1)</script>") >= 0,
  links: main.querySelectorAll(".docbody a").length,
  scripts: main.querySelectorAll("script").length,
  over: document.documentElement.scrollWidth - innerWidth
});`})
		if len(console) > 0 {
			t.Errorf("%d px: Chrome's console:\n%s", w, strings.Join(console, "\n"))
		}
		want := "map[appendix:true decisions:7 links:0 over:0 recs:7 scripts:0 " +
			"sections:Problem, Recommendation, PRs, Decisions, Evidence title:Decision docs in dash]"
		if got := fmt.Sprint(res); got != want {
			t.Errorf("%d px:\n got %s\nwant %s", w, got, want)
		}
	}
}

// TestDocAnswerInBrowser answers the plan's card in headless Chrome: Send
// turns on, a pick and a note survive a refetch, Send saves them on the
// doc's row and the refetched card shows them checked, a send against a
// revision the captain replaced is refused and keeps the pick, and the new
// revision's card starts clean.
func TestDocAnswerInBrowser(t *testing.T) {
	chrome(t)
	r := newActRig(t, true)
	r.f.docs()
	r.srv.cfg.Write = func(f func(*sql.Tx) error) error { return r.f.s.Tx(f) }
	srv, ln := listen(t, r.srv.cfg)
	srv.cfg.Now = func() time.Time { return time.Unix(now, 0) }
	srv.cfg.Leader = func() bool { return true }
	t.Cleanup(srv.close)
	srv.Poll()
	srv.refresh(t.Context(), true)
	refresh := func() {
		srv.refresh(t.Context(), true)
		srv.mu.Lock()
		srv.bump()
		srv.mu.Unlock()
	}
	res, console := browse(t, srv, ln, visit{path: "/", steps: map[string]func(){
		"bump": refresh,
		// The captain registers the plan again, edited: revision 2, doc 4.
		"revise": func() { r.f.addDoc("decision-docs-plan.md", planDoc(t)+"\nOne more line.\n", docAppendix, now) },
	}, drive: `
function form(key) { return document.getElementById(key).querySelector("form.docform"); }
function said(key) { return form(key).querySelector(".actmsg").textContent; }
function send(key) { form(key).querySelector('button[data-kind="doc_answer"]').click(); }
function pick(key, n, v) {
  var r = form(key).querySelector('input[name="pick.' + n + '"][value="' + v + '"]');
  r.click();
}
await until(function () { return !form("doc:1:1").querySelector("button").disabled; }, 5000);
var out = {};
document.getElementById("doc:1:1").querySelector("details").open = true;
pick("doc:1:1", 4, 2);
var t = form("doc:1:1").querySelector("textarea");
t.value = "keep the card small";
t.dispatchEvent(new Event("input", { bubbles: true }));
var sw = swapped(); await step("bump"); await sw;
out.kept = form("doc:1:1").querySelector('input[name="pick.4"]:checked').value + " | " + form("doc:1:1").querySelector("textarea").value;

send("doc:1:1");
await until(function () { return said("doc:1:1").indexOf("Sent") === 0; }, 5000);
out.sent = said("doc:1:1");
sw = swapped(); await step("bump"); await sw;
out.checked = Array.from(form("doc:1:1").querySelectorAll("input:checked")).map(function (r) { return r.name + "=" + r.value; }).join(" ");
out.since = form("doc:1:1").querySelector(".row-actions .small").textContent.indexOf("You sent an answer") === 0;

await step("revise");
pick("doc:1:1", 1, 2);
send("doc:1:1");
await until(function () { return said("doc:1:1").indexOf("Not sent") === 0; }, 5000);
out.stale = said("doc:1:1");
out.stalePick = form("doc:1:1").querySelector('input[name="pick.1"]:checked').value;
sw = swapped(); await step("bump"); await sw;
out.gone = !document.getElementById("doc:1:1");
out.fresh = form("doc:4:2").querySelectorAll("input:checked").length + " | " + form("doc:4:2").querySelector("textarea").value + " | " + said("doc:4:2");

send("doc:3:1"); // Got it on the doc that asks nothing
await until(function () { return said("doc:3:1").indexOf("Sent") === 0; }, 5000);
out.gotit = said("doc:3:1");
done(out);
`})
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
	}
	want := map[string]any{
		"kept":      "2 | keep the card small",
		"sent":      "Sent. The captain will see it.",
		"checked":   "pick.4=2",
		"since":     true,
		"stale":     "Not sent: this doc changed since you looked. The card now shows the new revision. Pick again there.",
		"stalePick": "2",
		"gone":      true,
		"fresh":     "0 |  | ",
		"gotit":     "Sent. The captain will see it.",
	}
	for k, v := range want {
		if res[k] != v {
			t.Errorf("%s = %#v, want %#v", k, res[k], v)
		}
	}
	d, err := store.GetDoc(r.f.s.DB, 1)
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := d.ParseAnswers(); fmt.Sprint(a.Picks) != "map[4:2]" || a.Note != "keep the card small" {
		t.Errorf("doc 1's answers %+v", a)
	}
}

// With scripts off the doc card's Send stays off and the page says why.
func TestDocAnswerNoScript(t *testing.T) {
	chrome(t)
	srv, ln := demoServer(t, (*fixture).docs)
	res, _ := browse(t, srv, ln, visit{path: "/", noScript: true, drive: `
done({ off: document.querySelector('#doc\\:1\\:1 button[data-kind="doc_answer"]').disabled,
  notice: document.querySelector(".pagehead > p.nojs").checkVisibility() && document.querySelector(".pagehead > p.nojs").textContent });`})
	if res["off"] != true || res["notice"] != "Actions need JavaScript. With scripts off this page is read-only." {
		t.Errorf("scripts off: %v", res)
	}
}
