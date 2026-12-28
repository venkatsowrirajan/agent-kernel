package dash

import (
	"database/sql"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// messages adds two messages to the captain: one it answered, and a newer
// one that waits.
func (f *fixture) messages() {
	f.t.Helper()
	id, err := store.AddCaptainMessage(f.s.DB, "Is anything blocked on me?", now-900)
	if err == nil {
		err = store.ReplyCaptainMessage(f.s.DB, id, "Only the loader migration: it failed its checks. I retried it.", now-840)
	}
	if err == nil {
		_, err = store.AddCaptainMessage(f.s.DB, "Hold the docs lane until tomorrow.", now-60)
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

// TestCaptainMessageInBrowser sends a message from Decisions' Message
// captain button in headless Chrome: the button opens the box, a refusal
// keeps the text, a draft survives a refetch with its focus and caret, a
// sent message waits, and the captain's reply shows quoted.
func TestCaptainMessageInBrowser(t *testing.T) {
	chrome(t)
	r := newActRig(t, true)
	r.srv.cfg.Write = func(f func(*sql.Tx) error) error { return r.f.s.Tx(f) }
	srv, ln := listen(t, r.srv.cfg)
	srv.cfg.Now = func() time.Time { return time.Unix(now, 0) }
	var leader atomic.Bool
	leader.Store(true)
	srv.cfg.Leader = leader.Load
	t.Cleanup(srv.close)
	srv.Poll()
	srv.refresh(t.Context(), true)
	refresh := func() {
		srv.refresh(t.Context(), true)
		srv.mu.Lock()
		srv.bump()
		srv.mu.Unlock()
	}
	reply := `On it. <img src=x onerror="alert(1)">`
	res, console := browse(t, srv, ln, visit{path: "/", steps: map[string]func(){
		"bump": refresh,
		"reply": func() {
			msgs, err := store.OpenCaptainMessages(r.f.s.DB)
			if err != nil || len(msgs) != 1 {
				t.Errorf("open messages %+v, %v", msgs, err)
				return
			}
			if err := store.ReplyCaptainMessage(r.f.s.DB, msgs[0].ID, reply, now); err != nil {
				t.Error(err)
			}
			refresh()
		},
	}, drive: `
function box() { return document.querySelector("main.cap form.msgform"); }
function said() { return box().querySelector(".msgsay").textContent; }
function send(text) { box().querySelector("textarea").value = text; box().querySelector("button").click(); }
await until(function () { return !box().hidden && !box().querySelector("button").disabled; }, 5000);
var out = { closed: !box().checkVisibility() };
document.querySelector("#msgbox > summary").click(); // the header's Message captain button
out.opened = box().checkVisibility();
out.line = document.getElementById("caplink").textContent.trim();
send("my token is ghp_" + "a".repeat(36));
await until(function () { return said().indexOf("Not sent") === 0; }, 5000);
out.refused = said();
out.kept = box().querySelector("textarea").value.indexOf("ghp_") > 0;

var t = box().querySelector("textarea");
t.focus();
t.value = "half typed";
t.dispatchEvent(new Event("input", { bubbles: true }));
t.setSelectionRange(2, 6);
t.dispatchEvent(new Event("keyup", { bubbles: true }));
var sw = swapped();
await step("bump");
await sw;
var nt = box().querySelector("textarea");
out.draft = nt.value;
out.swappedBox = nt !== t;
out.caret = (document.activeElement === nt) + " " + nt.selectionStart + "-" + nt.selectionEnd;

send("How is the docs lane doing?");
await until(function () { return said() === "Sent."; }, 5000);
out.cleared = box().querySelector("textarea").value;
sw = swapped();
await step("bump");
await sw;
var li = document.querySelector(".msgs > li");
out.waiting = li.className + " | " + li.querySelector(".said").textContent + " | " + li.querySelector(".pending").textContent;
out.saidAfter = said();

sw = swapped();
await step("reply");
await sw;
var q = document.querySelector(".msgs > li blockquote.reply");
out.reply = q ? q.dataset.who + " | " + q.textContent + " | " + q.children.length : "";
out.alerted = !!document.querySelector(".msgs img");
done(out);
`})
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
	}
	want := map[string]any{
		"closed":     true,
		"opened":     true,
		"line":       "No captain connected",
		"kept":       true,
		"draft":      "half typed",
		"swappedBox": true,
		"caret":      "true 2-6",
		"cleared":    "",
		"waiting":    "waiting | How is the docs lane doing? | Waiting for the captain.",
		"saidAfter":  "Sent.",
		"reply":      "the captain | " + reply + " | 0",
		"alerted":    false,
	}
	for k, v := range want {
		if res[k] != v {
			t.Errorf("%s = %#v, want %#v", k, res[k], v)
		}
	}
	if s, _ := res["refused"].(string); !strings.HasPrefix(s, "Not sent: the text looks like it holds a secret") {
		t.Errorf("refused = %q (all: %v)", s, res)
	}
	if msgs, err := store.RecentCaptainMessages(r.f.s.DB, 10); err != nil || len(msgs) != 1 {
		t.Errorf("saved %+v, %v", msgs, err)
	}
}
