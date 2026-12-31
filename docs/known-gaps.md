# Known gaps

## Agent and setup

- **Claude Code.** The default adapter is verified on 2.1.332, 2.1.349 and 2.1.351 only. The kernel checks `claude --version` once per launch pass. A newer patch of 2.1.351 runs with a warning in `check_setup` and the lane's status. Other versions are refused unless `AK_ALLOW_UNVERIFIED=1`. A launcher that upgrades Claude Code, or runs a different `claude`, after that check is not caught. `account_on_hold`, `verification_required` and an expired OAuth token have never been produced in a test.
- **agy.** Built from notes on agy 1.2.0 and 1.2.1, it has only run against a fake `agy`. It uses no hooks. Liveness comes from its status row, read every 5 seconds. A shorter turn can go unseen. agy 1.4.x hooks are issue #95. A relaunch starts fresh from the brief. It has no login check and no model choice, and it reports through `ak worker`, not MCP. Its skills pack comes from `ak worker skill`, not a plugin. It runs in your agy home, with your settings.
- **Copilot setup.** Verified on 1.0.123-2 only. A newer patch, such as 1.0.130-9, runs with a warning. A worker loads your plugins, hooks, MCP servers and settings. `--yolo` approves all their tools, so it uses your integrations as you, including `github-mcp-server` with your GitHub token. A lane with a [skills pin](skills.md) runs in a separate worker home without your plugins, hooks or MCP servers. Copilot's built-in `github-mcp-server` still runs there with your GitHub login. The agent-kernel server is always left out, so a worker cannot reach the captain tools over MCP. Its shell still reaches `ak` and `ak.db` ([safety](safety.md)). `COPILOT_ALLOW_ALL=true` trusts the worktree. In a lane without a pin, the repo's skills, hooks and MCP servers then load too, which matters on untrusted code.
- **More Copilot quirks.** A slow MCP server can hold a start for about 30 seconds. Commits carry `Co-authored-by: Copilot` and `Copilot-Session` trailers. Copilot reruns your login shell for the agent's commands, so a variable the launch script unset comes back unless `COPILOT_DISABLE_LOGIN_SHELL_ENV=1`. Ctrl-C in a worker's session cancels the turn with no hook, so the run looks busy until its next turn. A Copilot judge on a model Copilot does not offer holds its slot until the decision's 2-minute deadline.
- **Copilot hook context.** Copilot CLI ignores a SessionStart hook's context and MCP instructions from servers not on its allowlist. The plugin adds the same text on the first prompt, and after a compaction on the next prompt.
- **Copilot compaction.** Copilot CLI (checked on 1.0.130-9) cannot take compaction summary guidance from a hook, has no event after a compaction, and shows the user nothing a hook prints. So under Copilot there is no PreCompact guidance, mode banner or watch line after a compaction, and `ak statusline copilot` shows no mode.
- **muse.** Experimental, and a bridge, not a native Muse CLI. `demo/muse-cli` speaks the Claude Code surface and hands work to a Muse agent through `$MUSE_BRIDGE_DIR` files. Verified on muse-cli 0.1.0 only. No skills pack, resume, interrupt, model or effort selection. Steering typed at the shim is lost, and a relaunch starts fresh from the brief. Judge model tiers refuse it. Without a skills pack, `review_harness` refuses it too, so it cannot run review lanes. See [muse-cli](muse-cli.md).
- **Captain id.** The captain session's id comes only from the captain MCP server's environment. agy sets none, and a server started from a Copilot bash shell or another harness's shell shows an unknown harness.
- **Stale captain id.** The id is read once at start, so a conversation switch without an MCP restart keeps the old one.
- **No prebuilt binaries.** Building `ak` needs Go.
- **MCP instructions.** After the launcher hands a session to the real server, the client keeps the stub's short MCP instructions. A session that started before the first build gets the routing rule and notes at its next resume, clear or compaction.
- **Captain name.** The mode banner and `ak statusline` know a captain only as `agent-kernel:captain` or `captain`. A renamed copy shows as a full session.
- **Integration names.** The captain's integration tools assume MCP servers named `slack`, `jira`, `linear` and `datadog` ([captain mode](setup.md#captain-mode-and-the-sessionstart-hook)).
- **`wait_attention`.** It sends nothing while it waits, so Claude Code's tool timeouts (`CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT` and `MCP_TOOL_TIMEOUT`) apply. The wait is at most 29 minutes, to stay under their defaults. Lower either and a long wait fails.
- **No supervisor.** While a setup check fails and no supervisor runs, nothing starts one, so `cancel_lane`, `cleanup_lane` and `discard_lane` stay queued too.
- **Old supervisor.** One from an older `ak` keeps running without newer features until restarted.

## Workers

- **tmux Enter.** A TUI can drop an Enter that comes with pasted text, so the backend waits 300 ms first. A missed nudge leads to the next one, then the lane parks for you.
- **Leftover processes.** Where [containment](internals.md#process-containment) runs, the kernel misses only work handed to a daemon or service manager, such as Docker or `systemd-run`. Elsewhere it finds leftovers only by the `AK_TOKEN` in their environment, and misses ones that rewrite or clear it, or run as another user. On macOS it ends only the harness's process group.
- **Worker daemons.** A daemon a worker starts, such as gpg-agent or a Gradle server, carries the run's token and is killed when the run ends.
- **Worktree in use.** A lane does not relaunch while any process works in its worktree, your own shell included. It waits with no limit, and the captain hears about it after 2 minutes.
- **`busy-stale` acts only with a judge.** A busy but silent worker shows as `busy-stale`. In a repo with a [judge](checks-and-review.md#the-judge), the judge can nudge it or wait and look again, at most twice per run. Without a judge, nothing nudges or stops it.
- **Trust entries.** The kernel trusts each lane worktree ahead of time, since nobody can answer the trust dialog, and the entries stay after cleanup. Another Claude Code can save over a new entry before the worker reads it. The kernel then records it again and relaunches if the dialog names the run's own worktree, and leaves any other dialog to launch grace. After a supervisor restart in a new process, it does this only for runs that process launched.
- **Supervisor outage.** A worker reaches the kernel only through the supervisor's socket. While no supervisor runs, its calls fail after 30 seconds and its idle hook is dropped, so a worker that ends a turn during an outage stays busy until it reads as `busy-stale` 30 minutes later.
- **Unkillable session.** If the kernel cannot kill a session, the supervisor will not start, and every queued command waits until someone kills it by hand.
- **Imported files.** If a repo's `CLAUDE.md` imports files from outside it, Claude Code asks for approval and nobody answers. Launch grace should stop the run. Not tested live.
- **Idle login check.** It matches screens captured from logged-out Claude Code, but no live lane has hit it.
- **Live setup check.** `check_setup` with `live: true` waits up to 90 seconds. A proxy that hangs on a bad key shows up as unknown, not failed.

## Checks and review

- **Reviewer.** Not sandboxed. It is told only the task, your later messages and the change, but it runs as you and could find the first worker's session on disk.
- **Check detection.** Repo root only. A monorepo needs its commands saved with `repo_checks`.
- **Check environment.** Detected checks use the supervisor's environment. A missing dependency fails the check as if the worker broke it. Save a setup command, such as `tox`.

## Following PRs

- **PR polling.** No batching across PRs. Every followed PR is its own set of `gh api` calls. Many PRs in one repo use the rate limit fast.
- **Comments.** Every PR comment, a bot's included, counts as feedback, so a chatty bot spends fix rounds. The kernel skips its own comments by author, so a login that cannot read `gh api user`, such as a GitHub App token, fails every read.
- **Redaction.** Secret redaction in replies knows common token formats and the supervisor's secret-named variables. A secret in another shape can still reach the PR.
- **Old PR history.** `ak follow` on an older lane treats all the PR already shows as handled.
- **Turning following off.** For a repo, it applies only to lanes delivered after that. Use `ak follow LANE -off` for one already following.
- **Failed fix rounds.** A fix round that fails checks three times fails the lane. Its PR stays open and following stops until `retry_lane`.
- **Followed lanes.** A followed lane gets no judge verdicts or `merge_ready` item, since its findings go to the worker instead.
- **Skipped failures.** A failure skipped because the base failed too stays skipped for that head. If the base goes green later, no round starts for it.
- **Base comparison.** By check or job name, not by test. A new break in a job already red on the base stays hidden.
- **Steers.** A steer to a following lane starts a round outside the round limit.
- **Cleanup stalls.** Before it cleans up a lane whose PR closed without merging, the kernel reads the PR again on the tick. A slow or hung `gh` call there holds up every lane for up to the delivery timeout. Cleanup's other git and forge calls run off the tick.

## Everything else

- **Harness hooks.** Each hook the kernel gives a harness starts a separate `ak` process.
- **Kernel git calls skip your hooks.** The kernel's own git calls on a lane run none of your hooks and do not recurse into submodules, since a worker can write those (#100). So a `pre-push` secret scanner misses delivery pushes. On git 2.54, a hook a worker adds between the kernel's check and its call still runs. For Git LFS, the kernel runs `git lfs push` itself, and fails the push if `git-lfs` is not on its PATH but your config uses it.
- **SIGKILL.** A supervisor killed with SIGKILL leaves its delivery's `git` and `gh` calls running. The next supervisor's delivery takes a PR one of them opened as its own. A late `tmux new-session` can make the next start fail once.
- **Filters and merge drivers.** Kernel git calls turn them off from your config, since a worker can plant the code they load. So git-crypt, transcrypt and nbstripout do not apply in lane worktrees. The landed check can see a conflict a merge driver would have merged. The standard git-lfs filter still runs.
- **LFS.** The kernel fetches and pushes a lane's LFS objects in your checkout, under your config, so an `lfs.url` a worker commits is ignored, and an object only that URL has fails the checkout.
- **Changed git pointers.** The kernel runs no git in a lane worktree whose git pointer files or `config.worktree` were changed, since a worker could aim git at a config that runs its code. Checks, delivery and cleanup fail with `the worktree's git pointers changed` until you fix or remove the worktree. `gh` still reads the pointers unchecked.
- **Unsent notes.** Notes for `AK_NOTIFY_CMD` go through an outbox ([notifications](attention.md#notifications)), and a failed or unknown note waits for `resend_notifications`. But `silent` and `memory_budget` items held in away or quiet mode are never sent, not even as a digest when you are back.
- **Remote access.** There is no phone channel or remote access yet. The [dashboard](usage.md#dashboard) serves only localhost.
- **Race detector.** It needs cgo, so `go test ./...` does not run it. Run it by hand ([development](development.md)).

The hc backend and memory have gaps of their own, in [setup](setup.md#herdr-core-backend) and [memory](memory.md#gaps).
