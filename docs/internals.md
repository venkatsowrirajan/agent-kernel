# Internals

How the kernel works inside, for contributors.
agent-kernel is a Go supervisor, one SQLite file (`ak.db`) and the workers it runs. Only your chat and the workers run a model.
Your chat gives it tasks. It runs each task as a lane, checks the result and delivers a branch or PR for you to merge.
`ak -h` and the code have the flags and details.

## Overview

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/overview-dark.svg">
  <img alt="Overview. Chat, CLI and dashboard write commands into ak.db. ak supervise claims them, runs worker lanes and delivers a PR or branch. Only chat and workers run a model." src="images/architecture/overview-light.svg">
</picture>

- You talk to your own Claude Code or Copilot CLI chat.
  The plugin's skills tell it how to drive the kernel, so there's no separate manager session.
- `ak mcp-captain` (one per chat) writes your commands into `ak.db` as events and reads lanes and attention back.
  It writes memory notes, captain todos, presence, catch-up marks, schedules and repo and workspace config directly.
  Every tool is also an `ak` command ([cli](cli.md)).
- `ak dash` serves the [dashboard](usage.md#dashboard) on localhost. It has Decisions, Memory and Activity tabs, with Summary and Lanes under Activity.
  Its lane buttons send the same commands as events, and the Memory tab edits notes directly.
- `ak supervise` (one per `AK_HOME`) claims those events and launches queued lanes ([events](#events-and-the-supervisor)).
  A workspace at or over its [attention budget](attention.md#attention-budget) has its new dev lanes and reports (not PR reviews) held.
- Workers report through their own MCP server and hooks over `ak.sock`, and the supervisor inserts each report as an event.
  A dev worker also records its `ruling`s there.
  `agy` and `muse` report through `ak worker` instead.
- When something needs you, the supervisor runs `AK_NOTIFY_CMD` ([notifications](attention.md#notifications)).

### The judge

A repo can turn on the [judge](checks-and-review.md#the-judge).
The judge is a model the kernel calls for cases its rules don't cover.
Hard rules, tier floors, tripwires and fallbacks bound every verdict.
A verdict can:

- send findings back, deliver past a review or ask for one more review
- nudge or wait on a stuck worker
- answer a worker's question with one of the worker's own options
- record side findings

After delivery the judge only recommends. The kernel never merges.
Under an [away preset](attention.md#away-presets), your chat may merge a PR whose exact head has a clean review verdict and passes every merge gate.

## A lane's run

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/lane-run-dark.svg">
  <img alt="A lane's run. The supervisor launches the worker, takes its reports over ak.sock, then runs checks, an optional review lane, delivery and PR following. The kernel never merges." src="images/architecture/lane-run-light.svg">
</picture>

- The worker is Claude Code, Copilot CLI, `agy` or the experimental [`muse`](muse.md).
  It runs in tmux or [hc](setup.md#herdr-core-backend), in its own worktree on branch `ak/<lane>`.
  `review_harness: muse` is refused.
- Status comes from worker MCP calls and hooks, plus a pid check on each tick.
  The supervisor arms timers for launch grace, the Claude Code trust dialog and idle checks per run, and a deadline per judge lane.
- Where the host allows it, every run and every check runs under [process containment](#process-containment).
  That caps its processes and kills what's left when it ends.
- When the worker completes, the supervisor runs the repo's [checks](checks-and-review.md), an optional review lane, then delivery, and then it follows the PR.
  A report lane ends with its findings and delivers nothing.

### Design choices

Three choices differ from the original design:

- **No leases.** There are no run leases or heartbeats.
  A worker whose process dies, or that sends no hook within the launch grace, is relaunched at most twice.
  One that goes idle without reporting is nudged twice, then parked as stale.
  A `progress` report resets that count, up to 6 nudges per run ([liveness](#liveness)).
- **Little scraping.** Status comes from MCP calls and hooks.
  The kernel still captures the terminal pane at launch grace, at each idle check and on exit.
  It keeps the capture in the run's logs and uses it to spot a logged-out Claude Code.
  `agy` has no hooks, so for it the supervisor reads busy and idle off its status row.
- **One writer, mostly.** The supervisor is the only writer of lane state.
  The captain service writes some records itself (see [Overview](#overview)).

## Primitives

These are the parts the kernel is built from. Paths are under the repo root.
The [code map](#code-map) lists the packages not named here.

| Primitive | What it is | Code |
|---|---|---|
| Lane | One task. A `dev` lane changes code and delivers it. A `report` lane ends with findings. The kernel makes `review` lanes to review a change before delivery and `judge` lanes to make one decision. A review-only lane (`ak adopt -review`) follows someone else's PR only to review it, and never pushes ([review-only follow](checks-and-review.md#review-only-follow)). | `internal/lane/lane.go` |
| Run | One worker session of a lane, with its own token and run dir. A relaunch, an answer or a fix round starts a new run. | `internal/supervisor/runs.go` |
| Worker | Claude Code, Copilot CLI, `agy` or `muse`, started by its adapter in tmux or hc. It reports through the worker MCP tools and hooks, or the adapter's stand-in for them. | `internal/adapter/`, `internal/session/`, `internal/worker/` |
| Supervisor | `ak supervise`. Each tick it fires due timers, handles events, checks runs, reads the forge, launches queued lanes and sends notes. | `internal/supervisor/supervisor.go` |
| Captain session | Your chat. `ak mcp-captain` gives it tools such as `submit_task`, `answer_question`, `steer_lane` and `needs_attention`. | `internal/captain/mcp.go` |
| Attention item | Something for you: a question, a failure, a report, red CI, a PR ready to merge or a workspace at or over its attention budget. | `internal/supervisor/attention.go` |
| Cursor watch | `ak attention -wait -since <cursor>`, which the captain runs in the background. It exits when an item newer than the cursor opens: at once for an urgent one, after a settle window for others, and never for informational news alone. | `internal/captain/watch.go` |
| Event | One row in `events` for each command, worker report, hook, timer and kernel step. The supervisor claims and handles them. | `internal/store/store.go`, `internal/supervisor/events.go` |
| Outbox | A note per new attention item. The supervisor runs `AK_NOTIFY_CMD` with each one. | `internal/supervisor/outbox.go`, `internal/supervisor/notify.go` |
| Timer | A row in `timers` that fires as an event: launch grace, trust check, idle check, judge deadline and a schedule's next slot. | `internal/store/store.go`, `internal/supervisor/runs.go` |
| Schedule | A stored submit that opens a new lane at each slot, unless its last lane is still open. `submit_task` with `every` or `at` (`ak submit -every` or `-at`) makes one ([schedules](usage.md#schedules)). | `internal/store/schedules.go`, `internal/supervisor/schedules.go` |
| Checks | The repo's test and lint commands, run on the lane's head before delivery. | `internal/devlane/checks.go`, `internal/supervisor/verify.go` |
| Delivery | Push the branch, then open a PR, or leave the branch local. | `internal/devlane/deliver.go` |
| PR follow | Reads a followed PR's CI, reviews, threads and conflicts on each poll. A delivered lane gets fix rounds back. A review-only lane gets one review per new head and never pushes. | `internal/supervisor/forge.go`, `internal/supervisor/reviewfollow.go` |
| Review verdict | A review lane's typed verdict before delivery, and a PR review's verdict on each new head. | `internal/worker/review.go`, `internal/supervisor/autoreview.go`, `internal/supervisor/prverdict.go` |
| Merge gates | What a PR's exact head must pass to merge: CI, review, threads and base. The kernel reports them and never acts on them. | `internal/supervisor/mergegate.go` |
| Decision | A question that parks a lane until it's answered. | `internal/store/records.go`, `internal/supervisor/checksgate.go` |
| Memory note | A fact kept between tasks, scoped to you, a workspace or a repo, within a budget per scope. Every brief carries the ones in scope. | `internal/memory/` |
| Todo | A captain todo, which can wait on a lane or a PR. | `internal/store/todos.go`, `internal/captain/todos.go` |
| Repo and workspace | A repo registered by name. A workspace groups repos with one GitHub account, worker defaults and notes. Its [attention budget](attention.md#attention-budget) holds the workspace's new dev lanes and reports while it's at or over a cap. | `internal/store/repos.go`, `internal/store/workspaces.go`, `internal/supervisor/budget.go` |
| Mode | `present`, `away` or `quiet`, per workspace. Away and quiet push only questions, failures and finished work. | `internal/store/presence.go`, `internal/captain/away.go` |
| Dashboard | `ak dash`, a local web page over the same state and commands, with Decisions, Memory and Activity tabs. | `internal/dash/` |
| Skills pack and roles | The pinned skills pack. Each lane kind loads its role's skills. | `internal/skills/`, `internal/supervisor/factoryskills.go` |
| Judge | Optional model tiers for cases the rules don't cover, run as a judge lane with a deadline and a fallback. | `internal/supervisor/judge.go` |
| Ruling | A call a dev worker made on its own and recorded for you to review. | `internal/store/rulings.go` |

## Control flow

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/control-flow-dark.svg">
  <img alt="Control flow. submit_task launches a lane. A question parks it. complete starts checks, review and delivery. The kernel follows the PR and reviews each new head. Failures send a fix round back." src="images/architecture/control-flow-light.svg">
</picture>

Every arrow is an event the supervisor handles, or a step it takes on its tick.

- `submit_task` writes a captain event. The supervisor creates the lane as queued, and `launchQueued` starts it when a slot is free.
  A schedule's slot queues the same submit, keyed by schedule and slot so it never opens two lanes.
- `complete` moves the lane to verifying. The checks run, then the review lane if the repo turned review on, then delivery.
- After a PR delivery the lane is following.
  Each time it gets there on a new head, the kernel queues a PR review of that head, unless the repo turned PR review off.
- A red check, a review finding, red CI or a conflict queues the lane again with what was found. That's a fix round.
- A report lane, a PR review included, ends with its findings and delivers nothing.
- A review-only lane starts in the following state, with no worker.
  Each new head queues one PR review. Nothing goes back to the PR's author as a fix round.

## Lane states

```
queued ──launch──> running ──complete──> verifying ──verify_pass | no_change──> done
running ──report──> done              (a report lane: its findings, no delivery)
running ──needs_decision | blocked | stale_park──> parked ──answer | resume──> queued
running ──run_lost──> queued          (at most 2 relaunches, then failed)
verifying ──verify_reject──> queued   (legacy/check failures: at most 2, then failed; a steer, uncounted)
verifying ──review_limit──> parked   (captain question: review limit or diff size; never automatic ship/fail)
parked ──review_continue──> verifying (ship the reviewed head, or grant more review rounds)
parked ──review_abort──> failed       (captain chose fail)
verifying ──follow──> following       (a pr lane whose PR the kernel follows)
following ──follow_up──> queued       (a fix round: review comments, red CI or a conflict, or a steer)
following ──follow_stop──> parked     (rounds used up, or someone else pushed; resume or follow picks it up)
following ──pr_merged──> done ──cleanup──> closed   (the kernel runs the cleanup)
following ──pr_closed | unfollow──> done
following ──new PR head──> following  (review-only: one review per head, no worker, push or fix round)
done ──follow──> following            (ak follow on a lane delivered before, or with following off)
```

Pause, cancel, retry, cleanup and discard come on top.
`internal/lane/lane.go` has the full table and which actor may fire each event.
The kernel rejects any move not in it.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/lane-states-dark.svg">
  <img alt="Lane states. Queued launches into running. A lost run requeues at most twice. A question or stale worker parks the lane. complete moves it to verifying. Workers survive a supervisor stop." src="images/architecture/lane-states-light.svg">
</picture>

- In `verifying`, the kernel checks that the worktree is clean and has commits.
  It then runs checks and any review, and delivers.
  A worker that finds a dev task already done calls `complete` with `no_change`, and the kernel accepts it only if the branch truly has no changes.
- A report lane ends in `done`, with its findings in the database.
  A lane resumed after `blocked` tells the next worker why the last one stopped.
- A worker question parks the lane with a row in `decisions`.
  Answering it queues the lane, and the next run's brief carries the answer.
  When a run counts as lost or stale is under [Design choices](#design-choices) and [Liveness](#liveness).
- Away is a workspace mode, not a lane state, and it moves no lanes by itself.
  While away, the captain needs a mandate quote to answer, retry, steer or clean up a lane ([away rules](attention.md#away-and-quiet)).

## Data flow

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/data-flow-dark.svg">
  <img alt="Data flow. Captain, dashboard and CLI write commands into ak.db. The supervisor is the only writer of lane state. The worker reaches its worktree and GitHub with your login." src="images/architecture/data-flow-light.svg">
</picture>

All state is in `ak.db`, plus run dirs and worktrees on disk.
`ak.db` holds these tables: events, timers, effects, audit, lanes, runs, decisions, messages, verdicts, forge_prs, rulings, side findings, attention, outbox, memory, todos, presence, repos, workspaces and merge grants.

- The captain, `ak dash` and the CLI send lane commands as events.
  They also write some records directly ([Overview](#overview)).
  Only the CLI sets merge grants. The captain has no MCP tool for that.
- The supervisor is the only writer of runs, attention, the outbox and timers.
  The one exception: the captain and CLI arm or cancel a schedule's slot timer when they add, pause, resume or remove it.
  Only the supervisor fires a slot, opens its lane and arms the next slot.
- The captain service writes a lane's workspace when its repo moves to another workspace, but never its state.
  A worker's `remember` and `ruling` reach `memory` and `rulings` through the supervisor.
- Each run has a run dir, `runs/<lane>/<n>` under `AK_HOME`, with `brief.md`, `checks.log` and the run's logs.
  The brief carries the task, memory notes, answers and messages.
- Each dev lane has a worktree on branch `ak/<lane>`. The worker commits there, and the kernel runs checks and pushes from it.
  A review-only lane has no worktree or branch.

The dashed boxes are outside the kernel's control:

- The worker's MCP calls and hooks reach the supervisor over `ak.sock`, each with the run's `AK_TOKEN`.
- The kernel pushes, opens the PR, edits its title and description, and posts review-thread replies and `post_review` reviews.
  It reads PR state, CI, reviews and threads with `gh` under the repo's account.
- `AK_NOTIFY_CMD` gets one note per new attention item as JSON on stdin.

The worker runs as you, under [process containment](#process-containment) but with your credentials.
Future work: a sandbox and credential proxy ([safety](safety.md)).

## Events and the supervisor

Only the supervisor changes lane state.
Your commands, worker reports and Claude Code hooks only insert events, each with a dedup key.
Worker reports and hooks reach the supervisor over a socket in the run dir ([the broker](#the-aksock-broker)).

The supervisor holds an `flock` leader lock.
Each tick, every 2 seconds, it fires due timers and drains events.
It polls live runs and reads followed PRs.
It launches queued lanes up to `-max-live` (`AK_MAX_LIVE`, else 20), while [the launch gate](#the-launch-gate) lets it.

An event is acked in the same transaction as the state change it causes.
A failing one backs off and goes dead after 5 attempts.
The kernel can't tell a kill mid-event from an event that crashes it, so a delivery cut short 5 times goes dead too.
A dead event shows on its lane with the redrive command, and a lane that can't move until it's redriven stops counting as busy.

### Worktrees and delivery

A lane's worktree is made off the tick, since fetching and checking out a big repo can take most of a minute.
The lane holds its slot meanwhile and shows `preparing worktree for <time>`.
The worktree comes from a `WorktreeProvider` (`internal/devlane/provider.go`), and today every lane uses the git one.
The kernel runs one fetch at a time per repo, since parallel fetches that update the same `origin/<base>` fail once origin moves.
A prep stops at `ak supervise -prep-timeout` (10m by default) and fails the lane with a reason, and a retry makes the worktree again.

Delivery is built to survive a crash at any point:

- Pushes and PRs are effect rows that look for an existing branch head or PR first, so a retried delivery never opens a second PR for the same commit.
  A merged PR counts only if its head is the commit being delivered.
  The lookup skips PRs from forks. A fork's PR can only be followed in review-only mode ([following a PR](#following-a-pr)).
- If a worker rewrites a commit the kernel already pushed, the kernel force-pushes it to the lane's branch (`ak/<lane>`, or the adopted branch) with a lease on the kernel's own push or the enrolled head.
  A head on origin the kernel didn't push is never overwritten.
  The delivery goes dead until you fix the branch and redrive it.
- A lane records origin's fetch and push URLs at submit and pushes only to those, since a worker can change a remote in the config its worktree shares.
  The one change the kernel accepts is a rename: both URLs are on github.com and `gh api repos/OWNER/REPO --jq .id` says it's the same repository.
  Then the kernel saves the new URLs, moves the repo's memory notes to the new origin key in the same transaction, and logs the old and new names.
  Any other change is refused: launch fails, delivery goes dead, and cleanup refuses until you restore the remote.
- A PR URL that changed with a rename is rewritten only when the PR number is the same and both repo ids verify.
  Repo and PR aliases record the GitHub repo id, so a new repo at an old name doesn't inherit them.
- The forge check has a 30-second deadline and is cached for 30 seconds per lane, so a stalled forge isn't called every tick.
- A worker can stop with a rebase or merge paused in its worktree.
  A relaunch keeps it, and the prompt says to finish or abort it before reporting.
  Verify, delivery, a `no_change` report and cleanup all refuse a worktree with a rebase, merge, cherry-pick, revert or `git am` in progress, or with HEAD off the lane's branch.
  The kernel never aborts one itself, since that would drop the worker's resolution.
  A report lane's cleanup accepts any HEAD whose commits a surviving ref holds, since it delivers nothing.
- A cleanup's git and forge calls also run off the tick.
  If the lane has a new run or HEAD by the time they finish, the result is stale: the event fails and the retry checks again, so a commit the check never saw isn't deleted with the worktree.
  A discard stops the job and removes the worktree anyway.

### The launch gate

Below the `-max-live` cap, the supervisor checks the host before it gives a queued lane a slot.
It holds the lane while any of these is true:

- CPU use is over 80% of what the kernel may use
- available memory is under 4 GiB
- the filesystem with `$AK_HOME/worktrees` has under 5 GiB free
- over 50% of CPU time in the last 20 seconds went to I/O wait

A value at its limit passes.
[`AK_LAUNCH_MAX_LOAD`, `AK_LAUNCH_MIN_MEM_GB`, `AK_LAUNCH_MIN_DISK_GB` and `AK_LAUNCH_MAX_IOWAIT`](configuration.md) change the limits, and 0 turns one off.
Review and judge lanes go first, and a judge skips the gate, since it has a deadline.

On a plain host, CPU use is the 1-minute load average against 0.8 per online CPU.
In a cgroup v2 container with a quota in `cpu.max`, the load average counts other tenants too.
So the supervisor reads its own cgroup's `cpu.stat` and holds while it used over 0.8 of the quota in the last 20 seconds (`held: cpu 13.1 > 12.0 of 15`).

Available memory is `MemAvailable`, or the room left under the cgroup's `memory.max` when that's lower.
It counts the file page cache (less `shmem`) as free, since the kernel reclaims it under pressure.
Only the supervisor's own cgroup counts, not a tighter parent.

Both readings trail what a start just added, so past the first start the gate lets one start through per 45 seconds (`GateSettle`).
A burst of submits then starts one at a time while the load catches up.

A verifying lane's checks often run a whole test suite, so the same gate holds them, and the lane stays verifying until the host has room.
The gate never holds the first start: with no worker, prep or checks running, a lane launches however busy the host is, so the kernel can't starve itself.
Where `/proc` can't be read, a check with nothing to read passes.

`ak status`, `ak bearings`, `list_lanes` and `show_lane` show why a queued lane waits: `cap reached (20/20 live)`, `held: load 85.0 > 76.8`, or its own wait, like `waiting for its run #2 to end`.
A verifying lane shows `checks held: ...` the same way.

## Pre-push review state

Every push waits on checks and review for that exact head. Follow rounds count too.
`lanes.review_cycle` keeps the overrides and each round's result. A result names the reviewer, model, head, verdict and findings.
The row also keeps the rotation position and round budget.
It is saved with the lane move, so a restart keeps all of it.

With rotation or a cap set (lane, then repo, then environment), the kernel picks the next reviewer.
A failed review gets one retry on the same model, and a verdict with unknown fields or that contradicts itself fails closed.
Only blocking findings go back to the worker.
The head ships once the latest reviews from the last two distinct models (or the only model) are both non-blocking on the same SHA.

An unclean head at `review_rounds` (the skills pack's cap, else 4) parks through `review_limit` with a kernel question: `ship anyway`, `give it N more rounds` or `fail`.
The same move covers a head over the [diff size limit](checks-and-review.md#diff-size-limit) and a head with [no checks to run](checks-and-review.md#which-checks-run), each with its own question.
Without rotation or a cap, the old single-reviewer path stays.

## The worker protocol

Workers talk back through five calls: `progress`, `needs_decision`, `blocked`, `complete` and `fail`.
`complete` may carry up to 5 `side_findings`.
The calls work over MCP (`ak mcp`) and as `ak worker <call>`.
All but `progress` end the run and keep the worktree.

`read_messages` and `remember` do not end the run. Neither does `ruling`.
A dev worker uses `ruling` to record a call it made on its own ([skills](skills.md)).
A reviewer has `progress`, `approve`, `request_changes` and `blocked`.
A judge has one answer tool per action it may take, plus `undecided`.

Each run gets a fresh `AK_TOKEN`. A call from an ended or replaced run is refused, and the CLI exits 3.
The token only stops a replaced run from changing state by mistake. It is not security.

A first `pr` delivery with a change needs `pr_title` and `pr_body` on `complete`.
A follow-up round may pass both or neither, and neither keeps the PR's text.
The kernel stores them on the lane, so checks, review and delivery see the same text across restarts.
Every dev, report and review brief has one Writing section pointing the worker at the write-like-me skill, else `$WRITE_LIKE_ME_RULES` or `~/write-like-me.md`, and each adapter passes `WRITE_LIKE_ME_RULES` through.

If the repo has a PR template, such as `.github/pull_request_template.md`, the worker gets it quoted.
It must keep the template's `## ` headings in order and remove its HTML comments.

Before checks and review, and even when those are off, a description check rejects:

- empty fields
- an em-dash or semicolon outside code
- a title over 256 characters or a body over 65536
- internal content: lane IDs, branch names, worktree paths, Task or Brief headings, and runs of twelve words copied from the task

It finds code with Goldmark's CommonMark parser. A parser panic fails the check, not the supervisor.
A rejection uses the normal verification budget.
Delivery uses the worker's exact title and body, sent on stdin.
A follow-up edit is a `pr_edit` effect. It reads the PR first, so a crash after the edit does not repeat it.

## Liveness

The kernel reads the harness's hooks (agy has none, so its status row is read off the screen) and checks the worker process by pid and start time:

- **A worker process dies.** The kernel saves its screen to `exit-capture.txt` and quotes the last 5 lines in the `run_lost` audit row.
  It relaunches after 30 seconds, then 60, resuming the same conversation if there was one.
  After 2 relaunches the lane fails.
- **A conversation the API refuses.** When the screen a run ended on closes with Claude Code's `API Error: 400 image processing failed`, every resume would meet the same error, since the bad image stays in the conversation.
  So the next launch, a relaunch or a `retry_lane`, starts a fresh conversation instead.
  Its brief gets a Fresh session section with the branch's commits and the worker's last progress note and status summary, and a `fresh_session` audit row says why.
  Every other end resumes as before.
- **No hook within 120 seconds of launch.** The kernel saves the screen to `grace-capture.txt`.
  A login prompt there fails the lane with that reason, and anything else counts as a lost run.
  A Claude Code trust dialog for the run's own worktree gets trust recorded and a free relaunch.
- **Idle 60 seconds after `Stop` with no report.** The kernel nudges, up to twice per idle stretch and 6 times per run, then parks the lane as stale.
  A `progress` call resets the stretch, and `wait_minutes` (120 at most) asks for longer.
  A repo's [judge](checks-and-review.md#the-judge) may look first.
  A judge run's first nudge comes after 5 seconds, since its first turn often ends before the ak MCP server connects.
- **A command the worker started is still running.** A worker whose turn ended while its `go test`, build or CI watch runs is busy, not idle.
  Every 20 seconds the kernel reads the worker's process tree (procfs on Linux, `ps` on macOS).
  When a process that started after launch grace has used CPU since the last look, the worker shows as `busy: a command it started is still running` and gets no nudge.
  Once that process exits or stops using CPU, the worker is idle again and the 60-second wait starts from there.
  A child alive with no CPU, like a hung test, doesn't count, and neither does one that exits without having used CPU since the last look.
  A child that has kept the worker busy for 30 minutes doesn't count either.
  Once that hands the worker back idle, no child turns it busy again until its harness sends a hook, even across a kernel restart.
  A process that left the worker's tree (reparented to init) isn't seen, and where the tree can't be read the kernel nudges as before.
- **Busy 30 minutes with no hook.** It shows as `busy-stale` and becomes a `silent` attention item. The kernel doesn't stop it.
  A command still using CPU below the worker counts as activity, for up to 30 minutes.
- **A failed launch leaves a session the kernel can't kill.** The run stays open so the lane doesn't relaunch beside it, and the kernel retries the kill once a minute.

Ending a run also ends what the worker started.
Claude Code starts each Bash shell in its own session, so closing the pane doesn't reach them.
Every process of a run inherits its `AK_TOKEN`, so after the harness exits the kernel reads `/proc/<pid>/environ` and sends each process with the token SIGTERM, then SIGKILL.
A process that rewrites its environment loses the token, but while containment is on it still shares the run's user namespace, and the kernel kills everything in that namespace too ([containment](#process-containment)).

Before a relaunch the kernel also waits for any process whose working directory is in the worktree, without killing it, since it may be yours.
After 2 minutes that becomes a `silent` item naming the processes.

On start the supervisor reconciles with the session backend.
It adopts live runs, stops orphans and turns dead runs into exit events.
A run that never started (the last supervisor died mid-launch) requeues its lane without spending a relaunch, up to 3 times in a row.

## Following a PR

A `pr` lane goes to `following` after delivery.
Following can be off for the lane (`ak submit -follow off`) or its repo (`ak checks -follow off`).
A following lane does not count against `-max-live`. The kernel never merges. The worker never pushes.

`adopt_pr` (`ak adopt REPO PR`) puts an existing open PR on the same path.
It makes a lane in `following` on the PR's own head branch, and never opens another PR.
Plain adopt refuses a fork head. The head branch must be in the same repository, because a fix round may push to it.
There is no repo-wide PR discovery.

`ak adopt -review REPO PR` follows any PR, a fork's too, only to review it.
The lane has no worktree, branch or worker, so nothing pushes to the PR, and it ends in `done` when the PR merges or closes ([review-only follow](checks-and-review.md#review-only-follow)).

Every 3 minutes (`ak supervise -follow-every`), the forge poller reads GitHub notifications once per host and account.
An `ETag` makes an unchanged feed cost nothing. A notification marks its PR for a full read.

Conflicts and failing checks do not always notify. So every followed PR also gets a full read every 900 seconds.
While CI is pending, or the head just moved, the PR stays on the 3-minute cadence.
PR reads and reply jobs share a limit of 2 at once, and share error backoff and rate-limit pauses.
A review-only lane needs the PR read alone. It posts no reply and reads no CI log.

For a normal followed lane, a read starts a fix round when it finds:

- unresolved review threads, reviews with text, or conversation comments. The kernel's own replies don't count.
- checks failing on the head the kernel delivered. The poller compares them with the same checks on the PR's `base.sha`.
  A failure that's red on the base too is tagged `also failing on <base> at <sha7>`.
  If every new failure is red on the base and nothing else is new, no round starts, and the captain gets one `pr_base_red` note per base SHA instead.
- a conflict with the base.

### Runner failures

A GitHub Actions job that failed because of its runner, not its code, gets one rerun instead of a fix round.
That covers two cases:

- a job cancelled before any step ran, as when no hosted runner picked it up
- a failed job with no failed step, whose annotation says its runner lost communication with the server

The kernel reruns only the lane's own push and pull request runs, and only when every failed job lost its runner.
Checks from other apps are never touched.
It runs `gh run rerun <run> --job <job>` as the repo's account.
There is no worker run, fix round or item. The rerun shows as one `ci_rerun` audit row and one line in `catch_up`.
Each job gets one rerun per head.

A run whose only failed jobs were cancelled before any step ran reads as pending, not failed, on every path, so it never starts a fix round.
If a job loses its runner again, or the rerun call fails, a failed run gets the usual fix round, and its brief says a rerun was already tried.

When its one rerun is spent or fails, a cancelled run, or a failed one whose jobs never ran, gets a second audit row and a `pr_rerun_needed` item, since no fix round reports a run that reads as pending.
The item names the job and links the run, so you can rerun it by hand. It clears once the run passes or the PR head moves.
The intent is recorded before the call, so a supervisor killed mid-call never reruns the job twice.
If no new attempt shows after a restart, the failure goes back to the usual handling.

### Fix rounds and replies

A round hands over at most 30 threads and 30 other notes, with the failed workflow logs (at most 3 runs and 3000 bytes each).
The worker reports every thread in `thread_outcomes`: `fix` with a commit and a one-line reply, `no_change` with the reason, or `decision` with a question for the captain.
A fix must change the head the round started from, then pass checks and review again before it's pushed.

A reply must pass the same checks as the PR description, which cover writing and internal content.
If it fails, the worker's report is refused with the reasons.
On an adopted PR, the check ignores the PR's own branch name, which is often a plain word.

Replies go out after the push, off the tick, as the repo's GitHub account.
A reply is posted only at a safe head: the remote branch must still be at the reply's head, or at a later kernel head that contains it. An outside push therefore blocks it.
Fix replies resolve their thread. No-change replies leave it open for the reviewer.

Each reply carries a marker. The kernel checks it after a crash, so a reply is never posted twice.
A reply that keeps failing becomes a dead event with a `pr_reply_failed` item. The lane does not fail.
The kernel redacts common secret formats from replies, on a best-effort basis.
`repo_checks` `pr_replies` is `auto` (the default), `ask` or `off`. With `ask`, the captain approves each reply with `approve_pr_replies`.

A normal followed PR gets 5 rounds by default (`ak checks -follow-rounds`).
One more parks the lane with reason `follow`, and so does a head the kernel didn't push, seen on two reads in a row.
`resume_lane`, `follow_lane` or `steer_lane` starts it again with a fresh count.

When a normal followed PR merges, the lane goes to `done`. A `kernel.cleanup` event then runs the usual cleanup with its guards.
A refused cleanup leaves a `cleanup_refused` item.
If the PR merged while the lane still had commits whose changes aren't on the base, such as a fix round still verifying, the item is urgent and its reason names those commits. Land them in a follow-up PR, then clean up. Discarding the lane drops them.
A PR closed without merging leaves the lane `done` with its worktree and a `pr_closed` item, and the kernel cleans it up through the same guards after a grace period ([housekeeping](configuration.md#housekeeping)).
A round never opens a new PR: before it pushes, the kernel reads the PR, and if it merged or closed meanwhile the round ends without pushing.
`follow_lane` (`ak follow LANE`) starts following a `done` lane with a PR, and `-off` stops.

`follow_seen` keeps the review and comment IDs, thread fingerprints, failing-check keys per head and conflicting heads, so a restart never repeats a round or a reply.

### Reviewing each new head

Every head the kernel delivers to a followed PR gets a factory-reviewer review. No captain call is needed.
That covers the first delivery, an adoption, a fix round's push and a rebase push.

Going to `following` queues a `kernel.pr_review` event keyed by the lane and head.
Handling it submits a report lane `<lane>-p<n>` on the PR at that head, with the pinned pack's `review.pr` role (else the review role).
It counts against `-max-live` like any lane.
Its task says whether an earlier head was reviewed, so the skill can pick its depth.
Its findings reach the captain as a `report` item and go into the PR description's review log.

A review-only lane has no delivery, so each head its PR moves to gets a review, even when the repo has `pr_review` off.
The review log goes into the description only when the PR is your own.
Each finished review becomes a draft GitHub review at its head, held for your OK by default ([drafts](checks-and-review.md#drafts)).

The kernel skips a head, with a `pr_review_skipped` audit row, when:

- the repo turned it off (`ak checks -pr-review off`). It is on by default.
- the lane no longer follows the PR, or the PR merged or closed.
- the head isn't the one the lane delivered anymore.
- a report lane on the PR already covers that head.
- no skills pack with factory-reviewer is pinned. The kernel never starts a review without it.

For a normal followed lane, the event key is permanent, so a skipped head is never reviewed automatically later.
A review-only lane's key also includes when the lane saw the head, so a head the PR moves back to gets a new review.
`unreviewed_head` still shows a skipped head, and you can start a review by hand.
A newer head closes the kernel's unfinished reviews of older heads with no verdict, and so does the followed lane ending.
A captain's own review is never closed this way.

### Review state of a followed PR

Fix rounds, rebases and conflict repairs all push new heads.
So on every tick the kernel works out, from stored state alone, whether the PR's review covers its current head.
It looks at lanes in `following`, lanes parked with reason `follow`, and lanes in a fix round (queued, running, verifying, or parked on a question).
A head counts as reviewed when a finished report lane on the PR started at it.

- `unreviewed_head`: "PR N head abc1234 has no review (last review at def5678)".
  It's raised once two reads in a row show the head, so a push mid-round raises nothing.
  A review of that head that's queued or running holds it back.
  It clears when a review of the head finishes, or the PR merges or closes.
- `review_unacted`: "review of PR N at abc1234 finished (lane lXXXXXX); act or re-review".
  When that review stored no typed verdict, it reads "PR N: review ran, no verdict recorded for abc1234 (lane lXXXXXX: "reason")" instead, with the audit's reason.
  It shows while the review of the current head is `done` and nothing newer is running.
  Cleaning up the review lane says you've handled it.
  While a fix round is under way, it adds that the PR is not ready to merge until the kernel pushes the round's commits, and it shows again when the round starts. `show_lane` and the status say the same.
  A lane queued, running or verifying in a round gets no `unreviewed_head` item, since the round will move the head.

The kernel doesn't act on either item and never merges.

### Merged-tree check after a base move

A clean review and green CI cover the PR on the base its review saw.
When another PR merges into the base, the kernel checks the PR against the new tip, so the captain doesn't have to build the merged tree by hand.

A followed PR is a candidate when its head is open with green CI and a clean typed verdict.
Clean means `approve` with no `blocking`, `should_fix` or `ask_user` finding.
A review-only lane is never a candidate. Its PR is often a fork's code, and this check would run that code.
Every 3 minutes the supervisor fetches each candidate's base branch.
If the tip isn't the `base_sha` the verdict names, and no check of this head on that tip has finished, the kernel:

1. waits for the launch gate, as a lane's checks do, and records the check as `running` in `merged_checks`, with the head and the new base SHA,
2. waits for a check slot (`-max-checks`), the same cap lane checks use, so it adds no pool of its own,
3. merges the head onto the tip with `git merge-tree` and checks out the result in a detached worktree at `runs/<lane>/merged/tree`, leaving the lane's own worktree alone,
4. runs the repo's checks there. In a Go module with a `go vet` step and `go test ./...` checks, it runs vet as is and tests only on the packages the PR touches (every package if `go.mod`, `go.sum` or `go.work` changed). Other repos run their checks whole,
5. stores `passed`, `failed`, `conflict` or `error`, with the log under `runs/<lane>/merged/`, and removes the worktree.

A head that doesn't merge is stored as `conflict` with the conflicting files, and nothing runs.
One check per lane runs at a time, so merges that land meanwhile fold into the next one.
A check stops only when the PR gets a new head, merges or closes, or stops being followed, and it's stored as `error` with the reason.
An `error` isn't retried on the same tip.
A supervisor that stops mid-check leaves it `running`, and the next one runs it again.

`ak show` and `show_lane` print the latest result, such as `merged-tree check passed: head abc1234 merged onto main at def5678; checks passed in 812s; log ...`.
Bearings puts it under the cached PR read as `pr.merged_check`.
It's the evidence a [merge under an away preset](attention.md#away-presets) needs. The kernel still never merges.

## Steering a worker

`steer_lane` and `ak steer` store the message as a row. The kernel never pastes it into the worker's terminal.
It types one line telling the worker to call `read_messages`, which returns the text and marks it read.
An unread message is retried every 2 minutes, 3 times in all, then shows as unread in `ak status`.

A lane that isn't running gets it in the next run's prompt. Done and closed lanes refuse messages.

A message to a `verifying` lane stops its verification: the kernel kills the checks or the pre-delivery review and requeues the worker, whose next run gets the message.
Checks or a review of a head the worker is about to change would be wasted, and a lane that delivered would never read the message.
The stopped verification leaves no result behind, so the next head is checked and reviewed from scratch.
It doesn't count against the verify limit.

A delivery that has begun pushing can't be taken back, so it goes ahead.
If the lane then follows its PR, the message waits for the steer round described below.
If it won't follow a PR, the steer is refused and says why, rather than queued for a worker that never runs again.

A message to a `following` lane, or one parked on its PR, starts a fix round. That round does not count against the round limit.

When a PR lane goes back to `following` after a round, the kernel checks for messages that round's prompt didn't carry.
That covers one sent once its delivery had begun, and one rung during the round that the worker finished without reading.
If there are any, it starts a steer round for them right away.

## The board

Workers run on the kernel's private tmux server (`tmux -L ak-<hash of AK_HOME>`), so the kernel never touches your tmux sessions.
The board is an opt-in view of all of them (`ak board on`, or `set_board` from chat).
The supervisor keeps a session named `ak` on your tmux server with one window per live worker, review lanes included.
Each window runs a read-only nested attach, so a stray key can't type into a worker.
To take a worker over, use the attach command from `ak show`.

The tick works out which windows the board should show and hands the list to a goroutine that makes the tmux calls, so the board never holds up a lane.
It runs on a change and once a minute anyway.
Each tmux call has a 5-second limit, and `ak board` shows the latest failure.

Since this reaches into your tmux server, the board is careful there:

- It touches only an `ak` session it made, marked with the user option `@ak-board`, and only panes whose start command carries its `AK_BOARD=...` mark.
  It checks the mark in the same tmux command that acts on it, so a session or pane that replaced its own gets nothing.
- It never starts your tmux server (every call passes `tmux -N`). If none is running it waits.
- Switching it off removes its windows, and a removal that fails or finds no supervisor running is owed and retried.

With the hc backend the tmux board does nothing, and `ak board` says why.
`AK_BOARD_SOCKET` points the board at another tmux server, which the tests use.

### On Herdr

If you live in the Herdr app, put the board there: `ak board on -target herdr`, or `AK_BOARD_TARGET=herdr`.
The board shows on one target at a time.
The supervisor keeps one viewer terminal per live worker in your own hc core (the `default` session plain `hc` reaches), never in the kernel's private core.

Each viewer is started with `hc run --bg ... --name ak-<lane>` and attaches to the worker: with `tmux attach -f read-only` for a run on tmux, or `hc attach --history 10000` for a run on hc.
Both make the worker take the Herdr pane's size.
hc has no read-only attach that resizes, so an hc viewer is writable, and keys typed in its tab reach the worker.

Viewers carry `herdr.space=agent-kernel` and `herdr.tab=<lane>-<short title>`, so Herdr shows the workers as tabs in one space.
They also carry `ak.home`, `ak.view`, `ak.run` and `ak.viewv` labels that mark them as this kernel's.
A viewer from an older build is replaced.

Only viewers of runs on hc scroll back (`AK_BOARD_HISTORY` lines, 10000 by default). A read-only tmux client can't enter copy mode.
For workers you can scroll in Herdr, run the supervisor with `AK_SESSION_BACKEND=hc`.

It reconciles like the tmux board, and is careful in your core the same way.
It never touches a terminal without its own labels, read again right before a kill.
It checks that your core's socket answers before every hc call, since hc starts a core on first contact.
It adds a viewer of an hc run only while the kernel's core answers.
`AK_BOARD_HC_SOCKET` points it at another core, and the tests use a fake `hc` (`internal/hcfake`).

## Git guards in lane worktrees

A worker could plant config that makes the kernel's own `git` calls run its code.
So every kernel `git` call turns off fsmonitor, hooks, submodule recursion and auto maintenance (`safeFlags`, `internal/devlane/git.go`).
It makes filters and merge drivers pass content through, all but git-lfs's own filter (`configOff`, same file).
It also drops relative and empty `PATH` entries, and a lane worktree pins `lfs.url` to a dead endpoint.

Before each call it checks that the worktree's `.git` file, `gitdir` and `commondir` point where they should, and that `config.worktree` sets only sparse-checkout keys (`Worktree.check`, `internal/devlane/worktree.go`).
If they don't, checks, delivery and cleanup fail with `the worktree's git pointers changed`.

## The ak.sock broker

`ak mcp`, `ak hook` and `ak worker` run inside a worker's process tree, so they don't open `ak.db`.
The supervisor serves each run on a Unix socket, `ak.sock` in the run dir (`internal/worker/broker.go`), and those commands relay to it.
A socket answers only its own run's token, and the supervisor does the writes.
Each tick keeps a socket for every run that hasn't ended, so a restarted supervisor serves the runs it inherited.
While no supervisor runs, worker calls retry for 30 seconds and then fail.

## Process containment

Each lane run and each check runs in a Linux user namespace of its own, with a cap on how many processes and threads it can have at once.
When a run ends, the kernel kills everything left in its namespace.
That keeps a runaway in one lane, like a test shim that forks without end, from loading the whole host.
It is not a sandbox.

- **Linux only.** macOS has no user namespaces, and some Linux hosts refuse unprivileged ones. There, `ak doctor`, `check_setup` and `ensure_setup` warn under `containment`, and lanes run with no cap.
- **The cap.** `AK_PROC_CAP` sets it, default 4096, counted the way cgroup `pids.max` counts. `0` turns containment off.
- **Task count only.** CPU, memory and disk are not capped. Files, credentials and the network stay reachable ([safety](safety.md)).

Worker sessions start under `ak contain -cap N -reason <run dir>/proc-cap --`.
Each check starts in its own namespace from the supervisor.
At the cap the kernel kills the whole run.
As a hard backstop, `RLIMIT_NPROC` is set to the cap plus the larger of the cap and 1024.
Linux 5.14 and later count that limit per user namespace.

- A check at the cap fails with `check ... hit the process cap of N`.
- A worker run at the cap fails its lane with no relaunch. The next run would likely run away too.
- Work handed to a daemon outside the namespace escapes the cap. Examples are `hc run`, an existing tmux server and `docker run`.
- A cgroup per run would be the natural tool. In a container `/sys/fs/cgroup` is often read-only, so the kernel does not use one.

## How workers get their login

A tmux server or hc core keeps the environment of whoever started it, so a worker's launch script first unsets every name on its harness's pass list.
Then it reads the login from a FIFO in the run dir (`env.pipe`, mode 0600), which the supervisor writes once the session opens it.
Nothing else in the run dir holds a value, and neither do `ak.db`, the audit trail or the logs.
The supervisor logs the names it passes, never the values.
That's all the protection there is: a worker can read its own login, and a tmux server or hc core the supervisor started keeps the supervisor's environment, login included, for as long as it runs.

Git's repository variables (what `git rev-parse --local-env-vars` lists, like `GIT_DIR`, `GIT_CONFIG_COUNT` and `GIT_CONFIG_PARAMETERS`) never reach the kernel's `git` and `gh` calls or a worker, and `AK_PASS_ENV` can't put them back.
So git config passed in the environment is dropped. Put it in a git config file.

The Copilot login check runs `copilot -p --model ak-login-probe` from a scratch Copilot home under `$AK_HOME/worker-home`, seeded with your stored login the way a [skills pin](skills.md) is.
Copilot checks the login before `--model`, so a bad login fails there and a good one ends with `Model "ak-login-probe" is not available`.
A good answer is kept for an hour and no answer for 2 minutes, unless the login variables or the stored login change.
A refusal isn't kept, so a fix counts at the next launch.
A supervisor told to stop during the login check launches nothing more and leaves the lane queued.

## The supervisor fingerprint

At start the supervisor writes `$AK_HOME/supervisor-fingerprint.json`.
It records the resolved `ak`, that build's VCS revision (plus a hash of the binary for a build with uncommitted changes, or a hash of the plugin's `ak.stamp` when there's no revision), and the settings it keeps for life.

Those settings are the session backend, `AK_HARNESS`, `AK_ALLOW_UNVERIFIED`, `AK_CLAUDE`, `AK_COPILOT`, `AK_AGY`, `AK_MUSE`, `AK_GH`, the names `AK_PASS_ENV` lists, `AK_MAX_LIVE`, `AK_MAX_CHECKS`, `AK_GO_P`, `AK_PROC_CAP`, the launch gate's `AK_LAUNCH_*` limits, the model, effort and review variables, `AK_UNMERGED_CLEANUP_DAYS`, `AK_EVENT_RETENTION_DAYS`, and hashes of `GH_CONFIG_DIR` and `AK_NOTIFY_CMD`.
It holds no secret value.

`check_setup`, `ak doctor` and `ensure_setup` compare it with what a supervisor started now would get, from the `ak` `ensure_setup` would start and the caller's environment on each call.
A setting the supervisor took from a flag is skipped, since a restart passes the flag again.
An `ak` with no version stamp counts as replaced when Linux shows its running binary as deleted or moved, and as unknown elsewhere.
Not compared: flag-only settings such as `-interval`, the `claude`, `gh` and `tmux` on `PATH`, `CLAUDE_CONFIG_DIR`, the `AK_HC*` variables and `AK_BOARD_SOCKET`.

`ak doctor -json` reports `out_of_date` and `reasons` on the `supervisor` check.
`ak supervise -restart` removes the old build's fingerprint before it switches.

## The status line command

`ak statusline` prints `full` as the mode.
`ak statusline copilot`, for Copilot CLI, leaves the mode out and prints the workspace alone.
Its workspace is the one the session's captain MCP server bound.
Before that server starts, it's `AK_WORKSPACE`, else the workspace whose dirs hold the session's project dir (`workspace.project_dir`, else `cwd`).
An unbound session counts every workspace.

It opens `ak.db` read-only (SQLite may still add `-shm` and `-wal` files).
It never creates `AK_HOME`, upgrades the database, calls `gh` or starts a supervisor, and gives up on a read over half a second.
In a lane's worker it prints nothing.

The banner comes from the SessionStart hook's `systemMessage`.
After a compaction, the hook's snapshot is scoped to the workspace the session's `captain_sessions` row binds, and has the watch line only when that row exists.

## The captain session

The kernel reads the captain's harness and session id from the captain MCP server's own environment, never from tool input.
That's `COPILOT_AGENT_SESSION_ID` with `COPILOT_SESSION_CWD` from Copilot CLI, and `CLAUDE_CODE_SESSION_ID` from Claude Code.
It keeps the 20 most recently seen sessions in `captain_sessions` and writes last-seen at most every 30 seconds.
The MCP server also sends each new attention item as an MCP log message, only to clients that set a log level, with no worker text in it.

### Dashboard actions as news

`supervisor.FeedIn` is what the captain's reads use: `AttentionIn`'s items plus a `dash_action` item for each handled event with source `dash` from the last 24 hours.
A lane command from the page is such an event already.
A memory action changes the note in the page's own transaction, so it also writes a `dash.memory` event there, born done, that no supervisor claims.
Each item's workspace is its lane's (a redrive's or mark_sent's target event's lane), a workspace note's, or none.

`needs_attention`, a wait's result and a catch-up that moves its mark call `supervisor.MarkShown`, which sets a meta key `dash_news_shown:<event id>` for each action shown, so the feed drops it.
Each action gets its own key because actions finish out of order, and a high-water mark would drop an earlier one that finished after a later one was shown.
A catch-up marks only the actions its brief listed as handled.
`MarkShown` clears the keys of actions older than the 24 hours the feed reads.
The dashboard, bearings and the status line read `AttentionFrom` or `AttentionIn`, so news never counts there.

## What's built and what isn't

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/status-dark.svg">
  <img alt="Status. Built: dashboard, workspaces, containment, memory, review and judge lanes, PR following, notifier. Partly built: scheduler and event sources. Not built: sandbox and credential proxy, Codex and OpenCode workers, outbox pacing, a vector memory index, source packs and digests, triaged feeds." src="images/architecture/status-light.svg">
</picture>

- There's no separate manager session, and none is planned. Your own chat does that job.
- [Workspaces](repos.md#workspaces) group repos under one GitHub account, worker defaults, a captain and notes.
  Future work: saved artifacts, run dirs under the workspace root, and archiving, moving or removing a workspace.
- The scheduler holds per-run liveness timers, judge deadlines and [schedules](usage.md#schedules).
  A due slot opens its lane, or skips while the schedule's last lane is still open.
  The forge poller keeps its own schedule. It's the only source that reads the outside world, and it's on by default through [following a PR](#following-a-pr).
- The only outbox for messages carries notes for `AK_NOTIFY_CMD`, with no pacing yet.
  There's no credential proxy: workers run as you, with your credentials ([safety](safety.md)).
- Future work: gated merge. Today you set [merge grants](cli.md#merge), but the kernel never merges.

## Apps

agent-kernel is a kernel with apps on top.
The kernel runs workers and tracks them. An app decides what the work is and what happens to the result.

Software development is compiled in as the `factory` app (`internal/supervisor/factory.go` over `internal/devlane`).
It covers the worktree, tests, lint, optional review and a PR followed until it merges.
The supervisor dispatches lanes through `internal/app`, the interface an app implements, but the code isn't split out yet.
A curated daily feed and a personal daily feed are planned, not built.

## Compared with other tools

| Compared with | agent-kernel adds |
|---|---|
| firstmate | A supervisor that's a Go program, not a model session. firstmate's watcher costs nothing while it waits, but each wake is a model turn ([cost](#supervision-cost)). agent-kernel is one static binary and one SQLite database, driven from the chat you already use. Both follow enrolled PRs, and agent-kernel also posts and resolves review-thread replies after a verified push. |
| plain Claude Code | Claude Code's background sessions stop unless a new supervisor connects within about a minute. agent-kernel's workers keep running with no supervisor up, and the next one adopts them ([liveness](#liveness)). It adds a lane per task with its state in SQLite, nudges for idle workers, and tests and lint the kernel runs itself before it opens the PR. It iterates on review comments from outside the session by [following the PR](#following-a-pr). [Why agent-kernel](why.md) has the longer comparison. |
| Copilot CLI | Copilot CLI's subagents and local sessions stop when you quit it, and `/delegate` hands the task to GitHub's cloud agent. agent-kernel's lanes keep going after you quit, the work stays on your machine with your tools, and the repo's checks run before the PR. |
| Infinitary | Infinitary is a desktop and mobile app where a model first mate runs tasks on your machines. agent-kernel has only your chat, a localhost [dashboard](usage.md#dashboard) that works on a phone-sized screen, `ak status` and the [board](#the-board), and no remote workers yet. Its supervisor is code, and its state is one SQLite file you can query. |
| super-board | super-board uses a GitHub Projects board and can merge through a gate. agent-kernel keeps that state in its own database, runs the gates itself and never merges on its own. Your assistant can merge for you while you're away, under an [away preset](attention.md#away-presets). |
| Cloud agents (Copilot coding agent, Codex, Devin, Cursor) | They run in a hosted sandbox and open a PR. agent-kernel runs on your machine with your tools and checks, with no hosted service. It doesn't give you their sandbox yet ([safety](safety.md)). |

Where it's weaker:

- **Rules first.** A case the rules don't cover goes to you, where firstmate's model would decide.
  The exception is a repo that turns on the [judge](checks-and-review.md#the-judge) ([#187](https://github.com/venkatsowrirajan/agent-kernel/issues/187)).
- **Harness gaps.** Claude Code and Copilot CLI can pick a model and reasoning effort. `agy` and `muse` can't.
  The `agy` adapter has only run against a fake.
  `muse` has no skills pack, so it can't review yet.
  Neither runs a judge. Codex and OpenCode workers aren't built.
- **No credential boundary yet** ([safety](safety.md)).

### Supervision cost

firstmate's supervisor is a model session, so each supervision event costs a model turn.
agent-kernel's supervisor is Go code. It makes no model calls unless a repo turns on the judge's model tiers.

We measured one firstmate fleet over 18 days, from 2026-11-12 to 2026-11-30, at Anthropic's API prices.
It took 4,284 supervision turns and spent $575 on them.
That is about $5.75 for each of the 100 PRs it merged, and about 15% of the fleet's $3,745.

Workers, review and your own chat cost the rest, and they cost tokens on agent-kernel too.
`TestSupervisionSendsNoPrompt` (`cmd/ak/e2e_test.go`) checks that the kernel never sends a prompt of its own.
`scripts/supervision-cost` reproduces the measurement from transcripts.

## What's in AK_HOME

- `ak.db`: lanes, events, memory notes and the repo registry.
- Locks and logs: `leader.lock`, `supervise-start.lock` (held while a supervisor starts), `supervise.log` and `supervisor-fingerprint.json`.
- Work: `repos/<name>` (clones the kernel made with `add_repo`), `worktrees/<lane>` and `tmp/` (lanes' scratch dirs, unless the path would be too long for sockets).
- Runs: `runs/<lane>/<n>`, with each run's launch script, settings, MCP config and prompt.
  It also holds `checks.log`, `checks-base.log` (a rerun of failed tests on the base), `pr/` for a report on a PR, and `ak.sock` while the run is live.
- Workers and skills: `worker-home/` (the home a worker with a skills pack runs in) and `skills/` (pinned skills pack checkouts).
- Workspaces and login state: `workspaces/<name>` (a named workspace's root), `worker-login.json` and `harness-version.json` (what the supervisor last read of each harness's login and version), and `session-context/` (the Copilot hook's per-session markers).
- Dashboard and board: `dash/`, `dash.pid`, `dash.log`, `dash-start.lock` (the dashboard `ak ensure` starts) and `herdr/` (the herdr board's folder).
- Restart and plugin: `restart-note` (word passed across an in-place restart) and the plugin's `bin/`.

## Code map

[Primitives](#primitives) names the main packages. The rest:

| package | what it does |
| --- | --- |
| `internal/lock` | leader lock |
| `internal/adapter/claude` | launch script, hook mapping, workspace trust, version check |
| `internal/adapter/agy` | the same for agy, plus busy and idle off its screen |
| `internal/adapter/copilot` | the same for Copilot CLI, hooks as a plugin from the run dir |
| `internal/adapter/muse` | Meta's Muse Code CLI ([Meta Muse](muse.md)). Busy and idle from its session log. Experimental: no skills pack |
| `internal/adapter/term` | shared session plumbing: env FIFO, exit, trust checks |
| `internal/app` | kernel to app interface |
| `internal/contain` | user namespace and process cap ([containment](#process-containment)) |
| `internal/proc` | processes by pid plus start time |
| `internal/goenv` | caps Go builds workers and checks run |
| `internal/gitenv` | git-redirecting variables a hook may set |
| `internal/housekeep` | pruning kernel-made state ([housekeeping](configuration.md#housekeeping)) |
| `internal/bearings` | state projection behind `ak bearings` and catch-up |
| `internal/docmd` | parses captain decision docs |
| `internal/testenv` | shared test setup, such as a test kernel home |
| `internal/hcfake` | fake `hc` for tests |
| `internal/apps/factory` | the factory app's captain skill tool, reaching the kernel only through `internal/app` |
| `internal/schedule` | the schedule `when` grammar and time zones |
| `internal/transcript` | reads captain session transcripts |
| `internal/adapter/stub` | test adapter |
| `cmd/ak` | the CLI |
| `plugins/agent-kernel` | Claude Code and Copilot CLI plugin: launcher, skills, hooks |
