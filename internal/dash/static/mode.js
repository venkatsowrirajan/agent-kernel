// The page header's mode control, on Decisions.
//
// Present, Away and Quiet set the mode through POST /mode, the same
// captain.Service.SetMode that set_mode and ak mode call. Away, and
// "Change words" while away, open a form for the words, which go as typed,
// and an optional back-by time, sent as RFC 3339 for the next time the
// clock reads it. "I'm back" sets present, and the brief the server answers
// with shows until "Got it".
//
// Every refetch swaps main, so this script keeps what the swap would lose:
// the open form and what's typed in it, the last refusal, and the brief.
(function () {
  "use strict";
  var form = null; // {words, back, focus, start, end} while the form is open
  var msg = "", brief = null, busy = false;

  function secret() {
    try { return localStorage.getItem("ak_dash_secret"); } catch (e) { return null; }
  }
  function ctl() { return document.querySelector("main.cap .mode"); }
  function $(id) { return document.getElementById(id); }

  // rfc3339 is the next time the clock reads hh:mm, with the local offset.
  function rfc3339(hhmm) {
    var p = /^(\d\d):(\d\d)$/.exec(hhmm);
    if (!p) return hhmm; // the server refuses it with SetMode's message
    var d = new Date();
    d.setHours(Number(p[1]), Number(p[2]), 0, 0);
    if (d <= new Date()) d.setDate(d.getDate() + 1);
    function two(n) { return (n < 10 ? "0" : "") + n; }
    var off = -d.getTimezoneOffset(), sign = off < 0 ? "-" : "+";
    off = Math.abs(off);
    return d.getFullYear() + "-" + two(d.getMonth() + 1) + "-" + two(d.getDate()) + "T" + two(d.getHours()) + ":" +
      two(d.getMinutes()) + ":00" + sign + two(Math.floor(off / 60)) + ":" + two(off % 60);
  }

  // setup puts back what a swap reset, and turns the buttons on while the
  // page may set the mode.
  function setup() {
    var c = ctl();
    if (!c) return;
    var on = c.dataset.on === "on" && !!secret() && !busy;
    document.querySelectorAll("main.cap [data-set], main.cap [data-change], #awayform button").forEach(function (b) {
      b.disabled = !on;
    });
    var f = $("awayform");
    if (f) {
      f.hidden = !form;
      if (form) {
        f.elements.words.value = form.words;
        f.elements.back.value = form.back;
        var el = form.focus && f.elements[form.focus];
        if (el && document.activeElement !== el) {
          var start = form.start, end = form.end; // focusing records the caret anew
          // A refetch mustn't scroll the page back to the form. Chrome
          // ignores preventScroll on a time input, so put the scroll back too.
          var x = window.scrollX, y = window.scrollY;
          el.focus({ preventScroll: true });
          if (window.scrollX !== x || window.scrollY !== y) window.scrollTo(x, y);
          if (form.focus === "words") el.setSelectionRange(start, end);
        }
      }
    }
    var m = $("modemsg");
    if (m) m.textContent = msg;
    var slot = $("backslot");
    // The brief itself moves into the new slot, so its folds stay as the
    // user left them.
    if (slot && brief && !slot.firstChild) slot.appendChild(brief);
  }

  function open() {
    var f = $("awayform");
    if (!f) return;
    form = { words: f.elements.words.value, back: "", focus: "", start: 0, end: 0 };
    setup();
    // A click opened it, so focus scrolls the box into view. Only a
    // refetch's refocus in setup keeps the page still.
    f.elements.words.focus();
  }

  function send(mode, words, back) {
    var body = new URLSearchParams();
    body.set("mode", mode);
    var ws = document.getElementById("main").dataset.workspace;
    if (ws) body.set("workspace", ws);
    if (mode === "away") {
      body.set("words", words);
      if (back) body.set("back", rfc3339(back));
    }
    busy = true;
    msg = "";
    setup();
    fetch("/mode", { method: "POST", credentials: "same-origin", body: body,
      headers: { "X-Ak-Dash": secret() || "" } }).then(function (r) {
      return r.text().then(function (t) {
        if (!r.ok) throw new Error(r.headers.get("Content-Type").indexOf("text/plain") === 0 ? t.trim() :
          "Not set: ak dash refused it (" + r.status + "). Reload from the address ak dash printed.");
        form = null;
        if (t.trim()) {
          var doc = new DOMParser().parseFromString(t, "text/html");
          var got = doc.querySelector("section.brief");
          brief = got && document.importNode(got, true);
          var slot = $("backslot");
          if (slot && brief) {
            slot.replaceChildren(brief);
            var h = slot.querySelector("h2");
            if (h) h.focus();
          }
        }
      });
    }).catch(function (e) {
      msg = e.message && e.message.indexOf("Not set") === 0 ? e.message : "Not set: ak dash didn't answer. Try again.";
    }).then(function () {
      busy = false;
      setup();
    });
  }

  document.addEventListener("click", function (e) {
    var t = e.target.closest && e.target.closest("main.cap button");
    if (!t || t.disabled) return;
    if (t.hasAttribute("data-set")) {
      var m = t.dataset.set, c = ctl();
      if (m === "away") open(); // away again opens the words, as Change words does
      else if (!c || c.dataset.mode !== m) send(m);
    } else if (t.hasAttribute("data-change")) {
      open();
    } else if (t.hasAttribute("data-cancel")) {
      form = null;
      msg = "";
      setup();
    } else if (t.hasAttribute("data-gotit")) {
      brief = null;
      var slot = $("backslot");
      if (slot) slot.replaceChildren();
    }
  });
  // remember keeps the form's text, and where the caret is, for the next swap.
  function remember(e) {
    if (!form) return;
    var f = e.target.form;
    if (!f || f.id !== "awayform") {
      if (e.type === "focusin") form.focus = "";
      return;
    }
    form.words = f.elements.words.value;
    form.back = f.elements.back.value;
    form.focus = e.target.name || "";
    if (e.target.name === "words") {
      form.start = e.target.selectionStart;
      form.end = e.target.selectionEnd;
    }
  }
  ["input", "focusin", "keyup", "select", "click"].forEach(function (t) { document.addEventListener(t, remember); });
  // Leaving the form, even by a click on plain text that takes no focus,
  // stops a refetch from focusing it again. A swap removing the focused box
  // isn't leaving it, and neither is switching to another window.
  document.addEventListener("focusout", function (e) {
    var t = e.target, f = t.form;
    if (!form || !f || f.id !== "awayform" || e.relatedTarget && f.contains(e.relatedTarget)) return;
    setTimeout(function () {
      if (form && t.isConnected && document.hasFocus() && !f.contains(document.activeElement)) form.focus = "";
    }, 0);
  });
  document.addEventListener("submit", function (e) {
    if (e.target.id !== "awayform") return;
    e.preventDefault();
    if (busy || !form) return;
    var words = e.target.elements.words.value, c = ctl();
    if (c && c.dataset.mode === "away" && !words.trim()) {
      // Away with no new words would keep the old ones, not what the box shows.
      msg = "Not set: the words are empty. To drop them, come back with I'm back, or write the words you want now.";
      setup();
      return;
    }
    send("away", words, e.target.elements.back.value);
  });
  document.addEventListener("ak:swapped", setup);
  setup();
})();
