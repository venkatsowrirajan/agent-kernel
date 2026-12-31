# Why agent-kernel?

Vanilla Claude Code is one agent in one session, in the checkout you
opened, with you watching. agent-kernel is for the work that does not
fit that shape.

It does not replace Claude Code. You still ask in your chat. Each task
becomes a lane that runs in the background. You keep the calls that
matter: what merges, what gets deleted and what leaves your machine.

## Where one session starts to hurt

Claude Code is great for one task you're watching. It starts to hurt
past that.

| You've hit this | With agent-kernel |
|---|---|
| You have a second task, but the session is busy with the first. You open another terminal and track both in your head. | Each task is its own lane. You start many and check them all from one chat. Building agent-kernel itself, the kernel ran 1,254 lanes: 281 coding lanes and 973 report lanes. |
| By default, subagents share your checkout and your session. Two of them step on each other, and half-done work lands in your tree. | Every lane gets its own worktree and branch, so your checkout stays yours. The 281 coding lanes opened 273 PRs. |
| You come back and the agent stalled long ago. "Tests pass" never ran the tests. Review comments still sit on the PR. | The kernel nudges a stalled worker, runs your checks itself and carries review comments and red CI back to the worker. It ran the checks after 992 worker runs, and 100 of those came back red. It started 706 fix rounds on open PRs and 552 fresh review lanes. |
| You close the session and the work stops until you resume it. | State lives in the kernel. Lanes keep running after your chat closes, and a new session picks up where you left off. |

The numbers are the kernel's own lanes on the agent-kernel repo, from
2026-12-23 to 2026-12-31.

## What the kernel adds

### Parallel lanes, each isolated

- Up to 20 lanes run at once by default (`AK_MAX_LIVE` in
  [configuration](configuration.md)).
- Each lane is a worker on its own branch in its own git worktree.
  Lanes don't share a working tree, so they don't step on each other,
  and your checkout stays clean.
- A worker's questions come back to your chat. The lane parks until you
  answer, and the other lanes keep running.

### Supervision in code, not in a model

The supervisor is plain Go code. Its state lives in one SQLite file,
`ak.db`. See [how it works](internals.md#events-and-the-supervisor).

So supervision is cheap:

- By default, supervision spends no model tokens. Waiting, polling and
  bookkeeping are code, so they cost nothing per hour.
- Worker and review sessions still cost what they cost. More lanes
  means more model use in parallel.

### Checks and review on the exact head

- The kernel runs the repo's checks itself, in the lane's worktree.
  It does not take the worker's word that tests passed. See
  [which checks run](checks-and-review.md#which-checks-run).
- With review on, a fresh worker reviews the change. It is told the
  task, your messages and the change, and nothing from the first
  worker's session. See
  [review by a fresh worker](checks-and-review.md#review-by-a-fresh-worker).
- Reviewers can rotate across models. A head counts as clean only when
  the last two distinct models find nothing blocking on that exact
  commit. See [reviewer rotation](checks-and-review.md#reviewer-rotation).

Review before delivery is off unless you turn it on, since each round
costs a second session. Once a PR is open, a fresh reviewer reviews
each new head by default. See
[reviewing each new head](internals.md#reviewing-each-new-head).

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

### Schedules and a scorecard

- [Schedules](usage.md#schedules) open a new lane at each slot, such as
  every weekday at 08:00, unless the last one is still open.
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

## Known gaps

- Workers are not sandboxed. They run as you, with your credentials,
  and Claude Code workers start with permissions skipped. Read
  [safety](safety.md#workers-run-as-you) before you install.
- There is no phone channel and no remote dashboard. The dashboard
  serves on localhost only. A notify command can send to your phone,
  but it cannot answer for you.
- The `muse` harness is experimental: no resume, interrupt or review
  yet. See [Meta Muse](muse-cli.md#limits).
- Gated merge is not built, and the kernel never merges. Under the
  `merge-approved` or `decide` away preset, your assistant may merge a
  PR whose exact head has a clean review and green CI, in a repo where
  you allowed merges. Each such merge is logged. See
  [what stays with you](safety.md#what-stays-with-you).

Start with the [quickstart](quickstart.md) if the shape fits. Stay in
vanilla Claude Code if it does not.

For firstmate, Copilot CLI and cloud agents, see
[compared with other tools](internals.md#compared-with-other-tools).
