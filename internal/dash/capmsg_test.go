package dash

import (
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// msgRig is a memRig with a supervisor and a captain session.
func msgRig(t *testing.T) (*memRig, int64) {
	t.Helper()
	m := newMemRig(t)
	m.leader.Store(true)
	m.srv.Poll()
	cs := store.CaptainSession{Harness: "claude-code", SessionID: "s1", Cwd: "/w", PID: 1}
	if err := store.TouchCaptainSession(m.w.DB, cs, m.now()-120); err != nil {
		t.Fatal(err)
	}
	row, err := store.CaptainSessionRow(m.w.DB, cs)
	if err != nil {
		t.Fatal(err)
	}
	return m, row
}

func (m *memRig) capPage() string {
	m.t.Helper()
	m.srv.refresh(m.t.Context(), true)
	if err := m.srv.live.err; err != nil {
		m.t.Fatal(err)
	}
	return m.page("/")
}

func (m *memRig) send(text string) (int, string) {
	m.t.Helper()
	w := m.do(req{method: "POST", path: "/captain/message", form: url.Values{"text": {text}}})
	return w.Code, w.Body.String()
}

func (m *memRig) messages() []store.CaptainMessage {
	m.t.Helper()
	msgs, err := store.RecentCaptainMessages(m.w.DB, 50)
	if err != nil {
		m.t.Fatal(err)
	}
	return msgs
}

// The connection line says "Captain connected" only while a captain
// session has a watch whose process runs and whose deadline hasn't passed.
func TestCaptainConnectionLine(t *testing.T) {
	m, row := msgRig(t)
	line := func(want string) {
		t.Helper()
		page := m.capPage()
		i := strings.Index(page, `<p class="meta" id="caplink"`)
		if i < 0 {
			t.Fatalf("no connection line:\n%s", page)
		}
		if got := page[i : i+strings.Index(page[i:], "</p>")]; !strings.Contains(got, want) {
			t.Errorf("connection line %q, want %q", got, want)
		}
	}
	line(`data-link="off"><span class="dot off"></span>No captain connected · last seen <span class="age" data-at="99880">2m</span> ago`)

	pid := os.Getpid()
	live := store.CaptainWatch{Session: row, PID: pid, PIDStart: proc.StartTime(pid), Started: m.now(), Deadline: m.now() + 60}
	if err := store.StartWatch(m.w.DB, live); err != nil {
		t.Fatal(err)
	}
	line(`data-link="on"><span class="dot pulse"></span>Captain connected`)
	if page := m.capPage(); !strings.Contains(page, "The captain's watch wakes on it") {
		t.Error("the box doesn't say the watch will wake")
	}

	m.clock = m.clock.Add(61e9) // past the deadline
	line("No captain connected")
	m.clock = m.clock.Add(-61e9)

	if err := store.EndWatch(m.w.DB, live); err != nil {
		t.Fatal(err)
	}
	dead := live
	dead.PIDStart = "not " + live.PIDStart // the pid was reused by another process
	if err := store.StartWatch(m.w.DB, dead); err != nil {
		t.Fatal(err)
	}
	line("No captain connected")

	if err := store.StartWatch(m.w.DB, live); err != nil {
		t.Fatal(err)
	}
	m.leader.Store(false)
	m.srv.Poll()
	line(`data-link="none"><span class="dot warn"></span>No supervisor running`)
	if page := m.capPage(); !strings.Contains(page, "It waits until a supervisor runs and a captain watches.") {
		t.Error("with no supervisor the box doesn't say the message waits")
	}
}

// A message is saved as sent, waits with no captain, and shows the reply
// quoted and labelled as the captain's once it comes. Hostile text in
// either stays escaped, and the reply stays inside its quote.
func TestCaptainMessages(t *testing.T) {
	m, _ := msgRig(t)
	if page := m.capPage(); !strings.Contains(page, `<form class="msgform" hidden>`) ||
		!strings.Contains(page, "No captain connected, so it waits until one watches.") ||
		strings.Contains(page, `<ol class="msgs">`) {
		t.Fatalf("the empty box:\n%s", page)
	}
	hostile := `<script>alert(1)</script> & "quotes"`
	if code, body := m.send("  " + hostile + "\n"); code != http.StatusOK || body != "Sent." {
		t.Fatalf("send: %d %q", code, body)
	}
	msgs := m.messages()
	if len(msgs) != 1 || msgs[0].Text != hostile || msgs[0].CreatedAt != m.now() {
		t.Fatalf("saved %+v", msgs)
	}
	page := m.capPage()
	for _, want := range []string{
		`<li id="msg-1" class="waiting">`,
		`<p class="said">&lt;script&gt;alert(1)&lt;/script&gt; &amp; &#34;quotes&#34;</p>`,
		`<p class="small pending">Waiting for the captain.</p>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the waiting message lacks %q", want)
		}
	}
	reply := "Done.\n</blockquote><button>Merge</button>\x1b[31m"
	if err := store.ReplyCaptainMessage(m.w.DB, msgs[0].ID, reply, m.now()); err != nil {
		t.Fatal(err)
	}
	page = m.capPage()
	want := `<blockquote class="untrusted reply prose" data-who="the captain"><p>Done.<br>` +
		`&lt;/blockquote&gt;&lt;button&gt;Merge&lt;/button&gt;␛[31m</p></blockquote>`
	if !strings.Contains(page, want) || strings.Contains(page, "<button>Merge") || strings.Contains(page, "<script>alert") {
		t.Errorf("the reply isn't quoted and escaped:\n%s", page)
	}
	if !strings.Contains(page, `<li id="msg-1" class="replied">`) || strings.Contains(page, "Waiting for the captain.") {
		t.Error("the replied message still waits")
	}
	// The message box shows it, so Decisions doesn't.
	for _, d := range m.srv.live.snap.Decisions {
		if d.Kind == supervisor.AttnDashMessage {
			t.Errorf("Decisions has a card for the message: %+v", d)
		}
	}
}

// Clear hides the answered messages the view lists and keeps the one still
// waiting, and the kernel keeps every row. A workspace's Clear leaves
// another workspace's messages listed.
func TestClearCaptainMessages(t *testing.T) {
	m, _ := msgRig(t)
	add := func(text string, ws int64, reply bool) int64 {
		t.Helper()
		id, err := store.AddCaptainMessageIn(m.w.DB, text, ws, m.now()-60)
		if err == nil && reply {
			err = store.ReplyCaptainMessage(m.w.DB, id, "ok", m.now())
		}
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	infra := &store.Workspace{Name: "infra", CreatedAt: m.now()}
	if err := store.AddWorkspace(m.w.DB, t.TempDir(), infra); err != nil {
		t.Fatal(err)
	}
	add("answered everywhere", store.NoWorkspace, true)
	add("answered in infra", infra.ID, true)
	waiting := add("still waiting", store.NoWorkspace, false)
	late := add("answered after the page rendered", store.NoWorkspace, false)
	// shown is the ids the page's Clear button carries.
	shown := func() string {
		t.Helper()
		page := m.capPage()
		_, rest, ok := strings.Cut(page, `class="btn msgclear" data-ids="`)
		if !ok {
			return ""
		}
		ids, _, _ := strings.Cut(rest, `"`)
		return ids
	}
	ids := shown()
	if ids != "2,1" {
		t.Fatalf("Clear carries ids %q, want the two answered ones, 2,1", ids)
	}
	// The captain replies after the page rendered, before the user clicks
	// Clear: the page never showed that reply, so it stays.
	if err := store.ReplyCaptainMessage(m.w.DB, late, "came late", m.now()); err != nil {
		t.Fatal(err)
	}
	clear := func(form url.Values) (int, string) {
		w := m.do(req{method: "POST", path: "/captain/clear", form: form})
		return w.Code, w.Body.String()
	}
	if code, body := clear(url.Values{"ids": {ids}, "workspace": {"gone"}}); code != http.StatusConflict || !strings.Contains(body, "doesn't exist") {
		t.Errorf("clear in a missing workspace: %d %q", code, body)
	}
	for _, bad := range []string{"x", "1,", strings.Repeat("1,", messagesRead) + "1"} {
		if code, _ := clear(url.Values{"ids": {bad}}); code != http.StatusBadRequest {
			t.Errorf("ids %.20q: %d, want 400", bad, code)
		}
	}
	if code, body := clear(url.Values{"ids": {ids}, "workspace": {store.DefaultWorkspace}}); code != http.StatusOK || body != "Cleared." {
		t.Fatalf("clear default: %d %q", code, body)
	}
	page := m.capPage()
	for text, want := range map[string]bool{"answered everywhere": false, "answered in infra": true,
		"still waiting": true, "answered after the page rendered": true, "came late": true} {
		if strings.Contains(page, text) != want {
			t.Errorf("after clearing default, %q listed = %v, want %v", text, !want, want)
		}
	}
	if ids = shown(); ids != "4,2" {
		t.Fatalf("Clear now carries ids %q, want the late reply and infra's, 4,2", ids)
	}
	if code, body := clear(url.Values{"ids": {ids}}); code != http.StatusOK || body != "Cleared." {
		t.Fatalf("clear all: %d %q", code, body)
	}
	page = m.capPage()
	if strings.Contains(page, "answered in infra") || strings.Contains(page, "came late") || !strings.Contains(page, "still waiting") ||
		!strings.Contains(page, "Waiting for the captain.") || strings.Contains(page, ">Clear</button>") {
		t.Errorf("after clearing all, the waiting message or the Clear button is wrong:\n%s", page)
	}
	if code, body := clear(url.Values{"ids": {strconv.FormatInt(waiting, 10)}}); code != http.StatusOK || body != "Nothing answered to clear." {
		t.Errorf("clear the waiting one: %d %q", code, body)
	}
	if open, err := store.OpenCaptainMessages(m.w.DB); err != nil || len(open) != 1 || open[0].ID != waiting {
		t.Errorf("open messages %+v, %v; the waiting one must stay open", open, err)
	}
	if n := len(m.messages()); n != 4 {
		t.Errorf("%d rows kept, want 4", n)
	}
	m.srv.cfg.Write = nil
	if code, _ := clear(nil); code != http.StatusServiceUnavailable {
		t.Errorf("a read-only dash: %d, want 503", code)
	}
}

// A message that is empty, too long or looks like it holds a secret is
// refused with the reason, and nothing is saved. A page that can't write,
// or a request without the secret or from another origin, saves nothing.
func TestCaptainMessageRefused(t *testing.T) {
	m, _ := msgRig(t)
	for _, tc := range []struct{ name, text, want string }{
		{"empty", " \n ", "Not sent: empty message"},
		{"secret", "use ghp_" + strings.Repeat("a", 36), "Not sent: the text looks like it holds a secret"},
		{"long", strings.Repeat("x", MaxMessage+1), "keep it under 4000"},
	} {
		if code, body := m.send(tc.text); code != http.StatusConflict || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %q, want 409 %q", tc.name, code, body, tc.want)
		}
	}
	for _, q := range []req{
		{name: "no secret", secret: "-"},
		{name: "other origin", origin: "http://evil.example"},
		{name: "no cookie", cookie: "-"},
	} {
		q.method, q.path, q.form = "POST", "/captain/message", url.Values{"text": {"hi"}}
		if w := m.do(q); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", q.name, w.Code)
		}
	}
	m.srv.cfg.Write = nil
	if code, _ := m.send("hi"); code != http.StatusServiceUnavailable {
		t.Errorf("a read-only dash: %d, want 503", code)
	}
	if page := m.capPage(); !strings.Contains(page, "This ak dash can't send messages.") ||
		strings.Contains(page, `<form class="msgform"`) {
		t.Error("a read-only dash shows the form")
	}
	if msgs := m.messages(); len(msgs) != 0 {
		t.Fatalf("saved %+v", msgs)
	}
}

// A watch whose process dies changes nothing in ak.db, so only the message
// box's part of the snapshot differs. The slow refresh must still move the
// generation, or open pages keep saying "Captain connected".
func TestCaptainWatchDeathMovesGen(t *testing.T) {
	m, row := msgRig(t)
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	pid := cmd.Process.Pid
	w := store.CaptainWatch{Session: row, PID: pid, PIDStart: proc.StartTime(pid), Started: m.now(), Deadline: m.now() + 600}
	if err := store.StartWatch(m.w.DB, w); err != nil {
		t.Fatal(err)
	}
	m.srv.refresh(t.Context(), true)
	if len(m.srv.live.snap.Msg.Watches) == 0 {
		t.Fatal("the live watch isn't seen")
	}
	before := m.srv.live.gen
	cmd.Process.Kill()
	cmd.Wait()
	m.srv.refresh(t.Context(), true)
	if len(m.srv.live.snap.Msg.Watches) > 0 || m.srv.live.gen == before {
		t.Fatalf("after the watch died: watching %v, gen %d (was %d)", len(m.srv.live.snap.Msg.Watches) > 0, m.srv.live.gen, before)
	}
}
