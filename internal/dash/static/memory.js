// The Memory tab's script: the filter chips and the note actions.
//
// Each action posts the note's id and the hash of its text, status and
// tier as the page rendered them. The server refuses it when the note
// changed since, and the page refetches. What an action did, including any
// notes it archived, shows in the flash above the notes. A refusal stays on
// its note across refetches until the next action. A background refetch
// replaces the notes, so an open Revise box, its draft, its focus, its
// selection and its scroll are put back after each one.
(function () {
  "use strict";
  var filter = "all", said = {}, drafts = {}, focused = null;

  function secret() {
    try { return localStorage.getItem("ak_dash_secret"); } catch (e) { return null; }
  }

  function row(id) {
    return document.querySelector('#main tr[data-note="' + id + '"]');
  }

  function apply() {
    var main = document.getElementById("main");
    if (!main || !main.classList.contains("mem")) return;
    var on = main.dataset.act === "on" && !!secret();
    main.querySelectorAll(".nojs").forEach(function (e) { e.hidden = true; });
    var chips = main.querySelector(".filter");
    if (chips) chips.hidden = false;
    main.querySelectorAll("button.chip").forEach(function (b) {
      b.setAttribute("aria-pressed", String(b.dataset.filter === filter));
    });
    main.querySelectorAll("section[data-filter]").forEach(function (s) {
      var f = s.dataset.filter;
      s.hidden = filter === "all" ? f === "archived" : f !== filter;
    });
    main.querySelectorAll("button[data-verb]").forEach(function (b) { b.disabled = !on; });
    Object.keys(said).forEach(function (id) {
      var r = row(id);
      if (r) r.querySelector(".msg").textContent = said[id];
    });
    Object.keys(drafts).forEach(function (id) {
      var r = row(id), box = r && r.querySelector(".revise");
      if (!box) { delete drafts[id]; return; } // the note is gone
      box.hidden = false;
      var ta = box.querySelector("textarea");
      var d = drafts[id];
      ta.value = d.text;
      if (focused === id) {
        ta.focus();
        ta.setSelectionRange(d.start, d.end);
      }
      ta.scrollTop = d.scroll;
    });
  }

  // keep records a draft as it stands: its text, selection and scroll. A
  // box that just opened puts the caret at the end.
  function keep(ta, id, opened) {
    var n = ta.value.length;
    drafts[id] = { text: ta.value, start: opened ? n : ta.selectionStart, end: opened ? n : ta.selectionEnd,
      scroll: ta.scrollTop };
  }

  function say(r, text) {
    if (text) said[r.dataset.note] = text; else delete said[r.dataset.note];
    r.querySelector(".msg").textContent = text;
  }

  function flash(text) {
    var f = document.getElementById("memflash");
    if (!f) return;
    f.textContent = text;
    f.hidden = !text;
  }

  function send(r, verb) {
    var id = r.dataset.note, body = new URLSearchParams();
    body.set("verb", verb);
    body.set("note", id);
    body.set("hash", r.dataset.hash);
    if (verb === "revise") body.set("text", r.querySelector("textarea").value);
    var buttons = r.querySelectorAll("button[data-verb]");
    buttons.forEach(function (b) { b.disabled = true; });
    say(r, "Sending.");
    fetch("/memory/act", { method: "POST", credentials: "same-origin",
      headers: { "X-Ak-Dash": secret() || "" }, body: body }).then(function (resp) {
      return resp.text().then(function (t) {
        var now = row(id) || r; // a refetch may have replaced the row meanwhile
        if (resp.ok) {
          delete drafts[id];
          say(now, "");
          flash(t.trim() || "Done.");
          return;
        }
        say(now, t.trim() || "ak dash refused this (status " + resp.status + ").");
        document.dispatchEvent(new Event("ak:refetch"));
      });
    }).catch(function () {
      say(row(id) || r, "ak dash couldn't be reached. Nothing changed.");
    }).then(apply);
  }

  document.addEventListener("click", function (ev) {
    var b = ev.target.closest && ev.target.closest("button");
    var main = document.getElementById("main");
    if (!b || b.disabled || !main || !main.contains(b)) return;
    if (b.classList.contains("chip")) {
      filter = b.dataset.filter;
      apply();
      return;
    }
    var r = b.closest("tr[data-note]"), verb = b.dataset.verb;
    if (!r || !verb) return;
    var id = r.dataset.note, box = r.querySelector(".revise");
    if (verb === "revise") {
      keep(box.querySelector("textarea"), id, true);
      focused = id;
      apply();
      return;
    }
    if (verb === "cancel") {
      delete drafts[id];
      box.hidden = true;
      return;
    }
    flash("");
    send(r, verb === "save" ? "revise" : verb);
  });
  ["input", "select", "keyup", "click", "scroll"].forEach(function (type) {
    document.addEventListener(type, function (ev) {
      var t = ev.target, r = t.closest && t.closest("tr[data-note]");
      if (r && t.tagName === "TEXTAREA" && drafts[r.dataset.note]) keep(t, r.dataset.note);
    }, true);
  });
  document.addEventListener("focusin", function (ev) {
    var r = ev.target.closest && ev.target.closest("tr[data-note]");
    focused = r && ev.target.tagName === "TEXTAREA" ? r.dataset.note : null;
  });
  document.addEventListener("ak:swapped", apply);
  apply();
})();
