# Dashboard mocks

Static HTML mocks for the [`ak dash`](../dashboard.md) pages. Open any file in a browser. They hold sample data only, one snapshot shared by every page: two cards block a lane (a worker question, and a check result that went dead on a verifying lane, which can't move until it's redriven), one PR is ready to merge, three lanes are ready for review, and a failed lane, a review-thread reply that went dead on a following lane (which keeps working) and one memory note sit under Housekeeping, so every header reads "2" in red and "7" in grey. A failed lane isn't red, since the user's rule is that done, closed and failed lanes never count as blocking. The PR that is ready to merge has no separate review card.

| Mock | Page | Status |
|---|---|---|
| [decisions.html](decisions.html) | Decisions, the home page, with folded cards that open in place, plus the status strip, the banners and a card's action states. `decisions.js` runs the toggles | Superseded by v2 |
| [memory.html](memory.html) | Memory | Superseded by v2 |
| [lanes.html](lanes.html) | Lanes (phase 6): the flow board, who owes the next move, the lane page with its action bar, Recent block and discard step | Board superseded by v2. The lane page stays phase 6's reference |
| [admin.html](admin.html) | Admin (phase 7): supervisor, workers, failures, outbox, merge recommendations (phase 7b), cost placeholder | Superseded by v2 |

[v2/](v2/README.md) holds the user-approved redesign of the same pages, with less on each card until you open it, a livelier look, light and dark themes, and a font comparison. v2 supersedes these v1 mocks: every tab of `ak dash` is built from v2, so the v1 Decisions, Memory, Lanes board and Admin mocks are history. The one exception is the lane page in [lanes.html](lanes.html#lane), with its action bar, Recent block and discard step. v2 has no lane page, so that stays the reference for phase 6. A v2 card reaches it through the lane id in its open part.

The user approved earlier versions of these mocks, then approved v2 in their place.

Every mock links [dash.css](dash.css), and each page adds its own rules in [lanes.css](lanes.css), [admin.css](admin.css) or [memory.css](memory.css). No mock uses inline styles or inline script, since the real page's CSP allows styles and scripts from `'self'` only. The user dropped the map view, so there is no Map mock.

No mock page scrolls sideways at any width from 320 to 1440 px. The Lanes board scrolls sideways within itself below about 1300 px. At phone widths (up to 860 px in the mocks) every control and link is at least 44 px tall, and no padded link covers another. Above 860 px, card-title links and links in tables keep their 44 px, and only links inside a line of text, such as a card's meta line, fall under WCAG 2.5.8's inline exception. Text meets WCAG AA, and control borders and bar segments meet 3:1.

## For the build

Known gaps, for the real pages rather than the mocks:

- The mocks draw a page with scripts on. With scripts off the page is read-only, and the buttons say actions need JavaScript.
- The lane page's Steer button jumps to a note box. The real page could open the box in place.
- There's no dark mode (`prefers-color-scheme`), and the mocks use seven type sizes (11 to 20 px) that could become four.
- An open Decisions card makes its grid row tall, which leaves gaps beside the folded cards in that row.
- On a phone the primary button sits on the left, near the danger button, not on the thumb side.
- The phone header hides presence ("away until 00:40"), which says whether notifications go out.
- At 1440 px Merged takes a full column for history. It could fold into a count and a link next to PR open.
- Each Lanes card is one `<a>` around the whole card, so a screen reader reads its title, meta and owes line as one long link name. Use `aria-labelledby` on the title.
- Admin repeats "attention recorded, delivery unknown" on every notification row. It could say it once in the heading. The Cost link points at a placeholder.
