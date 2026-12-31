# Quickstart

Three steps get you a first PR:

1. [Install](#install) the plugin.
2. [Ask for a task](#ask-for-your-first-task) in chat.
3. Review and merge the PR it opens.

## You need

- macOS or Linux. agent-kernel doesn't build on Windows.
- `git` 2.38 or newer, and `tmux`.
- Claude Code or Copilot CLI, logged in.
- Go 1.26 or newer. The plugin builds agent-kernel from source.
- A logged-in `gh`, for PRs.

## Install

### 1. Install the plugin

Run the two commands for the assistant you use:

```sh
# Claude Code
claude plugin marketplace add venkatsowrirajan/agent-kernel
claude plugin install agent-kernel@agent-kernel

# Copilot CLI
copilot plugin marketplace add venkatsowrirajan/agent-kernel
copilot plugin install agent-kernel@agent-kernel
```

### 2. Add settings, only if they apply

Add these to the shell profile that starts your assistant:

| If this is you | Add this |
| --- | --- |
| You use Copilot CLI, not Claude Code (workers default to Claude Code). | `export AK_HARNESS=copilot` |
| Setup says your Claude Code or Copilot CLI version isn't verified. | `export AK_ALLOW_UNVERIFIED=1` |

Without `AK_ALLOW_UNVERIFIED=1`, agent-kernel runs only:

- a verified version, or
- a newer patch of the newest verified version, with a warning in setup and in each task's status.

Setup tells you when your version isn't verified. [Configuration](configuration.md) lists the verified versions.

### 3. Start a new session

Start your assistant again from a new shell, so it loads the plugin and settings.

## Ask for your first task

### 1. Pick a repo

- Use a repo with an `origin` remote.
- A task branches from origin's default branch, or `main` when origin names none.
- The task sees only what you've pushed. Push the commits it needs first.

### 2. Ask in chat

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.

You run no commands for the task.

### 3. Wait for first-run setup

- The first time, the plugin builds agent-kernel. That can take a minute or two.
- The plugin's setup skill then checks the rest and fixes what it can.
- The setup skill asks before it installs anything, clones a repo, stops a process, or spends a model call on a login check.

## What you'll see

Your chat replies with a lane id. A lane is one task, done by a worker: a Claude Code or Copilot CLI session in its own git worktree, on a branch named `ak/<lane>`. You can keep chatting while it runs.

The kernel, agent-kernel's background process, keeps running after your assistant exits.

### From task to PR

1. The worker does the task. If it has a question, your chat asks you.
2. When it's done, the kernel runs the repo's checks itself.
    - It uses checks you saved, or test and lint commands it finds in the repo.
    - If it finds none, it asks you instead of delivering unchecked.
    - [Checks and review](checks-and-review.md) has the details.
3. Once the checks pass, it pushes the branch and opens a PR. Your chat gives you the link.
4. Review comments, failing CI, and conflicts on the PR go back to the same worker.
    - By default it gets up to 5 fix rounds. Then it stops and asks you.
5. You merge. The kernel never merges.
    - Once the PR merges, it removes the worktree and branch.
    - While you're away, the `merge-approved` [away preset](attention.md#away-presets) lets your assistant merge a PR with a clean review and green CI, in a repo where you allowed it.

### While it runs

Try asking:

> How are my tasks going?

> Open the dashboard.

That one gives you a one-time link to a page on localhost, good for 2 minutes. It shows every lane and everything that needs you.

A plain `claude` or `copilot` session with the plugin keeps all its tools and can hand work to lanes with the agent-kernel MCP tools.

## Update later

Run the two commands for the assistant you use:

```sh
# Claude Code
claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user

# Copilot CLI
copilot plugin marketplace update agent-kernel && copilot plugin update agent-kernel@agent-kernel
```

Then start a new session.

## Captain session

Optional, and Claude Code only. A captain session sends repo work to lanes.

```sh
claude --agent agent-kernel:captain
```

- It can read files and use the agent-kernel tools.
- It has no Edit, Write, or Bash. [Captain mode](setup.md#captain-mode-and-the-sessionstart-hook) lists its tools.

A plain `claude` or `copilot` session keeps all its tools and can still hand work to lanes.

## Next

- [Run tasks](usage.md): everything you can ask for.
- [Away and notifications](attention.md): step away and get a push when something needs you.
- [Repos and workspaces](repos.md): register repos and group them.
- [Safety](safety.md): what workers can reach, and what stays with you.
- [Setup details](setup.md): the launcher, updates, and what setup checks.
