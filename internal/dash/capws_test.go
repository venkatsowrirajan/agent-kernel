package dash

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// addWorkspaces adds the named workspaces to db and returns their ids.
func addWorkspaces(t *testing.T, db store.Q, names ...string) map[string]int64 {
	t.Helper()
	ids := map[string]int64{}
	home := t.TempDir()
	for _, name := range names {
		w := &store.Workspace{Name: name, CreatedAt: now}
		if err := store.AddWorkspace(db, home, w); err != nil {
			t.Fatal(err)
		}
		ids[name] = w.ID
	}
	return ids
}

// caplink is the page's connection line.
func caplink(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `<p class="meta" id="caplink"`)
	if i < 0 {
		t.Fatalf("no connection line:\n%s", page)
	}
	return page[i : i+strings.Index(page[i:], "</p>")]
}

// With the workspace filter on, the message box lists only that
// workspace's messages and those sent with no filter, a message sent from
// it is stamped with the workspace, and the connection line counts only
// the watches of captains that hear it: bound to that workspace or to none.
func TestWorkspaceMessages(t *testing.T) {
	m, _ := msgRig(t) // session s1, unbound, with no watch
	ids := addWorkspaces(t, m.w.DB, "work", "oss")
	pid := os.Getpid()
	watch := func(sid string, ws int64) {
		t.Helper()
		cs := store.CaptainSession{Harness: "claude-code", SessionID: sid, Cwd: "/w", PID: pid, PIDStart: proc.StartTime(pid)}
		if h, err := store.BindCaptainSession(m.w.DB, cs, ws, m.now(), func(int, string) bool { return true }); err != nil || h != nil {
			t.Fatalf("bind %s: %v, held by %v", sid, err, h)
		}
		row, err := store.CaptainSessionRow(m.w.DB, cs)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.StartWatch(m.w.DB, store.CaptainWatch{Session: row, PID: pid, PIDStart: proc.StartTime(pid),
			Started: m.now(), Deadline: m.now() + 600}); err != nil {
			t.Fatal(err)
		}
	}
	watch("oss-captain", ids["oss"])
	m.capPage()
	for path, want := range map[string]string{
		"/":                   "Captain connected",
		"/?workspace=oss":     "Captain connected",
		"/?workspace=work":    "No captain connected · last seen",
		"/?workspace=default": "No captain connected · last seen",
	} {
		if got := caplink(t, m.page(path)); !strings.Contains(got, want) {
			t.Errorf("%s: connection line %q, want %q", path, got, want)
		}
	}

	send := func(ws, text string) *http.Response {
		t.Helper()
		return m.do(req{method: "POST", path: "/captain/message", form: url.Values{"text": {text}, "workspace": {ws}}}).Result()
	}
	for ws, text := range map[string]string{"": "to everyone", "work": "to work", "default": "to default"} {
		if resp := send(ws, text); resp.StatusCode != http.StatusOK {
			t.Fatalf("send %q: %d %s", text, resp.StatusCode, readBody(t, resp))
		}
	}
	stamps := map[string]int64{}
	for _, msg := range m.messages() {
		stamps[msg.Text] = msg.WorkspaceID
	}
	if want := map[string]int64{"to everyone": store.NoWorkspace, "to work": ids["work"], "to default": 0}; len(stamps) != 3 ||
		stamps["to everyone"] != want["to everyone"] || stamps["to work"] != want["to work"] || stamps["to default"] != 0 {
		t.Fatalf("stamps = %v, want %v", stamps, want)
	}
	if resp := send("nope", "lost"); resp.StatusCode != http.StatusConflict ||
		!strings.Contains(readBody(t, resp), "workspace nope doesn't exist") {
		t.Errorf("a message to no workspace: %d", resp.StatusCode)
	}

	m.capPage()
	for path, want := range map[string][]string{
		"/":                   {"to everyone", "to work", "to default"},
		"/?workspace=work":    {"to everyone", "to work"},
		"/?workspace=oss":     {"to everyone"},
		"/?workspace=default": {"to everyone", "to default"},
	} {
		page := m.page(path)
		got := []string{}
		for _, text := range []string{"to everyone", "to work", "to default"} {
			if strings.Contains(page, `<p class="said">`+text+`</p>`) {
				got = append(got, text)
			}
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s lists %v, want %v", path, got, want)
		}
	}
	if page := m.page("/?workspace=work"); !strings.Contains(page, `data-workspace="work"`) ||
		!strings.Contains(page, "It goes only to the captain of workspace work") {
		t.Error("work's page doesn't say where a message goes")
	}

	watch("work-captain", ids["work"])
	m.capPage()
	if got := caplink(t, m.page("/?workspace=work")); !strings.Contains(got, "Captain connected") {
		t.Errorf("with work's captain watching: %q", got)
	}
}

// With no named workspace, the page carries no workspace field anywhere,
// so it renders as it did before the filter took a workspace.
func TestWorkspaceNoneOnDecisions(t *testing.T) {
	r := newTaskRig(t, true)
	for _, path := range []string{"/", "/?workspace=work"} {
		page := r.captain()
		if path != "/" {
			page = r.page(path)
		}
		for _, no := range []string{"data-workspace", `name="workspace"`, "in workspace", "captain of workspace"} {
			if strings.Contains(page, no) {
				t.Errorf("%s has %q", path, no)
			}
		}
	}
}

// A New task from a workspace's page goes in that workspace, over the
// repo's home, and the form says so.
func TestWorkspaceNewTask(t *testing.T) {
	r := newTaskRig(t, true)
	ids := addWorkspaces(t, r.f.s.DB, "work")
	r.captain()
	page := r.page("/?workspace=work")
	if !strings.Contains(page, `<input type="hidden" name="workspace" value="work"><p class="small">It goes in workspace work.</p>`) {
		t.Fatalf("work's New task form doesn't take work:\n%s", page)
	}
	if strings.Contains(r.page("/"), `name="workspace"`) {
		t.Error("the unfiltered form takes a workspace")
	}
	resp := r.submit(nonce, "workspace", "work")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("submit: %d %s", resp.StatusCode, readBody(t, resp))
	}
	es := r.events()
	if len(es) != 1 || !strings.Contains(string(es[0].Payload), `"workspace_id":`+itoa(ids["work"])) {
		t.Fatalf("events %+v", es)
	}
	if resp := r.submit(strings.Repeat("9", 20), "workspace", "nope"); resp.StatusCode != http.StatusConflict {
		t.Errorf("a task for no workspace: %d", resp.StatusCode)
	}
}

// The mode control on a workspace's page shows and sets that workspace's
// mode alone. The unfiltered page shows default's and sets every one.
func TestWorkspaceMode(t *testing.T) {
	r := newModeRig(t)
	ids := addWorkspaces(t, r.f.s.DB, "work", "oss")
	if w := r.set("mode", "quiet", "workspace", "work"); w.Code != http.StatusOK {
		t.Fatalf("quiet in work: %d %s", w.Code, w.Body)
	}
	for ws, want := range map[int64]string{0: store.Present, ids["work"]: store.Quiet, ids["oss"]: store.Present} {
		if p, err := store.GetPresence(r.f.s.DB, ws); err != nil || p.Mode != want {
			t.Errorf("workspace %d: %q, %v; want %q", ws, p.Mode, err, want)
		}
	}
	pressed := func(page string) string {
		i := strings.Index(page, `aria-pressed="true"`)
		if i < 0 {
			t.Fatalf("no mode pressed:\n%s", page)
		}
		return page[strings.LastIndex(page[:i], `data-set="`)+10 : i-2]
	}
	r.captainPage()
	for path, want := range map[string]string{"/": "present", "/?workspace=work": "quiet", "/?workspace=oss": "present"} {
		if got := pressed(r.page(path)); got != want {
			t.Errorf("%s shows %q, want %q", path, got, want)
		}
	}
	if !strings.Contains(r.page("/?workspace=work"), `aria-label="Your mode in workspace work"`) {
		t.Error("work's control doesn't name work")
	}
	if w := r.set("mode", "quiet", "workspace", "nope"); w.Code != http.StatusConflict {
		t.Errorf("quiet in no workspace: %d", w.Code)
	}
	if w := r.set("mode", "quiet"); w.Code != http.StatusOK {
		t.Fatalf("quiet everywhere: %d %s", w.Code, w.Body)
	}
	if p, err := store.GetPresence(r.f.s.DB, ids["oss"]); err != nil || p.Mode != store.Quiet {
		t.Errorf("the unfiltered control left oss %q, %v", p.Mode, err)
	}
}

// While away everywhere, a workspace's page lists only what the captain did
// in that workspace under the words, and the unfiltered page lists all of it.
func TestWorkspaceAwayTray(t *testing.T) {
	r := newModeRig(t)
	ids := addWorkspaces(t, r.f.s.DB, "oss")
	if w := r.set("mode", "away", "words", "Retry a lane once if it failed on a flaky test."); w.Code != http.StatusOK {
		t.Fatalf("away: %d %s", w.Code, w.Body)
	}
	r.clock = now + 60
	for ws, action := range map[int64]string{0: "retried the default lane", ids["oss"]: "retried the oss lane"} {
		if err := r.f.s.Tx(func(tx *sql.Tx) error {
			return store.RecordAwayAction(tx, r.clock, store.AwayAction{Workspace: ws, Action: action, Mandate: "Retry a lane once"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	r.captainPage()
	for path, want := range map[string][]string{
		"/":                   {"retried the default lane", "retried the oss lane"},
		"/?workspace=default": {"retried the default lane"},
		"/?workspace=oss":     {"retried the oss lane"},
	} {
		page := r.page(path)
		if head := fmt.Sprintf("Handled under your words · %d", len(want)); !strings.Contains(page, head) {
			t.Errorf("%s lacks %q", path, head)
		}
		for _, action := range []string{"retried the default lane", "retried the oss lane"} {
			if got := strings.Contains(page, `data-who="the captain">`+action+`</blockquote>`); got != slices.Contains(want, action) {
				t.Errorf("%s lists %q: %v, want %v", path, action, got, !got)
			}
		}
	}
}

// TestWorkspaceCaptainInBrowser drives work's Decisions page in headless
// Chrome: the message, the Quiet button and a New task each go to work.
func TestWorkspaceCaptainInBrowser(t *testing.T) {
	chrome(t)
	r := newTaskRig(t, true)
	ids := addWorkspaces(t, r.f.s.DB, "work", "oss")
	r.srv.cfg.Write = func(f func(*sql.Tx) error) error { return r.f.s.Tx(f) }
	c := &captain.Service{S: r.f.s, Home: t.TempDir(), Clock: func() int64 { return now }}
	r.srv.cfg.SetMode = func(mode, words, back, ws string) (*captain.Brief, error) {
		_, b, err := c.SetModeBrief(mode, words, captain.AwayOptions{ExpectedReturn: back, Session: "dash", Workspace: ws})
		return b, err
	}
	srv, ln := listen(t, r.srv.cfg)
	srv.cfg.Now = func() time.Time { return time.Unix(now, 0) }
	var leader atomic.Bool
	leader.Store(true)
	srv.cfg.Leader = leader.Load
	t.Cleanup(srv.close)
	srv.Poll()
	srv.refresh(t.Context(), true)
	res, console := browse(t, srv, ln, visit{path: "/?workspace=work", drive: `
function box() { return document.querySelector("main.cap form.msgform"); }
function said() { return box().querySelector(".msgsay").textContent; }
await until(function () { return !box().hidden && !box().querySelector("button").disabled; }, 5000);
document.querySelector("#msgbox > summary").click();
box().querySelector("textarea").value = "Hold work's docs lane.";
box().querySelector("button").click();
await until(function () { return said() === "Sent."; }, 5000);
var out = { msg: said() };

var quiet = document.querySelector('.seg [data-set="quiet"]');
await until(function () { return !quiet.disabled; }, 5000);
var posted = false, fetch0 = window.fetch;
window.fetch = function (u, o) {
  var p = fetch0(u, o);
  if (u === "/mode") p.then(function () { posted = true; });
  return p;
};
quiet.click();
await until(function () { return posted; }, 5000);

function tile() { return document.getElementById("newtask"); }
function f() { return tile().querySelector("form.acts"); }
function start() { return f().querySelector('button[data-kind="task"]'); }
tile().querySelector("summary").click();
await until(function () { return !start().disabled; }, 5000);
var ta = f().querySelector("textarea");
ta.value = "Find why the upload test flakes";
ta.dispatchEvent(new Event("input", { bubbles: true }));
start().click();
await until(function () { return /Queued as event/.test(f().querySelector(".actmsg").textContent); }, 5000);
out.task = "queued";
done(out);
`})
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
	}
	if res["msg"] != "Sent." || res["task"] != "queued" {
		t.Fatalf("the page: %v", res)
	}
	msgs, err := store.RecentCaptainMessages(r.f.s.DB, 10)
	if err != nil || len(msgs) != 1 || msgs[0].WorkspaceID != ids["work"] {
		t.Errorf("messages %+v, %v; want one stamped work (%d)", msgs, err, ids["work"])
	}
	for ws, want := range map[int64]string{0: store.Present, ids["work"]: store.Quiet, ids["oss"]: store.Present} {
		if p, err := store.GetPresence(r.f.s.DB, ws); err != nil || p.Mode != want {
			t.Errorf("workspace %d: %q, %v; want %q", ws, p.Mode, err, want)
		}
	}
	if es := r.events(); len(es) != 1 || !strings.Contains(string(es[0].Payload), `"workspace_id":`+itoa(ids["work"])) {
		t.Errorf("events %+v", es)
	}
}
