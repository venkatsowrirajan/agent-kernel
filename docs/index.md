# agent-kernel

Long-running coding work, without losing control of it.

agent-kernel runs coding tasks in the background while you keep working in Claude Code or Copilot CLI. Ask in your chat. A dev task becomes a lane, with a worker on its own branch in its own git worktree. You keep the calls that matter: what merges, what gets deleted and what leaves your machine.

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.
>
> Using agent-kernel, find out why the retry test flakes.

The second ask makes a report lane. It ends with findings and no commit.

## How a task runs

1. Your chat starts the lane. You keep talking to your chat.
2. The worker does the task on its own branch. Its questions come back to your chat.
3. The kernel runs the repo's checks. If review is on, a fresh worker reviews the change too.
4. The kernel delivers a PR by default. It can also push the branch or keep the work local. Following is on by default for a PR. It sends review comments and red CI back to the worker.
5. You merge. The kernel never merges.

Up to 20 lanes run at once by default. The kernel is Go code on your machine. It calls a model only if a repo turns on the [judge](checks-and-review.md#the-judge). Lanes keep running after your chat closes.

## Start here

- [Quickstart](quickstart.md): install the plugin and get your first PR.
- [Safety](safety.md): workers run as you, with your credentials. Read this before you install.

## Use it

- [Run tasks](usage.md): what you can ask for in chat.
- [Dashboard](dashboard.md): every lane and what needs you, on a local page.
- [Away and notifications](attention.md): what needs you, catch-up, away mode and notifications.
- [Checks and review](checks-and-review.md): checks before delivery, optional review and the judge.
- [Repos](repos.md): register repos, set delivery and pick the GitHub account.
- [Workspaces](workspaces.md): group repos by body of work, with their own accounts and defaults.
- [Memory](memory.md): notes every later worker reads.
- [Skills](skills.md): pin the skills pack workers load.
- [Setup details](setup.md): the plugin launcher, captain mode and the supervisor.
- [Worker login](worker-login.md): how workers get their login.
- [Configuration](configuration.md): settings and harness and model selection.
- [Reference](cli.md): the `ak` commands.
- [Meta Muse](muse-cli.md): the experimental Muse harness and its bridge protocol.

## Contributing

- [How it works](internals.md): lane states, the supervisor and delivery.
- [Architecture](architecture.md): diagrams of the system as built.
- [Pack contract](pack-contract.md): what a skills pack may rely on.
- [Development](development.md): tests, CI and the docs site.
- [llms.txt](llms.txt): a one-line index of these pages for agents.
