# Why agent-kernel?

Vanilla Claude Code is one agent in one session, in the checkout you
opened, with you watching. That is the right shape for a lot of work.
agent-kernel is for the work that does not fit that shape.

It does not replace Claude Code. You still ask in your chat. Each task
becomes a lane that runs in the background. You keep the calls that
matter: what merges, what gets deleted and what leaves your machine.

## The problem with one session

- One session does one task at a time. A second task waits, or you open
  a second terminal and track both yourself.
- Subagents share your checkout and your session. Two of them editing
  at once can step on each other, and their work lands in your tree.
- You are the supervisor. You notice when the agent stalls, check that
  tests really ran, and carry review comments back to it.
- The state lives in the transcript. Close the chat and the plan, the
  progress and the open questions go with it.

None of this hurts on a short task. It adds up across many tasks and
PRs that need follow-up after you have moved on.

## What the kernel adds

### Parallel lanes, each isolated

- Up to 20 lanes run at once by default (`AK_MAX_LIVE` in
  [configuration](configuration.md)).
- Each lane is a worker on its own branch in its own git worktree.
  Lanes cannot edit each other's trees, and your checkout stays clean.
- A worker's questions come back to your chat. The lane parks until you
  answer, and the other lanes keep running.

### Supervision in code, not in a model

The supervisor is plain Go code. Commands, worker reports, timers and
notification notes are rows in one SQLite file, `ak.db`. See
[how it works](internals.md#events-and-the-supervisor).

That structure sets the cost shape:

- Supervision spends no model tokens. Waiting, polling and bookkeeping
  are code, so they cost nothing per hour.
- Worker and review sessions still cost what they cost. More lanes
  means more model use in parallel.
- The optional [judge](checks-and-review.md#the-judge) is the one place
  a model settles a routine call. It sees only the ambiguous cases,
  and the kernel checks its verdict against hard rules before acting.

### Checks and review on the exact head

- The kernel runs the repo's checks itself, in the lane's worktree.
  It does not take the worker's word that tests passed. See
  [which checks run](checks-and-review.md#which-checks-run).
- With review on, a fresh worker reviews the change. It gets the task
  and the diff, and nothing from the first worker's session. See
  [review by a fresh worker](checks-and-review.md#review-by-a-fresh-worker).
- Reviewers can rotate across models. A head counts as clean only when
  the last two distinct models find nothing blocking on that exact
  commit. See [reviewer rotation](checks-and-review.md#reviewer-rotation).

Review is off unless you ask for it. Each round costs a second session.

### PR following

A dev lane ends in a PR by default. The kernel then follows it. Review
comments, red CI and conflicts go back to the same worker, for up to 5
fix rounds by default. See [following a PR](internals.md#following-a-pr).

### One queue for what needs you

- Questions, failures and PRs ready to merge land in one ordered
  [attention queue](attention.md#what-needs-you), in chat and on the
  [dashboard](usage.md#dashboard).
- [Away presets](attention.md#away-presets) say what your assistant may
  do while you are gone. Everything else waits for your return.
- An [attention budget](attention.md#attention-budget) can cap open PRs
  or the oldest wait. At a cap, new tasks wait instead of piling up.

### Work that outlives the chat

Lanes keep running after your chat closes. If the supervisor stops,
the next one adopts the live workers, timers included. See
[liveness](internals.md#liveness).

- [Schedules](usage.md#schedules) open a new lane at each slot, such as
  every weekday at 08:00.
- The [scorecard](skills.md#scorecard) groups lanes by skills pack
  version, so a pack change is judged on results, not feel.

## When vanilla Claude Code is enough

Skip the kernel when the task fits one session:

- A quick fix or question in the checkout you already have open.
- Interactive debugging, where you want to steer each step and read
  each result as it lands.
- Work that needs a login prompt, an MCP tool or a credential that
  only your interactive session has.
- One task with no PR to follow and nothing else waiting behind it.

The kernel earns its setup when tasks queue up or run long.

## Honest gaps

- Workers are not sandboxed. They run as you, with your credentials,
  and Claude Code workers start with permissions skipped. Read
  [safety](safety.md#workers-run-as-you) before you install.
- There is no phone channel and no remote dashboard. The dashboard
  serves on localhost only. A notify command can send to your phone,
  but it cannot answer for you.
- The `muse` harness is experimental and bridge-based. Work crosses
  through files to a Muse agent, with no resume, no interrupt and no
  review lanes yet. See [Meta Muse](muse-cli.md#limits).
- Gated merge is not built. The kernel never merges. Under an away
  preset, your assistant may merge a clean, green PR you pre-approved.
  Each such merge is logged. See
  [what stays with you](safety.md#what-stays-with-you).

Start with the [quickstart](quickstart.md) if the shape fits. Stay in
vanilla Claude Code if it does not.
