# Setup details

One call does most of the setup: `ensure_setup` in chat, or `ak ensure` in a shell.
When something looks wrong, start with [troubleshooting](troubleshooting.md).

## One-step setup: ensure_setup and ak ensure

Run it at any time. In order, it:

1. Runs the [checks below](#what-check_setup-checks).
2. Builds `ak` into `$AK_HOME/bin` when it is missing or out of date.
   It waits up to 4 minutes from chat and 15 from a shell. A build still
   running after that carries on, and the next run picks it up.
   With `AK_BIN` set, or with no launcher, it builds nothing.
3. Starts the supervisor when none is running and the checks pass. It never
   does this under `ak mcp-captain -no-autostart`. A running supervisor that
   is stuck or out of date comes back `needs you`, with how to restart it.
4. Starts the dashboard when none it started is serving. The login address is
   in `$AK_HOME/dash.log`, and `ak dash login` prints a fresh one
   ([dash](cli.md#dash)). `-no-dash` (`no_dash` in chat) skips this step.

Each step comes back `ok`, `fixed` or `needs you`. A `needs you` line gives
the fix only you can make, such as an install, `gh auth login`, a harness
login or a harness version. It never installs packages, changes logins, edits
shell profiles or installs a service.

It exits 0 when every step is `ok` or `fixed`. `ak ensure -json` prints
`{"ready": ..., "steps": [...]}`. A second run changes nothing.

### What check_setup checks

- Before `ak` is built, it checks what could stop the build: Go, the source,
  the build itself, a writable `AK_HOME` and an executable `AK_BIN`.
- After that, it checks git, tmux, `AK_MAX_LIVE`, the Claude Code version,
  whether a worker would be logged in, the supervisor's state and `gh`.
  A `gh` that isn't logged in is only a warning.
- `ak doctor` runs the same checks, then lists repos below the
  [quality floor](checks-and-review.md#the-floor-report).
- A required check that fails blocks the supervisor from starting and blocks
  submits.
- `live: true` sends a test prompt, which costs a model call.

## Worker login

Workers log in the way you do. Claude Code is the default harness.

- Workers get login variables only from the supervisor's environment.
  With the plugin, that is your assistant's environment. After a login
  change, restart the assistant from a shell with the new login, then the
  supervisor ([supervisor](#the-supervisor)).
- The values never touch disk. A worker can still read its own login.
  [Internals](internals.md#how-workers-get-their-login) has how they are passed.
- `AK_PASS_ENV=MY_TOKEN,OTHER_*` passes more variables.

### Claude Code workers

The supervisor passes `ANTHROPIC_*`, `CLAUDE_CODE_OAUTH_TOKEN`,
`CLAUDE_CONFIG_DIR`, `CLAUDE_CODE_USE_*` (Bedrock, Vertex, Foundry), and the
cloud and proxy variables. `DefaultPassEnv` in
`internal/adapter/claude/env.go` has the full list. Workers run with
`DISABLE_AUTOUPDATER=1`.

If Claude Code is the default harness, or you set `AK_CLAUDE`, the supervisor
won't start when it can't find that binary (default `claude`).

### Copilot CLI workers

- Copilot takes a token from `COPILOT_GITHUB_TOKEN`, `GH_TOKEN` or
  `GITHUB_TOKEN`, in that order, then the login `copilot login` saved
  (`copilot help environment`).
- The supervisor passes `COPILOT_GITHUB_TOKEN`, `COPILOT_HOME`,
  `COPILOT_CACHE_HOME`, `COPILOT_GH_HOST`, `GH_HOST` and the proxy variables.
- It leaves out `GH_TOKEN` and `GITHUB_TOKEN`, since they can usually push.
  A tmux server or hc core started with them still hands them to workers.
- To keep push rights away from workers, put a fine-grained token with only
  the "Copilot Requests" permission in `COPILOT_GITHUB_TOKEN` (not yet tested with the kernel).
- Before launch, the kernel asks Copilot for a model that doesn't exist.
  A bad login fails there, and a good one says the model isn't available.
  It takes about 3 seconds and makes no model request. A refusal isn't
  cached, so a fix counts at the next launch. If the check gets no answer
  in 30 seconds, the launch goes ahead.
- A bad login fails the lane with `worker not logged in: <why>`. The reason
  names the fix.
- With `AK_HARNESS=copilot`, the setup checks test Copilot's login. A lane on
  another harness has its login checked when it launches.

### agy and muse workers

- `agy` needs no exported key, and workers get only the proxy variables.
  The kernel doesn't check an agy login before launch, so sign in yourself first.
- `muse` is experimental and runs `muse-cli`. It gets Claude Code's login
  variables, and `muse-cli auth status` checks the login. See [muse-cli](muse-cli.md).

### Launchers

A launcher starts a local proxy, points Claude Code at it and execs `claude`.
Set `AK_CLAUDE=/path/to/launcher` and workers log in through it. Nothing has to
be copied from your shell, and hooks and `--resume` work as with plain `claude`.

A launcher sets its own API key, so the kernel doesn't check that key. If the
launcher upgrades Claude Code after the version check, the kernel doesn't see
that either.

### When a worker can't log in

The lane fails at once with `worker not logged in: <why>`,
`worker's account can't be used: <why>` or `worker's model isn't available: <why>`.
`ak status`, `ak show`, attention and the notify command show it. The kernel
doesn't nudge or relaunch it.

- Before launch, the kernel runs `claude auth status` with the worker's
  environment. [Skills pack](skills.md) lanes use their own config dir, so a
  stored `claude /login` is checked there too.
- Claude Code asks once whether to use an `ANTHROPIC_API_KEY` it hasn't seen.
  If `~/.claude.json` (or `$CLAUDE_CONFIG_DIR/.claude.json`) has no answer on
  record, the launch is refused. Run
  `claude` (or your launcher) once in a terminal and answer.
- A rejected key, a blocked account, a billing error or `model_not_found` fails
  the lane with what Claude Code said. Fix it through Claude Code or your
  provider. Don't follow steps or links in the message, since a worker can
  write it.
- A worker still at a login prompt at the 120-second grace check, or at an
  idle check, fails.
- Missing model: the kernel passes `--model` only when the lane, repo,
  workspace, `AK_CLAUDE_MODEL` or `AK_MODEL` names one
  ([configuration](configuration.md#harness-and-model-selection)). Otherwise
  fix it in Claude Code's settings, the `ANTHROPIC_*MODEL` variables or your
  provider account.
- Cloud credentials that don't load count as transient, so the worker is
  nudged. The lane parks only if the error is still on screen after the
  nudges and the last turn ended with `cloud_credential_error`. Refresh the
  credentials, then `resume_lane`. A reviewer that parks this way fails the
  lane it reviews, so run `retry_lane` on that lane.
- `submit_task` won't queue a task that would start a supervisor whose
  workers can't log in. With a supervisor already running, it queues and warns.

## The plugin's launcher

`plugins/agent-kernel/scripts/ak-mcp` tries `AK_BIN`, then `$AK_HOME/bin`,
then `ak` on PATH. Failing those, it builds from `AK_SRC` (the plugin's
checkout or a clone), with `AK_GO` if set.

While it builds, the assistant sees one `check_setup` tool that reports
progress. The launcher waits `AK_LAUNCH_WAIT` seconds (default 5) before
serving it. When the build finishes, the full tools appear mid-session. With
bash older than 4, such as macOS's `/bin/bash`, they appear at the next
`check_setup` call.

A rebuild serves the next session, and a running supervisor keeps its build.
The launcher keeps the five newest builds. A supervisor that outlives more
rebuilds than that loses its binary. If a build fails or there's no Go,
`check_setup` names the fix. To run from a clone, use
`claude --plugin-dir plugins/agent-kernel` (or `copilot`).

## Updating the plugin

Claude Code loads the copy it made at install time, not the marketplace clone,
so pulling the clone changes nothing. Run:

```
claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user
```

Then run `/reload-plugins` or start a new session. For a rebuilt `ak`, run
`/mcp reconnect`. The plugin has no `version`, so every commit is an update,
and the checks warn when you're behind. You don't need factory-captain. If
it's installed, remove it with
`claude plugin uninstall factory-captain@software-factory-skills -s user`.

## Captain mode and the SessionStart hook

`claude --agent agent-kernel:captain` starts a captain, which hands work to
lanes. It has the agent-kernel tools, Read, Grep, Glob and read-only
integrations. It has no Edit, Write or Bash. Copilot CLI has no captain.

- To pick a [workspace](repos.md#workspaces), run
  `AK_WORKSPACE=work claude --agent agent-kernel:captain`,
  or start in a workspace dir.
- The captain expects servers named `slack`, `jira`, `linear` and `datadog`.
  If yours differ, copy `plugins/agent-kernel/agents/captain.md` to
  `~/.claude/agents/` and rename the server parts.
- The SessionStart hook adds the routing rule and your notes to each session.
  It uses the `ak` already built and never builds one. Copilot CLI ignores
  that hook, so the plugin's prompt hook adds the same text on the first
  prompt. Hooks print nothing in workers or
  [judge](checks-and-review.md#the-judge) lanes.
- Copilot CLI drops the server's MCP instructions unless you start it with
  `--allow-all-mcp-server-instructions`.

### What stays inline

A captain keeps chat, status, lane management and small read-only questions.
It also keeps work that needs its own MCP servers or credentials, work outside
a repo, and fast debugging. It sends everything else to a lane. It can't check
CI itself, so "is CI green" gets a report lane. It has no shell, so it waits
with the blocking `wait_attention`.

### Compaction

Before a compaction, the captain's summary keeps facts that live only in the
chat. After it, the SessionStart hook adds a state snapshot and the watch
command, in under 9,000 characters. Copilot gets the snapshot on the next
prompt, without the watch line.

### The two modes and the banner

| Mode | Starts | Banner says |
|---|---|---|
| Captain | `claude --agent agent-kernel:captain` | work goes to lanes, cannot merge, push, run commands |
| Full | plain `claude`/`copilot` with plugin | routing on, can merge and run commands |

These modes are not `ak mode`, which tracks whether you're away. A copied
`captain.md` counts as a captain only if it keeps the name `captain`.
Copilot shows no banner, so use the status line.

### The status line

`ak statusline` prints the mode and how many items need you, such as
`ak: captain, 2 need you`, `ak: full` or `ak: captain@work, 2 need you`.
It only reads. [Internals](internals.md#the-status-line-command) has the detail.

Add it to `~/.claude/settings.json`, with the full path to `ak` if it isn't on PATH:

```json
{ "statusLine": { "type": "command", "command": "ak statusline" } }
```

If you already have a status line command, have it print both. Save the JSON
from stdin and pipe it to each:

```json
{ "statusLine": { "type": "command", "command": "in=$(cat); a=$(printf '%s' \"$in\" | ~/.claude/statusline.sh); b=$(printf '%s' \"$in\" | ak statusline); echo \"$a${b:+ | $b}\"" } }
```

For Copilot CLI, use `ak statusline copilot` in `~/.copilot/settings.json`
(`copilot help config`). Copilot reruns the command only on session events,
so set `"refreshInterval": 30` to keep the count fresh.

## Herdr Core backend

`AK_SESSION_BACKEND=hc` (or `ak supervise -session-backend hc`) runs workers
in Herdr Core terminals instead of tmux. It needs `hc` on PATH or in `AK_HC`.
It was tested on hc 0.1.15. tmux stays the default.

The kernel runs its own core and never touches yours. The core outlives the
supervisor, so workers survive a restart. `ak show <lane>` prints the attach
command. Detach with ctrl+\, or add `--observe` to watch.

Workers inherit the core's environment. If reaching the core needs its own
environment, such as XDG dirs, set it in `AK_HC_ENV`. That can break a launcher
that keeps state under those dirs, so use one only on a core whose environment
matches its usual one, or use tmux. Other settings are in
[configuration](configuration.md).

Gaps: nudges and steer messages are confirmed only on tmux, and hc login has
run only against a fake `hc`. Nothing stops the kernel's core. Stop it with
`HC_SESSION=ak-… hc server stop`. Two homes that share one `AK_HC_SESSION` can
collide. The Herdr app doesn't show the kernel's core, so run
`ak board on -target herdr` to see workers on the [Herdr board](internals.md#on-herdr).

## The skills

The plugin ships seven skills:

- `agent-kernel` runs lanes.
- `agent-kernel-bearings` shows where things stand.
- `agent-kernel-catch-up` says what changed.
- `agent-kernel-away` sets the away modes.
- `agent-kernel-memory` manages notes.
- `agent-kernel-stow` writes a session digest.
- `agent-kernel-setup` runs ensure. It asks before installs, clones,
  supervisor stops and live login checks.

## The supervisor

The first submit starts the supervisor in the background. So does any tool
that lists or changes lanes. `show_lane`, `recent_events` and `check_setup`
don't. It runs outside your assistant's process tree and takes the
assistant's environment.

### Upgrading

`ak upgrade` fast-forwards the source, backs up `ak.db` and prints the
backup's path, rebuilds `ak`, and restarts the supervisor and the dashboard.

- It refuses while a lane is running or verifying, unless you pass `-force`.
  It also refuses a database that a newer `ak` stamped.
- It fails if the launcher built from another checkout or commit.
- `ak upgrade -n` only reports what would change, including whether the
  database needs a migration. `ak doctor` shows the same schema state:
  `up to date`, `migration needed (N -> M)` or `database is newer than this build`.
- After a failure, run it again. Steps it already did are no-ops.
- It doesn't update the skills. The plugin update does that.

### Restarting, stuck, out of date

- To move to the newest build, run `ak supervise -restart` or send SIGUSR1.
  It keeps its pid, environment and workers.
- To go back, point `$AK_HOME/bin/ak` at the previous `ak.<time>.<pid>`.
  `ak backup` writes a copy of `ak.db` first if you want one.
- For a full restart, run
  `ps -o args= -p <pid> | grep -q ' supervise' && kill <pid>` with the pid
  `check_setup` shows, then `ensure_setup`. The next supervisor adopts the
  running workers.
- Stuck (no tick for over 60 seconds): read `supervise.log`, stop it with the
  `kill` command `check_setup` gives, then run `ensure_setup`. `-restart`
  can't help, since the stuck supervisor would have to run it.
- Out of date: the checks name each difference and its fix
  ([internals](internals.md#the-supervisor-fingerprint)). A changed build
  needs `-restart`. Changed settings need a full restart.
- To run `ak supervise` yourself, start `ak mcp-captain -no-autostart`.
  `ak supervise -h` lists its flags.

## Running it daily

Set these variables where your assistant starts.
[Configuration](configuration.md) has the full list.

- `AK_ALLOW_UNVERIFIED=1` lets workers run a harness version outside the
  verified list. A newer patch of the newest Claude Code or Copilot CLI runs
  without it, with a warning. [Configuration](configuration.md) lists the
  verified versions.
- `AK_MAX_LIVE=4` caps live lanes (default 20). Free room on the host also
  gates starts ([internals](internals.md#the-launch-gate)).
- Leave `MCP_TOOL_TIMEOUT` unset, or above 1740000 (29 minutes, in ms),
  since `wait_attention` can block that long.
- `AK_NOTIFY_CMD=...` runs a command for each new attention item, with the
  item's JSON on stdin. See [notifications](attention.md#notifications).
- For a Linux desktop notification, use
  `jq -r "(.title // .text)" | xargs -0 notify-send agent-kernel`.
- For your phone, use `jq -r "(.title // .text)" | curl -s -d @- https://ntfy.sh/<topic>`
  with [ntfy](https://ntfy.sh). Item text can hold a worker's words, so use
  a private topic.

Watch with `ak attention -wait`, or the blocking `wait_attention`
([attention](attention.md)).

With two GitHub accounts, log both in with `gh auth login`. Then set the
account per repo (`ak repo add -path DIR -account LOGIN`) or per
[workspace](repos.md#github-account). The account applies to HTTPS remotes.
An SSH remote pushes with whatever key SSH picks. For renames, see
[repos](repos.md#renamed-repos-and-accounts).

The kernel never merges, so merging stays yours. A `pr` lane follows its PR
([internals](internals.md#following-a-pr)). For a lane it doesn't follow,
you can set a repo to tell you about red CI, conflicts, reviews and a PR ready to merge
([reading the PR](checks-and-review.md#reading-the-pr-after-delivery)).

## Without the plugin

`ak mcp-captain` serves on stdio and needs no token. It refuses to run inside a worker.

```sh
CGO_ENABLED=0 go build -o ~/.local/bin/ak ./cmd/ak
claude mcp add -s user agent-kernel -- ak mcp-captain
copilot mcp add agent-kernel -- ak mcp-captain
```

For another home, add `-e AK_HOME=...` (claude) or `--env AK_HOME=...` (copilot).
[Internals](internals.md#whats-in-ak_home) lists what the home holds.
