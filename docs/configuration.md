# Configuration

State lives in `AK_HOME` (default `~/.agent-kernel`). With the plugin, the supervisor gets your assistant's environment, so set these where you start Claude Code or Copilot CLI.

| Variable | What it does |
|---|---|
| `AK_HOME` | state directory |
| `AK_ALLOW_UNVERIFIED` | `1` launches Claude Code versions other than 2.1.332, 2.1.349 and 2.1.351, agy versions other than 1.2.0 and 1.2.1, and Copilot CLI versions other than 1.0.123-2 |
| `AK_CLAUDE` | the `claude` binary, or a launcher like `maigent-claude` ([worker login](worker-login.md)) |
| `AK_HARNESS` | default harness for new lanes: `claude-code` (the kernel default), `copilot` or `agy`. `ak supervise -harness` overrides it |
| `AK_MODEL` | default model ID for new worker and review lanes, unless a per-harness variable is set |
| `AK_COPILOT_MODEL`, `AK_CLAUDE_MODEL` | default model IDs for Copilot CLI and Claude Code, over `AK_MODEL` |
| `AK_REVIEW_HARNESS`, `AK_REVIEW_MODEL` | global review overrides, below a repo's and a workspace's review settings. Without any of them a review uses the reviewed lane's harness and that harness's model default, not the worker's explicit model |
| `AK_REASONING_EFFORT` | default reasoning effort for new worker and review lanes on harnesses that can select it |
| `AK_COPILOT_REASONING_EFFORT`, `AK_CLAUDE_REASONING_EFFORT` | per-harness effort defaults, over `AK_REASONING_EFFORT` |
| `AK_REVIEW_REASONING_EFFORT` | default reviewer effort, over the review harness's effort environment |
| `AK_AGY` | the `agy` binary. It can be absent only when `agy` is not the default and no custom binary was configured |
| `AK_COPILOT` | the `copilot` binary, for workers, reviews and judges on Copilot CLI. It can be absent only when Copilot is not the default and no custom binary was configured |
| `AK_GH` | the `gh` binary |
| `AK_PASS_ENV` | extra variable names to pass to workers, comma separated, names ending in `*` match a prefix |
| `AK_NOTIFY_CMD` | a command to run for each new attention item ([notifications](attention.md#notifications)) |
| `AK_MAX_CHECKS` | how many lanes' checks run at once, default 3. Further lanes' checks wait their turn, first come, first served. It's `ak supervise`'s default for `-max-checks`, and fails `check_setup` the same way as `AK_MAX_LIVE` |
| `AK_GO_P` | how many packages the go commands of workers and lane checks build at once, default 6. A worker or check gets `-p=6` put first in `GOFLAGS`, so its own flags still win, unless its `GOFLAGS` (from the environment or the go env file) already has `-p`. 0 sets nothing. A value that isn't a whole number, 0 or more, fails `check_setup` and `ak supervise`. In a cgroup with a CPU quota, a worker or check with no `GOMAXPROCS` also gets the quota, rounded up, so test binaries built for Go before 1.25 don't take every host CPU |
| `AK_PROC_CAP` | how many processes and threads one lane run or check may have at once, default 4096. At the cap the kernel kills the whole run and fails it with that reason. 0 turns [process containment](internals.md#process-containment) off. A value that isn't a whole number, 0 or more, fails `check_setup` and `ak supervise` |
| `AK_MAX_LIVE` | how many lanes run at once, default 20. A review lane takes one of these. It's `ak supervise`'s default for `-max-live`, and the way to raise the cap when the plugin starts the supervisor. A value that isn't a positive whole number fails `check_setup`, so the plugin starts no supervisor. An explicit `-max-live` overrides it |
| `AK_LAUNCH_MAX_LOAD`, `AK_LAUNCH_MIN_MEM_GB`, `AK_LAUNCH_MIN_DISK_GB`, `AK_LAUNCH_MAX_IOWAIT` | the [launch gate](internals.md#the-launch-gate) under `AK_MAX_LIVE`. A queued lane, or a verifying lane's checks, waits while the 1-minute load average is above `AK_LAUNCH_MAX_LOAD` per online CPU (default 0.8), available memory is below `AK_LAUNCH_MIN_MEM_GB` GiB (default 4), the filesystem holding the worktrees has less than `AK_LAUNCH_MIN_DISK_GB` GiB free (default 5), or more than `AK_LAUNCH_MAX_IOWAIT` percent of CPU time went to I/O wait over the last 20 seconds (default 50). In a cgroup v2 container with a CPU quota, the CPUs the cgroup used over the last 20 seconds are held against `AK_LAUNCH_MAX_LOAD` of the quota instead of the load average, and available memory is the cgroup's room where that's lower. 0 turns a check off. A value that isn't a number, 0 or more, fails `check_setup` and `ak supervise` |
| `AK_MEMORY_USER_BUDGET`, `AK_MEMORY_REPO_BUDGET`, `AK_MEMORY_UNREVIEWED_BUDGET` | the byte budgets of [memory](memory.md) notes: yours (default 6000), each repo's confirmed ones (default 12000) and each repo's unreviewed ones (default 4000). A value outside 1000 to 10000 (yours) or 1000 to 20000 (a repo's) is taken as the nearest bound, and one that isn't a whole number is ignored. A repo's own `memory_budget` and `memory_unreviewed_budget` win over them. The supervisor, the MCP server and `ak memory` each read them, so set them where all three start and restart the supervisor after a change |
| `AK_WORKSPACE` | the [workspace](workspaces.md) a captain session serves, read by its captain MCP server as it starts and by `ak statusline`, as in `AK_WORKSPACE=mai claude --agent agent-kernel:captain`. `ak mcp-captain -workspace` wins over it, and `default` leaves the session unbound. Unset, a session serves the workspace it served before, else the one whose dirs hold its directory |
| `AK_SESSION_BACKEND` | `tmux` (default) or `hc` ([Herdr Core](setup.md#herdr-core-backend)) |
| `AK_HC` | the `hc` binary, default `hc` on PATH |
| `AK_HC_SESSION`, `AK_HC_SOCKET` | move the kernel's hc terminals onto another core. Default: a core session of the kernel's own, `ak-` plus 8 hex digits from a hash of `AK_HOME` |
| `AK_HC_ENV` | environment the kernel adds to its hc calls only, such as a lab core's XDG dirs, as `NAME=VALUE` entries separated by commas or newlines |
| `AK_BOARD_SOCKET` | the tmux server the [board](internals.md#the-board) uses, as a `tmux -L` name. Default: the one plain `tmux` reaches, your own |
| `AK_BOARD_TARGET` | where `ak board on` and `set_board` on show workers when no target is given: `tmux` or `herdr` ([on Herdr](internals.md#on-herdr)). Unset, the board keeps the target it last had, tmux at first. It is read by the `ak` or MCP server process that switches the board on |
| `AK_BOARD_HISTORY` | how many lines of a worker's past output a Herdr board viewer of a run on hc starts with in its scrollback, default 10000, 0 for none. Viewers of runs on tmux can't scroll ([on Herdr](internals.md#on-herdr)) |
| `AK_BOARD_HC_SOCKET` | the hc core socket the Herdr board uses. Default: your own core, hc session `default` |
| `AK_UNMERGED_CLEANUP_DAYS` | days a lane whose followed PR closed without merging keeps its worktree before the kernel cleans it up through the guards, default 7, at most 3650 ([housekeeping](#housekeeping)). A value that isn't a positive whole number fails `check_setup` and `ak supervise` |
| `AK_EVENT_RETENTION_DAYS` | days the kernel keeps the done hook events of exited runs, the fired or cancelled timers of exited runs or closed lanes, and the sent, expired or digested outbox notes, before it deletes them, default 3, at most 3650. 0 turns the prune off and keeps every row ([housekeeping](#housekeeping)). A value that isn't a whole number from 0 to 3650 fails `check_setup` and `ak supervise` |
| `AK_BIN`, `AK_SRC`, `AK_GO`, `AK_LAUNCH_WAIT` | the plugin's launcher ([setup](setup.md)) |

Workers log in the way you do. The supervisor passes them its own login variables (`ANTHROPIC_*`, cloud provider and proxy ones, and `COPILOT_GITHUB_TOKEN` for Copilot workers) through a FIFO, so the values never touch disk. See [worker login](worker-login.md).

## Harness and model selection

Set `AK_HARNESS=copilot` where you start your assistant to make Copilot CLI the default for workers and reviews. `check_setup` fails if the default harness's binary is missing. Claude Code need not be installed when another harness is the default.

The worker harness comes from the lane's `harness` (`ak submit -harness`), then the repo's `harness` (`add_repo` or `ak repo add -path DIR -harness copilot`), then the lane's [workspace](workspaces.md)'s harness, then the supervisor's global default, then `claude-code`. The model comes from the lane's `model` (`ak submit -model`), then the repo's `model` (`add_repo` or `ak repo add -path DIR -model ID`), then the workspace's model, then the selected harness's model variable, then `AK_MODEL`. With none set, the harness chooses its own model. The effective harness and model are saved on the lane, so relaunches, retries and PR follow-up rounds keep them. `show_lane` and `list_lanes` display both.

Model IDs pass through unchanged as shell-quoted arguments. For MAI Experimental on Copilot CLI, use `model: "mai-experimental-internal"` or `ak submit -harness copilot -model mai-experimental-internal "TASK"`. `agy` cannot select models, so it ignores repo and environment model defaults for workers and reviews. An explicit lane `model` or `review_model` for `agy` is refused at submit.

Reasoning effort follows the same precedence as the worker model: lane `reasoning_effort` (`ak submit -effort`), repo `reasoning_effort` (`add_repo` or `ak repo add -path DIR -effort LEVEL`), the workspace's effort, the selected harness's effort variable, then `AK_REASONING_EFFORT`. With none set, the harness keeps its own default, including Copilot's copied `effortLevel` setting. An explicit lane, repo or environment effort wins over that setting through the launch flag, without changing the shared worker home. The resolved effort is saved on the lane, survives relaunches, retries and PR follow rounds, and appears in `show_lane` and `list_lanes`.

For example, set `AK_COPILOT_MODEL=gemini-4-neon AK_COPILOT_REASONING_EFFORT=high` alongside `AK_HARNESS=copilot`. Copilot receives `--reasoning-effort LEVEL` unchanged. It accepts `none`, `minimal`, `low`, `medium`, `high`, `xhigh` and `max`, depending on the selected model. The kernel leaves validation to Copilot and includes its diagnostic in the failure reason. Claude Code receives its native `--effort LEVEL`. `agy` ignores effort defaults and refuses an explicit lane effort.

Reviewers have a separate `review_reasoning_effort` on `submit_task`, `set_lane_checks` and `repo_checks`, or `-review-effort` on `ak submit`, `ak lane-checks` and `ak checks`. Precedence is lane, repo, workspace, `AK_REVIEW_REASONING_EFFORT`, the review harness's effort variable, then `AK_REASONING_EFFORT`. A review does not inherit the worker's explicit effort. Each review lane keeps its resolved effort across runs.

Repo defaults live in the registry, not the checkout. On `add_repo` and `repo_checks`, an empty harness, model or reasoning-effort field clears that repo default so the global defaults apply again. Omitted fields keep their saved values. The CLI works the same way, for example `ak repo add -path DIR -model ""` or `ak checks -repo DIR -review-effort ""`. When switching to `agy`, clear any saved model and effort in the same call.

The supervisor's startup environment is the single source for environment defaults, including worker and reviewer harnesses, models and reasoning effort. A front end connected to a running supervisor sends only explicit lane and repo settings. Its own `AK_HARNESS`, model and effort variables do not override the supervisor's defaults. Environment changes apply to a new supervisor, so ask the user before restarting an existing one. [Review settings](checks-and-review.md#review-by-a-fresh-worker) can choose another harness or model without changing the worker.

## Housekeeping

The kernel removes the files it makes for itself once they're provably unused. It never deletes a branch or a worktree outside a lane's own cleanup and its guards.

- **Run tmp dirs.** Each worker run gets a private dir, mode 0700, as its `TMPDIR` and `GOTMPDIR`, so a killed `go test` leaves its leftovers there instead of in `/tmp` or your home. The dir is `ak-run-*` in your cache dir (`$XDG_CACHE_HOME`, else `~/.cache`), or in `/tmp` when the cache dir path is longer than 40 bytes, since Unix socket paths can't pass 108 bytes. The kernel removes it when the run ends, however it ends, and a supervisor that starts removes the ones left by runs that aren't live.
- **PRs closed without merging.** A followed PR that merges gets its lane cleaned up at once. One closed without merging keeps its lane `done`, with its worktree, for `AK_UNMERGED_CLEANUP_DAYS`. Then the kernel reads the PR again and, if it's still closed or merged after all, runs the usual cleanup with all its guards. If a guard refuses, a `cleanup_refused` item says why.
- **Old events, timers and outbox notes.** Once a day the supervisor deletes `done` hook events of exited runs, fired or cancelled timers of exited runs or closed lanes, and sent, expired or digested outbox notes, older than `AK_EVENT_RETENTION_DAYS`. Outbox notes still waiting on a send or on the captain stay. It keeps each table's newest row whatever its age, since none of these tables uses AUTOINCREMENT and a reused timer id would never fire. Audit, attention, runs, effects, messages and lanes are never pruned. The kernel doesn't VACUUM, so `ak.db` stops growing rather than shrinking.
