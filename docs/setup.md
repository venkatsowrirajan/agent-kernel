# Setup details

## The plugin's launcher

The plugin's MCP server is a launcher script (`plugins/agent-kernel/scripts/ak-mcp`) that finds an `ak` binary or builds one. It looks in this order: `AK_BIN`, the build it keeps in `$AK_HOME/bin`, `ak` on PATH, then a new build from `AK_SRC` (the checkout the plugin sits in, or the marketplace clone that Claude Code or Copilot CLI keeps), using `AK_GO` if set. An `ak` on PATH serves only until the plugin has built its own.

While it builds, the assistant sees a single `check_setup` tool that says what's going on. The launcher waits `AK_LAUNCH_WAIT` seconds (default 5) for a first build before serving that stub. When the build finishes, it hands the session over to the real server and tells the client its tool list changed, so the full tool set shows up mid-session. With bash older than 4, like macOS's `/bin/bash`, the hand-over waits for the assistant's next call to `check_setup`.

When the source changes, the launcher builds a new `ak` in the background and the next session runs it. A supervisor that's already running keeps the build it started with, for its workers and hooks too, until you restart it. The launcher keeps the five newest builds, so a supervisor that outlives more rebuilds than that loses its binary. If a rebuild fails, or the source changed and there's no Go, `check_setup` warns and names the fix.

From a clone, `claude --plugin-dir plugins/agent-kernel` or `copilot --plugin-dir plugins/agent-kernel` loads the plugin without installing it.

## Captain mode and the SessionStart hook

`claude --agent agent-kernel:captain` starts a session as a captain: it delegates repo work to lanes and has no Edit, Write or Bash ([captain mode](design/captain-mode.md)). Its integration tools assume MCP servers named `slack`, `jira`, `linear` and `datadog`. For other names, copy `plugins/agent-kernel/agents/captain.md` to `~/.claude/agents/`, give it another name and change the server part of each tool name.

The plugin's SessionStart hook (`hooks/hooks.json`) adds the routing rule and your notes to every session on startup, resume, clear and compaction. It runs an `ak` that's already there, in the launcher's order, and never builds one. Copilot CLI ignores that hook's context, so under Copilot the plugin's `userPromptSubmitted` hook adds the same text on a session's first prompt and on the first prompt after a compaction. Claude Code doesn't run that hook. Copilot also leaves out the agent-kernel MCP server's instructions unless you start it with `--allow-all-mcp-server-instructions`.

## One-step setup: ensure_setup and ak ensure

`ensure_setup` (or `ak ensure` from a shell) takes a machine from "plugin installed" to "agent-kernel working" in one call, and is safe to run any time. In order, it:

1. Runs the same checks as `check_setup` (not `ak doctor`'s quality-floor report).
2. Builds `ak` into `$AK_HOME/bin` if it's missing or older than the plugin's source. It runs the launcher's own build (`ak-mcp --ensure-build`), so the symlink and the five-build retention are the same. It waits for a build already under way rather than starting a second one. It waits up to 4 minutes from chat and 15 from a shell. A build still running then carries on, and the step says to run ensure again. Any launcher answer it doesn't know is `needs you`, with the launcher's stderr. With `AK_BIN` set, or no plugin launcher found, it builds nothing. It only runs a marketplace launcher that sits in a clone of agent-kernel.
3. Starts the supervisor if none is running, from the plugin's newest build. It doesn't start one while a check it needs is failing or the build needs you, and never under a captain server started with `-no-autostart`. A running supervisor on another build than the plugin's newest (on Linux, where it can tell), or one `check_setup` warns about, is `needs you` with how to restart it. Ensure doesn't restart it itself.
4. Starts the dashboard (`ak dash`) as its own detached process if none it started is serving, and counts it started once it prints its login address. Its log, `$AK_HOME/dash.log`, starts fresh with each start and holds that one-time address. It never runs inside the supervisor, and it runs whatever the supervisor step said, since the dashboard works with no supervisor. `-no-dash` (`no_dash` for the tool) skips it.

Each step comes back `ok`, `fixed` or `needs you`. A `needs you` line carries the exact fix, for things only you can do: installing Go, git, tmux or the harness, `gh auth login`, a harness login, or an unverified harness version. It never installs packages, changes logins, edits shell profiles or installs a service. It exits 0 when every step is `ok` or `fixed`, and non-zero with a one-line summary otherwise. `ak ensure -json` prints `{"ready": ..., "steps": [...]}`. A second run on a machine it fixed changes nothing.

It doesn't restart a running supervisor yet. After a plugin upgrade, ensure flags the old one, and you restart it as described in [the supervisor](#the-supervisor).

## What check_setup checks

`check_setup` says what's missing, with a fix for each problem. Until `ak` is built that's whatever stops the build: no Go, no source, a failed build, an `AK_HOME` it can't write to, or an `AK_BIN` that isn't an executable. After that it checks git, tmux, a bad `AK_MAX_LIVE`, Claude Code and its version, whether a worker would be logged in, and `gh` for PR lanes and reports on a PR. With a supervisor running, it gives the age of that supervisor's last finished tick (or of its start, before any tick finishes) and warns when it's over 60 seconds (or three tick intervals, for a supervisor run with a long `-interval`), since a live process whose loop is stuck or failing still holds the leader lock. `ensure_setup` turns that warning into the exact restart, after a look at `supervise.log`. A supervisor built before heartbeats records none, which reads as "no heartbeat recorded", not stuck. A `gh` that isn't logged in is only a warning, since `gh`'s own check can fail while PRs still work. `ak doctor` runs the same checks, then lists registered repos below the [quality floor](checks-and-review.md#the-quality-floor-report) as warnings that don't change its exit status.

No tool starts the supervisor while a check it needs is failing, and a submit in that state is refused with nothing queued. `check_setup` with `live: true` also sends one small test prompt, which costs a model call.

## The skills

The plugin brings seven skills. `agent-kernel` tells the model how to drive lanes. `agent-kernel-bearings` shows the whole current state and takes pending decisions one at a time. `agent-kernel-catch-up` has it brief you on what changed and go through open questions one at a time. `agent-kernel-away` maps "I'm going afk", "quiet mode" and "I'm back" to `set_mode`. `agent-kernel-memory` covers saving, reviewing and tidying notes. `agent-kernel-stow` sweeps a session into kernel memory and captain todos, showing a grouped proposal and waiting for your yes before saving. `agent-kernel-setup` has it run `ensure_setup`, explain each `needs you` item and fix what it can, asking you first before installing Go, cloning the source, stopping a running supervisor or running a live login check.

## The supervisor

The first submit starts a supervisor in the background, and so does any other tool that lists or changes lanes (`show_lane`, `recent_events` and `check_setup` don't). It runs outside the assistant's process tree, because Copilot CLI kills an MCP server's child processes when it exits. To restart it, stop it with `kill <pid>`, using the pid `check_setup` shows. Its workers keep running and the next supervisor adopts them, and the next tool call that lists or changes lanes starts a new one. That new one gets the environment of the assistant that starts it, so after a login or environment change, restart the assistant from a shell that has the change before you kill the supervisor.

To move the running supervisor onto the newest build in `$AK_HOME/bin` without stopping it, run `ak supervise -restart` (or send it SIGUSR1). It checks that the new build runs, then replaces itself with it, keeping its pid and environment, including one you started yourself in a terminal. The new build upgrades the store as it opens it and adopts the workers. A build that doesn't run `ak version` is refused and the old one keeps going. A build that runs that but then can't start (bad flags, or a store it can't open) goes back to the build it replaced, which reopens and records why, so `ak supervise -restart` reports the failure. A new build that starts and later crashes isn't caught: the supervisor is then down, and the next tool call that lists or changes lanes starts the same build. Point `$AK_HOME/bin/ak` back at the previous `ak.<time>.<pid>` file next to it to run that one instead. A supervisor from before in-place restarts can't do this: `ak supervise -restart` says so and leaves it running, so stop it with `kill <pid>` instead. SIGHUP still stops a supervisor, as when its terminal closes. `ak backup` writes a consistent copy of `ak.db` beside it first, if you want one.

Pass `-no-autostart` to `ak mcp-captain` if you'd rather run `ak supervise` yourself.

`ak supervise` takes flags matching the environment variables (`-claude`, `-gh`, `-pass-env`, `-session-backend`, `-notify-cmd`, `-allow-unverified`), plus `-interval` (default 2s) and `-max-live` (default `AK_MAX_LIVE`, else 20).

## Running it daily

Set these in the shell profile that starts your assistant, since the supervisor it starts takes that environment:

- `export AK_ALLOW_UNVERIFIED=1` if your Claude Code isn't the verified version `check_setup` names. It updates itself, so it usually isn't, and without this every lane is refused. A running supervisor keeps the setting it started with. `check_setup` reports that setting, and says whether the supervisor's setting or this shell's decided. If the supervisor launches a different `claude` than this shell finds (another `AK_CLAUDE`, say), the check judges the version the supervisor last read from its own binary.
- `export AK_MAX_LIVE=4` (or whatever suits you) to change how many lanes run at once. The default is 20. A review lane counts against it.
- Leave `MCP_TOOL_TIMEOUT` unset, or keep it above 1740000 (29 minutes, in milliseconds), since `wait_attention` can block that long. Claude Code's default is far higher.

The supervisor pushes and opens PRs with the one `gh` and git login it was started with. If you work under two GitHub accounts, give each its own `AK_HOME` and start each assistant with that account's `GH_CONFIG_DIR`. That only picks the git identity for HTTPS remotes that push through gh's credential helper; an SSH remote pushes with whatever key SSH picks.

**Renamed your repo or account?** Update the checkout's origin and re-register it with the current GitHub login:

```sh
git -C DIR remote set-url origin https://github.com/OWNER/REPO.git
ak repo add -path DIR -account NEW
```

Log in with `gh auth login` first if gh does not yet know `NEW`. If you set a separate push URL, update it too with `git -C DIR remote set-url --push origin URL`. The kernel checks the new name first, then the old name against GitHub's repository id, and moves all repo notes to the new key when they match, merging duplicates without demoting confirmed notes. Older lanes keep seeing those notes and accept the renamed origin after their own forge check. Any new-name lookup error, including 404, leaves registration and notes unchanged so you can fix access and retry. If the new name resolves but the old name returns 404 or 410, registration changes without moving notes. Other connection or login errors leave registration unchanged. A reused GitHub name with a different repo id doesn't inherit the previous repo's aliases. A delivery already marked dead still needs redriving.

After a plugin upgrade, restart the supervisor as described above. The running one keeps the old build until you do. This matters most for the upgrade that brought the worker socket ([#196](https://github.com/venkatsowrirajan/agent-kernel/pull/196)): workers reach the kernel through a socket the supervisor serves, and an older supervisor serves none, so until the restart their reports fail after 30 seconds and their hooks are dropped.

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

`ak.db` (lanes, events, memory notes and the repo registry), `leader.lock`, `supervise.log`, `repos/<name>` (repo clones the kernel made with `add_repo`), `worktrees/<lane>`, `runs/<lane>/<n>` (each run's launch script, settings, MCP config, prompt, `checks.log`, `pr/` for a report on a PR, and `ak.sock` while the run is live) and the plugin's `bin/`.
