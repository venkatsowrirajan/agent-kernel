# Quickstart

This page takes you from install to your first PR from agent-kernel in about five minutes.

## You need

- A Unix system, like macOS or Linux. It doesn't build on Windows.
- `git` 2.38 or newer, and `tmux`.
- Claude Code or Copilot CLI.
- Go 1.26 or newer, since the plugin builds agent-kernel from source.
- A logged-in `gh`, for PRs.

## Install

Install the plugin into the assistant you use:

```sh
# Claude Code
claude plugin marketplace add venkatsowrirajan/agent-kernel
claude plugin install agent-kernel@agent-kernel

# Copilot CLI
copilot plugin marketplace add venkatsowrirajan/agent-kernel
copilot plugin install agent-kernel@agent-kernel
```

Then add these to the shell profile that starts your assistant, and start it again from a new shell:

```sh
# Only if you use Copilot CLI and not Claude Code. Workers default to Claude Code.
export AK_HARNESS=copilot

# Only if your Claude Code or Copilot CLI is older than the version agent-kernel
# was verified on, or a newer minor or major.
export AK_ALLOW_UNVERIFIED=1
```

Both assistants update themselves, so yours is probably newer than the verified version. A newer patch of it runs with a warning in setup and in each task's status. Without `AK_ALLOW_UNVERIFIED=1`, an older version or a newer minor or major fails setup, and every task is refused.

To update later, run the pair for your assistant, then start a new session:

```sh
claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user
copilot plugin marketplace update agent-kernel && copilot plugin update agent-kernel@agent-kernel
```

## Ask for your first task

Pick a repo with an `origin` remote. A task starts from origin's default branch (or `main`), so push anything the worker should see. Then ask in your chat:

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.

You don't run any commands yourself. The first time, the plugin builds agent-kernel, which can take a minute or two. Its setup skill then fixes what's missing. It asks before it installs anything, clones a repo, stops a process or spends a model call on a login check.

## What you'll see

Your chat replies with a lane id, and you can keep talking to it. A lane is one task: a worker in its own git worktree, on a branch named `ak/<lane>`. The kernel keeps running in the background after your assistant exits.

1. The worker does the task. If it has a question, your chat asks you.
2. When it's done, the kernel runs the repo's tests and lint itself.
3. It pushes the branch, opens a PR and your chat gives you the link.
4. Review comments, red CI and conflicts on the PR go back to the same worker, up to 5 rounds.
5. You merge. Once the PR merges, the kernel removes the worktree and branch.

While it runs, try:

> How are my tasks going?

> Open the dashboard.

The second gives you a link to a page on localhost with every lane and everything that needs you. The link works once, within 2 minutes.

## Captain session

Plain `claude` or `copilot` with the plugin keeps all its tools, and you can still hand it work for lanes. On Claude Code you can also start a captain session, which sends repo work to lanes and has no Edit, Write or Bash:

```sh
claude --agent agent-kernel:captain
```

## Next

- [Run tasks](usage.md): everything you can ask for.
- [Away and notifications](attention.md): step away and get a push when something needs you.
- [Repos and workspaces](repos.md): register repos and group them.
- [Safety](safety.md): what workers can reach, and what stays with you.
