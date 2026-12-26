package dash

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
)

// chrome finds a headless Chrome: AK_TEST_CHROME, else one on PATH.
// GitHub's Ubuntu runners have google-chrome, so on GitHub Actions a
// missing one fails the test instead of skipping it, and memory.js stays
// covered there. Other runners set CI too, without Chrome, so it skips there.
func chrome(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("AK_TEST_CHROME"); p != "" {
		return p
	}
	for _, name := range []string{"chrome-headless-shell", "google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal("no headless Chrome on GitHub Actions: put google-chrome on PATH or set AK_TEST_CHROME")
	}
	t.Skip("no headless Chrome: set AK_TEST_CHROME or put google-chrome on PATH")
	return ""
}

// driverLib is what every driver script starts with. step asks the test
// to do something to ak.db and waits until it has. swapped resolves at the
// next refetch's swap. done reports the result and ends the run.
const driverLib = `
function wait(ms) { return new Promise(function (r) { setTimeout(r, ms); }); }
function step(n) { return fetch("/zz/step?n=" + n).then(function (r) { return r.text(); }); }
function swapped() { return new Promise(function (r) { document.addEventListener("ak:swapped", r, { once: true }); }); }
function row(id) { return document.querySelector('#main tr[data-note="' + id + '"]'); }
function done(v) { fetch("/zz/result", { method: "PUT", body: JSON.stringify(v) }); }
async function until(f, ms) {
  for (var end = Date.now() + ms; Date.now() < end; await wait(50)) { if (f()) return true; }
  return false;
}
try { localStorage.setItem("ak_dash_secret", SECRET); } catch (e) {}
document.dispatchEvent(new Event("ak:swapped")); // memory.js reads the secret on its next apply
`

// inBrowser serves the Memory tab from m's ak.db with drive injected, runs
// it in headless Chrome, does each step it asks for, and returns what it
// reported.
func inBrowser(t *testing.T, m *memRig, drive string, steps map[string]func()) map[string]any {
	t.Helper()
	bin := chrome(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.srv.cfg
	cfg.DataEvery, cfg.LeaderEvery = 50*time.Millisecond, time.Second
	srv, err := New(cfg, ln.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ran := make(chan struct{})
	go func() { srv.Run(ctx); close(ran) }()
	defer func() { cancel(); <-ran }()

	secret, _ := json.Marshal(srv.action)
	script := "(async function () {\nvar SECRET = " + string(secret) + ";\n" + driverLib +
		"try {\n" + drive + "\n} catch (e) { done({ error: String(e) }); }\n})();"
	results := make(chan map[string]any, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(&http.Cookie{Name: srv.CookieName(), Value: srv.cookie})
		switch r.URL.Path {
		case "/zz/drive.js":
			w.Header().Set("Content-Type", "text/javascript")
			io.WriteString(w, script)
		case "/zz/step":
			f := steps[r.URL.Query().Get("n")]
			if f == nil {
				t.Errorf("the driver asked for unknown step %q", r.URL.Query().Get("n"))
			} else {
				f()
			}
		case "/zz/result":
			var v map[string]any
			if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
				t.Errorf("result: %v", err)
			}
			results <- v
		case "/memory":
			if r.Header.Get("Sec-Fetch-Mode") != "navigate" {
				srv.ServeHTTP(w, r) // dash.js refetching
				return
			}
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, r)
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			io.WriteString(w, strings.Replace(rec.Body.String(), "</head>", `<script src="/zz/drive.js" defer></script></head>`, 1))
		default:
			srv.ServeHTTP(w, r)
		}
	})
	hs := &http.Server{Handler: h}
	go hs.Serve(ln)
	defer hs.Close()

	var stderr strings.Builder
	cmd := exec.CommandContext(ctx, bin, "--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run",
		"--remote-debugging-port=0", "--user-data-dir="+t.TempDir(), "http://"+ln.Addr().String()+"/memory")
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	select {
	case v := <-results:
		if v["error"] != nil {
			t.Fatalf("the driver failed: %v", v["error"])
		}
		return v
	case <-time.After(60 * time.Second):
		t.Fatalf("the driver never reported; chrome said:\n%s", stderr.String())
		return nil
	}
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
