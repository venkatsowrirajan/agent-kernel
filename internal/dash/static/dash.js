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
// On Decisions it folds the cards. The page arrives with every card open
// and every toggle hidden, so with scripts off nothing is folded and no
// button shows that does nothing.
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

  // ---- Folding (Decisions) ----
  var phone = window.matchMedia("(max-width:860px)");
  function cards() { return Array.prototype.slice.call(document.querySelectorAll("article.dc")); }
  function tog(card) { return card.querySelector("button.tog"); }
  function set(btn, open) {
    if (!btn) return;
    btn.setAttribute("aria-expanded", open ? "true" : "false");
    var c = $(btn.getAttribute("aria-controls"));
    if (c) c.hidden = !open;
  }
  // On a phone, opening one card folds the others. Folding the cards above
  // moves this one, so the page scrolls back by the same amount and the
  // opened card stays on screen. Near the end of the page it can still move.
  function openCard(card) {
    if (phone.matches) {
      var top = card.getBoundingClientRect().top;
      cards().forEach(function (c) { if (c !== card) set(tog(c), false); });
      window.scrollBy(0, card.getBoundingClientRect().top - top);
    }
    set(tog(card), true);
    var g = card.closest(".group");
    if (g) set(g.querySelector("button.gtog"), true);
  }
  function cardFor(href) {
    var id;
    try { id = decodeURIComponent(href.replace(/^#/, "")); } catch (e) { return null; }
    var c = id && $(id);
    return c && c.matches("article.dc") ? c : null;
  }
  function show(card) { openCard(card); card.scrollIntoView(); }

  // setupFolds moves each heading's text into its toggle and folds the
  // cards. was holds the fold state from before a refetch, so a swap keeps
  // what the user opened. A card that's new follows data-start-open.
  function setupFolds(was) {
    document.querySelectorAll("button.tog,button.gtog").forEach(function (b) {
      var h = b.parentNode;
      while (h.firstChild !== b) b.appendChild(h.firstChild);
      b.hidden = false;
    });
    document.querySelectorAll(".toolbar .fold").forEach(function (f) { f.hidden = !cards().length; });
    cards().forEach(function (c) {
      var open = was && c.id in was.cards ? was.cards[c.id] : c.hasAttribute("data-start-open");
      set(tog(c), open);
    });
    if (was) {
      document.querySelectorAll("button.gtog").forEach(function (b) {
        if (b.getAttribute("aria-controls") in was.groups) set(b, was.groups[b.getAttribute("aria-controls")]);
      });
    } else {
      var c = cardFor(location.hash);
      if (c) show(c);
    }
  }
  function foldState() {
    var s = { cards: {}, groups: {} };
    cards().forEach(function (c) { s.cards[c.id] = tog(c).getAttribute("aria-expanded") === "true"; });
    document.querySelectorAll("button.gtog").forEach(function (b) {
      s.groups[b.getAttribute("aria-controls")] = b.getAttribute("aria-expanded") === "true";
    });
    return s;
  }

  document.addEventListener("click", function (e) {
    var t = e.target.closest("button.tog");
    if (t) {
      if (t.getAttribute("aria-expanded") === "true") set(t, false); else openCard(t.closest("article.dc"));
      return;
    }
    var g = e.target.closest("button.gtog");
    if (g) { set(g, g.getAttribute("aria-expanded") !== "true"); return; }
    var all = e.target.closest("button[data-all]");
    if (all) {
      var open = all.getAttribute("data-all") === "open";
      cards().forEach(function (c) { set(tog(c), open); });
      if (open) document.querySelectorAll("button.gtog").forEach(function (b) { set(b, true); });
      return;
    }
    // An in-page link to a card opens it, even when the address already names it.
    var a = e.target.closest('a[href^="#"]');
    var target = a && cardFor(a.getAttribute("href"));
    if (target) {
      if (location.hash === a.getAttribute("href")) e.preventDefault();
      show(target);
      return;
    }
    // A click on the summary's background, away from its links and buttons, toggles the card.
    var sum = e.target.closest(".dc .sum");
    if (sum && !e.target.closest("a,button,input,label,textarea")) tog(sum.closest("article.dc")).click();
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

  // ---- Refetch ----

  // keep carries into a swapped-in element what the swap mustn't reset:
  // each <details> the user opened or closed, matched by its own id or its
  // card's, and the Landed note's pop. A note that names the same lane is
  // marked seen, so it doesn't play again.
  function detailsKey(d) {
    var card = d.parentElement;
    return d.id || (card && card.matches("article[id]") ? card.id : "");
  }
  function keep(old, fresh) {
    var open = {};
    old.querySelectorAll("details").forEach(function (d) { var k = detailsKey(d); if (k) open[k] = d.open; });
    fresh.querySelectorAll("details").forEach(function (d) { var k = detailsKey(d); if (k in open) d.open = open[k]; });
    var was = old.querySelector("#landed"), is = fresh.querySelector("#landed");
    if (was && is && was.dataset.lane === is.dataset.lane) is.classList.add("seen");
  }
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
      var doc = new DOMParser().parseFromString(html, "text/html");
      var was = foldState();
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
      setupFolds(was);
      document.dispatchEvent(new Event("ak:swapped")); // a tab's own script redraws its state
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
    if (off) {
      $("offline-age").textContent = ago((lastPing || applied) - skew);
      // While offline the tick age isn't judged, since the page can't read it.
      if (tick && !tick.dataset.unjudged) {
        tick.dataset.unjudged = "1";
        tick.className = "";
        var dot = document.createElement("span");
        dot.className = "dot off";
        tick.replaceChildren(dot, "Supervisor · tick age not judged while offline");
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

  headerPad(); // before setupFolds, so an anchored card lands below the sticky header
  setupFolds(null);
  tickAges();
  status();
  setInterval(function () { tickAges(); status(); }, 1000);
  listen();
})();
