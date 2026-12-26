// v2 mocks. A separate file, since the real page's CSP allows no inline script.
// Cards open and close as <details>, so this file isn't needed for that.
(function () {
  // Mock only, for screenshots and the font choice:
  //   ?theme=dark or ?theme=light forces a theme. The real page follows
  //   prefers-color-scheme and has no switch.
  //   ?font=b swaps in the second font pairing from fonts.html.
  var q = new URLSearchParams(location.search);
  var root = document.documentElement;
  var t = q.get('theme');
  if (t === 'dark' || t === 'light') root.setAttribute('data-theme', t);
  if (q.get('font') === 'b') root.setAttribute('data-font', 'b');

  // A malformed hash such as "#%E0" makes decodeURIComponent throw, so fall
  // back to the raw text, which simply matches no card.
  function idFrom(hash) {
    var raw = hash.replace(/^#/, '');
    try { return decodeURIComponent(raw); } catch (e) { return raw; }
  }
  function openCard(id) {
    // Only a card's own fold opens, never a <details> inside some other element.
    var el = id && document.getElementById(id);
    var d = el && el.matches('article.card') && el.querySelector(':scope > details');
    if (d) d.open = true;
  }

  document.addEventListener('DOMContentLoaded', function () {
    // The card an address's anchor names opens.
    function fromHash() { openCard(idFrom(location.hash)); }
    fromHash();
    window.addEventListener('hashchange', fromHash);
    // Mock only: ?open=<card id> opens a card without scrolling to it.
    openCard(q.get('open'));

    // Expand all and Collapse all ship hidden, so with scripts off no button does nothing.
    document.querySelectorAll('button[data-all]').forEach(function (b) {
      b.hidden = false;
      b.addEventListener('click', function () {
        var open = b.getAttribute('data-all') === 'open';
        document.querySelectorAll('main .card > details').forEach(function (d) { d.open = open; });
      });
    });
  });
})();
