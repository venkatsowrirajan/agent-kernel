# Setup details

## The plugin's launcher

The plugin's MCP server is a launcher script (`plugins/agent-kernel/scripts/ak-mcp`) that finds an `ak` binary or builds one. It looks in this order: `AK_BIN`, the build it keeps in `$AK_HOME/bin`, `ak` on PATH, then a new build from `AK_SRC` (the checkout the plugin sits in, or the marketplace clone that Claude Code or Copilot CLI keeps), using `AK_GO` if set. An `ak` on PATH serves only until the plugin has built its own.

While it builds, the assistant sees a single `check_setup` tool that says what's going on. The launcher waits `AK_LAUNCH_WAIT` seconds (default 5) for a first build before serving that stub. When the build finishes, it hands the session over to the real server and tells the client its tool list changed, so the full tool set shows up mid-session. With bash older than 4, like macOS's `/bin/bash`, the hand-over waits for the assistant's next call to `check_setup`.

When the source changes, the launcher builds a new `ak` in the background and the next session runs it. A supervisor that's already running keeps the build it started with, for its workers and hooks too, until you restart it. The launcher keeps the five newest builds, so a supervisor that outlives more rebuilds than that loses its binary. If a rebuild fails, or the source changed and there's no Go, `check_setup` warns and names the fix.

From a clone, `claude --plugin-dir plugins/agent-kernel` or `copilot --plugin-dir plugins/agent-kernel` loads the plugin without installing it.

## Updating the plugin

Claude Code doesn't load the plugin from its marketplace clone. It loads a copy it made at install time, at the `installPath` in `plugins/installed_plugins.json` under `$CLAUDE_CONFIG_DIR` (default `~/.claude`). Pulling the clone leaves that copy as it was. To get a merged change into your sessions, run:

```
claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user
```

If you also have factory-captain from the software-factory-skills marketplace, update it the same way:

```
claude plugin marketplace update software-factory-skills && claude plugin update factory-captain@software-factory-skills -s user
```

Then run `/reload-plugins`, or start a new session. If `ak` was rebuilt too, run `/mcp reconnect` so the session talks to the new server.

The agent-kernel plugin's `plugin.json` has no `version`, so Claude Code versions it by commit SHA and `claude plugin update` copies every new commit. With a fixed version it said "already at the latest version" and copied nothing. factory-captain keeps its release version, so it updates once per release.

`ak doctor` and `check_setup` include a `plugin` check. It warns when the installed agent-kernel files differ from the clone's `plugins/agent-kernel`, naming up to 3 of the paths, or when the installed factory-captain version differs from the clone's. Its fix gives the update command for each plugin that's behind. `ensure_setup` shows that fix too, but never blocks on it. The check only reads files. With no `installed_plugins.json` there's no check.

## Captain mode and the SessionStart hook

`claude --agent agent-kernel:captain` starts a session as a captain: it delegates repo work to lanes. Its tools are the agent-kernel tools, Read, Grep and Glob, plus read-only Slack, Jira, Linear and Datadog tools, with no Edit, Write or Bash, so it can't fall back to editing inline. `TestToolList` (`internal/captain/captain_test.go`) checks that list. With [workspaces](workspaces.md), start one captain per workspace, each with `AK_WORKSPACE` naming it, as in `AK_WORKSPACE=mai claude --agent agent-kernel:captain` and `AK_WORKSPACE=oss claude --agent agent-kernel:captain`. A session started in a directory under a workspace's dirs serves that workspace without it. Its integration tools assume MCP servers named `slack`, `jira`, `linear` and `datadog`. For other names, copy `plugins/agent-kernel/agents/captain.md` to `~/.claude/agents/`, give it another name and change the server part of each tool name.

The plugin's SessionStart hook (`hooks/hooks.json`) adds the routing rule and your notes to every session on startup, resume, clear and compaction. It runs an `ak` that's already there, in the launcher's order, and never builds one. Copilot CLI ignores that hook's context, so under Copilot the plugin's `userPromptSubmitted` hook adds the same text on a session's first prompt and on the first prompt after a compaction. Claude Code doesn't run that hook. Copilot also leaves out the agent-kernel MCP server's instructions unless you start it with `--allow-all-mcp-server-instructions`.

### What stays inline

A captain keeps these for itself and sends everything else to a lane:

- Chat, status and managing lanes: submit, answer, steer, clean up, memory notes.
- Small read-only questions, like a few file reads or "what does this function do".
- Work that needs its own MCP servers or credentials. Claude Code workers get only the ak server, so the captain reads Slack, Jira, Linear or Datadog and puts what the task needs in the brief.
- Work outside a repo, since a lane needs a local checkout with an `origin`. The captain can't edit, so it tells you what to change.
- Fast interactive debugging, where a lane's start-up gets in the way.

It has limits. It can't answer "is CI green on that PR" itself, so it offers a report lane. With no shell, it waits for news with the blocking `wait_attention`, so it watches only while you agree to wait, and `AK_NOTIFY_CMD` covers the rest. Plugin agents can't bring their own hooks or MCP servers, so the plugin's hook and server cover that. Copilot CLI has its own agents, and the plugin doesn't ship a captain for it.

### Compaction

Long captain sessions compact a lot, and the kernel already stores most of what a summary used to carry by hand. So the plugin handles both ends of a compaction:

- **Before.** On Claude Code, the plugin's PreCompact hook (manual and auto) prints a short note that Claude Code adds to the summary's instructions. It tells the summary to keep what lives only in the chat: decisions and answers you gave that aren't saved anywhere yet, reasoning still in progress, and what the session promised you. And it tells it to drop tool output, findings already stored in lanes, and anything `bearings` can read again. Only a captain session gets this note. A full session does repo work inline and still needs its tool output and PR status, so its hook prints nothing and Claude Code summarizes as usual.
- **After.** When the SessionStart hook runs for a compaction, it adds a short snapshot of the kernel's state between the routing rule and your notes: the Your call items and the lanes underway. A captain session (`--agent agent-kernel:captain`) also gets the attention cursor and the exact watch command to start again. A full session doesn't, so the snapshot stays advisory there. Startup, resume and clear don't get the snapshot.

The whole text stays under 9,000 characters, and your notes are fitted first. After the routing rule there's about 5,700 characters. The notes can take all but 1,000 of that, and the snapshot gets what they leave, up to 2,500. So with the default 6,000-byte notes budget a compaction costs you about 1,000 characters of notes, and with less than about 3,200 characters of notes it costs nothing. When the snapshot runs out of room it ends with a line to call `bearings` for the rest. Notes that don't fit end in a line to call `list_memory`. If `ak.db` can't be read, the snapshot is a line saying so, which points at `bearings` and `needs_attention`.

Copilot CLI has no hook after a compaction, and its `preCompact` hook is a notification only, so nothing it prints changes the summary ([known gaps](known-gaps.md)). Under Copilot the first prompt after a compaction adds the snapshot along with the routing rule and your notes, without the watch line, because Copilot's hook input doesn't name a captain agent. Both hooks read `ak.db` and never call the forge. The snapshot opens it read-only. A lane's worker or judge gets none of this.

### The two modes and the banner

A session with the plugin runs in one of two modes, and Claude Code shows you which one in a line when the session starts. This is a different thing from `ak mode`, which says whether you're present or away:

- **Captain session**, started with `claude --agent agent-kernel:captain`. It has the agent-kernel tools, Read, Grep, Glob and read-only integrations, so work goes to lanes. The line is `agent-kernel: captain session. Work goes to lanes. This session can't merge, push or run commands.`
- **Full session**, plain `claude` or `copilot` with the plugin. That's the default, and nothing in the plugin changes it. Routing is on and the session keeps all its tools. The line is `agent-kernel: full session. Routing is on, and this session can also merge and run commands.`

The line comes from the SessionStart hook's `systemMessage`, which Claude Code shows as `SessionStart:startup says: ...`, and you see it again on resume, `/clear` and compaction. The hook reads the mode from `agent_type` in its input, which Claude Code sets only for a session started with `--agent`. A copy of `captain.md` in `~/.claude/agents/` counts too as long as it keeps the name `captain`. A renamed copy shows as a full session. A lane's worker or judge gets no line, and with no `ak`, or one from before the banner, the session starts as it did before.

Copilot CLI shows you nothing from a plugin hook. We checked 1.0.130-9 in a terminal with `sessionStart` and `userPromptSubmitted` hooks that printed `systemMessage`, `additionalContext` and stderr: only the model saw the `additionalContext`. So under Copilot there's no banner. The status line below is the way to see agent-kernel there.

### The status line

`ak statusline` is a status line command. It keeps the mode in view all session, not just at startup, and adds how many items need you:

```
ak: captain, 2 need you
ak: full
```

It reads the mode from the status line input Claude Code sends (`agent_type`, or `agent.name` when that's missing). The count is what `ak attention` lists.

A session bound to a [workspace](workspaces.md) shows its name after the mode, as in `ak: captain@mai, 2 need you`, and the count is only that workspace's, what `ak attention -workspace mai` lists. The binding is the one the session's captain MCP server made. Before that server starts, it's `AK_WORKSPACE`, else the workspace whose dirs hold the session's project dir (`workspace.project_dir` in the input, else `cwd`). An unbound session counts every workspace. It opens `ak.db` read-only, though SQLite may add the database's `-shm` and `-wal` files if they aren't there. It never creates `AK_HOME`, upgrades the database, calls `gh` or starts a supervisor. If the database can't be read, or the read takes longer than half a second, it shows the mode alone. In a lane's worker it prints nothing.

A plugin can't set the status line, so add it to `~/.claude/settings.json` yourself (use the full path to `ak`, such as `~/.agent-kernel/bin/ak`, if it isn't on PATH):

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

Copilot CLI has the same kind of status line (`statusLine` in `~/.copilot/settings.json`, see `copilot help config`). Its input doesn't name the session's agent, so use `ak statusline copilot`, which leaves the mode out and shows `ak`, `ak: 2 need you` or, bound to a workspace, `ak: mai, 2 need you`. Copilot reruns the command only on session events unless you set `refreshInterval`, so the snippet sets it to 30 seconds to keep the count fresh while the session sits idle:

```json
{
  "statusLine": { "type": "command", "command": "ak statusline copilot", "refreshInterval": 30 }
}
```

## Herdr Core backend

`AK_SESSION_BACKEND=hc` (or `ak supervise -session-backend hc`) starts new runs as Herdr Core terminals instead of tmux windows. You need `hc` on PATH or `AK_HC` pointing at it. We built and tested against hc 0.1.15, and tmux stays the default.

The kernel uses a core session of its own, named `ak-` plus 8 hex digits from a hash of `AK_HOME`, and never touches your own hc core. The core keeps running after the supervisor exits, so workers survive a restart as they do on tmux. Each run records its backend, so after you switch, old runs are adopted or stopped through the backend that launched them. `ak show <lane>` prints the attach command. Detach with ctrl+\, or add `--observe` after `attach` to watch without typing.

Workers inherit the core's environment. If reaching the core needs environment of its own, like a lab core's XDG dirs, put it in `AK_HC_ENV`. That can break a launcher that keeps state under those dirs, such as `maigent-claude`, so run one only on a core whose environment matches its usual one, or use tmux. The other variables are in [configuration](configuration.md).

Gaps: nudges and the steer message have only been confirmed landing on tmux, login pass-through on hc has run only against a fake `hc`, and nothing stops the kernel's core (`HC_SESSION=ak-… hc server stop` does). Two homes sharing one core through `AK_HC_SESSION` can collide on terminal names. The Herdr app doesn't show the kernel's private core, so turn on the [Herdr board](internals.md#on-herdr) with `ak board on -target herdr` to see the workers there.

## One-step setup: ensure_setup and ak ensure

`ensure_setup` (or `ak ensure` from a shell) takes a machine from "plugin installed" to "agent-kernel working" in one call, and is safe to run any time. In order, it:

1. Runs the same checks as `check_setup` (not `ak doctor`'s quality-floor report).
2. Builds `ak` into `$AK_HOME/bin` if it's missing or older than the plugin's source. It runs the launcher's own build (`ak-mcp --ensure-build`), so the symlink and the five-build retention are the same. It waits for a build already under way rather than starting a second one. It waits up to 4 minutes from chat and 15 from a shell. A build still running then carries on, and the step says to run ensure again. Any launcher answer it doesn't know is `needs you`, with the launcher's stderr. With `AK_BIN` set, or no plugin launcher found, it builds nothing. It only runs a marketplace launcher that sits in a clone of agent-kernel.
3. Starts the supervisor if none is running, from the plugin's newest build. It doesn't start one while a check it needs is failing or the build needs you, and never under a captain server started with `-no-autostart`. A running supervisor that `check_setup` finds [stuck or out of date](#the-supervisor) is `needs you` with how to restart it, stuck first. When the fingerprint gives no verdict, because the supervisor recorded none or its build can't be told, it is compared by the binary it runs (on Linux, where it can tell). One that recorded no fingerprint is otherwise `ok` with an optional restart. Ensure doesn't restart it itself.
4. Starts the dashboard (`ak dash`) as its own detached process if none it started is serving, and counts it started once it prints its login address. Its log, `$AK_HOME/dash.log`, starts fresh with each start and holds that first one-time address. `ak dash login` prints a fresh one from the running dash, and `ak dash stop`, `restart` and `status` manage it ([dash](cli.md#dash)). It never runs inside the supervisor or the session that started it, and it runs whatever the supervisor step said, since the dashboard works with no supervisor. `-no-dash` (`no_dash` for the tool) skips it.

Each step comes back `ok`, `fixed` or `needs you`. A `needs you` line carries the exact fix, for things only you can do: installing Go, git, tmux or the harness, `gh auth login`, a harness login, or an unverified harness version. It never installs packages, changes logins, edits shell profiles or installs a service. It exits 0 when every step is `ok` or `fixed`, and non-zero with a one-line summary otherwise. `ak ensure -json` prints `{"ready": ..., "steps": [...]}`. A second run on a machine it fixed changes nothing.

It doesn't restart a running supervisor yet. After a plugin upgrade, ensure flags the old one, and you restart it as described in [the supervisor](#the-supervisor).

## What check_setup checks

`check_setup` says what's missing, with a fix for each problem. Until `ak` is built that's whatever stops the build: no Go, no source, a failed build, an `AK_HOME` it can't write to, or an `AK_BIN` that isn't an executable. After that it checks git, tmux, a bad `AK_MAX_LIVE`, Claude Code and its version, whether a worker would be logged in, whether a running supervisor is [stuck or out of date](#the-supervisor), and `gh` for PR lanes and reports on a PR. A `gh` that isn't logged in is only a warning, since `gh`'s own check can fail while PRs still work. `ak doctor` runs the same checks, then lists registered repos below the [quality floor](checks-and-review.md#the-floor-report) as warnings that don't change its exit status.

No tool starts the supervisor while a check it needs is failing, and a submit in that state is refused with nothing queued. `check_setup` with `live: true` also sends one small test prompt, which costs a model call.

## The skills

The plugin brings seven skills. `agent-kernel` tells the model how to drive lanes. `agent-kernel-bearings` shows the whole current state and takes pending decisions one at a time. `agent-kernel-catch-up` has it brief you on what changed and go through open questions one at a time. `agent-kernel-away` maps "I'm going afk", "quiet mode" and "I'm back" to `set_mode`. `agent-kernel-memory` covers saving, reviewing and tidying notes. `agent-kernel-stow` sweeps a session into kernel memory and captain todos, showing a grouped proposal and waiting for your yes before saving. `agent-kernel-setup` has it run `ensure_setup`, explain each `needs you` item and fix what it can, asking you first before installing Go, cloning the source, stopping a running supervisor or running a live login check.

## The supervisor

The first submit starts a supervisor in the background, and so does any other tool that lists or changes lanes (`show_lane`, `recent_events` and `check_setup` don't). It runs outside the assistant's process tree, because Copilot CLI kills an MCP server's child processes when it exits. To restart it, stop it with `ps -o args= -p <pid> | grep -q ' supervise' && kill <pid>`, using the pid `check_setup` shows, which signals the pid only while it is still a supervisor. When the supervisor is stuck or out of date, `check_setup`'s fix gives a stricter form that checks the process's start time. Its workers keep running and the next supervisor adopts them. Then run `ensure_setup` (or `ak ensure`) to start a new one. That new one gets the environment of the assistant that starts it, so after a login or environment change, restart the assistant from a shell that has the change before you kill the supervisor.

To move the running supervisor onto the newest build in `$AK_HOME/bin` without stopping it, run `ak supervise -restart` (or send it SIGUSR1). It checks that the new build runs, then replaces itself with it, keeping its pid and environment, including one you started yourself in a terminal. The new build upgrades the store as it opens it and adopts the workers. A build that doesn't run `ak version` is refused and the old one keeps going. A build that runs that but then can't start (bad flags, or a store it can't open) goes back to the build it replaced, which reopens and records why, so `ak supervise -restart` reports the failure. A new build that starts and later crashes isn't caught: the supervisor is then down, and the next tool call that lists or changes lanes starts the same build. Point `$AK_HOME/bin/ak` back at the previous `ak.<time>.<pid>` file next to it to run that one instead. A supervisor from before in-place restarts can't do this: `ak supervise -restart` says so, gives the start-time-checked `kill` for it and leaves it running. Stop it with that, then run `ensure_setup` to start a new one. SIGHUP still stops a supervisor, as when its terminal closes. `ak backup` writes a consistent copy of `ak.db` beside it first, if you want one.

**Is it stuck?** `check_setup` gives the age of the running supervisor's last finished tick (or of its start, before any tick finishes) and warns that it's stuck when that's over 60 seconds (or three tick intervals, for a supervisor run with a long `-interval`), since a live process whose loop is stuck or failing still holds the leader lock. The fix is to read `supervise.log` first, then stop it with the start-time-checked `kill` and start a new one with `ensure_setup`. `ak supervise -restart` isn't the fix, since it asks the stuck loop itself to restart. A new supervisor also picks up the current build and settings, so this fix covers a supervisor that's also out of date. A supervisor built before heartbeats records none, which reads as "no heartbeat recorded", not stuck. `ak doctor -json` marks it with `stuck` on the `supervisor` check.

**Is it out of date?** At start the supervisor records a fingerprint of its build and setup in `$AK_HOME/supervisor-fingerprint.json`: its resolved `ak` and that build's VCS revision (with a hash of the binary for a build with uncommitted changes, or a hash of the plugin's `ak.stamp` when there's no revision), and the settings it keeps for life. Those are the session backend, `AK_HARNESS`, `AK_ALLOW_UNVERIFIED`, `AK_CLAUDE`, `AK_COPILOT`, `AK_AGY`, `AK_GH`, the variable names `AK_PASS_ENV` lists, `AK_MAX_LIVE`, `AK_MAX_CHECKS`, `AK_GO_P`, the launch gate's `AK_LAUNCH_*` limits, the model, effort and review variables (`AK_MODEL`, `AK_REASONING_EFFORT`, `AK_REVIEW_MODEL` and the rest), and hashes of `GH_CONFIG_DIR` and `AK_NOTIFY_CMD`. It holds no secret value. A setting given as a flag to `ak supervise` is marked as such. `check_setup`, `ak doctor` and `ensure_setup` compare the fingerprint with what a supervisor started now would get: the ak `ensure_setup` would start (the plugin's newest build in `$AK_HOME/bin`, or the caller's own `ak` when `AK_BIN` is set or there is no plugin build), and the caller's environment. They read the build again on each call, so a rebuild during a session shows up, and the warning clears once the supervisor runs it. A setting the supervisor took from a flag is skipped, since restarting it the same way passes the flag again. Each difference becomes its own line under the `supervisor` check, which turns into a warning, and one fix follows. When only the build differs and the new build is the plugin's in `$AK_HOME/bin` with no `AK_BIN`, that's `ak supervise -restart`, which always moves onto that build. For an `ak` from `AK_BIN`, PATH or `go install`, it's a stop and start. `ak supervise -restart` keeps the supervisor's environment and flags, so changed settings need a full stop and start instead: the `kill` above, with a check of the process's start time so it can't hit a reused pid, then `ensure_setup` (or `ak ensure`) to start the new one on the build a new supervisor would run. Under a captain server with `-no-autostart`, the fix says to start `ak supervise` yourself. An `ak` with no version stamp (`go install` of a version, a `-buildvcs=false` or tarball build) at the same path counts as replaced when Linux shows its running binary as deleted or at another path (moved aside), and as unknown where the system doesn't say. `ak doctor -json` gives the same as `out_of_date` and `reasons` on that check, with `out_of_date` absent when it can't tell. Not compared: flag-only settings such as `-interval` and the timeouts, the `claude`, `gh` and `tmux` that PATH resolves to, `CLAUDE_CONFIG_DIR`, the `AK_HC*` variables and `AK_BOARD_SOCKET`. `ensure_setup` puts the reasons in its supervisor step, and when the fingerprint gives a verdict that decides the step. A supervisor from an older `ak` recorded no fingerprint, so the check says it can't tell and a restart records one. That's optional, so `ensure_setup` doesn't count it as needing you. `ak supervise -restart` removes the old build's fingerprint before it switches, and a new build that fails to open removes its own before it goes back, so neither speaks for the other.

Pass `-no-autostart` to `ak mcp-captain` if you'd rather run `ak supervise` yourself.

`ak supervise` takes flags matching the environment variables (`-claude`, `-gh`, `-pass-env`, `-session-backend`, `-notify-cmd`, `-allow-unverified`), plus `-interval` (default 2s), `-max-live` (default `AK_MAX_LIVE`, else 20) and `-max-checks` (default `AK_MAX_CHECKS`, else 3).

## Running it daily

Set these in the shell profile that starts your assistant, since the supervisor it starts takes that environment:

- `export AK_ALLOW_UNVERIFIED=1` if your Claude Code isn't the verified version `check_setup` names. It updates itself, so it usually isn't, and without this every lane is refused. A running supervisor keeps the setting it started with, and `check_setup` flags it as out of date when your shell's setting differs. It reports that setting, and says whether the supervisor's setting or this shell's decided. If the supervisor launches a different `claude` than this shell finds (another `AK_CLAUDE`, say), the check judges the version the supervisor last read from its own binary.
- `export AK_MAX_LIVE=4` (or whatever suits you) to change how many lanes run at once. The default is 20. A review lane counts against it. Below that cap the kernel also waits for the host to have room ([the launch gate](internals.md#the-launch-gate)).
- Leave `MCP_TOOL_TIMEOUT` unset, or keep it above 1740000 (29 minutes, in milliseconds), since `wait_attention` can block that long. Claude Code's default is far higher.
- `export AK_NOTIFY_CMD=...` to get a push on your phone or desktop when something needs you and no assistant session is open. The captain's own watch (below) only lasts while its session does. The supervisor runs the command once per new attention item with the item as JSON on stdin, so `jq -r "(.title // .text)" | xargs -0 notify-send agent-kernel` gives a Linux desktop notification, and `jq -r "(.title // .text)" | curl -s -d @- https://ntfy.sh/<your private topic>` a phone one through [ntfy](https://ntfy.sh). Item text can hold a worker's words and repo names, so prefer a private topic or your own server. See [notifications](attention.md#notifications).

**Hearing back.** After a submit, the captain starts `ak attention -wait -captain -since <cursor> -timeout 2h` as a background shell command (Claude Code's Bash `run_in_background`, Copilot CLI's bash `mode: async`). It exits when something new needs you, both harnesses then start a turn for the captain, and the captain tells you and starts the watch again while lanes are busy. The chat stays free in between. A captain with no shell, such as the `agent-kernel:captain` agent, uses the blocking `wait_attention` instead, so ask it to wait only when you mean to. A background watch ends with its session. `AK_NOTIFY_CMD` covers the time no session is open.

The supervisor pushes and opens PRs with the one `gh` and git login it was started with. If you work under two GitHub accounts, give each its own `AK_HOME` and start each assistant with that account's `GH_CONFIG_DIR`. That only picks the git identity for HTTPS remotes that push through gh's credential helper; an SSH remote pushes with whatever key SSH picks.

**Renamed your repo or account?** Update the checkout's origin and re-register it with the current GitHub login:

```sh
git -C DIR remote set-url origin https://github.com/OWNER/REPO.git
ak repo add -path DIR -account NEW
```

Log in with `gh auth login` first if gh does not yet know `NEW`. If you set a separate push URL, update it too with `git -C DIR remote set-url --push origin URL`. The kernel checks the new name first, then the old name against GitHub's repository id, and moves all repo notes to the new key when they match, merging duplicates without demoting confirmed notes. Older lanes keep seeing those notes and accept the renamed origin after their own forge check. Any new-name lookup error, including 404, leaves registration and notes unchanged so you can fix access and retry. If the new name resolves but the old name returns 404 or 410, registration changes without moving notes. Other connection or login errors leave registration unchanged. A reused GitHub name with a different repo id doesn't inherit the previous repo's aliases. A delivery already marked dead still needs redriving.

After a plugin upgrade, restart the supervisor as described above. The running one keeps the old build until you do, and `check_setup` says so. This matters most for the upgrade that brought the worker socket ([#196](https://github.com/venkatsowrirajan/agent-kernel/pull/196)): workers reach the kernel through a socket the supervisor serves, and an older supervisor serves none, so until the restart their reports fail after 30 seconds and their hooks are dropped.

ak never merges, so that's still yours. A `pr` lane follows its PR by default and sends review comments, red CI and conflicts back to its worker ([following a PR](internals.md#following-a-pr)). For a lane it doesn't follow, a repo can have it watch the PR and tell you about red CI, conflicts, reviews and a PR that's ready to merge ([reading the PR](checks-and-review.md#reading-the-pr-after-delivery)).

## Without the plugin

The tools come from `ak mcp-captain`, an MCP server on stdio. It acts as whoever runs it, so it needs no token. It refuses to run inside a lane's worker (`AK_TOKEN` set), so a worker that loads your MCP servers can't use it. Build `ak` and register it yourself:

```sh
CGO_ENABLED=0 go build -o ~/.local/bin/ak ./cmd/ak
claude mcp add -s user agent-kernel -- ak mcp-captain
copilot mcp add agent-kernel -- ak mcp-captain
```

To use another home, add `-e AK_HOME=...` to `claude mcp add` or `--env AK_HOME=...` to `copilot mcp add`.

The server also sends each new attention item as an MCP log message, but only to clients that set a log level, so don't count on seeing those. A log message carries no worker text: for an item that would, it names the kind and lane and leaves the rest to `needs_attention`.

## What's in AK_HOME

`ak.db` (lanes, events, memory notes and the repo registry), `leader.lock`, `supervise.log`, `supervisor-fingerprint.json`, `repos/<name>` (repo clones the kernel made with `add_repo`), `worktrees/<lane>`, `runs/<lane>/<n>` (each run's launch script, settings, MCP config, prompt, `checks.log`, `pr/` for a report on a PR, and `ak.sock` while the run is live) and the plugin's `bin/`.
