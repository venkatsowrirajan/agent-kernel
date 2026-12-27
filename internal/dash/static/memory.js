// The Memory tab's script: the filter chips and the note actions.
//
// Each action posts the note's id and the hash of its text, status and
// tier, and the server refuses it when the note changed since. Confirm,
// forget and restore send the hash the row shows now. Revise sends the one
// the row showed when its box opened, so an edit to the note while you
// type is refused too. After a refusal the page refetches. A draft the
// stale guard refused stays open, and Revise then puts it over the note as
// it is now. What an action did, including any notes it archived, shows in
// the flash above the notes, and a refusal stays on its note until the
// next action.
//
// A background refetch replaces the notes. An open Revise box comes back
// with its draft, selection and scroll, and with focus only if it had
// focus. A draft whose note was archived or replaced meanwhile goes to the
// rescued drafts above the notes, which stay until you dismiss them, so its
// text isn't lost. A box is read-only while its save is in flight.
//
// Each note is a card whose <details> opens on a click, with scripts off
// too. A refetch keeps every card the user opened open, and a card with a
// draft open. Confirm on a card's face opens the card and focuses its
// Confirm button, so the risk shows before the click that acts. The
// archived notes fold, and the Archived chip opens them.
(function () {
  "use strict";
  var filter = "all", said = {}, drafts = {}, busy = {}, focused = null, rescued = [], opened = {};

  function secret() {
    try { return localStorage.getItem("ak_dash_secret"); } catch (e) { return null; }
  }

  function row(id) {
    return document.querySelector('#main article[data-note="' + id + '"]');
  }

  function apply() {
    var main = document.getElementById("main");
    if (!main || !main.classList.contains("mem")) return;
    var on = main.dataset.act === "on" && !!secret();
    main.querySelectorAll(".nojs").forEach(function (e) { e.hidden = true; });
    var chips = main.querySelector(".filters-row");
    if (chips) chips.hidden = false;
    main.querySelectorAll("button.chip").forEach(function (b) {
      b.setAttribute("aria-pressed", String(b.dataset.filter === filter));
    });
    main.querySelectorAll("section[data-filter], details[data-filter]").forEach(function (s) {
      s.hidden = filter !== "all" && s.dataset.filter !== filter;
    });
    main.querySelectorAll("details[data-filter]").forEach(function (d) {
      if ("archived" in opened) d.open = opened.archived;
    });
    main.querySelectorAll("article[data-note] > details").forEach(function (d) {
      var id = d.parentNode.dataset.note;
      if (drafts[id]) d.open = true;
      else if (id in opened) d.open = opened[id];
    });
    main.querySelectorAll("button[data-open]").forEach(function (b) { b.hidden = !on; });
    main.querySelectorAll("button[data-verb]").forEach(function (b) {
      var r = b.closest("article[data-note]");
      b.disabled = !on || !!(r && busy[r.dataset.note]);
    });
    main.querySelectorAll("article[data-note] textarea").forEach(function (ta) {
      ta.readOnly = !!busy[ta.closest("article[data-note]").dataset.note];
    });
    Object.keys(said).forEach(function (id) {
      var r = row(id);
      if (r) r.querySelector(".msg").textContent = said[id];
    });
    Object.keys(drafts).forEach(function (id) {
      var r = row(id), box = r && r.querySelector(".revise"), d = drafts[id];
      if (!box) { // archived or replaced: Revise no longer applies
        if (busy[id]) return; // its own save replaced it, and the reply says so
        delete drafts[id];
        if (focused === id) focused = null;
        rescued.push({ id: id, text: d.text });
        return;
      }
      box.hidden = false;
      var ta = box.querySelector("textarea");
      ta.value = d.text;
      if (focused === id) {
        ta.focus({ preventScroll: true });
        ta.setSelectionRange(d.start, d.end);
      }
      ta.scrollTop = d.scroll;
    });
    showRescued();
  }

  // showRescued lists the rescued drafts. It rebuilds the list only when a
  // draft joins it, so a refetch doesn't drop a selection you are copying.
  function showRescued() {
    var el = document.getElementById("memrescued");
    if (!el) return;
    var list = el.querySelector("ul");
    el.hidden = !rescued.length;
    if (list.children.length === rescued.length) return;
    list.textContent = "";
    rescued.forEach(function (d) {
      var li = document.createElement("li"), b = document.createElement("b"), t = document.createElement("div");
      b.textContent = "Note " + d.id + ":";
      t.className = "draft";
      t.textContent = d.text;
      li.appendChild(b);
      li.appendChild(t);
      list.appendChild(li);
    });
  }

  // keep records a draft as it stands: its text, selection and scroll, and
  // the note's hash when the box opened. A box that just opens puts the
  // caret at the end.
  function keep(ta, id, hash) {
    var n = ta.value.length, open = hash !== undefined;
    drafts[id] = { text: ta.value, start: open ? n : ta.selectionStart, end: open ? n : ta.selectionEnd,
      scroll: ta.scrollTop, hash: open ? hash : drafts[id].hash, stale: !open && drafts[id].stale };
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
    var id = r.dataset.note, body = new URLSearchParams(), d = verb === "revise" && drafts[id];
    body.set("verb", verb);
    body.set("note", id);
    body.set("hash", d ? d.hash : r.dataset.hash);
    if (d) body.set("text", d.text);
    busy[id] = true;
    say(r, "Sending.");
    apply();
    fetch("/memory/act", { method: "POST", credentials: "same-origin",
      headers: { "X-Ak-Dash": secret() || "" }, body: body }).then(function (resp) {
      return resp.text().then(function (t) {
        var now = row(id) || r; // a refetch may have replaced the row meanwhile
        if (resp.ok) {
          if (d) delete drafts[id]; // a confirm or forget keeps an open draft
          say(now, "");
          flash(t.trim() || "Done.");
          return;
        }
        // Only the action's own refusals are text. A 403 page is HTML.
        var plain = (resp.headers.get("Content-Type") || "").indexOf("text/plain") === 0;
        var why = plain && t.trim() ? t.trim() : "ak dash refused this (status " + resp.status + ").";
        if (d && resp.status === 412 && drafts[id]) {
          drafts[id].stale = true;
          why += ". Your draft is kept. Press Revise to put it over the note as it is now, then Save.";
        }
        say(now, why);
        document.dispatchEvent(new Event("ak:refetch"));
      });
    }).catch(function () {
      say(row(id) || r, "ak dash couldn't be reached.");
    }).then(function () {
      delete busy[id];
      apply();
    });
  }

  document.addEventListener("click", function (ev) {
    var b = ev.target.closest && ev.target.closest("button");
    var main = document.getElementById("main");
    if (b && b.id === "memdismiss") {
      rescued = [];
      showRescued();
      return;
    }
    if (!b || b.disabled || !main || !main.contains(b)) return;
    if (b.classList.contains("chip")) {
      filter = b.dataset.filter;
      if (filter === "archived") opened.archived = true;
      apply();
      return;
    }
    var r = b.closest("article[data-note]"), verb = b.dataset.verb;
    if (r && b.hasAttribute("data-open")) {
      var d = r.querySelector("details"), c = r.querySelector('button[data-verb="confirm"]');
      opened[r.dataset.note] = d.open = true;
      (c && !c.disabled ? c : d.querySelector("summary")).focus();
      return;
    }
    if (!r || !verb) return;
    var id = r.dataset.note, box = r.querySelector(".revise");
    if (verb === "revise") {
      var d = drafts[id];
      if (!d) keep(box.querySelector("textarea"), id, r.dataset.hash);
      else if (d.stale) {
        d.hash = r.dataset.hash;
        d.stale = false;
        say(r, "");
      }
      focused = id;
      apply();
      return;
    }
    if (verb === "cancel") {
      var ta = box.querySelector("textarea");
      ta.value = ta.defaultValue;
      delete drafts[id];
      say(r, "");
      box.hidden = true;
      return;
    }
    flash("");
    send(r, verb === "save" ? "revise" : verb);
  });
  ["input", "select", "keyup", "click", "scroll"].forEach(function (type) {
    document.addEventListener(type, function (ev) {
      var t = ev.target, r = t.closest && t.closest("article[data-note]");
      if (r && t.tagName === "TEXTAREA" && drafts[r.dataset.note]) keep(t, r.dataset.note);
    }, true);
  });
  document.addEventListener("focusin", function (ev) {
    var r = ev.target.closest && ev.target.closest("article[data-note]");
    focused = r && ev.target.tagName === "TEXTAREA" ? r.dataset.note : null;
  });
  // Leaving a box for plain text moves focus to the body, which fires no
  // focusin. A box a refetch removed keeps its focus for its replacement.
  document.addEventListener("focusout", function (ev) {
    var t = ev.target, r = t.closest && t.closest("article[data-note]");
    if (!r || t.tagName !== "TEXTAREA") return;
    var id = r.dataset.note;
    setTimeout(function () {
      if (t.isConnected && focused === id && document.activeElement !== t) focused = null;
    }, 0);
  });
  // toggle doesn't bubble, so it's caught on the way down. A card's own
  // toggle records whether the user left it open, by its note's id.
  document.addEventListener("toggle", function (ev) {
    var d = ev.target;
    if (d.tagName !== "DETAILS" || !d.closest("#main")) return;
    if (d.dataset.filter === "archived") opened.archived = d.open;
    else if (d.parentNode.dataset && d.parentNode.dataset.note) opened[d.parentNode.dataset.note] = d.open;
  }, true);
  document.addEventListener("ak:swapped", apply);
  apply();
})();
