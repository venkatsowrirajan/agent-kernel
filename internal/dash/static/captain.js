// The Captain tab's queues.
//
// Needs you and Tell a worker each show one card at a time. The server
// renders every card in its order, and this script hides all but the one in
// focus, says "1 of N" and names the next two under "Up next". Sending an
// action brings up the next card once the kernel took it. A refused action
// keeps the card in focus, or brings it back, with the kernel's reason.
//
// Later moves the focused card to the Skipped tray, and "Back to queue"
// puts it at the end. A skip is the page's own: it lives in localStorage,
// sends nothing and writes nothing to ak.db. Each skip is keyed by the
// card's key and the version it showed (the question's id, or the lane's
// last move, plus a Tell card's newest note from here), so a card whose item
// changed comes back on its own. Another tab's skips are read in as they're
// saved. The page works the same when storage throws, keeping skips for
// this page only.
//
// dash.js sends the actions, as it does for Decisions cards, and tells this
// script each event's state with "ak:event".
(function () {
  "use strict";
  var KEY = "ak_dash_skips";
  // st is {skip: {id: 1}, back: {id: n}, seq: n}. An id is the deck, the
  // card's key and its version.
  var st = { skip: {}, back: {}, seq: 0 };
  function parse(raw) {
    var saved = JSON.parse(raw || "null");
    if (!saved || typeof saved !== "object") return null;
    return { skip: saved.skip || {}, back: saved.back || {}, seq: Number(saved.seq) || 0 };
  }
  try { st = parse(localStorage.getItem(KEY)) || st; } catch (e) {}
  function save() {
    try { localStorage.setItem(KEY, JSON.stringify(st)); } catch (e) {}
  }
  // Another tab saved its skips: take them, so this page's next save
  // doesn't write over them. Render only: this page's cards can be older
  // than that tab's, so pruning here could drop a skip it just made.
  window.addEventListener("storage", function (e) {
    if (e.key !== KEY) return;
    try { st = parse(e.newValue) || { skip: {}, back: {}, seq: 0 }; } catch (err) { return; }
    renderAll(false);
  });
  var sent = {}; // ids this page acted on, gone from the queue until their item changes
  // again holds the keys of cards this page acted on, in order. One that
  // comes back with a new version, such as a Tell card once its note is
  // sent, goes to the end of its queue.
  var again = {}, seqAgain = 0;

  function idOf(card) {
    var deck = card.closest(".queue");
    return (deck ? deck.dataset.deck : "") + "|" + card.dataset.key + "|" + card.dataset.version;
  }
  function decks() { return Array.prototype.slice.call(document.querySelectorAll("main.cap .queue")); }
  function cardsOf(deck) { return Array.prototype.slice.call(deck.querySelectorAll(".stack > article.key")); }

  // prune forgets skips of cards the page no longer shows, so storage
  // doesn't grow and a changed card isn't held by its old version. It runs
  // only on this page's own load and refetch.
  function prune() {
    var here = {};
    decks().forEach(function (d) { cardsOf(d).forEach(function (c) { here[idOf(c)] = true; }); });
    var changed = false;
    ["skip", "back"].forEach(function (k) {
      Object.keys(st[k]).forEach(function (id) {
        if (!here[id]) { delete st[k][id]; changed = true; }
      });
    });
    if (changed) save();
  }

  function render(deck) {
    var all = cardsOf(deck), queue = [], back = [], later = [], skipped = [];
    all.forEach(function (c) {
      var id = idOf(c);
      if (sent[id]) return;
      if (st.skip[id]) skipped.push(c);
      else if (st.back[id]) back.push(c);
      else if (again[c.dataset.key]) later.push(c);
      else queue.push(c);
    });
    back.sort(function (a, b) { return st.back[idOf(a)] - st.back[idOf(b)]; });
    later.sort(function (a, b) { return again[a.dataset.key] - again[b.dataset.key]; });
    queue = queue.concat(back, later);
    all.forEach(function (c) { c.hidden = c !== queue[0]; });

    var pos = deck.querySelector(".pos");
    if (queue.length) {
      var b = document.createElement("b");
      b.textContent = "1";
      pos.replaceChildren(b, " of " + queue.length);
    } else {
      pos.textContent = skipped.length ? skipped.length + " skipped" : all.length ? "all done" : pos.textContent;
    }
    var next = queue.slice(1, 3).map(function (c) { return c.dataset.title; });
    deck.querySelector(".upnext").textContent = next.length ? "Up next: " + next.join(" · ") : "";

    var tray = deck.querySelector(".tray");
    var items = skipped.map(function (c) {
      var li = document.createElement("li"), t = document.createElement("span"), btn = document.createElement("button");
      t.className = "t";
      t.textContent = c.dataset.title;
      btn.type = "button";
      btn.className = "quiet";
      btn.dataset.back = idOf(c);
      btn.textContent = "Back to queue";
      li.append(t, btn);
      return li;
    });
    tray.querySelector("ul").replaceChildren.apply(tray.querySelector("ul"), items);
    tray.querySelector(".tn").textContent = String(items.length);
    tray.hidden = items.length === 0;
  }
  function renderAll(clean) {
    if (!decks().length) return; // nothing read yet: keep every skip
    if (clean) prune();
    decks().forEach(render);
  }
  function focusQueue(deck) {
    var c = cardsOf(deck).filter(function (c) { return !c.hidden; })[0];
    var h = c ? c.querySelector(".ct") : deck.querySelector("h2");
    if (h) { h.tabIndex = -1; h.focus({ preventScroll: true }); }
  }

  document.addEventListener("click", function (e) {
    var later = e.target.closest("main.cap article.key [data-later]");
    if (later) {
      var card = later.closest("article.key"), id = idOf(card);
      st.skip[id] = 1;
      delete st.back[id];
      save();
      render(card.closest(".queue"));
      focusQueue(card.closest(".queue"));
      return;
    }
    var back = e.target.closest("main.cap .tray [data-back]");
    if (back) {
      var bid = back.dataset.back, deck = back.closest(".queue");
      delete st.skip[bid];
      st.back[bid] = ++st.seq;
      save();
      render(deck);
      return;
    }
    var done = e.target.closest("main.cap article.key a[data-done]");
    if (done) {
      // Opening the PR is the card's action: the next card is up when you come back.
      var dc = done.closest("article.key");
      sent[idOf(dc)] = true;
      again[dc.dataset.key] = ++seqAgain;
      setTimeout(function () { render(dc.closest(".queue")); }, 0);
    }
  });

  // An event the kernel took (pending, queued or applied) brings up the
  // next card after a beat, so the sent line shows first. A refusal, a
  // failure or a change that did nothing keeps the card, or brings it back,
  // with its reason.
  var timers = {}; // card key -> the timer that moves past it
  var moved = {}; // the events whose card this page moved past, once each
  document.addEventListener("ak:event", function (e) {
    var d = e.detail || {};
    if (["pending", "queued", "applied"].indexOf(d.state) < 0) {
      clearTimeout(timers[d.key]);
      delete timers[d.key];
      delete again[d.key];
      var back = false;
      Object.keys(sent).forEach(function (id) {
        if (id.split("|")[1] === d.key) { delete sent[id]; back = true; }
      });
      if (back) renderAll(false);
      return;
    }
    var card = Array.prototype.slice.call(document.querySelectorAll("main.cap article.key"))
      .filter(function (c) { return c.dataset.key === d.key; })[0];
    // An event moves past its card once: its later states, after the card
    // came back with a new version, leave the card where it is.
    if (!card || sent[idOf(card)] || timers[d.key] || (d.id && moved[d.id])) return;
    if (d.id) moved[d.id] = true;
    var id = idOf(card);
    timers[d.key] = setTimeout(function () {
      delete timers[d.key];
      sent[id] = true;
      again[d.key] = ++seqAgain;
      var deck = document.querySelector('main.cap .queue[data-deck="' + id.split("|")[0] + '"]');
      if (deck) { render(deck); focusQueue(deck); }
    }, 1200);
  });

  document.addEventListener("ak:swapped", function () { renderAll(true); });
  renderAll(true);
})();
