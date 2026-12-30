# Configuration

State lives in `AK_HOME` (default `~/.agent-kernel`). With the plugin, the supervisor gets your assistant's environment, so set these where you start Claude Code or Copilot CLI, and restart the supervisor after a change. A bad value in `AK_MAX_LIVE`, `AK_MAX_CHECKS`, `AK_GO_P`, `AK_PROC_CAP`, the `AK_LAUNCH_*` limits, `AK_UNMERGED_CLEANUP_DAYS` or `AK_EVENT_RETENTION_DAYS` fails `check_setup` and `ak supervise`, so the plugin starts no supervisor until you fix it. A bad `AK_BOARD_HISTORY` or memory budget only falls back to its default.

| Variable | What it does |
|---|---|
| `AK_HOME` | state directory |
| `AK_ALLOW_UNVERIFIED` | `1` launches Claude Code versions other than 2.1.332, 2.1.349 and 2.1.351, agy versions other than 1.2.0 and 1.2.1, Copilot CLI versions other than 1.0.123-2, and muse-cli versions other than 0.1.0 (the `muse` harness is experimental). A newer patch of Claude Code 2.1.351 or Copilot CLI 1.0.123-2 runs without it, with a warning |
| `AK_CLAUDE` | the `claude` binary, or a launcher script that execs it ([worker login](worker-login.md)) |
| `AK_COPILOT`, `AK_AGY`, `AK_MUSE`, `AK_GH` | the `copilot`, `agy`, `muse-cli` and `gh` binaries |
| `AK_HARNESS` | default harness for new lanes: `claude-code` (the default), `copilot`, `agy` or `muse`. `ak supervise -harness` overrides it |
| `AK_MODEL`, `AK_COPILOT_MODEL`, `AK_CLAUDE_MODEL` | default model for new worker and review lanes. The per-harness one wins over `AK_MODEL` |
| `AK_REASONING_EFFORT`, `AK_COPILOT_REASONING_EFFORT`, `AK_CLAUDE_REASONING_EFFORT` | default reasoning effort, the same way |
| `AK_REVIEW_HARNESS`, `AK_REVIEW_MODEL`, `AK_REVIEW_REASONING_EFFORT` | review defaults, below a repo's and a workspace's review settings |
| `AK_REVIEW_MODELS`, `AK_REVIEW_ROUNDS` | default reviewer rotation (a comma list such as `gpt-6.3-astra:high,claude-opus-5.5`) and review round cap, below a repo's settings and above the cap in the lane's skills pack ([reviewer rotation](checks-and-review.md#reviewer-rotation)) |
| `AK_PASS_ENV` | extra variable names to pass to workers, comma separated. A name ending in `*` matches a prefix |
| `AK_NOTIFY_CMD` | a command to run for each new attention item, retried when it fails ([notifications](attention.md#notifications)) |
| `AK_MAX_LIVE` | how many lanes run at once, default 20. A review lane takes one. `ak supervise -max-live` overrides it |
| `AK_MAX_CHECKS` | how many lanes' checks run at once, default 3. The rest wait their turn |
| `AK_GO_P` | `-p` for the go commands of workers and checks, default 6, 0 for none. A `-p` already in the worker's `GOFLAGS` wins. In a cgroup with a CPU quota, a worker with no `GOMAXPROCS` also gets the quota |
| `AK_PROC_CAP` | how many processes and threads one run or check may have, default 4096. At the cap the kernel kills the whole run and fails it. 0 turns [process containment](internals.md#process-containment) off |
| `AK_LAUNCH_MAX_LOAD`, `AK_LAUNCH_MIN_MEM_GB`, `AK_LAUNCH_MIN_DISK_GB`, `AK_LAUNCH_MAX_IOWAIT` | the [launch gate](internals.md#the-launch-gate). A queued lane waits while the load is above 0.8 per CPU, memory is below 4 GiB, the worktrees' filesystem has under 5 GiB free, or I/O wait is over 50%. In a cgroup v2 container with a CPU quota, the cgroup's own CPU use and memory room count instead. 0 turns a check off |
| `AK_MEMORY_USER_BUDGET`, `AK_MEMORY_REPO_BUDGET`, `AK_MEMORY_UNREVIEWED_BUDGET` | byte budgets of [memory](memory.md) notes: yours (default 6000), a repo's confirmed ones (12000) and a repo's unreviewed ones (16000). A value outside 1000 to 10000 (yours) or 1000 to 20000 (a repo's) is clamped to the nearest bound, and one that isn't a whole number is ignored. A repo's own budget wins. Set them where the supervisor, the MCP server and `ak memory` all start |
| `AK_MEMORY_COMPACT` | `off` turns [compaction](memory.md#compaction) off everywhere, so merging notes over budget waits for your approval. A repo turns it off for itself with `ak checks -memory-compact off`. On by default |
| `AK_WORKSPACE` | the [workspace](workspaces.md) a captain session serves, as in `AK_WORKSPACE=work claude --agent agent-kernel:captain`. `ak mcp-captain -workspace` wins over it, and `default` leaves the session unbound |
| `AK_SESSION_BACKEND` | `tmux` (default) or `hc` ([Herdr Core](setup.md#herdr-core-backend)) |
| `AK_HC`, `AK_HC_SESSION`, `AK_HC_SOCKET` | the `hc` binary and the core the kernel's terminals run on. By default the kernel uses a core session of its own, named from a hash of `AK_HOME` |
| `AK_HC_ENV` | environment added to the kernel's hc calls only, such as a lab core's XDG dirs, as `NAME=VALUE` entries |
| `AK_BOARD_TARGET` | where `ak board on` shows workers when no target is given: `tmux` or `herdr`. Unset, the board keeps the target it last had |
| `AK_BOARD_SOCKET` | the tmux server the [board](internals.md#the-board) uses, as a `tmux -L` name. Default: your own |
| `AK_BOARD_HC_SOCKET`, `AK_BOARD_HISTORY` | the hc core the Herdr board uses (default: your own), and how many lines of scrollback a viewer of an hc run starts with (default 10000) |
| `AK_UNMERGED_CLEANUP_DAYS` | days before the kernel cleans up a lane whose PR closed without merging, default 7 ([housekeeping](#housekeeping)) |
| `AK_EVENT_RETENTION_DAYS` | days the kernel keeps old events, timers and outbox notes, default 3, 0 keeps them all ([housekeeping](#housekeeping)) |
| `AK_BIN`, `AK_SRC`, `AK_GO`, `AK_LAUNCH_WAIT` | the plugin's launcher ([setup](setup.md)) |

Workers log in the way you do. The supervisor passes them its own login variables through a FIFO, so the values never touch disk. See [worker login](worker-login.md).

## Harness and model selection

Set `AK_HARNESS=copilot` to make Copilot CLI the default for workers and reviews. `check_setup` fails if the default harness's binary is missing, and Claude Code doesn't need to be installed when another harness is the default.

Each of harness, model and reasoning effort comes from the first of these that sets it:

1. the lane (`ak submit -harness`, `-model`, `-effort`)
2. the repo (`ak repo add -path DIR -harness copilot`, `-model ID`, `-effort LEVEL`, or `add_repo`)
3. the lane's [workspace](workspaces.md)
4. the environment, per harness first, then `AK_MODEL` or `AK_REASONING_EFFORT`

The environment defaults are the supervisor's, from when it started. A front end talking to a running supervisor sends only lane and repo settings. With no model or effort set, the harness picks its own. The resolved values are saved on the lane, so relaunches, retries and follow rounds keep them, and `show_lane` shows them.

Model IDs and efforts pass through unchanged. For example, `AK_HARNESS=copilot AK_COPILOT_MODEL=gemini-4-neon AK_COPILOT_REASONING_EFFORT=high` gives Copilot `--reasoning-effort high`, and Copilot checks it against the model. Claude Code gets `--effort LEVEL`. `agy` and `muse` can't select a model or effort, so they ignore the defaults and refuse a lane that sets one. `muse` is Meta Muse through the `demo/muse-cli` bridge shim, which hands the prompt and worktree to a Muse agent through files in `$MUSE_BRIDGE_DIR` and reports its result back. It has no skills pack, resume or model selection, so it can't review yet. [muse-cli](muse-cli.md) has its roles (worker and captain) and the bridge protocol.

Reviewers resolve separately, through `-review-harness`, `-review-model` and `-review-effort` on `ak submit`, `ak lane-checks` and `ak checks`, then the repo, the workspace and the `AK_REVIEW_*` variables, then the review harness's own effort variable and `AK_REASONING_EFFORT`. Without any of them, a review runs on the reviewed lane's harness with that harness's defaults, not the worker's explicit model or effort. See [review by a fresh worker](checks-and-review.md#review-by-a-fresh-worker).

Repo defaults live in the registry, not the checkout. An empty value clears one, as in `ak repo add -path DIR -model ""`, and an omitted one keeps it. When you switch a repo to `agy`, clear its model and effort in the same call.

## Housekeeping

The kernel removes the files it makes for itself once they're unused. It never deletes a branch or a worktree outside a lane's own cleanup and its guards.

- **Run tmp dirs.** Each worker run gets a private `TMPDIR` and `GOTMPDIR`, an `ak-run-*` dir in your cache dir (or `/tmp` when that path is too long for Unix sockets). The kernel removes it when the run ends, and a starting supervisor removes the ones left by dead runs.
- **PRs closed without merging.** A followed PR that merges gets its lane cleaned up at once. One closed without merging keeps its worktree for `AK_UNMERGED_CLEANUP_DAYS`. Then the kernel reads the PR again and, if it's still closed, runs the usual cleanup. If a guard refuses, a `cleanup_refused` item says why.
- **Old rows.** Once a day the supervisor deletes done hook events of exited runs, finished timers and sent outbox notes older than `AK_EVENT_RETENTION_DAYS`. Audit, attention, runs and lanes are never pruned. The kernel doesn't VACUUM, so `ak.db` stops growing but doesn't shrink.
