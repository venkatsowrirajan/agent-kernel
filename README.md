# agent-kernel

[![CI](https://github.com/venkatsowrirajan/agent-kernel/actions/workflows/ci.yml/badge.svg)](https://github.com/venkatsowrirajan/agent-kernel/actions/workflows/ci.yml)
[![Go version](https://img.shields.io/github/go-mod/go-version/venkatsowrirajan/agent-kernel)](go.mod)
[![License](https://img.shields.io/github/license/venkatsowrirajan/agent-kernel)](LICENSE)

Long-running coding work, without losing control of it.

agent-kernel runs coding tasks in the background while you keep working in Claude Code or Copilot CLI. You ask for a task in your chat, and it becomes a lane: a worker in its own git worktree, the repo's checks, and a PR for you to review. Many lanes run at once. You keep the calls that matter: what merges, what gets deleted and what leaves your machine.

The kernel never merges. You do. It runs on your machine, with your tools and logins, and there's no hosted service. [VISION.md](VISION.md) says what it's for and where it's going. It's inspired by [firstmate](https://github.com/kunchenguid/firstmate).

## Install

You need Linux or macOS (it doesn't build on Windows), `git` 2.38 or newer, `tmux`, Claude Code or Copilot CLI, Go 1.26 or newer (the plugin builds agent-kernel from source) and, for PRs, a logged-in `gh`. On macOS, lanes run with no process cap, since [process containment](docs/internals.md#process-containment) needs Linux, and `ak doctor` says so.

```sh
# Claude Code
claude plugin marketplace add venkatsowrirajan/agent-kernel
claude plugin install agent-kernel@agent-kernel

# Copilot CLI
copilot plugin marketplace add venkatsowrirajan/agent-kernel
copilot plugin install agent-kernel@agent-kernel
```

With only Copilot CLI, add `export AK_HARNESS=copilot` to the shell profile that starts your assistant. If your Claude Code or Copilot CLI is a newer patch of the version agent-kernel was verified on, it runs with a warning. An older version or a newer minor or major needs `export AK_ALLOW_UNVERIFIED=1` too. [Quickstart](docs/quickstart.md) has the details.

## Start

You don't run any commands. Open a chat and ask:

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.

The repo needs an `origin` remote. The first time, the plugin builds agent-kernel and its setup skill fixes what's missing, asking before it installs anything. After that, ask "how are my tasks going?" or "open the dashboard".

## Status

agent-kernel is in daily use, and its own changes are built in its lanes. It isn't packaged yet: there are no prebuilt binaries, and the plugin builds from `main`. Workers run as you, with all your credentials, so read [Safety](docs/safety.md) before you install. Meta Muse (`muse`) is an experimental worker harness, bridged through `demo/muse-cli` until a native muse-cli exists ([muse-cli](docs/muse-cli.md)).

## Documentation

The docs site is at [venkatsowrirajan.github.io/agent-kernel](https://venkatsowrirajan.github.io/agent-kernel/). Start with [Quickstart](docs/quickstart.md).

## Contributing

Issues and PRs are welcome. [Development](docs/development.md) has the commands CI runs on PRs and on main. `go test ./cmd/ak -run EndToEnd` is the quickest demo.

## License

agent-kernel is licensed under the Apache License 2.0. See [LICENSE](LICENSE).
