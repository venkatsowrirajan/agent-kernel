package dash

import (
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// newTaskRig is an actRig whose New task form submits through
// supervisor.SubmitDash, with two registered repos, app and web.
func newTaskRig(t *testing.T, guards bool) *actRig {
	t.Helper()
	r := newActRig(t, guards)
	for _, name := range []string{"app", "web"} {
		if err := store.InsertRepo(r.f.s.DB, &store.Repo{Name: name, Path: t.TempDir() + "/" + name, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	r.srv.cfg.Submit = func(nonce string, c supervisor.Command) (string, int64, error) {
		r.sends++
		id, ev, _, err := supervisor.SubmitDash(r.f.s, now, "", nonce, c)
		return id, ev, err
	}
	return r
}

// captain refreshes the snapshot, as Run would, and renders the Captain tab.
func (r *actRig) captain() string {
	r.t.Helper()
	r.srv.refresh(r.t.Context(), true)
	return r.page("/")
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (r *actRig) submit(nonce string, task ...string) *http.Response {
	r.t.Helper()
	v := url.Values{"repo": {"app"}, "kind": {"report"}, "nonce": {nonce}, "task": {"look into the flaky test"}}
	for i := 0; i+1 < len(task); i += 2 {
		v.Set(task[i], task[i+1])
	}
	return r.do(req{method: "POST", path: "/tasks/new", form: v}).Result()
}

// The tile offers the registered repos, and a double submit makes one
// event, recorded as the dashboard's, which the page shows as the lane it
// queued.
func TestNewTaskSubmitsOnce(t *testing.T) {
	r := newTaskRig(t, true)
	page := r.captain()
	for _, want := range []string{`<details class="newtask" id="newtask">`, `data-post="/tasks/new"`,
		`<select name="repo" disabled><option value="app">app</option><option value="web">web</option></select>`, `data-kind="task"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("no %s in:\n%s", want, page)
		}
	}
	if i := strings.Index(page, `id="newtask"`); i < 0 || i > strings.Index(page, `<p class="hello">`) {
		t.Error("New task isn't in the page header")
	}
	var loc string
	for i := range 2 {
		resp := r.submit(nonce)
		if resp.StatusCode != http.StatusSeeOther || i > 0 && resp.Header.Get("Location") != loc {
			t.Fatalf("submit %d: %d %s", i, resp.StatusCode, resp.Header.Get("Location"))
		}
		loc = resp.Header.Get("Location")
	}
	es := r.events()
	if len(es) != 1 || loc != "/events/"+strconv.FormatInt(es[0].ID, 10) {
		t.Fatalf("events %+v, location %q", es, loc)
	}
	e := es[0]
	if e.Source != supervisor.SourceDash || e.Type != "captain.submit" || e.DedupKey != "dash:submit::"+nonce ||
		!strings.Contains(string(e.Payload), `"kind":"report"`) || !strings.Contains(string(e.Payload), "flaky test") {
		t.Fatalf("event %+v %s", e, e.Payload)
	}
	r.f.exec(`UPDATE events SET status = 'done', result = ? WHERE id = ?`, "lane "+e.LaneID+" queued", e.ID)
	if ev := r.page(loc); !strings.Contains(ev, `data-state="applied"`) || !strings.Contains(ev, "queued lane "+e.LaneID) {
		t.Errorf("event page: %s", ev)
	}
	if page := r.captain(); !strings.Contains(page, "Started lane "+e.LaneID) {
		t.Errorf("Recent from here has no submit:\n%s", page)
	}
}

// The kernel's refusals reach the page in its words, and nothing is queued.
func TestNewTaskRefusals(t *testing.T) {
	r := newTaskRig(t, true)
	r.captain()
	for _, c := range []struct {
		form []string
		want string
	}{
		{[]string{"task", "use ghp_" + strings.Repeat("a1B2", 9)}, "Not submitted: the task looks like it holds a secret"},
		{[]string{"repo", "nope"}, "no repo named nope"},
		{[]string{"kind", "chat"}, `unknown kind "chat"`},
		{[]string{"task", " "}, "Not submitted: empty task"},
		{[]string{"nonce", "short"}, "nonce of 16 to 64"},
	} {
		resp := r.submit(nonce, c.form...)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusConflict || !strings.Contains(body, c.want) {
			t.Errorf("%v: %d %s", c.form, resp.StatusCode, body)
		}
	}
	if es := r.events(); len(es) != 0 {
		t.Fatalf("queued %+v", es)
	}
}

// The form is off, and the POST refused, while the leader doesn't check
// the dashboard's guards. Without Config.Submit there's no tile.
func TestNewTaskOff(t *testing.T) {
	r := newTaskRig(t, false)
	if page := r.captain(); !strings.Contains(page, `data-act="off"`) {
		t.Fatal("form on without guards")
	}
	resp := r.submit(nonce)
	if body := readBody(t, resp); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "the New task form is off") ||
		r.sends != 0 {
		t.Fatalf("%d %s, %d sends", resp.StatusCode, body, r.sends)
	}
	r.f.guards()
	r.srv.cfg.Submit = nil
	if page := r.captain(); strings.Contains(page, "newtask") {
		t.Fatal("a tile with no Submit")
	}
	if resp := r.submit(nonce); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("no Submit: %d", resp.StatusCode)
	}
}

// With no repo registered, the tile says how to add one.
func TestNewTaskNoRepo(t *testing.T) {
	r := newTaskRig(t, true)
	for _, name := range []string{"app", "web"} {
		if err := store.DeleteRepo(r.f.s.DB, name); err != nil {
			t.Fatal(err)
		}
	}
	if page := r.captain(); !strings.Contains(page, "No repo is registered yet") || strings.Contains(page, "/tasks/new") {
		t.Fatalf("page:\n%s", page)
	}
}

// A retried submit whose first try queued finds its event before any
// refusal: the form going off, or a check that now fails, such as the repo
// gone from the registry. When ak dash can't check, the reply isn't a
// refusal, so the page keeps the nonce.
func TestNewTaskRetryFindsEvent(t *testing.T) {
	r := newTaskRig(t, true)
	r.captain()
	first := r.submit(nonce)
	if first.StatusCode != http.StatusSeeOther {
		t.Fatalf("first try: %d", first.StatusCode)
	}
	r.f.exec(`DELETE FROM meta WHERE key = ?`, store.DashGuardsMeta)
	if err := store.DeleteRepo(r.f.s.DB, "app"); err != nil {
		t.Fatal(err)
	}
	if page := r.captain(); !strings.Contains(page, `data-act="off"`) {
		t.Fatal("form still on")
	}
	again := r.submit(nonce)
	if again.StatusCode != http.StatusSeeOther || again.Header.Get("Location") != first.Header.Get("Location") {
		t.Fatalf("retry: %d to %q, want 303 to %q", again.StatusCode, again.Header.Get("Location"),
			first.Header.Get("Location"))
	}
	if resp := r.submit(nonce + "x"); resp.StatusCode != http.StatusConflict {
		t.Fatalf("new submit: %d", resp.StatusCode)
	}
	r.f.guards()
	r.captain()
	if resp := r.submit(nonce, "repo", "web"); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != first.Header.Get("Location") {
		t.Fatalf("retry with the checks passing: %d", resp.StatusCode)
	}
	r.srv.readFailed(t.Context(), errors.New("disk on fire"))
	r.srv.cfg.Write = func(func(*sql.Tx) error) error { return errors.New("locked") }
	if resp := r.submit(nonce); resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("unchecked retry: %d, want 500", resp.StatusCode)
	}
	if es := r.events(); len(es) != 1 || r.sends != 1 {
		t.Fatalf("%d sends, events %+v", r.sends, es)
	}
}
