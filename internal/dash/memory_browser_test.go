package dash

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// inBrowser serves the Memory tab from m's ak.db with drive injected, runs
// it in headless Chrome, does each step it asks for, and returns what it
// reported.
func inBrowser(t *testing.T, m *memRig, drive string, steps map[string]func()) map[string]any {
	t.Helper()
	return memVisit(t, m, visit{drive: drive, steps: steps})
}

// memVisit is inBrowser for any visit, such as one with an early script
// or on another tab. The path defaults to the Memory tab.
func memVisit(t *testing.T, m *memRig, v visit) map[string]any {
	t.Helper()
	chrome(t)
	cfg := m.srv.cfg
	cfg.DataEvery, cfg.LeaderEvery = 50*time.Millisecond, time.Second
	srv, ln := listen(t, cfg)
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan struct{})
	go func() { srv.Run(ctx); close(ran) }()
	defer func() { cancel(); <-ran }()
	if v.path == "" {
		v.path = "/memory"
	}
	v.drive = memDriverLib + v.drive
	res, _ := browse(t, srv, ln, v)
	return res
}

// memDriverLib is what a Memory driver adds to driverLib. unfold opens
// every folded group, as a user would to reach a note in one. groups lists
// the groups you can see, and which of them are open.
const memDriverLib = `
function unfold() { document.querySelectorAll("#main details.folded").forEach(function (d) { d.open = true; }); }
function groups() {
  return Array.from(document.querySelectorAll("#main [data-filter]")).filter(function (s) {
    return s.checkVisibility();
  }).map(function (s) { return s.dataset.filter + (s.open ? " open" : ""); }).join(", ");
}
`

// A background refresh brings back an open Revise box. It gets focus back
// only if it had focus, with its caret where it was. A box the user left
// for plain text stays unfocused.
func TestMemoryScriptKeepsFocusOnlyIfHeld(t *testing.T) {
	m := newMemRig(t)
	a := m.add(memory.Note{Scope: memory.User, Text: "first note"})
	m.memPage()
	n := 0
	write := func() {
		n++
		m.add(memory.Note{Scope: memory.User, Text: "a note added in the background, number " + strconv.Itoa(n)})
	}
	v := inBrowser(t, m, `
unfold();
var r = row(`+itoa(a.ID)+`);
r.querySelector('button[data-verb="revise"]').click();
var ta = r.querySelector("textarea");
ta.value = "hello brave world";
ta.dispatchEvent(new Event("input", { bubbles: true }));
ta.setSelectionRange(11, 11);
ta.dispatchEvent(new Event("select", { bubbles: true }));
var sw = swapped(); await step("write"); await sw; await wait(100);
var t1 = row(`+itoa(a.ID)+`).querySelector("textarea");
var held = { open: !t1.closest(".revise").hidden, text: t1.value, focused: document.activeElement === t1, caret: t1.selectionStart };
t1.blur(); // clicking plain text moves focus to the body, with no focusin
await wait(100);
sw = swapped(); await step("write"); await sw; await wait(100);
var t2 = row(`+itoa(a.ID)+`).querySelector("textarea");
done({ held: held, left: { open: !t2.closest(".revise").hidden, text: t2.value, focused: document.activeElement === t2 } });
`, map[string]func(){"write": write})
	held, left := v["held"].(map[string]any), v["left"].(map[string]any)
	if held["open"] != true || held["text"] != "hello brave world" || held["focused"] != true || held["caret"] != float64(11) {
		t.Errorf("a focused box after a refresh: %v", held)
	}
	if left["open"] != true || left["text"] != "hello brave world" || left["focused"] != false {
		t.Errorf("a box the user left, after a refresh: %v", left)
	}
}

// A draft kept across a refresh still posts the hash its box opened with,
// so a tier change from the CLI while you type refuses the save. Only that
// refusal offers to keep the draft, and Revise then puts it over the note
// as it is now, so the next Save goes through.
func TestMemoryScriptDraftKeepsItsGuard(t *testing.T) {
	m := newMemRig(t)
	b := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "a fact"})
	m.memPage()
	retier := func() {
		if _, err := memory.Confirm(m.w.DB, m.now(), []int64{b.ID}, memory.Pinned); err != nil {
			t.Error(err)
		}
	}
	v := inBrowser(t, m, `
var id = `+itoa(b.ID)+`;
function btn(verb) { return row(id).querySelector('button[data-verb="' + verb + '"]'); }
function type(text) {
  var ta = row(id).querySelector("textarea");
  ta.value = text;
  ta.dispatchEvent(new Event("input", { bubbles: true }));
}
var readOnly = [];
async function save() {
  var said = "";
  btn("save").click();
  readOnly.push(row(id).querySelector("textarea").readOnly);
  await until(function () {
    said = row(id) ? row(id).querySelector(".msg").textContent : "";
    return said && said !== "Sending.";
  }, 10000);
  return said;
}
unfold();
btn("revise").click();
type(" ");
var empty = await save();
type("an edited fact");
var sw = swapped(); await step("retier"); await sw; await wait(100);
var stale = await save();
var again = await save(); // Save alone stays refused
readOnly.push(row(id).querySelector("textarea").readOnly); // a refusal frees the box at once
type("an edited fact"); // typing after the refusal keeps the offer
btn("revise").click();
var rebased = row(id).querySelector(".msg").textContent, hash = row(id).dataset.hash;
btn("save").click();
var flash = document.getElementById("memflash");
await until(function () { return flash.textContent !== ""; }, 10000);
// The save keeps the box busy until a refetch shows the note archived,
// and the reply can beat that refetch, as it does under -race.
await until(function () { return !row(id) || row(id).dataset.hash !== hash; }, 10000);
var boxed = !!(row(id) && row(id).querySelector("textarea")); // an archived row has no box
done({ empty: empty, stale: stale, again: again, rebased: rebased, flash: flash.textContent, readOnly: readOnly, boxed: boxed });
`, map[string]func(){"retier": retier})
	staleSaid := "note " + itoa(b.ID) + " changed since you looked. Your draft is kept. Press Revise to put it over the note as it is now, then Save."
	if said, _ := v["empty"].(string); said == "" || strings.Contains(said, "draft") {
		t.Errorf("an empty draft's refusal: %q", said)
	}
	if v["stale"] != staleSaid || v["again"] != staleSaid {
		t.Errorf("save after a tier change: %v", v)
	}
	// The box is read-only while each save is in flight, and editable once
	// a refusal comes back.
	if ro := fmt.Sprint(v["readOnly"]); ro != "[true true true false]" {
		t.Errorf("readOnly during the saves and after the refusal: %s", ro)
	}
	if v["boxed"] != false {
		t.Errorf("the archived note still has a Revise box after the refetch")
	}
	if v["rebased"] != "" {
		t.Errorf("Revise on the refused draft left %q", v["rebased"])
	}
	if f, _ := v["flash"].(string); !strings.Contains(f, "Saved note") {
		t.Errorf("the re-based save said %q", f)
	}
	var saved bool
	for _, n := range m.rows() {
		saved = saved || n.Text == "an edited fact" && n.Status == memory.Active
	}
	if old := m.note(b.ID); !saved || old.Status != memory.Archived {
		t.Errorf("after the re-based save, saved=%v and the old note is %+v", saved, old)
	}
}

// After Confirm the card says so and keeps its buttons off until the
// refetch brings the confirmed note, so the click never looks like it did
// nothing. The driver holds the page's refetch to see the card in between.
func TestMemoryScriptConfirmShowsUntilSwap(t *testing.T) {
	m := newMemRig(t)
	w := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "a worker's fact",
		Source: memory.FromWorker, LaneID: "lw1"})
	m.memPage()
	v := inBrowser(t, m, `
var id = `+itoa(w.ID)+`, held = true, release = null, real = window.fetch;
window.fetch = function (url, opts) {
  if (held && url === location.pathname + location.search) {
    return new Promise(function (r) { release = r; }).then(function () { return real(url, opts); });
  }
  return real(url, opts);
};
function card() {
  var r = row(id);
  return { msg: r.querySelector(".msg").textContent, hash: r.dataset.hash,
    off: Array.from(r.querySelectorAll("button[data-verb]")).map(function (b) { return b.disabled; }).join(" ") };
}
var before = card();
row(id).querySelector('button[data-verb="confirm"]').click();
await until(function () { return row(id).querySelector(".msg").textContent === "Confirmed."; }, 10000);
await until(function () { return release !== null; }, 10000); // the write woke Run, and the page asked for it
await wait(300);
var waiting = card();
held = false;
var sw = swapped(); release(); await sw; await wait(100);
done({ before: before, waiting: waiting, after: card() });
`, nil)
	before, waiting, after := v["before"].(map[string]any), v["waiting"].(map[string]any), v["after"].(map[string]any)
	if waiting["msg"] != "Confirmed." || strings.Contains(fmt.Sprint(waiting["off"]), "false") || waiting["hash"] != before["hash"] {
		t.Errorf("the card before the refetch: %v", waiting)
	}
	if after["msg"] != "" || strings.Contains(fmt.Sprint(after["off"]), "true") || after["hash"] == before["hash"] {
		t.Errorf("the card after the refetch: %v", after)
	}
}

// Restore leaves the archived card's hash as it was, so no refetch can
// show a change there. The card frees its buttons once the reply comes,
// and its word goes at the next refetch.
func TestMemoryScriptRestoreFreesUnmovedCard(t *testing.T) {
	m := newMemRig(t)
	n := m.add(memory.Note{Scope: memory.User, Text: "a fact"})
	if _, err := memory.Forget(m.w.DB, m.now(), []int64{n.ID}, "", memory.ByUser); err != nil {
		t.Fatal(err)
	}
	m.memPage()
	v := inBrowser(t, m, `
var id = `+itoa(n.ID)+`, held = true, release = null, real = window.fetch;
window.fetch = function (url, opts) {
  if (held && url === location.pathname + location.search) {
    return new Promise(function (r) { release = r; }).then(function () { return real(url, opts); });
  }
  return real(url, opts);
};
function card() {
  var r = row(id);
  return { msg: r.querySelector(".msg").textContent,
    off: Array.from(r.querySelectorAll("button[data-verb]")).some(function (b) { return b.disabled; }) };
}
unfold();
row(id).querySelector('button[data-verb="restore"]').click();
await until(function () { return card().msg === "Restored."; }, 10000);
await until(function () { return release !== null; }, 10000);
var replied = card();
held = false;
var sw = swapped(); release(); await sw; await wait(100);
done({ replied: replied, after: card() });
`, nil)
	if r := v["replied"].(map[string]any); r["msg"] != "Restored." || r["off"] != false {
		t.Errorf("the archived card once the restore replied: %v", r)
	}
	if a := v["after"].(map[string]any); a["msg"] != "" || a["off"] != false {
		t.Errorf("the archived card after the refetch: %v", a)
	}
}

// A card freed at once can be pressed again before a refetch comes. A
// refetch that lands while that second action is out leaves it busy.
func TestMemoryScriptSecondActionStaysBusy(t *testing.T) {
	m := newMemRig(t)
	n := m.add(memory.Note{Scope: memory.User, Text: "a fact"})
	if _, err := memory.Forget(m.w.DB, m.now(), []int64{n.ID}, "", memory.ByUser); err != nil {
		t.Fatal(err)
	}
	m.memPage()
	v := inBrowser(t, m, `
var id = `+itoa(n.ID)+`, holdPage = true, holdAct = false, pages = [], acts = [], real = window.fetch;
window.fetch = function (url, opts) {
  var q = holdPage && url === location.pathname + location.search ? pages : holdAct && url === "/memory/act" ? acts : null;
  if (q) return new Promise(function (r) { q.push(r); }).then(function () { return real(url, opts); });
  return real(url, opts);
};
function card() {
  var r = row(id);
  return { msg: r.querySelector(".msg").textContent,
    off: Array.from(r.querySelectorAll("button[data-verb]")).some(function (b) { return b.disabled; }) };
}
unfold();
row(id).querySelector('button[data-verb="restore"]').click();
await until(function () { return card().msg === "Restored." && !card().off; }, 10000);
await until(function () { return pages.length > 0; }, 10000);
holdAct = true;
row(id).querySelector('button[data-verb="restore"]').click();
await until(function () { return acts.length > 0; }, 10000);
holdPage = false;
var sw = swapped(); pages.forEach(function (r) { r(); }); await sw; await wait(100);
var out = card();
holdAct = false;
acts.forEach(function (r) { r(); });
await until(function () { return card().msg !== "Sending."; }, 10000);
done({ out: out, after: card() });
`, nil)
	if o := v["out"].(map[string]any); o["msg"] != "Sending." || o["off"] != true {
		t.Errorf("the card while its second action is out, after a refetch: %v", o)
	}
	// The second restore is refused, since the first one already made the
	// note. The card says so and frees its buttons.
	if a := v["after"].(map[string]any); a["msg"] == "" || a["off"] != false {
		t.Errorf("the card once its second action replied: %v", a)
	}
}

// A page that goes offline gets no refetch, so it frees a confirmed card
// rather than leave its buttons off for good.
func TestMemoryScriptOfflineFreesConfirmed(t *testing.T) {
	m := newMemRig(t)
	w := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "a worker's fact",
		Source: memory.FromWorker, LaneID: "lw1"})
	m.memPage()
	v := inBrowser(t, m, `
var id = `+itoa(w.ID)+`, real = window.fetch;
window.fetch = function (url, opts) {
  if (url === location.pathname + location.search) return new Promise(function () {}); // never refetches
  return real(url, opts);
};
function off() { return Array.from(row(id).querySelectorAll("button[data-verb]")).some(function (b) { return b.disabled; }); }
row(id).querySelector('button[data-verb="confirm"]').click();
await until(function () { return row(id).querySelector(".msg").textContent === "Confirmed."; }, 10000);
var waiting = off();
document.dispatchEvent(new Event("ak:offline"));
done({ waiting: waiting, freed: !off(), msg: row(id).querySelector(".msg").textContent });
`, nil)
	if v["waiting"] != true || v["freed"] != true || v["msg"] != "" {
		t.Errorf("a confirmed card when the page goes offline: %v", v)
	}
}

// Confirming a note with an open Revise box keeps the draft, so the box is
// still there with its text after the refresh, whichever lands first.
func TestMemoryScriptConfirmKeepsDraft(t *testing.T) {
	m := newMemRig(t)
	w := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "a worker's fact",
		Source: memory.FromWorker, LaneID: "lw1"})
	m.memPage()
	write := func() { m.add(memory.Note{Scope: memory.User, Text: "a note added in the background"}) }
	v := inBrowser(t, m, `
var id = `+itoa(w.ID)+`;
row(id).querySelector('button[data-verb="revise"]').click();
var ta = row(id).querySelector("textarea");
ta.value = "a draft in progress";
ta.dispatchEvent(new Event("input", { bubbles: true }));
row(id).querySelector('button[data-verb="confirm"]').click();
var flash = document.getElementById("memflash");
await until(function () { return flash.textContent !== ""; }, 10000);
await wait(300);
var sw = swapped(); await step("write"); await sw; await wait(100);
var t2 = row(id).querySelector("textarea");
done({ flash: flash.textContent, open: !t2.closest(".revise").hidden, text: t2.value });
`, map[string]func(){"write": write})
	if f, _ := v["flash"].(string); !strings.Contains(f, "Confirmed note") || v["open"] != true || v["text"] != "a draft in progress" {
		t.Errorf("a draft after confirming its note: %v", v)
	}
}

// Drafts whose notes go away all land in the rescued list, which outlasts
// the next action and leaves that action's own reply in the flash. Only
// Dismiss clears it.
func TestMemoryScriptRescuesEveryDraft(t *testing.T) {
	m := newMemRig(t)
	a := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "fact a"})
	b := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "fact b"})
	c := m.add(memory.Note{Scope: memory.User, Text: "fact c"})
	m.memPage()
	forget := func() {
		if _, err := memory.Forget(m.w.DB, m.now(), []int64{a.ID, b.ID}, "", memory.ByUser); err != nil {
			t.Error(err)
		}
	}
	v := inBrowser(t, m, `
function draft(id, text) {
  row(id).querySelector('button[data-verb="revise"]').click();
  var ta = row(id).querySelector("textarea");
  ta.value = text;
  ta.dispatchEvent(new Event("input", { bubbles: true }));
}
unfold();
var box = document.getElementById("memrescued"), flash = document.getElementById("memflash");
var toasts = document.getElementById("memtoasts");
function kept() { return Array.from(box.querySelectorAll("li")).map(function (li) { return li.textContent; }); }
draft(`+itoa(a.ID)+`, "draft for a");
draft(`+itoa(b.ID)+`, "draft for b");
draft(`+itoa(c.ID)+`, "draft for c");
var sw = swapped(); await step("forget"); await sw; await wait(100);
var both = kept();
row(`+itoa(c.ID)+`).querySelector('button[data-verb="forget"]').click();
await until(function () { return kept().length === 3; }, 10000);
var after = { kept: kept(), flash: flash.textContent, toast: toasts.textContent, shown: !box.hidden };
document.getElementById("memdismiss").click();
done({ both: both, after: after, dismissed: { kept: kept(), shown: !box.hidden, visible: box.offsetParent !== null } });
`, map[string]func(){"forget": forget})
	want := []string{"Note " + itoa(a.ID) + ":draft for a", "Note " + itoa(b.ID) + ":draft for b"}
	if got := fmt.Sprint(v["both"]); got != fmt.Sprint(want) {
		t.Errorf("rescued after one refresh: %s, want %v", got, want)
	}
	after := v["after"].(map[string]any)
	want = append(want, "Note "+itoa(c.ID)+":draft for c")
	if got := fmt.Sprint(after["kept"]); got != fmt.Sprint(want) || after["shown"] != true {
		t.Errorf("rescued after forgetting note %d from the page: %v, want %v", c.ID, after, want)
	}
	if f, _ := after["toast"].(string); f != "Forgot note #"+itoa(c.ID)+".Undo" || after["flash"] != "" {
		t.Errorf("the forget's toast %q and flash %q", f, after["flash"])
	}
	if d := v["dismissed"].(map[string]any); fmt.Sprint(d["kept"]) != "[]" || d["shown"] != false || d["visible"] != false {
		t.Errorf("after Dismiss: %v", d)
	}
}

// demoNotes adds a note of each kind the Memory tab draws, beside the
// demo's worker note: your pinned note, a repo's fresh note, pinned note
// due a review and perishable note, a worker's confirmed note, a second
// repo's note, and two archived ones.
func (f *fixture) demoNotes() {
	f.t.Helper()
	const repo = "github.com/venkatsowrirajan/agent-kernel"
	add := func(at int64, n memory.Note) int64 {
		res, err := memory.Add(f.s.DB, at, n)
		if err != nil {
			f.t.Fatal(err)
		}
		return res.Note.ID
	}
	add(now-60*86400, memory.Note{Scope: memory.User, Text: "Merge only when review has no blockers, CI is green on head " +
		"and threads are resolved."})
	add(now-12*86400, memory.Note{Scope: memory.Repo, Repo: repo, Text: "Inside an ak worker, run Go tests with the " +
		"worker env cleared: env -u AK_LANE -u AK_RUN_DIR -u AK_TOKEN go test ./..."})
	add(now-(memory.PinnedReviewDays+2)*86400, memory.Note{Scope: memory.Repo, Repo: repo, Tier: memory.Pinned,
		Text: "Busy and activity hooks are best-effort and may be lost. Accepted terminal hooks always land."})
	add(now-86400, memory.Note{Scope: memory.Repo, Repo: repo, Text: "main is frozen for the release.", Until: "PR 12 lands"})
	w := add(now-3*86400, memory.Note{Scope: memory.Repo, Repo: repo, Source: memory.FromWorker, LaneID: "l1b7c35",
		Text: "In a Copilot CLI worker, TMPDIR is long, so tmux tests fail with \"File name too long\"."})
	if _, err := memory.Confirm(f.s.DB, now-3*86400, []int64{w}, ""); err != nil {
		f.t.Fatal(err)
	}
	add(now-5*86400, memory.Note{Scope: memory.Repo, Repo: "github.com/venkatsowrirajan/software-factory-skills",
		Text: "Bump the factory-captain version in every skills PR."})
	gone := []int64{
		add(now-9*86400, memory.Note{Scope: memory.Repo, Repo: repo, Source: memory.FromWorker, LaneID: "l2bfefd",
			Text: "The flaky upload test passes when GOMAXPROCS=1, so run it that way in CI."}),
		add(now-20*86400, memory.Note{Scope: memory.User, Text: "Run the race tests on their own with -timeout 45m."}),
	}
	if _, err := memory.Forget(f.s.DB, now-2*86400, gone, "", memory.ByUser); err != nil {
		f.t.Fatal(err)
	}
}

// Only the notes fresh from workers show open. Every other group folds,
// and a fold the user opened stays open across a refetch.
func TestMemoryScriptFolds(t *testing.T) {
	m := newMemRig(t)
	m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Source: memory.FromWorker, LaneID: "lw1", Text: "a worker's fact"})
	m.add(memory.Note{Scope: memory.User, Text: "my note"})
	m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "a repo fact"})
	gone := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "an old fact"})
	if _, err := memory.Forget(m.w.DB, m.now(), []int64{gone.ID}, "", memory.ByUser); err != nil {
		t.Fatal(err)
	}
	m.memPage()
	write := func() { m.add(memory.Note{Scope: memory.User, Text: "a note added in the background"}) }
	v := inBrowser(t, m, `
var first = groups();
document.querySelector('#main details[data-filter="you"] > summary').click();
await wait(50);
var sw = swapped(); await step("write"); await sw; await wait(100);
done({ first: first, after: groups() });
`, map[string]func(){"write": write})
	if v["first"] != "unreviewed, you, repos, archived" {
		t.Errorf("groups shown at load: %v", v["first"])
	}
	if v["after"] != "unreviewed, you open, repos, archived" {
		t.Errorf("groups shown after opening yours and a refetch: %v", v["after"])
	}
}

// The repos' fold shows one repo's notes, picked from a menu that names
// each repo owner/repo. It starts on the repo with the most notes fresh
// from workers, and a pick holds across a refetch and is saved for the
// next visit.
func TestMemoryScriptRepoPicker(t *testing.T) {
	m := newMemRig(t)
	m.add(memory.Note{Scope: memory.Repo, Repo: "github.com/a/one", Text: "a fact about one"})
	m.add(memory.Note{Scope: memory.Repo, Repo: "github.com/b/two", Text: "a fact about two"})
	m.add(memory.Note{Scope: memory.Repo, Repo: "github.com/b/two", Source: memory.FromWorker, LaneID: "lw1",
		Text: "a worker's fact about two"})
	m.memPage()
	write := func() { m.add(memory.Note{Scope: memory.User, Text: "a note added in the background"}) }
	v := inBrowser(t, m, `
document.querySelector('#main details[data-filter="repos"]').open = true;
function repos() {
  var sel = document.getElementById("memrepo");
  return { picked: sel.value, visible: sel.checkVisibility(), shows: Array.from(document.querySelectorAll("#main section[data-repo]")).filter(function (s) {
    return s.checkVisibility();
  }).map(function (s) { return s.dataset.repo; }).join(" ") };
}
var first = repos();
var names = Array.from(document.getElementById("memrepo").options).map(function (o) { return o.textContent + " " + o.title; });
var sel = document.getElementById("memrepo");
sel.value = "github.com/a/one";
sel.dispatchEvent(new Event("change", { bubbles: true }));
var picked = repos();
var sw = swapped(); await step("write"); await sw; await wait(100);
var saved = null;
try { saved = localStorage.getItem("ak_dash_memrepo"); } catch (e) {}
done({ first: first, names: names, picked: picked, after: repos(), saved: saved });
`, map[string]func(){"write": write})
	if got := fmt.Sprint(v["first"]); got != "map[picked:github.com/b/two shows:github.com/b/two visible:true]" {
		t.Errorf("the picker at load: %s", got)
	}
	if got := fmt.Sprint(v["names"]); got != "[a/one (1) github.com/a/one b/two (1) github.com/b/two]" {
		t.Errorf("the picker's repos: %s", got)
	}
	want := "map[picked:github.com/a/one shows:github.com/a/one visible:true]"
	if got := fmt.Sprint(v["picked"]); got != want {
		t.Errorf("after picking a/one: %s", got)
	}
	if got := fmt.Sprint(v["after"]); got != want || v["saved"] != "github.com/a/one" {
		t.Errorf("after a refetch: %s, saved %v", got, v["saved"])
	}
}

// A repo picked on an earlier visit is where the menu starts. A saved
// pick whose repo has no notes now falls back to the page's default.
func TestMemoryScriptRepoPickerRemembers(t *testing.T) {
	m := newMemRig(t)
	m.add(memory.Note{Scope: memory.Repo, Repo: "github.com/a/one", Text: "a fact about one"})
	m.add(memory.Note{Scope: memory.Repo, Repo: "github.com/b/two", Text: "a fact about two"})
	m.add(memory.Note{Scope: memory.Repo, Repo: "github.com/b/two", Source: memory.FromWorker, LaneID: "lw1",
		Text: "a worker's fact about two"})
	m.memPage()
	const drive = `
var sel = document.getElementById("memrepo");
done({ picked: sel.value, shows: Array.from(document.querySelectorAll("#main section[data-repo]")).filter(function (s) {
  return !s.hidden;
}).map(function (s) { return s.dataset.repo; }).join(" ") });
`
	for saved, want := range map[string]string{"github.com/a/one": "github.com/a/one", "github.com/gone/repo": "github.com/b/two"} {
		v := memVisit(t, m, visit{drive: drive, early: `try { localStorage.setItem("ak_dash_memrepo", "` + saved + `"); } catch (e) {}`})
		if v["picked"] != want || v["shows"] != want {
			t.Errorf("with %s saved the menu starts on %v showing %v, want %s", saved, v["picked"], v["shows"], want)
		}
	}
}

// Forget puts a toast with Undo up, one per forget. Undo still works after
// a refetch swapped the notes, restores the note and says its new id.
func TestMemoryScriptUndo(t *testing.T) {
	m := newMemRig(t)
	a := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "fact a"})
	b := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "fact b"})
	m.memPage()
	write := func() { m.add(memory.Note{Scope: memory.User, Text: "a note added in the background"}) }
	v := inBrowser(t, m, `
unfold();
var toasts = document.getElementById("memtoasts");
function said() { return Array.from(toasts.querySelectorAll(".toast")).map(function (e) { return e.textContent; }); }
row(`+itoa(a.ID)+`).querySelector('button[data-verb="forget"]').click();
await until(function () { return said().length === 1; }, 10000);
row(`+itoa(b.ID)+`).querySelector('button[data-verb="forget"]').click();
await until(function () { return said().length === 2; }, 10000);
var both = said();
await until(function () { return !row(`+itoa(a.ID)+`).querySelector('button[data-verb="forget"]'); }, 10000);
var sw = swapped(); await step("write"); await sw; await wait(100);
var kept = said();
toasts.querySelector('.toast[data-note="`+itoa(a.ID)+`"] button').click();
await until(function () { return said()[0].indexOf("Restored") === 0; }, 10000);
done({ both: both, kept: kept, undone: said() });
`, map[string]func(){"write": write})
	fa, fb := "Forgot note #"+itoa(a.ID)+".Undo", "Forgot note #"+itoa(b.ID)+".Undo"
	if got := fmt.Sprint(v["both"]); got != fmt.Sprint([]string{fa, fb}) {
		t.Errorf("toasts after two forgets: %s", got)
	}
	if got := fmt.Sprint(v["kept"]); got != fmt.Sprint([]string{fa, fb}) {
		t.Errorf("toasts after a refetch: %s", got)
	}
	var back int64
	for _, n := range m.rows() {
		if n.Text == "fact a" && n.Status == memory.Active {
			back = n.ID
		}
	}
	if back == 0 || m.note(a.ID).Status != memory.Archived || m.note(b.ID).Status != memory.Archived {
		t.Fatalf("after Undo on note %d: %+v", a.ID, m.rows())
	}
	want := []string{"Restored note " + itoa(a.ID) + " as note " + itoa(back) + ".", fb}
	if got := fmt.Sprint(v["undone"]); got != fmt.Sprint(want) {
		t.Errorf("toasts after Undo: %s, want %v", got, want)
	}
}

// Confirm on a card's face opens the card and focuses its own Confirm,
// and a card the user opened stays open across a refetch while a closed
// one stays closed. At 1280 px no folded face runs past three lines.
func TestMemoryScriptCards(t *testing.T) {
	m := newMemRig(t)
	w := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Source: memory.FromWorker, LaneID: "lw1",
		Text: strings.Repeat("A worker's long note that wraps across many lines on the card's face. ", 12)})
	mine := m.add(memory.Note{Scope: memory.User, Text: "my note"})
	other := m.add(memory.Note{Scope: memory.User, Text: "another note"})
	m.memPage()
	write := func() { m.add(memory.Note{Scope: memory.User, Text: "a note added in the background"}) }
	v := inBrowser(t, m, `
unfold();
function lines(el) { return Math.round(el.getBoundingClientRect().height / parseFloat(getComputedStyle(el).lineHeight)); }
var face = row(`+itoa(w.ID)+`).querySelector("summary");
var folded = { t: lines(face.querySelector(".t")), s: lines(face.querySelector(".s")) };
var btn = row(`+itoa(w.ID)+`).querySelector("button[data-open]");
var shown = btn.checkVisibility();
btn.click();
var opened = { open: row(`+itoa(w.ID)+`).querySelector("details").open, focus: document.activeElement.dataset.verb || "" };
row(`+itoa(mine.ID)+`).querySelector("summary").click();
await wait(50);
var sw = swapped(); await step("write"); await sw; await wait(100);
done({ folded: folded, shown: shown, opened: opened, after: [`+itoa(w.ID)+`, `+itoa(mine.ID)+`, `+itoa(other.ID)+`].map(function (id) {
  return row(id).querySelector("details").open;
}) });
`, map[string]func(){"write": write})
	if f := v["folded"].(map[string]any); f["t"] != float64(2) || f["s"] != float64(1) {
		t.Errorf("a long note's folded face runs %v lines (text, status), want 2 and 1", f)
	}
	if o := v["opened"].(map[string]any); v["shown"] != true || o["open"] != true || o["focus"] != "confirm" {
		t.Errorf("Confirm on the face: shown %v, then %v", v["shown"], o)
	}
	if got := fmt.Sprint(v["after"]); got != "[true true false]" {
		t.Errorf("cards open after a refetch: %s, want [true true false]", got)
	}
}

// With scripts off the page says its actions need JavaScript, shows no
// button that needs the script, and its cards and archived fold still
// open as plain <details>.
func TestMemoryScriptsOff(t *testing.T) {
	srv, ln := demoServer(t)
	res, console := browse(t, srv, ln, visit{path: "/memory", noScript: true, drive: `
var mj = document.querySelector('script[src="/static/memory.js"]');
var card = document.querySelector("article[data-note] > details"), fold = document.querySelector("details.folded");
card.querySelector("summary").click();
fold.querySelector("summary").click();
done({ memjs: !!mj, open: card.open && fold.open, nojs: document.querySelector(".nojs").checkVisibility(),
  visible: Array.from(document.querySelectorAll("#main button")).filter(function (b) { return b.checkVisibility() && !b.disabled; }).length,
  pick: document.querySelector(".pick").checkVisibility() });
`})
	if res["memjs"] != false {
		t.Fatal("the page still loads memory.js")
	}
	if res["open"] != true {
		t.Error("a card or the archived fold doesn't open without the script")
	}
	if res["nojs"] != true || res["visible"] != float64(0) || res["pick"] != false {
		t.Errorf("scripts off: %v", res)
	}
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
	}
}

// Decisions shows workers' notes only as a link to the Memory tab, with no
// Confirm, Revise or Forget of its own that could do nothing. On the Memory
// tab, each of the three buttons changes its note in ak.db.
func TestMemoryNotesFromDecisions(t *testing.T) {
	m := newMemRig(t)
	worker := func(text string) store.Memory {
		return m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: text, Source: memory.FromWorker, LaneID: "lw1"})
	}
	a, b, c := worker("fact to confirm"), worker("fact to revise"), worker("fact to forget")
	m.memPage()
	d := memVisit(t, m, visit{path: "/", drive: `
var link = document.querySelector("main .notes-link a");
document.querySelectorAll("main details").forEach(function (d) { d.open = true; });
var verbs = Array.from(document.querySelectorAll("main button, main [data-verb]")).filter(function (b) {
  return b.dataset.verb || /^(Confirm|Revise|Forget)/.test(b.textContent.trim());
}).map(function (b) { return b.outerHTML; });
var opts = Array.from(document.querySelectorAll("main .opt b")).filter(function (b) {
  return /^(Confirm|Revise|Forget)/.test(b.textContent);
}).length;
done({ link: link ? link.getAttribute("href") + " " + link.textContent : "", verbs: verbs, opts: opts,
  cards: document.querySelectorAll('main [id^="memory:"]').length, text: /fact to/.test(document.querySelector("main").textContent) });
`})
	if d["link"] != "/memory 3 workers' notes wait for you on the Memory tab" || len(d["verbs"].([]any)) != 0 ||
		d["opts"] != 0.0 || d["cards"] != 0.0 || d["text"] != false {
		t.Errorf("Decisions: %v", d)
	}
	v := memVisit(t, m, visit{drive: `
var flash = document.getElementById("memflash"), toasts = document.getElementById("memtoasts");
async function act(id, verb, text) {
  flash.textContent = "";
  row(id).querySelector('button[data-verb="' + verb + '"]').click();
  if (text !== undefined) {
    var ta = row(id).querySelector("textarea");
    ta.value = text;
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    row(id).querySelector('button[data-verb="save"]').click();
  }
  await until(function () { return flash.textContent !== "" || toasts.textContent !== ""; }, 10000);
  return (flash.textContent + toasts.textContent).trim();
}
var said = [];
said.push(await act(` + itoa(a.ID) + `, "confirm"));
said.push(await act(` + itoa(b.ID) + `, "revise", "fact, revised by you"));
said.push(await act(` + itoa(c.ID) + `, "forget"));
done({ said: said });
`})
	t.Logf("the Memory tab said %v", v["said"])
	if n := m.note(a.ID); n.Status != memory.Active {
		t.Errorf("Confirm left note %d %s", a.ID, n.Status)
	}
	if n := m.note(b.ID); n.Status != memory.Archived || n.ReplacedBy == 0 || m.note(n.ReplacedBy).Text != "fact, revised by you" {
		t.Errorf("Revise left note %d %+v", b.ID, n)
	}
	if n := m.note(c.ID); n.Status != memory.Archived {
		t.Errorf("Forget left note %d %s", c.ID, n.Status)
	}
}
