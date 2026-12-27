# Architecture

Diagrams of agent-kernel as it is built today, using the parts of the FirstMate v2 design (RFC-001). The first diagram is the whole system in a few boxes. The second zooms in on a lane's run, and the third sorts the RFC's parts into built, partly built and not built yet, with a dashed card for each missing one. The table at the end says where each part lives in the code.

## Overview

Your chat and the workers run an LLM. The kernel is plain Go, and all state is in one SQLite file, `ak.db`. The [judge lane](design/judge-lane.md) makes it a hybrid: the kernel calls a model for corner cases its rules don't cover, always behind hard rules, tier floors, tripwires and fallbacks. Today it does so only for a repo that turns on the judge's model tiers. Their verdicts can send findings back, deliver past a review, ask for one more review, nudge or wait on a stuck worker, answer a worker question with one of its own options, and record side findings. After delivery they only recommend, and the kernel never merges.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/overview-dark.svg">
  <img alt="Overview. You reach the kernel three ways: your chat with the ak skills, which calls ak mcp-captain over MCP, the ak CLI, and ak dash in a browser. All three write commands into ak.db and read state from it. ak supervise reads and writes ak.db, launches, nudges and stops worker lanes, takes their reports, delivers a PR or branch for you to merge, and runs AK_NOTIFY_CMD to tell you something needs you. Only your chat and the workers run a model." src="images/architecture/overview-light.svg">
</picture>

- You talk to your own Claude Code or Copilot CLI chat. The plugin's skills tell it how to drive the kernel, so there's no separate manager session.
- `ak mcp-captain` (one per chat) writes your commands into `ak.db` as events and reads lanes and attention back. It also writes memory notes, todos, presence, catch-up marks and repo and workspace config directly. Every tool is also an `ak` command, which does the same without a chat.
- `ak dash` serves the dashboard on localhost. Its lane buttons send the same commands as events, and the Memory tab edits notes directly ([cli](cli.md#dash)).
- `ak supervise` (one per `AK_HOME`) claims those events every 2 seconds and is the only writer of lane state.
- Workers report through their own MCP server and through Claude Code hooks, relayed to the supervisor over `ak.sock`. It inserts them as events and acts on them.
- When something needs you, the supervisor runs `AK_NOTIFY_CMD` ([notifications](attention.md#notifications)).

## A lane's run

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/lane-run-dark.svg">
  <img alt="A lane's run. ak supervise launches, nudges and stops the worker: Claude Code, Copilot CLI or agy, in tmux or hc, under ak contain, on branch ak/&lt;lane&gt; in its own worktree. The worker sends tool calls through ak mcp and busy and idle reports through ak hook, both over ak.sock to the supervisor, which keeps events and timers in ak.db. On complete, the kernel runs the repo's checks, then an optional review lane, then delivers a PR or branch and follows the PR. A failed check or review, red CI, conflicts and reviews go back to the worker. The kernel never merges." src="images/architecture/lane-run-light.svg">
</picture>

- Status comes from worker MCP calls and hooks, plus a pid check on each tick. The supervisor arms four kinds of timer: launch grace, trust dialog checks for Claude Code and idle checks per run, and a deadline per judge lane.
- A worker that dies or goes silent is relaunched or parked as stale, as the Leases note below explains.
- Where the host allows it, every run and every check runs under [process containment](internals.md#process-containment), which caps its processes and kills what's left when it ends.
- When the worker completes, the supervisor runs the repo's checks, an optional review lane, then delivery. The kernel never merges. A report lane ends with its findings and delivers nothing.

## What's built and what isn't

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/status-dark.svg">
  <img alt="Status of the RFC's parts. Built: the dashboard (ak dash), workspaces, process containment, memory notes, the review lane, the judge lane, PR following and the notifier. Partly built: the scheduler, with timers for runs and judges only, and event sources, with only the forge poller. Not built yet: a sandbox and credential proxy, Codex and OpenCode workers, a message outbox with pacing, a vector memory index, source packs and digests, and triaged feeds." src="images/architecture/status-light.svg">
</picture>

- The RFC's manager session isn't on the list: your own chat does that job, so there won't be one.
- Workspaces are built in phases, and [their design](design/workspaces.md#phases) says which are in.

## Where each part lives

| Box | Status | Where |
|---|---|---|
| Your assistant chat | built | The plugin's skills under `plugins/agent-kernel/skills/` tell your own Claude Code or Copilot CLI chat how to drive the kernel. There's no separate manager session, so your chat decomposes work and relays results. The plugin's SessionStart hook adds the routing rule and your notes to each session, and its captain agent (`claude --agent agent-kernel:captain`) delegates by default with no Edit, Write or Bash ([captain mode](setup.md#captain-mode-and-the-sessionstart-hook)). |
| Worker lanes | built | `internal/adapter/claude` launches Claude Code. `internal/adapter/agy` launches Google Antigravity's `agy`, and `internal/adapter/copilot` launches GitHub Copilot CLI, for a lane submitted with that harness. `internal/session` runs it in tmux (default) or [hc](setup.md#herdr-core-backend). Each lane gets `$AK_HOME/worktrees/<lane>` on branch `ak/<lane>` (`internal/supervisor/captain.go`). |
| Review lane | built, opt-in | `internal/supervisor/review.go` starts a fresh worker that sees only the task, the captain's later messages and answers, and the change. See [checks and review](checks-and-review.md). |
| Codex, OpenCode workers and model profiles | planned | Claude Code, agy and Copilot CLI (`internal/adapter/claude`, `agy`, `copilot`) are the only worker adapters. The adapter interface in `internal/adapter/adapter.go` names a model and reasoning effort for workers and reviews, but has no profiles. A judge runs on Claude Code or Copilot CLI, not on agy. |
| `ak mcp-captain`, `ak` commands | built | `internal/captain`, served over stdio by `mcp.go`, one process per chat. It has no socket to the supervisor. It writes commands into `events`, writes memory notes, captain todos, presence and catch-up marks directly, and reads the rest from `ak.db`. Todos keep agreed open work outside lanes; readiness is derived from stored landing evidence, not a model or a new forge read. The same service answers `ak` commands ([cli](cli.md)). |
| `ak supervise` | built | `internal/supervisor`. One per `AK_HOME`, held by a file lock and a leader epoch (`internal/lock`, the `leader` table). It's the only writer of lane state. The tick is `Supervisor.Tick` in `supervisor.go`: timers, finished deliveries, events, checks, polling runs, reading delivered PRs, launching queued lanes into free slots (`MaxLive`, default 20), attention, housekeeping and the board. A push or PR runs in the background, and a later tick picks up its result (`verify.go`). The first command that needs a supervisor starts one (`internal/captain/leader.go`). It calls a model only through a judge lane, for a repo whose `judge` block lists a model tier, and the kernel acts on a verdict only after checking it against hard rules ([checks and review](checks-and-review.md#the-judge)). The forge poller never calls a model. |
| Worker MCP | built | `internal/worker`. Each run has its own token. `ak mcp` and `ak worker` relay each call to the supervisor over `ak.sock` in the run dir (`relay.go`), and the supervisor writes it (`broker.go`). A worker gets `progress`, `needs_decision`, `blocked`, `complete`, `fail`, `remember` and `read_messages`, and a dev worker also gets `ruling`. A reviewer gets `progress`, `approve`, `request_changes` and `blocked`. A judge gets only its answer tools. A Copilot CLI worker also gets your own MCP servers next to the ak server, approved by `--yolo` ([known gaps](known-gaps.md#agent-and-setup)). A Copilot CLI judge starts them too, but `--available-tools` hides their tools from it. |
| Hooks | built | `ak hook`, run by Claude Code or Copilot CLI hooks, relays busy, idle, activity, exiting and fatal reports the same way, and the supervisor inserts them as events (`hook` in `cmd/ak/main.go`, mapped from each harness's hook names by `HookKind` in `internal/adapter/claude/claude.go` and `internal/adapter/copilot/copilot.go`). A Copilot worker gets its hooks from a plugin the adapter writes into the run dir and loads with `--plugin-dir`, so nothing in your Copilot config changes. The agy adapter uses no hooks (it targets agy 1.2.x, and the `.agents/hooks.json` that agy 1.4.x reads is issue #95), so the supervisor reads busy and idle off its status row instead (`pollScreen` in `internal/supervisor/runs.go`). |
| devlane | built | `internal/devlane`. It's compiled into the kernel rather than being a separate app. It makes worktrees, runs the checks, pushes and opens PRs with `gh` (`forge.go`), and reads a delivered PR's CI, mergeability and reviews (`prstatus.go`). Side effects are recorded in `effects` so a restart doesn't repeat them. |
| Notifier | built | `internal/supervisor/notify.go` runs `AK_NOTIFY_CMD` once per new attention item. See [notifications](attention.md#notifications). |
| Scheduler | partly built | `timers` holds per-run liveness timers (launch grace, trust dialog and idle checks in `internal/supervisor/runs.go`) and each judge lane's deadline (`internal/supervisor/judge.go`), nothing else. The forge poller (`internal/supervisor/forge.go`) keeps its own schedule in `forge_prs`. Other source pollers, digest windows and a nightly refiner don't exist. |
| Dashboard | built | `ak dash` (`internal/dash`) serves the Decisions, Lanes, Memory and Admin tabs on localhost in its own process, and queues lane actions as events the supervisor applies ([dashboard](dashboard.md), [design](design/dashboard.md)). Its Captain panel is a placeholder. |
| Outbox dispatcher | planned | `effects` is an outbox for git and `gh` side effects only. There's no message outbox, pacing or attention budget ([known gaps](known-gaps.md)). |
| Credential proxy, permissions server | planned | Workers run as you, with your credentials and `--dangerously-skip-permissions`. See [Safety](safety.md). |
| `ak.db` | built | `internal/store/schema.sql`. The core tables are events, timers, lanes, runs, effects, decisions, messages, attention, audit, memory notes, captain_todos (text, repo, blocker, workspace and created/done times), presence, seen (catch-up marks), verdicts, forge_prs (the last read of each delivered PR), leader and meta. Others hold repos, workspaces, away mode, captain sessions, rulings, side findings and PR verdicts. `events` is the inbox, deduplicated by `dedup_key`. Memory notes live in the `memory` table, not in Markdown. The stow skill saves notes and todos here after the user's yes. |
| AK_HOME files | built | Kernel-managed repo clones under `repos/`, run dirs with logs and screen captures, `supervise.log` and the lane worktrees. devlane, the supervisor and the captain service all write here. |
| Markdown memory, LanceDB index | planned | Notes are rows in SQLite. There's no vector index. |
| Event source packs | partly built | Events come only from your commands, workers, hooks, timers and the kernel itself (the `source` column in `schema.sql`). The one source that reads the outside world is the forge poller, on by default through following: it reads a delivered lane's PR for CI, conflicts and reviews, and raises attention items (`internal/supervisor/forge.go`, [checks and review](checks-and-review.md#reading-the-pr-after-delivery)). It only reads. |
| Triaged feed | planned | The feed apps in [apps](#apps) aren't built. |

Three things work differently from the RFC:

- Leases. There are no run leases or heartbeats. A worker whose process dies (a pid check on each tick), or that sends no hook within the launch grace, is relaunched at most twice. One that goes idle without reporting is nudged twice, then parked as stale. A `progress` report resets that count, up to 6 nudges per run. See `internal/supervisor/runs.go` and [internals](internals.md#liveness).
- Scraping. Status comes from worker MCP calls and hooks. The kernel still captures the terminal pane at launch grace, at each idle check and on exit, for the run's logs and to spot a logged-out Claude Code. A nudge types a reminder into the session asking the worker to report.
- Single writer. The supervisor is the only writer of lane state, but the captain service writes memory notes, captain todos, presence, catch-up marks, away settings, and repo and workspace config itself.

## Apps

agent-kernel is a kernel with apps on top. The kernel runs workers and tracks them. An app decides what the work is and what happens to the result. The development app is compiled into the kernel today (`internal/devlane`, called from the supervisor). `internal/app` defines the interface an app implements, and the supervisor reaches devlane through it, but devlane isn't a separate app yet ([kernel and app split](design/kernel-app-split.md)).

| App | Status |
|---|---|
| Software development: a task goes from worktree to tests, lint, optional review and an opened PR | Built. The kernel follows the PR until it merges, sending reviews, red CI and conflicts back to the worker. |
| Curated daily feed: interesting Slack discussions, design docs, PRs and ideas | Planned, not built |
| Personal daily feed: journal articles, engineering blogs, X, LinkedIn, Reddit and Hacker News threads | Planned, not built |

## Compared with other tools

| Compared with | agent-kernel adds |
|---|---|
| firstmate | A supervisor that's a Go program, not a model session. firstmate's watcher costs nothing while it waits, but each wake is a model turn ([cost](#supervision-cost)). agent-kernel decides those events in code. It's one static binary and one SQLite database, driven from the Claude Code or Copilot CLI chat you already use. Both follow explicitly enrolled PRs. firstmate's observers never write to the forge. agent-kernel posts and resolves review-thread replies deterministically after a verified push. |
| plain Claude Code | Claude Code's background sessions (`claude agents`) also keep running after you close the terminal, and its supervisor can restart one that exits unexpectedly. But they stop unless a new supervisor connects within about a minute. agent-kernel's workers keep running for as long as no supervisor is up, and the next supervisor adopts them ([liveness](internals.md#liveness)). It also adds a lane per task with its state in SQLite, nudges for idle workers, parking of stale ones, and tests and lint that the kernel runs itself before it pushes and opens the PR ([checks](checks-and-review.md)). Claude Code's `/ship` iterates on review comments too. agent-kernel does it from outside the session by following the PR ([following a PR](internals.md#following-a-pr)). |
| Copilot CLI | Copilot CLI's subagents run inside the session that started them and report back to it. Its local sessions stop when you quit it. Its `/delegate` hands a task to GitHub's cloud agent, which opens a PR. agent-kernel's lanes and supervisor keep going after you quit. The work stays on your machine, with your tools, and the repo's checks run before the PR. Copilot CLI's `/pr auto` iterates on review comments too, as agent-kernel's PR following does. |
| Infinitary | A desktop and mobile app with a task board and decision cards, where a model first mate runs tasks on your own Macs and Linux machines. agent-kernel has no desktop or mobile app, only your chat, a localhost [dashboard](dashboard.md) that works on a phone-sized screen, `ak status` and the [board](internals.md#the-board), and no remote workers yet. Its supervisor is code, and its state is one SQLite file you can query. |
| super-board | A Claude Code skills package that uses a GitHub Projects board and can merge through a gate. agent-kernel keeps the board-like state in its own database, runs the gates itself and never merges on its own. Your assistant can merge for you while you're away, under an [away preset](attention.md#away-presets). |
| Cloud agents (Copilot coding agent, Codex, Devin, Cursor) | They run in a hosted sandbox and open a PR, and some follow CI and review. agent-kernel runs on your machine with your tools and checks, and doesn't need a hosted service. It doesn't give you their sandbox yet ([safety](safety.md)). |

Where it's weaker:

- Rules first. A case the rules don't cover goes to you, where firstmate's model would decide. The exception is a repo that turns on the [judge lane](design/judge-lane.md) ([#187](https://github.com/venkatsowrirajan/agent-kernel/issues/187)), whose model decides some of them behind the kernel's rules.
- Harness capability gaps. Workers and reviews can default to Copilot CLI through `AK_HARNESS` or use repo and lane overrides. Claude Code and Copilot CLI can select a model and reasoning effort, but `agy` cannot and its adapter has only run against a fake. A judge runs on Claude Code or Copilot CLI, not `agy`.
- No credential boundary yet (see [safety](safety.md)).

### Supervision cost

firstmate's supervisor is a model session, so each supervision event costs a model turn. agent-kernel's supervisor is Go code that makes no model calls unless a repo turns on the [judge lane](design/judge-lane.md)'s model tiers. We measured one firstmate fleet over 18 days, from 2026-11-12 to 2026-11-30, at Anthropic's API prices. It took 4,284 supervision turns and spent $575 on them, about $5.75 for each of the 100 PRs it merged. That was about 15% of the fleet's $3,745. Workers, review and your own chat cost the rest, and they cost tokens on agent-kernel too. `TestSupervisionSendsNoPrompt` (`cmd/ak/e2e_test.go`) checks that the kernel never sends a prompt of its own, and `scripts/supervision-cost` reproduces the measurement from transcripts.
