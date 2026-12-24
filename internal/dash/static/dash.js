// ak dash's page script.
//
// The login page hands it the action secret, which it keeps for the
// X-Ak-Dash header every action will send.
//
// Every other page listens on /stream, through fetch so the request carries
// the cookie like any other. The stream sends a generation number whenever
// what a page shows changes. When it differs from the one the page rendered,
// the script refetches the page and swaps in each element marked data-live,
// matched by id. The server escaped that HTML, and DOMParser runs no script.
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

  var gone = document.getElementById("gone");
  var stale = document.getElementById("stale");
  var fetching = false, again = false, retry = null, delay = 1000;

  // backoff doubles a retry delay up to 30 seconds.
  function backoff(d) { return Math.min(d * 2, 30000); }

  function refetch() {
    if (fetching) { again = true; return; }
    clearTimeout(retry);
    fetching = true;
    fetch(location.pathname, { credentials: "same-origin" }).then(function (r) {
      if (!r.ok) throw new Error("status " + r.status);
      return r.text();
    }).then(function (html) {
      var doc = new DOMParser().parseFromString(html, "text/html");
      doc.querySelectorAll("[data-live][id]").forEach(function (fresh) {
        var old = document.getElementById(fresh.id);
        if (old) old.replaceWith(document.importNode(fresh, true));
      });
      body.dataset.gen = doc.body.dataset.gen;
      stale.hidden = true;
      delay = 1000;
    }).catch(function () {
      stale.hidden = false;
      if (document.hidden) return; // showing again listens, and that refetches
      retry = setTimeout(refetch, delay);
      delay = backoff(delay);
    }).then(function () {
      fetching = false;
      if (again) { again = false; refetch(); }
    });
  }

  // One stream per visible page: browsers allow about six connections per
  // host, so a hidden tab lets go of its stream and listens again when it
  // shows. The first event on the new stream brings it up to date.
  var abort = null, reconnect = null, streamDelay = 1000;

  function listen() {
    if (abort || document.hidden) return;
    var ctl = new AbortController();
    abort = ctl;
    fetch("/stream", { credentials: "same-origin", signal: ctl.signal }).then(function (r) {
      if (!r.ok || !r.body) throw new Error("status " + r.status);
      gone.hidden = true;
      var reader = r.body.getReader(), dec = new TextDecoder(), buf = "";
      function read() {
        return reader.read().then(function (c) {
          if (c.done) throw new Error("stream ended");
          buf += dec.decode(c.value, { stream: true });
          streamDelay = 1000; // reset only once the stream has sent something
          var i;
          while ((i = buf.indexOf("\n\n")) >= 0) {
            var ev = buf.slice(0, i);
            buf = buf.slice(i + 2);
            if (ev.indexOf("data: ") === 0 && ev.slice(6) !== body.dataset.gen) refetch();
          }
          return read();
        });
      }
      return read();
    }).catch(function () {
      if (abort !== ctl) return; // paused on purpose
      abort = null;
      gone.hidden = false;
      reconnect = setTimeout(listen, streamDelay);
      streamDelay = backoff(streamDelay);
    });
  }

  document.addEventListener("visibilitychange", function () {
    if (document.hidden) {
      clearTimeout(reconnect);
      clearTimeout(retry); // the new stream's first event refetches if needed
      if (abort) { var ctl = abort; abort = null; ctl.abort(); }
    } else {
      listen();
    }
  });
  listen();
})();
