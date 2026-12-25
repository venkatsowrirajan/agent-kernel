// Decisions: folds and unfolds the cards and the groups.
// A separate file, since the CSP allows scripts from 'self' only and no inline script.
// The page arrives with every card open and every toggle hidden, so with scripts off
// nothing is folded and no button shows that does nothing. This script moves each
// heading's text into its toggle, reveals the toggles, then folds every card the
// server didn't mark data-start-open, and keeps the card a link points at open.
(function () {
  var phone = window.matchMedia('(max-width:860px)');
  var cards = Array.prototype.slice.call(document.querySelectorAll('article.dc'));

  function set(btn, open) {
    btn.setAttribute('aria-expanded', open ? 'true' : 'false');
    document.getElementById(btn.getAttribute('aria-controls')).hidden = !open;
  }
  function tog(card) { return card.querySelector('button.tog'); }

  // On a phone, opening one card folds the others. On a wider screen several stay open.
  // Folding the cards above moves this one, so the page scrolls back by the same amount
  // and the opened card stays on screen. Near the end of the page it can still move.
  function openCard(card) {
    if (phone.matches) {
      var top = card.getBoundingClientRect().top;
      cards.forEach(function (c) { if (c !== card) set(tog(c), false); });
      window.scrollBy(0, card.getBoundingClientRect().top - top);
    }
    set(tog(card), true);
    var g = card.closest('.group');
    if (g) set(g.querySelector('button.gtog'), true);
  }
  function cardFor(href) {
    var id;
    try { id = decodeURIComponent(href.replace(/^#/, '')); } catch (e) { return null; }
    var c = id && document.getElementById(id);
    return c && c.matches('article.dc') ? c : null;
  }
  function show(card) { openCard(card); card.scrollIntoView(); }

  document.addEventListener('click', function (e) {
    var t = e.target.closest('button.tog');
    if (t) {
      if (t.getAttribute('aria-expanded') === 'true') set(t, false); else openCard(t.closest('article.dc'));
      return;
    }
    var g = e.target.closest('button.gtog');
    if (g) { set(g, g.getAttribute('aria-expanded') !== 'true'); return; }
    var all = e.target.closest('button[data-all]');
    if (all) {
      var open = all.getAttribute('data-all') === 'open';
      cards.forEach(function (c) { set(tog(c), open); });
      if (open) document.querySelectorAll('button.gtog').forEach(function (b) { set(b, true); });
      return;
    }
    // A summary button whose action isn't low risk opens the card and moves focus to that action.
    var go = e.target.closest('button[data-open]');
    if (go) {
      openCard(go.closest('article.dc'));
      document.getElementById(go.getAttribute('data-open')).focus();
      return;
    }
    // An in-page link to a card opens it, even when the address already names that card.
    var a = e.target.closest('a[href^="#"]');
    var target = a && cardFor(a.getAttribute('href'));
    if (target) {
      if (location.hash === a.getAttribute('href')) e.preventDefault();
      show(target);
      return;
    }
    // A click on the summary's background, away from its links and buttons, toggles the card too.
    var sum = e.target.closest('.dc .sum');
    if (sum && !e.target.closest('a,button,input,label,textarea')) tog(sum.closest('article.dc')).click();
  });

  // Each heading's text moves into its toggle, so the title itself is the button.
  document.querySelectorAll('button.tog,button.gtog').forEach(function (b) {
    var h = b.parentNode;
    while (h.firstChild !== b) b.appendChild(h.firstChild);
    b.hidden = false;
  });
  document.querySelectorAll('.toolbar .fold').forEach(function (f) { f.hidden = false; });

  cards.forEach(function (c) { if (!c.hasAttribute('data-start-open')) set(tog(c), false); });

  function fromHash() {
    var c = cardFor(location.hash);
    if (c) show(c);
  }
  fromHash();
  window.addEventListener('hashchange', fromHash);
})();
