package dash

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// capDriver finds the Captain tab's cards and queues.
const capDriver = `
function deck(name) { return document.querySelector('.queue[data-deck="' + name + '"]'); }
function shown(name) {
  var c = Array.from(deck(name).querySelectorAll(".stack > article.key")).filter(function (c) { return !c.hidden; });
  return c.length === 1 ? c[0] : null;
}
function shownKey(name) { var c = shown(name); return c ? c.dataset.key : ""; }
function pos(name) { return deck(name).querySelector(".pos").textContent.trim(); }
function tray(name) {
  var t = deck(name).querySelector(".tray");
  return t.hidden ? [] : Array.from(t.querySelectorAll("li .t")).map(function (e) { return e.textContent; });
}
function upnext(name) { return deck(name).querySelector(".upnext").textContent; }
function later(name) { shown(name).querySelector("[data-later]").click(); }
function card(key) { return document.getElementById(key); }
var posts = 0, realFetch = window.fetch;
window.fetch = function (u, o) { if (u === "/lanes/act") posts++; return realFetch(u, o); };
`

// capVisit serves a real ak.db whose lane actions go through
// supervisor.SendDash: lane l1 parked on a worker question, lane l2
// failed, and lane l3 running with a progress note 14 minutes old. It runs
// drive on the Captain tab. Its New task form submits to repo app through
// supervisor.SubmitDash. The driver's steps: "newq" answers l1's question
// and asks another, "move" moves l3, "apply" marks every pending event
// applied, and "bump" refreshes the snapshot and moves the generation.
func capVisit(t *testing.T, v visit) (*actRig, map[string]any) {
	t.Helper()
	r := newTaskRig(t, true)
	r.asking("l1")
	r.f.lane(r.f.s.DB, "l2", string(lane.Failed), func(l *store.Lane) { l.Title = "Migrate the loader" })
	r.f.moved("l2", "running", "failed", now-30)
	l3 := r.f.lane(r.f.s.DB, "l3", string(lane.Running), func(l *store.Lane) { l.Title = "Fix the upload test" })
	r.f.moved("l3", "queued", "running", now-3600)
	r.f.run(l3, "busy", now-60)
	r.f.progress("l3", "rerunning the test", now-QuietNote)
	srv, ln := listen(t, r.srv.cfg)
	srv.cfg.Now = func() time.Time { return time.Unix(now, 0) }
	var leader atomic.Bool
	srv.cfg.Leader = leader.Load
	t.Cleanup(srv.close)
	r.srv = srv
	srv.refresh(t.Context(), true)
	refresh := func() {
		srv.refresh(t.Context(), true)
		srv.mu.Lock()
		srv.bump()
		srv.mu.Unlock()
	}
	if v.path == "" {
		v.path = "/captain"
	}
	v.drive = actDriver + capDriver + v.drive
	v.steps = map[string]func(){
		"newq": func() {
			r.f.exec(`UPDATE decisions SET status = 'answered', answered_at = ?, answer = 'v1' WHERE lane_id = 'l1'`, now)
			if err := store.InsertDecision(r.f.s.DB, &store.Decision{LaneID: "l1", Question: "And the schema?",
				Options: []string{"keep", "drop"}, CreatedAt: now}); err != nil {
				t.Error(err)
			}
			refresh()
		},
		"move": func() {
			r.f.moved("l3", "parked", "running", now)
			refresh()
		},
		"apply": func() {
			r.f.exec(`UPDATE events SET status = 'done', result = 'ok', done_at = ? WHERE status = 'pending'`, now)
			refresh()
		},
		"bump": refresh,
	}
	res, console := browse(t, srv, ln, v)
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
	}
	return r, res
}

// TestCaptainInBrowser runs the Captain tab's queues in headless Chrome,
// one subtest per behaviour below.
func TestCaptainInBrowser(t *testing.T) {
	chrome(t)
	t.Run("acting shows the next", capActNext)
	t.Run("later and back", capLaterBack)
	t.Run("changed card comes back", capChangedComesBack)
	t.Run("no storage", capNoStorage)
	t.Run("another tab's skips", capOtherTab)
	t.Run("refusal keeps the card", capRefusal)
	t.Run("a note with nothing picked", capNoteNoPick)
	t.Run("refetch keeps the caret", capKeepCaret)
	t.Run("keyboard and details", capKeyboard)
	t.Run("wide and narrow", capWidths)
	t.Run("new task", capNewTask)
}

// The New task tile opens into its form. A retry after a lost reply makes
// one event, a started task clears the text, and a refusal shows the
// kernel's words and queues nothing.
func capNewTask(t *testing.T) {
	r, res := capVisit(t, visit{drive: `
// A refetch swaps the form, so each read finds it again.
function tile() { return document.getElementById("newtask"); }
function f() { return tile().querySelector("form.acts"); }
function start() { return f().querySelector('button[data-kind="task"]'); }
function ta() { return f().querySelector("textarea"); }
function said() { return f().querySelector(".actmsg").textContent.trim(); }
var out = { closed: !tile().open };
tile().querySelector("summary").click();
await until(function () { return !start().disabled; }, 5000);
["kind", "report", "repo", "web"].forEach(function (v, i, a) {
  if (i % 2) return;
  var s = f().querySelector('select[name="' + v + '"]');
  s.value = a[i + 1];
  s.dispatchEvent(new Event("change", { bubbles: true }));
});
typeIn(ta(), "Find why the upload test flakes");
// The first reply is lost after the server took it.
var lose = true, sent = 0, fetch0 = window.fetch;
window.fetch = function (u, o) {
  if (u !== "/tasks/new") return fetch0(u, o);
  sent++;
  return fetch0(u, o).then(function (r) { if (lose) { lose = false; throw new Error("lost"); } return r; });
};
start().click();
await until(function () { return /Not sure/.test(said()); }, 5000);
start().click();
await until(function () { return /Queued as event/.test(said()); }, 5000);
out.queued = said();
out.busy = start().disabled;
var sw = swapped(); await step("bump"); await sw;
out.kept = { open: tile().open, text: ta().value, kind: f().querySelector('select[name="kind"]').value,
  repo: f().querySelector('select[name="repo"]').value, said: said() };
await step("apply");
await until(function () { return /queued lane/.test(said()); }, 8000);
out.applied = said();
out.cleared = ta().value;
typeIn(ta(), "use ghp_" + "a1B2".repeat(9));
start().click();
await until(function () { return /Not submitted/.test(said()); }, 5000);
out.refused = said();
out.sent = sent;
done(out);
`})
	if res["closed"] != true || res["queued"] == "" || res["busy"] != true || res["sent"] != float64(3) {
		t.Errorf("the tile: %v", res)
	}
	if k := res["kept"].(map[string]any); k["open"] != true || k["text"] != "Find why the upload test flakes" ||
		k["kind"] != "report" || k["repo"] != "web" || k["said"] != res["queued"] {
		t.Errorf("a refetch lost the form: %v", k)
	}
	if !strings.HasPrefix(res["applied"].(string), "Done. Event") || res["cleared"] != "" ||
		!strings.HasPrefix(res["refused"].(string), "Not submitted: the task looks like it holds a secret") {
		t.Errorf("after the submit: %v", res)
	}
	es := r.events()
	if len(es) != 1 || es[0].Type != "captain.submit" || es[0].Source != "dash" ||
		!strings.Contains(string(es[0].Payload), `"kind":"report"`) || !strings.Contains(string(es[0].Payload), `/web"`) {
		t.Errorf("events: %+v", es)
	}
}

// Answering the focused card sends one event and brings up the next.
func capActNext(t *testing.T) {
	r, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
var before = { key: shownKey("needs"), pos: pos("needs"), up: upnext("needs") };
form("l1").querySelector('input[type=radio][value="2"]').click();
btn("l1", "answer").click();
await until(function () { return shownKey("needs") !== before.key; }, 5000);
done({ before: before, after: shownKey("needs"), pos: pos("needs"), msg: msg("l1") });
`})
	b := res["before"].(map[string]any)
	if b["key"] != "question:1" || b["pos"] != "1 of 2" || b["up"] != "Up next: Migrate the loader" ||
		res["after"] != "failed:l2:2" || res["pos"] != "1 of 1" || !strings.HasPrefix(res["msg"].(string), "Queued as event") {
		t.Errorf("the queue: %v", res)
	}
	if es := r.events(); len(es) != 1 || !strings.HasPrefix(es[0].DedupKey, "dash:answer:l1:") {
		t.Errorf("events: %+v", es)
	}
}

// Later moves the card to the Skipped tray, with no POST, no event and no
// write. Back to queue puts it at the end. The skip is in localStorage.
func capLaterBack(t *testing.T) {
	r, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
later("needs");
var skipped = { key: shownKey("needs"), pos: pos("needs"), tray: tray("needs"), stored: localStorage.getItem("ak_dash_skips") };
deck("needs").querySelector(".tray [data-back]").click();
var back = { key: shownKey("needs"), pos: pos("needs"), tray: tray("needs"), up: upnext("needs") };
await wait(300);
done({ skipped: skipped, back: back, posts: posts });
`})
	s, b := res["skipped"].(map[string]any), res["back"].(map[string]any)
	if s["key"] != "failed:l2:2" || s["pos"] != "1 of 1" || fmt.Sprint(s["tray"]) != "[l1]" ||
		!strings.Contains(s["stored"].(string), `"needs|question:1|1":1`) {
		t.Errorf("after Later: %v", s)
	}
	if b["key"] != "failed:l2:2" || b["pos"] != "1 of 2" || fmt.Sprint(b["tray"]) != "[]" || b["up"] != "Up next: l1" {
		t.Errorf("after Back to queue: %v", b)
	}
	if res["posts"] != float64(0) || r.sends != 0 || len(r.events()) != 0 {
		t.Errorf("a skip sent something: %v posts, %d sends, %d events", res["posts"], r.sends, len(r.events()))
	}
}

// A skipped card comes back on its own when its item changes: a new
// question on the lane, or a lane that moved.
func capChangedComesBack(t *testing.T) {
	_, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
later("needs");
later("tell");
var skipped = { needs: tray("needs"), tell: tray("tell"), tellShown: shownKey("tell"), tellPos: pos("tell") };
var sw = swapped();
await step("newq");
await sw;
var newq = { key: shownKey("needs"), tray: tray("needs") };
sw = swapped();
await step("move");
await sw;
done({ skipped: skipped, newq: newq, tell: shownKey("tell"), tellTray: tray("tell"),
  stored: localStorage.getItem("ak_dash_skips") });
`})
	s, n := res["skipped"].(map[string]any), res["newq"].(map[string]any)
	if fmt.Sprint(s["needs"]) != "[l1]" || fmt.Sprint(s["tell"]) != "[Fix the upload test]" || s["tellShown"] != "" ||
		s["tellPos"] != "1 skipped" {
		t.Errorf("after Later: %v", s)
	}
	if n["key"] != "question:2" || fmt.Sprint(n["tray"]) != "[]" {
		t.Errorf("a new question: %v", n)
	}
	if res["tell"] != "tell:l3" || fmt.Sprint(res["tellTray"]) != "[]" || res["stored"] != `{"skip":{},"back":{},"seq":0}` {
		t.Errorf("a lane that moved: %v", res)
	}
}

// Another tab's saved skips are taken and shown, and kept as they are: a
// skip of a card this page doesn't show isn't pruned or saved over.
func capOtherTab(t *testing.T) {
	_, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
var theirs = '{"skip":{"needs|question:1|1":1,"needs|question:99|7":1},"back":{},"seq":0}';
localStorage.setItem("ak_dash_skips", theirs);
window.dispatchEvent(new StorageEvent("storage", { key: "ak_dash_skips", newValue: theirs }));
done({ tray: tray("needs"), key: shownKey("needs"), kept: localStorage.getItem("ak_dash_skips") === theirs });
`})
	if fmt.Sprint(res["tray"]) != "[l1]" || res["key"] != "failed:l2:2" || res["kept"] != true {
		t.Errorf("another tab's skips: %v", res)
	}
}

// The queue works when localStorage throws: Later and Back still work for
// this page, and nothing logs an error.
func capNoStorage(t *testing.T) {
	_, res := capVisit(t, visit{early: `["getItem", "setItem", "removeItem"].forEach(function (m) {
  Storage.prototype[m] = function () { throw new DOMException("storage is off", "SecurityError"); };
});`, drive: `
await until(function () { return document.readyState === "complete"; }, 5000);
later("needs");
var skipped = { key: shownKey("needs"), tray: tray("needs") };
deck("needs").querySelector(".tray [data-back]").click();
var storage = "works";
try { localStorage.getItem("x"); } catch (e) { storage = e.name; }
done({ skipped: skipped, back: tray("needs"), pos: pos("needs"), storage: storage });
`})
	s := res["skipped"].(map[string]any)
	if s["key"] != "failed:l2:2" || fmt.Sprint(s["tray"]) != "[l1]" || fmt.Sprint(res["back"]) != "[]" ||
		res["pos"] != "1 of 2" || res["storage"] != "SecurityError" {
		t.Errorf("without storage: %v", res)
	}
}

// With nothing picked a Tell card's text box shows, and Send sends what's
// typed. The card moves on, then comes back with the note's event in its
// version once a refetch shows the note.
func capNoteNoPick(t *testing.T) {
	r, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l3", "steer").disabled; }, 5000);
var ta = form("l3").querySelector("textarea");
var before = { box: ta.checkVisibility(), picked: form("l3").querySelectorAll("input:checked").length,
  version: card("tell:l3").dataset.version };
ta.value = "check the retry count";
btn("l3", "steer").click();
await until(function () { return shownKey("tell") === ""; }, 5000);
var gone = pos("tell");
var sw = swapped();
await step("bump");
await sw;
await until(function () { return shownKey("tell") === "tell:l3"; }, 3000);
done({ before: before, gone: gone, version: card("tell:l3").dataset.version, pos: pos("tell") });
`})
	b := res["before"].(map[string]any)
	if b["box"] != true || b["picked"] != float64(0) {
		t.Errorf("before sending: %v", b)
	}
	es := r.events()
	if len(es) != 1 || !strings.HasPrefix(es[0].DedupKey, "dash:steer:l3:") || !strings.Contains(string(es[0].Payload), "check the retry count") {
		t.Fatalf("events: %+v", es)
	}
	if res["gone"] != "all done" || res["version"] != fmt.Sprintf("%v.%d", b["version"], es[0].ID) || res["pos"] != "1 of 1" {
		t.Errorf("after sending: %v", res)
	}
}

// Typing your own answer, a refetch leaves the box focused with its caret
// and text where they were.
func capKeepCaret(t *testing.T) {
	_, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
form("l1").querySelector('input[type=radio][value=""]').click();
var ta = form("l1").querySelector("textarea");
ta.focus();
typeIn(ta, "use the submitter");
ta.setSelectionRange(4, 4);
var sw = swapped(); await step("bump"); await sw;
var a = document.activeElement;
done({ replaced: !ta.isConnected, field: a === form("l1").querySelector("textarea"), caret: [a.selectionStart, a.selectionEnd],
  val: a.value, own: form("l1").querySelector('input[type=radio][value=""]').checked });
`})
	if fmt.Sprint(res) != "map[caret:[4 4] field:true own:true replaced:true val:use the submitter]" {
		t.Errorf("after a refetch: %v", res)
	}
}

// An action the kernel refuses keeps the card in focus with the reason.
func capRefusal(t *testing.T) {
	r, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
var pick = form("l1").querySelector('input[type=radio][value="2"]');
pick.value = "9";
pick.click();
btn("l1", "answer").click();
await until(function () { return /Not sent/.test(msg("l1")); }, 3000);
await wait(1500);
done({ msg: msg("l1"), key: shownKey("needs") });
`})
	if res["msg"] != "Not sent: question 1 has no option 9" || res["key"] != "question:1" {
		t.Errorf("the refusal: %v", res)
	}
	if len(r.events()) != 0 {
		t.Error("a refused action made an event")
	}
}

// Nothing starts checked, the suggested note is labelled, the choices work
// by keyboard, and What's behind this starts folded.
func capKeyboard(t *testing.T) {
	_, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l3", "steer").disabled; }, 5000);
var checked = document.querySelectorAll("main.cap input[type=radio]:checked").length;
var first = form("l3").querySelector("input[type=radio]");
first.click();
var was = form("l3").querySelector("input[type=radio]:checked").value;
first.focus();
await press("ArrowDown");
var now = form("l3").querySelector("input[type=radio]:checked");
var more = Array.from(document.querySelectorAll("article.key > details.why"));
done({ checked: checked, was: was, now: now.value, focused: document.activeElement === now,
  rec: first.closest("label").textContent,
  folded: more.length > 0 && more.every(function (d) { return !d.open && !d.querySelector("dl").checkVisibility(); }) });
`})
	if res["checked"] != float64(0) || res["was"] != "1" || res["now"] != "2" || res["focused"] != true || res["folded"] != true ||
		res["rec"] != "Say where you are, then keep going.suggested" {
		t.Errorf("keyboard and details: %v", res)
	}
}

// No sideways scroll at 1440 or 320 px, folded or open, on the demo store.
func capWidths(t *testing.T) {
	for _, w := range []int{1440, 320} {
		srv, ln := demoServer(t, extra("captain")...)
		res, console := browse(t, srv, ln, visit{path: "/captain", width: w, height: 900, drive: `
await document.fonts.ready;
function over() { return document.documentElement.scrollWidth - innerWidth; }
var folded = over();
document.querySelectorAll("details").forEach(function (d) { d.open = true; });
document.querySelectorAll("main.cap article.key").forEach(function (c) { c.hidden = false; });
done({ over: [folded, over()] });
`})
		if fmt.Sprint(res["over"]) != "[0 0]" || len(console) > 0 {
			t.Errorf("%d px: scrolls sideways by %v; console %v", w, res["over"], console)
		}
	}
}

// Collecting a snapshot with no live lane and no captain session still
// gives the tab its parts.
func TestCaptainEmpty(t *testing.T) {
	f := newFixture(t)
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	cv := snap.Captain(true)
	if len(cv.Needs)+len(cv.Tell)+len(cv.Flight)+len(cv.Recent) != 0 || cv.Seen != nil {
		t.Errorf("an empty store: %+v", cv)
	}
}
