# Internals

How the kernel works inside, for contributors.
agent-kernel is a Go supervisor, one SQLite file and the workers it runs.
Your chat gives tasks. Each runs as a lane, is checked, and ends in a branch or PR you merge.
`ak -h` and the code have the flags and details.

## Overview

Your chat and the workers run a model. The kernel is plain Go, and all its state is in `ak.db`.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/overview-dark.svg">
  <img alt="Overview. Chat, CLI and dashboard write commands into ak.db. ak supervise claims them, runs worker lanes and delivers a PR or branch. Only chat and workers run a model." src="images/architecture/overview-light.svg">
</picture>

- Your Claude Code or Copilot CLI chat drives it via plugin skills. No manager session.
- `ak mcp-captain` (one per chat) writes commands into `ak.db` as events and reads lanes and attention back.
  It writes memory notes, todos, presence, catch-up marks, schedules and repo and workspace config directly.
  Every tool is also an `ak` command ([cli](cli.md)).
- `ak dash` serves the [dashboard](dashboard.md) on localhost: Decisions, Memory and Activity tabs (Summary and Lanes under Activity).
  Lane buttons send events. The Memory tab edits notes directly.
- `ak supervise` (one per `AK_HOME`) claims events every 2 seconds and launches queued lanes into free slots (`AK_MAX_LIVE`, default 20).
  Over-budget workspaces ([attention budget](attention.md#attention-budget)) have new dev lanes and reports held.
  It is the only writer of lane state.
- Workers report via MCP and hooks over `ak.sock`, inserted as events.
  `agy` uses `ak worker`, `muse` its bridge.
- When something needs you, the supervisor runs `AK_NOTIFY_CMD` ([notifications](attention.md#notifications)).

### The judge

A repo can turn on the [judge](checks-and-review.md#the-judge): a model for cases the rules do not cover.
Hard rules, tier floors, tripwires and fallbacks bound every verdict.
Verdicts can send findings back, deliver past a review, ask for another review, nudge or wait on a stuck worker, answer with a worker's own option, or record side findings.

After delivery it only recommends. The kernel never merges.
Gated merge is not built: grants, the evaluator and the merge card exist, but the kernel does not merge.
An [away preset](attention.md#away-presets) can merge a clean, pre-approved PR.

## A lane's run

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/lane-run-dark.svg">
  <img alt="A lane's run. The supervisor launches the worker, takes its reports over ak.sock, then runs checks, an optional review lane, delivery and PR following. The kernel never merges." src="images/architecture/lane-run-light.svg">
</picture>

- Worker: Claude Code, Copilot CLI, `agy` or the experimental [`muse`](muse-cli.md) bridge, in tmux or [hc](setup.md#herdr-core-backend).
  Own worktree, branch `ak/<lane>`. `review_harness: muse` is refused.
- Status: worker MCP calls and hooks, plus a pid check each tick.
  Timers cover launch grace, the Claude Code trust dialog and idle checks per run, and a deadline per judge lane.
- Where the host allows, runs and checks run under [process containment](#process-containment).
- On `complete`: repo [checks](checks-and-review.md), optional review lane, delivery, then PR following.
  A report lane ends with findings and delivers nothing.

### How it differs from the RFC

- **No leases.** No run leases or heartbeats.
  A dead worker, or one with no hook in the launch grace, is relaunched at most twice.
  An idle worker with no report is nudged twice, then parked stale.
  `progress` resets the count, up to 6 nudges per run ([liveness](#liveness)).
- **Little scraping.** Status comes from MCP calls and hooks.
  Pane captures at grace, idle checks and exit stay in run logs and spot logged-out Claude Code.
  `agy` has no hooks, so busy and idle come off its status row.
- **One writer, mostly.** The supervisor alone writes lane state.
  The captain service writes notes, todos, presence, catch-up marks, away settings, and repo and workspace config itself.

## Primitives

Paths are under the repo root. The [code map](#code-map) lists packages not named here.

| Primitive | What it is | Code |
|---|---|---|
| Lane | One task: `dev` delivers code, `report` ends with findings, `review` checks a change, `judge` makes one decision. Review-only (`ak adopt -review`) reviews someone else's PR, never pushes. | `internal/lane/lane.go` |
| Run | One worker session of a lane, own token and run dir. Relaunch, answer or fix round starts a new run. | `internal/supervisor/runs.go` |
| Worker | Claude Code, Copilot CLI, `agy` or `muse`, via its adapter in tmux or hc. | `internal/adapter/`, `internal/session/`, `internal/worker/` |
| Supervisor | `ak supervise`: timers, events, run checks, forge reads, launches, notes. | `internal/supervisor/supervisor.go` |
| Captain session | Your chat, via `ak mcp-captain` (`submit_task`, `answer_question`, `steer_lane`, `needs_attention`). | `internal/captain/mcp.go` |
| Attention item | For you: question, failure, report, red CI, PR ready, workspace over budget. | `internal/supervisor/attention.go` |
| Cursor watch | `ak attention -wait -since <cursor>`. Exits when a newer item opens. | `internal/captain/watch.go` |
| Event | One `events` row per command, report, hook, timer and kernel step. | `internal/store/store.go`, `internal/supervisor/events.go` |
| Outbox | One note per new attention item, run through `AK_NOTIFY_CMD`. | `internal/supervisor/outbox.go`, `internal/supervisor/notify.go` |
| Timer | A `timers` row firing as an event: grace, trust, idle, judge deadline, schedule slot. | `internal/store/store.go`, `internal/supervisor/runs.go` |
| Schedule | Stored submit opening a lane per slot, unless its last lane is open. `submit_task` `every`/`at`, `ak submit -every`/`-at` ([schedules](usage.md#schedules)). | `internal/store/schedules.go`, `internal/supervisor/schedules.go` |
| Checks | Repo test and lint commands on the lane head, before delivery. | `internal/devlane/checks.go`, `internal/supervisor/verify.go` |
| Delivery | Push the branch, then open a PR, or leave it local. | `internal/devlane/deliver.go` |
| PR follow | Polls CI, reviews, threads, conflicts. Fix rounds for delivered lanes, one review per head for review-only. | `internal/supervisor/forge.go`, `internal/supervisor/reviewfollow.go` |
| Review verdict | Typed verdict, pre-delivery and per followed head. | `internal/worker/review.go`, `internal/supervisor/autoreview.go`, `internal/supervisor/prverdict.go` |
| Merge gates | What an exact head must pass to merge. Reported, never acted on. | `internal/supervisor/mergegate.go` |
| Decision | A question parking a lane until answered. | `internal/store/records.go`, `internal/supervisor/checksgate.go` |
| Memory note | Fact kept between tasks, scoped to you, workspace or repo, budgeted. In every brief in scope. | `internal/memory/` |
| Todo | Captain todo, can wait on a lane or PR. | `internal/store/todos.go`, `internal/captain/todos.go` |
| Repo and workspace | Named repo. Workspace groups repos: one GitHub account, defaults, notes, [attention budget](attention.md#attention-budget). | `internal/store/repos.go`, `internal/store/workspaces.go`, `internal/supervisor/budget.go` |
| Mode | `present`, `away` or `quiet` per workspace. Away and quiet push only questions, failures, finished work. | `internal/store/presence.go`, `internal/captain/away.go` |
| Dashboard | `ak dash`: Decisions, Memory, Activity over the same state. | `internal/dash/` |
| Skills pack and roles | Pinned pack. Each lane kind loads its role's skills. | `internal/skills/`, `internal/supervisor/factoryskills.go` |
| Judge | Optional model tiers, as a judge lane with deadline and fallback. | `internal/supervisor/judge.go` |
| Ruling | A dev worker's own call, recorded for you. | `internal/store/rulings.go` |

## Control flow

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/control-flow-dark.svg">
  <img alt="Control flow. submit_task launches a lane. A question parks it. complete starts checks, review and delivery. The kernel follows the PR and reviews each new head. Failures send a fix round back." src="images/architecture/control-flow-light.svg">
</picture>

Arrows are supervisor events or tick steps.

- `submit_task` writes a captain event, the lane queues, `launchQueued` starts it when a slot frees.
  A schedule slot queues the same submit, keyed by schedule and slot, so it never opens two lanes.
- `complete` moves the lane to verifying: checks, review lane if on, delivery.
- After PR delivery the lane follows.
  Each new head queues a PR review, unless the repo turned PR review off.
- Red check, review finding, red CI or conflict requeues the lane with the findings: a fix round.
- A report lane, PR review included, ends with findings, delivers nothing.
- A review-only lane starts following, with no worker.
  Each new head queues one review. Nothing goes back as a fix round.

## Lane states

```
queued ──launch──> running ──complete──> verifying ──verify_pass | no_change──> done
running ──report──> done              (a report lane: its findings, no delivery)
running ──needs_decision | blocked | stale_park──> parked ──answer | resume──> queued
running ──run_lost──> queued          (at most 2 relaunches, then failed)
verifying ──verify_reject──> queued   (legacy/check failures: at most 2, then failed)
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

- In `verifying`: clean worktree with commits, then checks, review, delivery.
  `complete` with `no_change` is accepted only if the branch truly has no changes.
- A report lane ends `done`, findings in the database.
  A lane resumed after `blocked` tells the next worker why the last stopped.
- A question parks the lane with a `decisions` row.
  Answering requeues it, and the next brief carries the answer.
- Away is a workspace mode, not a lane state, and moves no lanes.
  While away, answering, retrying, steering or cleaning up needs a mandate quote ([away rules](attention.md#away-and-quiet)).

## Data flow

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/data-flow-dark.svg">
  <img alt="Data flow. Captain, dashboard and CLI write commands into ak.db. The supervisor is the only writer of lane state. The worker reaches its worktree and GitHub with your login." src="images/architecture/data-flow-light.svg">
</picture>

All state is in `ak.db`, plus run dirs and worktrees on disk.

- Captain, `ak dash`, CLI: lane commands as events. Notes, todos, modes, repos, workspaces written directly.
  Captain and CLI also write schedules. Only CLI sets merge grants.
- The supervisor alone writes lane state, runs, attention, outbox and timers.
  Exception: captain and CLI arm or cancel a schedule's slot timer on add, pause, resume or remove.
  Only the supervisor fires a slot, opens its lane, arms the next.
- The captain service writes a lane's workspace when its repo moves workspace, never its state.
  A worker's `remember` and `ruling` reach `memory` and `rulings` through the supervisor.
- Run dir `runs/<lane>/<n>`: `brief.md` (task, notes, answers, messages), `checks.log`, logs.
- Dev lane worktree on `ak/<lane>`: worker commits, kernel checks and pushes from it.
  Review-only lanes have neither worktree nor branch.

Dashed boxes are outside the kernel's control:

- Worker MCP calls and hooks reach the supervisor over `ak.sock`, each with the run's `AK_TOKEN`.
- The kernel pushes, opens the PR, edits title and description, posts thread replies and `post_review`.
  It reads PR state, CI, reviews and threads with `gh` under the repo's account.
- `AK_NOTIFY_CMD` gets one note per new attention item as JSON on stdin.

The worker runs as you, under [process containment](#process-containment) but with your credentials.
Future work: a sandbox and credential proxy ([safety](safety.md)).

## Events and the supervisor

Only the supervisor changes lane state.
Commands, worker reports and Claude Code hooks only insert events, each with a dedup key.
Reports and hooks arrive over a socket in the run dir ([the broker](#the-aksock-broker)).

The supervisor holds an `flock` leader lock.
Every 2 seconds it fires due timers, drains events, polls live runs, reads followed PRs.
It launches queued lanes up to `-max-live` (`AK_MAX_LIVE`, else 20), while [the launch gate](#the-launch-gate) lets it.

- An event is acked in the same transaction as the state change it causes.
- A failing event backs off, dead after 5 attempts.
  A delivery cut short 5 times also goes dead: a kill mid-event looks like a crashing event.
- A dead event shows on its lane with the redrive command.
  A lane blocked on it stops counting as busy.

### Worktrees and delivery

Worktrees are made off the tick. The lane holds its slot, showing `preparing worktree for <time>`.

- From a `WorktreeProvider` (`internal/devlane/provider.go`). Today always the git one.
- One fetch per repo at a time.
- Prep stops at `ak supervise -prep-timeout` (10m default), fails the lane with a reason. Retry remakes it.

Delivery survives a crash at any point:

- Pushes and PRs are effect rows that first look for an existing branch head or PR.
  A retry never opens a second PR for the same commit.
  A merged PR counts only if its head is the commit delivered. Fork PRs are skipped.
  A fork PR can only be followed review-only ([following a PR](#following-a-pr)).
- A rewritten, already-pushed commit is force-pushed to `ak/<id>` with a lease on the kernel's own push.
  A head on origin the kernel didn't push is never overwritten.
  Delivery goes dead until you fix the branch and redrive.
- Origin fetch and push URLs are recorded at submit. Only those are pushed to.
  Only a rename is accepted: both URLs on github.com, same repo id from `gh api repos/OWNER/REPO --jq .id`.
  New URLs and memory notes then move in one transaction, names logged.
  Any other change: launch fails, delivery dead, cleanup refuses, until you restore the remote.
- A renamed PR URL is rewritten only if the PR number matches and both repo ids verify.
  Aliases record the GitHub repo id, so a new repo at an old name inherits nothing.
- The forge check has a 30-second deadline, cached 30 seconds per lane.

- A paused rebase or merge stays for the relaunch. The prompt says finish or abort before reporting.
  Verify, delivery, `no_change` and cleanup refuse a worktree mid-rebase, merge, cherry-pick, revert or `git am`, or with HEAD off the lane branch.
  The kernel never aborts one itself. Report-lane cleanup accepts any HEAD a surviving ref holds.
- Cleanup git and forge calls run off the tick.
  A new run or HEAD meanwhile makes the result stale: the event fails, the retry rechecks.
  A discard stops the job and removes the worktree anyway.

### The launch gate

Below `-max-live`, the host is checked before a queued lane gets a slot.
It is held while any of these is true:

- CPU use over 80% of what the kernel may use
- available memory under 4 GiB
- under 5 GiB free on the `$AK_HOME/worktrees` filesystem
- over 50% of CPU time in the last 20 seconds in I/O wait

A value at its limit passes.
[`AK_LAUNCH_MAX_LOAD`, `AK_LAUNCH_MIN_MEM_GB`, `AK_LAUNCH_MIN_DISK_GB`, `AK_LAUNCH_MAX_IOWAIT`](configuration.md) change limits. 0 turns one off.
Review and judge lanes go first. A judge skips the gate: it has a deadline.

- Plain host: 1-minute load against 0.8 per CPU.
- cgroup v2 `cpu.max`: own `cpu.stat`, held over 0.8 of quota in 20s (`held: cpu 13.1 > 12.0 of 15`).
- Memory: `MemAvailable` or cgroup `memory.max` room if lower, page cache (less `shmem`) free. Own cgroup only.
- Readings trail a start, so past the first start, one start per 45 seconds (`GateSettle`).
- The gate also holds a verifying lane's checks. The lane stays verifying.
- It never holds the first start: with nothing running, a lane launches however busy the host is.
  Where `/proc` can't be read, a check with nothing to read passes.

`ak status`, `ak bearings`, `list_lanes` and `show_lane` show the wait: `cap reached (20/20 live)`, `held: load 85.0 > 76.8`, `waiting for its run #2 to end`.
A verifying lane shows `checks held: ...`.

## Pre-push review state

Every push waits on checks and review for that exact head, follow rounds included.
`lanes.review_cycle` keeps overrides, each result (reviewer, model, head, verdict, findings), rotation and budget, saved with the lane move.

With rotation or a cap (lane, then repo, then environment), the kernel picks the next reviewer.
A failed review gets one retry on the same model.
A verdict with unknown fields, or self-contradicting, fails closed.
Only blocking findings go back to the worker.
The head ships when the latest reviews from the last two distinct models (or the only model) are both non-blocking on the same SHA.

An unclean head at `review_rounds` (pack cap, else 4) parks via `review_limit`: `ship anyway`, `give it N more rounds`, or `fail`.
The same move covers an over-limit diff ([diff size limit](checks-and-review.md#diff-size-limit)) and a head with [no checks](checks-and-review.md#which-checks-run), each with its own question.
Without rotation or a cap, the old single-reviewer path stays.

## The worker protocol

Five calls: `progress`, `needs_decision`, `blocked`, `complete`, `fail`. `complete` may carry 5 `side_findings`.
Over MCP (`ak mcp`) and as `ak worker <call>`. All but `progress` end the run, keep the worktree.

- `read_messages`, `remember` and `ruling` don't end the run.
  `ruling` records a dev worker's own call ([skills](skills.md)).
- Reviewer: `progress`, `approve`, `request_changes`, `blocked`.
- Judge: one answer tool per allowed action, plus `undecided`.
- Each run gets a fresh `AK_TOKEN`. Calls from an ended or replaced run are refused, CLI exit 3.
  It stops mistakes, not attacks. It is not security.

A first `pr` delivery with a change needs `pr_title` and `pr_body` on `complete`.
A follow-up round passes both or neither. Neither keeps the PR text.

Both are stored on the lane, so checks, review and delivery see the same text across restarts.
Briefs point at write-like-me, else `$WRITE_LIKE_ME_RULES` or `~/write-like-me.md`. Adapters pass it through.
Repo PR templates are quoted. Keep their `## ` headings in order, comments removed.

Before checks and review, even with both off, a description check rejects:

- empty fields, an em-dash or semicolon outside code
- title over 256 characters, body over 65536
- internal content: lane IDs, branch names, worktree paths, Task or Brief headings, 12-word runs copied from the task

Code is found with Goldmark's CommonMark parser. A parser panic fails the check, not the supervisor.
A rejection uses the normal verification budget.
Delivery sends the worker's exact title and body on stdin.
A follow-up edit is a `pr_edit` effect that reads the PR first, so a crash after editing doesn't repeat it.

## Liveness

Hooks plus pid and start-time checks. `agy` has no hooks: its status row is read off the screen.

- **Process dies.** Screen saved to `exit-capture.txt`, last 5 lines quoted in the `run_lost` audit row.
  Relaunch after 30s, then 60s, resuming the conversation. After 2 relaunches, the lane fails.
- **API-refused conversation.** A screen ending in Claude Code's `API Error: 400 image processing failed` would fail every resume.
  The next launch starts fresh, with a Fresh session brief section: branch commits, last progress note, status summary.
  A `fresh_session` audit row says why. Other ends resume.
- **No hook in 120s.** Screen saved to `grace-capture.txt`.
  A login prompt fails the lane with that reason. Anything else is a lost run.
  A trust dialog for the run's own worktree gets trust recorded and a free relaunch.
- **Idle 60s after `Stop`, no report.** Nudges: twice per idle stretch, 6 per run, then parked stale.
  `progress` resets the stretch. `wait_minutes` (max 120) asks for longer.
  A repo [judge](checks-and-review.md#the-judge) may look first.
  A judge's first nudge is at 5s: its first turn often ends before the ak MCP server connects.
- **A started command still runs.** Turn ended but `go test`, build or CI watch running means busy, not idle.
  Process tree read every 20s (procfs, `ps` on macOS).
  A post-grace process using CPU since the last look means `busy: a command it started is still running`, no nudge.
  Exit or no CPU: idle, 60s wait restarts. No-CPU children don't count.
  After 30 minutes it stops counting until a hook arrives, even across restart.
  Reparented processes aren't seen. Unreadable tree: nudge as before.
- **Busy 30 minutes, no hook.** Shows `busy-stale`, becomes a `silent` attention item. Not stopped.
  CPU use below the worker counts as activity, up to 30 minutes.
- **Failed launch, unkillable session.** The run stays open, so no relaunch beside it. Kill retried every minute.

Ending a run ends what the worker started.
Claude Code Bash shells get their own sessions, so closing the pane misses them.
Every run process inherits `AK_TOKEN`.

After the harness exits, `/proc/<pid>/environ` finds token holders: SIGTERM, then SIGKILL.
A process that rewrote its environment is still in the run's user namespace while containment is on, and is killed with it ([containment](#process-containment)).
Before relaunch, the kernel waits for processes working in the worktree without killing them: they may be yours.

After 2 minutes, a `silent` item names them.

On start, the supervisor reconciles: adopts live runs, stops orphans, turns dead runs into exit events.
A never-started run (supervisor died mid-launch) requeues without spending a relaunch, up to 3 in a row.

## Following a PR

A `pr` lane goes `following` after delivery, unless off per lane (`ak submit -follow off`) or repo (`ak checks -follow off`).
Following lanes don't count against `-max-live`. The kernel never merges. The worker never pushes.

- `adopt_pr` (`ak adopt REPO PR`): existing open PR, lane in `following` on its head branch, never a new PR.
  Fork heads refused: a fix round may push, so the head branch must be in the repo. No repo-wide discovery.
- `ak adopt -review REPO PR`: any PR, fork included, review only.
  No worktree, branch or worker. Ends `done` on merge or close ([review-only follow](checks-and-review.md#review-only-follow)).

Forge poller every 3 minutes (`ak supervise -follow-every`): GitHub notifications per host and account, `ETag`-cached.
Notifications mark PRs for full reads. Each followed PR also gets one every 900s, since conflicts and failures may not notify.
Pending CI or a moved head stays at 3 minutes. Reads and reply jobs: limit 2, shared backoff.

Review-only needs the read alone: no replies, no CI logs.

A read starts a fix round on:

- unresolved threads, reviews with text, conversation comments (not the kernel's own replies)
- checks failing on the delivered head, compared with the same checks on `base.sha`.
  Red on base too is tagged `also failing on <base> at <sha7>`.
  If all new failures are red on base and nothing else is new: no round, one `pr_base_red` note per base SHA.
- a conflict with the base

### Runner failures

A GitHub Actions job failed by its runner, not its code, gets one rerun, not a fix round:

- cancelled before any step ran (no runner picked it up)
- failed with no failed step, annotation says the runner lost communication

Only the lane's own push and pull request runs, every failed job runner-lost, other apps untouched.
`gh run rerun <run> --job <job>` as the repo's account.
No worker run, round or item: one `ci_rerun` audit row, one `catch_up` line, one rerun per job per head.
A run whose only failed jobs were cancelled pre-step reads pending, never failed, so no fix round.
A second runner loss or a failed rerun call gives the usual fix round, brief noting the rerun was tried.

If the rerun is spent or fails, a cancelled or never-ran run gets a second audit row and a `pr_rerun_needed` item naming the job and run, for a manual rerun.
It clears on pass or head move.
Intent is recorded before the call, so a killed supervisor never reruns twice.
No new attempt after restart returns to usual handling.

### Fix rounds and replies

A round: at most 30 threads, 30 notes, failed logs (3 runs, 3000 bytes each).
Every thread is reported in `thread_outcomes`: `fix` (commit, one-line reply), `no_change` (reason), `decision` (question).
A fix must change the round's starting head and pass checks and review before pushing.
Replies pass the PR-description checks. Failure refuses the worker's report with reasons.
On adopted PRs the check ignores the PR's branch name, often a plain word.

Replies go out after the push, off the tick, as the repo's account, only at a safe head:
the remote branch at the reply's head, or a later kernel head containing it. An outside push blocks it.
Fix replies resolve their thread. No-change replies leave it open.

Each reply carries a marker checked after a crash, so none posts twice.
A repeatedly failing reply becomes a dead event with `pr_reply_failed`. The lane doesn't fail.
Common secret formats are redacted, best effort.

`repo_checks` `pr_replies`: `auto` (default), `ask` (captain approves via `approve_pr_replies`), `off`.

Default 5 rounds (`ak checks -follow-rounds`). One more parks the lane, reason `follow`.
So does a head the kernel didn't push, seen twice in a row.
`resume_lane`, `follow_lane` or `steer_lane` restarts with a fresh count.

Merge: lane `done`, then `kernel.cleanup` with its guards. Refused cleanup leaves `cleanup_refused`.
Closed unmerged: lane `done`, worktree kept, `pr_closed` item, guarded cleanup after a grace period ([housekeeping](configuration.md#housekeeping)).
A round never opens a new PR: it re-reads the PR before pushing, and a merged or closed PR ends it unpushed.
`follow_lane` (`ak follow LANE`) follows a `done` lane with a PR. `-off` stops.

`follow_seen` keeps review and comment IDs, thread fingerprints, failing-check keys per head, conflicting heads, so restarts repeat nothing.

### Reviewing each new head

Every delivered head of a followed PR gets a factory-reviewer review, no captain call needed:
first delivery, adoption, fix-round push, rebase push.
Entering `following` queues `kernel.pr_review`, keyed by lane and head.
It submits report lane `<lane>-p<n>` at that head, pinned pack `review.pr` role else review role, counting against `-max-live`.
The task says if an earlier head was reviewed, so the skill can pick depth.

Findings reach the captain as a `report` item and enter the PR description's review log.

Review-only lanes review every head the PR moves to, even with `pr_review` off.
The log enters the description only for your own PR.
Each review becomes a draft GitHub review at its head, held for your OK by default ([drafts](checks-and-review.md#drafts)).

Skipped, with a `pr_review_skipped` audit row, when:

- repo turned it off (`ak checks -pr-review off`, on by default)
- lane no longer follows, or PR merged or closed
- head is no longer the delivered head
- a report lane already covers that head
- no pack with factory-reviewer pinned. No review starts without it.

Normal lanes: the event key is permanent, a skipped head is never auto-reviewed later.
Review-only keys include when the head was seen, so a head moved back to is reviewed again.
`unreviewed_head` still shows skipped heads for manual review.
A newer head, or the followed lane ending, closes the kernel's unfinished older-head reviews with no verdict.
A captain's own review is never closed this way.

### Review state of a followed PR

Heads move, so each tick the kernel checks from stored state whether review covers the current head.
It looks at `following` lanes, `follow`-parked lanes, and lanes parked on a question mid-round.
Reviewed means a finished report lane on the PR started at that head.

- `unreviewed_head`: "PR N head abc1234 has no review (last review at def5678)".
  Raised after two reads show the head, so a mid-round push raises nothing.
  A queued or running review of it holds it back. Clears on review finish, merge or close.
- `review_unacted`: "review of PR N at abc1234 finished (lane lXXXXXX); act or re-review".
  No typed verdict instead reads "PR N: review ran, no verdict recorded for abc1234 (lane lXXXXXX: "reason")".
  Shows while that review is `done` and nothing newer runs. Cleaning up the review lane marks it handled.

The kernel acts on neither item and never merges.

### Merged-tree check after a base move

A clean review and green CI cover the PR on the base the review saw.
When the base moves, the kernel checks the PR against the new tip itself.
Candidates: open head, green CI, clean typed verdict (`approve`, no `blocking`, `should_fix` or `ask_user`).

Review-only lanes never qualify: the PR may be a fork's code, and this runs that code.
Every 3 minutes candidate bases are fetched.
On a tip that isn't the verdict's `base_sha`, with no finished check for that head and tip, the kernel:

1. waits for the launch gate, records `running` in `merged_checks` with head and new base SHA
2. waits for a check slot (`-max-checks`), the lane-check cap, no new pool
3. `git merge-tree` merges head onto tip, checks out `runs/<lane>/merged/tree`, lane worktree untouched
4. runs repo checks there. Go module with `go vet` and `go test ./...`: vet as is, tests only on touched packages (all if `go.mod`, `go.sum` or `go.work` changed). Other repos: whole checks
5. stores `passed`, `failed`, `conflict` or `error`, log under `runs/<lane>/merged/`, removes the worktree

An unmergeable head is `conflict` with the files named. Nothing runs.
One check per lane at a time. Mid-check merges fold into the next.
It stops only on new head, merge, close or unfollow, stored `error` with the reason.
`error` isn't retried on the same tip. A supervisor stopping mid-check leaves `running`, rerun by the next.
`ak show` and `show_lane` print the latest, e.g. `merged-tree check passed: head abc1234 merged onto main at def5678; checks passed in 812s; log ...`.

Bearings carries it as `pr.merged_check`. Evidence for the captain's merge rule. Still no merge.

## Steering a worker

`steer_lane` and `ak steer` store a row. Nothing is pasted into the terminal.
One typed line tells the worker to call `read_messages`, which returns the text and marks it read.
Unread: retried every 2 minutes, 3 times, then shown unread in `ak status`.

A non-running lane gets it in the next brief. Done and closed lanes refuse.
A message to a `following` or PR-parked lane starts a fix round outside the round limit.
Back in `following` after a round, messages the round didn't carry start a steer round at once.

That covers messages sent while verifying, or rung but unread.

## The board

Workers use the kernel's private tmux server (`tmux -L ak-<hash of AK_HOME>`).
Board (`ak board on`, `set_board`): opt-in session `ak` on your server, one read-only window per live worker.
Takeover: attach command from `ak show`. A goroutine does tmux calls, so lanes never wait.
It runs on change and once a minute. Tmux calls cap at 5 seconds. `ak board` shows the latest failure.

Care on your server:

- Only its own `ak` session (marked `@ak-board`) and panes carrying its `AK_BOARD=...` mark.
  The mark is checked in the same tmux command that acts. A replacement session or pane gets nothing.
- Never starts your server (every call passes `tmux -N`). Waits if none runs.
- Off removes its windows. A failed removal, or no supervisor, is owed and retried.

With hc, the tmux board does nothing and `ak board` says why.

`AK_BOARD_SOCKET` points it at another server, for tests.

### On Herdr

`ak board on -target herdr`, or `AK_BOARD_TARGET=herdr`. One target at a time.
One viewer terminal per live worker in your hc core (the `default` session), never the kernel's private core.
Viewers start with `hc run --bg ... --name ak-<lane>` and attach:

`tmux attach -f read-only` for tmux runs, `hc attach --history 10000` for hc runs.
Both resize the worker to the pane.
hc has no resizing read-only attach, so hc viewers are writable: tab keys reach the worker.

Labels `herdr.space=agent-kernel`, `herdr.tab=<lane>-<short title>`, `ak.home`, `ak.view`, `ak.run`, `ak.viewv`: tabs in one space.
Older viewers are replaced. Only hc-run viewers scroll (`AK_BOARD_HISTORY`, default 10000).
Scrollable workers need `AK_SESSION_BACKEND=hc`.
Unlabelled terminals are never touched. Labels are re-read before a kill.
Your core must answer before hc calls, since hc starts a core on contact. Hc viewers need the kernel core up too.

`AK_BOARD_HC_SOCKET` selects another core. Tests use a fake `hc` (`internal/hcfake`).

## Git guards in lane worktrees

Every kernel `git` call disables fsmonitor, hooks, submodule recursion and auto maintenance (`safeFlags`, `internal/devlane/git.go`).
Filters and merge drivers pass through, except git-lfs's own (`configOff`, same file).
Relative and empty `PATH` entries are dropped. Lane worktrees pin `lfs.url` to a dead endpoint.
Before each call, `.git`, `gitdir` and `commondir` must point where they should.
`config.worktree` may set only sparse-checkout keys (`Worktree.check`, `internal/devlane/worktree.go`).

Otherwise checks, delivery and cleanup fail: `the worktree's git pointers changed`.

## The ak.sock broker

`ak mcp`, `ak hook` and `ak worker` run in the worker's tree and never open `ak.db`.
The supervisor serves each run on `ak.sock` in the run dir (`internal/worker/broker.go`). They relay to it.
A socket answers only its run's token. The supervisor does the writes.
Each tick keeps a socket per unended run, so a restarted supervisor serves inherited runs.
With no supervisor, worker calls retry 30 seconds, then fail.

## Process containment

Each run and check: own Linux user namespace, process cap, namespace killed at end.
A runaway can't load the host.
It is not a sandbox: files, credentials and network stay reachable ([safety](safety.md)).
Linux only, task count only, off at `AK_PROC_CAP=0`.

Workers start under `ak contain -cap N -reason <run dir>/proc-cap --`. Checks start in their own namespace from the supervisor.
Cap: `AK_PROC_CAP`, default 4096, counted as cgroup `pids.max` counts. The whole run is killed at the cap.
`RLIMIT_NPROC` at twice the cap is the backstop (Linux 5.14 counts it per user namespace).
A capped check fails: `check ... hit the process cap of N`.

A capped worker fails its lane with no relaunch.
A cgroup per run would be natural, but container `/sys/fs/cgroup` is often read-only.
Work handed to an outside daemon escapes (`hc run`, an existing tmux server, `docker run`).
CPU, memory and disk are not capped.

No unprivileged user namespaces: `ak doctor`, `check_setup` and `ensure_setup` warn under `containment`, lanes run uncapped.

## How workers get their login

Launch scripts unset harness pass-list names, since tmux and hc keep their starter's environment.
Login arrives via run-dir FIFO (`env.pipe`, 0600), written when the session opens it.
No file, `ak.db`, audit or log holds values. Names only are logged.
Limits: workers read their own login. Supervisor-started servers keep its environment while running.

Git repository variables (`git rev-parse --local-env-vars`: `GIT_DIR`, `GIT_CONFIG_COUNT`, `GIT_CONFIG_PARAMETERS`) never reach kernel `git`, `gh` or workers.
`AK_PASS_ENV` can't restore them. Environment git config is dropped. Use a git config file.
The Copilot check runs `copilot -p --model ak-login-probe` from a scratch home under `$AK_HOME/worker-home`, seeded like a [skills pin](skills.md).

Copilot checks login before `--model`: bad login fails, good ends `Model "ak-login-probe" is not available`.
Good answers cache 1 hour, no answer 2 minutes, unless login variables or stored login change.
Refusals aren't cached, so a fix counts at next launch.

Stopping mid-check launches nothing more and leaves the lane queued.

## The supervisor fingerprint

At start: `$AK_HOME/supervisor-fingerprint.json`.
Resolved `ak`, build VCS revision, binary hash for dirty builds or plugin `ak.stamp` hash with no revision, and lifetime settings.
Settings: backend, `AK_HARNESS`, `AK_ALLOW_UNVERIFIED`, `AK_CLAUDE`, `AK_COPILOT`, `AK_AGY`, `AK_MUSE`, `AK_GH`, `AK_PASS_ENV` names, `AK_MAX_LIVE`, `AK_MAX_CHECKS`, `AK_GO_P`, `AK_LAUNCH_*`, model, effort, review vars, `GH_CONFIG_DIR` and `AK_NOTIFY_CMD` hashes. No secrets.

`check_setup`, `ak doctor` and `ensure_setup` compare it with a supervisor started now, from the `ak` `ensure_setup` would start and the caller's environment.
Flag-sourced settings are skipped: a restart passes the flag again.
No version stamp: replaced if Linux shows the binary deleted or moved, else unknown.
Not compared: `-interval` and other flag-only settings, `claude`/`gh`/`tmux` on `PATH`, `CLAUDE_CONFIG_DIR`, `AK_HC*`, `AK_BOARD_SOCKET`.
`ak doctor -json` reports `out_of_date` and `reasons` under `supervisor`.

`ak supervise -restart` removes the old fingerprint before switching.

## The status line command

`ak statusline` takes the mode from Claude Code's input (`agent_type`, else `agent.name`).
`ak statusline copilot` omits the mode, prints the workspace alone. Copilot input names no agent.
Workspace: the session captain MCP server's binding, else `AK_WORKSPACE`, else the workspace holding the project dir (`workspace.project_dir`, else `cwd`).

Unbound counts every workspace.
Read-only `ak.db` (SQLite may add `-shm`/`-wal`). Never creates `AK_HOME`, upgrades, calls `gh`, or starts a supervisor.
Reads over half a second are abandoned. In a worker, prints nothing.

The mode banner is the SessionStart hook's `systemMessage` from `agent_type`, set only with `--agent`.

## The captain session

Harness and session id come from the captain MCP server's environment, never tool input.
Copilot: `COPILOT_AGENT_SESSION_ID`, `COPILOT_SESSION_CWD`. Claude Code: `CLAUDE_CODE_SESSION_ID`.
The 20 latest sessions are kept in `captain_sessions`, last-seen written at most every 30 seconds.
New attention items also go out as MCP log messages, only to clients with a log level set, no worker text.

### Dashboard actions as news

`supervisor.FeedIn`: `AttentionIn` items plus a `dash_action` per handled `dash`-source event from 24 hours.
Lane commands are already such events.
Memory actions change the note in the page's transaction, so they also write a born-done `dash.memory` event no supervisor claims.
Item workspace: its lane's (redrive and mark_sent use the target event's lane), a workspace note's, or none.

`needs_attention`, wait results and mark-moving catch-ups call `supervisor.MarkShown`.
It sets `dash_news_shown:<event id>` per action shown, dropping it from the feed.
Per-action keys, not a high-water mark: actions finish out of order.
Catch-up marks only actions its brief listed as handled.
Keys older than the 24-hour feed window are cleared.

Dashboard, bearings and status line read `AttentionFrom` or `AttentionIn`. News never counts there.

## What's built and what isn't

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/architecture/status-dark.svg">
  <img alt="Status. Built: dashboard, workspaces, containment, memory, review and judge lanes, PR following, notifier. Partly built: scheduler and event sources. Not built: sandbox, Codex and OpenCode workers, and more." src="images/architecture/status-light.svg">
</picture>

- No RFC manager session, and none coming. Your chat does that job.
- [Workspaces](workspaces.md): one GitHub account, defaults, captain, notes.
  Future: saved artifacts, run dirs under the workspace root, archive, move, remove.
- Scheduler: per-run liveness timers, judge deadlines, [schedules](usage.md#schedules).
  A due slot opens its lane, or skips while the last lane is open.
  The forge poller keeps its own schedule, is the only outside reader, on by default via [following a PR](#following-a-pr).
- Outbox carries only `AK_NOTIFY_CMD` notes, no pacing. No credential proxy ([safety](safety.md)).
- Gated merge is not built. Grants, evaluator and merge card exist. The kernel does not merge.

## Apps

The kernel runs and tracks workers. An app decides the work and the result's fate.
Development is compiled in as `internal/devlane`, reached through the `internal/app` interface, not separate yet.
Daily feeds are planned, not built.

## Compared with other tools

| Compared with | agent-kernel adds |
|---|---|
| firstmate | A Go supervisor, not a model session. Its watcher is free while waiting, each wake a model turn ([cost](#supervision-cost)). One binary, one SQLite file, driven from your chat. Both follow enrolled PRs. agent-kernel also posts and resolves thread replies after a verified push. |
| plain Claude Code | Background sessions stop unless a supervisor reconnects within about a minute. Here workers run with no supervisor up and are adopted ([liveness](#liveness)). Lane per task in SQLite, idle nudges, kernel-run tests and lint before the PR, review iteration by [following the PR](#following-a-pr). |
| Copilot CLI | Subagents and local sessions stop on quit. `/delegate` uses GitHub's cloud agent. Lanes keep going after you quit, work stays local, checks run before the PR. |
| Infinitary | Desktop and mobile app, model first mate on your machines. Here: your chat, localhost [dashboard](dashboard.md) that fits a phone, `ak status`, [board](#the-board), no remote workers. Code supervisor, queryable SQLite state. |
| super-board | GitHub Projects board, can merge through a gate. Here state is local, gates run locally, gated merge is not built, nothing merges on its own. Your assistant can merge while you're away ([away preset](attention.md#away-presets)). |
| Cloud agents (Copilot coding agent, Codex, Devin, Cursor) | Hosted sandbox, opens a PR. Here your machine, tools and checks, no hosted service, and no sandbox yet ([safety](safety.md)). |

Where it's weaker:

- Rules first: uncovered cases go to you, where firstmate's model would decide.
  Exception: a repo with the [judge](checks-and-review.md#the-judge) on ([#187](https://github.com/venkatsowrirajan/agent-kernel/issues/187)).
- Harness gaps: `agy` and `muse` can't pick model or effort. Claude Code and Copilot CLI can.
  `agy` has run only against a fake.
  `muse` is a bridge: no skills pack, resume or interrupt, so no review yet.
  Neither runs a judge. Codex and OpenCode workers aren't built.
- No credential boundary yet ([safety](safety.md)).

### Supervision cost

firstmate's supervisor is a model session: each supervision event costs a turn.
agent-kernel's is Go code, with no model calls unless a repo enables judge model tiers.
One firstmate fleet, 18 days (2026-11-12 to 2026-11-30), at Anthropic API prices:
4,284 supervision turns, $575, about $5.75 per merged PR (100), about 15% of the fleet's $3,745.

Workers, review and your chat cost the rest, on agent-kernel too.
`TestSupervisionSendsNoPrompt` (`cmd/ak/e2e_test.go`) checks the kernel sends no prompt of its own.

`scripts/supervision-cost` reproduces the measurement from transcripts.

## What's in AK_HOME

- `ak.db`: lanes, events, memory notes, repo registry.
- Locks and logs: `leader.lock`, `supervise-start.lock`, `supervise.log`, `supervisor-fingerprint.json`.
- Work: `repos/<name>` (`add_repo` clones), `worktrees/<lane>`, `tmp/` (scratch, unless socket paths would be too long).
- Runs: `runs/<lane>/<n>`: launch script, settings, MCP config, prompt, `checks.log`, `checks-base.log`, `pr/`, live `ak.sock`.
- Workers and skills: `worker-home/`, `skills/` (pinned pack checkouts).
- Workspaces and login: `workspaces/<name>`, `worker-login.json`, `harness-version.json`, `session-context/`.
- Dashboard and board: `dash/`, `dash.pid`, `dash.log`, `dash-start.lock`, `herdr/`.
- Restart and plugin: `restart-note`, plugin `bin/`.

## Code map

[Primitives](#primitives) names the main packages. The rest:

| package | what it does |
| --- | --- |
| `internal/lock` | leader lock |
| `internal/adapter/claude` | launch script, hook mapping, workspace trust, version check |
| `internal/adapter/agy` | the same for agy, plus busy and idle off its screen |
| `internal/adapter/copilot` | the same for Copilot CLI, hooks as a plugin from the run dir |
| `internal/adapter/muse` | muse via the Claude Code surface ([muse-cli](muse-cli.md)). Experimental: no resume, model, effort or skills pack |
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
| `cmd/ak` | the CLI |
| `plugins/agent-kernel` | Claude Code and Copilot CLI plugin: launcher, skills, hooks, captain agent |
