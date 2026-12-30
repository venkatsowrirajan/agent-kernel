package dash

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// chrome finds a headless Chrome: AK_TEST_CHROME, else one on PATH.
// GitHub's Ubuntu runners have google-chrome, so on GitHub Actions a
// missing one fails the test instead of skipping it, and the pages stay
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
// next refetch's swap. done reports the result and ends the run. A page
// without focus fails the run, since its focus() and blur() fire no events.
const driverLib = `
function wait(ms) { return new Promise(function (r) { setTimeout(r, ms); }); }
function step(n) { return fetch("/zz/step?n=" + n).then(function (r) { return r.text(); }); }
function swapped() { return new Promise(function (r) { document.addEventListener("ak:swapped", r, { once: true }); }); }
function row(id) { return document.querySelector('#main article[data-note="' + id + '"]'); }
function done(v) { fetch("/zz/result", { method: "PUT", body: JSON.stringify(v) }); }
function press(k) { return fetch("/zz/key?k=" + encodeURIComponent(k)).then(function (r) { return r.text(); }); }
async function until(f, ms) {
  for (var end = Date.now() + ms; Date.now() < end; await wait(50)) { if (f()) return true; }
  return false;
}
try { localStorage.setItem("ak_dash_secret", SECRET); } catch (e) {}
document.dispatchEvent(new Event("ak:swapped")); // memory.js reads the secret on its next apply
`

// visit is one headless Chrome run of a page.
type visit struct {
	path     string            // the page to open
	drive    string            // the driver's body, run after the page's own scripts
	steps    map[string]func() // what the driver can ask the test to do
	flags    []string          // more Chrome flags: colour scheme, motion
	noScript bool              // serve the page without its scripts
	noStream bool              // refuse /stream, so the page never hears a ping
	// width and height are the viewport in CSS px, 1280 by 900 when 0.
	// Full Chrome won't make a headless window under 500 px wide, so the
	// size is DevTools' device emulation rather than --window-size.
	width, height int
	// shot, when set, is where a full-height PNG of the page goes once
	// the driver has reported.
	shot string
	// early runs before any of the page's scripts, on every document.
	early string
}

// keyboard presses keys in the page through DevTools, for a driver's
// press(): a key event a script makes doesn't move a radio.
type keyboard struct {
	mu      sync.Mutex
	dt      *devtools
	session string
}

func (k *keyboard) press(key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	codes := map[string]int{"ArrowDown": 40, "ArrowUp": 38}
	if k.dt == nil || codes[key] == 0 {
		return fmt.Errorf("can't press %q", key)
	}
	for _, typ := range []string{"rawKeyDown", "keyUp"} {
		if _, err := k.dt.call(k.session, "Input.dispatchKeyEvent", map[string]any{"type": typ, "key": key,
			"code": key, "windowsVirtualKeyCode": codes[key]}); err != nil {
			return err
		}
	}
	return nil
}

// listen picks a free loopback port and makes a Server for it from cfg.
func listen(t *testing.T, cfg Config) (*Server, net.Listener) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	srv, err := New(cfg, ln.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	return srv, ln
}

// serve serves srv on ln with the read cookie added, as a logged-in
// browser would send it, and the driver's routes under /zz. A navigation
// to v.path gets the driver's script tag, and loses its own scripts when
// v.noScript.
func serve(t *testing.T, srv *Server, ln net.Listener, v visit, kb *keyboard, results chan<- map[string]any) {
	t.Helper()
	secret, _ := json.Marshal(srv.action)
	script := "(async function () {\nvar SECRET = " + string(secret) + ";\n" + driverLib +
		"try {\nif (!document.hasFocus()) throw new Error(\"the page has no focus\");\n" + v.drive + "\n} catch (e) { done({ error: String(e) }); }\n})();"
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(&http.Cookie{Name: srv.CookieName(), Value: srv.cookie})
		switch {
		case v.noStream && r.URL.Path == "/stream":
			http.Error(w, "no stream in this test", http.StatusServiceUnavailable)
		case r.URL.Path == "/zz/drive.js":
			w.Header().Set("Content-Type", "text/javascript")
			io.WriteString(w, script)
		case r.URL.Path == "/zz/key":
			if err := kb.press(r.URL.Query().Get("k")); err != nil {
				t.Errorf("the driver's key: %v", err)
			}
		case r.URL.Path == "/zz/step":
			f := v.steps[r.URL.Query().Get("n")]
			if f == nil {
				t.Errorf("the driver asked for unknown step %q", r.URL.Query().Get("n"))
			} else {
				f()
			}
		case r.URL.Path == "/zz/result":
			var res map[string]any
			if err := json.NewDecoder(r.Body).Decode(&res); err != nil {
				t.Errorf("result: %v", err)
			}
			results <- res
		case r.URL.Path == strings.FieldsFunc(v.path, func(r rune) bool { return r == '?' || r == '#' })[0] &&
			r.Header.Get("Sec-Fetch-Mode") == "navigate":
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, r)
			for k, vs := range rec.Header() {
				w.Header()[k] = vs
			}
			w.WriteHeader(rec.Code)
			page := rec.Body.String()
			if v.noScript {
				page = pageScripts.ReplaceAllString(page, "")
			}
			if v.drive != "" {
				page = strings.Replace(page, "</head>", `<script src="/zz/drive.js" defer></script></head>`, 1)
			}
			io.WriteString(w, page)
		default:
			srv.ServeHTTP(w, r) // assets, the stream, and dash.js refetching
		}
	})
	hs := &http.Server{Handler: h}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close() })
}

// pageScripts are a page's own script tags.
var pageScripts = regexp.MustCompile(`<script src="/static/[a-z]+\.js" defer></script>`)

// browse runs v in headless Chrome against srv, which must have been made
// for ln, does each step the driver asks for, and returns what it reported
// and every console line Chrome logged. It drives Chrome over the DevTools
// pipe: it sets the viewport and focus, then opens the page. Everything,
// from the first DevTools call to the driver's report, has 60 s.
func browse(t *testing.T, srv *Server, ln net.Listener, v visit) (map[string]any, []string) {
	t.Helper()
	bin := chrome(t)
	if v.width == 0 {
		v.width, v.height = 1280, 900
	}
	deadline := time.Now().Add(60 * time.Second)
	results := make(chan map[string]any, 1)
	kb := &keyboard{}
	serve(t, srv, ln, v, kb, results)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	toChrome, chromeIn, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	chromeOut, fromChrome, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	args := append([]string{"--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run", "--hide-scrollbars",
		"--enable-logging=stderr", "--v=0", "--remote-debugging-pipe", "--user-data-dir=" + t.TempDir()}, v.flags...)
	cmd := exec.CommandContext(ctx, bin, append(args, "about:blank")...)
	cmd.Stderr = &stderr
	cmd.ExtraFiles = []*os.File{toChrome, fromChrome} // Chrome reads fd 3 and writes fd 4
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	toChrome.Close()
	fromChrome.Close()
	defer func() { chromeIn.Close(); cmd.Process.Kill(); cmd.Wait(); chromeOut.Close() }()
	dt := &devtools{w: chromeIn, r: bufio.NewReader(chromeOut)}
	fail := func(err error) {
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatalf("DevTools: %v; chrome said:\n%s", err, stderr.String())
	}
	if err := errors.Join(chromeIn.SetWriteDeadline(deadline), chromeOut.SetReadDeadline(deadline)); err != nil {
		fail(err)
	}
	session, err := dt.page()
	if err != nil {
		fail(err)
	}
	if err := dt.size(session, v.width, v.height); err != nil {
		fail(err)
	}
	if err := dt.focus(session); err != nil {
		fail(err)
	}
	if v.early != "" {
		// Chrome keeps the script only once the Page domain is on.
		if _, err := dt.call(session, "Page.enable", map[string]any{}); err != nil {
			fail(err)
		}
		if _, err := dt.call(session, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": v.early}); err != nil {
			fail(err)
		}
	}
	// kb.mu covers the navigate call too: a press shares dt's reader.
	kb.mu.Lock()
	kb.dt, kb.session = dt, session
	_, err = dt.call(session, "Page.navigate", map[string]any{"url": "http://" + ln.Addr().String() + v.path})
	kb.mu.Unlock()
	if err != nil {
		fail(err)
	}
	var res map[string]any
	select {
	case res = <-results:
	case <-time.After(time.Until(deadline)):
	}
	if res == nil {
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatalf("the driver never reported; chrome said:\n%s", stderr.String())
	}
	if res["error"] != nil {
		t.Fatalf("the driver failed: %v", res["error"])
	}
	if v.shot != "" {
		if err := dt.shoot(session, v.width, int(res["h"].(float64)), v.shot); err != nil {
			fail(err)
		}
	}
	cmd.Process.Kill()
	cmd.Wait()
	return res, consoleLines(stderr.String())
}

// devtools speaks Chrome's DevTools protocol over --remote-debugging-pipe:
// one JSON message per call, each ended by a NUL byte.
type devtools struct {
	w  io.Writer
	r  *bufio.Reader
	id int
}

// call sends method to the target session (the browser for "") and
// returns its result, skipping the events Chrome sends meanwhile.
func (d *devtools) call(session, method string, params any) (json.RawMessage, error) {
	d.id++
	msg := map[string]any{"id": d.id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	b, _ := json.Marshal(msg)
	if _, err := d.w.Write(append(b, 0)); err != nil {
		return nil, err
	}
	for {
		line, err := d.r.ReadBytes(0)
		if err != nil {
			return nil, err
		}
		var reply struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct{ Message string }
		}
		if err := json.Unmarshal(line[:len(line)-1], &reply); err != nil {
			return nil, err
		}
		if reply.ID != d.id {
			continue
		}
		if reply.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, reply.Error.Message)
		}
		return reply.Result, nil
	}
}

// page attaches to Chrome's first page and returns its session.
func (d *devtools) page() (string, error) {
	raw, err := d.call("", "Target.getTargets", map[string]any{})
	if err != nil {
		return "", err
	}
	var got struct {
		TargetInfos []struct{ TargetID, Type string }
	}
	json.Unmarshal(raw, &got)
	for _, ti := range got.TargetInfos {
		if ti.Type != "page" {
			continue
		}
		raw, err := d.call("", "Target.attachToTarget", map[string]any{"targetId": ti.TargetID, "flatten": true})
		if err != nil {
			return "", err
		}
		var att struct{ SessionID string }
		json.Unmarshal(raw, &att)
		return att.SessionID, nil
	}
	return "", fmt.Errorf("no page among %+v", got.TargetInfos)
}

// size sets the page's viewport in CSS px, as a desktop browser at scale 1.
func (d *devtools) size(session string, w, h int) error {
	_, err := d.call(session, "Emulation.setDeviceMetricsOverride",
		map[string]any{"width": w, "height": h, "deviceScaleFactor": 1, "mobile": false})
	return err
}

// focus makes the page act as the focused one. Full Chrome never focuses
// a tab a DevTools client opened, and there focus() and blur() move
// activeElement without firing focus, blur, focusin or focusout.
func (d *devtools) focus(session string) error {
	_, err := d.call(session, "Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true})
	return err
}

// shoot grows the viewport to h and writes a PNG of it to path.
func (d *devtools) shoot(session string, w, h int, path string) error {
	if err := d.size(session, w, h); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond) // lets the page lay out at its new height
	raw, err := d.call(session, "Page.captureScreenshot", map[string]any{"format": "png"})
	if err != nil {
		return err
	}
	var shot struct{ Data []byte }
	if err := json.Unmarshal(raw, &shot); err != nil {
		return err
	}
	return os.WriteFile(path, shot.Data, 0o644)
}

// consoleLines are the lines of a Chrome log that the page's console
// wrote, which is where CSP violations and script errors land.
func consoleLines(log string) []string {
	var out []string
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, ":CONSOLE") {
			out = append(out, l)
		}
	}
	return out
}

// demoServer serves the demo fixture's snapshot, with its memory notes and
// anything more added to it, with a supervisor, from a Server listening on
// a free port. Its write path refuses every change, but the Memory tab's
// buttons show as they would.
func demoServer(t *testing.T, more ...func(*fixture)) (*Server, net.Listener) {
	t.Helper()
	f := newFixture(t)
	f.demo()
	f.demoNotes()
	f.guards()
	for _, m := range more {
		m(f)
	}
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	srv, ln := listen(t, Config{Leader: func() bool { return true }, Now: func() time.Time { return time.Unix(now, 0) },
		Write: func(func(*sql.Tx) error) error { return errors.New("the demo changes no notes") },
		Send: func(int64, string, string, string, supervisor.Command) (int64, bool, error) {
			return 0, false, errors.New("the demo sends nothing")
		},
		Submit: func(string, supervisor.Command) (string, int64, error) {
			return "", 0, errors.New("the demo starts nothing")
		}})
	srv.Poll()
	srv.live.snap = snap
	if f.serveRO {
		srv.live.ro = f.reader()
	}
	return srv, ln
}

// extra is what a tab's browser runs add to the demo fixture: the Lanes
// board gets a lane in each column, Decisions a running lane, a long worker
// question, two messages to the captain and three decision docs, and
// Summary two weeks of lane history.
func extra(page string) []func(*fixture) {
	switch page {
	case "lanes":
		return []func(*fixture){(*fixture).board}
	case "decisions":
		return []func(*fixture){(*fixture).captain, (*fixture).longAsk, (*fixture).messages, (*fixture).docs}
	case "metrics":
		return []func(*fixture){(*fixture).metricsDemo}
	}
	return nil
}

// themes are Chrome's preferredColorScheme values and the page background
// each must compute to.
var themes = []struct{ name, scheme, bg string }{
	{"light", "1", "rgb(246, 245, 251)"},
	{"dark", "0", "rgb(15, 14, 22)"},
}

var heights = map[int]int{1280: 900, 390: 844, 320: 640}

// layoutDriver reports what TestPagesInBrowser checks: the background,
// the fonts, the most text lines a folded card's face takes and how many
// cards there are, sideways scroll with everything folded and then with
// every <details> and card open, tap targets under 44 px, any theme
// control, and the live dot's animation.
const layoutDriver = `
var out = {};
await document.fonts.ready;
function lines(el) {
  return Math.round(el.getBoundingClientRect().height / parseFloat(getComputedStyle(el).lineHeight));
}
var summaries = document.querySelectorAll("main article.card > details > summary");
out.cards = summaries.length;
out.faces = 0;
summaries.forEach(function (s) {
  var n = lines(s.querySelector(".t")) + lines(s.querySelector(".s"));
  if (n > out.faces) { out.faces = n; out.worst = s.textContent.trim().slice(0, 80); }
});
out.width = innerWidth;
out.bg = getComputedStyle(document.body).backgroundColor;
out.fonts = {};
[["Plus Jakarta Sans", ["400", "600", "700"]], ["JetBrains Mono", ["400", "600"]]].forEach(function (f) {
  f[1].forEach(function (w) { out.fonts[f[0] + " " + w] = document.fonts.check(w + ' 14px "' + f[0] + '"'); });
});
out.loaded = Array.from(document.fonts).filter(function (f) { return f.status === "loaded"; })
  .map(function (f) { return f.family.replace(/"/g, ""); }).sort();
function over() { return document.documentElement.scrollWidth - innerWidth; }
function small() {
  return Array.from(document.querySelectorAll("a,button,summary,label")).filter(function (e) {
    return e.checkVisibility() && e.getBoundingClientRect().height < 44;
  }).map(function (e) { return e.tagName + " " + e.textContent.trim().slice(0, 40) + " " + e.getBoundingClientRect().height; });
}
var fold = document.querySelector("main.cap .why > summary");
out.fold = fold ? getComputedStyle(fold).minHeight : "";
out.over = [over()];
out.small = small();
document.querySelectorAll("details").forEach(function (d) { d.open = true; });
var all = document.querySelector('button[data-all="open"]');
if (all && !all.closest("[hidden]")) all.click();
out.over.push(over());
out.small = out.small.concat(small());
out.theme = Array.from(document.querySelectorAll("a,button,select,input,summary,label")).filter(function (e) {
  return /theme|dark|light/i.test(e.textContent + " " + (e.getAttribute("aria-label") || "") + " " + (e.getAttribute("title") || ""));
}).map(function (e) { return e.outerHTML.slice(0, 80); });
await until(function () { return document.getElementById("dot").classList.contains("pulse"); }, 5000);
out.dot = document.getElementById("dot").className;
out.anim = getComputedStyle(document.getElementById("dot")).animationName;
await wait(300); // lets Chrome write any console line before the run ends
done(out);
`

// Every tab, at 1280, 390 and 320 px, light and dark: the theme's
// background, both self-hosted fonts loaded, folded faces of at most three
// lines at 1280, no sideways scroll folded or open, 44 px tap targets on a
// phone, no theme control, a pulsing dot, and
// nothing in Chrome's console (no CSP violation, no script error).
func TestPagesInBrowser(t *testing.T) {
	chrome(t)
	sem := make(chan struct{}, 4)
	for _, tab := range pages {
		for _, w := range []int{1280, 390, 320} {
			for _, th := range themes {
				t.Run(fmt.Sprintf("%s-%d-%s", tab.Page, w, th.name), func(t *testing.T) {
					t.Parallel()
					sem <- struct{}{}
					defer func() { <-sem }()
					srv, ln := demoServer(t, extra(tab.Page)...)
					res, console := browse(t, srv, ln, visit{path: tab.Path, drive: layoutDriver, width: w, height: heights[w],
						flags: []string{"--blink-settings=preferredColorScheme=" + th.scheme}})
					if res["width"] != float64(w) {
						t.Fatalf("the viewport is %v px wide, want %d", res["width"], w)
					}
					if res["bg"] != th.bg {
						t.Errorf("body background %v, want %s", res["bg"], th.bg)
					}
					for face, ok := range res["fonts"].(map[string]any) {
						if ok != true {
							t.Errorf("document.fonts.check fails for %s", face)
						}
					}
					if got := fmt.Sprint(res["loaded"]); got != "[JetBrains Mono Plus Jakarta Sans]" {
						t.Errorf("fonts loaded: %s", got)
					}
					if got := fmt.Sprint(res["over"]); got != "[0 0]" {
						t.Errorf("the page scrolls sideways by %s px (folded, open)", got)
					}
					// Every tab's demo has cards, and at 1280 px no folded
					// face is more than three lines: the head two, the status one.
					// Activity's Summary has short open cards that don't fold.
					if f := res["faces"].(float64); tab.Page != "metrics" && (res["cards"] == 0.0 || f < 2 || w == 1280 && f > 3) {
						t.Errorf("%v cards, and a folded face takes %v lines: %v", res["cards"], f, res["worst"])
					}
					// Decisions' What's behind this folds with a 44 px summary.
					if tab.Page == "decisions" && res["fold"] != "44px" {
						t.Errorf("What's behind this has min-height %v, want 44px", res["fold"])
					}
					if small := res["small"].([]any); w < 1280 && len(small) > 0 {
						t.Errorf("tap targets under 44 px: %v", small)
					}
					if th := res["theme"].([]any); len(th) > 0 {
						t.Errorf("a theme control shows: %v", th)
					}
					if res["dot"] != "dot pulse" || res["anim"] != "pulse" {
						t.Errorf("the live dot is %v with animation %v", res["dot"], res["anim"])
					}
					if len(console) > 0 {
						t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
					}
				})
			}
		}
	}
}

// The header names the dashboard Software Factory with its tag line, on a
// desktop and on a phone, and the footer says it runs on agent-kernel.
func TestBrandInBrowser(t *testing.T) {
	chrome(t)
	for _, w := range []int{1280, 390} {
		srv, ln := demoServer(t)
		res, _ := browse(t, srv, ln, visit{path: "/", width: w, height: heights[w], drive: `
var tag = document.querySelector("header .brand .tagline"), r = tag.getBoundingClientRect();
done({ title: document.title, name: document.querySelector("header .brand b").textContent,
  tag: tag.textContent, shown: tag.checkVisibility(), inside: r.right <= innerWidth,
  foot: document.querySelector("footer").textContent });
`})
		if res["title"] != "Software Factory · Decisions" || res["name"] != "Software Factory" ||
			res["tag"] != "Long-running coding work, without losing control of it." || res["shown"] != true || res["inside"] != true {
			t.Errorf("at %d px the header reads %v", w, res)
		}
		if foot, _ := res["foot"].(string); !strings.Contains(foot, "Software Factory runs on agent-kernel.") {
			t.Errorf("at %d px the footer reads %q", w, foot)
		}
	}
}

// With reduced motion the live dot doesn't pulse. Without dash.js the dot
// panel is a plain <details> that opens on a click and shows what the
// server rendered.
func TestDotInBrowser(t *testing.T) {
	srv, ln := demoServer(t)
	res, _ := browse(t, srv, ln, visit{path: "/", flags: []string{"--force-prefers-reduced-motion"}, drive: `
await until(function () { return document.getElementById("dot").classList.contains("pulse"); }, 5000);
done({ dot: document.getElementById("dot").className, anim: getComputedStyle(document.getElementById("dot")).animationName });
`})
	if res["dot"] != "dot pulse" || res["anim"] != "none" {
		t.Errorf("with reduced motion the dot is %v with animation %v", res["dot"], res["anim"])
	}

	srv, ln = demoServer(t)
	res, console := browse(t, srv, ln, visit{path: "/", noScript: true, drive: `
var live = document.querySelector(".live"), panel = live.querySelector(".panel");
var before = panel.checkVisibility();
live.querySelector("summary").click();
done({ before: before, open: live.open, after: panel.checkVisibility(), text: panel.innerText,
  dashjs: !!document.querySelector('script[src="/static/dash.js"]') });
`})
	if res["dashjs"] != false {
		t.Fatal("the page still loads dash.js")
	}
	text, _ := res["text"].(string)
	if res["before"] != false || res["open"] != true || res["after"] != true ||
		!strings.Contains(text, "Not live · page updated 0s ago") || !strings.Contains(text, "The factory is running. Last check-in unknown") ||
		!strings.Contains(text, "ak supervise -restart") {
		t.Errorf("the dot panel without dash.js: %v", res)
	}
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
	}
}

// The header dot shows the worse of the stream and the supervisor's tick,
// and pulses only while both are well: amber for a late or stuck tick on a
// live stream, hollow while connecting, amber while reconnecting, and
// hollow offline whatever the tick says. The driver moves the page's clock
// to step through the stream's states.
func TestDotRuleInBrowser(t *testing.T) {
	chrome(t) // skips here, as one allowlisted test, rather than in each case
	late := &supervisor.Heartbeat{LastTick: now - 31, Ticked: true, AgeSeconds: 31, Limit: 60}
	stuck := &supervisor.Heartbeat{LastTick: now - 90, Ticked: true, AgeSeconds: 90, Limit: 60, Stuck: true}
	const live = `
await until(function () { return document.getElementById("stream-w").textContent === "Live"; }, 5000);
await wait(1100);
done({ states: [document.getElementById("stream-w").textContent + " " + document.getElementById("dot").className] });
`
	// Each step pushes the page's clock past the next threshold, then waits
	// for the once-a-second redraw.
	const quiet = `
var real = Date.now, shift = 0;
Date.now = function () { return real() + shift; };
var states = [];
async function at(s) {
  shift = s * 1000;
  await wait(1100);
  states.push(document.getElementById("stream-w").textContent + " " + document.getElementById("dot").className +
    (document.getElementById("offline").hidden ? "" : " banner"));
}
await at(0); await at(10); await at(40);
done({ states: states });
`
	for _, c := range []struct {
		name     string
		hb       *supervisor.Heartbeat
		noStream bool
		drive    string
		want     string
	}{
		{"late tick, live stream", late, false, live, "[Live dot warn]"},
		{"stuck tick, live stream", stuck, false, live, "[Live dot warn]"},
		{"healthy tick, no stream", nil, true, quiet, "[Connecting… dot off Reconnecting… dot warn Offline dot off banner]"},
		{"late tick, no stream", late, true, quiet, "[Connecting… dot warn Reconnecting… dot warn Offline dot off banner]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, ln := demoServer(t)
			srv.live.snap.Heartbeat = c.hb
			res, console := browse(t, srv, ln, visit{path: "/", noStream: c.noStream, drive: c.drive})
			if got := fmt.Sprint(res["states"]); got != c.want {
				t.Errorf("stream and dot: %s, want %s", got, c.want)
			}
			for _, l := range console {
				if !strings.Contains(l, "/stream") { // the refused stream logs its 503
					t.Errorf("Chrome's console: %s", l)
				}
			}
		})
	}
}

// cardsDriver are helpers for the Decisions drivers: a card's <details>
// by the card's id, and how many lines of text an element takes.
const cardsDriver = `
function fold(id) { return document.getElementById(id).querySelector(":scope > details"); }
function ids() { return Array.from(document.querySelectorAll("main article.card")).map(function (c) { return c.id; }); }
function lines(el) { return Math.round(el.getBoundingClientRect().height / parseFloat(getComputedStyle(el).lineHeight)); }
function onScreen(el) { var r = el.getBoundingClientRect(); return r.top >= 0 && r.top < innerHeight; }
`

// decisionsVisit runs drive on Decisions from the demo snapshot, changed
// by each of edit, at width px (1280 when 0), and fails on anything in
// Chrome's console. Its "bump" step moves the generation, so the page
// refetches and swaps.
func decisionsVisit(t *testing.T, path string, width int, noScript bool, drive string, edit ...func(*Snapshot)) map[string]any {
	t.Helper()
	srv, ln := demoServer(t)
	for _, e := range edit {
		e(srv.live.snap)
	}
	bump := func() { srv.mu.Lock(); srv.bump(); srv.mu.Unlock() }
	res, console := browse(t, srv, ln, visit{path: path, width: width, height: heights[width], noScript: noScript,
		drive: cardsDriver + drive, steps: map[string]func(){"bump": bump}})
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
	}
	return res
}

// Tidy-up holds the failed lane and no worker's note, which waits on the
// Memory tab behind a link. With nothing to tidy, the section is gone.
func decisionsTidyUp(t *testing.T) {
	const drive = `
var tidy = document.getElementById("fold-housekeeping"), link = document.querySelector(".notes-link a");
if (tidy) tidy.open = true;
done({ fold: !!tidy, cards: tidy ? Array.prototype.map.call(tidy.querySelectorAll("article[id]"), function (a) { return a.id; }) : [],
  memory: document.querySelectorAll('[id^="memory:"]').length,
  link: link && link.checkVisibility() ? link.getAttribute("href") + " " + link.textContent : "" });
`
	res := decisionsVisit(t, "/", 0, false, drive)
	if res["fold"] != true || fmt.Sprint(res["cards"]) != "[failed:l2d6e7f:5]" || res["memory"] != 0.0 {
		t.Errorf("Tidy-up: %v", res)
	}
	if res["link"] != "/memory 1 worker's note waits for you on the Memory tab" {
		t.Errorf("the Memory link reads %q", res["link"])
	}
	empty := decisionsVisit(t, "/", 390, false, drive, func(s *Snapshot) {
		s.Decisions = slices.DeleteFunc(s.Decisions, func(d Decision) bool { return d.Group == GroupHousekeeping })
	})
	if empty["fold"] != false || strings.Contains(fmt.Sprint(empty), "Tidy-up") {
		t.Errorf("an empty Tidy-up still shows: %v", empty)
	}
}

// TestDecisionsInBrowser runs the Decisions tab's cards in headless Chrome,
// one subtest per behaviour below.
func TestDecisionsInBrowser(t *testing.T) {
	chrome(t) // skips here, as one allowlisted test, rather than in each case
	t.Run("faces", decisionsFaces)
	t.Run("tidy-up", decisionsTidyUp)
	t.Run("anchor", decisionsAnchor)
	t.Run("anchor clears the header", decisionsAnchorClearsHeader)
	t.Run("phone folds others", decisionsPhoneFoldsOthers)
	t.Run("refetch keeps open", decisionsRefetchKeepsOpen)
	t.Run("refetch keeps a quote's fold open", decisionsRefetchKeepsFold)
	t.Run("quote's fold in Tidy-up", decisionsTidyFold)
	t.Run("phone refetch with a lone blocking card", decisionsPhoneRefetchLoneBlocking)
	t.Run("scripts off", decisionsScriptsOff)
}

// Decisions in Chrome: folded faces are at most three lines at 1280 (title
// two, status one), Expand all and Collapse all show and work, and opening
// a card leaves the others open above the phone breakpoint.
func decisionsFaces(t *testing.T) {
	res := decisionsVisit(t, "/", 0, false, `
var faces = Array.from(document.querySelectorAll("main article.card > details > summary")).map(function (s) {
  return lines(s.querySelector(".t")) + "+" + lines(s.querySelector(".s"));
});
var aside = document.querySelector(".head .aside").checkVisibility();
document.querySelector('button[data-all="open"]').click();
var opened = ids().filter(function (id) { return fold(id).open; }).length;
document.querySelector('button[data-all="close"]').click();
var closed = ids().filter(function (id) { return fold(id).open; }).length;
var a = ids()[0], b = ids()[1];
fold(a).querySelector("summary").click();
fold(b).querySelector("summary").click();
await wait(100);
done({ faces: faces, aside: aside, cards: ids().length, opened: opened, closed: closed, both: fold(a).open && fold(b).open });
`)
	for _, f := range res["faces"].([]any) {
		var title, status int
		fmt.Sscanf(f.(string), "%d+%d", &title, &status)
		if title < 1 || title > 2 || status != 1 {
			t.Errorf("a folded face takes %s lines (title+status)", f)
		}
	}
	if res["aside"] != true || res["cards"] != float64(8) || res["opened"] != float64(8) || res["closed"] != float64(0) {
		t.Errorf("Expand all and Collapse all: %v", res)
	}
	if res["both"] != true {
		t.Error("at 1280 px opening a card closed another")
	}
}

// The card the address's anchor names opens on load and on hashchange, and
// a malformed anchor opens nothing and throws nothing.
func decisionsAnchor(t *testing.T) {
	res := decisionsVisit(t, "/#merge_ready:1", 390, false, `
await wait(100);
var load = { open: fold("merge_ready:1").open, onScreen: onScreen(document.getElementById("merge_ready:1")),
  others: ids().filter(function (id) { return fold(id).open; }).length };
var last = ids()[ids().length - 1];
location.hash = "#" + encodeURIComponent(last);
await wait(200);
var change = { open: fold(last).open, onScreen: onScreen(document.getElementById(last)) };
location.hash = "#%E0";
await wait(200);
var after = ids().filter(function (id) { return fold(id).open; }).length;
var item = document.querySelector("li:last-child > details.item");
location.hash = "#" + encodeURIComponent(item.id);
await wait(200);
done({ load: load, change: change, after: after,
  item: { open: item.open, card: item.closest("article.card").querySelector(":scope > details").open, onScreen: onScreen(item) } });
`)
	if fmt.Sprint(res["load"]) != "map[onScreen:true open:true others:1]" {
		t.Errorf("on load: %v", res["load"])
	}
	if fmt.Sprint(res["change"]) != "map[onScreen:true open:true]" {
		t.Errorf("on hashchange: %v", res["change"])
	}
	// On a phone the anchored card folded the one before it, and #%E0 changed nothing.
	if res["after"] != float64(1) {
		t.Errorf("%v cards open after #%%E0, want 1", res["after"])
	}
	// An anchor to an item in a lane's stack opens the item and its card.
	if fmt.Sprint(res["item"]) != "map[card:true onScreen:true open:true]" {
		t.Errorf("anchor to a stacked item: %v", res["item"])
	}
}

// An anchored card lands just below the sticky header, which is one row
// on a laptop and two on a phone: never under it, and without a gap
// twice the header's height. With scripts off, the CSS's own padding
// does it. The viewport is short, so the page can scroll that far.
func decisionsAnchorClearsHeader(t *testing.T) {
	for _, w := range []int{1280, 390} {
		for _, noScript := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d scripts off %v", w, noScript), func(t *testing.T) {
				srv, ln := demoServer(t)
				res, console := browse(t, srv, ln, visit{path: "/#dead:1:99960", width: w, height: 400, noScript: noScript,
					drive: `await document.fonts.ready; await wait(200);
var h = document.querySelector("header.top").getBoundingClientRect().bottom;
done({ gap: Math.round(document.getElementById("dead:1:99960").getBoundingClientRect().top - h), y: window.scrollY });`})
				if len(console) > 0 {
					t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
				}
				gap, _ := res["gap"].(float64)
				if res["y"] == float64(0) || gap < 0 || gap > 16 {
					t.Errorf("the card is %vpx below the header at scroll %v, want 0 to 16px", res["gap"], res["y"])
				}
			})
		}
	}
}

// At 860 px and below, opening a card folds the others, and the opened card
// stays where it was on screen though the cards above it fold.
func decisionsPhoneFoldsOthers(t *testing.T) {
	for _, w := range []int{390, 860} {
		t.Run(fmt.Sprint(w), func(t *testing.T) {
			if heights[w] == 0 {
				heights[w] = 900
			}
			res := decisionsVisit(t, "/", w, false, `
var a = ids()[0], b = ids()[3];
fold(a).querySelector("summary").click();
await wait(100);
var card = document.getElementById(b);
card.scrollIntoView({ block: "center" });
var before = card.getBoundingClientRect().top;
fold(b).querySelector("summary").click();
await wait(200);
done({ a: fold(a).open, b: fold(b).open, open: ids().filter(function (id) { return fold(id).open; }).length,
  moved: Math.round(card.getBoundingClientRect().top - before), onScreen: onScreen(card) });
`)
			if res["a"] != false || res["b"] != true || res["open"] != float64(1) {
				t.Errorf("opening a card at %d px: %v", w, res)
			}
			if m := res["moved"].(float64); m < -2 || m > 2 || res["onScreen"] != true {
				t.Errorf("the opened card moved %v px", m)
			}
		})
	}
}

// A refetch keeps every card open that was, the first blocking one the
// server opened and those the user opened, and every other folded.
func decisionsRefetchKeepsOpen(t *testing.T) {
	res := decisionsVisit(t, "/", 0, false, `
var a = ids()[1], b = ids()[4];
fold(a).querySelector("summary").click();
fold(b).querySelector("summary").click();
var old = fold(a);
var sw = swapped(); await step("bump"); await sw; await wait(100);
done({ swapped: fold(a) !== old, open: ids().filter(function (id) { return fold(id).open; }).join(" "), want: ids()[0] + " " + a + " " + b,
  aside: document.querySelector(".head .aside").checkVisibility() });
`)
	if res["swapped"] != true || res["open"] != res["want"] || res["aside"] != true {
		t.Errorf("after a refetch: %v", res)
	}
}

// A refetch keeps a long worker quote's "Read the rest" fold as the user
// left it, on a lone card and on one item of a lane's stack, and leaves
// the folds the user didn't open folded.
func decisionsRefetchKeepsFold(t *testing.T) {
	long := "Which way?\n\nSummary: " + strings.Repeat("word ", 100) + "\n\nOverlaps: none."
	res := decisionsVisit(t, "/", 0, false, `
document.querySelector('button[data-all="open"]').click();
document.querySelectorAll("main details.item").forEach(function (d) { d.open = true; });
function more() { return Array.from(document.querySelectorAll("main details.more")); }
function where(d) { var item = d.closest("details.item"); return item ? "item" : "card"; }
var all = more(), lone = all.find(function (d) { return where(d) === "card"; }),
  item = all.find(function (d) { return where(d) === "item"; });
lone.querySelector("summary").click();
item.querySelector("summary").click();
var sw = swapped(); await step("bump"); await sw; await wait(100);
done({ folds: more().length, swapped: more().indexOf(lone) < 0,
  open: more().filter(function (d) { return d.open; }).map(where).sort().join(" ") });
`, func(s *Snapshot) {
		// The demo's l2bfefd lane is a two-item stack, and l1b7c35's dead
		// event a lone card. Each gets the long quote, l2bfefd on both its
		// items, so a fold the user left shut has to stay shut. A card with
		// the Captain-style form shows a one-line ask instead, so these are
		// cards that keep the Decisions form.
		seen := map[string]int{}
		for i := range s.Decisions {
			d := &s.Decisions[i]
			if d.Lane == "l2bfefd" || d.Lane == "l1b7c35" && d.Kind == supervisor.AttnDead {
				d.Question = Text{Quote: long, Who: ByWorker}
				seen[d.Lane]++
			}
		}
		if seen["l2bfefd"] != 2 || seen["l1b7c35"] != 1 {
			t.Fatalf("the demo's cards moved: %v", seen)
		}
	})
	if fmt.Sprint(res) != "map[folds:3 open:card item swapped:true]" {
		t.Errorf("open folds after a refetch: %v", res)
	}
}

// A long worker quote on a Tidy-up card opens its "Read the rest" fold
// from inside the closed Tidy-up fold, and the bullet rows it folds read
// as text across the quote, one line each, at 1280 and on a phone. They
// once took the status dot's 9 px circle, so their words ran down it a
// letter a line.
func decisionsTidyFold(t *testing.T) {
	long := "Done: the change is on the branch.\n\nSummary: " + strings.Repeat("word ", 90) +
		"\n\n- first row\n- second row"
	for _, w := range []int{1280, 390} {
		res := decisionsVisit(t, "/", w, false, `
var tidy = document.getElementById("fold-housekeeping");
tidy.open = true;
tidy.querySelectorAll("article.card > details").forEach(function (d) { d.open = true; });
var more = Array.from(tidy.querySelectorAll("details.more"));
more.forEach(function (d) { d.querySelector("summary").click(); });
await wait(100);
var rows = more.flatMap(function (d) { return Array.from(d.querySelectorAll("ul.ql > li")); });
done({ folds: more.length, open: more.filter(function (d) { return d.open; }).length,
  rows: rows.length, bad: rows.filter(function (li) {
    var ul = li.parentElement.getBoundingClientRect(), r = li.getBoundingClientRect();
    return !li.checkVisibility() || r.width < ul.width - 1 || lines(li) !== 1;
  }).map(function (li) { return li.textContent; }) });
`, func(s *Snapshot) {
			for i := range s.Decisions {
				if d := &s.Decisions[i]; d.Group == GroupHousekeeping {
					d.Question = Text{Quote: long, Who: ByWorker}
				}
			}
		})
		// The demo's Tidy-up holds one card, the failed lane, since workers'
		// notes moved to the Memory tab.
		if fmt.Sprint(res) != "map[bad:[] folds:1 open:1 rows:2]" {
			t.Errorf("at %d px, Tidy-up's Read the rest folds: %v", w, res)
		}
	}
}

// On a phone, with one blocking card, which the server renders open, a
// refetch keeps every card the user opened. The lone card's open arrives
// with the swap and isn't the user opening it, so it folds nothing.
func decisionsPhoneRefetchLoneBlocking(t *testing.T) {
	res := decisionsVisit(t, "/", 390, false, `
var lone = document.querySelectorAll("main article.card > details[open]").length;
document.querySelector('button[data-all="open"]').click();
await wait(100);
var before = ids().filter(function (id) { return fold(id).open; }).length;
var sw = swapped(); await step("bump"); await sw; await wait(300);
done({ lone: lone, before: before, after: ids().filter(function (id) { return fold(id).open; }).length });
`, func(s *Snapshot) {
		s.Decisions = slices.DeleteFunc(s.Decisions, func(d Decision) bool {
			return d.Group == GroupBlocking && d.Kind == supervisor.AttnDead
		})
	})
	if fmt.Sprint(res) != "map[after:7 before:7 lone:1]" {
		t.Errorf("open cards on a phone, at load, after Expand all and after a refetch: %v", res)
	}
}

// With scripts off every card opens and closes as a native <details>, and
// no button is on: Expand all and Collapse all stay hidden, and the mode
// control shows the mode with its buttons off.
func decisionsScriptsOff(t *testing.T) {
	res := decisionsVisit(t, "/", 0, true, `
var buttons = Array.from(document.querySelectorAll("button")).filter(function (b) { return b.checkVisibility() && !b.disabled; }).length;
var a = ids()[2];
fold(a).querySelector("summary").click();
var opened = fold(a).open && fold(a).querySelector(".body").checkVisibility();
fold(a).querySelector("summary").click();
done({ buttons: buttons, opened: opened, closed: !fold(a).open, dashjs: !!document.querySelector('script[src="/static/dash.js"]') });
`)
	if fmt.Sprint(res) != "map[buttons:0 closed:true dashjs:false opened:true]" {
		t.Errorf("scripts off: %v", res)
	}
}

// TestScreenshots writes <tab>-<width>-<theme>.png for each tab at 1280
// and 390 px in both themes, full height, into AK_DASH_SHOTS. They're
// evidence for a PR, not assertions, so it skips unless that's set.
func TestScreenshots(t *testing.T) {
	dir := os.Getenv("AK_DASH_SHOTS")
	if dir == "" {
		t.Skip("set AK_DASH_SHOTS to a directory to write the screenshots")
	}
	for _, tab := range pages {
		for _, w := range []int{1280, 390} {
			for _, th := range themes {
				srv, ln := demoServer(t, extra(tab.Page)...)
				browse(t, srv, ln, visit{path: tab.Path, width: w, height: heights[w],
					flags: []string{"--blink-settings=preferredColorScheme=" + th.scheme},
					shot:  filepath.Join(dir, fmt.Sprintf("%s-%d-%s.png", tab.Page, w, th.name)),
					drive: `await document.fonts.ready; await wait(500); done({ h: document.documentElement.scrollHeight });`})
			}
		}
	}
	// Activity's Summary with nothing stuck: the green chip in place of
	// the stuck card.
	for _, w := range []int{1280, 390} {
		for _, th := range themes {
			srv, ln := demoServer(t, (*fixture).metricsDemo, func(f *fixture) {
				f.exec(`UPDATE lanes SET updated_at = ?`, now-3600)
			})
			browse(t, srv, ln, visit{path: "/metrics", width: w, height: heights[w],
				flags: []string{"--blink-settings=preferredColorScheme=" + th.scheme},
				shot:  filepath.Join(dir, fmt.Sprintf("metrics-calm-%d-%s.png", w, th.name)),
				drive: `await document.fonts.ready; await wait(500); done({ h: document.documentElement.scrollHeight });`})
		}
	}
	// Memory with its folds open and an Undo toast up.
	for _, w := range []int{1280, 390} {
		for _, th := range themes {
			srv, ln := demoServer(t, extra("memory")...)
			browse(t, srv, ln, visit{path: "/memory", width: w, height: heights[w],
				flags: []string{"--blink-settings=preferredColorScheme=" + th.scheme},
				shot:  filepath.Join(dir, fmt.Sprintf("memory-open-%d-%s.png", w, th.name)),
				drive: memoryShotDriver})
		}
	}
	// The Decisions cards' lane actions: a worker question's answer form,
	// and a failed lane's discard confirm step, with the buttons on.
	for _, w := range []int{1280, 390} {
		for _, th := range themes {
			srv, ln := demoServer(t)
			browse(t, srv, ln, visit{path: "/", width: w, height: heights[w],
				flags: []string{"--blink-settings=preferredColorScheme=" + th.scheme},
				shot:  filepath.Join(dir, fmt.Sprintf("decisions-acts-%d-%s.png", w, th.name)),
				drive: actShotDriver})
		}
	}
	// Decisions with a stuck reply to GitHub, its card open, and the
	// status panel open with live workers.
	for _, w := range []int{1280, 390} {
		for _, th := range themes {
			for name, drive := range map[string]string{"stuck": stuckShotDriver, "status": statusShotDriver} {
				srv, ln := demoServer(t, append(extra("decisions"), (*fixture).workers, (*fixture).stuckReply)...)
				browse(t, srv, ln, visit{path: "/", width: w, height: heights[w],
					flags: []string{"--blink-settings=preferredColorScheme=" + th.scheme},
					shot:  filepath.Join(dir, fmt.Sprintf("decisions-%s-%d-%s.png", name, w, th.name)),
					drive: drive})
			}
		}
	}
	// The decision doc cards, opened, and the plan's page with its appendix.
	for _, w := range []int{1280, 390} {
		for _, th := range themes {
			srv, ln := demoServer(t, (*fixture).docs)
			browse(t, srv, ln, visit{path: "/", width: w, height: heights[w],
				flags: []string{"--blink-settings=preferredColorScheme=" + th.scheme},
				shot:  filepath.Join(dir, fmt.Sprintf("decisions-doc-%d-%s.png", w, th.name)),
				drive: docShotDriver})
			srv, ln = demoServer(t, (*fixture).docs, func(f *fixture) { f.serveRO = true })
			browse(t, srv, ln, visit{path: "/docs/1", width: w, height: heights[w],
				flags: []string{"--blink-settings=preferredColorScheme=" + th.scheme},
				shot:  filepath.Join(dir, fmt.Sprintf("doc-%d-%s.png", w, th.name)),
				drive: `await document.fonts.ready; await wait(500); done({ h: document.documentElement.scrollHeight });`})
		}
	}
	// The header's New task form, opened with a task typed.
	for _, w := range []int{1280, 390} {
		for _, th := range themes {
			srv, ln := demoServer(t, extra("decisions")...)
			browse(t, srv, ln, visit{path: "/", width: w, height: heights[w],
				flags: []string{"--blink-settings=preferredColorScheme=" + th.scheme},
				shot:  filepath.Join(dir, fmt.Sprintf("decisions-newtask-%d-%s.png", w, th.name)),
				drive: newTaskShotDriver})
		}
	}
	// Decisions with the work chip on: its message box, then its New task
	// form, each saying the workspace it goes to.
	for _, w := range []int{1280, 390} {
		for _, th := range themes {
			for name, drive := range map[string]string{"msg": msgShotDriver, "newtask": newTaskShotDriver} {
				srv, ln := demoServer(t, append(extra("decisions"), (*fixture).workspaces)...)
				browse(t, srv, ln, visit{path: "/?workspace=work", width: w, height: heights[w],
					flags: []string{"--blink-settings=preferredColorScheme=" + th.scheme},
					shot:  filepath.Join(dir, fmt.Sprintf("decisions-ws-%s-%d-%s.png", name, w, th.name)),
					drive: drive})
			}
		}
	}
}

// stuckShotDriver waits for the stuck reply's buttons to turn on and
// opens its card and the stack around it. statusShotDriver opens the status panel.
const stuckShotDriver = `
await document.fonts.ready;
await until(function () { var b = document.querySelector('form.acts[data-effect] button[data-kind="redrive"]'); return b && !b.disabled; }, 5000);
var d = document.querySelector("form.acts[data-effect]").closest("details");
for (; d; d = d.parentElement.closest("details")) d.open = true;
await wait(300); done({ h: document.documentElement.scrollHeight });
`

const statusShotDriver = `
await document.fonts.ready;
document.getElementById("status").open = true;
await wait(500); done({ h: Math.max(document.documentElement.scrollHeight, 900) });
`

// memoryShotDriver opens every fold and puts up the toast a forget
// would. demoServer refuses writes, so the toast is drawn here.
const memoryShotDriver = `
await document.fonts.ready;
document.querySelectorAll("#main details.folded").forEach(function (d) { d.open = true; });
document.getElementById("memtoasts").innerHTML = '<div class="toast"><p>Forgot note #12.</p><button type="button" class="btn">Undo</button></div>';
await wait(500);
done({ h: document.documentElement.scrollHeight });
`

// docShotDriver folds every card but the decision docs, and opens those.
const docShotDriver = `
await document.fonts.ready;
document.querySelectorAll("main article.card > details").forEach(function (d) { d.open = d.parentNode.classList.contains("doc"); });
await wait(500);
done({ h: document.documentElement.scrollHeight });
`

// msgShotDriver opens the Message captain box.
const msgShotDriver = `
await document.fonts.ready;
document.getElementById("msgbox").open = true;
await wait(500);
done({ h: document.documentElement.scrollHeight });
`

// newTaskShotDriver opens the New task form and types a task once the
// form is on.
const newTaskShotDriver = `
await document.fonts.ready;
var tile = document.getElementById("newtask");
tile.open = true;
await until(function () { return !tile.querySelector("textarea").disabled; }, 5000);
tile.querySelector("textarea").value = "When the dashboard or chat answered a question, say which on the card's history line.";
await wait(500);
done({ h: document.documentElement.scrollHeight });
`

// actShotDriver opens the worker question's card and the failed lane's,
// with Tidy-up around it, and the failed lane's discard step, once the buttons are on.
const actShotDriver = `
await document.fonts.ready;
function form(lane) { return document.querySelector('form.acts[data-lane="' + lane + '"]'); }
await until(function () { return !form("l2d6e7f").querySelector("button").disabled; }, 5000);
["l532ed4", "l2d6e7f"].forEach(function (l) {
  for (var d = form(l).closest("details"); d; d = d.parentElement.closest("details")) d.open = true;
});
form("l2d6e7f").querySelector('button[data-ask="discard"]').click();
await wait(500);
done({ h: document.documentElement.scrollHeight });
`

// consoleLines finds a CSP refusal in a Chrome log.
func TestConsoleLines(t *testing.T) {
	log := "[1:2:1226/000000.000000:INFO:CONSOLE(0)] \"Refused to load the font 'https://x/f.woff2' because it violates the following Content Security Policy directive\", source: http://127.0.0.1:1/ (0)\n" +
		"[1:2:1226/000000.000000:WARNING:gpu_init.cc(1)] nothing to see"
	if got := consoleLines(log); len(got) != 1 || !strings.Contains(got[0], "Refused to load the font") {
		t.Errorf("console lines: %q", got)
	}
}

// faceDriver reports, with every card folded, the most text lines any
// lane card's face takes, then sideways scroll folded and with every
// <details> open.
const faceDriver = `
await document.fonts.ready;
function lines(el) {
  var cs = getComputedStyle(el);
  return Math.round(el.getBoundingClientRect().height / parseFloat(cs.lineHeight));
}
var most = 0, worst = "";
document.querySelectorAll("article.card > details > summary").forEach(function (s) {
  var n = lines(s.querySelector(".t")) + lines(s.querySelector(".s"));
  if (n > most) { most = n; worst = s.textContent.trim(); }
});
function over() { return document.documentElement.scrollWidth - innerWidth; }
var out = { faces: most, worst: worst, over: [over()] };
document.querySelectorAll("details").forEach(function (d) { d.open = true; });
out.over.push(over());
done(out);
`

// The board never scrolls sideways, folded or with every card open, at
// each width its grid steps through, and at 1280 px no card face is more
// than three lines.
func TestLanesInBrowser(t *testing.T) {
	chrome(t)
	for _, w := range []int{1280, 1000, 641, 320} {
		t.Run(fmt.Sprint(w), func(t *testing.T) {
			srv, ln := demoServer(t, (*fixture).board)
			res, console := browse(t, srv, ln, visit{path: "/lanes", drive: faceDriver, width: w, height: 900})
			if got := fmt.Sprint(res["over"]); got != "[0 0]" {
				t.Errorf("the page scrolls sideways by %s px (folded, open)", got)
			}
			if f := res["faces"].(float64); f < 2 || w == 1280 && f > 3 {
				t.Errorf("a face takes %v lines: %v", f, res["worst"])
			}
			if len(console) > 0 {
				t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
			}
		})
	}
}

// landedDriver opens a card, then has the test move the generation and
// waits for the refetch. It reports the Landed notes and their animation
// before and after, and whether the card stayed open.
const landedDriver = `
function note() {
  var n = document.querySelectorAll("#landed");
  return { n: n.length, anim: n.length ? getComputedStyle(n[0]).animationName : "", running: n.length ? n[0].getAnimations({ subtree: true }).length : 0,
    seen: n.length ? n[0].classList.contains("seen") : false };
}
var before = note();
await until(function () { return document.getElementById("stream-w").textContent === "Live"; }, 5000);
document.querySelector("#l3e7c02 > details").open = true;
var sw = swapped(); await step("bump"); await sw;
done({ before: before, after: note(), open: document.querySelector("#l3e7c02 > details").open
});
`

// The Landed note pops once on load. A refetch that still names the same
// lane brings it back marked seen, with nothing to replay, and keeps the
// card the user opened open. With reduced motion it never animates.
func TestLandedInBrowser(t *testing.T) {
	chrome(t)
	for _, reduced := range []bool{false, true} {
		t.Run(fmt.Sprint("reduced motion ", reduced), func(t *testing.T) {
			srv, ln := demoServer(t, (*fixture).board)
			v := visit{path: "/lanes", drive: landedDriver, steps: map[string]func(){"bump": func() {
				srv.mu.Lock()
				srv.bump()
				srv.mu.Unlock()
			}}}
			if reduced {
				v.flags = []string{"--force-prefers-reduced-motion"}
			}
			res, console := browse(t, srv, ln, v)
			before, after := res["before"].(map[string]any), res["after"].(map[string]any)
			wantAnim := "pop"
			if reduced {
				wantAnim = "none"
			}
			if before["n"] != 1.0 || before["anim"] != wantAnim || before["seen"] != false {
				t.Errorf("on load the note is %v, want one with animation %s", before, wantAnim)
			}
			if after["n"] != 1.0 || after["anim"] != "none" || after["running"] != 0.0 || after["seen"] != true {
				t.Errorf("after a refetch the note is %v, want one, seen, with no animation", after)
			}
			if res["open"] != true {
				t.Error("a refetch closed the card the user opened")
			}
			if len(console) > 0 {
				t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
			}
		})
	}
}
