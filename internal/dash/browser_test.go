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
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// visit is one headless Chrome run of a page.
type visit struct {
	path     string            // the page to open
	drive    string            // the driver's body, run after the page's own scripts
	steps    map[string]func() // what the driver can ask the test to do
	flags    []string          // more Chrome flags: window size, colour scheme, motion
	noScript bool              // serve the page without dash.js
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
// to v.path gets the driver's script tag, and without dash.js when
// v.noScript.
func serve(t *testing.T, srv *Server, ln net.Listener, v visit, results chan<- map[string]any) {
	t.Helper()
	secret, _ := json.Marshal(srv.action)
	script := "(async function () {\nvar SECRET = " + string(secret) + ";\n" + driverLib +
		"try {\n" + v.drive + "\n} catch (e) { done({ error: String(e) }); }\n})();"
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(&http.Cookie{Name: srv.CookieName(), Value: srv.cookie})
		switch {
		case r.URL.Path == "/zz/drive.js":
			w.Header().Set("Content-Type", "text/javascript")
			io.WriteString(w, script)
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
		case r.URL.Path == strings.SplitN(v.path, "?", 2)[0] && r.Header.Get("Sec-Fetch-Mode") == "navigate":
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, r)
			for k, vs := range rec.Header() {
				w.Header()[k] = vs
			}
			w.WriteHeader(rec.Code)
			page := rec.Body.String()
			if v.noScript {
				page = strings.Replace(page, `<script src="/static/dash.js" defer></script>`, "", 1)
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

// browse runs v in headless Chrome against srv, which must have been made
// for ln, does each step the driver asks for, and returns what it reported
// and every console line Chrome logged.
func browse(t *testing.T, srv *Server, ln net.Listener, v visit) (map[string]any, []string) {
	t.Helper()
	bin := chrome(t)
	results := make(chan map[string]any, 1)
	serve(t, srv, ln, v, results)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var stderr strings.Builder
	args := append([]string{"--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run", "--hide-scrollbars",
		"--enable-logging=stderr", "--v=0", "--remote-debugging-port=0", "--user-data-dir=" + t.TempDir()}, v.flags...)
	cmd := exec.CommandContext(ctx, bin, append(args, "http://"+ln.Addr().String()+v.path)...)
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	select {
	case res = <-results:
	case <-time.After(60 * time.Second):
	}
	cmd.Process.Kill()
	cmd.Wait()
	if res == nil {
		t.Fatalf("the driver never reported; chrome said:\n%s", stderr.String())
	}
	if res["error"] != nil {
		t.Fatalf("the driver failed: %v", res["error"])
	}
	return res, consoleLines(stderr.String())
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

// demoServer serves the demo fixture's snapshot, with a supervisor, from a
// Server listening on a free port.
func demoServer(t *testing.T) (*Server, net.Listener) {
	t.Helper()
	f := newFixture(t)
	f.demo()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	srv, ln := listen(t, Config{Leader: func() bool { return true }, Now: func() time.Time { return time.Unix(now, 0) }})
	srv.Poll()
	srv.live.snap = snap
	return srv, ln
}

// themes are Chrome's preferredColorScheme values and the page background
// each must compute to.
var themes = []struct{ name, scheme, bg string }{
	{"light", "1", "rgb(246, 245, 251)"},
	{"dark", "0", "rgb(15, 14, 22)"},
}

var heights = map[int]int{1280: 900, 390: 844, 320: 640}

// layoutDriver reports what TestPagesInBrowser checks: the background,
// the fonts, sideways scroll with everything folded and then with every
// <details> and card open, tap targets under 44 px, any theme control, and
// the live dot's animation.
const layoutDriver = `
var out = {};
await document.fonts.ready;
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
// background, both self-hosted fonts loaded, no sideways scroll folded or
// open, 44 px tap targets on a phone, no theme control, a pulsing dot, and
// nothing in Chrome's console (no CSP violation, no script error).
func TestPagesInBrowser(t *testing.T) {
	chrome(t)
	sem := make(chan struct{}, 4)
	for _, tab := range tabs {
		for _, w := range []int{1280, 390, 320} {
			for _, th := range themes {
				t.Run(fmt.Sprintf("%s-%d-%s", tab.Page, w, th.name), func(t *testing.T) {
					t.Parallel()
					sem <- struct{}{}
					defer func() { <-sem }()
					srv, ln := demoServer(t)
					res, console := browse(t, srv, ln, visit{path: tab.Path, drive: layoutDriver,
						flags: []string{fmt.Sprintf("--window-size=%d,%d", w, heights[w]), "--blink-settings=preferredColorScheme=" + th.scheme}})
					if res["width"] != float64(w) {
						t.Fatalf("the window is %v px wide, want %d", res["width"], w)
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
		!strings.Contains(text, "Not live · updated 0s ago") || !strings.Contains(text, "Supervisor · last tick unknown") {
		t.Errorf("the dot panel without dash.js: %v", res)
	}
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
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
	bin := chrome(t)
	for _, tab := range tabs {
		for _, w := range []int{1280, 390} {
			for _, th := range themes {
				scheme := "--blink-settings=preferredColorScheme=" + th.scheme
				srv, ln := demoServer(t)
				res, _ := browse(t, srv, ln, visit{path: tab.Path, flags: []string{fmt.Sprintf("--window-size=%d,%d", w, heights[w]), scheme},
					drive: `await document.fonts.ready; await wait(500); done({ h: document.documentElement.scrollHeight });`})
				h := int(res["h"].(float64))
				srv, ln = demoServer(t)
				serve(t, srv, ln, visit{path: tab.Path}, nil)
				out := filepath.Join(dir, fmt.Sprintf("%s-%d-%s.png", tab.Page, w, th.name))
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				cmd := exec.CommandContext(ctx, bin, "--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run",
					"--hide-scrollbars", "--user-data-dir="+t.TempDir(), fmt.Sprintf("--window-size=%d,%d", w, h), scheme,
					"--virtual-time-budget=3000", "--screenshot="+out, "http://"+ln.Addr().String()+tab.Path)
				msg, err := cmd.CombinedOutput()
				cancel()
				if _, serr := os.Stat(out); err != nil || serr != nil {
					t.Fatalf("%s: %v\n%s", out, err, msg)
				}
			}
		}
	}
}

// consoleLines finds a CSP refusal in a Chrome log.
func TestConsoleLines(t *testing.T) {
	log := "[1:2:1226/000000.000000:INFO:CONSOLE(0)] \"Refused to load the font 'https://x/f.woff2' because it violates the following Content Security Policy directive\", source: http://127.0.0.1:1/ (0)\n" +
		"[1:2:1226/000000.000000:WARNING:gpu_init.cc(1)] nothing to see"
	if got := consoleLines(log); len(got) != 1 || !strings.Contains(got[0], "Refused to load the font") {
		t.Errorf("console lines: %q", got)
	}
}
