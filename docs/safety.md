# Safety and known gaps

Workers are not sandboxed. They run on your machine, as you, with your credentials.
The kernel never merges. Discarding work, closing PRs and deleting branches stay with you.

## Workers run as you

- A worker runs as your OS user, with git and SSH keys, the `gh` login, registry tokens and your assistant's login.
  Nothing stops it reading them, pushing elsewhere or changing the kernel's state.
  A careless or prompt-injected worker can do any of that.
- Claude Code and `agy` (Google Antigravity's agent CLI) start with `--dangerously-skip-permissions`.
  Copilot CLI and `muse` (Meta's Muse Code CLI) start with `--yolo`.
- A `muse` worker's model runs on Meta-hosted inference. The kernel sets
  `MUSE_EXPERIMENTAL_FOREIGN_PERSONAL_CONTEXT_KILL=on`, so muse doesn't send your `~/.claude` rules there
  ([Meta Muse](muse.md#how-the-kernel-drives-it)).
- Without a [skills pin](skills.md), a Copilot worker loads your plugins, hooks and MCP servers.
  `--yolo` approves their tools, so it uses your integrations as you, `github-mcp-server` and your GitHub token included.
- With a pin, it runs in a separate worker home without them.
  Built-in `github-mcp-server` still runs there with your GitHub login.
  The agent-kernel server is always left out, so captain tools stay unreachable over MCP.
  The worker's shell still reaches `ak` and `ak.db`.
- The kernel sets `COPILOT_ALLOW_ALL=true`, which skips Copilot's trust dialog and trusts the worktree.
  Without a pin, the repo's skills, hooks and MCP servers load too.
  On untrusted code they run as you.
- The reviewer is not sandboxed either.
  It is told only the task, your messages and the change, but runs as you.
  It could find the first worker's session on disk.
- `ak adopt -review` follows a PR, a fork's too, only to review it and only when you ask.
  Each new head is reviewed on its own, building and testing its code as you, with your credentials.
  Enroll only PRs whose code you are willing to run ([review-only follow](checks-and-review.md#review-only-follow)).
- The kernel's `git` calls run none of your hooks, so a `pre-push` secret scanner misses delivery pushes.
  In lane worktrees they turn off filters and merge drivers, so git-crypt, transcrypt and nbstripout do not apply.
  The standard git-lfs filter still runs ([git guards](internals.md#git-guards-in-lane-worktrees)).

Future work: a sandbox that keeps workers away from your credentials.

### What containment does not do

- [Containment](internals.md#process-containment) is Linux only, where the host allows unprivileged user namespaces.
  Each run gets its own user namespace with a cap on processes and threads, and the kernel kills what is left when the run ends.
  It does not block files, credentials or the network.
- `AK_PROC_CAP=0` turns it off. Leftovers that cleared their environment can then outlive a run.

## What stays with you

The kernel itself never merges. You do.

While you are away, the `merge-approved` and `decide` [away presets](attention.md#away-presets) are the exception.
They let your assistant merge a PR only when factory-reviewer, the kernel's reviewer, gives its exact head a clean verdict, CI is green, and you allowed merges in that repo.
[Away presets](attention.md#away-presets) lists every gate. Each merge is logged with the words of yours that allowed it.

No preset lets your assistant discard work, close PRs or delete branches, away or not.
On a review-only PR the kernel never pushes and never requests changes. It never approves your own PR.
Each review waits as a draft until you OK it, by default.

## Keep the captain safe

The captain's chat runs as you too, with all its usual tools.
It can still reach `~/.ssh` and `~/.config/gh`.

- Do not sandbox the captain's process, or turn on Copilot CLI's sandbox in a captain.
  The kernel it starts would be boxed too and could not push or open PRs.
- Claude Code's sandbox covers only Bash, PowerShell and Monitor, so it leaves agent-kernel alone.

## Known gaps

Ordered by risk, highest first. The Herdr Core (hc) session backend and memory have their own gaps, in [setup](setup.md#herdr-core-backend) and [memory](memory.md#gaps).

### Secrets, git and code that runs as you

- **Redaction.** Replies redact common token formats and secret-named supervisor variables only.
  A secret in another shape can reach the PR.
- **Kernel git.** It skips your hooks and submodules, since a worker can write those ([#100](https://github.com/venkatsowrirajan/agent-kernel/issues/100)). On git 2.54, a hook added between the kernel's check and its call still runs.
  The kernel runs `git lfs push` itself, and fails the push if your config uses `git-lfs` but it is not on the kernel's PATH.
- **Merge drivers.** They are off, so the landed check can see a conflict a merge driver would have merged.
- **Changed git pointers.** No git runs in a worktree whose pointer files or `config.worktree` changed.
  Checks, delivery and cleanup fail with `the worktree's git pointers changed` until you fix or remove it.
  `gh` reads the pointers unchecked.
- **LFS.** Objects move in your checkout, under your config, so a committed `lfs.url` is ignored.
  An object only that URL has fails the checkout.
- **SIGKILL.** A supervisor killed with SIGKILL leaves its delivery's `git` and `gh` calls running.
  The next supervisor's delivery treats a PR one of those calls opened as its own. A late `tmux new-session` can fail the next start once.

### Harnesses are verified narrowly

- **Claude Code.** Verified on 2.1.332, 2.1.349 and 2.1.351 only, checked once each time the supervisor starts a round of launches.
  A newer 2.1.351 patch runs with a warning. Others need `AK_ALLOW_UNVERIFIED=1`.
  A launcher swapping `claude` after the check is not caught.
  `account_on_hold`, `verification_required` and expired OAuth have never been produced in a test.
- **agy.** Verified on agy 1.6.7, and earlier built from notes on 1.2.0 and 1.2.1.
  A newer 1.6.7 patch runs with a warning. Others need `AK_ALLOW_UNVERIFIED=1`.
  Workers on agy 1.6.0+ start with `--no-server` so they do not attach to a shared local CLI server, and pass session-only trust via `--settings` without mutating `~/.gemini/antigravity-cli/settings.json`. Older versions (1.2.0 and 1.2.1) still write `trustedWorkspaces` into `settings.json`.
  Model and reasoning effort pass through `--model` and `--effort` (`AK_AGY_MODEL`, `AK_AGY_REASONING_EFFORT`), which require agy 1.6.0+. On older versions or when `agy --version` fails, launch is refused before starting the worker. On agy 1.6.7, invalid or conflicting values exit 1 with stderr starting `error: invalid model selection (`.
  No hooks wired up yet. Liveness is its status row, read every 5 seconds, so a shorter turn can go unseen.
  agy 1.4.x hooks are issue [#95](https://github.com/venkatsowrirajan/agent-kernel/issues/95). Relaunch starts fresh.
  Login is checked via `agy login --status` without copying raw account output into status details.
  Reports through `ak worker`, skills through `ak worker skill`, runs in your agy home with your settings.
- **Copilot.** Verified on 1.0.123-2 only. A newer patch, such as 1.0.130-9, warns and runs.
  Reach is under [workers run as you](#workers-run-as-you).
- **Copilot quirks.** A slow MCP server can hold a start about 30 seconds.
  Commits carry `Co-authored-by: Copilot` and `Copilot-Session` trailers.
  Copilot reruns your login shell for each command, so a variable the launch script unset comes back unless `COPILOT_DISABLE_LOGIN_SHELL_ENV=1`.
  Ctrl-C cancels with no hook, so the run looks busy until its next turn.
  A judge on a model Copilot does not offer holds its slot to the 2-minute deadline.
- **Copilot context.** SessionStart context and non-allowlisted MCP instructions are ignored.
  The plugin re-adds the text on the first prompt, and after compaction on the next.
  Copilot takes no compaction guidance from a hook, has no event after a compaction and shows nothing a hook prints. So after a compaction there is no mode banner or watch line.
  `ak statusline copilot` shows no mode. Checked on 1.0.130-9.
- **muse.** Experimental. Verified on muse 0.1.0, and not yet run against a live muse here.
  No skills pack, model or effort choice. Judge tiers refuse it.
  `review_harness` refuses `muse` unconditionally, so it cannot review. See [Meta Muse](muse.md).
- **Captain id and name.** The id comes only from the captain MCP server's environment, read once at start.
  agy sets none. A server from another harness's shell shows an unknown harness.
  A conversation switch without an MCP restart keeps the old id.
- **MCP instructions.** When the launcher hands a session to the real server, the client keeps the launcher's short MCP instructions.
  A session started before `ak` was first built gets the full text at its next resume, clear or compaction.

### Workers can stall or linger

- **Leftovers.** With containment, only daemon or service-manager work (Docker, `systemd-run`) escapes.
  Without containment, the kernel finds leftovers only by the `AK_TOKEN` in their environment.
  It misses ones that rewrite or clear it, or run as another user. On macOS it ends only the harness's process group.
- **Worker daemons.** gpg-agent, a Gradle server and the like carry the run's token and die with it.
- **Worktree in use.** No relaunch while any process, your shell included, works there.
  No time limit. The captain hears after 2 minutes.
- **`busy-stale`.** A busy worker that stays silent shows as `busy-stale`. Only a repo [judge](checks-and-review.md#the-judge) can nudge it, at most twice per run.
  Without one, nothing nudges or stops it.
- **Trust entries.** Nobody can answer Claude Code's trust dialog, so the kernel trusts each worktree ahead of time. The entries stay after cleanup.
  Another Claude Code can overwrite a new entry before the worker reads it.
  The kernel then records it again and relaunches, but only if the dialog names the run's own worktree. Launch grace handles any other dialog.
  After a supervisor restart, it does this only for runs the new process launched.
- **Supervisor down.** A worker reaches the kernel only through the supervisor's socket.
  While none runs, the worker's calls fail after 30 seconds and its idle hook drops.
  A turn ending then stays busy until `busy-stale`, 30 minutes later.
  While a setup check fails, nothing starts a supervisor, so cancel, cleanup and discard queue too.
  An older supervisor keeps running without newer features until restarted.
- **Unkillable session.** The supervisor will not start. Queued commands wait for a manual kill.
- **Untested paths.** If a repo's `CLAUDE.md` imports files from outside the repo, Claude Code asks for approval and nobody answers.
  Launch grace should stop the run. Not tested live.
  The idle login check matches captured logged-out screens. No live lane has hit it.
- **Live setup check.** `check_setup` with `live: true` waits up to 90 seconds.
  A proxy hanging on a bad key reads unknown, not failed.
- **tmux Enter.** It can drop with pasted text, so the backend waits 300 ms first.
  A missed nudge leads to the next, then the lane parks.
- **`wait_attention`.** Silent while waiting, so Claude Code's MCP timeouts apply.
  Capped at 29 minutes. Lower `CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT` or `MCP_TOOL_TIMEOUT` and long waits fail.

### Checks can mislead

- **Detection.** Repo root only. In a monorepo, save its commands with `repo_checks`.
- **Environment.** Detected checks use the supervisor's environment.
  A missing dependency fails as if the worker broke it. Save a setup command, such as `tox`.

### Following PRs can spend or miss

- **Polling.** No batching. Each PR is its own `gh api` calls, so many PRs drain the rate limit.
- **Comments.** Every comment, bots included, is feedback and spends fix rounds.
  The kernel skips its own comments by author, so a login that cannot read `gh api user`, such as a GitHub App token, fails every read.
- **History and off switch.** `ak follow` on an older lane treats everything the PR already shows as handled.
  Repo-level off applies only to later lanes. Use `ak follow LANE -off` for one already following.
- **Failed rounds.** A fix round that fails checks three times fails the lane. The PR stays open, and following stops until `retry_lane`.
- **Followed lanes.** No judge verdicts or `merge_ready`. Findings go to the worker.
- **Skipped and base-red.** A failure skipped because the base failed too stays skipped for that head. If the base goes green later, no round starts for it.
  Base comparison is by check or job name, not by test, so a new break in a job already red on the base stays hidden.
- **Steers.** One to a following lane starts a round outside the round limit.
- **Cleanup stalls.** A closed-unmerged lane's PR is re-read on the tick before cleanup.
  A hung `gh` there holds up every lane for up to the delivery timeout. Cleanup's other calls run off the tick.

### Notes, remote access and small limits

- **Unsent notes.** `AK_NOTIFY_CMD` notes go through an outbox ([notifications](attention.md#notifications)).
  Failed or unknown notes wait for `resend_notifications`.
  In away or quiet mode, these kinds are held: `silent`, `memory_budget`, `memory_docs`, `model_mismatch` and `schedule_skipped`.
  Held items are never sent, not even as a digest when you are back.
  `dash_action` items are held from `wait_attention` too, and never get a note.
  `needs_attention` and the catch-up still list them all.
- **Remote access.** No phone channel yet. The [dashboard](usage.md#dashboard) serves only localhost.
- **Small limits.** No prebuilt binaries, so building `ak` needs Go.
  Each harness hook starts a separate `ak` process.
  The race detector needs cgo, so `go test ./...` skips it. Run it by hand ([development](development.md)).
