// Later on a Decisions card.
//
// Later moves a card to the end of its section and closes it. When it was
// the open card, the next one opens, so the page keeps leading with a
// question. Later is the page's own: it lives in localStorage, sends
// nothing and writes nothing to ak.db. Each one is keyed by the card's id
// and the version it showed (the question's id, or the lane's last move),
// so a card whose item changed comes back to its place. The page works the
// same when storage throws, keeping Later for this page only.
(function () {
  "use strict";
  var KEY = "ak_dash_later";
  // st is {at: {id: n}, seq: n}. An id is the card's id and its version.
  var st = { at: {}, seq: 0 };
  try {
    var saved = JSON.parse(localStorage.getItem(KEY) || "null");
    if (saved && typeof saved === "object") st = { at: saved.at || {}, seq: Number(saved.seq) || 0 };
  } catch (e) {}
  function save() {
    try { localStorage.setItem(KEY, JSON.stringify(st)); } catch (e) {}
  }
  function idOf(card) { return card.id + "|" + card.dataset.version; }
  function cardsOf(list) {
    return Array.prototype.filter.call(list.children, function (c) { return c.matches("article.card[data-version]"); });
  }
  function lists() { return Array.prototype.slice.call(document.querySelectorAll("main.cap .list")); }

  // order moves each list's later cards to its end, in the order they were
  // put off. With clean it forgets the ones the page no longer shows.
  function order(clean) {
    var here = {};
    lists().forEach(function (list) {
      var later = cardsOf(list).filter(function (c) { here[idOf(c)] = true; return st.at[idOf(c)]; });
      later.sort(function (a, b) { return st.at[idOf(a)] - st.at[idOf(b)]; });
      later.forEach(function (c) { list.appendChild(c); });
    });
    if (!clean || !lists().length) return;
    var changed = false;
    Object.keys(st.at).forEach(function (id) { if (!here[id]) { delete st.at[id]; changed = true; } });
    if (changed) save();
  }
  function face(card) { return card.querySelector(":scope > details"); }

  document.addEventListener("click", function (e) {
    var b = e.target.closest("main.cap [data-later]");
    if (!b) return;
    var card = b.closest("article.card"), list = card.parentElement, was = face(card).open;
    st.at[idOf(card)] = ++st.seq;
    save();
    face(card).open = false;
    order(false);
    var next = cardsOf(list)[0];
    if (was && next && next !== card) {
      face(next).open = true;
      var s = face(next).querySelector("summary");
      s.focus({ preventScroll: true });
      next.scrollIntoView({ block: "nearest" });
    }
  });

  // On load the server opened the first card holding a lane up. When it
  // was put off, the card that is first now opens instead.
  function first() {
    var needs = document.querySelector("main.cap section.red .list");
    var open = needs && cardsOf(needs).filter(function (c) { return face(c).open; })[0];
    order(true);
    if (open && cardsOf(needs)[0] !== open) {
      face(open).open = false;
      face(cardsOf(needs)[0]).open = true;
    }
  }
  document.addEventListener("ak:swapped", function () { order(true); });
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", first);
  else first();
})();
