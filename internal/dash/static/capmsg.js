// The message box behind the page header's Message captain button.
//
// Send posts the text to /captain/message with the action secret, as every
// action does. The server saves it, and the stream then refreshes the page
// with the message waiting for the captain. A refusal, such as a message
// that looks like it holds a secret, shows beside Send and keeps the text.
// A refetch swaps the box, so the draft, its selection and scroll, focus
// if the box had it, and the last word are put back.
//
// Clear posts to /captain/clear the ids of the answered messages the page
// shows, which the kernel hides, so the list stays cleared in every browser. A message still
// waiting for the captain stays listed, and the last word says so.
(function () {
  "use strict";
  var draft = "", sel = null, focused = false, said = "", busy = false;

  function secret() {
    try { return localStorage.getItem("ak_dash_secret"); } catch (e) { return null; }
  }

  function setup() {
    var main = document.getElementById("main");
    var f = main && main.classList.contains("cap") ? main.querySelector("form.msgform") : null;
    if (!f) return;
    var nojs = main.querySelector(".capmsg .nojs");
    if (nojs) nojs.hidden = true;
    f.hidden = false;
    var t = f.querySelector("textarea");
    if (draft && !t.value) t.value = draft;
    if (sel) t.scrollTop = sel.scroll;
    if (focused && document.activeElement !== t) {
      t.focus({ preventScroll: true });
      if (sel) t.setSelectionRange(sel.start, sel.end);
    }
    f.querySelector("button").disabled = busy || !secret();
    f.querySelector(".msgsay").textContent = said;
    var c = main.querySelector(".capmsg .msgclear");
    if (c) { c.hidden = false; c.disabled = busy || !secret(); }
    var hint = main.querySelector(".capmsg .msgclearsay");
    if (hint) hint.hidden = false;
  }

  function post(path, f, body, ok) {
    busy = true;
    setup();
    var ws = document.getElementById("main").dataset.workspace;
    if (ws) body.set("workspace", ws);
    return fetch(path, { method: "POST", credentials: "same-origin", body: body,
      headers: { "X-Ak-Dash": secret() || "" } }).then(function (r) {
      return r.text().then(function (msg) {
        if (r.status === 409) { say(f, msg); return; } // nothing was saved
        if (!r.ok) throw new Error(msg || "status " + r.status);
        ok(msg);
      });
    }).catch(function (err) { return err; }).then(function (err) {
      busy = false;
      setup();
      return err;
    });
  }

  function say(f, text) {
    said = text;
    f.querySelector(".msgsay").textContent = text;
  }

  document.addEventListener("submit", function (e) {
    var f = e.target;
    if (!f.matches || !f.matches("main.cap form.msgform")) return;
    e.preventDefault();
    var t = f.querySelector("textarea"), text = t.value;
    if (busy) return;
    if (!text.trim()) { say(f, "Type a message first."); return; }
    say(f, "Sending.");
    var body = new URLSearchParams();
    body.set("text", text);
    post("/captain/message", f, body, function (msg) {
      draft = "";
      sel = null;
      var now = document.querySelector("main.cap form.msgform textarea");
      if (now) now.value = "";
      say(document.querySelector("main.cap form.msgform") || f, msg);
    }).then(function (err) {
      if (err) say(f, "Not sure it was sent (" + err.message + "). Check the list below before you send it again.");
    });
  });
  document.addEventListener("click", function (e) {
    var c = e.target.closest && e.target.closest("main.cap .capmsg .msgclear");
    if (!c || busy) return;
    var f = document.querySelector("main.cap form.msgform");
    var n = document.querySelectorAll("main.cap .msgs > li.waiting").length;
    say(f, "Clearing.");
    // Only the replies this page showed: one that came since stays.
    var body = new URLSearchParams();
    body.set("ids", c.dataset.ids);
    post("/captain/clear", f, body, function (msg) {
      if (msg === "Cleared." && n) {
        msg += n === 1 ? " The message still waiting for the captain stays listed."
          : " The " + n + " messages still waiting for the captain stay listed.";
      }
      say(document.querySelector("main.cap form.msgform") || f, msg);
    }).then(function (err) {
      if (err) say(f, "Not cleared (" + err.message + ").");
    });
  });
  function isBox(t) { return t.matches && t.matches("main.cap form.msgform textarea"); }
  // keep records the box's text, selection and scroll as they stand.
  ["input", "select", "keyup", "click", "scroll"].forEach(function (type) {
    document.addEventListener(type, function (e) {
      var t = e.target;
      if (!isBox(t)) return;
      draft = t.value;
      sel = { start: t.selectionStart, end: t.selectionEnd, scroll: t.scrollTop };
    }, true);
  });
  document.addEventListener("focusin", function (e) { focused = isBox(e.target); });
  // Leaving the box for plain text moves focus to the body, which fires no
  // focusin. A box a refetch removed keeps its focus for its replacement.
  document.addEventListener("focusout", function (e) {
    var t = e.target;
    if (!isBox(t)) return;
    setTimeout(function () {
      if (t.isConnected && document.activeElement !== t) focused = false;
    }, 0);
  });
  document.addEventListener("ak:swapped", setup);
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", setup);
  else setup();
})();
