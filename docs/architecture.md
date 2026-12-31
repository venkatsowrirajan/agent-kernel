# Architecture

agent-kernel is a Go supervisor, one SQLite file and the workers it runs. Your chat gives it tasks. It runs each task as a lane, checks the result and delivers a branch or PR for you to merge. For where each package lives, see the [code map](internals.md#code-map).

## Overview

Your chat and the workers run a model. The kernel is plain Go, and all its state is in `ak.db`.

A repo can turn on the [judge](checks-and-review.md#the-judge). The judge is a model the kernel calls for cases its rules don't cover. Hard rules, tier floors, tripwires and fallbacks bound every verdict. A verdict can:

- send findings back, deliver past a review or ask for one more review
- nudge or wait on a stuck worker
- answer a worker's question with one of the worker's own options
- record side findings

After delivery it only recommends. The kernel never merges.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/overview-dark.svg">
  <img alt="Overview. You reach the kernel three ways: your chat with the ak skills, which calls ak mcp-captain over MCP, the ak CLI, and ak dash in a browser. All three write commands into ak.db and read state from it. ak supervise reads and writes ak.db, launches, nudges and stops worker lanes, takes their reports, delivers a PR or branch for you to merge, and runs AK_NOTIFY_CMD to tell you something needs you. Only your chat and the workers run a model." src="images/architecture/overview-light.svg">
</picture>

- You talk to your own Claude Code or Copilot CLI chat. The plugin's skills tell it how to drive the kernel, so there's no separate manager session.
- `ak mcp-captain` (one per chat) writes your commands into `ak.db` as events and reads lanes and attention back. It writes memory notes, captain todos, presence, catch-up marks, schedules and repo and workspace config directly. Every tool is also an `ak` command ([cli](cli.md)).
- `ak dash` serves the [dashboard](usage.md#dashboard) on localhost. Its lane buttons send the same commands as events, and the Memory tab edits notes directly.
- `ak supervise` (one per `AK_HOME`) claims those events every 2 seconds and launches queued lanes into free slots (`AK_MAX_LIVE`, default 20). A workspace at or over its [attention budget](attention.md#attention-budget) has its new dev lanes and reports held. It's the only writer of lane state.
- Workers report through their own MCP server and hooks. A dev worker also records its `ruling`s there. Reports reach the supervisor over `ak.sock`, and the supervisor inserts them as events and acts on them. `agy` reports through `ak worker` instead, and `muse` through its bridge.
- When something needs you, the supervisor runs `AK_NOTIFY_CMD` ([notifications](attention.md#notifications)).

## A lane's run

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/lane-run-dark.svg">
  <img alt="A lane's run. ak supervise launches, nudges and stops the worker: Claude Code, Copilot CLI or agy, in tmux or hc, under ak contain, on branch ak/&lt;lane&gt; in its own worktree. The worker sends tool calls through ak mcp and busy and idle reports through ak hook, both over ak.sock to the supervisor, which keeps events and timers in ak.db. On complete, the kernel runs the repo's checks, then an optional review lane, then delivers a PR or branch and follows the PR. A failed check or review, red CI, conflicts and reviews go back to the worker. The kernel never merges." src="images/architecture/lane-run-light.svg">
</picture>

- The worker is Claude Code, Copilot CLI, `agy` or the experimental [`muse`](muse-cli.md) bridge. It runs in tmux or [hc](setup.md#herdr-core-backend), in its own worktree on branch `ak/<lane>`.
- Status comes from worker MCP calls and hooks, plus a pid check on each tick. The supervisor arms timers for launch grace, the Claude Code trust dialog and idle checks per run, and a deadline per judge lane.
- Where the host allows it, every run and every check runs under [process containment](internals.md#process-containment), which caps its processes and kills what's left when it ends.
- When the worker completes, the supervisor runs the repo's [checks](checks-and-review.md), an optional review lane, then delivery, and then it follows the PR. A report lane ends with its findings and delivers nothing.

Three things work differently from the RFC:

- No leases. There are no run leases or heartbeats. A worker whose process dies, or that sends no hook within the launch grace, is relaunched at most twice. One that goes idle without reporting is nudged twice, then parked as stale. A `progress` report resets that count, up to 6 nudges per run ([liveness](internals.md#liveness)).
- Little scraping. Status comes from MCP calls and hooks. The kernel still captures the terminal pane at launch grace, at each idle check and on exit. It keeps the capture in the run's logs and uses it to spot a logged-out Claude Code. `agy` has no hooks, so for it the supervisor reads busy and idle off its status row.
- One writer, mostly. The supervisor is the only writer of lane state, but the captain service writes memory notes, captain todos, presence, catch-up marks, away settings, and repo and workspace config itself.

## Primitives

These are the parts the kernel is built from. Paths are under the repo root.

| Primitive | What it is | Code |
|---|---|---|
| Lane | One task. A `dev` lane changes code and delivers it. A `report` lane ends with findings. The kernel makes `review` lanes to review a change before delivery and `judge` lanes to make one decision. A review-only lane (`ak adopt -review`) follows someone else's PR only to review it, and never pushes ([review-only follow](checks-and-review.md#review-only-follow)). | `internal/lane/lane.go` |
| Run | One worker session of a lane, with its own token and run dir. A relaunch, an answer or a fix round starts a new run. | `internal/supervisor/runs.go` |
| Worker | Claude Code, Copilot CLI, `agy` or `muse`, started by its adapter in tmux or hc. It reports through the worker MCP tools and hooks, or the adapter's stand-in for them. | `internal/adapter/`, `internal/session/`, `internal/worker/` |
| Supervisor | `ak supervise`. Each tick it fires due timers, handles events, checks runs, reads the forge, launches queued lanes and sends notes. | `internal/supervisor/supervisor.go` |
| Captain session | Your chat. `ak mcp-captain` gives it tools such as `submit_task`, `answer_question`, `steer_lane` and `needs_attention`. | `internal/captain/mcp.go` |
| Attention item | Something for you: a question, a failure, a report, red CI, a PR ready to merge or a workspace at or over its attention budget. | `internal/supervisor/attention.go` |
| Cursor watch | `ak attention -wait -since <cursor>`, which the captain runs in the background. It exits when an item newer than the cursor opens. | `internal/captain/watch.go` |
| Event | One row in `events` for each command, worker report, hook, timer and kernel step. The supervisor claims and handles them. | `internal/store/store.go`, `internal/supervisor/events.go` |
| Outbox | A note per new attention item. The supervisor runs `AK_NOTIFY_CMD` with each one. | `internal/supervisor/outbox.go`, `internal/supervisor/notify.go` |
| Timer | A row in `timers` that fires as an event: launch grace, trust check, idle check, judge deadline and a schedule's next slot. | `internal/store/store.go`, `internal/supervisor/runs.go` |
| Schedule | A stored submit that opens a new lane at each slot, unless its last lane is still open. `submit_task` with `every` or `at` (`ak submit -every` or `-at`) makes one ([schedules](usage.md#schedules)). | `internal/store/schedules.go`, `internal/supervisor/schedules.go` |
| Checks | The repo's test and lint commands, run on the lane's head before delivery. | `internal/devlane/checks.go`, `internal/supervisor/verify.go` |
| Delivery | Push the branch, then open a PR, or leave the branch local. | `internal/devlane/deliver.go` |
| PR follow | Reads a followed PR's CI, reviews, threads and conflicts on each poll. A delivered lane gets fix rounds back. A review-only lane gets one review per new head and never pushes. | `internal/supervisor/forge.go`, `internal/supervisor/reviewfollow.go` |
| Review verdict | A review lane's typed verdict before delivery, and a PR review's verdict on each new head. | `internal/worker/review.go`, `internal/supervisor/autoreview.go`, `internal/supervisor/prverdict.go` |
| Merge gates | What a PR's exact head must pass to merge: CI, review, threads, base and the rest. The kernel reports them and doesn't merge. | `internal/supervisor/mergegate.go` |
| Decision | A question that parks a lane until it's answered. | `internal/store/records.go`, `internal/supervisor/checksgate.go` |
| Memory note | A fact kept between tasks, scoped to you, a workspace or a repo, within a budget per scope. Every brief carries the ones in scope. | `internal/memory/` |
| Todo | A captain todo, which can wait on a lane or a PR. | `internal/store/todos.go`, `internal/captain/todos.go` |
| Repo and workspace | A repo registered by name. A workspace groups repos with one GitHub account, worker defaults and notes. Its [attention budget](attention.md#attention-budget) holds the workspace's new dev lanes and reports while it's at or over a cap. | `internal/store/repos.go`, `internal/store/workspaces.go`, `internal/supervisor/budget.go` |
| Mode | `present`, `away` or `quiet`, per workspace. Away and quiet push only questions, failures and finished work. | `internal/store/presence.go`, `internal/captain/away.go` |
| Dashboard | `ak dash`, a local web page over the same state and commands. | `internal/dash/` |
| Skills pack and roles | The pinned skills pack. Each lane kind loads its role's skills. | `internal/skills/`, `internal/supervisor/factoryskills.go` |
| Judge | Optional model tiers for cases the rules don't cover, run as a judge lane with a deadline and a fallback. | `internal/supervisor/judge.go` |
| Ruling | A call a dev worker made on its own and recorded for you to review. | `internal/store/rulings.go` |

## Control flow

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/control-flow-dark.svg">
  <img alt="Control flow. The captain session calls submit_task, and ak supervise launches the lane run. A run that asks a question parks the lane until answer_question, then runs again. complete starts the checks. On a pass, an optional review lane runs, then delivery pushes the branch and opens the PR. The kernel follows the PR, and each new head gets a PR review lane. Its verdict becomes an attention item, and the cursor watch wakes the captain. Failed checks, review findings, red CI and conflicts send a fix round back to the worker." src="images/architecture/control-flow-light.svg">
</picture>

Every arrow is an event the supervisor handles, or a step it takes on its tick.

- `submit_task` writes a captain event. The supervisor creates the lane as queued, and `launchQueued` starts it when a slot is free. A schedule's slot queues the same submit, keyed by schedule and slot so it never opens two lanes.
- `complete` moves the lane to verifying. The checks run, then the review lane if the repo turned review on, then delivery.
- After a PR delivery the lane is following. Each time it gets there on a new head, the kernel queues a PR review of that head, unless the repo turned PR review off.
- A red check, a review finding, red CI or a conflict queues the lane again with what was found. That's a fix round.
- A report lane, a PR review included, ends with its findings and delivers nothing.
- A review-only lane starts in the following state, with no worker. Each new head queues one PR review. Nothing goes back to the PR's author as a fix round.

## Lane states

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/lane-states-dark.svg">
  <img alt="Lane states. A queued lane launches into a running run. A lost run goes back to queued, at most twice, and the third loss fails the lane until retry_lane. needs_decision or a stale worker parks the lane, and answer_question, resume or the judge's answer queues it again. complete moves it to verifying. If ak supervise stops, workers keep running, and the next supervisor adopts live runs and keeps their timers." src="images/architecture/lane-states-light.svg">
</picture>

This is the part of the [lane states](internals.md#lane-states) table that restarts and parks a lane. When a run counts as lost or stale is under "No leases" above. A worker question parks the lane with a row in `decisions`. Answering it queues the lane, and the next run's brief carries the answer.

## Data flow

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/data-flow-dark.svg">
  <img alt="Where state lives, and what crosses the boundary. The captain session, ak dash and the ak CLI write commands into ak.db and read state back. ak.db holds events, timers, effects and audit, then lanes, runs, decisions, messages, verdicts, forge_prs, rulings and side findings, then attention, outbox, memory, todos, presence, repos, workspaces and merge grants. ak supervise claims events and is the only writer of lane state. It sends the worker its brief and nudges, takes its tool calls and hooks over ak.sock, writes the brief and check logs to the run dir, runs AK_NOTIFY_CMD with a note as JSON on stdin, pushes to GitHub and reads it with gh. A dashed region holds what the worker reaches: its worktree and GitHub, with your login." src="images/architecture/data-flow-light.svg">
</picture>

All state is in `ak.db`, plus run dirs and worktrees on disk.

- The captain, `ak dash` and the CLI send lane commands as events. They write memory notes, todos, modes, repos and workspaces directly, and the captain and CLI also write schedules. Only the CLI sets merge grants. The captain has no MCP tool for that.
- The supervisor is the only writer of lane state, runs, attention and the outbox. It writes timers too, except that the captain and CLI arm or cancel a schedule's slot timer when they add, pause, resume or remove it. Only the supervisor fires a slot, opens its lane and arms the next slot. The captain service does write a lane's workspace when its repo moves to another workspace, but never its state. A worker's `remember` and `ruling` reach `memory` and `rulings` through the supervisor.
- Each run has a run dir, `runs/<lane>/<n>` under `AK_HOME`, with `brief.md`, `checks.log` and the run's logs. The brief carries the task, memory notes, answers and messages.
- Each dev lane has a worktree on branch `ak/<lane>`. The worker commits there, and the kernel runs checks and pushes from it. A review-only lane has no worktree or branch.

The dashed boxes are outside the kernel's control.

- The worker's MCP calls and hooks reach the supervisor over `ak.sock`, each with the run's `AK_TOKEN`.
- The kernel pushes, opens the PR, edits its title and description, and posts review-thread replies and `post_review`. It reads PR state, CI, reviews and threads with `gh` under the repo's account.
- `AK_NOTIFY_CMD` gets one note per new attention item as JSON on stdin.

The worker runs as you, under [process containment](internals.md#process-containment) but with your credentials. Future work: a sandbox and credential proxy ([safety](safety.md)).

## What's built and what isn't

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/status-dark.svg">
  <img alt="Status of the RFC's parts. Built: the dashboard (ak dash), workspaces, process containment, memory notes, the review lane, the judge lane, PR following and the notifier. Partly built: the scheduler, with timers for runs and judges only, and event sources, with only the forge poller. Not built yet: a sandbox and credential proxy, Codex and OpenCode workers, a message outbox with pacing, a vector memory index, source packs and digests, and triaged feeds." src="images/architecture/status-light.svg">
</picture>

- The RFC's manager session isn't on the list. Your own chat does that job, so there won't be one.
- [Workspaces](repos.md#workspaces) group repos under one GitHub account, worker defaults, a captain and notes. Future work: saved artifacts, run dirs under the workspace root, and archiving, moving or removing a workspace.
- The scheduler holds per-run liveness timers, judge deadlines and [schedules](usage.md#schedules). A due slot opens its lane, or skips while the schedule's last lane is still open. The forge poller keeps its own schedule. It's the only source that reads the outside world, and it's on by default through [following a PR](internals.md#following-a-pr).
- The only outbox for messages carries notes for `AK_NOTIFY_CMD`, with no pacing yet, and there's no credential proxy: workers run as you, with your credentials ([safety](safety.md)).

## Apps

agent-kernel is a kernel with apps on top. The kernel runs workers and tracks them. An app decides what the work is and what happens to the result.

The software development app is compiled into the kernel today as `internal/devlane`. It covers the worktree, tests, lint, optional review and a PR followed until it merges. `internal/app` defines the interface an app implements, and the supervisor reaches devlane through it, but devlane isn't a separate app yet. A curated daily feed and a personal daily feed are planned, not built.

## Compared with other tools

| Compared with | agent-kernel adds |
|---|---|
| firstmate | A supervisor that's a Go program, not a model session. firstmate's watcher costs nothing while it waits, but each wake is a model turn ([cost](#supervision-cost)). agent-kernel is one static binary and one SQLite database, driven from the chat you already use. Both follow enrolled PRs, and agent-kernel also posts and resolves review-thread replies after a verified push. |
| plain Claude Code | Claude Code's background sessions stop unless a new supervisor connects within about a minute. agent-kernel's workers keep running with no supervisor up, and the next one adopts them ([liveness](internals.md#liveness)). It adds a lane per task with its state in SQLite, nudges for idle workers, and tests and lint the kernel runs itself before it opens the PR. It iterates on review comments from outside the session by [following the PR](internals.md#following-a-pr). |
| Copilot CLI | Copilot CLI's subagents and local sessions stop when you quit it, and `/delegate` hands the task to GitHub's cloud agent. agent-kernel's lanes keep going after you quit, the work stays on your machine with your tools, and the repo's checks run before the PR. |
| Infinitary | Infinitary is a desktop and mobile app where a model first mate runs tasks on your machines. agent-kernel has only your chat, a localhost [dashboard](usage.md#dashboard) that works on a phone-sized screen, `ak status` and the [board](internals.md#the-board), and no remote workers yet. Its supervisor is code, and its state is one SQLite file you can query. |
| super-board | super-board uses a GitHub Projects board and can merge through a gate. agent-kernel keeps that state in its own database, runs the gates itself and never merges on its own. Your assistant can merge for you while you're away, under an [away preset](attention.md#away-presets). |
| Cloud agents (Copilot coding agent, Codex, Devin, Cursor) | They run in a hosted sandbox and open a PR. agent-kernel runs on your machine with your tools and checks, with no hosted service. It doesn't give you their sandbox yet ([safety](safety.md)). |

Where it's weaker:

- Rules first. A case the rules don't cover goes to you, where firstmate's model would decide. The exception is a repo that turns on the [judge](checks-and-review.md#the-judge) ([#187](https://github.com/venkatsowrirajan/agent-kernel/issues/187)).
- Harness gaps. Claude Code and Copilot CLI can pick a model and reasoning effort. `agy` and `muse` can't. The `agy` adapter has only run against a fake. `muse` is a bridge with no skills pack, resume or interrupt, so it can't review yet. Neither runs a judge. Codex and OpenCode workers aren't built.
- No credential boundary yet ([safety](safety.md)).

### Supervision cost

firstmate's supervisor is a model session, so each supervision event costs a model turn. agent-kernel's supervisor is Go code. It makes no model calls unless a repo turns on the judge's model tiers.

We measured one firstmate fleet over 18 days, from 2026-11-12 to 2026-11-30, at Anthropic's API prices. It took 4,284 supervision turns and spent $575 on them. That is about $5.75 for each of the 100 PRs it merged, and about 15% of the fleet's $3,745. Workers, review and your own chat cost the rest. They cost tokens on agent-kernel too. `TestSupervisionSendsNoPrompt` (`cmd/ak/e2e_test.go`) checks that the kernel never sends a prompt of its own, and `scripts/supervision-cost` reproduces the measurement from transcripts.
