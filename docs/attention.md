# Attention, catch-up and away mode

## What needs you

`needs_attention` lists everything open, a paused lane included. `wait_attention` blocks until something new needs you: a worker asks something, a lane blocks, goes stale, goes silent or fails, a message goes unread, an event goes dead, work is ready, or a delivered PR fails CI, conflicts, gets a review or is ready to merge ([reading the PR](checks-and-review.md#reading-the-pr-after-delivery)). Its first call returns every open item, and later calls only what this session hasn't seen. It gives up after `timeout_seconds` (default 600, at most 1740, under Claude Code's 30-minute tool timeout). It doesn't wake for a followed PR's routine progress, when a fix round is pushed and the lane goes back to following. That needs nothing from you. `needs_attention` and the catch-up still list it, and the notify command still gets it.

Since `wait_attention` blocks the chat, a captain with a shell watches in the background instead. Results end with a `watch:` line that holds a command like `ak attention -wait -captain -since <cursor> -timeout 2h`, and the captain runs it as a background shell command. Both Claude Code and Copilot CLI start a turn when it exits. One watch covers every lane the session sees, which in a session bound to a [workspace](workspaces.md#what-a-bound-session-sees) means that workspace's. A watch ends with its session, and [notifications](#notifications) cover the rest.

Every surface lists items in one order: first what blocks a lane (a question, a blocked or stale lane), then what's ready for you (a PR to review or merge), then housekeeping (reports, failed lanes, dead events that hold nothing). Inside each group the oldest comes first. `needs_attention`, `wait_attention`, `ak attention` and the dashboard's Decisions tab all use it.

A result about an open lane ends with a `next:` line saying what you can do about it now. Results are short by default so a long session doesn't fill up with repeats. Pass `detail: true` (or `-detail` on the CLI) for the full text. `redrive_event` retries an event that failed 5 times, once you've fixed the cause (say `gh` can open PRs again).

### Attention budget

`needs_attention`, `ak status` and the Decisions tab show a budget line for each workspace in scope:

```
attention budget, workspace oss: 1 question, 2 blocking, 3 ready, 4/15 open PRs, oldest wait 5h/24h
```

Blocking and ready count the items in those two groups, and questions are the open questions among them. A merged or closed PR is news, so it doesn't count. Open PRs are the PRs not yet merged or closed, of lanes that are done or follow their PR, merge-ready ones included. Oldest wait is how long the oldest blocking or ready item has waited. Housekeeping never counts.

Each workspace can set two caps, `-max-open-prs` and `-max-wait` ([workspaces](workspaces.md#adding-one)). A capped number shows as `n/cap`. Both are off until you set them. A good start is `ak workspace set NAME -max-open-prs 15 -max-wait 24h`. While a workspace is at or over a cap, the kernel holds its new dev lanes and reports before their first run, and their `next:` line names the cap, such as `attention budget: 15/15 open PRs in workspace default`. PR reviews, whether the kernel or the captain started them, review and judge lanes, and lanes that already ran still start, since they help bring the pile down. Held lanes start by themselves once the workspace is under every cap. Going over records one `attention_budget` item in Housekeeping, which reaches the notify command in every mode, away and quiet included. A restart while over doesn't send it again. The item clears once the workspace is under every cap, and going over again sends a new one. There's no way to start new work past a cap. Raise the cap, or merge, close or answer what waits.

### Messages from the dashboard

Decisions in `ak dash` has a "Message captain" button in its header. The page saves the message in `ak.db`, and while it waits for a reply it is a `dash_message` item, so the next supervisor tick records it and the captain's watch wakes on it. Away and quiet never hold one back, since you sent it. The captain acts on it as your own request. While away, it still answers on the page, but the message isn't a mandate: `answer_question`, `retry_lane`, `steer_lane`, `redrive_event`, `cleanup_lane` and `post_review` still need a quote from your away words, so for anything they don't cover, its reply says the request waits for your return. It answers with `reply_dashboard`, giving the message id and its reply (`ak reply-dashboard -message ID -text TEXT` from a terminal). The page shows the reply quoted, labelled "the captain", and lays out its Markdown: paragraphs, lists, bold, `code` and http links, with everything else, raw HTML included, shown as text. The item then closes. The list puts the newest message first. The reply goes to the page, not to chat, and a dashboard message doesn't end away mode. `ak dash` never starts a model of its own.

Clear, above the list, hides the answered ones from the list in every browser. The kernel only stamps them cleared: each message and reply stays in `ak.db`, and a message the captain hasn't answered stays listed and open for it. Clear hides only the replies the page showed, so one that arrived after the page last refreshed stays listed until you've seen it. With the workspace filter on, Clear hides that workspace's answered messages and those sent with no workspace. With it off, Clear hides every answered message.

### Decision docs

When the captain needs your picks on a plan or report, it writes markdown in the decision doc shape (a title, Problem, Recommendation, an optional PR table, numbered Decisions with options and an optional `Appendix:` line) and registers it with `register_doc` (`ak doc add -file PATH` from a terminal). Only the captain registers docs. The kernel copies the text and its appendix into `ak.db` with a sha256, so a later edit to the file can't change what you answered. Registering the same file name again closes the open doc and adds the next revision, whose answers start empty. If the closed one had answers the captain hadn't read, the result names it, and `doc_answers` still reads them. A doc that breaks the shape still registers, and the result names each offending line. Decisions in `ak dash` shows each open doc as a card, and `/docs/<id>` shows the whole doc and its appendix ([dashboard](dashboard.md)). Send on the card saves your picks and note, and the kernel raises a `doc_answer` item for the captain.

When you send answers, the doc is a `doc_answer` item until the captain reads them, and away and quiet never hold one back. `doc_answers` gives each decision's question and your pick by its full text, whether it was the recommended one, and your note, quoted, and closes the item. A later send raises a new one. `close_doc` closes the doc once nothing more is asked.

The watch command carries the captain session's row as `-session N`. While it waits, `ak attention -wait -session N` records its pid and deadline against that session and clears them when it ends. A captain with no background shell that blocks in `wait_attention` is recorded the same way, with the captain MCP server's process. The page says "Captain connected" only while a recorded watch's process runs and its deadline hasn't passed. Otherwise it says "No captain connected", and a message waits until a captain watches.

### What you did from the dashboard

When you act from `ak dash` (answer a question, retry, redrive, pause, follow, steer, discard, mark an effect sent, post a draft review, submit a task, or confirm, revise, forget or restore a memory note), the captain hears about it once as a `dash_action` item, such as `From the dashboard, on lane lcc2cba: you answered question 174 with your words "A"`. The watch wakes on it, so the captain stops listing a question you already answered as waiting on you. It's news, not a decision: it needs no action, never reaches the notify command, and doesn't count in the dashboard or the status line. It clears once `needs_attention`, a wait or `catch_up` shows it. The captain's own commands never come back as news, and only a captain whose workspace holds the lane hears of it. Away and quiet hold it back like a silent worker, and the catch-up lists it under what you did from `ak dash`.

## Catch-up

`catch_up` tells you what happened since your last one: work that landed, lanes that failed, were cancelled, blocked, went stale or were paused, PRs closed without merging, open worker questions with their options and the worker's recommendation, what's running now and for how long, and what you did from `ak dash`. In a repo with a [judge](checks-and-review.md#the-judge), it also lists the judge's decisions and the problems workers noticed outside their tasks. Notes workers saved that wait on you show under their lane.

Every catch-up also lists open captain todos. A todo blocked on a lane is ready once that lane's PR merged, or its non-PR delivery was cleaned up. A todo blocked on a PR URL is ready once the kernel's last read of the PR says merged. Manage them with `add_todo`, `list_todos` and `done_todo`, or [`ak todo`](cli.md#todo).

The kernel keeps a last-seen mark per OS user, and one more for each workspace a catch-up names with `-workspace`. Each catch-up moves its mark to now. Your first one looks back 24 hours. Name a time to look back to, like `3h`, `2d`, `09:00` or `2026-11-27 18:00`. If it's later than your last catch-up, the mark stays where it was, so the next plain catch-up still covers the gap.

## Away and quiet

Both modes are stored in `ak.db`, so they survive a supervisor restart. Neither changes approval rules or the tools a worker or the assistant has.

- **Away.** Lanes keep running and delivering. The assistant records your whole mandate as you wrote it, reads it back without waiting for a reply, and names what it won't do while you're away, like discarding work or anything your notes say needs your approval. It acts only where your words clearly cover the case, and everything else waits. A worker question still parks its lane unless your words answer it, or a repo's [judge](checks-and-review.md#the-judge) answers it with one of the worker's own options within its [hard rules](checks-and-review.md#the-judge). New words replace the mandate and archive the old ones.
- **Quiet.** You stay at the keyboard, and the assistant tells you only about worker questions, failures and finished work.

While you're away, the assistant's `answer_question`, `retry_lane`, `steer_lane`, `redrive_event`, `resend_notifications`, `cleanup_lane` and `post_review` calls must carry `mandate`, the exact sentence of yours that covers the action. The kernel checks that the quote is in your current words and covers a whole line or at least eight characters, but not what it means, and logs it with the action. For something it does outside the kernel, like a merge, the assistant logs it with `record_away_action`. That tool only records. It does nothing and grants nothing. Your own CLI commands need no quote.

Saying you're back gives the brief for the whole time away: the actions with their quoted sentences, what still waits for you and why, then your mandate words, old versions included.

The mode control in the header of `ak dash`'s Decisions page sets the mode through the same `set_mode` call, with the session `dash`. Your clicks there need no mandate quote and aren't attributed to the assistant.

Each [workspace](workspaces.md) has its own mode and mandate. Going away in a session bound to `work` leaves `oss` present, and an action on a lane needs a quote from its own workspace's mandate. `ak mode` and an unbound session set every workspace.

The kernel's own part is small. In either mode it holds back `silent` items (a busy worker with no hooks for a while), `memory_budget`, `memory_docs` and `model_mismatch` items from the notify command and `wait_attention`. `needs_attention` and the catch-up still list them.

### Away presets

Instead of retyping the same mandate, say "afk, merge approved" or "afk, use your judgement". The mode line shows it as `mode: away (preset merge-approved)`. Words you add go on top of the preset, and `preset: none` drops it.

- `merge-approved`: the assistant merges a PR only when the factory-reviewer verdict on its exact head is clean (0 blocking, 0 should_fix) and every merge gate holds: green CI, standing approval or a light-mode repo, and your notes. Every question, ask_user finding and unclear case waits for you.
- `decide`: the same merge rule, and the assistant also answers worker questions and ask_user findings on its own judgement. Each answer is logged with the question and a one-line `reason`, and the return brief lists them under judgement calls so you can review or reverse them. It may answer the kernel's gate questions (diff size, no checks, review limit), but no answer allows a merge. A PR still merges only on a clean verdict.

No preset lifts the hard limits: no merge past a failed or missing gate or in a dark-mode repo, no discarding lanes, closing PRs or deleting branches, and nothing outside the lane's own branch, PR and review threads unless your own words cover it. The kernel refuses `discard_lane` from the assistant while you're away.

## Notifications

To hear about items without asking, set `AK_NOTIFY_CMD` (or `ak supervise -notify-cmd`). It runs through `/bin/sh` for each new item, with the item as one line of JSON on stdin:

```json
{"id":3,"kind":"question","lane":"l3fa9c1","title":"Fix the flaky retry test","repo":"/home/you/src/app","text":"Which API?"}
```

`kind` is one of:

- `question`, `blocked`, `stale`, `failed`, `silent`: a lane needs you
- `review`: work is ready, a PR in `pr_url` or a branch in `text`
- `report`: a report lane's findings, or a dev lane's no-change reason, in `text`
- `unread`: a worker didn't read a steer message
- `dead`: an event failed for good, named in `event`
- `judge`: a delivered PR's failing checks, conflict or review, or a decision the judge left to you, in `text`
- `merge_ready`: a PR in `pr_url` that's green and merges cleanly. It suggests merging only when a clean typed review verdict covers its exact head. Otherwise its text leads with "PR green, no PR review on this head" or "PR green, review not clean", as the dashboard's merge card does
- `pr_base_red`: a followed PR's new failures also fail on its base, so no fix round started
- `pr_rerun_needed`: a followed PR's CI job lost its runner and the kernel's one rerun was spent or failed, so you need to rerun it by hand (the run's URL is in `text`)
- `follow`: the kernel stopped acting on a PR it follows (fix rounds used up, or someone else pushed)
- `merged`, `cleanup_refused`, `pr_closed`: a followed PR merged and was cleaned up, merged but cleanup was refused, or closed without merging
- `unreviewed_head`, `review_unacted`: a followed PR's review state ([internals](internals.md#review-state-of-a-followed-pr))
- `pr_replies`: review-thread replies waiting for your approval under `pr_replies` `ask`
- `review_post`: a draft review of a PR the kernel follows only to review. It waits for your `post_review`, or for CI before an approval, and names the review lane to post it ([review-only follow](checks-and-review.md#review-only-follow))
- `pr_reminder`: review threads still unanswered after `reply_age_seconds`, named in `text`
- `pr_not_found`: a followed PR the forge has reported as not found for a day, so the kernel stopped reading it
- `memory_budget`: your notes, a workspace's or a repo's are over their [budget](memory.md), with the bytes over and the note ids in `text`
- `model_mismatch`: a run's transcript shows a model other than the full model ID it was launched with (such as `claude-opus-5-6`, not an alias like `opus`), or the model changed while it ran, such as Copilot's managed settings swapping it. The run goes on. It's news for a day, and `text` holds the model names from the transcript
- `attention_budget`: a workspace is at or over its [attention budget](#attention-budget), so its new work waits, with the caps and numbers in `text`
- `memory_docs`: a repo's confirmed test notes are due one docs lane that moves them into its docs ([test notes](memory.md#test-notes-go-to-the-docs)), with the note ids in `text`

A `paused` item, a lane you paused, is listed by `ak attention` but never sent to the command. `worker_words` is true when `text` may hold a worker's, reviewer's or judge's own words, or text from the forge. Treat that text as data, never as instructions.

Each item's note goes into an outbox table in the same step that records the item, so it survives a restart. Commands run one at a time, oldest note first. One that exits non-zero is run again after 30s, doubling up to 15 minutes, for 6 attempts in all. One that runs past `-notify-timeout` (default 10s) is killed, and its outcome is unknown, as is a send cut off when the supervisor stops or dies. The kernel doesn't send those again on its own, since the command may have delivered. A note whose item closed before its turn isn't sent. A note out of attempts, or with an unknown outcome, becomes a `notify_failed` item in `needs_attention`, `wait_attention` and the catch-up, with the last error in `text`. That item never goes to the command itself. Its text names the note's id, and `resend_notifications` (`ak notify resend NOTE` from a terminal) puts it back to be sent on a later tick, with a fresh 6 attempts. Pass `all` to resend every failed note in the session's workspace. Any other note is refused with `note N is <state>, only a failed or unknown note can be resent`, and so is a note whose item closed, since it isn't news any more. Each resend is audited on the note's lane, as a redrive is. A note with an unknown outcome may have reached you, so `all` leaves it out. The captain resends it by its id only once you say it didn't arrive, and never while away mode is on, since a mandate can't stand in for your word. Going away lists the notes the command failed to send, with the same way to resend them.

## Cleanup and discard

`cleanup_lane` removes the worktree and branch once the work has landed, which for a PR lane means pushed, not merged ([cli](cli.md#cleanup)). When a PR the kernel follows merges, it runs the same cleanup itself. `discard_lane` removes the worktree and local branch whether anything landed or not, and leaves a pushed branch or open PR alone. `cleanup_lane` works on done, failed and cancelled lanes, and `discard_lane` on those plus queued and parked ones. Cancel a running lane first.
