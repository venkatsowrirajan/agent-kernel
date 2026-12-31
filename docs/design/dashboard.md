# A local dashboard: `ak dash`

**Status:** Mostly built. The Decisions (with what the Captain and Admin tabs held), Memory and Activity (Summary and Lanes) tabs, the status layer, live updates and lane and memory actions shipped. [The dashboard](../dashboard.md) page says how it works today, and the code wins where the two disagree. [What's left](#whats-left) lists the rest.

## What and why

`ak dash` is a web page the `ak` binary serves on localhost. Its home page answers one question: what's waiting on me right now? Every pending decision is a card with its options, a recommendation that names who made it, a box for your own answer, and its risk and confidence in words. The tabs are Decisions (home), Memory and Activity, in that order. Activity holds Summary and Lanes behind a two-way switch and opens on Summary (user decision, 29 Dec 2026). `/metrics` opens Summary and `/lanes` opens Lanes (user decision, 28 Dec 2026), so the tabs fit at 320 px. The Captain tab merged into Decisions, and the Admin tab was removed (user decision, 29 Dec 2026, see [Admin](#admin)). There's no Map tab, since the user dropped it. Every tab follows a [v2 mock](mocks/v2/README.md), and it has to work on a phone-sized screen.

Chat stays the main interface, but with 20 live lanes it's slow for this. Decisions end up scattered across the model's replies with nothing saying how much is at stake. VISION.md asks for "a second place to see the same state and act on it, answering questions and discarding lanes included".

We picked server-rendered Go templates with a small script that swaps in HTML fragments, htmx style, without vendoring htmx. `html/template` escapes by context, there's no build step, and the view model is the same Go code that answers chat. An SPA would need node in CI, a JSON API next to MCP and the CLI, and client-side escaping where one `innerHTML` on worker text breaks the rules.

## Requirements

- **The kernel's writer stays the writer.** Lane actions are events, checked the way `supervisor.Send` checks the CLI's, and the supervisor applies or refuses them. Memory edits call the same `internal/memory` functions as `ak memory`. Reads go through a read-only connection.
- **Localhost only,** with fresh secrets on each start (see [Security](#security)).
- **Worker text is data.** Anything a worker, reviewer, forge or repo wrote is escaped, quoted and labelled. Advice and bar reasons use kernel words only.
- **No model call to fill the page.** Bars come from rules and stored evidence.
- **One static binary.** Templates, CSS, JS and fonts are embedded with `go:embed`. No network assets, and `CGO_ENABLED=0` still works.
- **Small screens first.** One column of cards on a narrow screen, 44 px tap targets, no hover-only control, and nothing scrolls sideways from 320 px up.
- **Works with no supervisor.** It shows the last committed state, says so, and queues lane actions the way the CLI does. It never starts one.
- **Never slows the tick.** It runs in its own process, never takes a write lock to read, never holds a read transaction while rendering, and adds at most one event per lane action.
- **Nothing looks fresher than it is.** Every page says whether its stream is live, when it last updated and when the supervisor last ticked, and every forge fact shows how old its read is.
- **The boundary is visible.** While any lane may run unconfined, every page's status panel says workers run unsandboxed, as your OS user. The panel is a list of facts about the kernel (the supervisor's check-in, the stream, the workers), so it's a status line there, not a warning. VISION.md puts the fact in each lane's status and the setup check, and neither carries it yet ([#206](https://github.com/venkatsowrirajan/agent-kernel/issues/206)). That holds until the [sandbox](../internals.md#sandbox-design) is built, and after that whenever `AK_SANDBOX=off`. Since `ak dash` is its own process, once the sandbox lands it needs a way to learn the supervisor runs lanes with `AK_SANDBOX=off`, such as a `meta` key the supervisor writes at start. No button here merges.
- **An action means what you saw.** Guards refuse an action when its question, lane or note changed since the page rendered.

## Foundation

`ak dash` is its own detached process, one per home, so a captain restart never takes it down ([dash](../cli.md#dash) has the commands). It never takes the leader lock or ticks. It reads through `store.OpenReadOnly`, which refuses `ATTACH` since `mode=ro` covers only the main database, and opens a write handle only on the first action. A `store.SchemaGen` stamp in `meta` tells it when its `ak` and the database's disagree.

Every page comes from one snapshot read in one short transaction. The dashboard calls `StatusOf` with `store.StatusLanes`, which loads every open lane, every closed lane that can still raise attention, and the newest 50 other closed ones. Chat keeps `ScopeAll`. The dashboard re-collects when `PRAGMA data_version` moves and on a 2 second tick, since some state comes from the clock, and pages listen on `/stream`.

### The status layer

Every page's header has a live dot. It shows the worse of the stream and the supervisor's tick, green and pulsing while both are well, amber when either is degraded, and hollow while offline. The dot opens a small panel. It says whether the supervisor is running, stuck or stopped, with its last check-in's age and, while it runs, how long it has been up. Then come the stream's age, how many workers are running and how many of them are busy, that workers run unsandboxed, and a line saying to restart the supervisor from a terminal with `ak supervise -restart`. There's no restart button, since a restart from a web page would be a new write path outside the captain commands. The "No supervisor runs" banner links to the panel. A banner under the header covers the four states that change what the buttons do: offline, no supervisor, `dash_guards` not written, and a `schema_gen` mismatch. A forge fact older than 15 minutes, or from a failing read, shows its age in amber and caps any confidence bar that rests on it at unknown.

### Colours and theme

The look follows the approved [v2 mocks](mocks/v2/README.md). Colour comes only from the tokens in `internal/dash/static/dash.css`, and each tone means one thing on every page:

- **Violet** is the accent: links, focus, the logo, the active tab and the primary button.
- **Red** means only that you're blocking something now. Nothing else is red.
- **Amber** means degraded or stale.
- **Blue** means running, **teal** checks, **purple** review and memory notes, **green** ready, landed or healthy, and **grey** queued, stopped or done.
- **Solid dark** means the buttons are off.

A card, column or section takes one tone for its icon tile, status chip and progress bar. Risk and confidence are words in the open card, not bars. A filter that loads a page is a link with `aria-current`, and one that works in place is a button with `aria-pressed`. The page follows `prefers-color-scheme` for light and dark. Text meets WCAG AA in both themes, and `TestTokenContrast` checks every pair in the v2 README's Contrast table.

**The shell.** The header holds the brand, Software Factory with its tag line, the live dot and the tabs, and banners sit under it. The footer holds the shared-host warning and says the dashboard runs on agent-kernel. The tabs are Decisions, Memory and Activity. The Captain tab merged into Decisions, and `/captain` redirects to `/`. The Admin tab is gone too, and `/admin` redirects to `/`. Decisions' header holds the presence mode, a Message captain button and a New task button, each opening a sheet under the header. New task posts `POST /tasks/new`, which calls `captain.Service.SubmitDash`. A Review a PR submit, or a task that only asks for a review of one PR on the repo's origin, goes as `kind=report` with `pr` set, read by `supervisor.ParsePR` as `submit_task` reads it, so the kernel runs its usual PR review. The message box writes to the terminal captain and shows the reply, as `docs/attention.md` describes. The mode goes through the same call `set_mode` and `ak mode` use (see Mode below). The other tabs never change the mode.

## Decisions (the home page)

One card per pending decision: worker questions, the kernel's review-limit, diff-size and no-checks questions, `merge_ready`, blocked, stale and failed lanes, dead events, unread steers and reports. Workers' notes and memory over budget show on the Memory tab instead, with a count on Decisions that links there, and side findings on Activity. A merged PR's lane gets no card, since the kernel's merged cleanup removes its worktree and a refused cleanup has its own card. Cards sit in three groups, "Needs you" (blocking a lane), "Ready for you" (PRs) and "Tidy-up", longest blocked first in each, with "Running now" before Tidy-up. The supervisor's ranking (`supervisor.Rank`) sets the groups and the order, so chat lists items the same way. Under the hello line, each workspace's [attention budget](../attention.md#attention-budget) line. Tidy-up and Running now start folded. The tab's red count is the first group only. The first Needs you card starts open, and the rest are one-line rows that open in place.

A card with an answer form takes the Captain tab's shape. A worker's question leads with its first line, quoted and labelled "The worker asks", since `needs_decision` asks workers to lead with a one-line ask. Its options follow as radio labels with their full text, then "Write your own", one primary button, Later and the lane's other actions as quiet text buttons. Nothing starts checked. Later moves the card to the end of its section and opens the next. It lives in `localStorage`, keyed by the card's id and its question or last move, so a card whose item changed comes back to its place, and it sends nothing. "What's behind this" holds the card's facts, its risk and confidence, and the whole question when the first line doesn't hold it. A PR ready to merge, a dead event, a note to review and an item whose actions stay in chat keep the Decisions form. A dead review-thread reply whose effect is still at intent is the exception: it may or may not have reached GitHub, so its card goes under Needs you, asks "A reply to GitHub may not have posted. Did it?" and offers "It's not there: send it again" (a redrive of the event) and "It's there: mark it as sent" (`mark_sent`), with the error folded under "What's behind this". Running now lists each live lane folded, with its last progress note and, when a note can reach it, the kernel's fixed notes and a text box, one suggested when a running worker has been quiet for 14 minutes. Every lane id in an open card links to the lane page once it's built.

The kernel's words and other people's are kept apart in `dash.Decision`'s `Text`, and only `quote` renders the quoted part. A recommendation comes from the kernel's rule default, the judge's draft or the worker, and only a kernel or judge one is pre-selected. Risk comes from a fixed table in `internal/dash/bars.go`, never from a model, and confidence from evidence the kernel already stores.

### Decision docs

An open doc in the `docs` table is a card of kind `doc`, keyed `doc:<id>:<revision>`, with no lane, so it stands alone. It sits in Needs you while one of its decisions has no pick in the last send, or while it breaks the shape and nothing was sent, and in Ready for you otherwise. With the workspace filter on, a doc shows in its own workspace, and one with no workspace shows in all. `dash.docCard` parses the stored text with `docmd.Parse` on every snapshot, so the card always matches the revision the user answers.

The card leads with the Problem's first sentence, labelled "The captain asks", and the rest of that paragraph under it in smaller type. Then comes the Recommendation's first sentence. When either section opens with a list or another block that isn't a paragraph, the card shows that block whole instead. The Recommendation's remainder and the PR table fold under "What's behind this", and soft shape notes go there too. The form holds one fieldset per decision, its question as the legend and its options as radio labels by their full text. The recommended option sits on the violet tint with "recommended" and its reason under the label. Nothing starts checked except the picks of the last send, and the note box holds the last note. A doc with no decisions offers Got it instead of Send. Open doc links `/docs/<id>`, which opens in a new tab so a half-made pick on the card survives.

A doc whose parse has a hard problem, or whose appendix couldn't be copied at register time, shows its whole text escaped in a `<pre>` under "This doc doesn't follow the shape: line N, <rule>. It shows as written." It still has the note box and Send, so the user can answer in words.

`/docs/<id>` renders the whole doc read-only and then the appendix through the same templates (`dspans`, `dblock`, `ddoc` and `ddecs` in `layout.html`). They walk docmd's parse rather than goldmark's HTML renderer, so links and raw HTML arrive as plain text and stay escaped, and no word is dropped. The appendix is read with `docmd.ParseProse` and rendered with `dprose`, every section from its blocks, so breaking the decision doc shape (no title, a second Problem, prose in Decisions) doesn't matter there. It shows raw, under a warning naming the line, only when it isn't UTF-8, is too big, or its parse lost text. A closed doc's page still opens, so an old link keeps working.

Send posts the card's form to `POST /docs/answer` with `doc` (the id), `sha` (the revision the card shows), each decision's `pick.<n>` with the option's place from 1, never its text, and `note`. Any decision can stay blank. A doc isn't lane state, so it takes the message box's path rather than a lane event: `Server.docAnswer` checks the note with `supervisor.CheckCommand` as `captainMessage` does, then in one `Config.Write` transaction runs `store.CheckSchemaGen`, checks the doc is open, that every pick names one of its decisions and options, and that the sha matches, and saves with `store.AnswerDoc`. It answers 200, or 409 with why nothing was saved: "this doc changed since you looked" for an older revision, including one the captain closed by registering the file again, "the captain closed this doc" for one closed for good, or "pick an option or write a note first" for an empty send on a doc that asks something. Got it on a doc that asks nothing is an empty send, which tells the captain you read it. The supervisor raises the `doc_answer` item from the row. `static/doc.js` turns Send on when the page writes ak.db and its schema matches (`main`'s `data-docs`), and keeps picks and a typed note across a refetch while the card shows the same revision.

### The merge recommendation

Not built. The kernel recommends "merge it" on a `merge_ready` card only from the factory's PR review rounds, by rule, never from a model call or worker text. All of these must hold on the PR's current head:

- The latest PR review lane on that head ran the factory-reviewer `review-pr` skill, and the run's record shows it ran.
- Its structured verdict has zero blocking and zero should-fix findings. Nits don't count, and the kernel never reads the review's free text.
- CI is green, the PR is mergeable, and it has no outstanding changes request.
- The lane has no open question, no open steer (an unread steer or a follow round queued or running) and no failed gate.
- The forge read is fresh.

The kernel's own pre-delivery review is off by default and never enough on its own.

Every recommendation goes into a new `merge_recs` table, one row per lane and head with the rule's inputs as JSON, so the kernel can measure how often it's wrong:

| Outcome | How it's read | Counts as |
|---|---|---|
| held up | merged at the recommended head, and 14 days pass with nothing below | right |
| merged, not settled | merged at the recommended head less than 14 days ago | not settled |
| sent back | "Send it back" from the merge card before a merge | wrong |
| steered | any other steer before a merge | outside accuracy until (d) |
| superseded | a new head from a CI or conflict round, or your own push | outside accuracy |
| merged a different head | merged at another head none of the above explains | wrong |
| closed | closed without merging | wrong |
| reverted or fixed | within 14 days, a base commit that reverts the merge, or a lane submitted with `-fixes <lane>` | wrong |

Reading "reverted" means storing the merge commit when a PR first reads `MERGED`, and fetching the base branch into a ref under `refs/ak/base/` for the 14 days after, never touching your branches or a lane's worktree.

[skill-pipeline.md](skill-pipeline.md) designs the same rule differently: spans in `merge_recs` plus `pr_outcomes` instead of one row per head, a `withdrawn` outcome, an `accepted` verdict status, rotation across the last two distinct models, `fixes_pr: N` instead of `-fixes`, and no recommendation for a harness that can't record skill evidence. Which document owns the rule is open question (g). The card's layout stays here either way.

## Acting

Actions need the page script. With scripts off the page is read-only, and buttons say actions need JavaScript.

Each lane action is a guarded event. `Command` gets two fields:

```go
// Decision is the open question the user answered.
Decision int64 `json:"decision,omitempty"`
// AtMove is store.LastMove for the lane when the page rendered.
AtMove int64 `json:"at_move,omitempty"`
```

The supervisor refuses an answer whose `Decision` isn't the lane's open question ("lane L's question N is no longer open, and it now asks M"), and any command whose `AtMove` isn't the lane's last move ("lane L moved since you looked"). The dashboard sends these with source `dash`. A supervisor that writes `dash_guards` to `meta` at start knows them. If the live leader hasn't written it, every lane button is off and the banner says to restart it with this `ak`.

`supervisor.CheckCommand` runs `Send`'s checks (empty text, text that looks like a secret) for both the CLI and the dashboard. The dedup key is `dash:<kind>:<lane>:<nonce>`, and `dash.js` reuses the nonce on a retry, so a double click makes one event. The card shows the action as pending, queued (no supervisor), refused as stale, or buttons off.

**Which buttons show.** Each button is one captain command (`answer`, `steer`, `pause`, `resume`, `cancel`, `retry`, `discard`, `redrive`, `follow`, and `mark_sent` on a stuck reply's card), mapped by hand to the `lane.Table` rules it fires. A button shows in a state only when its rule there has actor `Captain`. `review_continue` and `review_abort` are what answering a review-limit question does, so they stay options under Answer. Steer and Redrive are the exceptions: Steer sends a message on any lane that isn't done or closed, and Redrive acts on a dead event, not a lane rule. Review and judge lanes get no buttons. Cleanup isn't offered, since its landed check can block the tick for minutes. Approving PR replies and acting on side findings stay in chat for now, so those cards are read-only and say so.

| Lane state | Buttons |
|---|---|
| queued | steer, pause, cancel, discard |
| running | steer, pause, cancel |
| parked | answer (with an open question), steer, resume, cancel, discard. Follow or stop following when it's parked for its PR. Resume doesn't show on a lane parked on a question, since answering resumes it, or on one parked for its PR, where Follow does the same. While a review-limit, diff-size or no-checks question is open, steer doesn't show either, since the supervisor refuses it until it's answered |
| verifying | steer, cancel |
| following | steer, stop following, discard |
| done | follow (with an open PR), discard |
| failed, cancelled | steer, retry, discard |
| closed | none |

**Discard** asks you to type the lane id and says exactly what goes: "This deletes the local branch `ak/<lane>` and the worktree `<path>`. Commits on that branch that were never pushed are lost. A pushed branch or open PR stays on GitHub." That's what `Release` with force does, down to `git branch -D`.

## Memory

Notes grouped by scope. Only the notes fresh from workers show open. Your notes, each workspace's, the repos' and the archived ones fold away until you open them. The repos' fold lists one repo at a time, picked from a menu that names it owner/repo with the host in its tooltip, and starts on the repo with the most notes fresh from workers. Each note is a card showing its tier, age, when it was last confirmed and where it came from, and a worker's note renders quoted. The actions are confirm, revise, forget and restore. They call the same `internal/memory` functions `ak memory` uses, one write transaction each, not the lane event path. Forget archives and never deletes, and puts up a toast with Undo for 8 seconds, which restores the note and says its new id. Each edit carries the note's id and a hash of its text, status and tier, and a stale one is refused with "note N changed since you looked". There's no action that moves a note into a skill. If one comes, a user note may move only into a cross-repo skill. Workspace notes join once [workspaces](workspaces.md) lands, and a captain scope if [captain memory](captain-memory.md) does.

Presence mode stays read-only here. Only Decisions' header sets it.

### Mode

Decisions' header has a Present, Away and Quiet control beside Message captain and New task. It posts `POST /mode`, behind the same Host, Origin, cookie and secret checks as every action, which calls `captain.Service.SetModeBrief`, the call behind `set_mode` and `ak mode`, with the session `dash`. `ak dash` builds that `Service` with no `Ensure`, so setting a mode never starts a supervisor. Words that look like they hold a secret are refused, as a steer's are.

Away opens a form for your words, stored verbatim, and an optional back-by time, which the page sends as RFC 3339. While away, an amber box shows when you left, when you said you'd be back and your words, labelled as yours, with "I'm back" and "Change words". Changing the words keeps the start time. Saving an empty box while away is refused on the page, since `SetMode` would keep the old words. To drop them, come back. Needs you reads "Held for you", and a "Handled under your words" tray under the away box lists what the captain recorded doing under them, each with the line it quoted and its status. A preset set with `ak mode` or `set_mode` shows above your words with its words as the kernel keeps them, and changing the words from the page keeps it. A judgement call under the decide preset shows the question it decided and the captain's reason. The page sets every workspace away, as `ak mode` does, so the tray reads every workspace's actions and names each workspace when they span more than one. The captain's own words there render quoted.

"I'm back" sets present and shows the whole brief for the time away from its fields, not chat text, so nothing in it is lost. Since that's a lot to read at once, it leads with one line of counts, such as "4 waiting on you, 1 done under your words, 3 landed, 1 stopped". What waits on you shows open. Every other section folds into a `<details>` with its count: what the captain did under your words, each with the line it quoted, its status and its outcome, the judgement calls you delegated with the decide preset, then landed, stopped, other open items, running, answered, the kernel's judge, what you did from the dashboard, side findings, open todos and your words with any preset, replaced ones included. An item that waits on you isn't listed again below. The kernel's text renders through the same prose layout as a worker's question, so a long report folds behind "Read the rest", and a refetch keeps each fold as you left it. A brief that can't be built leaves you away, as `set_mode` does. Your words only limit the terminal captain's MCP tools ([attention](../attention.md)). Clicks on the page stay your own and need no quote.

## Lanes

A board with one section per stage, in the same order on every screen, what needs you first: blocked on you, running, checks, review, queued, PR open, stopped by you or cleanup, then merged. On a phone they stack. From 641 px they wrap two across and from 1000 px four across, so nothing scrolls sideways. A lane's section comes only from state the kernel already stores. Review and judge lanes show inside the card of the lane they serve.

**Who owes the next move.** `dash.Owes` names one party with a short reason, first match wins. Any card of the lane in "Needs you now" means you, so the "blocked on you" section and the owes line never disagree. A `merge_ready` card and a parked lane also mean you. A running lane owes the worker while it's busy or in a declared wait, then the kernel. Queued and verifying lanes owe the kernel, following lanes the forge (or the kernel while a PR review runs on the head), done, failed and cancelled lanes you, and closed lanes nobody.

**The lane page** isn't built. Tapping a lane will open it, and the [v1 mock](mocks/lanes.html#lane) is its reference:

- **The header:** state, repo, branch, delivery, PR with its read age, worktree and who owes the next move.
- **An action bar** with the buttons [Acting](#acting) allows, each with its risk word. It comes last in the HTML and sticks to the bottom of the screen, so it stays in reach on a phone.
- **The open decision,** as the same card as on Decisions.
- **Recent:** why the lane is where it is, the tail of the last check or error, quoted, the last activity line and hook, and the last 5 events, each naming its actor.
- **Attach,** folded, with the command from `ak show`.

A full timeline could come later for wide screens, on the `events_lane` index.

## Summary

Activity's first view, at `/metrics`: how the factory did in a window, in plain sentences, compared with the window before. It replaced the Metrics view, which listed what `ak metrics` prints, after the user approved the Summary mock on 29 Dec 2026. Raw numbers left the page: time in state, p50 and p90, run counts and cause codes stay in `ak metrics`.

**Where the numbers come from.** Only `store.LaneMetricsIn(q, now, since, by, ws)`, the call behind `ak metrics`, its `-json` output and the MCP `metrics` tool, so the page and the CLI can't disagree. The trend is a second read of the window before, `LaneMetricsIn(q, now-w, now-2w, "", ws)`, in the same transaction. Only its counts are used, since its staleness is as of a window ago.

**Reading it.** `LaneMetricsIn` costs about 60 to 190 ms on the live ak.db, so it never runs in `Collect`. `Server.metricsTab` reads both windows in a deferred transaction with `store.CheckSchemaGen`, outside `Server.mu`, and caches the pair for 60 seconds per window and workspace, once the transaction commits. A read error shows its own notice line under the `state` line, in place of the numbers, and isn't cached.

**Window and workspace.** Chips for Today, This week and This month link to `?since=24h`, `?since=7d` and `?since=30d`, which are rolling windows. Anything else means 7 days, matching `captain.DefaultMetricsSince`. The footer says what the trend compares with and how old the read is, aged from the read's own time. The workspace chips show once a named workspace exists and keep `since`, as the window chips keep `workspace`. A lane counts in the workspace its `lanes.workspace_id` names, and a dead event with no lane counts in every workspace, as attention does.

**Layout.** The title, the view switch and the window chips share one row. Then a headline ("This week the factory merged 177 PRs, up from 27 the week before.") with a green "Nothing is stuck" chip beside it, and a 2x2 grid that fits a 1280x800 screen without scrolling (one column on a phone). Each number shows once.

- **Stuck**, amber, only when something is. It names up to five lanes, oldest first, from the snapshot, not the store's counts, with a link to each on the board: a lane in a live state whose `updated_at` is over 24h old, or a followed PR with no good GitHub read for 24h. A paused lane waits on purpose, so it isn't stuck.
- **Shipped**, violet. PRs opened with its trend, fix rounds per merged PR, and the slowest tenth to merge (p90).
- **Where the time goes**, blue. The typical task from start to merge (p50), and a bar split into writing (p50 to the PR) and review and fixes (the difference, labelled "about", since it isn't a per-lane median). Writing's width is in 5% steps, since the CSP allows no `style` attribute.
- **Waiting on you**, teal. How many times a task parked, with its trend, and the typical wait (p50). Total parked time is left out, since it sums lanes waiting side by side and can exceed the window.
- **What went wrong**, amber or green. Failed lanes by cause in words (`verify_reject_final` reads "still failed their checks after the last fix attempt", `launch_refused` "couldn't start a worker"), worker runs that died and restarted, events the factory gave up on, and flaky check failures with their trend.

The page has no form and no button.

**Left for later:** daily sparklines (they need a store read that buckets by day), drill-down from each count to its lanes, decision wait times (#269), comparing by harness, model, effort or pack, and `-workspace` on `ak metrics` and the MCP tool.

## Admin

There's no Admin tab any more (user decision, 29 Dec 2026). Everything it showed either already sat on Decisions or Lanes, or moved:

- The supervisor's state, last check-in and uptime, and the count of live and busy workers, are in the status panel. Its epoch, schema line and the fixed "Dash guards: not read yet" row were dropped, since the schema and guards banners already say when they matter.
- Each live worker has a card under Decisions' Running now and on the Lanes board, so the per-run cards were dropped.
- Failed lanes and dead events each have their own Decisions card, so Admin's Failures list was dropped.
- A reply left at intent behind a dead event became a Needs you card on Decisions with the same two answers. Send again redrives the event. Mark as sent sends `mark_sent`, which finishes the effect as done and settles the dead event without sending anything. Neither runs without your click, which keeps the outbox guarantee in `kernel-app-split.md` (After the split) that a send with an unknown outcome is never repeated without the user.
- The finished outbox list and the "attention recorded, delivery unknown" notifications list were dropped, since nobody acts on them.

Still to come, somewhere other than a tab: the merge recommendations' 30-day accuracy from `merge_recs`, and cost.

## Security

A cookie can't be scoped to a port (RFC 6265 section 8.5), so any local server your browser talks to gets the dashboard's cookie. That's why there are three separate secrets.

- **Start token.** 32 random bytes, good for one exchange within 2 minutes. `ak dash` prints `http://127.0.0.1:<port>/login?t=<token>`, and `ak dash login` mints another from the running dash on SIGUSR1. `-open` opens a 0600 redirect page under `$AK_HOME/dash/` instead, so the token never shows in argv, and deletes it after use or 2 minutes.
- **Read cookie.** `/login` sets `ak_dash_<port>` (`HttpOnly`, `SameSite=Strict`). It allows GETs only.
- **Action secret.** The login page hands it to `dash.js`, which keeps it in `localStorage` (scoped by origin, port included) and sends it in an `X-Ak-Dash` header on every POST. A server that got the cookie can read pages but can't act.
- **Host and Origin.** Every request needs a loopback `Host` with the right port, which stops DNS rebinding. Every POST needs a matching `Origin`.
- **Headers.** A CSP of `'self'` for scripts, styles, images and fonts, with `frame-ancestors 'none'` and `form-action 'self'`, plus `nosniff`, `no-referrer`, and `no-store` on login. No inline script or style.
- **Untrusted text.** Other people's words go in the `Quote` field of `dash.Text`, apart from the kernel's own, and render only inside a labelled `<blockquote class="untrusted">`. The one exception is a worker's options. Each renders escaped as its radio label, inside a fieldset whose legend reads "The worker's options", and the form sends the option's place, never its text. Links in quoted text aren't clickable. The only links are `https://` PR URLs the kernel stored. Run tokens and dashboard secrets never appear.

A restart makes new secrets, and old tabs say to use the new URL. On a shared host other users can reach the port, and the page says not to run it there.

**Phones.** The server is localhost only, so a phone reaches it through a tunnel. An SSH forward keeps a loopback `Host` and works. A forward that rewrites `Host`, like Coder's web port forwarding, is refused. Remote access stays out of scope.

## Kernel and app panels

Not built. Kernel views live in `internal/dash`. Apps add panels through a small leaf package, `internal/dash/panel`, so the factory can import it without a cycle. The factory adds PR health (head, CI, latest reviews, conflicts, follow rounds), all from `forge_prs.status` with no `gh` call.

```go
type Panel struct {
	ID       string // e.g. "factory.pr"
	Title    string
	Scope    Scope  // Home, Lane or Tab
	Data     func(ctx context.Context, q store.Q, laneIDs []string) (any, error)
	Template string   // html/template, parsed with the kernel's funcs
	Kinds    []string // lane kinds for a Lane panel, empty for all
}

// Untrusted is text the kernel didn't write. Only quote renders it.
type Untrusted struct{ text, who string }

func Words(who, text string) Untrusted

type Panels interface{ Panels() []Panel }
```

A panel returns data and a template and the kernel renders it, so an app can't skip escaping. `Data` gets the read-only handle. A panel can offer only kernel command buttons, through the guarded path. Panels register through `Manifest.Panels` in the [app platform](kernel-app-split.md#after-the-split) design (proposed).

**Cost** (a lane column, and a total somewhere other than a tab). Claude Code runs only, from their transcripts. At launch the adapter records the transcript path in a new `runs.transcript` column. A resumed run reuses the earlier session, so lane totals count each transcript once. The worker can write its transcript, so counts read "reported by the agent's transcript" and dollars say "estimate". It reads at most 64 MiB per file, off the request path. Other agents show "not measured".

## What's left

- The lane page, with its action bar and Recent block.
- The merge recommendation and its record (`merge_recs`), which this page calls 7b, and its prerequisites: review findings stored per PR head (R1), a PR review on each new head whose findings go back to the dev lane (R2), and a record of which skill each run used, `run_skills` (R3). The [skill pipeline](skill-pipeline.md) designs these.
- App panels (the `panel` package and factory PR health) and cost (`runs.transcript`, a reader and a price table).
- The Summary's drill-down from each count to its lanes, and daily sparklines.

Out of scope: a map view, remote access, more than one user, a phone channel, editing repo settings, presence mode outside Decisions' header, and a dismiss button for cards (a card leaves when its cause clears).

## Decided questions

The user decided these, taking the recommendation each time. They keep their letters, since other docs refer to them.

- **(a)** Done, closed and failed lanes never count as blocking.
- **(b)** Dropped with (f).
- **(e)** Closed as not applicable. A failed lane never gets a `merge_ready` item. Its card offers Retry, with a note box that queues a steer for the next run.
- **(f) How a followed lane gets `merge_ready`.** The supervisor raises it on a followed lane when the merge rule holds and keeps following. `Owes` already says "you" for it there.
- **(h) `recommend_merge` on green CI alone.** Settled for the dashboard on 2026-12-26: "ready to merge" shows only with the recommendation, and the merge card, `Owes` and the Lanes card otherwise use the card's kind line, such as "PR green, no PR review on this head". Chat, `show_lane` and bearings now say the same: the forge rule records `recommend_merge` only with a clean typed review verdict on the exact head, and the `merge_ready` item leads with the same kind line otherwise (`supervisor.ReviewHold`).
- **(i) A dead event that doesn't stall its lane** stays in Tidy-up. `Owes` names the lane's usual party, and only a dead event that stalls the lane makes it yours.

## Open questions

The user has settled that red means only that you're blocking something, and that a merge recommendation comes only from a clean `review-pr` round on the current head. These wait on the user:

- **(c) R2's scope.** Blocks R2. May the PR review lane post its findings on the PR, how many rounds does it get, and does it need following? Recommendation: it doesn't post, it shares the lane's fix-round budget, and it needs following, since only a followed lane sends findings back.
- **(d) Steers unrelated to quality.** Blocks 7b. Does a steer after the recommendation count as wrong even when it only adds scope? Recommendation: no. Only a send-back from the merge card counts as wrong, and other steers are "steered", outside accuracy.
- **(g) Which document owns the merge rule and its data.** Blocks 7b and R1 to R3. Recommendation: [skill-pipeline.md](skill-pipeline.md) owns the rule and the data, since it designs the review rounds the rule rests on, and this page keeps the card and the accuracy view.
- **(j) Unresolved review threads.** Blocks 7b. Should the merge rule also need no unresolved review threads? Recommendation: yes, count an unresolved thread as open. There are two kinds, though: a comment nothing has answered, and a thread with a `no_change` reply, which stays open on purpose. The rule could count only the first.
- **(k) A shadow period.** Blocks 7b. VISION.md says every model-driven step ships in shadow first, and the rule rests on a model's review. Should 7b record `merge_recs` rows for a stated period before showing any recommendation, and does that also gate R2's review lanes? Recommendation: yes, so the accuracy count exists before any card recommends. While lanes can run unconfined, a worker can write `ak.db`, so R1's stored findings and R3's skill record keep out worker text by design, not by a boundary.
- **(l) Redrive ratings for event types `redriveKinds` doesn't map.** Blocks nothing. They keep the High default in `redrive()` until answered. Should a redriven `worker.remember` rate Low or Medium? Should `worker.read` and `worker.ruling` map to Low? What level fits `timer.launch_grace`, `timer.idle_check` and `timer.judge_deadline`, given what sending each again does? And should the other unmapped types share one honest default reason or get one each?

These block nothing: should `ak dash` accept a named tunnel host for phones, should the supervisor record each notification's outcome so the outbox can say "delivered" or "failed", should presence move onto the event path (Decisions' mode control sets it through `captain.Service.SetModeBrief` directly, as `ak mode` does), and should `ak status` render from the same snapshot?
