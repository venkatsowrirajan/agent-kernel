package dash

import (
	"database/sql"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// markdownReply is a captain's reply in the Markdown its skill writes,
// with a script tag that must show as text.
const markdownReply = "**One thing waits on you:** the loader migration.\n\n" +
	"- It failed `go vet` on `store.go`, so I retried it.\n" +
	"- The docs lane merged ([PR 12](https://example.com/pr/12)).\n\n" +
	"Nothing else is blocked. <script>alert(1)</script>"

// messages adds two messages to the captain: one it answered, and a newer
// one that waits.
func (f *fixture) messages() {
	f.t.Helper()
	id, err := store.AddCaptainMessage(f.s.DB, "Is anything blocked on me?", now-900)
	if err == nil {
		err = store.ReplyCaptainMessage(f.s.DB, id, markdownReply, now-840)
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
out.reply = q ? q.dataset.who + " | " + q.textContent + " | " + q.querySelectorAll("*").length : "";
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
		"reply":      "the captain | " + reply + " | 2", // a <p> and its lead label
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

// TestCaptainReplyClearInBrowser opens the box with an answered message
// whose reply is Markdown and one still waiting. The reply shows as a
// list with code, bold and a link, its script tag as text. Clear hides the
// answered one, keeps the waiting one listed and open for the captain,
// and says so. A reply that lands after the page rendered, before Clear,
// stays listed: the user hasn't seen it.
func TestCaptainReplyClearInBrowser(t *testing.T) {
	chrome(t)
	r := newActRig(t, true)
	r.f.messages()
	late, err := store.AddCaptainMessage(r.f.s.DB, "Is the release branch cut?", now-30)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.cfg.Write = func(f func(*sql.Tx) error) error { return r.f.s.Tx(f) }
	srv, ln := listen(t, r.srv.cfg)
	srv.cfg.Now = func() time.Time { return time.Unix(now, 0) }
	t.Cleanup(srv.close)
	srv.Poll()
	srv.refresh(t.Context(), true)
	res, console := browse(t, srv, ln, visit{path: "/", steps: map[string]func(){
		"bump": func() {
			srv.refresh(t.Context(), true)
			srv.mu.Lock()
			srv.bump()
			srv.mu.Unlock()
		},
		"late": func() {
			if err := store.ReplyCaptainMessage(r.f.s.DB, late, "Yes, this morning.", now); err != nil {
				t.Error(err)
			}
		},
	}, drive: `
function clr() { return document.querySelector("main.cap .capmsg .msgclear"); }
document.querySelector("#msgbox > summary").click();
await until(function () { return clr() && !clr().hidden && !clr().disabled; }, 5000);
var q = document.querySelector(".msgs > li.replied blockquote.reply");
var out = {
  rows: Array.from(q.querySelectorAll("ul.ql > li")).map(function (li) { return li.textContent; }).join(" / "),
  code: Array.from(q.querySelectorAll("code")).map(function (c) { return c.textContent; }).join(","),
  bold: q.querySelector("b").textContent,
  link: q.querySelector("a").getAttribute("href") + " " + q.querySelector("a").rel,
  script: q.querySelectorAll("script").length + " | " + (q.textContent.indexOf("<script>alert(1)</script>") >= 0),
  order: Array.from(document.querySelectorAll(".msgs > li")).map(function (li) { return li.className; }).join(","),
  hint: document.querySelector(".capmsg .msgclearsay").checkVisibility()
};
await step("late"); // the captain answers after the page rendered
var sw = swapped();
clr().click();
await until(function () { return document.querySelector("main.cap .msgsay").textContent.indexOf("Cleared") === 0; }, 5000);
out.said = document.querySelector("main.cap .msgsay").textContent;
await step("bump");
await sw;
out.after = Array.from(document.querySelectorAll(".msgs > li")).map(function (li) {
  return li.className + ": " + li.querySelector(".said").textContent + " | " + li.querySelector(".pending, .reply").textContent;
}).join(" / ");
out.clearIds = clr() ? clr().dataset.ids : "";
done(out);
`})
	if len(console) > 0 {
		t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
	}
	want := map[string]any{
		"rows":   "It failed go vet on store.go, so I retried it. / The docs lane merged (PR 12).",
		"code":   "go vet,store.go",
		"bold":   "One thing waits on you:",
		"link":   "https://example.com/pr/12 noopener noreferrer nofollow",
		"script": "0 | true",
		"order":  "waiting,waiting,replied",
		"hint":   true,
		"said":   "Cleared. The 2 messages still waiting for the captain stay listed.",
		"after": "replied: Is the release branch cut? | Yes, this morning. / " +
			"waiting: Hold the docs lane until tomorrow. | Waiting for the captain.",
		"clearIds": strconv.FormatInt(late, 10),
	}
	for k, v := range want {
		if res[k] != v {
			t.Errorf("%s = %#v, want %#v", k, res[k], v)
		}
	}
	open, err := store.OpenCaptainMessages(r.f.s.DB)
	if err != nil || len(open) != 1 || open[0].Text != "Hold the docs lane until tomorrow." {
		t.Errorf("open messages %+v, %v; the waiting one must stay open", open, err)
	}
	if all, err := store.RecentCaptainMessages(r.f.s.DB, 10); err != nil || len(all) != 3 {
		t.Errorf("kept %d messages, %v; want all 3", len(all), err)
	}
}
