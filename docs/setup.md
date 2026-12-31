# Setup details

Most setup is one call: `ensure_setup` in chat, or `ak ensure` in a shell. This page first covers what that call does, then the parts you set by hand. When something looks wrong, start with [troubleshooting](troubleshooting.md).

## One-step setup: ensure_setup and ak ensure

`ensure_setup` (or `ak ensure` from a shell) takes a machine from "plugin installed" to "agent-kernel working" in one call, and it's safe to run any time. In order, it:

1. Runs the same checks as `check_setup` ([listed below](#what-check_setup-checks)).
2. Builds `ak` into `$AK_HOME/bin` if it's missing or older than the plugin's source. It builds through the launcher, as the plugin does. It waits up to 4 minutes from chat and 15 from a shell. A build still running after that carries on. Run ensure again to pick it up. With `AK_BIN` set, or no plugin launcher found, it builds nothing.
3. Starts the supervisor if none is running. It won't start one while a check it needs fails. It also never starts one under an `ak mcp-captain -no-autostart` server. A running supervisor that's [stuck or out of date](#the-supervisor) comes back `needs you`, with how to restart it. Ensure doesn't restart it itself.
4. Starts the dashboard (`ak dash`) as its own process if none it started is serving. Its first one-time login address is in `$AK_HOME/dash.log`, and `ak dash login` prints a fresh one ([dash](cli.md#dash)). `-no-dash` (`no_dash` for the tool) skips it.

Each step comes back `ok`, `fixed` or `needs you`. A `needs you` line carries the exact fix for what only you can do: installing Go, git, tmux or the harness, `gh auth login`, a harness login, or an unverified harness version. It never installs packages, changes logins, edits shell profiles or installs a service. It exits 0 when every step is `ok` or `fixed`, and `ak ensure -json` prints `{"ready": ..., "steps": [...]}`. A second run on a machine it fixed changes nothing.

## What check_setup checks

`check_setup` says what's missing, with a fix for each problem. Until `ak` is built that's whatever stops the build: no Go, no source, a failed build, an `AK_HOME` it can't write to, or an `AK_BIN` that isn't executable. After that it checks git, tmux, `AK_MAX_LIVE`, Claude Code and its version, whether a worker would be logged in, whether a running supervisor is [stuck or out of date](#the-supervisor), and `gh`. A `gh` that isn't logged in is only a warning, since `gh`'s own check can fail while PRs still work. `ak doctor` runs the same checks, then lists registered repos below the [quality floor](checks-and-review.md#the-floor-report).

No tool starts the supervisor while a check it needs is failing, and a submit in that state is refused with nothing queued. `check_setup` with `live: true` also sends one small test prompt, which costs a model call.

## The plugin's launcher

The plugin's MCP server is a launcher script (`plugins/agent-kernel/scripts/ak-mcp`). It finds an `ak` binary or builds one. It looks in this order:

1. `AK_BIN`
2. The build it keeps in `$AK_HOME/bin`
3. `ak` on PATH
4. A new build from `AK_SRC`, using `AK_GO` if set. `AK_SRC` is the checkout the plugin sits in, or the marketplace clone Claude Code or Copilot CLI keeps.

An `ak` on PATH serves only until the plugin has built its own.

While it builds, the assistant sees a single `check_setup` tool that says what's going on. The launcher waits `AK_LAUNCH_WAIT` seconds (default 5) for a first build before it serves that one-tool server. When the build finishes, it hands the session over to the real server and the full tool set shows up mid-session. With bash older than 4, like macOS's `/bin/bash`, the hand-over waits for the next `check_setup` call.

When the source changes, the launcher builds a new `ak` in the background and the next session runs it. A running supervisor keeps the build it started with until you restart it. The launcher keeps the five newest builds, so a supervisor that outlives more rebuilds than that loses its binary. If a rebuild fails, or there's no Go, `check_setup` warns and names the fix.

From a clone, `claude --plugin-dir plugins/agent-kernel` or `copilot --plugin-dir plugins/agent-kernel` loads the plugin without installing it.

## Updating the plugin

Claude Code doesn't load the plugin from its marketplace clone. It loads the copy it made at install time (the `installPath` in `plugins/installed_plugins.json` under `$CLAUDE_CONFIG_DIR`, default `~/.claude`), so pulling the clone changes nothing. To get a merged change into your sessions, run:

```
claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user
```

You don't need factory-captain from the software-factory-skills marketplace anymore. The captain's `skill` tool serves the captain skills from the pinned skills pack. If you still have it installed, you can remove it:

```
claude plugin uninstall factory-captain@software-factory-skills -s user
```

Then run `/reload-plugins` or start a new session. If `ak` was rebuilt too, run `/mcp reconnect` so the session talks to the new server.

The agent-kernel plugin's `plugin.json` has no `version`, so Claude Code versions it by commit SHA and every new commit updates. `ak doctor` and `check_setup` warn when the installed copy is behind the clone, and give the update command. When factory-captain is still installed, they say it's optional and give the uninstall command.

## Captain mode and the SessionStart hook

`claude --agent agent-kernel:captain` starts a captain session, one that hands repo work to lanes. Its tools are the agent-kernel tools, Read, Grep and Glob, plus read-only Slack, Jira, Linear and Datadog tools. It has no Edit, Write or Bash, so it can't fall back to editing inline. With [workspaces](repos.md#workspaces), start one captain per workspace, as in `AK_WORKSPACE=work claude --agent agent-kernel:captain`. A session started in one of a workspace's dirs serves that workspace without it.

The integration tools assume MCP servers named `slack`, `jira`, `linear` and `datadog`. For other names, copy `plugins/agent-kernel/agents/captain.md` to `~/.claude/agents/`, rename it and change the server part of each tool name.

The plugin's SessionStart hook adds the routing rule and your notes to every session. It runs on startup, resume, clear and compaction, and uses the `ak` that's already built. It never builds one.

Copilot CLI ignores that hook's context. So under Copilot, the plugin's `userPromptSubmitted` hook adds the same text on the first prompt, and on the first prompt after a compaction. It keeps a marker per session in `$AK_HOME/session-context`. A failed write leaves no marker, so the next prompt tries again.

Neither hook prints anything inside a lane's worker or a [judge](checks-and-review.md#the-judge) lane.

Copilot CLI leaves out the agent-kernel server's MCP instructions. Start it with `--allow-all-mcp-server-instructions` to keep them.

### What stays inline

A captain keeps these for itself and sends everything else to a lane:

- Chat, status and managing lanes: submit, answer, steer, clean up, memory notes.
- Small read-only questions, like a few file reads or "what does this function do".
- Work that needs its own MCP servers or credentials. Claude Code workers get only the ak server, so the captain reads Slack, Jira, Linear or Datadog and puts what the task needs in the brief.
- Work outside a repo, since a lane needs a local checkout with an `origin`. The captain can't edit, so it tells you what to change.
- Fast interactive debugging, where a lane's start-up gets in the way.

It has limits. It can't answer "is CI green on that PR" itself, so it offers a report lane. With no shell it waits for news with the blocking `wait_attention`, so it watches only while you agree to wait, and `AK_NOTIFY_CMD` covers the rest. Copilot CLI has its own agents, and the plugin doesn't ship a captain for it.

### Compaction

Long captain sessions compact a lot, and the kernel already stores most of what a summary used to carry. So the plugin handles both ends:

- **Before.** On Claude Code, the PreCompact hook tells a captain session's summary to keep what lives only in the chat (your decisions and answers not saved anywhere yet, reasoning in progress, what the session promised you) and to drop tool output and anything `bearings` can read again. A full session's hook prints nothing.
- **After.** The SessionStart hook adds a short snapshot of the kernel's state, the Your call items and the lanes underway, between the routing rule and your notes. A captain session also gets the attention cursor and the watch command to start again.

The whole text stays under 9,000 characters, and your notes are fitted first. When something doesn't fit, it ends with a line to call `bearings` or `list_memory` for the rest. Copilot CLI has no hook after a compaction and can't change its summary, so there the snapshot comes on the first prompt after it, without the watch line.

### The two modes and the banner

A session with the plugin runs in one of two modes, and Claude Code shows which in a line at start, resume, `/clear` and compaction. This is a different thing from `ak mode`, which says whether you're present or away.

- **Captain session**, started with `claude --agent agent-kernel:captain`: `agent-kernel: captain session. Work goes to lanes. This session can't merge, push or run commands.`
- **Full session**, plain `claude` or `copilot` with the plugin. That's the default. Routing is on and the session keeps all its tools: `agent-kernel: full session. Routing is on, and this session can also merge and run commands.`

A copy of `captain.md` in `~/.claude/agents/` counts as a captain only while it keeps the name `captain`. Copilot CLI shows you nothing a plugin hook prints, so there's no banner under Copilot. Use the status line there.

### The status line

`ak statusline` keeps the mode in view all session and adds how many items need you, the count `ak attention` lists:

```
ak: captain, 2 need you
ak: full
```

A session bound to a [workspace](repos.md#workspaces) shows its name, as in `ak: captain@work, 2 need you`, and counts only that workspace's items. The command only reads, and shows the mode alone if the database is slow or can't be read. [Internals](internals.md#the-status-line-command) has how it picks the workspace.

A plugin can't set the status line, so add it to `~/.claude/settings.json` yourself (with the full path to `ak`, such as `~/.agent-kernel/bin/ak`, if it isn't on PATH):

```json
{
  "statusLine": { "type": "command", "command": "ak statusline" }
}
```

If you already have a status line command, have it print both. The command gets the status line JSON on stdin, so save it and pass it to each. The separator shows only when `ak` printed something:

```json
{
  "statusLine": {
    "type": "command",
    "command": "in=$(cat); a=$(printf '%s' \"$in\" | ~/.claude/statusline.sh); b=$(printf '%s' \"$in\" | ak statusline); echo \"$a${b:+ | $b}\""
  }
}
```

Copilot CLI has the same kind of status line (`statusLine` in `~/.copilot/settings.json`, see `copilot help config`). Its input doesn't name the session's agent, so use `ak statusline copilot`, which leaves the mode out. Copilot reruns the command only on session events unless you set `refreshInterval`, so set it to keep the count fresh:

```json
{
  "statusLine": { "type": "command", "command": "ak statusline copilot", "refreshInterval": 30 }
}
```

## Herdr Core backend

`AK_SESSION_BACKEND=hc` (or `ak supervise -session-backend hc`) starts new runs as Herdr Core terminals instead of tmux windows. You need `hc` on PATH or `AK_HC` pointing at it. We built and tested against hc 0.1.15, and tmux stays the default.

The kernel runs its own core session, named `ak-` plus 8 hex digits from a hash of `AK_HOME`, and never touches yours. The core keeps running after the supervisor exits, so workers survive a restart as they do on tmux. Each run records its backend, so after you switch, old runs are adopted or stopped through the backend that launched them. `ak show <lane>` prints the attach command. Detach with ctrl+\, or add `--observe` after `attach` to watch without typing.

Workers inherit the core's environment. If reaching the core needs environment of its own, like a lab core's XDG dirs, put it in `AK_HC_ENV`. That can break a launcher that keeps state under those dirs, such as one that keeps a proxy key under `XDG_CONFIG_HOME`, so run one only on a core whose environment matches its usual one, or use tmux. The other variables are in [configuration](configuration.md).

Gaps: nudges and the steer message have been confirmed landing only on tmux, and login pass-through on hc has run only against a fake `hc`. Nothing stops the kernel's core (`HC_SESSION=ak-… hc server stop` does). Two homes sharing one core through `AK_HC_SESSION` can collide on terminal names. The Herdr app doesn't show the kernel's private core, so turn on the [Herdr board](internals.md#on-herdr) with `ak board on -target herdr` to see the workers there.

## The skills

The plugin brings seven skills:

- `agent-kernel` tells the model how to drive lanes.
- `agent-kernel-bearings` shows the current state. It takes pending decisions one at a time.
- `agent-kernel-catch-up` briefs you on what changed.
- `agent-kernel-away` maps "I'm going afk", "quiet mode" and "I'm back" to `set_mode`.
- `agent-kernel-memory` saves, reviews and tidies notes.
- `agent-kernel-stow` sweeps a session into memory and todos. It does this through one memory digest that you answer once, at stow or once a day.
- `agent-kernel-setup` runs `ensure_setup` and explains each `needs you` item. It fixes what it can, and asks before it installs Go, clones the source, stops a supervisor or runs a live login check.

## The supervisor

The first submit starts a supervisor in the background, and so does any other tool that lists or changes lanes (`show_lane`, `recent_events` and `check_setup` don't). It runs outside the assistant's process tree, because Copilot CLI kills an MCP server's children when it exits. It takes the environment of the assistant that starts it.

**Upgrading.** `ak upgrade` does the whole upgrade in one step:

1. It fast-forwards the source the plugin builds from. That is `AK_SRC`, else the clone named in `$AK_HOME/bin/ak.stamp`.
2. It backs up `ak.db` to a file next to it and prints the backup's path.
3. It rebuilds `$AK_HOME/bin/ak`.
4. It restarts the supervisor in place and restarts `ak dash`.

It refuses to run:

- while a lane is running or verifying, unless you pass `-force`.
- on a database a newer `ak` stamped.

It fails if the launcher built from any other checkout or commit, or if the new supervisor didn't stamp the generation the new build writes. It reports the database's schema generation before and after. At the end it prints the old and new build commits, the schema change, the backup path, the supervisor's pid and the dash address.

`ak upgrade -n` fetches the source and only reports what would change, including whether the database needs a migration. `ak doctor` shows the same schema check: `up to date`, `migration needed (N -> M)`, or `database is newer than this build`. After a failure, run `ak upgrade` again. Each step it already did is a no-op.

`ak upgrade` doesn't update the plugin's skills. `claude plugin update` and `copilot plugin update` do that.

To move the supervisor onto the newest build in `$AK_HOME/bin` by hand, run `ak supervise -restart` (or send it SIGUSR1). It replaces itself with the new build, keeping its pid, environment and workers, and goes back to the old one if the new one can't start. A build that crashes later leaves the supervisor down until the next tool call starts it again. To go back by hand, point `$AK_HOME/bin/ak` at the previous `ak.<time>.<pid>` file next to it. `ak backup` writes a consistent copy of `ak.db` if you want one first.

For a full restart, stop it with `ps -o args= -p <pid> | grep -q ' supervise' && kill <pid>`, using the pid `check_setup` shows, then run `ensure_setup` (or `ak ensure`). Its workers keep running and the next supervisor adopts them. After a login or environment change, restart the assistant from a shell that has the change first, since the new supervisor takes the assistant's environment.

**Is it stuck?** `check_setup` warns when the supervisor's last finished tick is over 60 seconds old (or three tick intervals with a long `-interval`). Read `supervise.log`, then stop it with the start-time-checked `kill` `check_setup` gives and start a new one with `ensure_setup`. `ak supervise -restart` doesn't help, since the stuck supervisor would have to do it. `ak doctor -json` marks this with `stuck` on the `supervisor` check.

**Is it out of date?** At start the supervisor records a fingerprint of its build and the settings it keeps for life ([internals](internals.md#the-supervisor-fingerprint) lists them). `check_setup`, `ak doctor` and `ensure_setup` compare it with what a supervisor started now would get, and name each difference with one fix. When only the plugin's build changed, the fix is `ak supervise -restart`. Changed settings need a full stop and start, since `-restart` keeps the old environment. A supervisor from an older `ak` recorded no fingerprint, so the check can't tell, and a restart is optional.

Pass `-no-autostart` to `ak mcp-captain` if you'd rather run `ak supervise` yourself. `ak supervise` takes flags matching the environment variables (`-claude`, `-copilot`, `-agy`, `-gh`, `-harness`, `-pass-env`, `-session-backend`, `-notify-cmd`, `-allow-unverified`), plus `-interval` (default 2s), `-max-live` (default `AK_MAX_LIVE`, else 20), `-max-checks` (default `AK_MAX_CHECKS`, else 3), `-follow-every` (how often a followed PR is read), and the `-deliver-timeout`, `-prep-timeout`, `-notify-timeout` and `-restart-wait` limits. `ak supervise -h` has their defaults.

## Running it daily

Set these in the shell profile that starts your assistant, since the supervisor it starts takes that environment:

- `export AK_ALLOW_UNVERIFIED=1` only if your harness version is outside what the kernel runs on its own. On its own it runs the verified versions below. For Claude Code and Copilot CLI it also runs a newer patch of the newest one, such as 2.1.358 when 2.1.351 is verified, with a warning in `check_setup` and in each lane's status. Without this setting, the kernel refuses any other version.
- The verified versions are Claude Code 2.1.332, 2.1.349 and 2.1.351, Copilot CLI 1.0.123-2, agy 1.2.0 and 1.2.1, and muse-cli 0.1.0.
- `export AK_MAX_LIVE=4` (or whatever suits you) to change how many lanes run at once. The default is 20, and a review lane counts. Below that cap the kernel also waits for the host to have room ([the launch gate](internals.md#the-launch-gate)).
- Leave `MCP_TOOL_TIMEOUT` unset, or keep it above 1740000 (29 minutes, in milliseconds), since `wait_attention` can block that long.
- `export AK_NOTIFY_CMD=...` to get a push on your phone or desktop when something needs you and no session is open. The supervisor runs it for each new attention item, with the item as JSON on stdin. `jq -r "(.title // .text)" | xargs -0 notify-send agent-kernel` gives a Linux desktop notification, and `jq -r "(.title // .text)" | curl -s -d @- https://ntfy.sh/<your private topic>` a phone one through [ntfy](https://ntfy.sh). Item text can hold a worker's words and repo names, so use a private topic. See [notifications](attention.md#notifications).

**Hearing back.** After a submit, a captain with a shell watches with `ak attention -wait` in the background and tells you when something needs you, so the chat stays free. A captain with no shell uses the blocking `wait_attention`, so ask it to wait only when you mean to ([attention](attention.md)).

**Two GitHub accounts?** The supervisor pushes and opens PRs with gh's active account, unless a repo or its workspace names another. Log both in with `gh auth login` and set the account per repo (`ak repo add -path DIR -account LOGIN`) or per workspace ([GitHub account](repos.md#github-account)). The account applies to HTTPS remotes. An SSH remote pushes with whatever key SSH picks.

Renamed your repo or account? See [renamed repos](repos.md#renamed-repos-and-accounts).

ak never merges, so that's still yours. A `pr` lane follows its PR by default and sends review comments, red CI and conflicts back to its worker ([following a PR](internals.md#following-a-pr)). For a lane it doesn't follow, a repo can have it tell you about red CI, conflicts, reviews and a PR that's ready to merge ([reading the PR](checks-and-review.md#reading-the-pr-after-delivery)).

## Without the plugin

The tools come from `ak mcp-captain`, an MCP server on stdio. It acts as whoever runs it, so it needs no token. It refuses to run inside a lane's worker (`AK_TOKEN` set). Build `ak` and register it yourself:

```sh
CGO_ENABLED=0 go build -o ~/.local/bin/ak ./cmd/ak
claude mcp add -s user agent-kernel -- ak mcp-captain
copilot mcp add agent-kernel -- ak mcp-captain
```

To use another home, add `-e AK_HOME=...` to `claude mcp add` or `--env AK_HOME=...` to `copilot mcp add`. [Internals](internals.md#whats-in-ak_home) lists what's in it.
