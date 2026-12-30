package dash

import (
	"fmt"
	"strings"
	"testing"
)

// docDriver opens the plan's card on Decisions and reports what a reader
// sees of it and of the broken doc's card: the lead, every option by its
// full text, the recommended marks, Send off, the folded detail, the raw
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
			"send":    true,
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
