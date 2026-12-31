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

- **Tasks.** "Start a task on ~/src/app to fix X" gives a dev lane that ends in a PR. "Find out why X" or "review this" gives a report lane, which ends with findings. "Review PR #12" starts at the PR's head, with its description, diff and comments already in the run dir. "No PR, just push it" or "keep it local" changes the delivery.
- **Making it the default.** By default the assistant does reviews and fixes itself. "Send dev work and reviews to agent-kernel from now on" saves a note, and then those asks go to lanes. "Do it inline" keeps one in chat. "Forget that" turns it off.
- **Captain mode.** `claude --agent agent-kernel:captain` starts a session that delegates by default. It can read but can't edit or run commands, so repo work goes to lanes. With [workspaces](repos.md#workspaces), start one per workspace: `AK_WORKSPACE=work claude --agent agent-kernel:captain`. See [setup](setup.md#captain-mode-and-the-sessionstart-hook).
- **Following along.** Ask "how are my tasks going?" or "anything need me?". Answer a worker's question in plain words. Steer a running lane ("also add tests"), or pause, resume, cancel or retry it.
- **Babysitting a PR.** "Babysit PR 81 in app" (or `ak adopt app 81`) enrolls your open PR. Its description is the accepted intent. Repairs push to the PR's own branch, so the head must be same-repo.
- **Reviewing someone else's PR.** "Review PR 81 in app on each push" (or `ak adopt -review app 81`) follows any open PR, a fork's too. It never pushes. Each new head gets a review lane that builds and tests the PR's code on your machine, as you ([safety](safety.md#workers-run-as-you)). Each review waits as a draft for your OK ([review-only follow](checks-and-review.md#review-only-follow)).
- **Finishing up.** "The PR merged, clean it up" removes worktree and branch. "Throw it away" discards, after asking. A pushed branch or open PR stays. Closing it is yours.
- **Watching.** "How do I watch the worker?" gives one lane's attach command. "Show all my workers in tmux" (or "in Herdr") turns on the [board](internals.md#the-board). "Turn the board off" removes it.
- **Catching up.** "Catch me up" gives what landed, failed and waits on you, then open questions one at a time. "Status" gives the whole state, moving no mark ([bearings](#bearings-snapshot)).
- **Metrics.** "How fast are lanes moving?" gives time to PR and merge, time in each state, failures by cause, flaky checks, tokens and cost. The window is 7 days unless you name one. See [`ak metrics`](cli.md#metrics).
- **Away and quiet.** Say "I'm going afk" and what the assistant may do while you're gone. Lanes keep running, and it acts only where your words clearly cover the case. "afk, merge approved" and "afk, use your judgement" are [presets](attention.md#away-presets). "I'm back" reports what it did and what waited. "Quiet mode" tells you only about questions, failures and finished work.
- **Checks.** The kernel runs the repo's tests and lint before pushing, found or saved ("always run `make ci`"). "Skip checks for this one" turns them off.
- **Review.** "Also review it" adds a fresh-worker review before pushing. To rotate models, set `review_models` on the submit or the repo. Review goes on until the last two distinct models find nothing blocking on the same head, 4 rounds at most by default. At the cap you pick ship anyway, more rounds or fail. See [reviewer rotation](checks-and-review.md#reviewer-rotation).
- **Repos.** "Add ~/src/app as app" registers a checkout. "Clone git@github.com:o/web.git" has the kernel keep its own clone. See [repos](repos.md).
- **Memory.** "Remember that the tests need Docker" saves a repo note. "Write prose like ~/write-like-me.md" can be one for every repo. Worker notes wait for your OK. See [memory](memory.md).
- **Stowing.** Say "stow" before you reset. The assistant shows one digest of notes and todos to save, confirm, fix or forget, each with a recommendation. "Go with your leans" takes them all. It also runs once a day when worker notes wait. It never saves secrets. Rules: `plugins/agent-kernel/skills/stow/SKILL.md`.
- **Todos.** "Do X after PR Y merges" saves work without a lane. Todos show in catch-up and bearings and survive resets. A todo is ready once its blocker lane or PR has landed. See [`ak todo`](cli.md#todo).
- **Schedules.** "Run this every weekday at 08:00" makes a schedule. See [schedules](#schedules).

PR descriptions, review-thread replies and how the kernel checks them are in [internals](internals.md#the-worker-protocol) and [following a PR](internals.md#following-a-pr). More on [catch-up, away mode and notifications](attention.md) and [checks and review](checks-and-review.md).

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
- A captain [decision doc](attention.md#decision-docs) is a card too. Send saves your picks.
- Header: presence mode (Present, Away, Quiet), Message captain ([attention](attention.md)), New task (dev lane, report or PR review).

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
Your chat's next [catch-up](attention.md#what-you-did-from-the-dashboard) lists what you did from the page.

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

A schedule submits the same task as a new lane at each of its slots.
`submit_task` with `every` (or `ak submit -every`) makes one that repeats.
Forms: `daily 08:00`, `weekdays 08:00`, `mon 09:00`, or a duration of 30m or more.

`at` (or `-at`) makes one that runs once: `09:00` (the next one), `2027-01-05 09:00` or `90m`.
Times are in your zone, and the schedule keeps that zone.
A time that a daylight saving change skips runs after the gap. A time that happens twice runs once, at the first.

The submit's checks run when you make it.
Repo, harness, model and reviewer defaults are read again when each slot opens its lane.

- **Overlap.** A slot opens no lane while the schedule's last lane is still open. The skip is audited, and the first skip for a lane shows in attention.
- **Missed slots.** Slots due while no supervisor ran fold into one lane when it starts. The audit row says how many were missed.
- **Refusals.** When the kernel refuses a slot's submit, attention names the schedule and the reason. After 3 refused slots in a row the kernel pauses the schedule and says so.
- **Away and quiet** don't pause schedules. Their lanes show like any other lane.
- **Pause, resume, remove.** `set_schedule` (or `ak schedule pause|resume|remove ID`) changes one, and each change is audited. Resume starts at the first slot after now, with no catch-up. Remove keeps the row, so `list_schedules` with `all` still shows it. The kernel never removes a schedule on its own.
- **Retries.** A `key` makes creation safe to repeat. A key already used returns that schedule and makes no other.

Workers can't make or change schedules.
Future work: sources and digests for app feeds, and cost limits.

## Bearings snapshot

`bearings` (or `ak bearings [-json] [-repo R] [-since D] [-workspace W]`) gives four sections: Your call, Recently landed, Underway and Next.
`since` filters only Recently landed, 24 hours by default.

- **Your call:** questions, stopped lanes, dead events, PRs ready to merge, unreviewed memory, reports waiting for cleanup.
- **Underway:** each lane's activity, PR, cached CI and review state.
- **Next:** what queued work waits on.

It's read-only. It never calls the forge or starts a supervisor.
It uses only the poller's stored reads, each with its age.

"Ready to merge" needs all of these:

- an open, mergeable PR with green CI
- the kernel reviewer's approval of the current head, when review is on
- a clean typed PR review verdict on that exact head

A green PR without that verdict shows as "PR green, no PR review on this head".
That's advice for you, not permission to merge.

Bearings and catch-up also name the captain session, the chat that made the last captain tool call.
When the harness gave its id, they give the exact command to resume it, so you can get back to it after a restart.
They also give the supervisor's last heartbeat.

## Captain tool calls

You don't type these. The assistant does.
Each example is a tool name and its JSON arguments.

Start a dev lane:

```text
submit_task {"repo": "app", "task": "Fix the login redirect. Add a test that fails before the fix."}
```

Start a report lane on a PR. The `pr` field is a string, a number or a URL:

```text
submit_task {"repo": "app", "kind": "report", "pr": "12", "task": "Review PR #12. Lead with blocking findings."}
```

Follow a fork PR in review-only mode. Leave `review_only` out for a same-repo PR you want repaired:

```text
adopt_pr {"repo": "app", "pr": 81, "review_only": true}
```

Steer a running lane, then read the whole state:

```text
steer_lane {"lane": "l3fa2c1", "text": "Also add tests for the empty case."}
bearings {"since": "24h"}
```
