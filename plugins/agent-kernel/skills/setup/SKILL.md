---
name: agent-kernel-setup
description: Check and fix agent-kernel setup for the user. Use when they ask to set up, install, check or fix agent-kernel, when the only agent-kernel tool is check_setup, when the agent-kernel tools are missing or fail to start, when a submit is refused with "not submitted", or when a lane fails with "worker not logged in".
---

# Set up agent-kernel

The plugin sets itself up. Its MCP server is a launcher script that finds an `ak` binary or builds one from the plugin's own source with Go, then serves the full tool set. Your job is to find what's missing, tell the user in plain words, and fix what you can. Don't hand the user a list of commands to run; run them yourself. Ask before you install anything, clone anything, stop a process or run the live login check.

## 1. Ask the kernel to fix what it can

Call `ensure_setup` first. It runs `check_setup`'s checks, builds `ak` if it's missing or stale, starts the supervisor if none is running and starts the dashboard (`ak dash`) if none is serving, then reports each step as ok, fixed or needs you. Tell the user in a sentence what it fixed (for a dashboard it started, say `ak dash login` prints a login address), then explain each "needs you" line with its fix and act on it as below. Call `ensure_setup` again after a fix; running it twice changes nothing.

If `ensure_setup` isn't there (only `check_setup` exists while the first build runs, or an older `ak` serves), call `check_setup` instead and relay every FAIL and warn line with its fix, in a sentence each.

- **Only `check_setup` exists, and it says the build is under way:** the first build downloads Go modules and can take a minute or two. Tell the user, wait about a minute, and call `check_setup` again. When the build is done the server tells the client its tool list changed, and the full tool set appears (Claude Code and Copilot CLI both pick it up mid-session). With bash older than 4 that happens at the next `check_setup` call instead. If the tools still don't show, ask the user to restart the session.
- **Full tools, but `check_setup` warns about the `ak` build** (a background build failed, or the plugin's source changed and there's no Go or no writable directory to rebuild it): the session runs an `ak` built from older plugin source. Follow the fix it gives (read the build log it names and fix the cause as for a failed build below, or get Go as in the next item), then ask the user to restart the session.
- **No go command:** check with `go version`. If Go 1.26 or newer is missing, tell the user it's needed to build `ak` (and to rebuild it when the plugin's source changes), and offer to install it with their package manager (`brew install go`, or the tarball from https://go.dev/dl). Install only with their yes. Then call `check_setup` again; it builds `ak` by itself. If Go is installed but off the PATH the front end started with (asdf, mise, a fresh install), have the user add `export AK_GO=<path to go>` to the shell profile that starts the front end and restart it.
- **The build failed:** `check_setup` shows the end of the build log. An old Go (`go.mod requires go >= 1.26`) means upgrading Go, or pointing `AK_GO` at a newer one and restarting the front end. A network error while downloading modules means retrying once the network is back. Calling `check_setup` again retries the build.
- **It can't find its own source:** the plugin was installed in a way that left no checkout of agent-kernel next to it. Ask the user before you clone `https://github.com/venkatsowrirajan/agent-kernel`, then ask them to set `AK_SRC` to the clone in the shell that starts the front end and restart it.

## 2. Check the tools workers need

Once the full tool set is there, `ensure_setup` and `check_setup` cover these too. Before that, or to confirm a fix, check from the shell:

| Check | Needed for | Fix |
|---|---|---|
| `git --version` | everything | install git |
| `tmux -V` | everything: each worker runs in a tmux session | install tmux (`brew install tmux`, `apt install tmux`) |
| `claude --version` | everything: workers are Claude Code | install Claude Code |
| `gh auth status` | PR lanes, and reports on a PR | install the GitHub CLI and have the user run `gh auth login` (it's interactive). Push and local lanes and other reports work without it |
| `go version` | building `ak` | Go 1.26 or newer |

Install a missing tool with the user's package manager once they say yes.

If `check_setup` says the Claude Code version is outside the verified range, workers are refused at launch. Offer two ways out: install the verified version that `check_setup` names, or have the user add `export AK_ALLOW_UNVERIFIED=1` to the shell profile that starts the front end and restart it. A supervisor that is already running keeps its old setting until it is restarted.

A submit that would start the supervisor is refused while a check it needs fails; nothing is queued. Fix the listed problems and submit again.

Before delivery the kernel runs each repo's test and lint commands with the supervisor's PATH. A detected stack whose tool isn't on that PATH (say `npm` or `ruff`) is skipped, and `repo_checks` with only `repo` says so. Install the tool or save the commands with `repo_checks`. `delivery: no-mistakes` also needs the `no-mistakes` command on PATH and `no-mistakes init` run in the repo; a submit says which is missing.

## 3. Worker login

Workers are Claude Code sessions that log in with the supervisor's environment: the `ANTHROPIC_*`, `CLAUDE_CODE_USE_*`, cloud provider and proxy variables, or Claude Code's stored login. The supervisor the plugin starts gets the front end's environment.

- **No login anywhere:** ask the user to run `claude /login`, or to export their key or proxy variables in the shell that starts the front end, then restart the front end.
- **maigent-claude:** if `check_setup` warns that `maigent-claude` is on PATH but workers start claude directly, ask the user whether workers should log in through it. If yes, they add `export AK_CLAUDE=maigent-claude` to the shell profile that starts the front end and restart it. If the check then says Claude Code has no answer on record for the key, ask them to run `maigent-claude` once in a terminal and answer its API key question.
- **The login needs a variable outside that set** (a proxy port, say): the user exports `AK_PASS_ENV=<names>` (comma separated, `PREFIX_*` allowed) where the front end starts.
- **`check_setup` says the supervisor is stuck** (its last tick is over the limit): read the `supervise.log` the fix names and tell the user what it shows, then ask before you run the stop command the fix gives and `ensure_setup` to start a new one. Don't use `ak supervise -restart` for this: it asks the stuck loop to restart itself. A stuck supervisor that's also out of date needs only this fix.
- **`check_setup` says the supervisor is out of date:** it lists each way the running supervisor differs from one started now (an older `ak` build, the session backend or harness, `AK_ALLOW_UNVERIFIED`, `AK_CLAUDE` and the other binaries, `AK_PASS_ENV`, `GH_CONFIG_DIR`, `AK_MAX_LIVE`, `AK_NOTIFY_CMD`, model and effort settings), then one fix. Relay each line. If only the build differs and it's the plugin's build, the fix is `ak supervise -restart`, which swaps in the newest build in place. For another `ak` (AK_BIN pinned, PATH, `go install`), the fix is a stop and start. Changed settings need a full stop and start, since that restart keeps the old environment and flags. If the difference is in the user's shell profile, the front end must be restarted from that shell first, or the new supervisor inherits the same old setup. Then ask before you run the stop command the fix gives, which checks the pid's start time before it signals. When it says it can't tell (an older supervisor recorded no fingerprint), a restart is optional and records one.
- **The user wants to upgrade the kernel** to newer agent-kernel source: run `ak upgrade -n` and relay what it reports (build commits, any schema migration, busy lanes), then ask before you run `ak upgrade`. It backs up `ak.db`, rebuilds, restarts the supervisor in place with its environment and restarts `ak dash`. It refuses while a lane is running or verifying, so offer to wait rather than pass `-force`. Relay its summary, and the backup path if it fails.
- **A supervisor is already running without the login:** `check_setup` names its pid. It keeps the environment it started with. Stopping it stops nothing else (workers keep running and the next supervisor adopts them), but ask the user before you stop it with `ps -o args= -p <pid> | grep -q ' supervise' && kill <pid>`, which signals the pid only while it is still a supervisor. Then run `ensure_setup` to start a new one.

`check_setup` with `live: true` sends Claude one tiny prompt to prove the login works. That costs one small model call, so ask before you run it.

Never print or write the values of these variables. Names are fine.

## 4. Notifications

The captain hears that a lane needs the user through a background watch, and that lasts only while its session is open. To get a push (phone or desktop) when no session is open, or when the user is away from the screen, the user sets `AK_NOTIFY_CMD` to a shell command. The supervisor runs it once per new attention item, with the item as one line of JSON on stdin. For example, with `jq` installed:

- desktop on Linux: `export AK_NOTIFY_CMD='jq -r "\(.kind): \(.title // .text)" | xargs -0 notify-send agent-kernel'`
- phone through ntfy: `export AK_NOTIFY_CMD='jq -r "\(.kind): \(.title // .text)" | curl -s -d @- https://ntfy.sh/<a long private topic>'`

Item text can hold a worker's words and repo names, so a public push service sees them; suggest a private topic or a self-hosted server. Help the user pick one and add the export to the shell profile that starts the front end. The supervisor keeps the environment it started with, so ask before you stop a running one (`kill <pid>` from `check_setup`), then restart the front end from a shell that has the variable. docs/attention.md in the agent-kernel repo has the JSON fields.

## Without the plugin

To register the server by hand (another MCP client, say), build `ak` from a checkout and register `ak mcp-captain`:

```sh
( cd <checkout> && CGO_ENABLED=0 go build -o ~/.local/bin/ak ./cmd/ak )
claude mcp add -s user agent-kernel -- ak mcp-captain
copilot mcp add agent-kernel -- ak mcp-captain
```

`ak doctor` runs the same checks as `check_setup` from a shell, and `ak ensure` does what `ensure_setup` does. State lives in `~/.agent-kernel` unless `AK_HOME` says otherwise.
