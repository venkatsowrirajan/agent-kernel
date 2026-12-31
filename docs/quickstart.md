# Quickstart

Install the plugin, ask your chat for a task, and get a PR back. You review and merge.

1. [Install](#install).
2. [Ask for a task](#ask-for-your-first-task) in chat.
3. Review the PR.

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

Add each setting to the shell profile that starts your assistant, only if it applies:

| If this is you | Add this |
| --- | --- |
| You use Copilot CLI and not Claude Code. Workers default to Claude Code. | `export AK_HARNESS=copilot` |
| Setup says your Claude Code or Copilot CLI version isn't verified. | `export AK_ALLOW_UNVERIFIED=1` |

### Verified versions

- A verified version runs as it is.
- A newer patch of the newest verified version also runs. It warns in setup and in each task's status.
- Any other version needs `AK_ALLOW_UNVERIFIED=1` above.

Setup names them. [Setup details](setup.md#running-it-daily) lists them.

### 3. Start a new session

Start your assistant again from a new shell, so it loads the plugin and settings.

## Ask for your first task

### 1. Pick a repo

- Pick a repo with an `origin` remote.
- A task branches from origin's default branch, or `main` when origin names none.
- The worker sees only what you've pushed. Push the commits it needs first.

### 2. Ask in chat

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.

You run no commands for the task.

### 3. First run

- The plugin builds agent-kernel. That can take a minute or two.
- Its setup skill then checks the rest and fixes what it can.
- It asks before it installs anything, clones a repo, stops a process, or spends a model call on a login check.

## What you'll see

Your chat replies with a lane id. You can keep chatting while it works.

- A lane is one task.
- The worker runs in its own git worktree, on a branch named `ak/<lane>`.
- The kernel keeps running in the background after your assistant exits.

### From task to PR

1. The worker does the task. If it has a question, your chat asks you.
2. When it's done, the kernel runs the repo's checks itself.
    - It uses checks you saved, or test and lint commands it finds in the repo.
    - If it finds none, it asks you instead of delivering unchecked.
    - [Checks and review](checks-and-review.md) has the details.
3. Once the checks pass, it pushes the branch and opens a PR. Your chat gives you the link.
4. Review comments, failing CI, and conflicts on the PR go back to the same worker.
    - By default it gets up to 5 fix rounds. Then it stops and asks you.
5. You merge. The kernel never merges on its own.
    - Once the PR merges, it removes the worktree and branch.

One exception: under an [away preset](attention.md#away-presets) such as `merge-approved`, your assistant can merge a clean, pre-approved PR for you.

### While it runs

Try asking:

> How are my tasks going?

> Open the dashboard.

The second gives you a link to a page on localhost.

- It shows every lane and everything that needs you.
- The link works once, within 2 minutes.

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
- The plugin ships no captain for Copilot CLI.

A plain `claude` or `copilot` session keeps all its tools and can still hand work to lanes.

## Next

- [Run tasks](usage.md): everything you can ask for.
- [Away and notifications](attention.md): step away and get a push when something needs you.
- [Repos and workspaces](repos.md): register repos and group them.
- [Safety](safety.md): what workers can reach, and what stays with you.
- [Setup details](setup.md): the launcher, updates, and what setup checks.
