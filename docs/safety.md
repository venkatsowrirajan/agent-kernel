# Safety and known gaps

Workers are not sandboxed. They run on your machine, as you, with your credentials.
The kernel never merges, and discarding work, closing PRs and deleting branches stay with you.
The one merge exception is an away preset, under [what stays with you](#what-stays-with-you).

## Workers run as you

- A worker runs as your OS user, with git and SSH keys, the `gh` login, registry tokens and your assistant's login.
  Nothing stops it reading them, pushing elsewhere or changing the kernel's state.
  A careless or prompt-injected worker can do any of that.
- Claude Code and `agy` (Google Antigravity's agent CLI) start with `--dangerously-skip-permissions`.
  Copilot CLI starts with `--yolo`.
- A `muse` worker hands work to a Muse agent through a bridge directory (default `$AK_HOME/muse-bridge`).
  The kernel does not start or contain that agent.
  Whoever can write that directory can complete the lane ([muse-cli](muse-cli.md)).
- Without a [skills pin](skills.md), a Copilot worker loads your plugins, hooks and MCP servers.
  `--yolo` approves their tools, so it uses your integrations as you, `github-mcp-server` and your GitHub token included.
- With a pin, it runs in a separate worker home without them.
  Built-in `github-mcp-server` still runs there with your GitHub login.
  The agent-kernel server is always left out, so captain tools stay unreachable over MCP.
  Its shell still reaches `ak` and `ak.db`.
- `COPILOT_ALLOW_ALL=true` skips Copilot's trust dialog and trusts the worktree.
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

### What containment does not do

- [Containment](internals.md#process-containment) is Linux only, where the host allows unprivileged user namespaces.
  Each run gets its own namespace and a cap on task count (processes and threads) only.
  It does not block files, credentials or the network.
- `AK_PROC_CAP=0` turns it off. Leftovers that cleared their environment can then outlive a run.

Future work: a sandbox that keeps workers away from your credentials.

## What stays with you

The kernel itself never merges. You do.

While you are away, the `merge-approved` and `decide` [away presets](attention.md#away-presets) are the exception.
They let your assistant merge a PR only when its exact head has a clean factory-reviewer verdict, CI is green, and you allowed merges in that repo.
factory-reviewer is the review skills pack's reviewer, run as a fresh review lane.
That section lists every gate. Each merge is logged with the words of yours that allowed it.

No preset lets your assistant discard work, close PRs or delete branches, away or not.
On a review-only PR the kernel never pushes, requests changes or approves your own PR.
Each review waits as a draft until you OK it, by default.

## Keep the captain safe

The captain's chat runs as you too.
[Captain mode](setup.md#captain-mode-and-the-sessionstart-hook) (`claude --agent agent-kernel:captain`) limits it to agent-kernel tools, Read, Grep, Glob and read-only integration tools, with no Edit, Write or Bash.
Read and Grep can still reach `~/.ssh` and `~/.config/gh`.

- Do not sandbox the captain's process, or turn on Copilot CLI's sandbox in a captain.
  The kernel it starts would be boxed too and could not push or open PRs.
- Claude Code's sandbox covers only Bash, PowerShell and Monitor, so it leaves agent-kernel alone.

## Known gaps

Ordered by risk. The hc backend and memory have their own, in [setup](setup.md#herdr-core-backend) and [memory](memory.md#gaps).

### Secrets, git and code that runs as you

- **Redaction.** Replies redact common token formats and secret-named supervisor variables only.
  A secret in another shape can reach the PR.
- **Kernel git.** No hooks, no submodule recursion, since a worker can write those (#100).
  On git 2.54, a hook added between the kernel's check and its call still runs.
  It runs `git lfs push` itself, and fails the push if `git-lfs` is off its PATH but your config uses it.
- **Filters and merge drivers.** Turned off, since a worker can plant the code they load.
  The landed check can see a conflict a merge driver would have merged. git-lfs still runs.
- **Changed git pointers.** No git runs in a worktree whose pointer files or `config.worktree` changed.
  Checks, delivery and cleanup fail with `the worktree's git pointers changed` until you fix or remove it.
  `gh` reads the pointers unchecked.
- **LFS.** Objects move in your checkout, under your config, so a committed `lfs.url` is ignored.
  An object only that URL has fails the checkout.
- **SIGKILL.** It leaves delivery `git` and `gh` calls running.
  The next delivery takes a PR one opened as its own. A late `tmux new-session` can fail the next start once.

### Harnesses are verified narrowly

- **Claude Code.** Verified on 2.1.332, 2.1.349 and 2.1.351 only, checked once per launch pass.
  A newer 2.1.351 patch runs with a warning. Others need `AK_ALLOW_UNVERIFIED=1`.
  A launcher swapping `claude` after the check is not caught.
  `account_on_hold`, `verification_required` and expired OAuth have never been produced in a test.
- **agy.** Google Antigravity's CLI. Notes on 1.2.0 and 1.2.1, run only against a fake.
  No hooks. Liveness is its status row, read every 5 seconds, so a shorter turn can go unseen.
  Hooks are issue #95. Relaunch starts fresh. No login check or model choice.
  Reports through `ak worker`, skills through `ak worker skill`, runs in your agy home with your settings.
- **Copilot.** Verified on 1.0.123-2 only. A newer patch, such as 1.0.130-9, warns and runs.
  Reach is under [workers run as you](#workers-run-as-you).
- **Copilot quirks.** A slow MCP server can hold a start about 30 seconds.
  Commits carry `Co-authored-by: Copilot` and `Copilot-Session` trailers.
  Login shell reruns, so unset variables return unless `COPILOT_DISABLE_LOGIN_SHELL_ENV=1`.
  Ctrl-C cancels with no hook, so the run looks busy until its next turn.
  A judge on a model Copilot does not offer holds its slot to the 2-minute deadline.
- **Copilot context.** SessionStart context and non-allowlisted MCP instructions are ignored.
  The plugin re-adds the text on the first prompt, and after compaction on the next.
  No compaction guidance, post-compaction event or hook output, so no banner or watch line after one.
  `ak statusline copilot` shows no mode. Checked on 1.0.130-9.
- **muse.** Experimental bridge, not a native CLI. Verified on muse-cli 0.1.0 only.
  No skills pack, resume, interrupt, model or effort choice. Steering at the shim is lost.
  Relaunch starts fresh. Judge tiers refuse it.
  `review_harness` refuses `muse` unconditionally, so it cannot review. See [muse-cli](muse-cli.md).
- **Captain id and name.** The id comes only from the captain MCP server's environment, read once at start.
  agy sets none. A server from another harness's shell shows an unknown harness.
  A conversation switch without an MCP restart keeps the old id.
  Banner and `ak statusline` know only `agent-kernel:captain` or `captain`. A renamed copy looks full.
- **Names and instructions.** Integration tools assume MCP servers named `slack`, `jira`, `linear`, `datadog`.
  After handoff the client keeps the stub's short MCP instructions.
  A pre-build session gets the full text at its next resume, clear or compaction.

### Workers can stall or linger

- **Leftovers.** With containment, only daemon or service-manager work (Docker, `systemd-run`) escapes.
  Elsewhere only the `AK_TOKEN` in the environment finds them.
  Rewritten, cleared or another user's are missed. macOS ends only the harness's process group.
- **Worker daemons.** gpg-agent, a Gradle server and the like carry the run's token and die with it.
- **Worktree in use.** No relaunch while any process, your shell included, works there.
  No time limit. The captain hears after 2 minutes.
- **`busy-stale`.** Only a repo [judge](checks-and-review.md#the-judge) can nudge it, at most twice per run.
  Without one, nothing nudges or stops it.
- **Trust entries.** Worktrees are pre-trusted and entries stay after cleanup.
  Another Claude Code can overwrite a new entry first.
  The kernel re-records it and relaunches only if the dialog names its own worktree.
  After a supervisor restart, only for runs that process launched.
- **Supervisor down.** Worker calls fail after 30 seconds and the idle hook drops.
  A turn ending then stays busy until `busy-stale`, 30 minutes later.
  While a setup check fails, nothing starts a supervisor, so cancel, cleanup and discard queue too.
  An older supervisor keeps running without newer features until restarted.
- **Unkillable session.** The supervisor will not start. Queued commands wait for a manual kill.
- **Untested paths.** `CLAUDE.md` imports from outside the repo prompt with nobody to answer.
  Launch grace should stop the run. Not tested live.
  The idle login check matches captured logged-out screens. No live lane has hit it.
- **Live setup check.** `check_setup` with `live: true` waits up to 90 seconds.
  A proxy hanging on a bad key reads unknown, not failed.
- **tmux Enter.** It can drop with pasted text, so the backend waits 300 ms first.
  A missed nudge leads to the next, then the lane parks.
- **`wait_attention`.** Silent while waiting, so Claude Code's MCP timeouts apply.
  Capped at 29 minutes. Lower `CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT` or `MCP_TOOL_TIMEOUT` and long waits fail.

### Checks and review can mislead

- **Detection.** Repo root only. A monorepo saves commands with `repo_checks`.
- **Environment.** Detected checks use the supervisor's environment.
  A missing dependency fails as if the worker broke it. Save a setup command, such as `tox`.

### Following PRs can spend or miss

- **Polling.** No batching. Each PR is its own `gh api` calls, so many PRs drain the rate limit.
- **Comments.** Every comment, bots included, is feedback and spends fix rounds.
  Own comments are skipped by author, so a login that cannot read `gh api user` fails every read.
- **History and off switch.** `ak follow` on an older lane treats all shown as handled.
  Repo-level off applies only to later lanes. Use `ak follow LANE -off` for one already following.
- **Failed rounds.** Three check failures fail the lane. The PR stays open, following stops until `retry_lane`.
- **Followed lanes.** No judge verdicts or `merge_ready`. Findings go to the worker.
- **Skipped and base-red.** A failure skipped for a red base stays skipped for that head.
  Base comparison is by check or job name, so a new break in a red job stays hidden.
- **Steers.** One to a following lane starts a round outside the round limit.
- **Cleanup stalls.** A closed-unmerged lane's PR is re-read on the tick before cleanup.
  A hung `gh` there holds every lane to the delivery timeout. Other cleanup calls run off the tick.

### Notes, remote access and small limits

- **Unsent notes.** `AK_NOTIFY_CMD` notes go through an outbox ([notifications](attention.md#notifications)).
  Failed or unknown notes wait for `resend_notifications`.
  Held items are never sent, not even as a digest when you are back.
  Held kinds: `silent`, `memory_budget`, `memory_docs`, `model_mismatch`, `schedule_skipped`.
  `dash_action` is held from `wait_attention` too and gets no notify note.
  `needs_attention` and the catch-up still list them.
- **Remote access.** No phone channel yet. The [dashboard](dashboard.md) serves only localhost.
- **Small limits.** No prebuilt binaries, so building `ak` needs Go.
  Each harness hook starts a separate `ak` process.
  The race detector needs cgo, so `go test ./...` skips it. Run it by hand ([development](development.md)).
