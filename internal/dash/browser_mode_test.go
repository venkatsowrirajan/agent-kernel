package dash

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// modeDriver finds the Captain tab's mode control.
const modeDriver = `
function seg(m) { return document.querySelector('.seg [data-set="' + m + '"]'); }
function awayForm() { return document.getElementById("awayform"); }
function modeMsg() { return document.getElementById("modemsg").textContent; }
function needsHead() { var h = document.getElementById("g-blocking"); return h ? h.childNodes[1].textContent.trim() : ""; }
function briefText() { var b = document.querySelector("#backslot .brief"); return b ? b.textContent : ""; }
var modePosts = 0, realModeFetch = window.fetch;
window.fetch = function (u, o) { if (u === "/mode") modePosts++; return realModeFetch(u, o); };
`

// modeVisit serves a real ak.db whose mode control goes through
// captain.Service.SetModeBrief with the session dash, and runs drive on
// Decisions. before runs on the fixture first. The driver's "bump" step
// refreshes the snapshot and moves the generation, as Run would after a
// write.
func modeVisit(t *testing.T, before func(*modeRig), v visit) (*modeRig, map[string]any) {
	t.Helper()
	r := newModeRig(t)
	r.f.guards()
	l := r.f.lane(r.f.s.DB, "l3", string(lane.Running), func(l *store.Lane) { l.Title = "Fix the upload test" })
	r.f.moved("l3", "queued", "running", now-3600)
	r.f.run(l, "busy", now-60)
	// A question waiting on you, for Needs you, held while away.
	r.f.lane(r.f.s.DB, "l1", string(lane.Parked), func(l *store.Lane) { l.ParkedReason = lane.ReasonDecision })
	if err := store.InsertDecision(r.f.s.DB, &store.Decision{LaneID: "l1", Question: "Which API?", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if before != nil {
		before(r)
	}
	srv, ln := listen(t, r.srv.cfg)
	srv.cfg.Now = func() time.Time { return time.Unix(r.clock, 0) }
	var leader atomic.Bool
	srv.cfg.Leader = leader.Load
	t.Cleanup(srv.close)
	r.srv = srv
	srv.refresh(t.Context(), true)
	if v.path == "" {
		v.path = "/"
	}
	v.drive = modeDriver + v.drive
	v.steps = map[string]func(){"bump": func() {
		srv.refresh(t.Context(), true)
		srv.mu.Lock()
		srv.bump()
		srv.mu.Unlock()
	}}
	res, console := browse(t, srv, ln, v)
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
	}
	return r, res
}

// TestModeInBrowser runs the page header's mode control in headless
// Chrome, one subtest per behaviour below.
func TestModeInBrowser(t *testing.T) {
	chrome(t)
	t.Run("away keeps the words", modeAwayWords)
	t.Run("a refetch keeps the form", modeFormSurvives)
	t.Run("leaving the form stops its focus", modeFormLeft)
	t.Run("a refetch doesn't scroll to the form", modeNoScroll)
	t.Run("opening the form brings it into view", modeOpenInView)
	t.Run("a refusal keeps the form", modeRefusal)
	t.Run("empty words while away are refused", modeEmptyWords)
	t.Run("back shows the brief", modeBack)
	t.Run("back shows every section of the brief", modeBackSections)
}

// Away opens the form. Its words go exactly as typed, the back-by time as
// RFC 3339 with the browser's offset, and the tab then shows the away box.
func modeAwayWords(t *testing.T) {
	r, res := modeVisit(t, nil, visit{drive: `
await until(function () { return !seg("away").disabled; }, 5000);
var hidden = awayForm().hidden;
seg("away").click();
var f = awayForm();
f.elements.words.value = "  Retry a lane once.\nHold the rest.  ";
f.elements.back.value = "18:30";
var focused = document.activeElement === f.elements.words;
f.querySelector("button[type=submit]").click();
await until(function () { return awayForm().hidden; }, 5000);
var sw = swapped();
await step("bump");
await sw;
var box = document.getElementById("awaybox");
done({ hidden: hidden, focused: focused, posts: modePosts, box: box ? box.querySelector("h2").textContent : "",
  words: box ? box.querySelector(".mandate").textContent : "", held: needsHead(),
  pressed: seg("away").getAttribute("aria-pressed") });
`})
	p := r.presence()
	if p.Mode != store.Away || p.Instructions != "  Retry a lane once.\nHold the rest.  " || p.Session != "dash" {
		t.Fatalf("presence: %+v", p)
	}
	back, err := time.Parse(time.RFC3339, p.ExpectedReturn)
	if err != nil || back.Format("15:04") != "18:30" && back.Local().Format("15:04") != "18:30" {
		t.Errorf("back by %q, %v", p.ExpectedReturn, err)
	}
	if res["hidden"] != true || res["focused"] != true || res["posts"] != float64(1) ||
		!strings.HasPrefix(res["box"].(string), "Away since ") || res["words"] != p.Instructions ||
		res["held"] != "Held for you" || res["pressed"] != "true" {
		t.Errorf("the page: %v", res)
	}
}

// A refetch while the form is open keeps it open, with what's typed and
// the caret where it was.
func modeFormSurvives(t *testing.T) {
	_, res := modeVisit(t, nil, visit{drive: `
await until(function () { return !seg("away").disabled; }, 5000);
seg("away").click();
var ta = awayForm().elements.words;
ta.value = "Hold everything.";
ta.setSelectionRange(4, 4);
ta.dispatchEvent(new Event("input", { bubbles: true }));
var sw = swapped();
await step("bump");
await sw;
var now = awayForm().elements.words;
done({ open: !awayForm().hidden, text: now.value, focused: document.activeElement === now, caret: now.selectionStart,
  fresh: now !== ta, posts: modePosts });
`})
	if res["open"] != true || res["text"] != "Hold everything." || res["focused"] != true || res["caret"] != float64(4) ||
		res["fresh"] != true || res["posts"] != float64(0) {
		t.Errorf("after a refetch: %v", res)
	}
}

// Once the user leaves the form, here by focus going to the page and not
// to another field, a refetch keeps the form and its text but doesn't take
// focus back.
func modeFormLeft(t *testing.T) {
	_, res := modeVisit(t, nil, visit{drive: `
await until(function () { return !seg("away").disabled; }, 5000);
seg("away").click();
var ta = awayForm().elements.words;
ta.value = "Hold everything.";
ta.dispatchEvent(new Event("input", { bubbles: true }));
var had = document.activeElement === ta;
ta.blur();
await wait(50);
var sw = swapped();
await step("bump");
await sw;
var now = awayForm().elements.words;
done({ had: had, open: !awayForm().hidden, text: now.value, focused: document.activeElement === now });
`})
	if res["had"] != true || res["open"] != true || res["text"] != "Hold everything." || res["focused"] != false {
		t.Errorf("after leaving the form: %v", res)
	}
}

// Clearing the words while away and saving is refused on the page, with
// how to drop them, and sends nothing, so the old words aren't kept
// silently behind an empty box.
func modeEmptyWords(t *testing.T) {
	r, res := modeVisit(t, awayBefore, visit{drive: `
await until(function () { return !document.querySelector("#awaybox [data-change]").disabled; }, 5000);
document.querySelector("#awaybox [data-change]").click();
var f = awayForm();
f.elements.words.value = "  \n";
f.elements.words.dispatchEvent(new Event("input", { bubbles: true }));
f.querySelector("button[type=submit]").click();
await until(function () { return /Not set/.test(modeMsg()); }, 3000);
await wait(200);
done({ msg: modeMsg(), open: !awayForm().hidden, posts: modePosts });
`})
	if !strings.HasPrefix(res["msg"].(string), "Not set: the words are empty. To drop them, come back with I'm back") ||
		res["open"] != true || res["posts"] != float64(0) {
		t.Errorf("empty words: %v", res)
	}
	if p := r.presence(); p.Mode != store.Away || !strings.HasPrefix(p.Instructions, "Retry a lane once") {
		t.Errorf("presence: %+v", p)
	}
}

// Away, and Change words while away, open the form with its words box
// focused and on screen, even when the form opens below the fold of a
// short window.
func modeOpenInView(t *testing.T) {
	for _, c := range []struct {
		name   string
		before func(*modeRig)
		button string
	}{
		{"away", nil, ".seg [data-set=away]"},
		{"change words", awayBefore, "#awaybox [data-change]"},
	} {
		_, res := modeVisit(t, c.before, visit{width: 390, height: 400, drive: `
var b = document.querySelector("` + c.button + `");
await until(function () { return !b.disabled; }, 5000);
b.click();
await wait(100);
var ta = awayForm().elements.words, r = ta.getBoundingClientRect();
done({ focused: document.activeElement === ta, top: r.top, bottom: r.bottom, h: innerHeight });
`})
		if res["focused"] != true || res["top"].(float64) < 0 || res["bottom"].(float64) > res["h"].(float64) {
			t.Errorf("%s: the opened form isn't in view: %v", c.name, res)
		}
	}
}

// While the words box or the back-by time keeps focus, a refetch puts
// focus back without scrolling the page back up to the form.
func modeNoScroll(t *testing.T) {
	for _, field := range []string{"words", "back"} {
		_, res := modeVisit(t, nil, visit{width: 390, height: 400, drive: `
await until(function () { return !seg("away").disabled; }, 5000);
seg("away").click();
var el = awayForm().elements["` + field + `"];
el.focus();
if (el.name === "words") { el.value = "Hold everything."; el.dispatchEvent(new Event("input", { bubbles: true })); }
window.scrollTo(0, document.documentElement.scrollHeight);
await wait(50);
var y = window.scrollY, had = document.activeElement === el;
var sw = swapped();
await step("bump");
await sw;
await wait(50);
var now = awayForm().elements["` + field + `"];
done({ y: y, after: window.scrollY, had: had, focused: document.activeElement === now });
`})
		if res["had"] != true || res["focused"] != true || res["y"].(float64) < 200 || res["after"] != res["y"] {
			t.Errorf("%s: a refetch moved the page: %v", field, res)
		}
	}
}

// Words holding a secret are refused with the reason, and the form keeps
// them, so nothing typed is lost.
func modeRefusal(t *testing.T) {
	r, res := modeVisit(t, nil, visit{drive: `
await until(function () { return !seg("away").disabled; }, 5000);
seg("away").click();
var f = awayForm();
f.elements.words.value = "Use ghp_` + strings.Repeat("a", 36) + `";
f.elements.words.dispatchEvent(new Event("input", { bubbles: true }));
f.querySelector("button[type=submit]").click();
await until(function () { return /Not set/.test(modeMsg()); }, 5000);
done({ msg: modeMsg(), open: !awayForm().hidden, kept: awayForm().elements.words.value.slice(0, 8) });
`})
	if !strings.HasPrefix(res["msg"].(string), "Not set: the words look like they hold a secret") || res["open"] != true ||
		res["kept"] != "Use ghp_" {
		t.Errorf("the refusal: %v", res)
	}
	if p := r.presence(); p.Mode != store.Present {
		t.Errorf("presence: %+v", p)
	}
}

// awayBefore puts the user away with the captain's hostile action logged.
func awayBefore(r *modeRig) {
	c := &captain.Service{S: r.f.s, Home: r.t.TempDir(), Clock: func() int64 { return now - 7200 }}
	if _, err := c.SetMode("away", "Retry a lane once if it failed on a flaky test.\nHold everything else for me.",
		captain.AwayOptions{ExpectedReturn: time.Unix(now+3600, 0).Format(time.RFC3339), Session: "dash"}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.f.s.Tx(func(tx *sql.Tx) error {
		return store.RecordAwayAction(tx, now-600, store.AwayAction{Action: "Retried Fix the upload test " + hostile,
			Mandate: "Retry a lane once if it failed on a flaky test.", LaneID: "l3"})
	}); err != nil {
		r.t.Fatal(err)
	}
}

// I'm back sets present and shows the brief, with the captain's action
// quoted. The brief stays across a refetch until Got it.
func modeBack(t *testing.T) {
	r, res := modeVisit(t, awayBefore, visit{drive: `
await until(function () { return !document.querySelector('#awaybox [data-set="present"]').disabled; }, 5000);
var tray = document.getElementById("handled").textContent;
document.querySelector('#awaybox [data-set="present"]').click();
await until(function () { return briefText() !== ""; }, 5000);
var focused = document.activeElement && document.activeElement.id === "bk-h";
var hostile = document.querySelector('#backslot blockquote[data-who="the captain"]').textContent;
var sw = swapped();
await step("bump");
await sw;
var kept = briefText() !== "", box = !!document.getElementById("awaybox");
document.querySelector("[data-gotit]").click();
done({ tray: tray, focused: focused, hostile: hostile, kept: kept, box: box, gone: briefText() === "",
  needs: needsHead(), scripts: document.querySelectorAll("#main script").length });
`})
	if p := r.presence(); p.Mode != store.Present {
		t.Fatalf("presence: %+v", p)
	}
	if !strings.Contains(res["tray"].(string), "Handled under your words · 1") ||
		!strings.Contains(res["hostile"].(string), "<script>alert(1)</script>") || res["focused"] != true ||
		res["kept"] != true || res["box"] != false || res["gone"] != true || res["needs"] != "Needs you" ||
		res["scripts"] != float64(0) {
		t.Errorf("coming back: %v", res)
	}
}

// backFull is awayBefore, and coming back answers with fullBrief.
func backFull(r *modeRig) {
	awayBefore(r)
	set := r.srv.cfg.SetMode
	r.srv.cfg.SetMode = func(mode, words, back, ws string) (*captain.Brief, error) {
		if b, err := set(mode, words, back, ws); b == nil || err != nil {
			return b, err
		}
		return fullBrief(), nil
	}
}

// Coming back shows the whole brief: the counts, what waits open, and every
// other section folded with its count. Opening each shows all its items,
// down to the end of a long worker report, and a refetch keeps each fold as
// the user left it.
func modeBackSections(t *testing.T) {
	_, res := modeVisit(t, backFull, visit{drive: `
await until(function () { return !document.querySelector('#awaybox [data-set="present"]').disabled; }, 5000);
document.querySelector('#awaybox [data-set="present"]').click();
await until(function () { return briefText() !== ""; }, 5000);
var b = document.querySelector("#backslot .brief");
function shows(text) {
  var w = document.createTreeWalker(b, NodeFilter.SHOW_TEXT), n;
  while ((n = w.nextNode())) if (n.data.indexOf(text) >= 0 && n.parentElement.checkVisibility()) return true;
  return false;
}
var folds = [].map.call(b.querySelectorAll("details.bksec"), function (d) {
  return d.id + " " + d.querySelector(".n").textContent + (d.open ? " open" : "");
});
var marks = ["text question", "keep the cap", "draft keep", "memory note nine", "text reply", "retried lflaky",
  "call question", "call reason",
  "outcome retried", "Retry a flaky lane once.", "First words, replaced.", "landed A long", "The tail of the landed text.",
  "text stopped", "text open", "text running", "text answered", "text judged", "text page", "text side", "todo four"];
var before = marks.filter(shows);
b.querySelectorAll("details").forEach(function (d) { d.open = true; });
var after = marks.filter(function (m) { return !shows(m); });
document.getElementById("bk-todos").open = false;
var sw = swapped(); await step("bump"); await sw;
var kept = [].map.call(document.querySelectorAll("#backslot details.bksec"), function (d) { return d.id + (d.open ? " open" : ""); });
done({ sum: b.querySelector(".bksum").textContent, folds: folds.join(","), before: before.join(","),
  hidden: after.join(","), kept: kept.join(",") });
`})
	want := map[string]any{
		"sum": "2 waiting on you, 1 done under your words, 1 judgement call, 1 landed, 1 stopped, 1 other open item, 1 running, " +
			"1 answered, 1 judge decision, 1 from the dashboard, 1 side finding, 1 open todo",
		"folds": "bk-did 1,bk-calls 1,bk-landed 1,bk-stopped 1,bk-open 1,bk-running 1,bk-answered 1,bk-judged 1,bk-page 1," +
			"bk-side 1,bk-todos 1,bk-words 2",
		"before": "text question,keep the cap,draft keep,memory note nine,text reply",
		"hidden": "",
		"kept": "bk-did open,bk-calls open,bk-landed open,bk-stopped open,bk-open open,bk-running open,bk-answered open," +
			"bk-judged open,bk-page open,bk-side open,bk-todos,bk-words open",
	}
	for k, v := range want {
		if res[k] != v {
			t.Errorf("%s = %q, want %q", k, res[k], v)
		}
	}
}

// TestModeScreenshots writes the mode control's screenshots for a PR: the
// away form, away, and the brief on coming back, at 1280 and 390 px, light
// and dark. It skips unless AK_DASH_SHOTS is set.
func TestModeScreenshots(t *testing.T) {
	dir := os.Getenv("AK_DASH_SHOTS")
	if dir == "" {
		t.Skip("set AK_DASH_SHOTS to a directory to write the screenshots")
	}
	shots := []struct {
		name   string
		before func(*modeRig)
		drive  string
	}{
		{"setaway", nil, `await until(function () { return !seg("away").disabled; }, 5000);
seg("away").click();
awayForm().elements.words.value = "Answer lint and test-fix questions with the worker's pick.\nRetry a lane once if it failed on a flaky test.\nHold everything else for me.";
awayForm().elements.back.value = "18:00";`},
		{"away", awayBefore, `await until(function () { return !seg("away").disabled; }, 5000);
document.getElementById("handled").open = true;`},
		{"back", backFull, `await until(function () { return !seg("away").disabled; }, 5000);
document.querySelector('#awaybox [data-set="present"]').click();
await until(function () { return briefText() !== ""; }, 5000);
var sw = swapped(); await step("bump"); await sw;`},
	}
	for _, s := range shots {
		for _, w := range []int{1280, 390} {
			for _, th := range themes {
				modeVisit(t, s.before, visit{width: w, height: heights[w],
					flags: []string{"--blink-settings=preferredColorScheme=" + th.scheme},
					shot:  filepath.Join(dir, fmt.Sprintf("mode-%s-%d-%s.png", s.name, w, th.name)),
					drive: "await document.fonts.ready;\n" + s.drive + "\nawait wait(500); done({ h: document.documentElement.scrollHeight });"})
			}
		}
	}
}
