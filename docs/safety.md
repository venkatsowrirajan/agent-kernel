# Safety

Workers are not sandboxed. They run on your machine, as you, with your credentials. Merging and deleting stay with you.

## Workers run as you

There's no credential boundary yet.

- A worker runs as your OS user, with all your credentials: git and SSH keys, the `gh` login, registry tokens and your assistant's own login. Nothing stops it from reading those credentials, pushing somewhere else or changing the kernel's own state. A careless or prompt-injected worker can do any of that.
- Claude Code and `agy` workers start with `--dangerously-skip-permissions`, and Copilot CLI workers with `--yolo`. A `muse` worker hands its work to a Muse agent, which also runs as you ([muse-cli](muse-cli.md)).
- [Containment](internals.md#process-containment) is Linux only, and only where the host allows it. It caps how many processes a run can have. It hides no files, credentials or network.
- A Copilot worker without a [skills pin](skills.md) loads your own plugins, hooks and MCP servers. `--yolo` approves their tools, so it uses your integrations as you.
- The kernel sets `COPILOT_ALLOW_ALL=true` to skip Copilot's trust dialog. That also trusts the worktree, so the repo's own skills, hooks and MCP servers load too. On untrusted code, that config can run as you.
- The reviewer isn't sandboxed either. It's told only the task, your messages and the change. But it runs as you, and it could find the first worker's session on disk.
- `ak adopt -review` enrolls a PR for review, a fork's too. The kernel then reviews each new head the author pushes, on its own. That review builds and tests the PR's code on your machine, as you, with your credentials. Enroll only PRs whose code you're willing to run.
- The kernel's own `git` calls run none of your hooks, so a `pre-push` secret scanner doesn't check a delivery push. In a lane worktree they also turn off your filters and merge drivers, so git-crypt, transcrypt and nbstripout don't apply there. The standard git-lfs filter still runs ([git guards](internals.md#git-guards-in-lane-worktrees)).

A [sandbox](https://github.com/venkatsowrirajan/agent-kernel/blob/main/docs/sandbox.md) that keeps workers away from your credentials is designed, not built. [Known gaps](https://github.com/venkatsowrirajan/agent-kernel/blob/main/docs/known-gaps.md) lists the rest of what isn't covered.

## What stays with you

The kernel itself never merges. You do.

While you're away, the `merge-approved` and `decide` [away presets](attention.md#away-presets) let your assistant merge for you. It merges only when the factory-reviewer verdict on the PR's exact head is clean (0 blocking, 0 should_fix) and every merge gate holds: green CI, standing approval or a light-mode repo, and your notes. Each such merge is logged with the words of yours that allowed it.

No preset lifts the hard limits. Discarding work, closing PRs and deleting branches stay with you, away or not.

## Keep the captain safe

The captain's chat runs as you too. [Captain mode](setup.md#captain-mode-and-the-sessionstart-hook) (`claude --agent agent-kernel:captain`) limits it to the agent-kernel tools, Read, Grep and Glob, and read-only integration tools. It has no Edit, Write or Bash. Read and Grep can still reach files like `~/.ssh` and `~/.config/gh`.

Keep the captain safe with its tool list, not an OS box:

- Don't run the captain's process in a sandbox, and don't turn on Copilot CLI's sandbox in a captain. The kernel it starts would be boxed too, and couldn't push or open PRs.
- Claude Code's own sandbox covers only Bash, PowerShell and Monitor commands, so it leaves agent-kernel alone.
