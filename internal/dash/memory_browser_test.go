package dash

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
)

// inBrowser serves the Memory tab from m's ak.db with drive injected, runs
// it in headless Chrome, does each step it asks for, and returns what it
// reported.
func inBrowser(t *testing.T, m *memRig, drive string, steps map[string]func()) map[string]any {
	t.Helper()
	chrome(t)
	cfg := m.srv.cfg
	cfg.DataEvery, cfg.LeaderEvery = 50*time.Millisecond, time.Second
	srv, ln := listen(t, cfg)
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan struct{})
	go func() { srv.Run(ctx); close(ran) }()
	defer func() { cancel(); <-ran }()
	res, _ := browse(t, srv, ln, visit{path: "/memory", drive: drive, steps: steps})
	return res
}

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
btn("revise").click();
type(" ");
var empty = await save();
type("an edited fact");
var sw = swapped(); await step("retier"); await sw; await wait(100);
var stale = await save();
var again = await save(); // Save alone stays refused
type("an edited fact"); // typing after the refusal keeps the offer
btn("revise").click();
var rebased = row(id).querySelector(".msg").textContent;
btn("save").click();
var flash = document.getElementById("memflash");
await until(function () { return flash.textContent !== ""; }, 10000);
var last = row(id) && row(id).querySelector("textarea"); // an archived row has no box
readOnly.push(last ? last.readOnly : false);
done({ empty: empty, stale: stale, again: again, rebased: rebased, flash: flash.textContent, readOnly: readOnly });
`, map[string]func(){"retier": retier})
	staleSaid := "note " + itoa(b.ID) + " changed since you looked. Your draft is kept. Press Revise to put it over the note as it is now, then Save."
	if said, _ := v["empty"].(string); said == "" || strings.Contains(said, "draft") {
		t.Errorf("an empty draft's refusal: %q", said)
	}
	if v["stale"] != staleSaid || v["again"] != staleSaid {
		t.Errorf("save after a tier change: %v", v)
	}
	// The box is read-only while each save is in flight, and editable after.
	if ro := fmt.Sprint(v["readOnly"]); ro != "[true true true false]" {
		t.Errorf("readOnly during the saves and after: %s", ro)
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
		if _, err := memory.Forget(m.w.DB, m.now(), []int64{a.ID, b.ID}, ""); err != nil {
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
var box = document.getElementById("memrescued"), flash = document.getElementById("memflash");
function kept() { return Array.from(box.querySelectorAll("li")).map(function (li) { return li.textContent; }); }
draft(`+itoa(a.ID)+`, "draft for a");
draft(`+itoa(b.ID)+`, "draft for b");
draft(`+itoa(c.ID)+`, "draft for c");
var sw = swapped(); await step("forget"); await sw; await wait(100);
var both = kept();
row(`+itoa(c.ID)+`).querySelector('button[data-verb="forget"]').click();
await until(function () { return kept().length === 3; }, 10000);
var after = { kept: kept(), flash: flash.textContent, shown: !box.hidden };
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
	if f, _ := after["flash"].(string); !strings.HasPrefix(f, "Archived note "+itoa(c.ID)+". Restore brings it back") {
		t.Errorf("the forget's reply was replaced: %q", f)
	}
	if d := v["dismissed"].(map[string]any); fmt.Sprint(d["kept"]) != "[]" || d["shown"] != false || d["visible"] != false {
		t.Errorf("after Dismiss: %v", d)
	}
}
