# agent-kernel

[![CI](https://github.com/venkatsowrirajan/agent-kernel/actions/workflows/ci.yml/badge.svg)](https://github.com/venkatsowrirajan/agent-kernel/actions/workflows/ci.yml)
[![Go version](https://img.shields.io/github/go-mod/go-version/venkatsowrirajan/agent-kernel)](go.mod)
[![License](https://img.shields.io/github/license/venkatsowrirajan/agent-kernel)](LICENSE)

Long-running coding work, without losing control of it.

agent-kernel runs coding tasks in the background. You keep working in Claude Code or Copilot CLI. You ask for a task in your chat, and it becomes a lane. A lane is one worker in its own git worktree, on its own branch. Many lanes run at once, 20 by default, and they keep going after your chat closes.

It runs on your machine, with your tools and logins. There is no hosted service. The kernel never merges. You do. You also keep the other calls that matter: what gets deleted and what leaves your machine. [VISION.md](VISION.md) says what it is for and where it is going. It is inspired by [firstmate](https://github.com/kunchenguid/firstmate).

## How a task runs

1. You ask in chat. Your chat stays free for other work.
2. A worker does the task on its own branch. Its questions come back to your chat.
3. The kernel runs the repo's tests and lint itself. It can add a review by a fresh worker.
4. It pushes the branch and opens a PR. Then it follows the PR. Review comments, red CI and conflicts go back to the same worker, up to 5 rounds.
5. You merge. The kernel then removes the worktree and the branch.

## What else it does

- **Review someone else's PR.** Enroll any open PR, a fork's too, and the kernel reviews each new head. Each review waits as a draft until you OK it, by default. It never pushes to that PR. See [review-only follow](docs/checks-and-review.md#review-only-follow).
- **Dashboard.** A local page shows the same state as your chat. Decisions lists what needs you, and you can answer from the page. Memory holds the notes workers read. Activity shows summary numbers and a board of lanes. Nothing on the page merges. See [the dashboard](docs/dashboard.md).
- **Schedules.** Ask for a task "every weekday at 08:00" or "tomorrow at 09:00". Each slot opens a new lane. See [schedules](docs/usage.md#schedules).
- **Attention budget.** Cap how many PRs can sit open, or how long the oldest item can wait. At the cap, new work waits. Reviews still start, since they bring the pile down. See [attention budget](docs/attention.md#attention-budget).
- **Notifications.** Set `AK_NOTIFY_CMD` and the kernel runs it for each item that needs you, with the item as JSON. Notes are stored first, retried on failure, and a failed note can be resent. There is no phone channel yet. See [notifications](docs/attention.md#notifications).
- **Numbers.** `ak metrics` reports time to PR and to merge, failures and flaky checks. `ak scorecard` groups lanes by the skills version they loaded. See [metrics](docs/cli.md#metrics) and [scorecard](docs/skills.md#scorecard).

## Install

You need:

- Linux or macOS. It does not build on Windows.
- `git` 2.38 or newer, and `tmux`.
- Claude Code or Copilot CLI.
- Go 1.26 or newer. The plugin builds agent-kernel from source.
- A logged-in `gh`, for PRs.

On macOS, lanes run with no process cap. [Process containment](docs/internals.md#process-containment) needs Linux, and `ak doctor` says so.

```sh
# Claude Code
claude plugin marketplace add venkatsowrirajan/agent-kernel
claude plugin install agent-kernel@agent-kernel

# Copilot CLI
copilot plugin marketplace add venkatsowrirajan/agent-kernel
copilot plugin install agent-kernel@agent-kernel
```

With only Copilot CLI, add `export AK_HARNESS=copilot` to the shell profile that starts your assistant. A newer patch of the verified Claude Code or Copilot CLI version runs with a warning. An older version, or a newer minor or major, needs `export AK_ALLOW_UNVERIFIED=1` too. [Quickstart](docs/quickstart.md) has the details.

## Start

You do not run any commands. Open a chat and ask:

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.

The repo needs an `origin` remote. The first time, the plugin builds agent-kernel. Its setup skill then fixes what is missing, and asks before it installs anything. After that, ask "how are my tasks going?" or "open the dashboard".

## Status

agent-kernel is in daily use. Its own changes are built in its lanes. It is not packaged yet. There are no prebuilt binaries, and the plugin builds from `main`.

Workers run as you, with all your credentials. There is no sandbox yet, so read [Safety](docs/safety.md) before you install. Gated merging is not built either. Merge grants and gate checks exist, but the kernel still does not merge a PR for you ([merge](docs/cli.md#merge)). While you are away, a preset can let your assistant merge a clean PR you approved in advance ([away presets](docs/attention.md#away-presets)).

Meta Muse (`muse`) is an experimental worker harness. It runs through a file bridge in `demo/muse-cli`, until a native muse-cli exists. It cannot review, and it has no skills pack, resume or steering. See [muse-cli](docs/muse-cli.md).

## Documentation

The docs site is at [venkatsowrirajan.github.io/agent-kernel](https://venkatsowrirajan.github.io/agent-kernel/). Start with [Quickstart](docs/quickstart.md). Then:

- [Run tasks](docs/usage.md): everything you can ask for in chat.
- [Dashboard](docs/dashboard.md): every lane and what needs you, on a local page.
- [Away and notifications](docs/attention.md): step away and hear back.
- [Safety](docs/safety.md): what workers can reach, and what stays with you.
- [The ak CLI](docs/cli.md): commands and settings.

## Contributing

Issues and PRs are welcome. [Development](docs/development.md) has the commands CI runs on PRs and on main. `go test ./cmd/ak -run EndToEnd` is the quickest demo.

## License

agent-kernel is licensed under the Apache License 2.0. See [LICENSE](LICENSE).
