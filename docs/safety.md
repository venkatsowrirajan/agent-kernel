# Safety

Workers are not sandboxed. They run on your machine, as you, with your credentials. The kernel never merges, and discarding work, closing PRs and deleting branches always stay with you.

## Workers run as you

- A worker runs as your OS user, with all your credentials: git and SSH keys, the `gh` login, registry tokens and your assistant's own login. Nothing stops it from reading those credentials, pushing somewhere else or changing the kernel's own state. A careless or prompt-injected worker can do any of that.
- Claude Code and `agy` workers start with `--dangerously-skip-permissions`, and Copilot CLI workers with `--yolo`. A `muse` worker hands its work to a Muse agent through a bridge directory (default `$AK_HOME/muse-bridge`). The kernel doesn't start or contain that agent, and whoever can write that directory can complete the lane ([muse-cli](muse-cli.md)).
- [Containment](internals.md#process-containment) is Linux only, and only where the host allows it. It caps how many processes a run can have. It doesn't block files, credentials or the network.
- A Copilot worker without a [skills pin](skills.md) loads your own plugins, hooks and MCP servers. `--yolo` approves their tools, so it uses your integrations as you.
- The kernel sets `COPILOT_ALLOW_ALL=true` to skip Copilot's trust dialog. That also trusts the worktree, so the repo's own skills, hooks and MCP servers load too. On untrusted code, the repo's hooks and MCP servers then run as you.
- The reviewer isn't sandboxed either. It's told only the task, your messages and the change. But it runs as you, and it could find the first worker's session on disk.
- `ak adopt -review` follows a PR only to review it, a fork's too, and only when you ask. The kernel then reviews each new head the author pushes, on its own. That review builds and tests the PR's code on your machine, as you, with your credentials. Enroll only PRs whose code you're willing to run ([review-only follow](checks-and-review.md#review-only-follow)).
- The kernel's own `git` calls run none of your hooks, so a `pre-push` secret scanner doesn't check a delivery push. In a lane worktree they also turn off your filters and merge drivers, so git-crypt, transcrypt and nbstripout don't apply there. The standard git-lfs filter still runs ([git guards](internals.md#git-guards-in-lane-worktrees)).

Future work: a [sandbox](internals.md#sandbox-design) that keeps workers away from your credentials.

## What stays with you

The kernel itself never merges. You do.

While you're away, the `merge-approved` and `decide` [away presets](attention.md#away-presets) let your assistant merge for you. It merges a PR only when its exact head has a clean factory-reviewer verdict, CI is green, and you've allowed merges in that repo. The away presets section lists every gate. Each such merge is logged with the words of yours that allowed it.

No preset lets your assistant discard work, close PRs or delete branches. Those stay with you, away or not.

On a PR you enroll for review only, the kernel never pushes, never requests changes and never approves your own PR. By default each review waits as a draft until you OK it.

## Keep the captain safe

The captain's chat runs as you too. [Captain mode](setup.md#captain-mode-and-the-sessionstart-hook) (`claude --agent agent-kernel:captain`) limits it to the agent-kernel tools, Read, Grep and Glob, and read-only integration tools. It has no Edit, Write or Bash. Read and Grep can still reach files like `~/.ssh` and `~/.config/gh`.

Keep the captain safe with its tool list, not an OS box:

- Don't run the captain's process in a sandbox, and don't turn on Copilot CLI's sandbox in a captain. The kernel it starts would be boxed too, and couldn't push or open PRs.
- Claude Code's own sandbox covers only Bash, PowerShell and Monitor commands, so it leaves agent-kernel alone.
