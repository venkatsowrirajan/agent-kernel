# agent-kernel

[![CI](https://github.com/venkatsowrirajan/agent-kernel/actions/workflows/ci.yml/badge.svg)](https://github.com/venkatsowrirajan/agent-kernel/actions/workflows/ci.yml)
[![Go version](https://img.shields.io/github/go-mod/go-version/venkatsowrirajan/agent-kernel)](go.mod)
[![License](https://img.shields.io/github/license/venkatsowrirajan/agent-kernel)](LICENSE)

agent-kernel lets you hand long-running coding work to background agents without losing control of it. It's for a developer who works in Claude Code or Copilot CLI and wants several tasks going at once without babysitting terminals. You ask for a task in that chat, and it becomes a lane: a git worktree, a worker, and the repo's checks. A lane ends in a branch or PR you review. You keep the calls that matter: what merges, what gets deleted and what leaves your machine.

It's one static Go binary, `ak`, with all state in one SQLite database. [VISION.md](VISION.md) says what it's for and where it's going. It's inspired by [firstmate](https://github.com/kunchenguid/firstmate).

## Why agent-kernel

- **The supervisor is code, not a model.** A worker exiting, going idle, finishing or hitting red CI is handled by rules in Go, with no model call by default. A repo can turn on a [judge lane](docs/checks-and-review.md#the-judge), whose model settles some cases the rules don't, behind the kernel's hard rules. firstmate's model supervisor took 4,284 turns and $575 over 18 days on one fleet, about 15% of its spend ([cost](docs/architecture.md#supervision-cost)).
- **State survives restarts.** Lanes, events and side effects live in SQLite. Kill the supervisor, and the next one adopts the workers still running. A retried delivery never opens a second PR.
- **You stay in your chat.** You drive it in plain words. A worker's question reaches you there, and only what needs you interrupts you.
- **It's yours.** One binary on your machine, with your tools and logins. There's no hosted service.

## Install

You need a Unix system (it doesn't build on Windows), `git` 2.38 or newer, `tmux`, Claude Code or Copilot CLI, and Go 1.26 or newer, since the plugin builds `ak` from source. For PRs you also need a logged-in `gh`. Then install the plugin:

```sh
# Claude Code
claude plugin marketplace add venkatsowrirajan/agent-kernel
claude plugin install agent-kernel@agent-kernel

# Copilot CLI
copilot plugin marketplace add venkatsowrirajan/agent-kernel
copilot plugin install agent-kernel@agent-kernel
```

Workers default to Claude Code. With only Copilot CLI, add `export AK_HARNESS=copilot` to the shell profile that starts your assistant, so workers and reviews run on it ([configuration](docs/configuration.md#harness-and-model-selection)).

Workers run only on the Claude Code and Copilot CLI versions the kernel was verified on, and `check_setup` names them (the lists are `VerifiedVersions` in `internal/adapter/claude/claude.go` and `internal/adapter/copilot/copilot.go`, and [known gaps](docs/known-gaps.md#agent-and-setup) has them too). Both update themselves, so yours is probably newer. If it is, add `export AK_ALLOW_UNVERIFIED=1` to the same profile, or `check_setup` fails and every lane is refused ([setup](docs/setup.md#running-it-daily)).

## Start

You don't run any `ak` commands. Open a chat and ask:

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.

The repo needs an `origin` remote. A dev lane starts from `origin/<base>` (origin's default branch, or `main`), so push anything the worker should see.

The first time, the plugin builds `ak`, which can take a minute or two, and its setup skill fixes what's missing. It asks before it installs anything, clones a repo, stops a process or spends a model call on a live login check. The first submit starts a supervisor in the background, which logs to `~/.agent-kernel/supervise.log` and keeps running after the assistant exits.

After that, ask "how are my tasks going?" or "tell me when it's done". [Usage](docs/usage.md) has a sample session. `claude --agent agent-kernel:captain` starts a captain session, which routes work to lanes and has no Edit, Write or Bash. Plain `claude` or `copilot` with the plugin keeps all its tools ([setup](docs/setup.md#the-two-modes-and-the-banner)).

## How a task flows

1. **Submit.** Your chat turns the request into a lane, stored in SQLite.
2. **Worker.** The kernel makes a worktree on branch `ak/<lane>` and starts a Claude Code worker, or Copilot CLI, `agy` or Meta Muse (`muse`) if the lane asks. It relaunches a worker that dies and nudges one that goes idle.
3. **Checks.** When the worker says it's done, the kernel runs the repo's tests and lint itself, and can add a review by a fresh worker ([checks and review](docs/checks-and-review.md)).
4. **Deliver.** The kernel pushes the branch and opens a PR, or leaves a pushed or local branch. A report lane ("find out why X", "review PR 12") ends with findings and no commit.
5. **Follow the PR.** Review comments, red CI and conflicts go back to the same worker, up to 5 rounds by default. Once the PR merges, the kernel removes the worktree and branch ([following a PR](docs/internals.md#following-a-pr)).

## What else it does

- **Dashboard.** `ak dash` shows what needs you, your lanes, memory notes and kernel health on a local web page, and you can answer, steer and discard from it ([dashboard](docs/dashboard.md)).
- **Workspaces.** Group repos by body of work, each with its own GitHub account, worker defaults, lane cap, notes, away mode and captain session ([workspaces](docs/workspaces.md)). A single repo can also have its own gh account ([repos](docs/repos.md#github-account)).
- **Away mode.** Tell your chat you're away and questions wait for you, with a catch-up when you're back. The `merge-approved` and `decide` presets let your assistant merge clean, approved PRs or answer questions on its own judgement, logged for you to review ([attention and away mode](docs/attention.md#away-and-quiet)).
- **Memory.** Notes you confirm reach every later worker's brief ([memory](docs/memory.md)).
- **Many workers, more than one harness.** 20 lanes run at once by default, on Claude Code or Copilot CLI (or `agy` or Meta Muse, experimental), with a model and reasoning effort per lane, per repo or per workspace ([configuration](docs/configuration.md)).
- **Containment.** Each worker run and check runs in a user namespace of its own with a process cap, so a runaway can't fork-bomb the host ([containment](docs/internals.md#process-containment)).
- **Skills pack.** Pin a version of [software-factory-skills](https://github.com/venkatsowrirajan/software-factory-skills) and dev and review workers load it ([skills](docs/skills.md)).
- **Metrics.** `ak metrics` reports velocity, time in state, failures and flaky checks from `ak.db` ([the ak CLI](docs/cli.md#metrics)).

## Merging

The kernel never merges. You do. While you're away, the `merge-approved` and `decide` presets let your assistant merge for you, but only a PR whose exact head has a clean factory-reviewer verdict and green CI, in a repo where you've allowed it. Each such merge is logged with the words that allowed it ([away presets](docs/attention.md#away-presets)). Discarding work, closing PRs and deleting branches stay with you.

[VISION.md](VISION.md) plans more: merging by the kernel itself behind standing approval and hard gates ([#205](https://github.com/venkatsowrirajan/agent-kernel/issues/205)), and remote workers that push their own branch ([#207](https://github.com/venkatsowrirajan/agent-kernel/issues/207)). Today every worker runs on your machine.

## Safety

Workers run as your OS user with all your credentials, and nothing boxes them in yet. [Containment](docs/internals.md#process-containment) caps a run's processes, not what it can read. [Safety](docs/safety.md) has the details.

## Status

agent-kernel is in daily use, and its own changes are built in its lanes. It isn't packaged yet: there are no prebuilt binaries, the plugin builds `ak` from `main`, and you update it by hand ([updating the plugin](docs/setup.md#updating-the-plugin)). Claude Code and Copilot CLI workers are verified on the versions [known gaps](docs/known-gaps.md#agent-and-setup) names, and the `agy` adapter has only run against a fake. Known gaps lists what's missing. [Architecture](docs/architecture.md#compared-with-other-tools) compares agent-kernel with firstmate, Infinitary, super-board, Claude Code, Copilot CLI and the cloud agents.

## Documentation

- Using it: [chat](docs/usage.md), [setup](docs/setup.md), [configuration](docs/configuration.md), [worker login](docs/worker-login.md), [attention and away mode](docs/attention.md), [dashboard](docs/dashboard.md), [workspaces](docs/workspaces.md), [the ak CLI](docs/cli.md), [safety](docs/safety.md)
- Lanes: [repos](docs/repos.md), [checks and review](docs/checks-and-review.md), [memory](docs/memory.md), [worker skills](docs/skills.md)
- Inside: [architecture](docs/architecture.md), [internals](docs/internals.md), [Herdr Core](docs/setup.md#herdr-core-backend), [sandbox design](docs/sandbox.md)

## Contributing

Issues and PRs are welcome. [Development](docs/development.md) has the commands CI runs on PRs and on main. `go test ./cmd/ak -run EndToEnd` is the quickest demo.

## License

agent-kernel is licensed under the Apache License 2.0. See [LICENSE](LICENSE).
