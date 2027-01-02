# Run tasks

## What a session looks like

Trimmed from a real Copilot CLI session against a scratch repo:

> **You:** Using agent-kernel, start a background task on ~/src/app: add FAREWELL.txt containing bye. Tell me when it's ready.
>
> **Copilot:** Lane `lb68830` queued. Waiting for it to finish.
>
> **Copilot:** Done. Lane `lb68830` added `FAREWELL.txt` on `ak/lb68830` and opened a PR. agent-kernel never merges, so merging is yours.
>
> **You:** I don't want that change after all. Throw that lane's work away, yes, I confirm.
>
> **Copilot:** Discarded and closed. Local worktree and branch deleted. A pushed branch or open PR probably stays.

A lane is one task. A dev lane gets its own worktree and branch.
A report lane ends with findings instead of a commit.

## What you can ask for

Say it in plain words. The plugin's skills map it to a tool.
Every tool is also an `ak` command ([the ak CLI](cli.md)).
Tool examples: [captain tool calls](cli.md#captain-tool-calls).

### Run work

- **Tasks.** "Start a task on ~/src/app to fix X" gives a dev lane ending in a PR.
  "Find out why X" or "review this" gives a report lane: findings, no commit.
  "Review PR #12" starts at the PR's head, with its description, diff and comments in the run dir.
  "No PR, just push it" or "keep it local" changes delivery.
- **Chains.** "Plan it, then build what the plan says" gives a report lane and a dev lane that waits for it.
  The build lane starts once the plan is done, with the plan's findings quoted in its brief.
  If the plan fails or you cancel it, the build lane asks whether to start anyway ([waiting for another lane](cli.md#waiting-for-another-lane)).
- **Making it the default.** Say "send dev work and reviews to agent-kernel from now on".
  It saves that as a note. Then "review PR #12" or "fix X in ~/src/app" goes to a lane.
  "Do it inline" keeps one in chat. "Forget that" turns it off.
- **Workspaces.** With [workspaces](repos.md#workspaces), start one session per workspace: `AK_WORKSPACE=work claude`.
  See [sessions](setup.md#sessions-and-the-sessionstart-hook).
- **Checks.** The kernel runs the repo's tests and lint before pushing.
  It uses commands it finds or ones you saved, as in "always run `make ci` in this repo".
  "Skip checks for this one" turns them off.
- **Review.** "Also review it" adds a fresh-worker review before pushing.
  `review_models` rotates reviewers across models until the last two distinct models find nothing blocking on the same head.
  The cap is 4 rounds by default. At the cap, you pick ship, more rounds, or fail.
  See [reviewer rotation](checks-and-review.md#reviewer-rotation).

### Follow work

- **Following along.** "How are my tasks going?", "anything need me?" or "tell me when it's done".
  Answer a worker's question in plain words. Change its task while it runs, as in "also add tests".
  Or pause, resume, cancel or retry it.
- **Babysitting a PR.** "Babysit PR 81 in app" (or `ak adopt app 81`) enrolls an open PR you have.
  Its description becomes the accepted intent. Repairs push to the PR's own branch.
  That path needs a same-repo head.
- **Reviewing someone else's PR.** "Review PR 81 in app on each push" (or `ak adopt -review app 81`) follows any open PR, a fork's too.
  It never pushes. Each head gets one review lane, running the PR's code as you ([safety](safety.md#workers-run-as-you)).
  Reviews wait as drafts until you OK them ([review-only follow](checks-and-review.md#review-only-follow)).
- **Finishing up.** "The PR merged, clean it up" removes worktree and branch once work landed.
  "Throw it away" discards either way, after asking you.
  A pushed branch or open PR stays. Closing it is yours ([cleanup](cli.md#cleanup)).
- **Watching.** "How do I watch the worker?" gives one lane's attach command.
  "Show all my workers in tmux" (or "in Herdr") turns on the [board](internals.md#the-board).
  "Turn the board off" removes it.
- **Catching up and bearings.** "Catch me up" or "what did I miss since 9?" gives what landed, what failed and what waits on you ([catch-up](attention.md#catch-up)).
  Then it takes open questions one at a time.
  "Status" or "where are we" gives the whole current state and moves no mark ([bearings](cli.md#bearings-snapshot)).
- **Metrics.** "How fast are lanes moving?" or "what keeps failing this week?"
  It gives time to PR and to merge, time in each state, failures by cause, flaky checks, and each run's tokens and cost.
  The window is 7 days unless you name one ([`ak metrics`](cli.md#metrics)).
- **Away and quiet.** "I'm going afk", plus what the assistant may do, like "retry lanes that fail on a flaky test once".
  Lanes keep running. It reads your words back, acts only where they clearly cover the case, and reports on your return.
  "afk, merge approved" and "afk, use your judgement" are [presets](attention.md#away-presets).
  "Quiet mode" means only questions, failures and finished work ([away and quiet](attention.md#away-and-quiet)).

### Set up and remember

- **Repos.** "Add ~/src/app to agent-kernel as app" registers your checkout.
  "Clone git@github.com:o/web.git for agent-kernel" has the kernel keep its own clone.
  Then "fix X in app" is enough ([repos](repos.md)).
- **Memory.** "Remember that the tests need Docker" saves a repo note.
  Workers save what they learn. The assistant asks whether to keep each one ([memory](memory.md)).
- **Stowing a session.** Say "stow" before you reset.
  You get one digest of notes and todos to save, confirm, fix or forget, with a recommendation each.
  "Go with your leans" takes every recommendation.
  The assistant also runs the digest daily when worker notes wait. It never saves secrets or personal data.
  Rules: `plugins/agent-kernel/skills/stow/SKILL.md`.
- **Captain todos.** "Do X after PR Y merges" saves work without a lane.
  Open todos show in catch-up and bearings and survive resets.
  A todo is ready once its blocker landed ([`ak todo`](cli.md#todo)).
- **Schedules.** "Run this report every weekday at 08:00" makes a [schedule](#schedules), not a lane.

PR descriptions and review replies: [internals](internals.md#the-worker-protocol) and [following a PR](internals.md#following-a-pr).
More: [catch-up, away mode and notifications](attention.md), [checks and review](checks-and-review.md).

## Dashboard

`ak dash` serves a local web page for the lanes, decisions and notes your chat sees.
Use it when many lanes run at once and you want everything that needs you in one view. Chat stays the main interface.
The page fits a phone-sized screen.

```sh
ak dash -open      # start it if none serves, and open a login in your browser
ak dash login      # a fresh login address from the dash already serving
ak dash status     # whether one serves, and where
ak dash stop       # stop it (ak dash restart starts a new one)
```

- One dashboard serves each `AK_HOME`. It runs in its own process, so it outlives the shell or chat that started it. `ak ensure` (or `ensure_setup` from chat) starts one if none is serving.
- It listens on `127.0.0.1:43781`, or a free port if that one is taken. Each login address works once and expires in 2 minutes.
- [The ak CLI](cli.md#dash) covers the flags, login and which requests the page refuses.

The page has three tabs: Decisions, Memory and Activity.
With [workspaces](repos.md#workspaces), each card names its workspace, and Decisions and Activity get filter chips, one per workspace plus All.
Memory has none.

### Decisions

- The home page. A card for each thing that needs you, from a worker's question to a PR ready for you.
- Under the greeting, one line per workspace gives its [attention budget](attention.md#attention-budget).
- Pick an option or write your own. Running now lists live lanes, with a note box when a note can reach one.
- A merge-ready card lists unmet merge gates. Met gates fold under one line, along with those only the kernel's own merge waits on.
- A captain [decision doc](cli.md#decision-docs) is a card too. Send saves your picks.
- Header: presence mode (Present, Away, Quiet), Message captain ([dashboard messages](cli.md#messages-from-the-dashboard)), New task (dev lane, report or PR review).

### Memory

The notes workers' briefs carry, grouped by scope, with each scope's budget.
You can confirm, revise, forget and restore a note ([memory](memory.md)).

### Activity

Activity opens on Summary, which says how the factory did today, this week or this month, from the same numbers as `ak metrics`.
Its switch leads to Lanes, a board with a column per stage and a card per lane.
`/metrics` opens Summary and `/lanes` opens Lanes.

### Acting from the page

A card carries the actions its lane allows now: answer, note, pause, resume, retry, cancel, follow or stop following the PR, redrive a dead event, mark a stuck reply sent, or discard after typing the lane id.

A draft review leads with one line, such as "Approve PR #12 at abc1234?".
The draft folds under "What's behind this".
"Post this review" sends `post_review` ([review-only follow](checks-and-review.md#review-only-follow)).

Each action becomes an event and passes the same checks as a CLI command.
The supervisor applies it or refuses it with its reason.
It also refuses an action when its question or lane changed since the page rendered, so a click always means what you saw.
Your chat's next [catch-up](cli.md#what-you-did-from-the-dashboard) lists what you did from the page.

Nothing here merges, closes a PR or deletes a remote branch.
You merge on GitHub. Buttons that write to GitHub as you:

- "Post this review"
- An answer delivering a PR lane's change, such as a size check's "deliver anyway"
- A redrive that pushes or posts, such as "It's not there: send it again"

### Status and banners

Open the live dot in the header to see:

- whether the supervisor runs, when it last checked in and how long it has been up
- whether the page is live, and when it last updated
- how many workers run, and how many are busy
- that workers run unsandboxed as your OS user
- that `ak supervise -restart` restarts the supervisor from a terminal

The page has no restart button.

Banners say when buttons won't work:

- Offline: every button is off until the page reconnects.
- Schema from a different `ak`: lane and memory buttons off. The banner names the fix.
- Supervisor from an `ak` too old to check the page's actions: lane buttons off. Restart it with this `ak`.
- No supervisor: the page shows the last state, and lane actions queue until one starts. The banner's link opens the status panel.

The dashboard never starts a supervisor.
It reads `ak.db` read-only, writing only for an action.

## Schedules

A schedule submits the same task as a new lane at each slot.
`submit_task` with `every` (or `ak submit -every`) makes a schedule that repeats.
`at` (or `-at`) makes one that runs once.

- Repeats: `daily 08:00`, `weekdays 08:00`, `mon 09:00`, or a duration of 30m or more.
- Once: `09:00` (the next one), `2027-01-05 09:00`, or a duration such as `90m`.
- Times use your zone, and the schedule keeps that zone.
- A time skipped by daylight saving runs after the gap. A repeated time runs once, at the first.
- The submit's checks run when you make the schedule.
- Repo, harness, model and reviewer defaults are read again at each slot.
- **Retries.** A `key` makes creation safe to repeat.
  A used key returns that schedule and makes no other.

### Slot rules

- **Overlap.** No lane while the schedule's last lane is still open.
  The skip is audited. The first skip for a lane shows in attention.
- **Missed slots.** Slots due while no supervisor ran fold into one lane when it starts.
  The audit row says how many were missed.
- **Refusals.** Attention names the schedule and the reason, such as a removed repo.
  After 3 refused slots in a row, the kernel pauses the schedule and says so.
- **Away and quiet** do not pause schedules. Their lanes show like any other lane.

### Managing schedules

`set_schedule` (or `ak schedule pause|resume|remove ID`) changes one. Each change is audited.

- Resume starts at the first slot after now, with no catch-up.
- Remove keeps the row. `list_schedules` with `all` still shows it.
- The kernel never removes a schedule on its own.
- Workers cannot make or change schedules.

Future work: sources and digests for app feeds, and cost limits.
