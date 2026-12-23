// ak dash's page script. The login page hands it the action secret, which
// it keeps for the X-Ak-Dash header every action will send.
(function () {
  "use strict";
  var secret = document.body.dataset.secret;
  if (!secret) return;
  try { localStorage.setItem("ak_dash_secret", secret); } catch (e) {}
  location.replace("/");
})();
