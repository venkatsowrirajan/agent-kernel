package dash

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os/exec"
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
		`<option value="app" data-origin="`, `data-kind="task"`} {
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

// originRepo points repo app at a git checkout whose origin is
// github.com/acme/app, so a PR link can be checked against it.
func originRepo(t *testing.T, r *actRig) {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/app.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	r.f.exec(`UPDATE repos SET path = ?, origin = ? WHERE name = 'app'`, dir, "https://github.com/acme/app.git")
}

// submitted posts the form and returns the command it queued, or "" and
// the refusal.
func (r *actRig) submitted(form ...string) (supervisor.Command, string) {
	r.t.Helper()
	r.f.exec(`DELETE FROM events`)
	resp := r.submit(nonce, form...)
	if resp.StatusCode != http.StatusSeeOther {
		return supervisor.Command{}, readBody(r.t, resp)
	}
	es := r.events()
	if len(es) != 1 {
		r.t.Fatalf("events %+v", es)
	}
	var c supervisor.Command
	if err := json.Unmarshal(es[0].Payload, &c); err != nil {
		r.t.Fatal(err)
	}
	return c, ""
}

// The Review a PR kind submits a report lane on the PR, as submit_task
// does for a review. The task must name one PR on the repo's origin.
func TestNewTaskReviewKind(t *testing.T) {
	r := newTaskRig(t, true)
	originRepo(t, r)
	r.captain()
	link := "https://github.com/acme/app/pull/489"
	for _, c := range []struct{ task, want string }{
		{"489", "Review PR #489."},
		{"#489", "Review PR #489."},
		{link, "Review " + link},
		{"PR 489, mostly the retry loop", "PR 489, mostly the retry loop"},
		{"Look at " + link + "/files closely", "Look at " + link + "/files closely"},
	} {
		got, refused := r.submitted("kind", KindReview, "task", c.task)
		if refused != "" || got.Kind != "report" || got.PR != 489 || got.Task != c.want {
			t.Errorf("%q: %+v %s", c.task, got, refused)
		}
	}
	for task, want := range map[string]string{
		"the flaky test":                "name the one PR to review",
		"PR 489 and PR 490":             "name the one PR to review",
		"https://github.com/o/x/pull/7": "not on the repo's origin",
	} {
		if got, refused := r.submitted("kind", KindReview, "task", task); !strings.Contains(refused, want) {
			t.Errorf("%q: %+v, refusal %q", task, got, refused)
		}
	}
}

// A dev or report task that only asks for a review of one PR on the
// repo's origin goes as that review. Anything else goes as typed.
func TestNewTaskReviewDetected(t *testing.T) {
	r := newTaskRig(t, true)
	originRepo(t, r)
	r.captain()
	for _, task := range []string{"Review https://github.com/acme/app/pull/489", "review PR 489",
		"Please review PR #489.", "Review #489", "review this PR: https://github.com/acme/app/pull/489/"} {
		for _, kind := range []string{"dev", "report"} {
			got, refused := r.submitted("kind", kind, "task", task)
			if refused != "" || got.Kind != "report" || got.PR != 489 || got.Task != task {
				t.Errorf("%s %q: %+v %s", kind, task, got, refused)
			}
		}
	}
	for _, task := range []string{
		"Review PR 489 and PR 490",
		"Review https://github.com/other/app/pull/489",
		"Review PR 489 and fix what you find",
		"Fix the bug PR 489 found",
		"review the retry loop",
	} {
		got, refused := r.submitted("kind", "dev", "task", task)
		if refused != "" || got.Kind != "dev" || got.PR != 0 || got.Task != task {
			t.Errorf("%q: %+v %s", task, got, refused)
		}
	}
}
