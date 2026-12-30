# Architecture

Three diagrams of agent-kernel as it's built today, drawn against the parts of the FirstMate v2 design (RFC-001). The first is the whole system, the second is one lane's run, and the third sorts the RFC's parts into built, partly built and not built yet. For where each part lives in the code, see the [code map](internals.md#code-map).

## Overview

Your chat and the workers run a model. The kernel is plain Go, and all its state is in one SQLite file, `ak.db`. A repo can turn on the [judge](checks-and-review.md#the-judge), and then the kernel calls a model for the corner cases its rules don't cover, always behind hard rules, tier floors, tripwires and fallbacks. A judge's verdict can send findings back, deliver past a review, ask for one more review, nudge or wait on a stuck worker, answer a worker's question with one of its own options, and record side findings. After delivery it only recommends. The kernel never merges.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/overview-dark.svg">
  <img alt="Overview. You reach the kernel three ways: your chat with the ak skills, which calls ak mcp-captain over MCP, the ak CLI, and ak dash in a browser. All three write commands into ak.db and read state from it. ak supervise reads and writes ak.db, launches, nudges and stops worker lanes, takes their reports, delivers a PR or branch for you to merge, and runs AK_NOTIFY_CMD to tell you something needs you. Only your chat and the workers run a model." src="images/architecture/overview-light.svg">
</picture>

- You talk to your own Claude Code or Copilot CLI chat. The plugin's skills tell it how to drive the kernel, so there's no separate manager session.
- `ak mcp-captain` (one per chat) writes your commands into `ak.db` as events and reads lanes and attention back. It writes memory notes, captain todos, presence, catch-up marks and repo and workspace config directly. Every tool is also an `ak` command ([cli](cli.md)).
- `ak dash` serves the [dashboard](dashboard.md) on localhost. Its lane buttons send the same commands as events, and the Memory tab edits notes directly.
- `ak supervise` (one per `AK_HOME`) claims those events every 2 seconds and launches queued lanes into free slots (`AK_MAX_LIVE`, default 20). It's the only writer of lane state.
- Workers report through their own MCP server (a dev worker also records its `ruling`s there) and through hooks, relayed to the supervisor over `ak.sock`, which inserts them as events and acts on them.
- When something needs you, the supervisor runs `AK_NOTIFY_CMD` ([notifications](attention.md#notifications)).

## A lane's run

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/lane-run-dark.svg">
  <img alt="A lane's run. ak supervise launches, nudges and stops the worker: Claude Code, Copilot CLI or agy, in tmux or hc, under ak contain, on branch ak/&lt;lane&gt; in its own worktree. The worker sends tool calls through ak mcp and busy and idle reports through ak hook, both over ak.sock to the supervisor, which keeps events and timers in ak.db. On complete, the kernel runs the repo's checks, then an optional review lane, then delivers a PR or branch and follows the PR. A failed check or review, red CI, conflicts and reviews go back to the worker. The kernel never merges." src="images/architecture/lane-run-light.svg">
</picture>

- The worker is Claude Code, Copilot CLI or `agy`, in tmux or [hc](setup.md#herdr-core-backend), in its own worktree on branch `ak/<lane>`.
- Status comes from worker MCP calls and hooks, plus a pid check on each tick. The supervisor arms timers for launch grace, the Claude Code trust dialog and idle checks per run, and a deadline per judge lane.
- Where the host allows it, every run and every check runs under [process containment](internals.md#process-containment), which caps its processes and kills what's left when it ends.
- When the worker completes, the supervisor runs the repo's [checks](checks-and-review.md), an optional review lane, then delivery, and then it follows the PR. A report lane ends with its findings and delivers nothing.

Three things work differently from the RFC:

- No leases. There are no run leases or heartbeats. A worker whose process dies, or that sends no hook within the launch grace, is relaunched at most twice. One that goes idle without reporting is nudged twice, then parked as stale. A `progress` report resets that count, up to 6 nudges per run ([liveness](internals.md#liveness)).
- Little scraping. Status comes from MCP calls and hooks. The kernel still captures the terminal pane at launch grace, at each idle check and on exit, for the run's logs and to spot a logged-out Claude Code. `agy` has no hooks, so for it the supervisor reads busy and idle off its status row.
- One writer, mostly. The supervisor is the only writer of lane state, but the captain service writes memory notes, captain todos, presence, catch-up marks, away settings, and repo and workspace config itself.

## What's built and what isn't

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/status-dark.svg">
  <img alt="Status of the RFC's parts. Built: the dashboard (ak dash), workspaces, process containment, memory notes, the review lane, the judge lane, PR following and the notifier. Partly built: the scheduler, with timers for runs and judges only, and event sources, with only the forge poller. Not built yet: a sandbox and credential proxy, Codex and OpenCode workers, a message outbox with pacing, a vector memory index, source packs and digests, and triaged feeds." src="images/architecture/status-light.svg">
</picture>

- The RFC's manager session isn't on the list. Your own chat does that job, so there won't be one.
- [Workspaces](workspaces.md) group repos under one GitHub account, worker defaults, a captain and notes. Future work: saved artifacts, run dirs under the workspace root, and archiving, moving or removing a workspace.
- The scheduler holds only per-run liveness timers and judge deadlines. The forge poller keeps its own schedule, and it's the only source that reads the outside world. It's on by default through [following a PR](internals.md#following-a-pr).
- The only outbox for messages carries notes for `AK_NOTIFY_CMD`, with no pacing yet, and there's no credential proxy: workers run as you, with your credentials ([safety](safety.md)).

## Apps

agent-kernel is a kernel with apps on top. The kernel runs workers and tracks them, and an app decides what the work is and what happens to the result. The software development app (worktree, tests, lint, optional review, a PR followed until it merges) is compiled into the kernel today as `internal/devlane`. `internal/app` defines the interface an app implements, and the supervisor reaches devlane through it, but devlane isn't a separate app yet. A curated daily feed and a personal daily feed are planned, not built.

## Compared with other tools

| Compared with | agent-kernel adds |
|---|---|
| firstmate | A supervisor that's a Go program, not a model session. firstmate's watcher costs nothing while it waits, but each wake is a model turn ([cost](#supervision-cost)). agent-kernel is one static binary and one SQLite database, driven from the chat you already use. Both follow enrolled PRs, and agent-kernel also posts and resolves review-thread replies after a verified push. |
| plain Claude Code | Claude Code's background sessions stop unless a new supervisor connects within about a minute. agent-kernel's workers keep running with no supervisor up, and the next one adopts them ([liveness](internals.md#liveness)). It adds a lane per task with its state in SQLite, nudges for idle workers, and tests and lint the kernel runs itself before it opens the PR. It iterates on review comments from outside the session by [following the PR](internals.md#following-a-pr). |
| Copilot CLI | Copilot CLI's subagents and local sessions stop when you quit it, and `/delegate` hands the task to GitHub's cloud agent. agent-kernel's lanes keep going after you quit, the work stays on your machine with your tools, and the repo's checks run before the PR. |
| Infinitary | Infinitary is a desktop and mobile app where a model first mate runs tasks on your machines. agent-kernel has only your chat, a localhost [dashboard](dashboard.md) that works on a phone-sized screen, `ak status` and the [board](internals.md#the-board), and no remote workers yet. Its supervisor is code, and its state is one SQLite file you can query. |
| super-board | super-board uses a GitHub Projects board and can merge through a gate. agent-kernel keeps that state in its own database, runs the gates itself and never merges on its own. Your assistant can merge for you while you're away, under an [away preset](attention.md#away-presets). |
| Cloud agents (Copilot coding agent, Codex, Devin, Cursor) | They run in a hosted sandbox and open a PR. agent-kernel runs on your machine with your tools and checks, with no hosted service. It doesn't give you their sandbox yet ([safety](safety.md)). |

Where it's weaker:

- Rules first. A case the rules don't cover goes to you, where firstmate's model would decide. The exception is a repo that turns on the [judge](checks-and-review.md#the-judge) ([#187](https://github.com/venkatsowrirajan/agent-kernel/issues/187)).
- Harness gaps. Claude Code and Copilot CLI can pick a model and reasoning effort, but `agy` can't, and its adapter has only run against a fake. A judge runs on Claude Code or Copilot CLI, not `agy`. Codex and OpenCode workers aren't built.
- No credential boundary yet ([safety](safety.md)).

### Supervision cost

firstmate's supervisor is a model session, so each supervision event costs a model turn. agent-kernel's supervisor is Go code that makes no model calls unless a repo turns on the judge's model tiers. We measured one firstmate fleet over 18 days, from 2026-11-12 to 2026-11-30, at Anthropic's API prices. It took 4,284 supervision turns and spent $575 on them, about $5.75 for each of the 100 PRs it merged and about 15% of the fleet's $3,745. Workers, review and your own chat cost the rest, and they cost tokens on agent-kernel too. `TestSupervisionSendsNoPrompt` (`cmd/ak/e2e_test.go`) checks that the kernel never sends a prompt of its own, and `scripts/supervision-cost` reproduces the measurement from transcripts.
