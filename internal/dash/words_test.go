package dash

import (
	"fmt"
	"testing"
)

// wordsDriver opens every fold, then reports each worker's quote: its
// font size, ink and rule colour, and any quote labelled as a worker's
// that lacks the words class.
const wordsDriver = `
await document.fonts.ready;
document.querySelectorAll("main details").forEach(function (d) { d.open = true; });
var looks = {}, bare = [];
document.querySelectorAll("main .words").forEach(function (el) {
  if (!el.checkVisibility()) return;
  var s = getComputedStyle(el);
  looks[s.fontSize + " " + s.color + " " + s.borderLeftColor] = true;
});
document.querySelectorAll("main [data-who]").forEach(function (el) {
  if (/worker/i.test(el.dataset.who) && !/may quote/.test(el.dataset.who) && !el.classList.contains("words")) bare.push(el.dataset.who);
});
var probe = document.createElement("i"); probe.style.color = "var(--muted)"; document.body.appendChild(probe);
done({ looks: Object.keys(looks), bare: bare, muted: getComputedStyle(probe).color });
`

// A worker's words look the same on every tab, a step smaller than the
// kernel's text, in the muted ink, and every quote labelled as a
// worker's carries the one class that draws them.
func TestWorkerWordsInBrowser(t *testing.T) {
	chrome(t)
	var look string
	for _, tab := range []struct{ page, path string }{{"decisions", "/"}, {"memory", "/memory"}, {"admin", "/admin"}} {
		srv, ln := demoServer(t, extra(tab.page)...)
		res, _ := browse(t, srv, ln, visit{path: tab.path, width: 1280, height: 900, drive: wordsDriver})
		looks, bare := res["looks"].([]any), res["bare"].([]any)
		if len(looks) != 1 {
			t.Errorf("%s: worker's words look %d ways: %v", tab.path, len(looks), looks)
			continue
		}
		if len(bare) > 0 {
			t.Errorf("%s: quotes of a worker without the words class: %v", tab.path, bare)
		}
		got := fmt.Sprint(looks[0])
		want := fmt.Sprintf("13.6px %[1]s %[1]s", res["muted"])
		if got != want {
			t.Errorf("%s: worker's words are %q, want %q", tab.path, got, want)
		}
		if look != "" && got != look {
			t.Errorf("%s: worker's words are %q, another tab's %q", tab.path, got, look)
		}
		look = got
	}
}
