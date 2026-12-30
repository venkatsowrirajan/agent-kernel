# Safety

This page says what agent-kernel's workers can reach, and which calls always stay with you.

## Workers run as you

There's no credential boundary yet.

- A worker runs as your OS user, with all your credentials: git and SSH keys, the `gh` login, registry tokens and your assistant's own login.
- Claude Code and `agy` workers start with `--dangerously-skip-permissions`, and Copilot CLI workers with `--yolo`.
- Nothing stops a worker from reading those credentials, pushing somewhere else or changing the kernel's own state.
- [Containment](internals.md#process-containment) caps how many processes a run can have, not what it can reach.
- Every worker runs on your machine.
- A Copilot worker without a [skills pin](skills.md) loads your own plugins, hooks and MCP servers, and `--yolo` approves their tools, so it uses your integrations as you.
- `COPILOT_ALLOW_ALL=true` trusts the worktree, so a Copilot worker also loads the repo's own skills, hooks and MCP servers. That matters on untrusted code.
- The reviewer isn't sandboxed either. It's told only the task, your messages and the change, but it runs as you and could find the first worker's session on disk.
- Once you enroll a PR to review it (`ak adopt -review`), a fork's too, the kernel reviews each new head the author pushes on its own. That review builds and tests the PR's code on your machine, as you, with your credentials. Enroll only PRs whose code you're willing to run.
- The kernel's own `git` calls run none of your hooks, so a `pre-push` secret scanner doesn't check a delivery push.
- The kernel's `git` calls in a lane worktree turn off your filters, merge drivers and hooks, so git-crypt, transcrypt and nbstripout don't apply there ([git guards](internals.md#git-guards-in-lane-worktrees)).

Future work: a sandbox that keeps workers away from your credentials.

## What stays with you

The kernel never merges. You do.

While you're away, the `merge-approved` and `decide` [away presets](attention.md#away-presets) let your assistant merge for you. It merges only a PR whose exact head has a clean factory-reviewer verdict and green CI, in a repo where you've allowed it. Each such merge is logged with the words of yours that allowed it.

Discarding work, closing PRs and deleting branches stay with you, away or not.

Automatic reviews happen only on PRs you enroll yourself with `adopt_pr` `review_only`, fork PRs included ([review-only follow](checks-and-review.md#review-only-follow)). On those PRs the kernel never pushes, never requests changes and never approves your own PR. By default it holds each review until you OK it.

## Keep the captain safe

The captain's chat runs as you too. [Captain mode](setup.md#captain-mode-and-the-sessionstart-hook) (`claude --agent agent-kernel:captain`) takes away its Edit, Write and Bash and its integrations' write tools. Read can still open files like `~/.ssh` and `~/.config/gh`.

Keep the captain safe with its tool list, not an OS box:

- Don't run the captain's process in a sandbox, and don't turn on Copilot CLI's sandbox in a captain. The kernel it starts would be boxed too, and couldn't push or open PRs.
- Claude Code's own sandbox covers only Bash, PowerShell and Monitor commands, so it leaves agent-kernel alone.
