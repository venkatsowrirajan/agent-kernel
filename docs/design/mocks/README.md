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
- At phone width the tabs, the PR link in a card's meta line, the radio buttons and the card buttons are under 44 px tall. The drafts raise their own tabs, links, filters and buttons to 44 px.
- decisions.html renders a worker's options as plain text outside the quote. The spec quotes the question and its options, so the lane page in lanes.html puts both in one labelled quote and lists the kernel's bars per option below it. The Decisions page should do the same.
- The approved header has a Map tab, which dashboard.md doesn't list yet.
- The drafts' sample data is one snapshot with five decision cards, so their Decisions badge reads 5. decisions.html shows four of them and reads 4.
