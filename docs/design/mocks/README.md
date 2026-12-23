# Dashboard mocks

Static HTML mocks for the [`ak dash`](../dashboard.md) pages. Open any file in a browser. They hold sample data only.

| Mock | Page | Status |
|---|---|---|
| [decisions.html](decisions.html) | Decisions, the home page | Approved |
| [memory.html](memory.html) | Memory | Approved |
| [map.html](map.html) | Map, later and optional | Approved |
| [lanes.html](lanes.html) | Lanes (phase 6): the flow board, who owes the next move, the lane page | Draft, awaiting approval |
| [admin.html](admin.html) | Admin (phase 7): supervisor, workers, failures, outbox, cost placeholder | Draft, awaiting approval |

Every mock links [dash.css](dash.css). The drafts add their own rules in [lanes.css](lanes.css) and [admin.css](admin.css) and use no inline styles, since the real page's CSP allows styles from `'self'` only. The approved files stay as the user approved them. Lanes and Admin wait for approval before their phases start.

## For the build

These are known gaps in the approved files. Fix them in the real pages, not in the mocks.

- At 390 px the tables in memory.html are wider than the screen.
- map.html and memory.html use inline `style`, which the CSP forbids.
- At phone width the tabs, the PR link in a card's meta line, the radio buttons and the card buttons are under 44 px tall. The drafts raise their own links and buttons to 44 px. The lane page's decision card is the approved card, so it keeps the approved sizes.
