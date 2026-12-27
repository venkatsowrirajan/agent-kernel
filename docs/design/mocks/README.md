# Dashboard mocks

Static HTML mocks for the [`ak dash`](../dashboard.md) pages. Open any file in a browser. They hold sample data only.

[v2/](v2/README.md) is the user-approved design. Every tab of `ak dash` is built from it, and its Metrics mock is the reference for the Metrics tab, not built yet. The dashboard's CSS and tests cite its README.

The one v1 mock left is the lane page in [lanes.html](lanes.html#lane), with its action bar, Recent block and discard step. v2 has no lane page and `ak dash` doesn't have one yet, so it stays the reference for that page. A v2 card reaches it through the lane id in its open part. The board at the top of `lanes.html` is the v1 board, which v2 replaced. It links [dash.css](dash.css) and [lanes.css](lanes.css).

The v1 Decisions, Memory and Admin mocks were superseded by v2 and removed. Git history has them.
