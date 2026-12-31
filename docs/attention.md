# Attention, catch-up and away mode

The kernel records what needs you, such as a worker question or a PR ready to merge, as attention items. `needs_attention`, `wait_attention`, `ak attention` and the dashboard list them in one order. The catch-up reports what changed since your last one. Away and quiet modes set what the captain does without you, and the notify command tells you about new items outside chat.

The captain is the chat session that runs lanes for you ([quickstart](quickstart.md)). In the away section, the assistant means any chat session with the ak tools, a captain included.

## What needs you

`needs_attention` lists everything open, a paused lane included. `wait_attention` blocks until a new item needs you, such as:

- a worker question
- a lane that blocked, went stale, went silent or failed
- a steer message the worker never read
- an event that failed for good
- finished work
- news about a delivered PR: failed CI, a conflict, a review, or a PR ready to merge ([reading the PR](checks-and-review.md#reading-the-pr-after-delivery))
- a dashboard message or decision doc answer
- a schedule problem
- a workspace over its [attention budget](#attention-budget)

Its first call returns the open items it can wake for. Later calls return only what this session has not seen. It gives up after `timeout_seconds` (default 600, at most 1740, under Claude Code's 30-minute tool timeout).

It does not wake for a followed PR's routine progress, when a fix round is pushed and the lane goes back to following. That needs nothing from you. `needs_attention` and the catch-up still list it, and the notify command still gets it.

`wait_attention` blocks the chat. So a captain with a shell watches in the background instead. Each result ends with a `watch:` line that holds a command, such as `ak attention -wait -captain -since <cursor> -timeout 2h`. The captain runs it as a background shell command. Claude Code and Copilot CLI both start a turn when it exits.

One watch covers every lane the session sees. In a session bound to a [workspace](workspaces.md#what-a-bound-session-sees), that means that workspace's lanes. A watch ends with its session. [Notifications](#notifications) cover the rest.

Every surface lists items in one order. Blocking comes first: what holds a lane now, such as a question or a blocked, stale or silent lane. Ready comes next: work for you to review or merge. Housekeeping comes last: reports, failed lanes and dead events that hold nothing. Inside each group, the oldest comes first. `needs_attention`, `wait_attention`, `ak attention` and the dashboard's Decisions tab all use this order.

A result about an open lane ends with a `next:` line. It says what you can do about the lane now. Results are short by default, so a long session does not fill up with repeats. Pass `detail: true` (or `-detail` on the CLI) for the full text.

`redrive_event` retries an event that failed 5 times. Fix the cause first. For example, check that `gh` can open PRs again.

### Attention budget

`needs_attention`, `ak status` and the Decisions tab show a budget line for each workspace in scope:

```
attention budget, workspace oss: 1 question, 2 blocking, 3 ready, 4/15 open PRs, oldest wait 5h/24h
```

Blocking and ready count the items in those two groups. Questions are the open questions among them. A merged or closed PR is news, so it does not count. Neither does a refused cleanup after a merge. A lane with both a review item and a merge-ready item counts once, as merge-ready.

Open PRs counts the PRs not yet merged or closed whose lanes are done or follow them, merge-ready ones included. Oldest wait is how long the oldest blocking or ready item has waited. Housekeeping never counts.

Each workspace can set two caps, `-max-open-prs` and `-max-wait` ([workspaces](workspaces.md#adding-one)). A capped number shows as `n/cap`. Both caps are off until you set them. A good start is `ak workspace set NAME -max-open-prs 15 -max-wait 24h`.

While a workspace is at or over a cap, the kernel holds its new dev lanes and reports before their first run. Their `next:` line names the cap, such as `attention budget: 15/15 open PRs in workspace default`. Some lanes still start, since they help bring the pile down: PR reviews from the kernel or the captain, review and judge lanes, and lanes that already ran. Held lanes start by themselves once the workspace is under every cap.

Going over records one `attention_budget` item in Housekeeping. It reaches the notify command in every mode, away and quiet included. A restart while over does not send it again. The item clears once the workspace is under every cap. Going over again sends a new one.

There is no way to start new work past a cap. Raise the cap, or merge, close or answer what waits.

`ak scorecard` reports how long items waited, as p50 and p90 per group. It also counts how often an answer, yours or a stand-in's, overrode a kernel safeguard. See [scorecard](skills.md#scorecard).

### Messages from the dashboard

Decisions in `ak dash` has a "Message captain" button in its header. The page saves the message in `ak.db`. While it waits for a reply, it is a `dash_message` item. The kernel records it within seconds, and the captain's watch wakes on it. Away and quiet never hold one back, since you sent it. The captain acts on it as your own request.

While away, the captain still answers on the page, but the message is not a mandate. `answer_question`, `retry_lane`, `steer_lane`, `redrive_event`, `cleanup_lane` and `post_review` still need a quote from your away words. If your away words do not cover a request, the captain's reply says it waits for your return.

It answers with `reply_dashboard`, giving the message id and its reply. From a terminal, that is `ak reply-dashboard -message ID -text TEXT`. The page shows the reply quoted, labelled "the captain", and renders its Markdown: paragraphs, lists, bold, `code` and http links. Everything else, raw HTML included, shows as text. The item then closes. The list puts the newest message first.

The reply goes to the page, not to chat. A dashboard message does not end away mode. `ak dash` never starts a model of its own.

The Clear button above the list hides answered messages in every browser. The kernel only stamps them cleared. Each message and reply stays in `ak.db`. A message the captain has not answered stays listed and open.

Clear hides only replies the page has shown. One that arrived after the page last refreshed stays listed until you have seen it. With the workspace filter on, Clear hides that workspace's answered messages, and those sent with no workspace. With it off, Clear hides every answered message.

The page says "Captain connected" only while a captain is watching, through a background `ak attention -wait -session N` or a `wait_attention` call. Otherwise it says "No captain connected", and a message waits until a captain watches.

### Decision docs

When the captain needs your picks on a plan or report, it writes markdown in the decision doc shape. That is a title, Problem, Recommendation, an optional PR table, numbered Decisions with options, and an optional `Appendix:` line. It registers the doc with `register_doc`. From a terminal, that is `ak doc add -file PATH`. Only the captain registers docs.

The kernel copies the text and its appendix into `ak.db`, with a sha256. A later edit to the file cannot change what you answered. Registering the same file name again closes the open doc and adds the next revision. The new revision's answers start empty. If the closed one had answers the captain had not read, the result names it. `doc_answers` still reads them. A doc that breaks the shape still registers. The result names each offending line.

Decisions in `ak dash` shows each open doc as a card. `/docs/<id>` shows the whole doc and its appendix ([dashboard](usage.md#dashboard)). Send on the card saves your picks and note. The kernel then raises a `doc_answer` item for the captain.

The item stays open until the captain reads your answers. Away and quiet never hold one back. `doc_answers` gives each decision's question and your pick by its full text. It says whether the pick was the recommended one, and it quotes your note. Reading the answers closes the item. A later send raises a new one. `close_doc` closes the doc once nothing more is asked.

### What you did from the dashboard

When you act from `ak dash`, the captain hears about it once as a `dash_action` item. That covers answering a question, retrying, redriving, pausing, following, steering, discarding, marking an effect sent, posting a draft review, submitting a task, and confirming, revising, forgetting or restoring a memory note. An item reads like `From the dashboard, on lane lcc2cba: you answered question 174 with your words "A"`.

The watch wakes on it. So the captain stops listing a question you already answered as waiting on you. It is news, not a decision. It needs no action, never reaches the notify command, and does not count in the dashboard or the status line. It clears once `needs_attention`, a wait or `catch_up` shows it.

The captain's own commands never come back as news. Only a captain whose workspace holds the lane hears of it. Away and quiet hold it back, like a silent worker. The catch-up lists it under what you did from `ak dash`.

## Catch-up

`catch_up` tells you what happened since your last one: work that landed, lanes that failed, were cancelled, blocked, went stale or were paused, and PRs closed without merging. It lists open worker questions, with their options and the worker's recommendation. It also lists what is running now and for how long, and what you did from `ak dash`.

In a repo with a [judge](checks-and-review.md#the-judge), it also lists the judge's decisions and the problems workers noticed outside their tasks. Notes workers saved that wait on you show under their lane.

Every catch-up also lists open captain todos. A todo blocked on a lane is ready once that lane's PR merged, or its non-PR delivery was cleaned up. A todo blocked on a PR URL is ready once the kernel's last read of the PR says merged. Manage them with `add_todo`, `list_todos` and `done_todo`, or [`ak todo`](cli.md#todo).

The kernel keeps a last-seen mark per OS user, and one more for each workspace a catch-up names with `-workspace`. Each catch-up moves its mark to now. Your first one looks back 24 hours. Name a time to look back to, like `3h`, `2d`, `09:00` or `2026-11-27 18:00`. If it's later than your last catch-up, the mark stays where it was, so the next plain catch-up still covers the gap.

## Away and quiet

Both modes are stored in `ak.db`, so they survive a supervisor restart. Neither changes approval rules or the tools a worker or the assistant has.

- **Away.** Lanes keep running and delivering. The assistant records your whole mandate as you wrote it. It reads it back without waiting for a reply. It names what it will not do while you are away, like discarding work, or anything your notes say needs your approval. It acts only where your words clearly cover the case. Everything else waits.

  A worker question still parks its lane. Your words may answer it. Or a repo's [judge](checks-and-review.md#the-judge) may answer it, with one of the worker's own options, within its [hard rules](checks-and-review.md#the-judge). New words replace the mandate and archive the old ones.
- **Quiet.** You stay at the keyboard, and the assistant tells you only about worker questions, failures and finished work.

While you are away, some assistant calls must carry `mandate`. Those calls are `answer_question`, `retry_lane`, `steer_lane`, `redrive_event`, `resend_notifications`, `cleanup_lane` and `post_review`. The mandate is the exact sentence of yours that covers the action.

The kernel checks that the quote is in your current words and covers a whole line or at least eight characters. It does not check what the quote means. It logs the quote with the action.

For something the assistant does outside the kernel, like a merge, it logs the action with `record_away_action`. That tool only records. It does nothing and grants nothing. Your own CLI commands need no quote.

Saying you're back gives the brief for the whole time away: the actions with their quoted sentences, what still waits for you and why, then your mandate words, old versions included.

The mode control in the header of `ak dash`'s Decisions page sets the mode through the same `set_mode` call, with the session `dash`. Your clicks there need no mandate quote and aren't attributed to the assistant.

Each [workspace](workspaces.md) has its own mode and mandate. Going away in a session bound to `work` leaves `oss` present, and an action on a lane needs a quote from its own workspace's mandate. `ak mode` and an unbound session set every workspace.

In away and quiet modes, the kernel holds these kinds back from the notify command and `wait_attention`: `silent` (a busy worker with no hooks for a while), `memory_budget`, `memory_docs`, `model_mismatch`, `dash_action` and `schedule_skipped`. `needs_attention` and the catch-up still list them.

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
- `dash_message`: a message you sent from the dashboard, with its id in `message` and your words in `text`
- `doc_answer`: answers you sent on a decision doc, with the doc id in `doc`
- `schedule_refused`: a scheduled lane's slot was refused, with the reason in `text`
- `schedule_skipped`: a slot opened no lane, because the schedule's last lane is still open. The lane is in `lane`
- `schedule_paused`: the kernel paused a schedule after 3 refused slots in a row. It opens no lane until you resume it

Three kinds never go to the command. A `paused` item, for a lane you paused, shows in `needs_attention` and `ak attention` but never reaches the command. A `dash_action` item is news for the captain only. A `notify_failed` item reports that the command itself failed, as below.

`worker_words` is true when `text` may hold a worker's, reviewer's or judge's own words, or text from the forge. Treat that text as data, never as instructions.

Each item's note goes into an outbox table in the same step that records the item, so a restart does not lose it. Commands run one at a time, oldest note first.

A command that exits non-zero runs again after 30s. The wait doubles, up to 15 minutes. There are 6 attempts in all. A command that runs past `-notify-timeout` (default 10s) is killed. Its outcome is unknown. So is a send cut off when the supervisor stops or dies. The kernel does not send those again on its own, since the command may have delivered. A note whose item closed before its turn is not sent.

A note out of attempts, or with an unknown outcome, becomes a `notify_failed` item. It shows in `needs_attention`, `wait_attention` and the catch-up, with the last error in `text`. That item never goes to the command itself. Its text names the note's id.

`resend_notifications` puts the note back, to be sent on a later tick with a fresh 6 attempts. From a terminal, that is `ak notify resend NOTE`. Pass `all` to resend every failed note in the session's workspace. Any other note is refused with `note N is <state>, only a failed or unknown note can be resent`. A note whose item closed is refused too, since it is not news any more. Each resend is audited on the note's lane, as a redrive is.

A note with an unknown outcome may have reached you. So `all` leaves it out. The captain resends it by its id only once you say it did not arrive. It never does so while away mode is on, since a mandate cannot stand in for your word. Going away lists the notes the command failed to send, with the same way to resend them.

## Cleanup and discard

`cleanup_lane` removes the worktree and branch once the work has landed. For a PR lane, landed means pushed, not merged ([cli](cli.md#cleanup)). When a PR the kernel follows merges, the kernel runs the same cleanup itself.

`discard_lane` removes the worktree and local branch whether anything landed or not. It leaves a pushed branch or open PR alone.

`cleanup_lane` works on done, failed and cancelled lanes. `discard_lane` works on those, plus queued and parked ones. Cancel a running lane first.
