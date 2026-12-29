// A decision doc's card on Decisions: Send, or Got it, posts the card's
// form to /docs/answer with the action secret, as every action does.
//
// The form sends each pick as pick.<n> with the option's place, never its
// text, the note, and the doc's sha, so a send against a revision the
// captain has since replaced is refused. The server saves the answer, and
// the stream then refreshes the card with the picks checked. A refusal
// shows under Send and keeps what you picked and typed.
//
// A refetch swaps the card, so picks you made and a note you typed since it
// rendered are put back, with the last word, while it shows the same
// revision. A new revision starts clean.
(function () {
  "use strict";
  var drafts = {}; // form key -> {picks: {name: value}, note}
  var said = {};   // form key -> the last word under Send
  var busy = {};   // form key -> true while its send is out

  function secret() {
    try { return localStorage.getItem("ak_dash_secret"); } catch (e) { return null; }
  }
  function keyOf(f) { return f.dataset.doc + " " + f.dataset.sha; }
  function forms() { return Array.prototype.slice.call(document.querySelectorAll("main.cap form.docform")); }

  function setup() {
    var main = document.getElementById("main");
    var on = !!main && main.dataset.docs === "on" && !!secret();
    forms().forEach(function (f) {
      var key = keyOf(f), d = drafts[key];
      if (d) {
        Object.keys(d.picks).forEach(function (name) {
          var r = f.querySelector('input[type=radio][name="' + CSS.escape(name) + '"][value="' + CSS.escape(d.picks[name]) + '"]');
          if (r) r.checked = true;
        });
        if (d.note !== null) f.querySelector("textarea").value = d.note;
      }
      f.querySelector('button[data-kind="doc_answer"]').disabled = !on || !!busy[key];
      f.querySelector(".actmsg").textContent = said[key] || "";
    });
  }
  function draft(f) {
    var key = keyOf(f);
    return drafts[key] || (drafts[key] = { picks: {}, note: null });
  }
  function say(f, text) {
    said[keyOf(f)] = text;
    setup();
  }

  function send(f) {
    var key = keyOf(f), body = new URLSearchParams();
    body.set("doc", f.dataset.doc);
    body.set("sha", f.dataset.sha);
    f.querySelectorAll("input[type=radio]:checked").forEach(function (r) { body.set(r.name, r.value); });
    body.set("note", f.querySelector("textarea").value);
    busy[key] = true;
    say(f, "Sending.");
    fetch(f.dataset.post, { method: "POST", credentials: "same-origin", body: body,
      headers: { "X-Ak-Dash": secret() || "" } }).then(function (r) {
      return r.text().then(function (msg) {
        if (r.status === 403) msg = "Not sent: ak dash refused the request. Reload from the address ak dash printed.";
        else if (r.ok) delete drafts[key]; // the row holds them now, and the refetch shows them
        else if (r.status !== 400 && r.status !== 409 && r.status !== 503) throw new Error(msg || "status " + r.status);
        return msg;
      });
    }).catch(function (e) {
      return "Not sure it was sent (" + e.message + "). Send again: a second send replaces the first.";
    }).then(function (msg) {
      busy[key] = false;
      say(f, msg);
    });
  }

  document.addEventListener("click", function (e) {
    var b = e.target.closest && e.target.closest('main.cap form.docform button[data-kind="doc_answer"]');
    if (!b || b.disabled) return;
    send(b.closest("form.docform"));
  });
  document.addEventListener("change", function (e) {
    var f = e.target.closest && e.target.closest("main.cap form.docform");
    if (f && e.target.matches("input[type=radio]")) draft(f).picks[e.target.name] = e.target.value;
  });
  document.addEventListener("input", function (e) {
    var f = e.target.closest && e.target.closest("main.cap form.docform");
    if (f && e.target.matches("textarea")) draft(f).note = e.target.value;
  });
  document.addEventListener("submit", function (e) {
    if (e.target.matches && e.target.matches("form.docform")) e.preventDefault(); // Enter in the note box
  });
  document.addEventListener("ak:swapped", setup);
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", setup);
  else setup();
})();
