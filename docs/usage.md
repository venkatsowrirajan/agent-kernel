# Using agent-kernel from chat

## What a session looks like

Trimmed from a real Copilot CLI session against a scratch repo:

> **You:** Using agent-kernel, start a background task on /tmp/aksmoke.gPwW/repo: add a file FAREWELL.txt containing the line bye. Then wait until the work is ready and tell me the result.
>
> **Copilot:** Lane `lb68830` queued. Waiting for it to finish.
>
> **Copilot:** The background task is finished. Lane `lb68830` added `FAREWELL.txt` containing the line `bye` on branch `ak/lb68830`, and opened a PR for review: https://example.invalid/pull/2 ... agent-kernel never merges, so merging is up to you.
>
> **You:** I don't want that change after all. Throw that lane's work away, yes, I confirm.
>
> **Copilot:** I discarded lane `lb68830` and closed it. Its local worktree and local branch `ak/lb68830` are deleted. That doesn't reach anything already on the remote: the pushed branch `ak/lb68830` and the PR at https://example.invalid/pull/2 are probably still there ...

A lane is one task. A dev lane gets its own worktree and branch. A report lane ends with findings instead of a commit.

## What you can ask for

Say it in plain words. The plugin's skills map it to a tool, and every tool is also an `ak` command ([the ak CLI](cli.md)).

- **Tasks.** "Start a task on ~/src/app to fix X" gives a dev lane that ends in a PR. "Find out why X" or "review this" gives a report lane. It ends with findings and no commit. "Review PR #12" starts at the PR's head. Its description, diff and comments are already in the run dir. "No PR, just push it" or "keep it local" changes the delivery.
- **Making it the default.** Normally the assistant does reviews and fixes itself. Say "send dev work and reviews to agent-kernel from now on". It saves that as a note. Then "review PR #12" or "fix X in ~/src/app" goes to a lane. Say "do it inline" to keep one in chat. "Forget that" turns it off.
- **Captain mode.** `claude --agent agent-kernel:captain` starts a session that delegates by default. It can read but can't edit or run commands, so repo work goes to lanes. With [workspaces](workspaces.md), start one per workspace, as in `AK_WORKSPACE=work claude --agent agent-kernel:captain`. See [captain mode](setup.md#captain-mode-and-the-sessionstart-hook).
- **Following along.** "How are my tasks going?", "anything need me?" or "tell me when it's done". Answer a worker's question in plain words. Change its task while it runs, as in "also add tests". Or pause, resume, cancel or retry it.
- **Babysitting a PR.** "Babysit PR 81 in app" (or `ak adopt app 81`) enrolls an open PR you already have. Its description becomes the accepted intent. The lane pushes repairs to the PR's own branch. That path needs a same-repo head.
- **Reviewing someone else's PR.** "Review PR 81 in app on each push" (or `ak adopt -review app 81`) follows any open PR, a fork's too. The followed lane never pushes. Each new head gets one review by a separate review lane, which builds and tests the PR's code on your machine, as you ([safety](safety.md#workers-run-as-you)). Each review waits as a draft until you OK it ([review-only follow](checks-and-review.md#review-only-follow)).
- **Finishing up.** "The PR merged, clean it up" removes the worktree and branch once the work landed. "Throw it away" discards the work either way, after asking you. A pushed branch or open PR stays. Closing it is yours.
- **Watching.** "How do I watch the worker?" gives the attach command for one lane. "Show all my workers in tmux" (or "in Herdr") turns on the [board](internals.md#the-board). "Turn the board off" removes it.
- **Catching up and bearings.** "Catch me up" or "what did I miss since 9?" gives what landed, what failed and what's waiting on you. Then it takes open questions one at a time. "Status" or "where are we" gives the whole current state. It moves no mark ([bearings](#bearings-snapshot)).
- **Metrics.** "How fast are lanes moving?" or "what keeps failing this week?" gives time to PR and to merge, time in each state, failures by cause, flaky checks, and the tokens and cost each run reported. The window is 7 days unless you name one. See [`ak metrics`](cli.md#metrics).
- **Away and quiet.** Say "I'm going afk". Add what the assistant may do while you're gone, like "retry lanes that fail on a flaky test once". Lanes keep running. The assistant reads your words back. It says what it can't do. It acts only where your words clearly cover the case. "afk, merge approved" and "afk, use your judgement" are [presets](attention.md#away-presets). When you say "I'm back", you get what it did. Each action names the sentence it relied on. You also get what waited for you. "Quiet mode" means you hear only about questions, failures and finished work.
- **Checks before delivery.** The kernel runs the repo's tests and lint before it pushes. It uses commands it finds or ones you saved, as in "always run `make ci` in this repo". "Skip checks for this one" turns them off.
- **Review.** "Also review it" adds a review by a fresh worker before anything is pushed. To rotate reviewers across models, set `review_models` on the submit or the repo. It goes on until the last two distinct models find nothing blocking on the same head. With one model, that model must find nothing blocking. The cap is 4 rounds by default. At the cap, you pick ship anyway, more rounds, or fail. [Reviewer rotation](checks-and-review.md#reviewer-rotation) has the settings.
- **Repos.** "Add ~/src/app to agent-kernel as app" registers your checkout. "Clone git@github.com:o/web.git for agent-kernel" has the kernel keep its own clone. After that, "fix X in app" is enough. See [repos](repos.md).
- **Memory.** "Remember that the tests need Docker" saves a note for that repo. "Write prose like ~/write-like-me.md" can be one for every repo. Workers save what they learn. The assistant asks you whether to keep each one. See [memory](memory.md).
- **Stowing a session.** Say "stow" before you reset. The assistant goes through the conversation and shows one memory digest: notes and todos to save, confirm, fix or forget, and worker notes waiting for you. Each item has a one-line summary and a recommendation. The assistant waits for your reply, and "go with your leans" takes every recommendation. It also runs the digest once a day when worker notes wait, and doesn't ask about notes or todos in between. Its receipt lists only new ids, removals and how to undo each. It never saves secrets or personal data. The stow skill (`plugins/agent-kernel/skills/stow/SKILL.md`) has its rules.
- **Captain todos.** "Do X after PR Y merges" saves the work without starting a lane. Open todos show up in catch-up and bearings. They survive resets and compaction. A todo is ready once its blocker lane or PR has landed. See [`ak todo`](cli.md#todo).
- **Schedules.** "Run this report every weekday at 08:00" or "start this at 09:00 tomorrow" makes a schedule instead of a lane. "Pause the digest" or "list my schedules" manages them. See [schedules](#schedules).

PR descriptions, review-thread replies and how the kernel checks them are in [internals](internals.md#the-worker-protocol) and [following a PR](internals.md#following-a-pr). More on [catch-up, away mode and notifications](attention.md) and [checks and review](checks-and-review.md).

## Schedules

A schedule submits the same task as a new lane at each of its slots. `submit_task` with `every` (or `ak submit -every`) makes one that repeats: `daily 08:00`, `weekdays 08:00`, a day and a time such as `mon 09:00`, or a duration of 30m or more. `at` (or `-at`) makes one that runs once: `09:00` (the next one), `2027-01-05 09:00` or a duration such as `90m`. Times are in your zone, and the schedule keeps that zone. A time a daylight saving change skips runs after the gap. A time that happens twice runs once, at the first. The submit's checks run when you make it. The repo, harness, model and reviewer defaults are read again when each slot opens its lane.

- **Overlap.** A slot opens no lane while the schedule's last lane is still open. The skip is audited, and the first skip for a lane shows in attention.
- **Missed slots.** Slots that came due while no supervisor ran fold into one lane when it starts. The audit row says how many were missed.
- **Refusals.** When the kernel refuses a slot's submit, for example because the repo was removed, attention names the schedule and the reason. After 3 refused slots in a row the kernel pauses the schedule and says so.
- **Away and quiet** don't pause schedules. Their lanes show like any other lane.
- **Pause, resume, remove.** `set_schedule` (or `ak schedule pause|resume|remove ID`) changes one, and each change is audited. Resume starts at the first slot after now, with no catch-up. Remove keeps the row, so `list_schedules` with `all` still shows it. The kernel never removes a schedule on its own.
- **Retries.** A `key` makes creation safe to repeat: a key already used returns that schedule and makes no other.

Workers can't make or change schedules. Future work: sources and digests for app feeds, and cost limits.

## Bearings snapshot

`bearings` (or `ak bearings [-json] [-repo R] [-since D] [-workspace W]`) gives four sections: Your call, Recently landed, Underway and Next. Your call has questions, stopped lanes, dead events, PRs ready to merge, unreviewed memory and reports waiting for cleanup. Underway has each lane's activity, PR, cached CI and review state. Next names what queued work waits on. `since` filters only Recently landed, 24 hours by default.

It's read-only. It never calls the forge or starts a supervisor. It uses only the poller's stored reads, each with its age. "Ready to merge" needs an open, mergeable PR with green CI. It also needs the kernel reviewer's approval of the current head when review is on. And it needs a clean typed PR review verdict on that exact head. A green PR without that verdict shows as "PR green, no PR review on this head". That's advice for you, not permission to merge.

Bearings and catch-up also name the captain session. That is the chat that made the last captain tool call. They give the exact command to resume it when the harness gave its id. They also give the supervisor's last heartbeat. After a restart, that's how you get back to the chat that was acting as captain.

## Captain tool calls

You don't type these. The assistant does. Each example is a tool name and its JSON arguments.

Start a dev lane:

```text
submit_task {"repo": "app", "task": "Fix the login redirect. Add a test that fails before the fix."}
```

Start a report lane on a PR. The `pr` field is a string. It takes a number or a URL:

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
