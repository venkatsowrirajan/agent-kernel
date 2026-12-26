# Dashboard mocks, v2

A calmer take on the [`ak dash`](../../dashboard.md) pages. The rules from the [first mocks](../README.md) stay the same. What changes is how much shows at once: each card's face has its title, one status line and one action, and the rest opens in place on a click or tap. These pages are for review from screenshots. Nothing under `internal/` changes until they're approved.

| Mock | Page |
|---|---|
| [decisions.html](decisions.html) | Decisions: two cards block a lane (a worker question with options, a dead check result), one PR is ready to merge, one PR has a failing read, and Housekeeping has a failed lane and a worker's note |
| [lanes.html](lanes.html) | Lanes: 17 lanes across the eight columns, plus the folded list of older closed ones |
| [memory.html](memory.html) | Memory: an unreviewed worker note, three repo notes (one to check again), a pinned captain note, and two archived notes |
| [admin.html](admin.html) | Admin: supervisor, workers, failures, outbox and notifications |
| [states.html](states.html) | Mock only: the status panel, offline, reconnecting, no supervisor, schema and guards banners, the empty Decisions page and a card after you act |

Every page links [v2.css](v2.css) and [mock.js](mock.js). There's no inline style or script, no web font and no CDN, so each page opens from `file://` and fits the real page's CSP. Fonts come from the system stack: `-apple-system`, `Segoe UI`, Inter when it's installed, then `sans-serif`.

## The look

- Near-white or near-black surfaces, hairline borders and room around things. Each section is one bordered list with hairlines between its rows.
- Two text weights (400 and 600), two greys (`--ink` and `--muted`) and one accent for links and the primary button. Four type sizes: 13, 14, 15 and 20 px.
- Colour shows up only where it means something. Red is the "you are blocking this" text and count, and nothing else. A small dot says live (green), stale or degraded (amber), or off (hollow). Amber text goes with an amber dot. There are no coloured bars or badges anywhere.
- Risk and confidence move off the face into the open card, as one line of words each. A high-risk action keeps a small "high risk" tag on its button.
- The header is just the brand, a live dot and the tabs. The Decisions tab shows a red count of blocking cards and a grey count of the rest, each only when it isn't zero. Tap the dot for the stream's age, the supervisor's last tick and how many lanes are moving.
- The boundary line ("Workers run unsandboxed…") and the shared-host warning move from under the header to the footer of every page. They're still on every page, just out of the way. That's a change from the current spec's placement, so it needs the user's OK.
- Decisions and Memory are one centred column up to 960 px. Lanes keeps its columns: four across from 1000 px, two from 641 px, one on a phone.

## Cards

A card is an `<article>` with a `<details>` for the face and the opened part, and its one action beside it. No script is needed to open or close one. Folded, the title clamps to two lines and the status line to one, so at 1280 px a face is never more than three lines of text plus the action. Open, both show in full. On a phone the action drops to its own row on the right, near the thumb.

`mock.js` adds what `<details>` can't do alone. It opens the card an anchor names, and it shows Expand all and Collapse all, which ship hidden. It also carries two mock-only hooks for screenshots:

- `?theme=dark` or `?theme=light` sets `data-theme` on `<html>`, which forces that theme. The real page has no switch and follows `prefers-color-scheme`.
- `?open=<card id>` opens one card without scrolling to it.

## Where each fact lives

Every fact the current templates (`internal/dash/templates/*.html`) show is still on the same page, at most one click or tap away.

| Fact | Where it lives in v2 |
|---|---|
| Stream live or not, updated age | Header dot. Tap it for the words and age |
| Supervisor tick state and age | Header dot (amber when late or stuck). Tap it for the words and age |
| Lanes moving | Header dot's panel |
| Decisions blocking count, other count | Decisions tab, each only when it isn't zero |
| Boundary line, shared-host warning | Footer of every page |
| Offline, couldn't-refresh, schema and no-supervisor banners | Under the header, as now (see `states.html`) |
| "Read-only for now" line, a card's "Its actions stay in chat" | The buttons-off state in an open card (see `states.html`) |
| Decisions group name, card count | Section heading |
| Group blurb | Dropped as page text. The heading names the group, and each card's status line says what it waits on |
| Expand all, Collapse all | Decisions toolbar |
| Card kind, age, "the lane keeps working" | Face, status line |
| Card risk level | Open card, Risk row. A high-risk action's button carries a tag on the face |
| Title | Face |
| Lane id, repo, PR link or "no PR" | Open card, Lane row |
| Open PR button | Face action |
| Agent (harness), state line, event line | Open card, Worker and Event rows |
| PR read age, stale or failed | Open card, PR read row. A stale or failed read also puts an amber dot and its age on the face |
| Risk and confidence with reasons | Open card, Risk and Confidence rows |
| Kernel lead and quoted question | Open card |
| Worker options, recommended, by whom, worker's pick | Open card, options list |
| Worker's recommendation that isn't an option | Open card, quoted like the question (none in this sample) |
| Each option's risk and confidence | Open card, under each option |
| The merge rule's facts | Open card, under the recommendation |
| The judge's draft | Open card, quoted (none in this sample) |
| Empty Decisions page | `states.html` |
| Repo and agent filters | Lanes toolbar, behind one button that names the current filter |
| Column name and count | Column heading |
| Lane title | Face |
| Who owes the next move and why | Face, status line (shortened if it doesn't fit). The full reason is in the open card's Next move row |
| Lane id, repo, agent, age | Open card |
| "when the supervisor stopped" | Open card, State row (see `states.html`) |
| PR state and read age, or read failed | Open card, PR row. A failed read also shows on the face with an amber dot |
| Review or judge lane serving this one | Open card, Served by row |
| Decision count, link to its card | Face action ("1 decision"), red when it blocks |
| Other closed and done lanes, `ak show` hint | Folded list under the board |
| Admin jump links with counts | Chips under the Admin title |
| Supervisor running, last tick, epoch, schema, dash guards | Supervisor row: the face has the tick, epoch and schema state, the open row has all five |
| Workers count and busy count | Section heading |
| Worker title, lane, agent, repo, age, phase | Face has the title. The open row has the rest |
| Busy and last hook, idle warning | Face, status line, with an amber dot when idle |
| Activity and the worker's note | Open row, quoted |
| Next move | Face, status line |
| Failed lane title, lane, repo, reason, when | Face has the title, reason and age. The open row has the rest and the quote |
| Dead event id, type, lead, attempts, age, lane, error | Face has the id, type, lane title, attempts and age. The open row has the rest |
| Dead event's card | Row action, "Its card" |
| Outbox effect kind, id, lane, state and age, error, result | Face has the kind, lane and state. The open row has the rest |
| "Showing N of M effects" | Section heading |
| Notifications and "delivery unknown" | One list, with "attention recorded, delivery unknown" said once in its heading |
| The intent note | Under the outbox list |

## Contrast

Every pair below meets WCAG AA in both themes: 4.5:1 for text, 3:1 for dots, control borders and other marks. Hairlines (`--line`) only separate rows and aren't counted.

| Pair | Use | Needs | Light | Dark |
|---|---|---|---|---|
| `--ink` on `--bg` | text | 4.5:1 | 17.2:1 | 16.3:1 |
| `--ink` on `--surface` | text | 4.5:1 | 17.8:1 | 15.2:1 |
| `--ink` on `--hover` | text, hovered row or button | 4.5:1 | 16.2:1 | 14.1:1 |
| `--muted` on `--bg` | secondary text | 4.5:1 | 6.0:1 | 7.7:1 |
| `--muted` on `--surface` | secondary text | 4.5:1 | 6.2:1 | 7.2:1 |
| `--muted` on `--hover` | secondary text, hovered | 4.5:1 | 5.7:1 | 6.7:1 |
| `--accent` on `--surface` | links | 4.5:1 | 6.4:1 | 7.6:1 |
| `--accent` on `--bg` | links | 4.5:1 | 6.2:1 | 8.2:1 |
| `--on-accent` on `--accent-fill` | primary button text | 4.5:1 | 6.4:1 | 5.2:1 |
| `--red` on `--surface` | blocking text and counts | 4.5:1 | 5.9:1 | 7.1:1 |
| `--red` on `--bg` | blocking count in the header | 4.5:1 | 5.7:1 | 7.6:1 |
| `--amber-ink` on `--surface` | stale or degraded text | 4.5:1 | 6.7:1 | 9.2:1 |
| `--amber-ink` on `--bg` | stale or degraded text | 4.5:1 | 6.5:1 | 9.9:1 |
| `--on-solid` on `--solid` | buttons-off banner | 4.5:1 | 17.8:1 | 16.3:1 |
| `--green` on `--surface` | live dot | 3:1 | 5.0:1 | 7.4:1 |
| `--green` on `--bg` | live dot in the header | 3:1 | 4.8:1 | 7.9:1 |
| `--amber` on `--surface` | stale dot | 3:1 | 3.8:1 | 7.3:1 |
| `--amber` on `--bg` | stale dot in the header | 3:1 | 3.7:1 | 7.9:1 |
| `--mark` on `--surface` | control borders, hollow dot | 3:1 | 3.5:1 | 4.0:1 |
| `--mark` on `--bg` | textarea border, hollow dot in the header | 3:1 | 3.3:1 | 4.3:1 |
| `--accent-fill` on `--surface` | primary button against the card | 3:1 | 6.4:1 | 3.4:1 |

## Screenshots

Screenshots aren't committed. To take one, use Playwright's headless shell:

```sh
chrome-headless-shell --no-sandbox --hide-scrollbars --window-size=1280,900 \
  --screenshot=out.png "file://$PWD/decisions.html?theme=dark"
```

`?theme=dark` is the mock's hook. To check the real `prefers-color-scheme` path without it, add `--blink-settings=preferredColorScheme=0` (0 is dark).

## Checked

- At 1280 px no folded face on Decisions, Lanes, Memory or Admin is more than three lines.
- At 390 px and at 320 px no page scrolls sideways, with every card folded or open, in both themes.
- At 390 px every link, button, summary and label is at least 44 px tall.
