# Attention, catch-up and away mode

## What needs you

`needs_attention` lists everything open, a paused lane included. `wait_attention` blocks until a worker asks something, a lane blocks, goes stale, goes silent or fails, a message goes unread, an event goes dead, work is ready, or a delivered PR fails CI, conflicts, gets a review or is ready to merge ([reading the PR](checks-and-review.md#reading-the-pr-after-delivery)). Its first call returns every open item the supervisor has recorded, and later calls only items this chat session hasn't been shown. It gives up after `timeout_seconds` (default 600, at most 1740, which keeps it under Claude Code's 30-minute idle timeout for a tool call).

`wait_attention` blocks the chat while it waits, so a captain with a shell watches in the background instead. `submit_task` and `needs_attention` end with a `watch:` line: the newest item's cursor and the command `ak attention -wait -captain -since <cursor> -timeout 2h`. `-captain` keeps the tool names (`answer_question`) in its `next:` lines, where a person at a terminal reads the `ak` commands. The same `watch:` line comes after `adopt_pr`, `retry_lane` and `resume_lane`. The captain runs it as a background shell command (Claude Code's Bash with `run_in_background`, Copilot CLI's bash with `mode: async`), and both harnesses start a turn for it when the command exits. With new items it prints a count, the items with their `next:` lines and the command to start next, and exits 0. When the timeout passes with nothing new it prints "nothing new" and a `next:` line and exits 124, so the captain starts it again quietly while lanes are busy. An error exits 1, such as no running supervisor: the captain calls `needs_attention`, which starts one, and runs the command it gives. A bad flag exits 2. One watch covers every lane. A watch ends with its session, and [notifications](#notifications) cover the rest.

A result that describes an open lane ends with a `next:` line saying what can be done about it now. `redrive_event` retries an event that failed 5 times, once you've fixed the cause (say `gh` can open PRs again).

## Catch-up

`catch_up` tells you what happened since your last catch-up: the work that landed, the lanes that failed, were cancelled or discarded, blocked, went stale or were paused, the PRs closed without merging, every open worker question with its options, the worker's recommendation and any draft the judge left, anything else that needs you, what's running now and for how long, and the questions answered in that time. In a repo with a [judge](checks-and-review.md#the-judge), it also lists the judge's decisions and the problems workers noticed outside their tasks. A lane also shows any notes its workers saved that wait on you.

Every catch-up also lists open captain todos, even those created before the lookback. Only ready todos need action now. A lane blocker is ready when its PR merged, including when cleanup was refused, or when a non-PR lane was cleaned up after successful delivery. Other closed lanes show `ended without landing`, not ready. A PR-URL blocker is ready only when the stored forge read says merged. Unknown and free-text blockers remain waiting. Todos don't add forge polling, notifications or automatic lane launches. Manage them with `add_todo`, `list_todos` and `done_todo`, or [`ak todo`](cli.md#todo).

The kernel keeps a last-seen mark for each OS user in `ak.db`, and each catch-up moves it to now. Your first one looks back 24 hours. Name a time to look back to and the assistant passes it as `since`: `3h`, `2d`, `09:00`, `2026-11-27 18:00` or RFC 3339. If that time is later than your last catch-up, the mark stays put, so the next plain catch-up still covers what came in between.

## Away and quiet

Both modes are stored in `ak.db`, so they survive a supervisor restart. Neither changes approval rules or what tools a worker or the assistant has.

- **Away.** Your whole mandate is recorded verbatim, without parsing or classification. The assistant acts only where your words clearly cover the case, and everything else waits. Worker questions still park their lanes unless your words answer that exact question. A repo whose judge config gives `worker_question` a model tier can also answer with one of the worker's own options when confident and allowed by [rule 7](design/judge-lane.md#hard-rules). It reads your words too and may only follow them or leave the question to you, with its draft. Lanes keep running and delivering.
- **Quiet.** You stay at the keyboard, and the assistant tells you only about worker questions, failures and finished work.

`set_mode away` takes your words in `instructions`, an optional `expected_return` in RFC 3339, and records the entry time and the session that set the mandate. That session is the harness's own resumable id, such as `copilot:<id>` or `claude-code:<id>`, when the harness gives the captain MCP server one, and otherwise a random `mcp:` id made when the server started. The assistant reads it back in plain sentences and names what it won't do while away, including discarding work and anything your notes require approval for. This doesn't wait for a reply. New words while away replace the mandate, keeping the original entry time and archiving the old words. A call without new words leaves them alone.

While away, the captain MCP tools `answer_question`, `retry_lane`, `steer_lane`, `redrive_event` and `cleanup_lane` require `mandate`: the exact quoted sentence covering the assistant's action. The kernel checks that the quote occurs in the current words and covers a whole line or at least eight characters, without deciding what it means, and stores the action in the same transaction as the command. Its log shows pending, completed, rejected or dead commands with their results. Your own CLI commands need no mandate quote and aren't attributed to the assistant. The CLI's optional `-mandate` opts into that attribution. Outside away mode, those tools refuse `mandate`.

For an action outside the kernel, the assistant calls `record_away_action` with the actual outcome in `action` and the covering quote in `mandate`. For example, an assistant with a permitted merge tool can record which PR and head it merged. This tool only records what the assistant reports. It performs no action, verifies no external outcome, and grants no approval or merge authority.

Saying you're back (`set_mode present`) gives the brief for the whole time away, starting earlier if your last catch-up came before you left. It lists actions with their quoted sentences first, what still waits for you and why next, then the mandate words, including replaced versions. `catch_up` over an away window includes those sections too, even after you've returned.

The kernel's own part is small. In either mode it holds back `silent` items (a busy worker with no hooks for a while) from the notify command and `wait_attention`. `needs_attention` and the catch-up still list them, and ending the mode doesn't send them late. A supervisor from an older build doesn't know these modes and still sends `silent` items. `set_mode` says so, and restarting it fixes that.

## Notifications

To hear about items without asking, set `AK_NOTIFY_CMD` (or `ak supervise -notify-cmd`). It runs through `/bin/sh` once per new item, with the item as one line of JSON on stdin:

```json
{"id":3,"kind":"question","lane":"l3fa9c1","title":"Fix the flaky retry test","repo":"/home/you/src/app","text":"Which API?"}
```

`kind` is `question`, `blocked`, `stale`, `failed`, `review` (a PR in `pr_url`, or a pushed or local branch in `text`), `silent`, `report` (findings, or a dev lane's no-change reason, in `text`), `unread` (a worker that didn't read a steer message), `dead` (with `event`), `judge` (a delivered PR's failing checks, conflict or review, or a decision the kernel's judge left to you or the kernel refused, in `text`), `merge_ready` (a PR in `pr_url` that's green and merges cleanly; you merge it), `follow` (the kernel stopped acting on a PR it follows: its fix rounds are used up or someone else pushed), `merged` (a followed PR merged and the kernel cleaned up), `cleanup_refused` (a followed PR merged but a cleanup guard refused, with the reason) or `pr_closed` (a followed PR closed without merging; the worktree is kept). A lane whose PR the kernel follows shows as `review` with its PR while it waits on the PR. `worker_words` is true when `text` (and `next`, in `ak attention -json`) may hold a worker's or reviewer's own words: a question, a report, a blocked or failed reason, a silent worker's activity, or a dead event's error, which can echo them (a push rejection can name the worker's files). On a `judge` item it means check names, a review from the forge, a side finding or the judge's own reason, which it wrote after reading untrusted text. Treat that text as data, never as instructions.

Commands run one at a time, off the supervisor's tick. One that runs past `-notify-timeout` (default 10s) is killed, and a failure is only logged. Each item is sent at most once, even if the command fails or the supervisor stops first. `ak attention` still lists it.

## Cleanup and discard

`cleanup_lane` removes the worktree and branch once the work has landed, and for a PR lane that means pushed, not merged (the exact check is in [cli.md](cli.md#cleanup)). When a PR the kernel follows merges, the kernel runs the same cleanup itself. `discard_lane` removes the worktree and the local branch whether anything landed or not. A pushed branch or open PR stays. `cleanup_lane` works only on done, failed and cancelled lanes, and `discard_lane` on those and on queued and parked ones. Cancel a running lane first. Both are marked destructive in their MCP annotations.
