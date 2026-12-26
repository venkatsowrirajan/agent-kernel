// The Memory tab's script: the filter chips and the note actions.
//
// Each action posts the note's id and the hash of its text, status and
// tier as the page rendered them. The server refuses it when the note
// changed since, and the page refetches. A refusal stays on its note
// across refetches until the next action.
(function () {
  "use strict";
  var filter = "all", said = {};

  function secret() {
    try { return localStorage.getItem("ak_dash_secret"); } catch (e) { return null; }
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
      var m = main.querySelector('tr[data-note="' + id + '"] .msg');
      if (m) m.textContent = said[id];
    });
  }

  function say(row, text) {
    said[row.dataset.note] = text;
    row.querySelector(".msg").textContent = text;
  }

  function send(row, verb) {
    var body = new URLSearchParams();
    body.set("verb", verb);
    body.set("note", row.dataset.note);
    body.set("hash", row.dataset.hash);
    if (verb === "revise") body.set("text", row.querySelector("textarea").value);
    var buttons = row.querySelectorAll("button[data-verb]");
    buttons.forEach(function (b) { b.disabled = true; });
    say(row, "Sending.");
    fetch("/memory/act", { method: "POST", credentials: "same-origin", redirect: "manual",
      headers: { "X-Ak-Dash": secret() || "" }, body: body }).then(function (r) {
      if (r.type === "opaqueredirect" || r.ok) {
        say(row, "Done. The page updates in a moment.");
        return;
      }
      return r.text().then(function (t) {
        say(row, t.trim() || "ak dash refused this (status " + r.status + ").");
        buttons.forEach(function (b) { b.disabled = false; });
        document.dispatchEvent(new Event("ak:refetch"));
      });
    }).catch(function () {
      say(row, "ak dash couldn't be reached. Nothing changed.");
      buttons.forEach(function (b) { b.disabled = false; });
    });
  }

  document.addEventListener("click", function (ev) {
    var b = ev.target.closest && ev.target.closest("button");
    if (!b || b.disabled || !document.getElementById("main").contains(b)) return;
    if (b.classList.contains("chip")) {
      filter = b.dataset.filter;
      apply();
      return;
    }
    var row = b.closest("tr[data-note]"), verb = b.dataset.verb;
    if (!row || !verb) return;
    var box = row.querySelector(".revise");
    if (verb === "revise" || verb === "cancel") {
      box.hidden = verb === "cancel";
      if (!box.hidden) row.querySelector("textarea").focus();
      return;
    }
    delete said[row.dataset.note];
    send(row, verb === "save" ? "revise" : verb);
  });
  document.addEventListener("ak:swapped", apply);
  apply();
})();
