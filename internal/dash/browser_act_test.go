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

// actDriver finds a lane's action form, its buttons and its status row.
const actDriver = `
function form(lane) { return document.querySelector('form.acts[data-lane="' + lane + '"]'); }
function btn(lane, kind) { return form(lane).querySelector('button[data-kind="' + kind + '"]'); }
function msg(lane) { return form(lane).querySelector(".actmsg").textContent.trim(); }
function typeIn(el, text) { el.value = text; el.dispatchEvent(new Event("input", { bubbles: true })); }
// reveal opens a lane's card and every fold around it, such as Tidy-up.
function reveal(lane) { for (var d = form(lane).closest("details"); d; d = d.parentElement.closest("details")) d.open = true; }
`

// actVisit serves a real ak.db with lane l1 parked on a worker question and
// lane l2 failed, its actions sent through supervisor.SendDash, and runs
// drive on Decisions in Chrome.
func actVisit(t *testing.T, guards bool, v visit) (*actRig, map[string]any) {
	t.Helper()
	r := newActRig(t, guards)
	r.asking("l1")
	r.f.lane(r.f.s.DB, "l2", string(lane.Failed), func(l *store.Lane) { l.Worktree = "/wt/l2" })
	r.f.moved("l2", "running", "failed", now-30)
	v.path = "/"
	return r, r.visit(t, v)
}

// visit serves the rig's ak.db and runs v in Chrome with actDriver. The
// driver's steps: "apply" marks every pending event applied, and "bump"
// refreshes the snapshot and moves the generation.
func (r *actRig) visit(t *testing.T, v visit) map[string]any {
	t.Helper()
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
	v.drive = actDriver + v.drive
	v.steps = map[string]func(){
		"apply": func() {
			r.f.exec(`UPDATE events SET status = 'done', result = 'applied', done_at = ? WHERE status = 'pending'`, now)
			refresh()
		},
		"bump": refresh,
	}
	res, console := browse(t, srv, ln, v)
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
	}
	return res
}

// TestLaneActionsInBrowser runs the Decisions cards' lane actions in
// headless Chrome, one subtest per behaviour below.
func TestLaneActionsInBrowser(t *testing.T) {
	chrome(t)
	t.Run("one event", laneActsOneEvent)
	t.Run("discard confirm", laneActsDiscard)
	t.Run("offline", laneActsOffline)
	t.Run("old leader", laneActsOldLeader)
	t.Run("refetch keeps text", laneActsKeepText)
	t.Run("refetch keeps focus", laneActsKeepFocus)
	t.Run("refusals are final", laneActsRefusals)
	t.Run("an edit is a new action", laneActsEditIsNew)
}

// A note edited after a lost reply goes as a new action with a new nonce,
// so the page never reports the first note's event as the edit's.
func laneActsEditIsNew(t *testing.T) {
	r, res := actVisit(t, true, visit{drive: `
await until(function () { return !btn("l2", "steer").disabled; }, 5000);
var real = window.fetch, posts = 0;
window.fetch = function (u, o) {
  var p = real(u, o);
  if (u === "/lanes/act" && posts++ === 0) return p.then(function () { throw new Error("reply lost"); });
  return p;
};
typeIn(form("l2").querySelector("textarea"), "first note");
btn("l2", "steer").click();
await until(function () { return /Not sure it was sent/.test(msg("l2")); }, 3000);
typeIn(form("l2").querySelector("textarea"), "edited note");
btn("l2", "steer").click();
await until(function () { return /Queued as event/.test(msg("l2")); }, 3000);
done({ said: msg("l2") });
`})
	es := r.events()
	if len(es) != 2 || !strings.Contains(string(es[0].Payload), `"text":"edited note"`) ||
		!strings.Contains(string(es[1].Payload), `"text":"first note"`) || es[0].DedupKey == es[1].DedupKey {
		t.Fatalf("events: %+v", es)
	}
	if want := fmt.Sprintf("Queued as event %d.", es[0].ID); !strings.HasPrefix(res["said"].(string), want) {
		t.Errorf("the page says %q, want %q", res["said"], want)
	}
}

// A form over the size limit and a wrong action secret queue nothing, and
// the page says so plainly and lets you try again, rather than saying it
// isn't sure the action was sent.
func laneActsRefusals(t *testing.T) {
	r, res := actVisit(t, true, visit{drive: `
await until(function () { return !btn("l2", "steer").disabled; }, 5000);
typeIn(form("l2").querySelector("textarea"), "x".repeat(17000));
btn("l2", "steer").click();
await until(function () { return msg("l2") !== "" && msg("l2") !== "Sending."; }, 3000);
var long = msg("l2"), onAfterLong = !btn("l2", "steer").disabled;
localStorage.setItem("ak_dash_secret", "nope");
btn("l2", "retry").click();
await until(function () { return msg("l2") !== "" && msg("l2") !== "Sending."; }, 3000);
done({ long: long, onAfterLong: onAfterLong, denied: msg("l2"), onAfterDenied: !btn("l2", "retry").disabled });
`})
	if res["long"] != "Not sent: an action's form is at most 16 KiB, and this one is longer. Shorten the text." ||
		res["denied"] != "Not sent: ak dash refused the request. Reload from the address ak dash printed." ||
		res["onAfterLong"] != true || res["onAfterDenied"] != true {
		t.Errorf("refusals: %v", res)
	}
	if es := r.events(); len(es) != 0 {
		t.Errorf("events: %+v", es)
	}
}

// An answer whose reply is lost, then two quick clicks, make one event:
// the retry reuses the nonce, and the buttons are off while it's pending.
// The status row says it queued with no supervisor, then that it applied.
func laneActsOneEvent(t *testing.T) {
	r, res := actVisit(t, true, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
form("l1").querySelector('input[type=radio][value="2"]').click();
var real = window.fetch, posts = 0;
window.fetch = function (u, o) {
  var p = real(u, o);
  if (u === "/lanes/act" && posts++ === 0) return p.then(function () { throw new Error("reply lost"); });
  return p;
};
btn("l1", "answer").click();
await until(function () { return /Not sure it was sent/.test(msg("l1")); }, 3000);
var lost = msg("l1"), onAfterLoss = !btn("l1", "answer").disabled;
btn("l1", "answer").click();
var offWhileSending = btn("l1", "answer").disabled;
btn("l1", "answer").click();
await until(function () { return /Queued as event/.test(msg("l1")); }, 3000);
var queued = msg("l1"), offWhileQueued = btn("l1", "answer").disabled;
await step("apply");
await until(function () { return /applied/.test(msg("l1")); }, 5000);
done({ lost: lost, onAfterLoss: onAfterLoss, offWhileSending: offWhileSending, queued: queued,
  offWhileQueued: offWhileQueued, applied: msg("l1"), posts: posts, onAfter: !btn("l1", "answer").disabled });
`})
	if !strings.Contains(res["lost"].(string), "Not sure it was sent") || res["onAfterLoss"] != true ||
		res["offWhileSending"] != true || res["offWhileQueued"] != true || res["onAfter"] != true ||
		!strings.HasPrefix(res["queued"].(string), "Queued as event") || res["posts"] != float64(2) ||
		res["applied"] != "Done. The supervisor applied event 1." {
		t.Errorf("the page: %v", res)
	}
	es := r.events()
	if len(es) != 1 || !strings.HasPrefix(es[0].DedupKey, "dash:answer:l1:") ||
		!strings.Contains(string(es[0].Payload), `"answer":"v2 \u003cscript\u003e`) {
		t.Errorf("events: %+v", es)
	}
}

// Discard asks for the lane id, says what it deletes, and sends nothing
// until the id is typed.
// A refetch keeps the focused box focused, with its caret, selection and
// scroll, and the discard confirm step open with what's typed in it. While
// an IME composition is open the swap waits for it to end.
func laneActsKeepFocus(t *testing.T) {
	_, res := actVisit(t, true, visit{drive: `
await until(function () { return !btn("l2", "retry").disabled; }, 5000);
var ta = form("l1").querySelector("textarea");
ta.focus();
typeIn(ta, "use the submitter");
ta.setSelectionRange(4, 8, "backward");
var sw = swapped(); await step("bump"); await sw;
var a = document.activeElement, focus = { same: a !== ta, field: a === form("l1").querySelector("textarea"),
  start: a.selectionStart, end: a.selectionEnd, dir: a.selectionDirection, val: a.value };
reveal("l2");
form("l2").querySelector('button[data-ask="discard"]').click();
var c = form("l2").querySelector(".confirm input");
typeIn(c, "l");
var old = form("l2");
c.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true }));
await step("bump"); await wait(300);
var held = form("l2") === old;
sw = swapped();
c.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true }));
await sw;
var b = document.activeElement;
done({ focus: focus, held: held, confirm: { open: form("l2").querySelector(".confirm").checkVisibility(),
  focused: b === form("l2").querySelector(".confirm input"), val: b.value, caret: b.selectionStart } });
`})
	want := "map[confirm:map[caret:1 focused:true open:true val:l] focus:map[dir:backward end:8 field:true same:true start:4 " +
		"val:use the submitter] held:true]"
	if fmt.Sprint(res) != want {
		t.Errorf("after a refetch:\n got %v\nwant %s", res, want)
	}
}

func laneActsDiscard(t *testing.T) {
	r, res := actVisit(t, true, visit{drive: `
await until(function () { return !btn("l2", "retry").disabled; }, 5000);
var c = form("l2").querySelector(".confirm"), hidden = !c.checkVisibility();
reveal("l2");
form("l2").querySelector('button[data-ask="discard"]').click();
var shown = c.checkVisibility(), says = c.querySelector("p").textContent;
btn("l2", "discard").click();
await until(function () { return msg("l2") !== "" && msg("l2") !== "Sending."; }, 3000);
var refused = msg("l2");
typeIn(c.querySelector("input"), "l2");
btn("l2", "discard").click();
await until(function () { return /Queued as event/.test(msg("l2")); }, 3000);
done({ hidden: hidden, shown: shown, says: says, refused: refused, sent: msg("l2") });
`})
	if res["hidden"] != true || res["shown"] != true ||
		res["says"] != "This deletes the local branch ak/l2 and the worktree /wt/l2. Commits on that branch that "+
			"were never pushed are lost. A pushed branch or open PR stays on GitHub." ||
		res["refused"] != "Not sent: type the lane id to discard it." {
		t.Errorf("the confirm step: %v", res)
	}
	if es := r.events(); len(es) != 1 || es[0].Type != "captain.discard" {
		t.Errorf("events: %+v", es)
	}
}

// Offline, every lane button goes off.
func laneActsOffline(t *testing.T) {
	_, res := actVisit(t, true, visit{noStream: true, drive: `
await until(function () { return !btn("l2", "retry").disabled; }, 5000);
var real = Date.now;
Date.now = function () { return real() + 40000; };
await until(function () { return btn("l2", "retry").disabled; }, 3000);
done({ off: btn("l2", "retry").disabled && btn("l1", "answer").disabled,
  banner: document.getElementById("offline").checkVisibility() });
`})
	if fmt.Sprint(res) != "map[banner:true off:true]" {
		t.Errorf("offline: %v", res)
	}
}

// A leader that doesn't check the guards keeps every lane button off, with
// the dark banner, though the stream is live. Later, which sends nothing,
// stays on.
func laneActsOldLeader(t *testing.T) {
	_, res := actVisit(t, false, visit{drive: `
await until(function () { return document.getElementById("dot").classList.contains("pulse"); }, 5000);
done({ off: Array.from(document.querySelectorAll("form.acts button:not([data-later])")).every(function (b) { return b.disabled; }),
  banner: document.getElementById("guards").checkVisibility() });
`})
	if res["off"] != true || res["banner"] != true {
		t.Errorf("old leader: %v", res)
	}
}

// A refetch keeps your typed text and your pick.
func laneActsKeepText(t *testing.T) {
	_, res := actVisit(t, true, visit{drive: `
await until(function () { return !btn("l1", "answer").disabled; }, 5000);
form("l1").querySelector('input[type=radio][value="2"]').click();
typeIn(form("l2").querySelector("textarea"), "try the other port");
var old = form("l1");
var sw = swapped(); await step("bump"); await sw; await wait(100);
done({ swapped: form("l1") !== old, pick: form("l1").querySelector("input[type=radio]:checked").value,
  text: form("l2").querySelector("textarea").value });
`})
	if fmt.Sprint(res) != "map[pick:2 swapped:true text:try the other port]" {
		t.Errorf("after a refetch: %v", res)
	}
}
