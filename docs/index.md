# agent-kernel

Long-running coding work, without losing control of it.

agent-kernel runs coding tasks in the background while you keep working in Claude Code or Copilot CLI. You ask in your chat, and the task becomes a lane: a worker on its own branch in its own git worktree. You keep the calls that matter: what merges, what gets deleted and what leaves your machine.

## How a task runs

1. Your chat starts the lane, and you steer it from the same chat. The lane keeps running after your chat closes.
2. The worker does the task on its own branch. Its questions come back to your chat.
3. The kernel runs the repo's checks, such as tests and lint.
4. If review is on, a fresh worker reviews the change too.
5. The kernel opens a PR by default. It can push the branch or keep the work local instead.
6. It follows the PR by default. Review comments, red CI and conflicts go back to the worker.
7. You merge. See [who merges](#who-merges) for the one exception.

### Two kinds of lane

> Using agent-kernel, start a task on ~/src/app to fix the flaky retry test.
>
> Using agent-kernel, find out why the retry test flakes.

- The first ask makes a dev lane. It ends in a PR by default.
- The second makes a report lane. It ends with findings and no commit.

### Who merges

- The kernel never merges. You do.
- The exception is an [away preset](attention.md#away-presets) you pick in advance. Under `merge-approved` or `decide`, your assistant can merge a PR for you.
- It merges only on a clean review verdict for the exact head, green CI, and a repo where you allowed merges. [Safety](safety.md) lists every gate.

## What runs where

- Up to 20 lanes run at once by default.
- The kernel is Go code on your machine. Only your chat and the workers run a model, unless a repo turns on the [judge's](checks-and-review.md#the-judge) model tiers.
- The judge settles routine calls, such as a stuck worker, without you. It tries fixed rules first, then a cheap model, then a strong model if the cheap one is unsure.

## Start here

- [Why agent-kernel](why.md): what it adds over vanilla Claude Code, and when vanilla is enough.
- [Quickstart](quickstart.md): install the plugin and get your first PR.
- [Safety](safety.md): workers run as you, with your credentials. Read this before you install.

## Use it

### Run and watch

- [Run tasks](usage.md): what you can ask for in chat.
- [Dashboard](usage.md#dashboard): every lane and what needs you, on a local page.
- [Away and notifications](attention.md): attention items, catch-up, away and quiet modes, and notifications.
- [Checks and review](checks-and-review.md): checks before delivery, optional review and the judge.
- [Troubleshooting](troubleshooting.md): fixes for common setup and run problems.

### Set up your repos

- [Repos and workspaces](repos.md): register repos, set delivery, pick accounts, group by body of work.
- [Memory](memory.md): notes every later worker reads.
- [Skills](skills.md): pin the skills pack workers load.

### Reference

- [Setup details](setup.md): worker login, the plugin launcher, sessions and the supervisor.
- [Configuration](configuration.md): environment settings, and how to pick a harness and model.
- [Reference](cli.md): the `ak` commands.
- [Meta Muse](muse-cli.md): the experimental Muse harness and its bridge protocol.

## Contributing

These pages are for people working on the kernel itself.

- [How it works](internals.md): diagrams, primitives, lane states, the supervisor and delivery.
- [Pack contract](pack-contract.md): what a skills pack may rely on.
- [Development](development.md): tests, CI and the docs site.

Agents can read [llms.txt](llms.txt), a plain-text index of these pages.
