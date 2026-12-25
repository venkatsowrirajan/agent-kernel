// Decisions: folds and unfolds the cards and the groups.
// A separate file, since the CSP allows scripts from 'self' only and no inline script.
// The page arrives with every card open, so with scripts off nothing is hidden.
// This script folds every card the server didn't mark data-start-open, and keeps the card a link points at open.
(function () {
  var phone = window.matchMedia('(max-width:860px)');
  var cards = Array.prototype.slice.call(document.querySelectorAll('article.dc'));

  function set(btn, open) {
    btn.setAttribute('aria-expanded', open ? 'true' : 'false');
    document.getElementById(btn.getAttribute('aria-controls')).hidden = !open;
  }
  function tog(card) { return card.querySelector('button.tog'); }

  // On a phone, opening one card folds the others. On a wider screen several stay open.
  function openCard(card) {
    if (phone.matches) cards.forEach(function (c) { if (c !== card) set(tog(c), false); });
    set(tog(card), true);
    var g = card.closest('.group');
    if (g) set(g.querySelector('button.gtog'), true);
  }

  cards.forEach(function (c) { if (!c.hasAttribute('data-start-open')) set(tog(c), false); });

  function fromHash() {
    var id = decodeURIComponent(location.hash.slice(1));
    var c = id && document.getElementById(id);
    if (c && c.matches('article.dc')) openCard(c);
  }
  fromHash();
  window.addEventListener('hashchange', fromHash);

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
    // A click on the summary's background, away from its links and buttons, toggles the card too.
    var sum = e.target.closest('.dc .sum');
    if (sum && !e.target.closest('a,button,input,label,textarea')) tog(sum.closest('article.dc')).click();
  });
})();
