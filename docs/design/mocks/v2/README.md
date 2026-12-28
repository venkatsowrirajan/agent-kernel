# Dashboard mocks, v2

The user-approved design for the [`ak dash`](../../dashboard.md) pages. Every tab is built from it, except Metrics, which isn't built yet. Each card's face shows only its title, one status line and one action, and the rest opens in place on a click or tap. The page has a violet accent, coloured status chips, an icon per kind of card and a small celebration when a PR lands.

| Mock | Page |
|---|---|
| [decisions.html](decisions.html) | Decisions: two cards block a lane (a worker question with options, a dead check result), one PR is ready to merge, one PR has a failing read, and Tidy-up has a failed lane, a review-thread reply that went dead while its lane keeps working, and a worker's note |
| [lanes.html](lanes.html) | Lanes: 17 lanes across the eight columns, a "Landed!" celebration for the newest merge, and the folded list of older closed ones |
| [metrics.html](metrics.html) | Metrics, approved on 28 Dec 2026: the last 7 days of `ak metrics` from the live ak.db, with window and workspace chips, the read's age, a card each for velocity, time in state, stale lanes, failures, flaky checks and concurrent runs, and the data-quality line |
| [memory.html](memory.html) | Memory: filter chips, an unreviewed worker note that corrects another, three repo notes (one to check again), a pinned captain note, and the newest two of nine archived notes |
| [admin.html](admin.html) | Admin: supervisor, workers, failures, outbox and notifications |
| [states.html](states.html) | Mock only: the status panel, offline, reconnecting, no supervisor, schema and guards banners, the empty Decisions page, the celebration, a card after you act, Memory's notices, Admin's empty states and a sketch of the captain panel |
| [fonts.html](fonts.html) | Mock only: the two font pairings side by side, to pick one |

Every page links [v2.css](v2.css) and [mock.js](mock.js) and opens from `file://`, with no inline style or script. Icons come from an SVG sprite at the top of each page. The mocks load fonts from Google Fonts, while the real page serves them from `/static`.

There's no lane page in v2. The [v1 lane page](../lanes.html#lane) stays its reference, and every lane id in an open v2 card links to it. Where v2 departs from the original spec (colours, risk and confidence as words, the wrapped Lanes board, dark mode, filter chips as links on Lanes) is now written into `dashboard.md` under Colours and theme.

## Fonts

Pairing A shipped: Plus Jakarta Sans with JetBrains Mono. [fonts.html](fonts.html) shows it next to pairing B, Nunito with Fira Code, which stays mock-only.

## The look

- Off-white or near-black page, white or dark-grey cards, thin borders. Each section is one rounded list with thin lines between rows.
- Violet is the one accent: links, the logo, the active tab and the primary button.
- Each card, column and section takes one tone, which colours its icon tile, status chip and progress bar. Red means only that you're blocking something. Amber is stale or degraded. Blue is running, teal is checks, purple is review and memory notes, violet is an open PR or a pinned note, green is ready, landed or healthy, and grey is queued, stopped or done.
- Every card has an icon for its kind, like a question mark for a worker question or a bolt for a dead event.
- Each Lanes card has a progress bar along its foot, one sixth per stage: queued, running, checks, review, PR open and landed.
- Friendlier words where they don't cost a fact: "Needs you now", "Ready for you", "Tidy-up", "All clear!".
- When a PR lands, a green "Landed!" note pops in at the top of Lanes with a short burst of confetti, once. With reduced motion it just appears.
- Risk and confidence are one line of words each in the open card. Only a high-risk action keeps a tag on its face button.
- The header is the brand, a live dot and the tabs. The Decisions tab shows a red count of blocking cards and a grey count of the rest, each only when it isn't zero. The dot's panel has the stream's age, the supervisor's last tick, how many lanes are moving and that workers run unsandboxed.
- The footer holds only the shared-host warning.
- Decisions and Memory are one centred column up to 960 px. Lanes is four columns across from 1000 px, two from 641 px and one on a phone.
- These mocks keep room for a captain panel: a slim dashed rail on the right on a wide screen, a dashed pill on a phone. The built dashboard dropped it, since Decisions holds what the Captain tab did and its header holds Message captain, New task and the mode.

## Cards

A card is an `<article>` with a `<details>` for the face and the opened part, and its one action beside it, so opening one needs no script. Folded, the title clamps to two lines and the status line to one. On a phone the action drops to its own row.

`mock.js` opens the card an anchor names and shows Expand all and Collapse all. A malformed anchor opens nothing. Its mock-only hooks are `?theme=dark` or `?theme=light` (the real page follows `prefers-color-scheme`), `?open=<card id>` and `?font=b`.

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
| "Read-only for now: answer, steer and redrive in chat or with `ak`", a card's "Its actions stay in chat" | The buttons-off card in `states.html`, both lines in full |
| Decisions group name, card count | Section heading ("Needs you now" for Blocking a lane, "Tidy-up" for Housekeeping), and the pills under the title |
| Group blurb | Dropped as page text. The heading names the group, and each card's status line says what it waits on |
| Expand all, Collapse all | Decisions toolbar |
| Card kind, age, "the lane keeps working" | Face: the icon tile and status chip give the kind, the status line the rest (see the dead reply card under Tidy-up) |
| Card risk level | Open card, Risk row. A high-risk action's button carries a tag on the face |
| Title | Face |
| Lane id, repo, PR link or "no PR" | Open card, Lane row |
| Open PR button | Face action |
| Agent (harness), state line, event line | Open card, Worker and Event rows |
| PR read age, stale or failed | Open card, PR read row, with an amber dot when stale or failed. The face's chip turns amber and reads "PR read failing" |
| Risk and confidence with reasons | Open card, Risk and Confidence rows |
| Kernel lead and quoted question | Open card |
| Worker options, recommended, by whom, worker's pick | Open card, options list |
| Worker's recommendation that isn't an option | Open card, quoted like the question (none in this sample) |
| Each option's risk and confidence | Open card, under each option |
| The merge rule's facts (review round, CI green, no outstanding changes request, no open work, the PR read is fresh, mergeable) | Open card, under the recommendation, one line each |
| The judge's draft | Open card, quoted (none in this sample) |
| Empty Decisions page | `states.html` |
| Repo and agent filters | Lanes toolbar, behind one button that names the current filter |
| Column name and count | Column heading |
| Lane title | Face |
| Who owes the next move and why | Face: the status chip names who, the status line why (shortened if it doesn't fit). Every Lanes card's open part has the full reason in a Next move row |
| Lane id, repo, agent, age | Open card |
| "when the supervisor stopped" | Open card, State row (see `states.html`) |
| PR state and read age, or read failed | Open card, PR row. A failed read also turns the face's chip amber and puts "PR read failed 25m ago" on the status line |
| Review or judge lane serving this one | Open card, Served by row |
| Decision count, link to its card | Face action ("1 decision"), red when it blocks |
| Other closed and done lanes, `ak show` hint | Folded list under the board |
| Admin jump links with counts | Chips under the Admin title |
| Supervisor running, last tick, epoch, schema, dash guards | Supervisor row: the face has the tick, epoch and schema state, the open row has all five |
| Workers count and busy count | Section heading |
| Worker title, lane, agent, repo, age, phase | Face has the title. The open row has the rest |
| Busy and last hook, idle warning | Face, status line. An idle worker's chip and icon turn amber |
| Activity and the worker's note | Open row, quoted |
| Next move | Face, status line |
| Failed lane title, lane, repo, reason, when | Face has the title, reason and age. The open row has the rest and the quote |
| Dead event id, type, lead, attempts, age, lane, error | Face has the id, type, lane title, attempts and age. The open row has the rest |
| Dead event's card, "the lane keeps working" | Row action, "Its card". The face's chip reads "Lane keeps working" for a dead event that doesn't stall its lane (16588), and the open row says it in full |
| An effect's dead event | Outbox row's State, "its event went dead: see 16588 under Failures", linking to that row |
| Outbox effect kind, id, lane, state and age, error, result | Face has the kind, lane and state. The open row has the rest |
| "Showing N of M effects, unfinished ones first" | Under the outbox list when it's cut (see `states.html`) |
| Admin empty states (no live runs, no failed lanes, no dead events, no effects recorded) | `states.html`, one line each |
| Notifications and "delivery unknown" | One list, with "attention recorded, delivery unknown" said once in its heading |
| The intent note | Under the outbox list |
| Metrics window and workspace chips | Chips under the Metrics title, links with `aria-current` |
| Metrics numbers, the window and the read's age | One card per section, its headline on the face and its rows open, with the window and read age on a line under the chips |
| Memory filter chips with counts | Chips under the Memory title |
| Note text, tier, until (none in this sample), "check it still holds", confirmed or archived age | Face: the text, a chip for the tier and the status line. Open: the rest |
| A note's source: your words or a worker's, the lane, "says note N is wrong, and confirming archives note N", saved age | Open card, Source row (note #65 shows the correction) |
| Each action's risk | Open card, or the face action's tag when high |
| "This ak dash can't change notes" read-only notice | `states.html`, Memory notices |
| Rescued drafts notice with Dismiss | `states.html`, Memory notices |
| "The newest N of M archived notes show here" | Under the Archived list |
| No notes yet | `states.html`, Memory notices |
| "Forget archives a note and deletes nothing" | Under the Archived list |

## Contrast

Every pair below meets WCAG AA in both themes: 4.5:1 for text, 3:1 for dots, control borders and other marks. Each tone's ink is checked on its own tint and on a card. Thin row lines (`--line`) and the progress bar's empty track are decorative and aren't counted.

| Pair | Use | Needs | Light | Dark |
|---|---|---|---|---|
| `--ink` on `--bg` | text | 4.5:1 | 16.7:1 | 16.7:1 |
| `--ink` on `--surface` | text | 4.5:1 | 18.0:1 | 15.4:1 |
| `--ink` on `--hover` | text on a hovered row | 4.5:1 | 15.7:1 | 14.1:1 |
| `--muted` on `--bg` | secondary text | 4.5:1 | 6.4:1 | 8.0:1 |
| `--muted` on `--surface` | secondary text | 4.5:1 | 6.9:1 | 7.4:1 |
| `--muted` on `--hover` | secondary text, hovered | 4.5:1 | 6.0:1 | 6.8:1 |
| `--accent` on `--surface` | links | 4.5:1 | 6.1:1 | 7.3:1 |
| `--accent` on `--bg` | links | 4.5:1 | 5.6:1 | 7.9:1 |
| `--on-accent` on `--accent-fill` | primary button text, logo | 4.5:1 | 6.1:1 | 5.2:1 |
| `--on-solid` on `--solid` | buttons-off banner | 4.5:1 | 18.0:1 | 16.7:1 |
| `--red-ink` on `--red-bg` | red chip, pill, tile and count | 4.5:1 | 5.6:1 | 7.1:1 |
| `--red-ink` on `--surface` | red text and icons on a card | 4.5:1 | 6.6:1 | 8.1:1 |
| `--amber-ink` on `--amber-bg` | amber chip, pill, tile and count | 4.5:1 | 5.9:1 | 8.6:1 |
| `--amber-ink` on `--surface` | amber text and icons on a card | 4.5:1 | 6.7:1 | 10.5:1 |
| `--blue-ink` on `--blue-bg` | blue chip, pill, tile and count | 4.5:1 | 6.1:1 | 7.7:1 |
| `--blue-ink` on `--surface` | blue text and icons on a card | 4.5:1 | 7.2:1 | 8.9:1 |
| `--teal-ink` on `--teal-bg` | teal chip, pill, tile and count | 4.5:1 | 5.6:1 | 8.9:1 |
| `--teal-ink` on `--surface` | teal text and icons on a card | 4.5:1 | 6.5:1 | 11.1:1 |
| `--purple-ink` on `--purple-bg` | purple chip, pill, tile and count | 4.5:1 | 5.6:1 | 8.0:1 |
| `--purple-ink` on `--surface` | purple text and icons on a card | 4.5:1 | 6.7:1 | 9.1:1 |
| `--green-ink` on `--green-bg` | green chip, pill, tile and count | 4.5:1 | 5.6:1 | 8.8:1 |
| `--green-ink` on `--surface` | green text and icons on a card | 4.5:1 | 6.5:1 | 10.9:1 |
| `--grey-ink` on `--grey-bg` | grey chip, pill, tile and count | 4.5:1 | 7.0:1 | 8.3:1 |
| `--grey-ink` on `--surface` | grey text and icons on a card | 4.5:1 | 8.2:1 | 10.1:1 |
| `--violet-ink` on `--violet-bg` | violet chip, pill, tile and count | 4.5:1 | 6.5:1 | 7.3:1 |
| `--violet-ink` on `--surface` | violet text and icons on a card | 4.5:1 | 7.8:1 | 8.7:1 |
| `--red-ink` on `--bg` | blocking count and icons on the page | 4.5:1 | 6.1:1 | 8.7:1 |
| `--amber-ink` on `--bg` | stale text on the page | 4.5:1 | 6.2:1 | 11.3:1 |
| `--ink` on `--green-bg` | celebration text | 4.5:1 | 15.6:1 | 12.4:1 |
| `--accent` on `--amber-bg` | link in the no-supervisor banner | 4.5:1 | 5.4:1 | 6.0:1 |
| `--dot-live` on `--surface` | live dot | 3:1 | 5.0:1 | 7.3:1 |
| `--dot-stale` on `--surface` | stale dot | 3:1 | 3.8:1 | 7.3:1 |
| `--mark` on `--surface` | control borders, quote rule, hollow dot | 3:1 | 3.7:1 | 4.0:1 |
| `--mark` on `--bg` | textarea border, captain rail outline | 3:1 | 3.4:1 | 4.3:1 |
| `--accent-fill` on `--surface` | primary button edge | 3:1 | 6.1:1 | 3.4:1 |

## Screenshots

Screenshots aren't committed. Take one with Playwright's headless shell:

```sh
chrome-headless-shell --no-sandbox --hide-scrollbars --virtual-time-budget=4000 \
  --window-size=1280,900 --screenshot=out.png "file://$PWD/decisions.html?theme=dark"
```

`--virtual-time-budget` gives the fonts time to load. To check the real `prefers-color-scheme` path without the `?theme` hook, add `--blink-settings=preferredColorScheme=0` (0 is dark).

## Checked

- At 1280 px no folded face on any page is more than three lines.
- At 390 px and at 320 px no page scrolls sideways, with every card folded or open, in both themes.
- At 390 px every link, button, summary and label is at least 44 px tall.
- Every page loads with no console error in both themes at 1280, 390 and 320 px, and the fonts load.
