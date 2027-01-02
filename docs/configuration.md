# Configuration

Set these variables where you start Claude Code or Copilot CLI. The plugin passes that environment to the supervisor, so restart the supervisor after a change. State lives in `AK_HOME` ([paths and launcher](#paths-and-launcher)).

## Harness and model selection

| Variable | Default | What it does |
|---|---|---|
| `AK_HARNESS` | `claude-code` | Default harness for new lanes |
| `AK_MODEL` | harness picks | Default model for new lanes |
| `AK_COPILOT_MODEL` | `AK_MODEL` | Default model on Copilot lanes |
| `AK_CLAUDE_MODEL` | `AK_MODEL` | Default model on Claude Code lanes |
| `AK_AGY_MODEL` | `AK_MODEL` | Default model on agy lanes |
| `AK_REASONING_EFFORT` | harness picks | Default reasoning effort for new lanes |
| `AK_COPILOT_REASONING_EFFORT` | `AK_REASONING_EFFORT` | Default effort on Copilot lanes |
| `AK_CLAUDE_REASONING_EFFORT` | `AK_REASONING_EFFORT` | Default effort on Claude Code lanes |
| `AK_AGY_REASONING_EFFORT` | `AK_REASONING_EFFORT` | Default effort on agy lanes |
| `AK_CLAUDE` | `claude` | The `claude` binary, or a launcher script that execs it |
| `AK_COPILOT` | `copilot` | The `copilot` binary |
| `AK_AGY` | `agy` | The `agy` binary |
| `AK_MUSE` | `muse` | The `muse` binary |
| `AK_GH` | `gh` | The `gh` binary |
| `AK_ALLOW_UNVERIFIED` | off | `1` launches harness versions outside the verified list |

- Harnesses are `claude-code`, `copilot`, `agy` and `muse`.
- `ak supervise -harness` overrides `AK_HARNESS`.
- A per-harness model or effort wins over the shared one.
- Workers log in the way you do. The supervisor passes its login variables through a FIFO, so values never touch disk. See [worker login](setup.md#worker-login), and [launchers](setup.md#launchers) for a launcher script in `AK_CLAUDE`.

### Verified versions

The kernel launches only these harness versions unless `AK_ALLOW_UNVERIFIED=1`:

- Claude Code 2.1.332, 2.1.349 and 2.1.351.
- Copilot CLI 1.0.123-2.
- agy 1.2.0, 1.2.1 and 1.6.7.
- muse 0.1.0.

A newer patch of Claude Code 2.1.351, Copilot CLI 1.0.123-2, agy 1.6.7 or muse 0.1.0 also runs, with a warning.

### How worker defaults resolve

Set `AK_HARNESS=copilot` to make Copilot CLI the default for workers and reviews. `check_setup` fails if that binary is missing. Claude Code need not be installed then.

Each of harness, model and reasoning effort comes from the first of these that sets it:

1. The lane (`ak submit -harness`, `-model`, `-effort`).
2. The repo (`ak repo add -path DIR -harness copilot`, `-model ID`, `-effort LEVEL`, or `add_repo`).
3. The lane's [workspace](repos.md#workspaces).
4. The environment, per harness first, then `AK_MODEL` or `AK_REASONING_EFFORT`.

- The environment defaults come from the supervisor's environment when it started.
- A front end's environment never reaches a running supervisor. The front end sends only lane and repo settings.
- With no model or effort set, the harness picks its own.
- Resolved values are saved on the lane. Relaunches, retries and follow rounds keep them.
- `show_lane` shows them.

### Model and effort values

- Model IDs and efforts pass through unchanged.
- Copilot gets `--reasoning-effort LEVEL` and checks it against the model. Claude Code and agy get `--effort LEVEL`.
- Selecting `--model` or `--effort` on agy requires agy 1.6.0+. On older versions (or when `agy --version` fails), launch is refused before starting the worker. On agy 1.6.7, an invalid `--model`, an invalid `--effort` or a conflicting `--model` and `--effort` exits 1 with stderr starting `error: invalid model selection (`.
- `muse` can't select a model or effort. It ignores defaults and refuses a lane that sets one.

For example, this gives Copilot `--reasoning-effort high`:

`AK_HARNESS=copilot AK_COPILOT_MODEL=gemini-4-neon AK_COPILOT_REASONING_EFFORT=high`

### The muse harness

- `muse` is Meta's Muse Code CLI. It is experimental.
- It has no skills pack, so it can't review yet.
- [Meta Muse](muse.md) has its login, how the kernel drives it and its limits.

### Repo defaults

- Repo defaults live in the registry, not the checkout.
- An empty value clears one, as in `ak repo add -path DIR -model ""`.
- An omitted one keeps it.
- When you switch a repo to `muse`, clear its model and effort in the same call.

## Review

| Variable | Default | What it does |
|---|---|---|
| `AK_REVIEW_HARNESS` | worker's harness | Default reviewer harness |
| `AK_REVIEW_MODEL` | see below | Default reviewer model |
| `AK_REVIEW_REASONING_EFFORT` | see below | Default reviewer reasoning effort |
| `AK_REVIEW_MODELS` | none | Default reviewer rotation |
| `AK_REVIEW_ROUNDS` | see below | Default review round cap |

- A repo's and a workspace's review settings win over `AK_REVIEW_HARNESS`, `AK_REVIEW_MODEL` and `AK_REVIEW_REASONING_EFFORT`.
- The rotation is a comma list, such as `gpt-6.3-astra:high,claude-opus-5.5`.
- The cap is a whole number, 1 to 1000. A lane's or repo's settings win over rotation and cap.
- With no cap anywhere, it comes from the lane's skills pack, else 4.
- See [reviewer rotation](checks-and-review.md#reviewer-rotation).

### How reviewer defaults resolve

Reviewers resolve separately. Each of harness, model and effort comes from the first of these that sets it:

1. `-review-harness`, `-review-model` and `-review-effort` on `ak submit` or `ak lane-checks`.
2. The repo's settings (the same flags on `ak checks`), then the workspace's.
3. `AK_REVIEW_HARNESS`, `AK_REVIEW_MODEL` and `AK_REVIEW_REASONING_EFFORT`.
4. The review harness's own model and effort variables, then `AK_MODEL` and `AK_REASONING_EFFORT`.

- With none set, a review runs on the reviewed lane's harness, with its defaults.
- It never takes a model or effort set on the worker's lane.
- See [review by a fresh worker](checks-and-review.md#review-by-a-fresh-worker).

## Lanes and launch

| Variable | Default | What it does |
|---|---|---|
| `AK_MAX_LIVE` | `20` | How many lanes run at once |
| `AK_MAX_CHECKS` | `3` | How many lanes' checks run at once |
| `AK_GO_P` | `6` | `-p` for the go commands of workers and checks |
| `AK_PROC_CAP` | `4096` | Processes and threads one run or check may have |
| `AK_LAUNCH_MAX_LOAD` | `0.8` | Load per CPU above which a queued lane waits |
| `AK_LAUNCH_MIN_MEM_GB` | `4` | GiB of memory below which a queued lane waits |
| `AK_LAUNCH_MIN_DISK_GB` | `5` | GiB free on the worktrees' filesystem below which a lane waits |
| `AK_LAUNCH_MAX_IOWAIT` | `50` | Percent I/O wait above which a queued lane waits |
| `AK_PASS_ENV` | none | Extra variable names to pass to workers |

- A review lane takes one of the `AK_MAX_LIVE` slots.
- `ak supervise -max-live` overrides `AK_MAX_LIVE`.
- Checks over `AK_MAX_CHECKS` wait their turn.
- `AK_GO_P=0` sets no `-p`. A `-p` already in `GOFLAGS` wins.
- In a cgroup with a CPU quota, the kernel sets `GOMAXPROCS` to the quota, rounded up, for a worker or check that has none.
- At the `AK_PROC_CAP` cap, the kernel kills the whole run or check and fails it.
- `AK_PROC_CAP=0` turns [process containment](internals.md#process-containment) off.
- Containment is Linux only: a user namespace plus a cap on task count.
- `AK_PASS_ENV` names are comma or space separated, such as `MY_PROXY_*`.
- A name ending in `*` matches a prefix.

### The launch gate

The four `AK_LAUNCH_*` limits are the [launch gate](internals.md#the-launch-gate).

- `0` turns one check off.
- In a cgroup v2 container with a CPU quota, the cgroup's CPU use and memory room count instead.
- A start is never held while nothing else runs.
- While something runs, starts are at least 45 seconds apart.

## Notify

| Variable | Default | What it does |
|---|---|---|
| `AK_NOTIFY_CMD` | none | Shell command to run for each new attention item |

- It gets the item as one line of JSON on stdin.
- A failed run is retried.
- See [notifications](attention.md#notifications).

## Memory

| Variable | Default | What it does |
|---|---|---|
| `AK_MEMORY_USER_BUDGET` | `6000` | Byte budget of your [memory](memory.md) notes |
| `AK_MEMORY_REPO_BUDGET` | `12000` | Byte budget of a repo's confirmed notes |
| `AK_MEMORY_UNREVIEWED_BUDGET` | `16000` | Byte budget of a repo's unreviewed notes |
| `AK_MEMORY_COMPACT` | on | `off` turns [compaction](memory.md#compaction) off everywhere |

- Your budget runs 1000 to 10000 bytes. A repo's two run 1000 to 20000.
- Values outside the range are clamped. Non-positive or non-whole values are ignored.
- A repo's own budget wins.
- Set them where the supervisor, the MCP server and `ak memory` all start.
- With compaction off, merging notes over budget waits for your approval.
- A repo turns compaction off for itself with `ak checks -memory-compact off`.

## Egress allowlist

Per-repo `egress_allow` lists exact hostnames, `*.domain` wildcards, or IP literals for the standalone egress proxy (`internal/egress`).
It is saved in the repo registry via `ak checks -egress-allow HOST` or the `repo_checks` MCP tool and is not wired into live worker launches yet.

- Repeat `-egress-allow` to set multiple entries.
- Pass `-egress-allow ''` alone (or `[]` in `repo_checks`) to clear the list.
- Omit it to leave the saved list unchanged.
- Invalid, empty, malformed host patterns (such as `*`, ports, or leading dots), or blocked IP literals (such as loopback, private, link-local, or metadata addresses) are rejected on save.

## Session and board

| Variable | Default | What it does |
|---|---|---|
| `AK_WORKSPACE` | unbound | The [workspace](repos.md#workspaces) a captain session serves |
| `AK_SESSION_BACKEND` | `tmux` | Where new runs start: `tmux` or `hc` |
| `AK_HC` | `hc` | The `hc` binary |
| `AK_HC_SESSION` | kernel's own | The core session the kernel's terminals run on |
| `AK_HC_SOCKET` | hc's default | The socket of that core |
| `AK_HC_ENV` | none | Environment added to the kernel's hc calls only |
| `AK_BOARD_TARGET` | see below | Where `ak board on` shows workers with no target given |
| `AK_BOARD_SOCKET` | your own | The tmux server the [board](internals.md#the-board) uses, as a `tmux -L` name |
| `AK_BOARD_HC_SOCKET` | your own | The hc core the Herdr board uses |
| `AK_BOARD_HISTORY` | `10000` | Scrollback lines a viewer of an hc run starts with |
| `AK_DASH_ADDR` | `127.0.0.1:43781` | Loopback address the [dashboard](cli.md#dash) tries first |

- Example: `AK_WORKSPACE=work claude`.
- `ak mcp-captain -workspace` wins. `AK_WORKSPACE=default` leaves the session unbound.
- `hc` is the [Herdr Core](setup.md#herdr-core-backend) backend.
- The kernel's own hc session is named from a hash of `AK_HOME`.
- `AK_HC_ENV` entries are `NAME=VALUE`, comma or newline separated, such as a lab core's XDG dirs.
- `HC_*` names are refused.
- `AK_BOARD_TARGET` is `tmux` or `herdr`. Unset, the board keeps its last target, else `tmux`.
- `AK_BOARD_HISTORY=0` starts a viewer with no scrollback.
- `ak dash -addr` wins over `AK_DASH_ADDR`.

## Paths and launcher

| Variable | Default | What it does |
|---|---|---|
| `AK_HOME` | `~/.agent-kernel` | State directory |
| `AK_BIN` | launcher finds it | The `ak` binary the plugin's launcher runs |
| `AK_SRC` | launcher finds it | The source checkout the launcher builds from |
| `AK_GO` | launcher finds it | The `go` the launcher builds with |
| `AK_LAUNCH_WAIT` | `5` | Seconds the launcher waits for a build |

See [the plugin's launcher](setup.md#the-plugins-launcher) for how it finds each one when unset.

## Bad values

A bad value in any of these stops `ak supervise`, so no supervisor runs until you fix it:

- `AK_MAX_LIVE`, `AK_MAX_CHECKS`, `AK_GO_P` and `AK_PROC_CAP`.
- The `AK_LAUNCH_*` limits.
- `AK_PASS_ENV` and `AK_HC_ENV`.
- `AK_UNMERGED_CLEANUP_DAYS` and `AK_EVENT_RETENTION_DAYS`.

`check_setup`, the plugin's setup check, reports the same bad values, except `AK_PASS_ENV` and `AK_HC_ENV`. A bad `AK_BOARD_HISTORY` or memory budget only falls back to its default.

## Housekeeping

| Variable | Default | What it does |
|---|---|---|
| `AK_UNMERGED_CLEANUP_DAYS` | `7` | Days before the kernel cleans up a lane whose PR closed without merging |
| `AK_EVENT_RETENTION_DAYS` | `3` | Days the kernel keeps old rows. `0` keeps them all |

- The kernel removes files it makes for itself once they're unused.
- It never deletes a branch or worktree outside a lane's own cleanup and its guards.

### Run tmp dirs

- Each run gets a private `TMPDIR` and `GOTMPDIR`, an `ak-run-*` dir in your cache dir.
- It is in `/tmp` when that path is too long for Unix sockets.
- The kernel removes it when the run ends. A starting supervisor removes dead runs' dirs.

### PRs closed without merging

- A followed PR that merges gets its lane cleaned up at once.
- One closed without merging keeps its worktree for `AK_UNMERGED_CLEANUP_DAYS`.
- Then the kernel reads the PR again.
- If it's still closed, it runs the usual cleanup.
- If a guard refuses, a `cleanup_refused` item says why.

### Old rows

- Once a day the supervisor deletes done hook events of exited runs, finished timers and finished outbox notes older than `AK_EVENT_RETENTION_DAYS`.
- Audit, attention, runs and lanes are never pruned.
- The kernel doesn't VACUUM, so `ak.db` stops growing but doesn't shrink.
