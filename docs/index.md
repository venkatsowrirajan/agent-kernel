# agent-kernel

Long-running coding work, without losing control of it.

agent-kernel runs coding tasks in the background while you keep working in Claude Code or Copilot CLI. You ask in your chat, and the task becomes a lane: a worker on its own branch in its own git worktree. You keep the calls that matter: what merges, what gets deleted and what leaves your machine.

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.
>
> Using agent-kernel, find out why the retry test flakes.

The first ask makes a dev lane, which ends in a PR by default. The second makes a report lane, which ends with findings and no commit.

## How a task runs

1. Your chat starts the lane, and you steer it from the same chat.
2. The worker does the task on its own branch. Its questions come back to your chat.
3. The kernel runs the repo's checks, such as tests and lint. If review is on, a fresh worker reviews the change too.
4. The kernel opens a PR by default. It can push the branch or keep the work local instead. It follows the PR by default and sends review comments, red CI and conflicts back to the worker.
5. You merge. The kernel never merges.

Up to 20 lanes run at once by default. The kernel is Go code on your machine. Only your chat and the workers run a model, unless a repo turns on the [judge's](checks-and-review.md#the-judge) model tiers. Lanes keep running after your chat closes.

## Start here

- [Quickstart](quickstart.md): install the plugin and get your first PR.
- [Safety](safety.md): workers run as you, with your credentials. Read this before you install.

## Use it

- [Run tasks](usage.md): what you can ask for in chat.
- [Dashboard](usage.md#dashboard): every lane and what needs you, on a local page.
- [Away and notifications](attention.md): attention items, catch-up, away and quiet modes, and notifications.
- [Checks and review](checks-and-review.md): checks before delivery, optional review and the judge.
- [Repos](repos.md): register repos, set delivery and pick the GitHub account.
- [Workspaces](workspaces.md): group repos by body of work, with their own accounts and defaults.
- [Memory](memory.md): notes every later worker reads.
- [Skills](skills.md): pin the skills pack workers load.
- [Setup details](setup.md): the plugin launcher, captain mode and the supervisor.
- [Worker login](worker-login.md): how workers get their login.
- [Configuration](configuration.md): environment settings, and how to pick a harness and model.
- [Reference](cli.md): the `ak` commands.
- [Meta Muse](muse-cli.md): the experimental Muse harness and its bridge protocol.

## Contributing

- [How it works](internals.md): lane states, the supervisor and delivery.
- [Architecture](architecture.md): diagrams of the system as built.
- [Pack contract](pack-contract.md): what a skills pack may rely on.
- [Development](development.md): tests, CI and the docs site.

Agents can read [llms.txt](llms.txt), a plain-text index of these pages.
