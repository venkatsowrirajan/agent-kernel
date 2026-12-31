# Configuration

Set these variables where you start Claude Code or Copilot CLI. With the plugin, the supervisor gets that environment. Restart the supervisor after a change. State lives in `AK_HOME`. It defaults to `~/.agent-kernel`.

| Variable | What it does |
|---|---|
| `AK_HOME` | state directory |
| `AK_ALLOW_UNVERIFIED` | `1` launches harness versions outside the verified list. The list is Claude Code 2.1.332, 2.1.349 and 2.1.351, agy 1.2.0 and 1.2.1, Copilot CLI 1.0.123-2, and muse-cli 0.1.0. A newer patch of Claude Code 2.1.351 or Copilot CLI 1.0.123-2 runs without it, with a warning |
| `AK_CLAUDE` | the `claude` binary, or a launcher script that execs it ([launchers](setup.md#launchers)) |
| `AK_COPILOT`, `AK_AGY`, `AK_MUSE`, `AK_GH` | the `copilot`, `agy`, `muse-cli` and `gh` binaries |
| `AK_HARNESS` | default harness for new lanes: `claude-code` (the default), `copilot`, `agy` or `muse`. `ak supervise -harness` overrides it |
| `AK_MODEL`, `AK_COPILOT_MODEL`, `AK_CLAUDE_MODEL` | default model for new worker and review lanes. The per-harness one wins over `AK_MODEL` |
| `AK_REASONING_EFFORT`, `AK_COPILOT_REASONING_EFFORT`, `AK_CLAUDE_REASONING_EFFORT` | default reasoning effort, the same way |
| `AK_REVIEW_HARNESS`, `AK_REVIEW_MODEL`, `AK_REVIEW_REASONING_EFFORT` | review defaults. A repo's and a workspace's review settings win over them |
| `AK_REVIEW_MODELS`, `AK_REVIEW_ROUNDS` | default reviewer rotation and review round cap. The rotation is a comma list such as `gpt-6.3-astra:high,claude-opus-5.5`. The cap is a whole number from 1 to 1000. A lane's or repo's settings win over both. With no cap set anywhere, it comes from the lane's skills pack, else 4 ([reviewer rotation](checks-and-review.md#reviewer-rotation)) |
| `AK_PASS_ENV` | extra variable names to pass to workers, comma or space separated, such as `MY_PROXY_*`. A name ending in `*` matches a prefix |
| `AK_NOTIFY_CMD` | a shell command to run for each new attention item. It gets the item as one line of JSON on stdin. A failed run is retried ([notifications](attention.md#notifications)) |
| `AK_MAX_LIVE` | how many lanes run at once, default 20. A review lane takes one. `ak supervise -max-live` overrides it |
| `AK_MAX_CHECKS` | how many lanes' checks run at once, default 3. The rest wait their turn |
| `AK_GO_P` | `-p` for the go commands of workers and checks, default 6, 0 for none. A `-p` already in `GOFLAGS` wins. In a cgroup with a CPU quota, a worker or check with no `GOMAXPROCS` also gets the quota, rounded up |
| `AK_PROC_CAP` | how many processes and threads one run or check may have, default 4096. At the cap the kernel kills the whole run or check and fails it. 0 turns [process containment](internals.md#process-containment) off |
| `AK_LAUNCH_MAX_LOAD`, `AK_LAUNCH_MIN_MEM_GB`, `AK_LAUNCH_MIN_DISK_GB`, `AK_LAUNCH_MAX_IOWAIT` | the [launch gate](internals.md#the-launch-gate). A queued lane waits while the load is above 0.8 per CPU, memory is below 4 GiB, the worktrees' filesystem has under 5 GiB free, or I/O wait is over 50%. In a cgroup v2 container with a CPU quota, the cgroup's own CPU use and memory room count instead. A start is never held while nothing else runs. While something runs, starts are at least 45 seconds apart. 0 turns a check off |
| `AK_MEMORY_USER_BUDGET`, `AK_MEMORY_REPO_BUDGET`, `AK_MEMORY_UNREVIEWED_BUDGET` | byte budgets of [memory](memory.md) notes: yours (default 6000, 1000 to 10000), a repo's confirmed ones (default 12000) and its unreviewed ones (default 16000), both 1000 to 20000. Values outside the range are clamped. Anything that isn't a positive whole number is ignored. A repo's own budget wins. Set them where the supervisor, the MCP server and `ak memory` all start |
| `AK_MEMORY_COMPACT` | `off` turns [compaction](memory.md#compaction) off everywhere. Merging notes over budget then waits for your approval. A repo turns it off for itself with `ak checks -memory-compact off`. On by default |
| `AK_WORKSPACE` | the [workspace](repos.md#workspaces) a captain session serves, as in `AK_WORKSPACE=work claude --agent agent-kernel:captain`. `ak mcp-captain -workspace` wins over it, and `default` leaves the session unbound |
| `AK_SESSION_BACKEND` | `tmux` (default) or `hc` ([Herdr Core](setup.md#herdr-core-backend)) |
| `AK_HC`, `AK_HC_SESSION`, `AK_HC_SOCKET` | the `hc` binary and the core the kernel's terminals run on. By default the kernel uses a core session of its own, named from a hash of `AK_HOME` |
| `AK_HC_ENV` | environment added to the kernel's hc calls only, such as a lab core's XDG dirs. Entries are `NAME=VALUE`, separated by commas or newlines. `HC_*` names are refused |
| `AK_BOARD_TARGET` | where `ak board on` shows workers when no target is given: `tmux` or `herdr`. Unset, the board keeps the target it last had, else `tmux` |
| `AK_BOARD_SOCKET` | the tmux server the [board](internals.md#the-board) uses, as a `tmux -L` name. Default: your own |
| `AK_BOARD_HC_SOCKET`, `AK_BOARD_HISTORY` | the hc core the Herdr board uses (default: your own), and how many lines of scrollback a viewer of an hc run starts with (default 10000, 0 for none) |
| `AK_DASH_ADDR` | the loopback address the [dashboard](cli.md#dash) tries first, default `127.0.0.1:43781`. `ak dash -addr` wins over it |
| `AK_UNMERGED_CLEANUP_DAYS` | days before the kernel cleans up a lane whose PR closed without merging, default 7 ([housekeeping](#housekeeping)) |
| `AK_EVENT_RETENTION_DAYS` | days the kernel keeps old rows, default 3, 0 keeps them all ([housekeeping](#housekeeping)) |
| `AK_BIN`, `AK_SRC`, `AK_GO`, `AK_LAUNCH_WAIT` | the plugin's launcher ([setup](setup.md)): the `ak` binary it runs, the source checkout it builds from, the `go` it builds with, and how many seconds it waits for a build (default 5) |

A bad value in `AK_MAX_LIVE`, `AK_MAX_CHECKS`, `AK_GO_P`, `AK_PROC_CAP`, the `AK_LAUNCH_*` limits, `AK_PASS_ENV`, `AK_HC_ENV`, `AK_UNMERGED_CLEANUP_DAYS` or `AK_EVENT_RETENTION_DAYS` stops `ak supervise`, so no supervisor runs until you fix it. The plugin's setup check, `check_setup`, reports the same values, except `AK_PASS_ENV` and `AK_HC_ENV`. A bad `AK_BOARD_HISTORY` or memory budget only falls back to its default.

Workers log in the way you do. The supervisor passes them its own login variables through a FIFO, so the values never touch disk. See [worker login](setup.md#worker-login).

## Harness and model selection

Set `AK_HARNESS=copilot` to make Copilot CLI the default for workers and reviews. `check_setup` fails if the default harness's binary is missing. Claude Code doesn't need to be installed when another harness is the default.

Each of harness, model and reasoning effort comes from the first of these that sets it:

1. the lane (`ak submit -harness`, `-model`, `-effort`)
2. the repo (`ak repo add -path DIR -harness copilot`, `-model ID`, `-effort LEVEL`, or `add_repo`)
3. the lane's [workspace](repos.md#workspaces)
4. the environment, per harness first, then `AK_MODEL` or `AK_REASONING_EFFORT`

The environment defaults are the supervisor's, from when it started. A front end's own environment doesn't reach a running supervisor. It sends only lane and repo settings. With no model or effort set, the harness picks its own. The resolved values are saved on the lane. Relaunches, retries and follow rounds keep them, and `show_lane` shows them.

Model IDs and efforts pass through unchanged. For example, `AK_HARNESS=copilot AK_COPILOT_MODEL=gemini-4-neon AK_COPILOT_REASONING_EFFORT=high` gives Copilot `--reasoning-effort high`, and Copilot checks it against the model. Claude Code gets `--effort LEVEL`. `agy` and `muse` can't select a model or effort. They ignore the defaults and refuse a lane that sets one.

`muse` is Meta Muse through the `demo/muse-cli` bridge shim. It is experimental. The shim hands the prompt and worktree to a Muse agent through files in `$MUSE_BRIDGE_DIR`, then reports the agent's result back. The `muse` harness has no skills pack, resume or model selection, so it can't review yet. [muse-cli](muse-cli.md) has its roles (worker and captain) and the bridge protocol.

Reviewers resolve separately. Each of the reviewer's harness, model and effort comes from the first of these that sets it:

1. `-review-harness`, `-review-model` and `-review-effort` on `ak submit` or `ak lane-checks`
2. the repo's settings (the same flags on `ak checks`), then the workspace's
3. `AK_REVIEW_HARNESS`, `AK_REVIEW_MODEL` and `AK_REVIEW_REASONING_EFFORT`
4. the review harness's own model and effort variables, then `AK_MODEL` and `AK_REASONING_EFFORT`

With none of these set, a review runs on the reviewed lane's harness with that harness's defaults. It never takes a model or effort set on the worker's lane. See [review by a fresh worker](checks-and-review.md#review-by-a-fresh-worker).

Repo defaults live in the registry, not the checkout. An empty value clears one, as in `ak repo add -path DIR -model ""`. An omitted one keeps it. When you switch a repo to `agy` or `muse`, clear its model and effort in the same call.

## Housekeeping

The kernel removes the files it makes for itself once they're unused. It never deletes a branch or a worktree outside a lane's own cleanup and its guards.

- **Run tmp dirs.** Each worker run gets a private `TMPDIR` and `GOTMPDIR`. It is an `ak-run-*` dir in your cache dir, or in `/tmp` when that path is too long for Unix sockets. The kernel removes it when the run ends. A starting supervisor removes the ones left by dead runs.
- **PRs closed without merging.** A followed PR that merges gets its lane cleaned up at once. One closed without merging keeps its worktree for `AK_UNMERGED_CLEANUP_DAYS`. Then the kernel reads the PR again. If it's still closed, it runs the usual cleanup. If a guard refuses, a `cleanup_refused` item says why.
- **Old rows.** Once a day the supervisor deletes done hook events of exited runs, finished timers and finished outbox notes older than `AK_EVENT_RETENTION_DAYS`. Audit, attention, runs and lanes are never pruned. The kernel doesn't VACUUM, so `ak.db` stops growing but doesn't shrink.
