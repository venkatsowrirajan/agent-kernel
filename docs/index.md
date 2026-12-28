# agent-kernel

agent-kernel is a small Go binary, `ak`, that you drive from a Claude Code or Copilot CLI chat. Each task you hand it becomes a lane: a worker in its own git worktree, the repo's checks, an optional review, and a PR the kernel follows through review comments and CI. You decide what merges. The kernel won't do it.

It's a v0 prototype, and workers run with your credentials. Read [Known gaps](known-gaps.md) and [Safety](safety.md) before you point it at a repo you care about.

## Where to start

- **Getting started.** The [README](https://github.com/venkatsowrirajan/agent-kernel#install) has the install steps. [Setup details](setup.md) covers the plugin's launcher, captain mode and running it day to day. [Using it from chat](usage.md) walks through a real session, and [worker login](worker-login.md) explains how workers get their Claude or Copilot login.
- **Concepts.** [Architecture](architecture.md) shows the pieces and how a lane moves. The pages after it cover [repos](repos.md), [workspaces](workspaces.md), [memory](memory.md), [attention](attention.md), [checks and review](checks-and-review.md) and [cost](cost.md).
- **Software factory.** [Worker skills](skills.md) explains how lanes load the factory skills pack and how to pin a version.
- **Reference.** [The ak CLI](cli.md) and [configuration](configuration.md).
- **Running it.** [Housekeeping](housekeeping.md), the [Herdr Core backend](hc-backend.md) and [process containment](containment.md).
- **Inside.** [Internals](internals.md), the [sandbox design](sandbox.md) and its [experiments](sandbox-experiments.md), and [development](development.md) for contributors.
- **Design.** Proposals and their history, starting with [captain mode](design/captain-mode.md). A design doc records what was proposed and decided. The rest of these docs and the code say what the kernel does today.

The source is on [GitHub](https://github.com/venkatsowrirajan/agent-kernel), and these pages are built from its `docs/` folder.
