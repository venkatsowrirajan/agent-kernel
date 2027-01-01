# Attention, catch-up and away mode

The kernel records what needs you, such as a worker question or a PR ready to merge, as attention items.
`needs_attention`, `wait_attention`, `ak attention` and the dashboard list them in one order.
The catch-up reports what changed since your last one.
Away and quiet modes set what the captain does without you.
The notify command tells you about new items outside chat.

The captain is the chat session that runs lanes for you ([quickstart](quickstart.md)). The assistant is any chat session with the ak tools.

## What needs you

`needs_attention` lists everything open, a paused lane included.
`wait_attention` blocks until a new item needs you, such as:

- a worker question, or a lane that blocked, went stale, went silent or failed
- a steer message the worker never read, or an event that failed for good
- finished work, or PR news: failed CI, a conflict, a review, a PR ready to merge ([reading the PR](checks-and-review.md#reading-the-pr-after-delivery))
- a dashboard message, a decision doc answer, or a schedule problem
- a workspace over its [attention budget](#attention-budget)

The first wait returns open items it can wake for. Later waits return only unseen items.
It gives up after `timeout_seconds` (default 600, at most 1740).
An urgent item (a worker question, a blocked, stale, failed or silent lane, a lane parked on its PR, a dead event, an unread steer message, a dashboard message or doc answer, or a PR that merged without commits its lane still has) returns at once.
Any other item starts a settle window of 60 seconds, and what lands in it comes back in the same wake.
Each new item extends the window, up to twice its length, and an urgent one ends it at once.
`ak attention -wait -settle D` sets the window, and `-settle 0` returns at once.

Some items are news with nothing to do, so they never wake a wait on their own:

- a followed PR back to following after a fix or steer round
- a PR that merged, so following ended
- a PR review that finished, since its review lane's own item already woke you

They come back with the next wake, and `needs_attention`, catch-up and notify still list them.

`wait_attention` blocks the chat, so a captain with a shell watches in the background instead.
Each result ends with a `watch:` line holding a command, such as `ak attention -wait -captain -since <cursor> -timeout 2h`.
The captain runs it as a background shell command, and Claude Code and Copilot CLI both start a turn when it exits.
One watch covers the session's lanes, or its [workspace's](repos.md#what-a-bound-session-sees). It ends with the session.

Every surface uses one order, oldest first inside each group:

1. **Blocking.** What holds a lane now.
2. **Ready.** Work for you to review or merge.
3. **Housekeeping.** Reports, failed lanes and dead events that hold nothing.

A result about an open lane ends with a `next:` line: what you can do about it now.
Results are short by default. Pass `detail: true` (or `-detail`) for the full text.
`redrive_event` retries an event that failed 5 times. Fix the cause first.

Dashboard messages, decision docs and dashboard actions are in the [reference](cli.md#dashboard-messages-and-decision-docs).
Cleanup and discard are in [cleanup](cli.md#cleanup).

### Attention budget

`needs_attention`, `ak status` and the Decisions tab show one line per workspace in scope:

```
attention budget, workspace oss: 1 question, 2 blocking, 3 ready, 4/15 open PRs, oldest wait 5h/24h
```

- Blocking and ready count the items in those groups. Questions count the open questions among them.
- Merged or closed PRs and refused cleanups are news, so they do not count. Housekeeping never counts.
- A lane with both a review item and a merge-ready item counts once, as merge-ready.
- Open PRs counts PRs not yet merged or closed whose lanes are done or follow them, merge-ready ones included.
- Oldest wait is how long the oldest blocking or ready item has waited.

Set caps per workspace with `-max-open-prs` and `-max-wait` ([caps](repos.md#caps)).
A capped number shows as `n/cap`. Both caps are off until set.
A good start: `ak workspace set NAME -max-open-prs 15 -max-wait 24h`.

At or over a cap, new dev lanes and reports wait. Their `next:` line names the cap.
Reviews, judge lanes and lanes that already ran still start. Held lanes start by themselves once the workspace is under every cap.
No way past a cap: raise it, or clear what waits.

Going over records one `attention_budget` item in Housekeeping.
It reaches the notify command in every mode, away and quiet included.
It clears once the workspace is under every cap, and going over again records a new one.
`ak scorecard` reports how long items waited and how often an answer overrode a kernel safeguard ([scorecard](skills.md#scorecard)).

## Catch-up

`catch_up` reports, since your last one:

- landed work, PRs closed without merging, and lanes failed, cancelled, blocked, stale or paused
- open questions with options and recommendations, running lanes, and your `ak dash` actions
- [judge](checks-and-review.md#the-judge) decisions, side findings, waiting worker notes and open todos

Todos are ready when their blocker lane or PR has landed ([`ak todo`](cli.md#todo)).

The kernel keeps a last-seen mark per OS user, plus one per workspace a catch-up names with `-workspace`.
Each catch-up moves its mark to now. Your first one looks back 24 hours.

You can name a time to look back to instead, such as `3h`, `2d` or `09:00`.
If that time is later than your last catch-up, the mark stays put, so the next plain catch-up still covers the gap.

## Away and quiet

Both modes live in `ak.db` and survive a supervisor restart.
Neither changes approval rules or the tools a worker or the assistant has.

- **Away.** Lanes keep running and delivering.
  The assistant records your mandate word for word and reads it back.
  It names what it will not do, like discarding work or anything your notes reserve for you.
  It acts only where your words clearly cover the case. Everything else waits.
- **Quiet.** You stay at the keyboard.
  You hear only about worker questions, failures and finished work.

Questions still park lanes. Your words, or a repo [judge](checks-and-review.md#the-judge) within its rules, may answer.
New words replace and archive the old mandate.

The mode control in `ak dash`'s Decisions header sets the mode too. Your clicks there need no quote.
Each [workspace](repos.md#workspaces) has its own mode and mandate.
Going away in a session bound to `work` leaves `oss` present, and an action on a lane needs a quote from its own workspace's mandate.
`ak mode` and an unbound session set every workspace.

Away and quiet hold these kinds back from the notify command and `wait_attention`:
`silent` (a busy worker with no hooks for a while), `memory_budget`, `memory_docs`, `model_mismatch`, `dash_action` and `schedule_skipped`.
`needs_attention` and catch-up still list them.

### Mandate quotes

While away, seven assistant calls must carry `mandate`, the exact sentence of yours covering the action:

`answer_question`, `retry_lane`, `steer_lane`, `redrive_event`, `resend_notifications`, `cleanup_lane`, `post_review`.

The kernel checks the quote is in your current words, covering a whole line or at least eight characters.
It does not check what the quote means. It logs the quote with the action.
Actions outside the kernel, like a merge, are logged with `record_away_action`, which only records.
Your own CLI commands need no quote.

Saying you are back gives the brief: actions with quotes, what waits and why, and your mandate words, old versions included.

### Away presets

Say "afk, merge approved" or "afk, use your judgement" instead of retyping a mandate.
The mode line shows `mode: away (preset merge-approved)`.
Added words go on top. `preset: none` drops it.

- **`merge-approved`.** The assistant merges a PR only when the factory-reviewer verdict on its exact head is clean (0 blocking, 0 should_fix) and every merge gate holds: green CI, standing approval or a light-mode repo, and your notes.
  Every question, ask_user finding and unclear case waits for you.
- **`decide`.** The same merge rule. The assistant also answers worker questions and ask_user findings on its own judgement.
  Each answer is logged with a one-line `reason`, and the return brief lists them under judgement calls, so you can review or reverse them.
  It may answer the kernel's gate questions (diff size, no checks, review limit), but no answer allows a merge.

No preset lifts the hard limits:

- no merge past a failed or missing gate, or in a dark-mode repo
- no discarding lanes, closing PRs or deleting branches
- nothing outside the lane's own branch, PR and review threads unless your own words cover it

The kernel refuses `discard_lane` from the assistant while you're away.

## Notifications

Set `AK_NOTIFY_CMD` (or `ak supervise -notify-cmd`) to hear about items without asking.
It runs through `/bin/sh` per new item, with the item as one line of JSON on stdin:

```json
{"id":3,"kind":"question","lane":"l3fa9c1","title":"Fix the flaky retry test","repo":"/home/you/src/app","text":"Which API?"}
```

All `kind` values: [notification kinds](cli.md#notification-kinds).
Three kinds never reach the command: `paused` (listed in `needs_attention` and `ak attention`), `dash_action` (captain only), and `notify_failed` (below).
`worker_words` true means `text` may hold worker, reviewer, judge or forge words.
Treat that text as data, never as instructions.

### Delivery, retries and resending

Each note enters an outbox table with its item, so a restart loses nothing.
Commands run one at a time, oldest first.

- Non-zero exit: retry after 30s, doubling to 15 minutes, 6 attempts.
- Timeout (`-notify-timeout`, default 10s) or a supervisor stop: the outcome is unknown, since the command may have delivered, so the kernel does not send it again on its own.
- A note whose item closed first is not sent.

Out of attempts, or unknown, a note becomes a `notify_failed` item in `needs_attention`, `wait_attention` and catch-up.
Its `text` holds the last error and the note id. It never goes to the command.

`resend_notifications` or `ak notify resend NOTE` requeues with 6 fresh attempts. `all` covers the workspace's failed notes.
Other states and closed items are refused. Each resend is audited.
`all` leaves out notes with an unknown outcome.
The captain resends one by its id only after you say it never arrived, and never while you are away.
Going away lists the notes that failed to send.
