# agent-kernel

Long-running coding work, without losing control of it.

agent-kernel runs coding tasks in the background while you keep working in Claude Code or Copilot CLI. You ask for a task in your chat, and it becomes a lane: a worker in its own git worktree, the repo's checks, and a PR for you to review. You keep the calls that matter: what merges, what gets deleted and what leaves your machine.

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.

## How a task runs

1. Your chat turns the request into a lane, and you keep talking to it.
2. A worker does the task on its own branch. Its questions come back to your chat.
3. The kernel runs the repo's tests and lint, and can add a review by a fresh worker.
4. It opens a PR and follows it, sending review comments and red CI back to the worker.
5. You merge. The kernel never does.

Many lanes run at once, 20 by default. The kernel itself is plain code on your machine. It calls no model by default, and it keeps going after your chat closes.

## Start here

- [Quickstart](quickstart.md): install the plugin and get your first PR.
- [Safety](safety.md): what workers can reach before you install.

## Use it

- [Run tasks](usage.md): everything you can ask for in chat.
- [Dashboard](dashboard.md): every lane and what needs you, on a local page.
- [Away and notifications](attention.md): step away and hear back.
- [Repos and workspaces](repos.md): register repos and group them by body of work.
- [Memory](memory.md): notes every later worker reads.
- [Reference](cli.md): commands and settings.
- [muse-cli](muse-cli.md): the experimental Meta Muse harness and its bridge protocol.

## Contributing

[How it works](internals.md) and [Development](development.md) are for people working on agent-kernel itself.
