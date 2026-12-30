// ak dash's page script.
//
// The login page hands it the action secret, which it keeps for the
// X-Ak-Dash header every action will send.
//
// Every other page listens on /stream, through fetch so the request carries
// the cookie like any other. The stream sends a generation number whenever
// what a page shows changes, and a ping every 2 seconds. When the
// generation differs from the one the page rendered, the script refetches
// the page and swaps in each element marked data-live, matched by id. The
// server escaped that HTML, and DOMParser runs no script.
//
// The header's live dot and its panel say whether the stream is live:
// reconnecting after 5 seconds with no ping, offline after 30, with the
// dark banner. Ages tick from the timestamps the server rendered.
//
// On Decisions each card is an <article class="card"> whose <details>
// folds it, so cards open and close with scripts off. The script adds what
// <details> can't do alone: it opens the card an anchor names, shows
// Expand all and Collapse all, which ship hidden, folds the other cards when
// you open one on a phone, and keeps the cards you opened open across a
// refetch. A lane with several items is one card with a <details> row
// per item, and an anchor to an item opens its card and its row.
//
// A card's lane actions ship as a hidden form with its buttons off. The
// script shows it and turns the buttons on while the page may act: the
// server says so in main's data-act (off when the supervisor doesn't check
// the guards, or the schema doesn't match), the page holds the action
// secret, and the stream is live. Each action gets one nonce, kept until
// its event's status is final, so a double click or a retry after a lost
// reply makes one event. An edit makes a new action with a new nonce. The POST lands on the event's status, which shows
// under the card and is asked again until the supervisor applies or
// refuses it. A refetch keeps your typed text, your pick while the card
// still asks the same question, the discard confirm step, the status row,
// and the focused field with its caret. The header's New task form is one
// more such form: data-post names where it posts, it sends its fields as they
// are, and a started task clears its text.
(function () {
  "use strict";
  var body = document.body;
  var secret = body.dataset.secret;
  if (secret) {
    try { localStorage.setItem("ak_dash_secret", secret); } catch (e) {}
    location.replace("/");
    return;
  }
  if (body.dataset.gen === undefined || !window.fetch || !window.TextDecoder) return;

  function $(id) { return document.getElementById(id); }
  function now() { return Date.now() / 1000; }
  // skew turns the browser's clock into the server's, so a phone whose
  // clock is off still reads the right ages.
  var skew = now() - Number(body.dataset.now || now());
  function ago(at) {
    var s = Math.max(0, Math.floor(now() - skew - at));
    if (s < 60) return s + "s";
    if (s < 3600) return Math.floor(s / 60) + "m";
    if (s < 172800) return Math.floor(s / 3600) + "h";
    return Math.floor(s / 86400) + "d";
  }
  function tickAges() {
    document.querySelectorAll(".age[data-at]").forEach(function (el) {
      el.textContent = ago(Number(el.dataset.at));
    });
  }

  // A visually hidden status region announces state changes only, since
  // the panel's ages change every second.
  var said = "";
  function announce(text) {
    if (text === said) return;
    said = text;
    $("announce").textContent = text;
  }

  // ---- Cards (Decisions) ----
  var phone = window.matchMedia("(max-width:860px)");
  function folds() { return Array.prototype.slice.call(document.querySelectorAll("main.deck article.card > details")); }
  // userOpens marks a folded card that you're opening, by its summary or
  // an anchor. Only those fold the others on a phone. An open the server
  // rendered, Expand all or a refetch putting a card back folds nothing.
  function userOpens(d) { if (!d.open) d.dataset.user = "1"; }
  // On a phone, opening one card folds the others. Folding the cards above
  // moves this one, so the page scrolls back by the same amount and the
  // opened card stays on screen. Near the end of the page it can still move.
  document.addEventListener("toggle", function (e) {
    var d = e.target;
    if (!d.matches || !d.matches("main.deck article.card > details")) return;
    var mine = d.dataset.user;
    delete d.dataset.user;
    if (!mine || !d.open || !phone.matches) return;
    var top = d.getBoundingClientRect().top;
    folds().forEach(function (o) { if (o !== d) o.open = false; });
    window.scrollBy(0, d.getBoundingClientRect().top - top);
  }, true);
  function cardFor(href) {
    var id;
    try { id = decodeURIComponent(href.replace(/^#/, "")); } catch (e) { return null; }
    var c = id && $(id);
    return c && c.matches("article.card, details.item") ? c : null;
  }
  // show opens a card, and the section fold around it, such as Tidy-up.
  function show(c) {
    var f = c.closest("details.fold");
    if (f) f.open = true;
    var d = c.closest("article.card").querySelector(":scope > details");
    if (d) { userOpens(d); d.open = true; }
    if (c.matches("details")) c.open = true;
    c.scrollIntoView();
  }

  // setupCards shows Expand all and Collapse all when there are cards, and
  // puts back what was open before a refetch. A card that's new keeps the
  // server's open, which only a lone blocking card has.
  function setupCards(was) {
    var ds = folds();
    document.querySelectorAll("main.deck .head .aside").forEach(function (a) { a.hidden = !ds.length; });
    if (was) {
      ds.forEach(function (d) { if (d.parentNode.id in was) d.open = was[d.parentNode.id]; });
      return;
    }
    var c = cardFor(location.hash);
    if (c) show(c);
  }
  function openCards() {
    var s = {};
    folds().forEach(function (d) { s[d.parentNode.id] = d.open; });
    return s;
  }

  document.addEventListener("click", function (e) {
    var all = e.target.closest("button[data-all]");
    if (all) {
      var open = all.getAttribute("data-all") === "open";
      folds().forEach(function (d) { d.open = open; });
      return;
    }
    // The no-supervisor banner's link opens the status panel.
    var op = e.target.closest("a[data-open]");
    var panel = op && document.getElementById(op.dataset.open);
    if (panel) {
      e.preventDefault();
      panel.open = true;
      panel.querySelector("summary").focus();
      return;
    }
    var sum = e.target.closest("main.deck article.card > details > summary");
    if (sum) { userOpens(sum.parentNode); return; }
    // An in-page link to a card opens it, even when the address already names it.
    var a = e.target.closest('a[href^="#"]');
    var target = a && cardFor(a.getAttribute("href"));
    if (target) {
      if (location.hash === a.getAttribute("href")) e.preventDefault();
      show(target);
    }
  });
  window.addEventListener("hashchange", function () {
    var c = cardFor(location.hash);
    if (c) show(c);
  });

  // An anchor's target scrolls in below the sticky header, whatever its height.
  function headerPad() {
    var h = document.querySelector("header");
    var sticky = h && getComputedStyle(h).position === "sticky";
    document.documentElement.style.scrollPaddingTop = sticky ? h.offsetHeight + 8 + "px" : "";
  }
  window.addEventListener("resize", headerPad);

  // ---- Lane actions (Decisions, its stuck replies to GitHub among them) ----
  var nonces = {}; // card key and kind -> {body, nonce}: what a retry of the same action reuses
  var acts = {};   // card key -> {node, final, id}: the status row and its event
  var drafts = {}, picks = {}; // card key -> typed text, and {decision, n}
  var chosen = {}; // form key -> {select name: value}, for the New task form
  var confirms = {}; // card key -> the discard confirm step: {open, text}
  var offline = false;
  function actSecret() {
    try { return localStorage.getItem("ak_dash_secret"); } catch (e) { return null; }
  }
  function actForms() { return Array.prototype.slice.call(document.querySelectorAll("main[data-act] form.acts")); }
  function nonce() {
    var b = new Uint8Array(16);
    crypto.getRandomValues(b);
    return Array.prototype.map.call(b, function (x) { return (x < 16 ? "0" : "") + x.toString(16); }).join("");
  }
  // prRef and reviewAsk copy newtask.go's: a PR named in a task, and a task
  // that only asks for a review of one PR.
  var prRef = /https?:\/\/[^\s<>]+\/pull\/\d+\/?|\b(?:pr|pull request)\s*#?\d+\b|#\d+\b/gi;
  var reviewAsk = new RegExp("^\\s*(?:please\\s+)?review\\s+(?:this\\s+pr:?\\s+)?(" + prRef.source + ")\\s*[.!]?\\s*$", "i");
  // prOf reads a PR reference: its number, and whether it's a link to a
  // repo other than origin. It's null for a link supervisor.ParsePR can't
  // read, one not shaped host/owner/repo/pull/N.
  function prOf(ref, origin) {
    ref = ref.replace(/\/$/, "");
    var u = /^https?:\/\/([^\/]+)\/([^\/]+\/[^\/]+)\/pull\/(\d+)$/i.exec(ref);
    if (!u) {
      var n = /:\/\//.test(ref) ? null : /\d+$/.exec(ref);
      return n ? { n: n[0], other: false } : null;
    }
    var key = u[1].toLowerCase() + "/" + u[2];
    return { n: u[3], other: !!origin && key.toLowerCase() !== origin.toLowerCase() };
  }
  // startsLine says under the New task form's text what Start will start,
  // as newtask.go's review decides it.
  function startsLine(f) {
    var line = f.querySelector(".starts"), kind = f.querySelector("select[name=kind]");
    if (!line || !kind) return;
    var ta = f.querySelector("textarea"), text = ta.value.trim(), repo = f.querySelector("select[name=repo]");
    var opt = repo.options[repo.selectedIndex], origin = opt ? opt.dataset.origin : "", say = "";
    ta.placeholder = kind.value === "review" ? "Which PR? Give its number or link." : "What should the worker do?";
    if (kind.value === "review") {
      var refs = /^\d+$/.test(text) ? [text] : text.match(prRef) || [];
      var pr = refs.length === 1 ? prOf(refs[0], origin) : null;
      if (!text) say = "";
      else if (!pr) say = "Name the one PR to review, by its number or link.";
      else if (pr.other) say = "That PR isn't on " + repo.value + "'s origin, so it can't be reviewed here.";
      else say = "Starts a review of PR " + pr.n + ".";
    } else if (text) {
      var m = reviewAsk.exec(text), asked = m && prOf(m[1], origin);
      if (asked && !asked.other) say = "Starts a review of PR " + asked.n + ".";
      else if (kind.value === "report") say = "Starts a report: the worker looks into it and changes nothing.";
      else say = "Starts a dev task: the worker makes the change on its own branch.";
    }
    line.textContent = say;
  }
  // setupActs shows each card's form and puts back what a refetch reset.
  function setupActs() {
    var main = document.querySelector("main[data-act]");
    if (!main) return;
    var on = main.dataset.act === "on" && !!actSecret() && !offline;
    main.querySelectorAll(".nojs").forEach(function (e) { e.hidden = true; });
    actForms().forEach(function (f) {
      var key = f.dataset.key, a = acts[key], busy = !!(a && !a.final);
      f.hidden = false;
      var ta = f.querySelector("textarea");
      if (ta && key in drafts && ta.value !== drafts[key]) ta.value = drafts[key];
      Object.keys(chosen[key] || {}).forEach(function (n) {
        var s = f.querySelector('select[name="' + n + '"]');
        if (s && s.querySelector('option[value="' + CSS.escape(chosen[key][n]) + '"]')) s.value = chosen[key][n];
      });
      if (f.dataset.post) startsLine(f);
      var c = confirms[key], box = f.querySelector(".confirm");
      if (c && box) {
        box.hidden = !c.open;
        box.querySelector("input").value = c.text;
      }
      var p = picks[key];
      if (p && p.decision === f.dataset.decision) {
        var r = f.querySelector('input[type=radio][value="' + p.n + '"]');
        if (r) r.checked = true;
      }
      var msg = f.querySelector(".actmsg");
      if (a && msg.firstChild !== a.node) msg.replaceChildren(a.node);
      // Later sends nothing, so it stays on (captain.js).
      f.querySelectorAll("button:not([data-later]), input, textarea, select").forEach(function (c) { c.disabled = !on || busy; });
    });
  }
  function say(f, text) {
    var p = document.createElement("p");
    p.className = "evt refused";
    p.textContent = text;
    acts[f.dataset.key] = { node: p, final: true };
    announce(text);
    setupActs();
  }
  // showEvent puts an event's status fragment under its card, and asks
  // again until it's final.
  function showEvent(key, html) {
    var doc = new DOMParser().parseFromString(html, "text/html");
    var ev = doc.querySelector(".evt[data-event]");
    if (!ev) throw new Error("no event");
    var final = ev.hasAttribute("data-final"), id = ev.dataset.event;
    acts[key] = { node: document.importNode(ev, true), final: final, id: id };
    announce(ev.textContent.trim());
    if (final) {
      Object.keys(nonces).forEach(function (k) { if (k.indexOf(key + " ") === 0) delete nonces[k]; });
      delete picks[key]; // a refused answer's card shows the new question, and its pick goes
      if (ev.dataset.state === "applied") {
        delete drafts[key];
        delete confirms[key];
        var ta = document.querySelector('main[data-act] form.acts[data-post][data-key="' + key + '"] textarea');
        if (ta) ta.value = ""; // a started task's form is ready for the next one
      }
    } else {
      setTimeout(function () { poll(key, id); }, 1000);
    }
    setupActs();
  }
  function poll(key, id) {
    var a = acts[key];
    if (!a || a.id !== id || a.final) return;
    fetch("/events/" + id, { credentials: "same-origin" }).then(function (r) {
      if (!r.ok) throw new Error("status " + r.status);
      return r.text();
    }).then(function (html) { showEvent(key, html); }).catch(function () {
      setTimeout(function () { poll(key, id); }, 3000);
    });
  }
  function act(f, kind) {
    var key = f.dataset.key, body = new URLSearchParams(), ta = f.querySelector("textarea");
    var text = ta ? ta.value : "";
    if (f.dataset.post) { // the New task form: its fields as they are
      if (!text.trim()) return say(f, "Say what the worker should do first.");
      f.querySelectorAll("select, textarea, input[type=hidden]").forEach(function (c) { body.set(c.name, c.value); });
      return post(f, f.dataset.post, key, kind, body);
    }
    var pick = f.querySelector("input[type=radio]:checked");
    // In a Captain-style form a choice with an empty value is "Write your own":
    // the checked choice decides, and a fixed note sends its own text.
    if (f.querySelector('input[type=radio][value=""]') && pick && pick.value !== "") text = pick.dataset.note || "";
    body.set("kind", kind);
    // An outbox form has no lane: its event names it.
    if (f.dataset.lane !== undefined) body.set("lane", f.dataset.lane);
    if (f.dataset.atMove !== undefined) body.set("at_move", f.dataset.atMove);
    if (kind === "answer") {
      body.set("decision", f.dataset.decision);
      if (text.trim()) body.set("text", text);
      else if (pick && pick.value) body.set("pick", pick.value);
      else return say(f, "Pick an answer or type one.");
    } else if (kind === "steer") {
      if (!text.trim()) return say(f, "Type a note for the worker first.");
      body.set("text", text);
    } else if (kind === "redrive" || kind === "mark_sent") {
      body.set("event", f.dataset.event || "");
      if (kind === "mark_sent") body.set("effect", f.dataset.effect || "");
    } else if (kind === "discard") {
      body.set("confirm", f.querySelector("input[name=confirm]").value);
    }
    post(f, "/lanes/act", key, kind, body);
  }
  // post sends a form's body with its nonce to url, and shows the event it
  // lands on. A retry reuses the nonce only for the same action. An edited
  // note, another pick or another task is a new action with a nonce of its
  // own, so the server never hands back the first one's event as the edit's.
  function post(f, url, key, kind, body) {
    var nk = key + " " + kind, sent = body.toString();
    if (!nonces[nk] || nonces[nk].body !== sent) nonces[nk] = { body: sent, nonce: nonce() };
    body.set("nonce", nonces[nk].nonce);
    var p = document.createElement("p");
    p.className = "evt pending";
    p.textContent = "Sending.";
    acts[key] = { node: p, final: false };
    setupActs();
    fetch(url, { method: "POST", credentials: "same-origin", body: body,
      headers: { "X-Ak-Dash": actSecret() || "" } }).then(function (r) {
      return r.text().then(function (t) {
        // /lanes/act's own refusals queued nothing, so the next try gets a
        // fresh nonce. A redirected reply is the event's status: it queued.
        if (!r.redirected && r.status === 403) {
          delete nonces[nk];
          return say(f, "Not sent: ak dash refused the request. Reload from the address ak dash printed.");
        }
        if (!r.redirected && (r.status === 400 || r.status === 409 || r.status === 503)) {
          delete nonces[nk];
          return say(f, t);
        }
        if (!r.ok) throw new Error(t || "status " + r.status);
        showEvent(key, t);
      });
    }).catch(function (e) {
      // The nonce stays, so trying again can't make a second event.
      say(f, "Not sure it was sent (" + e.message + "). Try again: the same action can't be sent twice.");
    });
  }
  document.addEventListener("click", function (e) {
    var b = e.target.closest("main[data-act] form.acts button");
    if (!b || b.disabled || b.hasAttribute("data-later")) return;
    var f = b.closest("form.acts"), ask = b.dataset.ask;
    if (ask) {
      var c = f.querySelector(".confirm");
      c.hidden = ask !== "discard";
      confirms[f.dataset.key] = { open: !c.hidden, text: c.querySelector("input").value };
      if (!c.hidden) c.querySelector("input").focus();
      return;
    }
    if (b.dataset.event) f.dataset.event = b.dataset.event;
    act(f, b.dataset.kind);
  });
  document.addEventListener("input", function (e) {
    var f = e.target.closest && e.target.closest("main[data-act] form.acts");
    if (!f) return;
    if (e.target.matches("textarea")) drafts[f.dataset.key] = e.target.value;
    if (e.target.matches("input[name=confirm]")) confirms[f.dataset.key] = { open: true, text: e.target.value };
    if (f.dataset.post) startsLine(f);
  });
  document.addEventListener("change", function (e) {
    var f = e.target.closest && e.target.closest("main[data-act] form.acts");
    if (f && e.target.matches("input[type=radio]")) picks[f.dataset.key] = { decision: f.dataset.decision, n: e.target.value };
    if (f && e.target.matches("select")) (chosen[f.dataset.key] = chosen[f.dataset.key] || {})[e.target.name] = e.target.value;
    if (f && f.dataset.post) startsLine(f);
  });
  document.addEventListener("submit", function (e) {
    if (e.target.matches("form.acts")) e.preventDefault(); // Enter in the confirm box
  });
  document.addEventListener("ak:swapped", setupActs);

  // ---- Refetch ----

  // keep carries into a swapped-in element what the swap mustn't reset:
  // each <details> the user opened or closed, matched by its own id or its
  // card's, and the Landed note's pop. A note that names the same lane is
  // marked seen, so it doesn't play again.
  // A quote's "Read the rest" fold has no id: it is keyed by its holder's
  // and its place among the holder's folds.
  function detailsKey(d) {
    var card = d.parentElement, at;
    if (d.id) return d.id;
    if (card && card.matches("article[id]")) return card.id;
    at = d.matches("details.more") && card && card.closest("[id]");
    return at ? at.id + "/more" + Array.prototype.indexOf.call(at.querySelectorAll("details.more"), d) : "";
  }
  function keep(old, fresh) {
    var open = {};
    old.querySelectorAll("details").forEach(function (d) { var k = detailsKey(d); if (k) open[k] = d.open; });
    fresh.querySelectorAll("details").forEach(function (d) { var k = detailsKey(d); if (k in open) d.open = open[k]; });
    var was = old.querySelector("#landed"), is = fresh.querySelector("#landed");
    if (was && is && was.dataset.lane === is.dataset.lane) is.classList.add("seen");
  }
  // focusOf notes the focused field in a live element, so a swap can put
  // back its focus, selection and scroll. The swap makes a new field, found
  // again by its nearest holder with an id, its tag and name, and its place
  // among the holder's fields like it.
  function focusOf() {
    var el = document.activeElement;
    if (!el || !el.matches("input, textarea") || !el.closest("[data-live]")) return null;
    var holder = el.parentElement.closest("[id]");
    if (!holder) return null;
    var sel = el.localName + (el.name ? '[name="' + CSS.escape(el.name) + '"]' : "");
    var f = { id: holder.id, sel: sel, at: Array.prototype.indexOf.call(holder.querySelectorAll(sel), el), top: el.scrollTop };
    try { f.start = el.selectionStart; f.end = el.selectionEnd; f.dir = el.selectionDirection; } catch (e) {}
    return f;
  }
  function refocus(f) {
    var holder = f && $(f.id), el = holder && holder.querySelectorAll(f.sel)[f.at];
    if (!el || el === document.activeElement) return;
    el.focus({ preventScroll: true });
    if (f.start != null) try { el.setSelectionRange(f.start, f.end, f.dir); } catch (e) {}
    el.scrollTop = f.top;
  }
  // A swap waits while an IME composition is open, since it would end it.
  var composing = false, held = false;
  document.addEventListener("compositionstart", function () { composing = true; });
  document.addEventListener("compositionend", function () {
    composing = false;
    if (held) { held = false; refetch(); }
  });

  var fetching = false, again = false, retry = null, delay = 1000;
  var applied = now(); // when the page last applied a snapshot

  // backoff doubles a retry delay up to 30 seconds.
  function backoff(d) { return Math.min(d * 2, 30000); }

  function refetch() {
    if (fetching) { again = true; return; }
    clearTimeout(retry);
    fetching = true;
    fetch(location.pathname + location.search, { credentials: "same-origin" }).then(function (r) {
      if (!r.ok) throw new Error("status " + r.status);
      return r.text();
    }).then(function (html) {
      if (composing) { held = true; return; }
      var doc = new DOMParser().parseFromString(html, "text/html");
      var was = openCards(), focus = focusOf();
      doc.querySelectorAll("[data-live][id]").forEach(function (fresh) {
        var old = $(fresh.id);
        if (!old) return;
        fresh = document.importNode(fresh, true);
        keep(old, fresh);
        old.replaceWith(fresh);
      });
      body.dataset.gen = doc.body.dataset.gen;
      skew = now() - Number(doc.body.dataset.now || now());
      applied = now();
      $("stream").querySelector(".age").dataset.at = doc.body.dataset.now;
      setupCards(was);
      document.dispatchEvent(new Event("ak:swapped")); // a tab's own script redraws its state
      refocus(focus);
      $("stale").hidden = true;
      delay = 1000;
      status();
    }).catch(function () {
      $("stale").hidden = false;
      if (document.hidden) return; // showing again listens, and that refetches
      retry = setTimeout(refetch, delay);
      delay = backoff(delay);
    }).then(function () {
      fetching = false;
      if (again) { again = false; refetch(); }
    });
  }

  // ---- The stream and the live dot ----
  var abort = null, reconnect = null, streamDelay = 1000;
  var lastPing = 0; // when the stream last sent anything, 0 before it ever did
  var wasOffline = false;

  // status redraws the panel's stream line, the header dot and the offline
  // banner. The dot shows the worse of the stream and the supervisor's tick:
  // hollow offline, amber when either is degraded, else a pulsing green.
  function status() {
    var quiet = now() - (lastPing || applied);
    var st = $("stream"), word = $("stream-w"), tick = $("tick");
    var state = quiet > 30 ? "offline" : !lastPing && quiet <= 5 ? "connecting…" : quiet <= 5 ? "live" : "reconnecting…";
    st.className = state === "offline" ? "off" : state === "reconnecting…" ? "warn" : "";
    st.firstChild.className = "dot" + (state === "offline" || state === "connecting…" ? " off" : state === "reconnecting…" ? " warn" : "");
    word.textContent = state.charAt(0).toUpperCase() + state.slice(1);
    var off = state === "offline";
    $("offline").hidden = !off;
    if (off !== offline) {
      offline = off;
      setupActs();
      if (off) document.dispatchEvent(new Event("ak:offline")); // a tab's own script frees what waits on a refetch
    }
    if (off) {
      $("offline-age").textContent = ago((lastPing || applied) - skew);
      // While offline the tick age isn't judged, since the page can't read it.
      if (tick && !tick.dataset.unjudged) {
        tick.dataset.unjudged = "1";
        tick.className = "";
        var dot = document.createElement("span");
        dot.className = "dot off";
        tick.replaceChildren(dot, "The factory's check-in isn't judged while offline");
      }
    }
    if (wasOffline && !off) refetch(); // brings back the tick and everything else
    wasOffline = off;
    var ts = tick ? tick.dataset.state : "";
    var late = ts === "late" || ts === "stuck" || ts === "none";
    $("dot").className = "dot " + (off ? "off" : late || state === "reconnecting…" ? "warn" : state === "live" ? "pulse" : "off");
    announce(off ? "offline, buttons off" : state === "reconnecting…" ? "reconnecting" : state !== "live" ? "" :
      ts === "stuck" ? "supervisor stuck" : ts === "none" ? "no supervisor" : "live");
  }

  function listen() {
    if (abort || document.hidden) return;
    var ctl = new AbortController();
    abort = ctl;
    fetch("/stream", { credentials: "same-origin", signal: ctl.signal }).then(function (r) {
      if (!r.ok || !r.body) throw new Error("status " + r.status);
      var reader = r.body.getReader(), dec = new TextDecoder(), buf = "";
      function read() {
        return reader.read().then(function (c) {
          if (c.done) throw new Error("stream ended");
          buf += dec.decode(c.value, { stream: true });
          streamDelay = 1000; // reset only once the stream has sent something
          lastPing = now();
          var i;
          while ((i = buf.indexOf("\n\n")) >= 0) {
            var ev = buf.slice(0, i);
            buf = buf.slice(i + 2);
            if (ev.indexOf("data: ") === 0 && ev.slice(6) !== body.dataset.gen) refetch();
          }
          status();
          return read();
        });
      }
      return read();
    }).catch(function () {
      if (abort !== ctl) return; // paused on purpose
      abort = null;
      reconnect = setTimeout(listen, streamDelay);
      streamDelay = backoff(streamDelay);
    });
  }

  // A tab's own script asks for a refetch after an action is refused.
  document.addEventListener("ak:refetch", refetch);

  // One stream per visible page: browsers allow about six connections per
  // host, so a hidden tab lets go of its stream and listens again when it
  // shows. The first event on the new stream brings it up to date.
  document.addEventListener("visibilitychange", function () {
    if (document.hidden) {
      clearTimeout(reconnect);
      clearTimeout(retry); // the new stream's first event refetches if needed
      if (abort) { var ctl = abort; abort = null; ctl.abort(); }
    } else {
      lastPing = 0;
      applied = now();
      listen();
    }
  });

  headerPad(); // before setupCards, so an anchored card lands below the sticky header
  setupCards(null);
  setupActs();
  tickAges();
  status();
  setInterval(function () { tickAges(); status(); }, 1000);
  listen();
})();
