# Known gaps

## Agent and setup

- Claude Code is the default adapter, verified on 2.1.332, 2.1.349 and 2.1.351 only. The kernel checks `claude --version` once per launch pass. A newer patch of 2.1.351 runs with a warning in `check_setup` and the lane's status, and other versions are refused unless `AK_ALLOW_UNVERIFIED=1`. A launcher that upgrades Claude Code or runs a different `claude` after that check isn't caught. `account_on_hold`, `verification_required` and an expired OAuth token have never been produced in a test.
- The `agy` adapter is built from notes on agy 1.2.0 and 1.2.1 and has only run against a fake `agy`. It uses no hooks, so liveness comes from its status row every 5 seconds and a shorter turn can go unseen. Using agy 1.4.x's hooks is issue #95. A relaunch starts fresh from the brief, there's no login check, it reports through `ak worker`, not MCP, and the lane can't pick a model. Its skills pack comes from `ak worker skill`, not a plugin, and it runs in your own agy home with your settings, not one of its own.
- The Copilot CLI adapter is verified on 1.0.123-2 only. A newer patch, such as 1.0.130-9, runs with a warning, like Claude Code's. A Copilot worker loads your own plugins, hooks, MCP servers and settings, and `--yolo` approves all their tools, so it uses your integrations (and `github-mcp-server` with your GitHub token) as you. A lane with a [skills pin](skills.md) is the exception. The agent-kernel server is always left out, so a worker can't reach the captain tools over MCP, though its shell still reaches `ak` and `ak.db` ([safety](safety.md)). `COPILOT_ALLOW_ALL=true` trusts the worktree, so the repo's own skills, hooks and MCP servers load too, which matters on untrusted code.
- More Copilot worker quirks: a slow MCP server of yours can hold a start for about 30 seconds. Commits carry `Co-authored-by: Copilot` and `Copilot-Session` trailers. Copilot reruns your login shell for the agent's commands, so a variable the launch script unset comes back unless `COPILOT_DISABLE_LOGIN_SHELL_ENV=1`. Ctrl-C in a worker's session cancels the turn with no hook, so the run looks busy until its next turn. A Copilot judge on a model Copilot doesn't offer holds its slot until the decision's 2-minute deadline.
- The `muse` harness is experimental: a bridge, not a native Muse CLI: `demo/muse-cli` speaks the Claude Code surface and hands work to a Muse agent through `$MUSE_BRIDGE_DIR` files. Verified on muse-cli 0.1.0 only. No skills pack, resume, interrupt, model or effort selection; steering typed at the shim is lost, and a relaunch starts fresh from the brief. Judge model tiers and review_harness refuse it (no skills pack, so no review lanes); see [muse-cli](muse-cli.md).
- The captain session's id comes only from the captain MCP server's environment. agy has none, and a server started from a Copilot bash shell or from another harness's shell shows an unknown harness. The id is read once at start, so a conversation switch without an MCP restart keeps the old one.
- The plugin needs Go to build `ak`. There are no prebuilt binaries.
- After the launcher hands a session to the real server, the client keeps the stub's short MCP instructions. A session that started before the first build gets the routing rule and notes at its next resume, clear or compaction.
- Copilot CLI ignores a SessionStart hook's context and MCP instructions from servers not on its allowlist. The plugin adds the same text on the first prompt instead, and after a compaction on the next prompt.
- Copilot CLI (checked on 1.0.130-9) can't take guidance for its compaction summary from a hook, has no event after a compaction, and shows the user nothing a hook prints. So under Copilot there's no PreCompact guidance, no mode banner, no watch line after a compaction, and `ak statusline copilot` shows no mode.
- The mode banner and `ak statusline` know a captain only by the name `agent-kernel:captain` or `captain`. A renamed copy shows as a full session.
- The captain's integration tools assume MCP servers named `slack`, `jira`, `linear` and `datadog` ([captain mode](setup.md#captain-mode-and-the-sessionstart-hook)).
- `wait_attention` sends nothing while it waits, so Claude Code's tool timeouts (`CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT` and `MCP_TOOL_TIMEOUT`) apply. It waits at most 29 minutes to stay under their defaults. Set either lower and a long wait fails.
- While a setup check fails and no supervisor runs, nothing starts one, so `cancel_lane`, `cleanup_lane` and `discard_lane` stay queued too.
- A supervisor from an older `ak` keeps running without newer features until you restart it.

## Workers

- On tmux a TUI can drop an Enter that comes with pasted text, so the backend waits 300 ms first. A nudge that doesn't land leads to the next one and then a park.
- Leftover processes: where [containment](internals.md#process-containment) runs, the kernel misses only work a worker hands to a daemon or service manager (Docker, `systemd-run`). Elsewhere it finds them only by the `AK_TOKEN` in their environment, and misses ones that rewrite or clear it, or run as another user. On macOS it ends only the harness's process group.
- A daemon a worker happens to start, such as gpg-agent or a Gradle server, carries the run's token and is killed when the run ends.
- A lane doesn't relaunch while any process works in its worktree, your own shell included. It waits with no limit, and the captain hears about it after 2 minutes.
- `busy-stale` only reports. Nothing stops or nudges a worker that's busy but silent.
- The kernel trusts each lane worktree ahead of time, since nobody can answer the trust dialog, and the entries stay after cleanup. Another Claude Code can save over a new entry before the worker reads it. The kernel then records it again and relaunches if the dialog names the run's own worktree, and leaves any other dialog to launch grace. After a supervisor restart in a new process, it does this only for runs that process launched.
- A worker reaches the kernel only through the supervisor's socket. While no supervisor runs, its calls fail after 30 seconds and its idle hook is dropped, so a worker that ends a turn during an outage stays busy until it reads `busy-stale` 30 minutes later.
- If the kernel can't kill a session, the supervisor won't start, and every queued command waits until someone kills it by hand.
- If a repo's `CLAUDE.md` imports files from outside it, Claude Code asks for approval and nobody answers. Launch grace should stop the run. Not tested live.
- The idle login check matches screens captured from logged-out Claude Code, but no live lane has hit it.
- `check_setup` with `live: true` waits up to 90 seconds. A proxy that hangs on a bad key shows up as unknown, not failed.

## Checks and review

- The reviewer isn't sandboxed. It's told only the task, your later messages and the change, but it runs as you and could find the first worker's session on disk.
- Check detection looks only at the top of the repo. A monorepo needs its commands saved with `repo_checks`.
- Detected checks use the supervisor's environment, so a missing dependency fails the check as if the worker broke it. Save a command that sets up the environment (`tox`, say).

## Following PRs

- Every followed PR is its own set of `gh api` calls, and nothing batches them across PRs, so many PRs in one repo use the rate limit fast.
- Every comment counts, bots' included, so a chatty bot spends fix rounds. The kernel skips its own comments by author, so a login that can't read `gh api user` (a GitHub App token) fails every read.
- Secret redaction in replies knows common token formats and the supervisor's secret-named variables. A secret in another shape can still reach the PR.
- `ak follow` on an older lane treats everything the PR already shows as handled.
- Turning following off for a repo applies only to lanes delivered after that. Use `ak follow LANE -off` for one already following.
- A fix round that fails checks three times fails the lane. Its PR stays open and following stops until `retry_lane`.
- A followed lane gets no judge verdicts or `merge_ready` item, since its findings go to the worker instead.
- A failure skipped because the base failed too stays skipped for that head. If the base goes green later, no round starts for it.
- The base comparison matches by check or job name, not by test, so a new break in a job already red on the base stays hidden.
- A steer to a following lane starts a round outside the round limit.
- Before it cleans up a lane whose PR closed without merging, the kernel reads the PR again on the tick. A slow or hung `gh` call there holds up every lane for up to the delivery timeout. The cleanup's other git and forge calls run off the tick.

## Everything else

- Each hook is a separate `ak` process start.
- The kernel's own git calls on a lane run none of your hooks and don't recurse into submodules, since a worker can write those (#100). So a `pre-push` secret scanner doesn't check a delivery push. On git 2.54 a hook a worker adds between the kernel's check and its call still runs. For Git LFS the kernel runs `git lfs push` itself, and fails the push if `git-lfs` isn't on its PATH but your config uses it.
- A supervisor killed with SIGKILL leaves its delivery's `git` and `gh` calls running. The next supervisor's delivery takes a PR one of them opened as its own. A late `tmux new-session` left the same way can make the next start fail once.
- Kernel git calls turn off filters and merge drivers from your config, since a worker can plant the code they load. So git-crypt, transcrypt and nbstripout don't apply in lane worktrees, and the landed check can see a conflict that a merge driver would have merged. The standard git-lfs filter still runs.
- The kernel fetches and pushes a lane's LFS objects in your checkout, under your config, so an `lfs.url` a worker commits is ignored, and an object only that URL has fails the checkout.
- The kernel runs no git in a lane worktree whose git pointer files or `config.worktree` were changed, since a worker could aim git at a config that runs its code. Checks, delivery and cleanup fail with `the worktree's git pointers changed` until you fix or remove the worktree. `gh` still reads the pointers unchecked.
- Notes for `AK_NOTIFY_CMD` go through an outbox ([notifications](attention.md#notifications)), and a failed or unknown note waits for `resend_notifications`, but `silent` and `memory_budget` items held in away or quiet mode are never sent, not even as a digest when you're back. The [attention budget](attention.md#attention-budget) shows its caps but holds no work yet. No phone channel or remote access yet. The [dashboard](dashboard.md) serves only localhost, and its Captain panel is a placeholder.
- The race detector needs cgo, so it isn't part of the default `go test ./...`. Run it by hand ([development](development.md)).

The hc backend and memory have gaps of their own, in [setup](setup.md#herdr-core-backend) and [memory](memory.md#gaps).
