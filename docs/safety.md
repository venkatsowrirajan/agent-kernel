# Safety

There isn't a credential boundary yet. Workers run as your OS user with all your credentials: git and SSH keys, the `gh` login, registry tokens and Claude Code's own login. Claude Code and `agy` workers launch with `--dangerously-skip-permissions`, and Copilot CLI workers with `--yolo`. Nothing in v0 stops a worker from reading those, pushing somewhere else or writing to `ak.db`. The one rule the kernel enforces on itself is that it never merges. [Sandbox](sandbox.md) has the plan.

The captain's chat runs as you too. [Captain mode](design/captain-mode.md) (`claude --agent agent-kernel:captain`) takes away its Edit, Write and Bash and its integrations' write tools. Don't put the captain's process in an OS box, or turn on Copilot CLI's sandbox in a captain. The supervisor it starts would be boxed with it and couldn't push or open PRs.
