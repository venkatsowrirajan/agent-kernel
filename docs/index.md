# agent-kernel

agent-kernel is a small Go binary, `ak`, that you drive from a Claude Code or Copilot CLI chat. Each task becomes a lane: a worker in its own git worktree, checks, an optional review, and a PR that you merge.

- **Getting started:** [install](https://github.com/venkatsowrirajan/agent-kernel#install), [setup](setup.md), [usage](usage.md), [worker login](worker-login.md), [known gaps](known-gaps.md), [safety](safety.md)
- **Concepts:** [architecture](architecture.md), [repos](repos.md), [workspaces](workspaces.md), [memory](memory.md), [attention](attention.md), [dashboard](dashboard.md), [checks and review](checks-and-review.md), [cost](cost.md)
- **Software factory:** [worker skills](skills.md)
- **Reference:** [CLI](cli.md), [configuration](configuration.md)
- **Running it:** [housekeeping](housekeeping.md), [Herdr Core backend](hc-backend.md), [containment](containment.md)
- **Inside:** [internals](internals.md), [sandbox](sandbox.md), [development](development.md)
- **Design:** [captain mode](design/captain-mode.md), [captain memory](design/captain-memory.md), [dashboard](design/dashboard.md), [workspaces](design/workspaces.md), [app platform](design/app-platform.md), [kernel app split](design/kernel-app-split.md), [skill pipeline](design/skill-pipeline.md), [judge lane](design/judge-lane.md)
