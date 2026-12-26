// v2 mocks. A separate file, since the real page's CSP allows no inline script.
// Cards open and close as <details>, so this file isn't needed for that.
(function () {
  // Mock only: ?theme=dark or ?theme=light forces a theme for screenshots.
  // The real page follows prefers-color-scheme and has no switch.
  var q = new URLSearchParams(location.search);
  var t = q.get('theme');
  if (t === 'dark' || t === 'light') document.documentElement.setAttribute('data-theme', t);

  document.addEventListener('DOMContentLoaded', function () {
    // The card an address's anchor names opens.
    function fromHash() {
      var el = location.hash && document.getElementById(decodeURIComponent(location.hash.slice(1)));
      var d = el && el.querySelector('details');
      if (d) d.open = true;
    }
    fromHash();
    // Mock only: ?open=<card id> opens a card without scrolling, for screenshots.
    var o = q.get('open') && document.getElementById(q.get('open'));
    if (o && o.querySelector('details')) o.querySelector('details').open = true;
    window.addEventListener('hashchange', fromHash);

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
