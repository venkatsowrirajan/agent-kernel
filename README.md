# agent-kernel

[![CI](https://github.com/venkatsowrirajan/agent-kernel/actions/workflows/ci.yml/badge.svg)](https://github.com/venkatsowrirajan/agent-kernel/actions/workflows/ci.yml)
[![Go version](https://img.shields.io/github/go-mod/go-version/venkatsowrirajan/agent-kernel)](go.mod)
[![License](https://img.shields.io/github/license/venkatsowrirajan/agent-kernel)](LICENSE)

Long-running coding work, without losing control of it.

agent-kernel runs coding tasks in the background.
You keep working in Claude Code or Copilot CLI.

- You ask for a task in your chat. It becomes a lane.
- A lane is one worker in its own git worktree, on its own branch.
- Up to 20 lanes run at once by default.
  They keep going after your chat closes.

It runs on your machine, with your tools and logins.
There is no hosted service.

- The kernel never merges a PR.
- You merge, or your assistant does under an [away preset](docs/attention.md#away-presets) you pick.
- You also decide what gets deleted and what leaves your machine.

[Why agent-kernel](docs/why.md) compares it with vanilla Claude Code.
[VISION.md](VISION.md) says what it is for and where it is going.
It is inspired by [firstmate](https://github.com/kunchenguid/firstmate).

## How a task runs

1. You ask in chat. Your chat stays free for other work.
2. A worker does the task on its own branch.
   Its questions come back to your chat.
3. The kernel runs the repo's checks, such as tests and lint.
   If you turn review on, a fresh worker also reviews the change.
4. It pushes the branch and opens a PR. Then it follows the PR.
   Review comments, red CI and conflicts go back to the same worker.
   The worker gets up to 5 fix rounds by default.
5. You merge. The kernel then removes the worktree and the branch.

## What else it does

- **Review someone else's PR.** Ask the kernel to follow any open PR, from a fork too.
  It reviews each new push.
  By default, each review waits as a draft until you OK it.
  It never pushes to that PR.
  See [review-only follow](docs/checks-and-review.md#review-only-follow).
- **Dashboard.** A local page shows the same state as your chat.
  Nothing on the page merges.
  See [the dashboard](docs/usage.md#dashboard).
  - Decisions lists what needs you. You can answer from the page.
  - Memory holds the notes workers read.
  - Activity shows summary numbers and a board of lanes.
- **Schedules.** Ask for a task "every weekday at 08:00" or "tomorrow at 09:00".
  Each slot opens a new lane.
  See [schedules](docs/usage.md#schedules).
- **Attention budget.** Cap how many PRs can sit open, or how long the oldest thing waiting on you can wait.
  At a cap, new tasks wait to start.
  Reviews still run, since they shrink the backlog.
  See [attention budget](docs/attention.md#attention-budget).
- **Notifications.** Set `AK_NOTIFY_CMD`.
  The kernel runs it for each thing that needs you, with the details as JSON.
  Point it at a desktop or phone notifier such as ntfy.
  Failed sends are retried, and you can resend one.
  See [notifications](docs/attention.md#notifications).
- **Numbers.** `ak metrics` reports time to PR and to merge, failures and flaky checks.
  `ak scorecard` compares lanes by the version of the skills pack (the instructions workers follow) they ran with.
  See [metrics](docs/cli.md#metrics) and [scorecard](docs/skills.md#scorecard).

## Install

### You need

- Linux or macOS. It doesn't build on Windows.
- `git` 2.38 or newer, and `tmux`.
- Claude Code or Copilot CLI.
- Go 1.26 or newer. The plugin builds agent-kernel from source.
- A logged-in `gh`, for PRs.
- On macOS, lanes run with no process cap.
  [Process containment](docs/internals.md#process-containment) needs Linux.
  `ak doctor` says so.

### Commands

```sh
# Claude Code
claude plugin marketplace add venkatsowrirajan/agent-kernel
claude plugin install agent-kernel@agent-kernel

# Copilot CLI
copilot plugin marketplace add venkatsowrirajan/agent-kernel
copilot plugin install agent-kernel@agent-kernel
```

### After installing

- With only Copilot CLI, add `export AK_HARNESS=copilot`
  to the shell profile that starts your assistant.
- agent-kernel is verified on specific Claude Code and Copilot CLI versions.
  A newer patch release runs with a warning.
  Any other version needs `export AK_ALLOW_UNVERIFIED=1`.
  See [Quickstart](docs/quickstart.md).

## Start

You don't run any commands. Open a chat and ask:

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.

- The repo needs an `origin` remote.
- The first time, the plugin builds agent-kernel.
- The plugin's setup skill then fixes what's missing.
  It asks before it installs anything.
- After that, ask "how are my tasks going?" or "open the dashboard".

## Status

- agent-kernel is in daily use. Its own changes are built in its lanes.
- It isn't packaged yet. There are no prebuilt binaries, and the plugin builds from `main`.
- Workers run as you, with all your credentials. There is no sandbox yet.
  Read [Safety](docs/safety.md) before you install. It lists the [known gaps](docs/safety.md#known-gaps).
- Meta Muse (`muse`) is an experimental worker harness with fewer features than the others.
  It can't review PRs yet. See [muse-cli](docs/muse-cli.md).

Future work: the kernel merging PRs itself, behind gates you set ([merge](docs/cli.md#merge)).

## Documentation

The docs site is at [venkatsowrirajan.github.io/agent-kernel](https://venkatsowrirajan.github.io/agent-kernel/).
Start with [Quickstart](docs/quickstart.md). Then:

- [Run tasks](docs/usage.md): everything you can ask for in chat.
- [Dashboard](docs/usage.md#dashboard): every lane and what needs you, on a local page.
- [Away and notifications](docs/attention.md): step away and hear back.
- [Safety](docs/safety.md): what workers can reach, and what stays with you.
- [The ak CLI](docs/cli.md): commands and settings.

## Contributing

Issues and PRs are welcome.

- [Development](docs/development.md) has the commands CI runs on PRs and main.
- `go test ./cmd/ak -run EndToEnd` is the quickest demo.

## License

agent-kernel is licensed under the Apache License 2.0. See [LICENSE](LICENSE).
