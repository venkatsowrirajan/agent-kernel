package dash

import (
	"context"
	"encoding/json"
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
// GitHub's Ubuntu runners have google-chrome.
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
// so a tier change from the CLI while you type refuses the save.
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
var r = row(`+itoa(b.ID)+`);
r.querySelector('button[data-verb="revise"]').click();
var ta = r.querySelector("textarea");
ta.value = "an edited fact";
ta.dispatchEvent(new Event("input", { bubbles: true }));
var sw = swapped(); await step("retier"); await sw; await wait(100);
row(`+itoa(b.ID)+`).querySelector('button[data-verb="save"]').click();
var said = "";
await until(function () {
  var r = row(`+itoa(b.ID)+`);
  said = r ? r.querySelector(".msg").textContent : "(the row is gone)";
  return said && said !== "Sending.";
}, 10000);
var box = row(`+itoa(b.ID)+`) && row(`+itoa(b.ID)+`).querySelector("textarea");
done({ said: said, text: box ? box.value : "" });
`, map[string]func(){"retier": retier})
	if said, _ := v["said"].(string); !strings.HasPrefix(said, "note "+itoa(b.ID)+" changed since you looked") ||
		!strings.Contains(said, "Your draft is kept") || v["text"] != "an edited fact" {
		t.Errorf("save after a tier change: %v", v)
	}
	if n := m.note(b.ID); n.Status != memory.Active || n.Tier != memory.Pinned {
		t.Errorf("the note is now %+v", n)
	}
	for _, n := range m.rows() {
		if n.Text == "an edited fact" {
			t.Errorf("the stale save went through as note %d", n.ID)
		}
	}
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }
