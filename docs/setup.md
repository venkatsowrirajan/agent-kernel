# Setup details

One call does most setup: `ensure_setup` in chat, `ak ensure` in a shell.
Stuck? [Troubleshooting](troubleshooting.md).

## One-step setup: ensure_setup and ak ensure

Safe any time. In order, it:

1. Runs the [checks below](#what-check_setup-checks).
2. Builds `ak` into `$AK_HOME/bin` if missing or stale
   (waits 4 min chat, 15 shell. Rerun picks up a running build).
   With `AK_BIN` set, or no launcher, builds nothing.
3. Starts the supervisor if none runs and checks pass.
   Never under `ak mcp-captain -no-autostart`. Stuck or stale: `needs you`.
4. Starts the dashboard if none it started is serving.
   Login address in `$AK_HOME/dash.log`, fresh one from `ak dash login`
   ([dash](cli.md#dash)). `-no-dash` (`no_dash`) skips it.

Steps return `ok`, `fixed` or `needs you` (fix only you can do:
installs, `gh auth login`, harness login or version).
It never installs packages, changes logins, edits profiles,
or installs a service. Exit 0 if all pass. Rerun changes nothing.

### What check_setup checks

- Pre-build: Go, source, build, writable `AK_HOME`, executable `AK_BIN`.
- After: git, tmux, `AK_MAX_LIVE`, Claude Code version, worker login,
  supervisor state, `gh` (logged out: warning only).
- `ak doctor` adds repos below the
  [quality floor](checks-and-review.md#the-floor-report).
- A failing needed check blocks supervisor start and submits.
- `live: true` sends a test prompt. It costs a model call.

## Worker login

Workers log in the way you do. Claude Code is the default harness.

- Login variables come only from the supervisor's environment.
  With the plugin, that is your assistant's. After a login change,
  restart both, assistant first from a shell with the new login
  ([supervisor](#the-supervisor)).
- Values never touch disk. Workers can still read their own login.
  Mechanism: [internals](internals.md#how-workers-get-their-login).
- `AK_PASS_ENV=MY_TOKEN,OTHER_*` adds variables.
  Workers run with `DISABLE_AUTOUPDATER=1`.

### Claude Code workers

Passed: `ANTHROPIC_*`, `CLAUDE_CODE_OAUTH_TOKEN`, `CLAUDE_CONFIG_DIR`,
`CLAUDE_CODE_USE_*` (Bedrock, Vertex, Foundry), cloud and proxy
variables. Full list: `DefaultPassEnv`, `internal/adapter/claude/env.go`.
Missing `AK_CLAUDE` (default `claude`) stops the supervisor only if
Claude Code is the default or `AK_CLAUDE` is set.

### Copilot CLI workers

- Token order: `COPILOT_GITHUB_TOKEN`, `GH_TOKEN`, `GITHUB_TOKEN`,
  then saved `copilot login` (`copilot help environment`).
- Passed: `COPILOT_GITHUB_TOKEN`, `COPILOT_HOME`, `COPILOT_CACHE_HOME`,
  `COPILOT_GH_HOST`, `GH_HOST`, proxy variables.
- `GH_TOKEN` and `GITHUB_TOKEN` are left out. They usually can push.
  A tmux server or hc core started with them still hands them over.
- Safer: fine-grained "Copilot Requests" token in
  `COPILOT_GITHUB_TOKEN` (untried).
- Pre-launch check: nonexistent model, about 3 seconds, no model
  request, refusals uncached. No answer in 30 seconds: launch proceeds.
- Bad login: `worker not logged in: <why>`, reason names the fix.
- `AK_HARNESS=copilot`: setup checks Copilot. Others check at launch.

### agy and muse workers

- `agy`: sign in yourself first. No key needed, proxy variables only.
  Login is not checked before launch.
- `muse`: experimental `muse-cli`. Claude Code login variables,
  checked by `muse-cli auth status`. See [muse-cli](muse-cli.md).

### Launchers

Set `AK_CLAUDE=/path/to/launcher` (local proxy, then execs `claude`).
Nothing to copy from your shell. Hooks and `--resume` work.
Its API key and any launcher-side upgrade are unchecked.

### When a worker can't log in

Lane fails at once (`worker not logged in: <why>` and kin),
shown in status, attention and notify. No nudge or relaunch.

- Pre-launch `claude auth status`. [Skills pack](skills.md) lanes have
  their own config dir, so stored `claude /login` is checked separately.
- Unanswered new-key prompt in `~/.claude.json` refuses launch.
  Run `claude` (or the launcher) once and answer.
- Rejected key, blocked account, billing, `model_not_found`: fix via
  Claude Code or provider. Ignore message steps or links.
  A worker can write them.
- Login prompt at 120-second grace check, or at idle check: fails.
- Missing model: `--model` only if lane, repo, workspace,
  `AK_CLAUDE_MODEL` or `AK_MODEL` names one
  ([configuration](configuration.md#harness-and-model-selection)).
- Cloud credentials: transient, nudged. Parks only if the error stays
  on screen after nudges and last turn ended `cloud_credential_error`.
  Refresh, `resume_lane` (parked reviewer: `retry_lane`).
- `submit_task` will not queue if it would start a supervisor whose
  workers cannot log in. Running supervisor: queues, warns.

## The plugin's launcher

`plugins/agent-kernel/scripts/ak-mcp` tries `AK_BIN`, `$AK_HOME/bin`,
PATH `ak`, then builds from `AK_SRC` (plugin checkout or clone)
with `AK_GO` if set.

While building, one `check_setup` tool reports progress
(after `AK_LAUNCH_WAIT`, default 5). Full tools appear mid-session.
Old bash: hand-over waits for next `check_setup`.

Rebuilds serve next session. Running supervisor keeps its build.
Five builds kept. Failure or no Go: `check_setup` names the fix.
Clone use: `claude --plugin-dir plugins/agent-kernel` (or `copilot`).

## Updating the plugin

Claude Code loads its install-time copy, not the marketplace clone.
Pulling the clone changes nothing:

```
claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user
```

Then `/reload-plugins` or new session. Rebuilt `ak`: `/mcp reconnect`.
Every commit updates (no `version`). Checks warn when behind.
factory-captain is unneeded. Remove if present:
`claude plugin uninstall factory-captain@software-factory-skills -s user`.

## Captain mode and the SessionStart hook

`claude --agent agent-kernel:captain` delegates to lanes.
Tools: agent-kernel, Read, Grep, Glob, read-only integrations.
No Edit, Write, Bash. No Copilot captain.

- Per [workspace](workspaces.md):
  `AK_WORKSPACE=work claude --agent agent-kernel:captain`,
  or start in a workspace dir.
- Servers assumed named `slack`, `jira`, `linear`, `datadog`.
  Else copy `plugins/agent-kernel/agents/captain.md` to
  `~/.claude/agents/` and rename the server parts.
- SessionStart adds routing rule and notes, never builds `ak`.
  Copilot uses its prompt hook instead, and needs
  `--allow-all-mcp-server-instructions`. Hooks stay silent in
  workers and [judge](checks-and-review.md#the-judge) lanes.

### What stays inline

Chat, status, lanes, small read-only questions, captain-only
servers or credentials, non-repo work, fast debugging.
"Is CI green" gets a report lane. Waiting blocks in `wait_attention`.

### Compaction

Summaries keep chat-only facts. After: state snapshot, watch command,
under 9,000 characters. Copilot: next prompt, no watch line.

### The two modes and the banner

| Mode | Starts | Banner says |
|---|---|---|
| Captain | `claude --agent agent-kernel:captain` | work goes to lanes, cannot merge, push, run commands |
| Full | plain `claude`/`copilot` with plugin | routing on, can merge and run commands |

Not `ak mode`. Copies count only if named `captain`.
Copilot: no banner, use status line.

### The status line

`ak statusline`: `ak: captain, 2 need you`, `ak: full`,
`ak: captain@work, 2 need you`. Read-only.
Detail: [internals](internals.md#the-status-line-command).

In `~/.claude/settings.json` (full path if needed):

```json
{ "statusLine": { "type": "command", "command": "ak statusline" } }
```

Copilot: `~/.copilot/settings.json`, `ak statusline copilot`,
`"refreshInterval": 30` (`copilot help config`).

## Herdr Core backend

`AK_SESSION_BACKEND=hc` (or `ak supervise -session-backend hc`)
uses Herdr Core terminals, not tmux. Needs `hc` on PATH or `AK_HC`.
Tested on hc 0.1.15. tmux is default.

Own core, yours untouched. It outlives the supervisor.
`ak show <lane>` prints attach. Detach ctrl+\, watch `--observe`.
Workers inherit core environment. Core needs: `AK_HC_ENV`
(can break launchers). More: [configuration](configuration.md).

Gaps: nudges and steer confirmed only on tmux, login only on fake `hc`.
Stop core: `HC_SESSION=ak-… hc server stop`.
Shared `AK_HC_SESSION` can collide. App hides the core.
Use [Herdr board](internals.md#on-herdr): `ak board on -target herdr`.

## The skills

Seven: `agent-kernel` (lanes), `agent-kernel-bearings` (state),
`agent-kernel-catch-up` (changes), `agent-kernel-away` (afk modes),
`agent-kernel-memory` (notes), `agent-kernel-stow` (session digest),
`agent-kernel-setup` (ensure, asks before installs, clones,
supervisor stops, live login checks).

## The supervisor

First submit starts it, as do lane-changing tools.
Read-only tools do not. It inherits the assistant's environment.

### Upgrading

`ak upgrade` fast-forwards source, backs up `ak.db`, rebuilds,
restarts supervisor and dash. Refuses mid-lane unless `-force`,
and on newer-stamped databases. `-n` reports only.
Rerun after failure. Skills update via plugin update, not this.

### Restarting, stuck, out of date

- Newest build: `ak supervise -restart` or SIGUSR1.
  Keeps pid, environment, workers.
- Go back: point `$AK_HOME/bin/ak` at previous `ak.<time>.<pid>`.
- Full restart: `ps -o args= -p <pid> | grep -q ' supervise' && kill <pid>`
  (pid from `check_setup`), then `ensure_setup`.
- Login change: restart assistant first, from a shell with it.
- Stuck (tick over 60s): `supervise.log`, checked `kill` from
  `check_setup`, `ensure_setup`. `-restart` cannot help.
- Out of date: checks name each diff and fix
  ([internals](internals.md#the-supervisor-fingerprint)).
  Build: `-restart`. Settings: full restart.
- Own supervisor: `-no-autostart`. Flags: `ak supervise -h`.

## Running it daily

Set variables where your assistant starts.
Full list: [configuration](configuration.md).

- `AK_ALLOW_UNVERIFIED=1` only outside verified versions there.
- `AK_MAX_LIVE=4` caps lanes (default 20).
  Host room gates starts ([internals](internals.md#the-launch-gate)).
- `MCP_TOOL_TIMEOUT` unset or above 1740000.
- `AK_NOTIFY_CMD=...` pushes item JSON on stdin. Private topic only.
  See [notifications](attention.md#notifications).

Watch with `ak attention -wait`, or blocking `wait_attention`
([attention](attention.md)). Two GitHub accounts: set per repo
(`ak repo add -path DIR -account LOGIN`) or
[workspace](repos.md#github-account). HTTPS only.
Renames: [repos](repos.md#renamed-repos-and-accounts).

ak never merges. `pr` lanes follow PRs
([internals](internals.md#following-a-pr)).

## Without the plugin

`ak mcp-captain` on stdio. No token. Refuses inside a worker.

```sh
CGO_ENABLED=0 go build -o ~/.local/bin/ak ./cmd/ak
claude mcp add -s user agent-kernel -- ak mcp-captain
copilot mcp add agent-kernel -- ak mcp-captain
```

Another home: `-e AK_HOME=...` (claude), `--env AK_HOME=...` (copilot).
Contents: [internals](internals.md#whats-in-ak_home).
