# Quickstart

Install the plugin, ask your chat for a task, and get a PR back. You review and merge.

## You need

- macOS or Linux. agent-kernel doesn't build on Windows.
- `git` 2.38 or newer, and `tmux`.
- Claude Code or Copilot CLI, logged in.
- Go 1.26 or newer. The plugin builds agent-kernel from source.
- A logged-in `gh`, for PRs.

## Install

Run the two commands for the assistant you use:

```sh
# Claude Code
claude plugin marketplace add venkatsowrirajan/agent-kernel
claude plugin install agent-kernel@agent-kernel

# Copilot CLI
copilot plugin marketplace add venkatsowrirajan/agent-kernel
copilot plugin install agent-kernel@agent-kernel
```

Two settings can go in the shell profile that starts your assistant. Add each one only if it applies to you:

- You use Copilot CLI and not Claude Code: `export AK_HARNESS=copilot`. Workers default to Claude Code.
- Setup says your Claude Code or Copilot CLI version isn't verified: `export AK_ALLOW_UNVERIFIED=1`.

Without that second setting, agent-kernel runs only a verified version, or a newer patch of the newest verified one. A newer patch runs with a warning in setup and in each task's status. Setup names the verified versions.

Then start your assistant again from a new shell, so it loads the plugin and any settings you added.

## Ask for your first task

Pick a repo with an `origin` remote. A task branches from origin's default branch, or `main` when origin names none. The worker sees only what you've pushed, so push the commits it needs first.

Then ask in your chat:

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.

You run no commands for the task. The first time, the plugin builds agent-kernel. That can take a minute or two. Its setup skill then checks the rest and fixes what it can. It asks before it installs anything, clones a repo, stops a process or spends a model call on a login check.

## What you'll see

Your chat replies with a lane id, and you can keep chatting while it works. A lane is one task: a worker in its own git worktree, on a branch named `ak/<lane>`. The kernel keeps running in the background after your assistant exits.

1. The worker does the task. If it has a question, your chat asks you.
2. When it's done, the kernel runs the repo's checks itself. It uses checks you saved, or test and lint commands it finds in the repo. If it finds none, it asks you instead of delivering unchecked. [Checks and review](checks-and-review.md) has the details.
3. Once the checks pass, it pushes the branch and opens a PR. Your chat gives you the link.
4. Review comments, failing CI and conflicts on the PR go back to the same worker. By default it gets up to 5 fix rounds. Then it stops and asks you.
5. You merge. The kernel never merges. Once the PR merges, it removes the worktree and branch.

While it runs, try:

> How are my tasks going?

> Open the dashboard.

The second gives you a link to a page on localhost. It shows every lane and everything that needs you. The link works once, within 2 minutes.

## Captain session

On Claude Code you can also start a captain session. It sends repo work to lanes. It can read files and use the agent-kernel tools, but it has no Edit, Write or Bash. [Captain mode](setup.md#captain-mode-and-the-sessionstart-hook) lists its tools. The plugin ships no captain for Copilot CLI.

```sh
claude --agent agent-kernel:captain
```

A plain `claude` or `copilot` session with the plugin keeps all its tools and can still hand work to lanes.

## Update later

Run the two commands for the assistant you use, then start a new session:

```sh
# Claude Code
claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user

# Copilot CLI
copilot plugin marketplace update agent-kernel && copilot plugin update agent-kernel@agent-kernel
```

## Next

- [Run tasks](usage.md): everything you can ask for.
- [Away and notifications](attention.md): step away and get a push when something needs you.
- [Repos and workspaces](repos.md): register repos and group them.
- [Safety](safety.md): what workers can reach, and what stays with you.
- [Setup details](setup.md): the launcher, updates and what setup checks.
