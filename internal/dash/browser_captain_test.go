package dash

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// capDriver finds Decisions' sections and cards.
const capDriver = `
function needs() { return Array.from(document.querySelectorAll("section.red .list > article.card")).map(function (c) { return c.id; }); }
function card(key) { return document.getElementById(key); }
function face(key) { return card(key).querySelector(":scope > details"); }
function opened() { return Array.from(document.querySelectorAll("main article.card > details[open]")).map(function (d) { return d.parentElement.id; }); }
function later(key) { card(key).querySelector("[data-later]").click(); }
var posts = 0, realFetch = window.fetch;
window.fetch = function (u, o) { if (u === "/lanes/act") posts++; return realFetch(u, o); };
`

// capVisit serves a real ak.db whose lane actions go through
// supervisor.SendDash: lanes l1 and l4 parked on worker questions, lane l2
// failed, and lane l3 running with a progress note 14 minutes old. It runs
// drive on Decisions. Its New task form submits to repo app through
// supervisor.SubmitDash. The driver's steps: "newq" answers l1's question
// and asks another, "apply" marks every pending event
// applied, "bump" refreshes the snapshot and moves the generation, and
// "origin" gives repo app the origin github.com/acme/app.
func capVisit(t *testing.T, v visit) (*actRig, map[string]any) {
	t.Helper()
	r := newTaskRig(t, true)
	r.asking("l1")
	r.asking("l4")
	r.f.exec(`UPDATE decisions SET created_at = ? WHERE lane_id = 'l4'`, now-30) // l1 waited longer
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
		v.path = "/"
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
		"apply": func() {
			r.f.exec(`UPDATE events SET status = 'done', result = 'ok', done_at = ? WHERE status = 'pending'`, now)
			refresh()
		},
		"bump": refresh,
		"origin": func() {
			r.f.exec(`UPDATE repos SET origin = 'https://github.com/acme/app.git' WHERE name = 'app'`)
			refresh()
		},
	}
	res, console := browse(t, srv, ln, v)
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
	}
	return r, res
}

// TestHomeInBrowser runs Decisions, with what the Captain tab brought to
// it, in headless Chrome, one subtest per behaviour below.
func TestHomeInBrowser(t *testing.T) {
	chrome(t)
	t.Run("first card open", homeFirstOpen)
	t.Run("answer", homeAnswer)
	t.Run("later", homeLater)
	t.Run("later forgets a changed card", homeLaterChanged)
	t.Run("later without storage", homeLaterNoStorage)
	t.Run("refusal keeps the card", capRefusal)
	t.Run("a note with nothing picked", homeNoteNoPick)
	t.Run("refetch keeps the caret", capKeepCaret)
	t.Run("keyboard and details", homeKeyboard)
	t.Run("new task", capNewTask)
	t.Run("new task reviews a PR", capNewTaskReview)
}

// The page leads with the longest-waiting question open: its first line,
// labelled "The worker asks", set at 20 px. Every other card starts
// folded, and Running now, Tidy-up and Sent from here start folded too.
func homeFirstOpen(t *testing.T) {
	_, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
var ask = card("question:1").querySelector("blockquote.ask");
done({ needs: needs(), opened: opened(), ask: ask.textContent, who: getComputedStyle(ask, "::before").content,
  size: getComputedStyle(ask).fontSize, visible: ask.checkVisibility(),
  folds: Array.from(document.querySelectorAll("main > details.fold")).map(function (d) { return d.id + ":" + d.open; }) });
`})
	if fmt.Sprint(res["needs"]) != "[question:1 question:2]" || fmt.Sprint(res["opened"]) != "[question:1]" ||
		res["ask"] != "Which API?" || res["who"] != `"The worker asks"` || res["size"] != "20px" || res["visible"] != true {
		t.Errorf("the first card: %v", res)
	}
	if fmt.Sprint(res["folds"]) != "[fold-running:false fold-housekeeping:false recent:false]" {
		t.Errorf("the folds: %v", res["folds"])
	}
}

// Answering the open card sends one event and shows it under the card.
func homeAnswer(t *testing.T) {
	r, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
form("l1").querySelector('input[type=radio][value="2"]').click();
btn("l1", "answer").click();
await until(function () { return /Queued as event/.test(msg("l1")); }, 5000);
done({ msg: msg("l1"), posts: posts });
`})
	if res["posts"] != float64(1) {
		t.Errorf("posts: %v", res)
	}
	if es := r.events(); len(es) != 1 || !strings.HasPrefix(es[0].DedupKey, "dash:answer:l1:") {
		t.Errorf("events: %+v", es)
	}
}

// Later moves the open card to the end of Needs you, folds it and opens
// the next, with no POST, no event and no write. A refetch keeps that
// order and those folds, and the put-off card is in localStorage.
func homeLater(t *testing.T) {
	r, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
later("question:1");
var after = { needs: needs(), opened: opened(), focus: document.activeElement === face("question:2").querySelector("summary") };
var sw = swapped(); await step("bump"); await sw;
await wait(300);
done({ after: after, bumped: { needs: needs(), opened: opened() }, stored: localStorage.getItem("ak_dash_later"), posts: posts });
`})
	a, b := res["after"].(map[string]any), res["bumped"].(map[string]any)
	if fmt.Sprint(a["needs"]) != "[question:2 question:1]" || fmt.Sprint(a["opened"]) != "[question:2]" || a["focus"] != true {
		t.Errorf("after Later: %v", a)
	}
	if fmt.Sprint(b["needs"]) != "[question:2 question:1]" || fmt.Sprint(b["opened"]) != "[question:2]" {
		t.Errorf("after a refetch: %v", b)
	}
	if res["stored"] != `{"at":{"question:1|1":1},"seq":1}` {
		t.Errorf("stored: %v", res["stored"])
	}
	if res["posts"] != float64(0) || r.sends != 0 || len(r.events()) != 0 {
		t.Errorf("Later sent something: %v posts, %d sends, %d events", res["posts"], r.sends, len(r.events()))
	}
}

// A put-off card whose item changed, here a question answered and a new
// one asked, is forgotten, and the new question takes its place.
func homeLaterChanged(t *testing.T) {
	_, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
later("question:1");
var sw = swapped(); await step("newq"); await sw;
done({ needs: needs(), stored: localStorage.getItem("ak_dash_later") });
`})
	if fmt.Sprint(res["needs"]) != "[question:2 question:3]" || res["stored"] != `{"at":{},"seq":1}` {
		t.Errorf("after the question changed: %v", res)
	}
}

// Later works when localStorage throws, for this page only, and nothing
// logs an error.
func homeLaterNoStorage(t *testing.T) {
	_, res := capVisit(t, visit{early: `["getItem", "setItem", "removeItem"].forEach(function (m) {
  Storage.prototype[m] = function () { throw new DOMException("storage is off", "SecurityError"); };
});`, drive: `
await until(function () { return document.readyState === "complete"; }, 5000);
later("question:1");
done({ needs: needs(), opened: opened() });
`})
	if fmt.Sprint(res["needs"]) != "[question:2 question:1]" || fmt.Sprint(res["opened"]) != "[question:2]" {
		t.Errorf("without storage: %v", res)
	}
}

// In Running now, with nothing picked, a live lane's text box shows and
// Send sends what's typed.
func homeNoteNoPick(t *testing.T) {
	r, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l3", "steer").disabled; }, 5000);
document.getElementById("fold-running").open = true;
face("tell:l3").open = true;
var ta = form("l3").querySelector("textarea");
var before = { box: ta.checkVisibility(), picked: form("l3").querySelectorAll("input:checked").length,
  later: !!card("tell:l3").querySelector("[data-later]") };
typeIn(ta, "check the retry count");
btn("l3", "steer").click();
await until(function () { return /Queued as event/.test(msg("l3")); }, 5000);
done({ before: before });
`})
	if b := res["before"].(map[string]any); b["box"] != true || b["picked"] != float64(0) || b["later"] != false {
		t.Errorf("before sending: %v", b)
	}
	es := r.events()
	if len(es) != 1 || !strings.HasPrefix(es[0].DedupKey, "dash:steer:l3:") || !strings.Contains(string(es[0].Payload), "check the retry count") {
		t.Errorf("events: %+v", es)
	}
}

// Nothing starts checked, the suggested note is labelled, the choices work
// by keyboard, and What's behind this starts folded.
func homeKeyboard(t *testing.T) {
	_, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l3", "steer").disabled; }, 5000);
document.getElementById("fold-running").open = true;
face("tell:l3").open = true;
var checked = document.querySelectorAll("main input[type=radio]:checked").length;
var first = form("l3").querySelector("input[type=radio]");
first.click();
var was = form("l3").querySelector("input[type=radio]:checked").value;
first.focus();
await press("ArrowDown");
var now = form("l3").querySelector("input[type=radio]:checked");
var more = Array.from(document.querySelectorAll("main details.why"));
done({ checked: checked, was: was, now: now.value, focused: document.activeElement === now,
  rec: first.closest("label").textContent,
  folded: more.length > 0 && more.every(function (d) { return !d.open && !d.querySelector("dl").checkVisibility(); }) });
`})
	if res["checked"] != float64(0) || res["was"] != "1" || res["now"] != "2" || res["focused"] != true || res["folded"] != true ||
		res["rec"] != "Say where you are, then keep going.suggested" {
		t.Errorf("keyboard and details: %v", res)
	}
}

// The header's New task button opens into its form. A retry after a lost reply makes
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

// The New task form says under the task what Start will start: a review
// for the Review a PR kind or a task that only asks for one, and a dev task
// or report for anything else. Review a PR submits a report lane on the PR.
func capNewTaskReview(t *testing.T) {
	r, res := capVisit(t, visit{drive: `
function tile() { return document.getElementById("newtask"); }
function f() { return tile().querySelector("form.acts"); }
function ta() { return f().querySelector("textarea"); }
function starts() { return f().querySelector(".starts").textContent; }
function kind(k) {
  var s = f().querySelector('select[name="kind"]');
  s.value = k;
  s.dispatchEvent(new Event("change", { bubbles: true }));
}
var sw = swapped(); await step("origin"); await sw;
tile().querySelector("summary").click();
await until(function () { return !f().querySelector('button[data-kind="task"]').disabled; }, 5000);
var out = { empty: starts() };
[["dev", "Fix the upload test"], ["report", "Why does the upload test flake?"],
 ["dev", "Review https://github.com/acme/app/pull/489"], ["dev", "review PR 489 and fix what you find"],
 ["dev", "Review https://github.com/other/app/pull/489"], ["dev", "Review PR 489 and PR 490"],
 ["review", "PR 489 and PR 490"], ["review", "https://github.com/other/app/pull/7"],
 ["dev", "Review https://github.com/acme/app/pull/489/"], ["review", "https://github.com/acme/app/pull/489/"],
 ["review", "https://example.com/a/pull/5/"], ["dev", "Review https://example.com/a/pull/5/"]].forEach(function (c, i) {
  kind(c[0]);
  typeIn(ta(), c[1]);
  out["line" + i] = starts();
});
kind("review");
typeIn(ta(), "489");
out.review = starts();
out.placeholder = ta().placeholder;
f().querySelector('button[data-kind="task"]').click();
await until(function () { return /Queued as event/.test(f().querySelector(".actmsg").textContent); }, 5000);
done(out);
`})
	want := map[string]string{
		"empty":       "",
		"line0":       "Starts a dev task: the worker makes the change on its own branch.",
		"line1":       "Starts a report: the worker looks into it and changes nothing.",
		"line2":       "Starts a review of PR 489.",
		"line3":       "Starts a dev task: the worker makes the change on its own branch.",
		"line4":       "Starts a dev task: the worker makes the change on its own branch.",
		"line5":       "Starts a dev task: the worker makes the change on its own branch.",
		"line6":       "Name the one PR to review, by its number or link.",
		"line7":       "That PR isn't on app's origin, so it can't be reviewed here.",
		"line8":       "Starts a review of PR 489.",
		"line9":       "Starts a review of PR 489.",
		"line10":      "Name the one PR to review, by its number or link.",
		"line11":      "Starts a dev task: the worker makes the change on its own branch.",
		"review":      "Starts a review of PR 489.",
		"placeholder": "Which PR? Give its number or link.",
	}
	for k, w := range want {
		if res[k] != w {
			t.Errorf("%s: %q, want %q", k, res[k], w)
		}
	}
	es := r.events()
	if len(es) != 1 || !strings.Contains(string(es[0].Payload), `"kind":"report"`) ||
		!strings.Contains(string(es[0].Payload), `"pr":489`) || !strings.Contains(string(es[0].Payload), `"task":"Review PR #489."`) {
		t.Errorf("events: %+v", es)
	}
}

// An action the kernel refuses keeps the card open in its place with the
// reason.
func capRefusal(t *testing.T) {
	r, res := capVisit(t, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
var pick = form("l1").querySelector('input[type=radio][value="2"]');
pick.value = "9";
pick.click();
btn("l1", "answer").click();
await until(function () { return /Not sent/.test(msg("l1")); }, 3000);
await wait(1500);
done({ msg: msg("l1"), key: needs()[0], open: face("question:1").open });
`})
	if res["msg"] != "Not sent: question 1 has no option 9" || res["key"] != "question:1" || res["open"] != true {
		t.Errorf("the refusal: %v", res)
	}
	if len(r.events()) != 0 {
		t.Error("a refused action made an event")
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
