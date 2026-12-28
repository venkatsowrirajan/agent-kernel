# Worker login

Workers log in to Claude the way you do, from environment variables or Claude Code's stored login. Copilot CLI workers are [different](#copilot-cli-workers). The supervisor passes each new worker the login variables from its own environment, and that's the only way they get there. With the plugin, the supervisor's environment is your assistant's, so after a login change restart the assistant from a shell that has it, then restart the supervisor ([setup](setup.md#the-supervisor)).

The variables are `ANTHROPIC_*`, `CLAUDE_CODE_USE_*` (Bedrock, Vertex, Foundry), `CLAUDE_CODE_OAUTH_TOKEN`, `CLAUDE_CONFIG_DIR`, the AWS and Google Cloud ones and the proxy ones (`HTTPS_PROXY` and friends, `NODE_EXTRA_CA_CERTS`). `DefaultPassEnv` in `internal/adapter/claude/env.go` has the full list, and `AK_PASS_ENV` adds more. The values never touch disk, though a worker can read its own login, and so can anything else running as you. [Internals](internals.md#how-workers-get-their-login) has how they're passed, and why git config in the environment doesn't reach workers.

The supervisor resolves `AK_CLAUDE` (default `claude`) to an absolute path when it starts and refuses to start if it can't. Workers run with `DISABLE_AUTOUPDATER=1`.

## Copilot CLI workers

A `-harness copilot` worker logs in the way `copilot` does: from `COPILOT_GITHUB_TOKEN`, `GH_TOKEN` or `GITHUB_TOKEN`, in that order, ahead of the login `copilot login` saved (`copilot help environment`). The supervisor passes `COPILOT_GITHUB_TOKEN`, `COPILOT_HOME`, `COPILOT_CACHE_HOME`, `COPILOT_GH_HOST`, `GH_HOST` and the proxy variables. It doesn't pass `GH_TOKEN` or `GITHUB_TOKEN`, since they're usually a `gh` login that can push, but the launch script doesn't unset them either. So a tmux server or hc core started with them hands them to the worker.

A Copilot login is a GitHub token, and a `gh` login can push and open PRs. To keep push rights away from workers, put a fine-grained token with only the "Copilot Requests" permission in `COPILOT_GITHUB_TOKEN` (untried here). The [sandbox](sandbox.md) needs the same.

Before launch the kernel asks Copilot for a model that doesn't exist, from a scratch Copilot home seeded with your stored login. A rejected login fails there and a good one says the model isn't available. It takes about 3 seconds and no model request. A bad login fails the lane with `worker not logged in: <why>`, which says whether to fix the token's permission, the account's Copilot plan or the stored login. A check that gets no answer in 30 seconds doesn't block the launch, and a worker that still isn't logged in is caught on its screen by the 120-second launch grace check.

With `AK_HARNESS=copilot`, `check_setup`, `ak doctor` and `submit_task` check Copilot's login instead of Claude Code's. A lane on another harness still has its own login checked when it launches.

## Launchers such as maigent-claude

`AK_CLAUDE` can name a launcher that sets things up and then runs `exec claude "$@"`. `maigent-claude` is one: it makes sure the local maigent proxy is up, points Claude Code at it and execs `claude`. With `AK_CLAUDE=maigent-claude`, workers log in through it and nothing has to be copied from your shell. Each step execs, so hooks and `--resume` relaunches work as with plain `claude`.

`check_setup` and `ak doctor` suggest `AK_CLAUDE=maigent-claude` when it's on PATH and `AK_CLAUDE` isn't set. If the launcher upgrades Claude Code after the version check, the kernel doesn't see it.

## When a worker can't log in

The lane fails at once with `worker not logged in: <why>`, `worker's account can't be used: <why>` or `worker's model isn't available: <why>`, which `ak status`, `ak show`, `needs_attention` and the notify command all show. The kernel doesn't nudge or relaunch it. For Claude Code workers it catches this here:

- Before launch it runs `claude auth status` with the environment a worker would get. A lane with a [skills pack](skills.md) runs in a config dir of its own, which a stored `claude /login` doesn't reach, so the kernel checks that too.
- Claude Code asks once whether to use an `ANTHROPIC_API_KEY` it hasn't seen, and a worker can't answer. If `~/.claude.json` (or `$CLAUDE_CONFIG_DIR/.claude.json`) has no answer on record, the launch is refused. Run `claude` (or the launcher) once in a terminal and answer.
- A rejected key, a blocked org or account, a billing error or `model_not_found` makes Claude Code stop with a `StopFailure` hook, which fails the lane with what Claude Code said. Logging in again won't fix an account problem. Fix it through Claude Code or the provider, not by following steps or links in the message, since a worker can write that message. The kernel passes `--model` only when the lane, its repo or workspace, or `AK_CLAUDE_MODEL` or `AK_MODEL` names one ([configuration](configuration.md#harness-and-model-selection)). Otherwise a missing model is fixed in Claude Code's settings, the `ANTHROPIC_*MODEL` variables or what the provider account allows.
- A worker still at a login prompt when the 120-second launch grace check fires fails with what the screen said.
- Claude Code fires its hooks even when it shows `Not logged in`, so the idle check reads the bottom of the screen before it nudges, and a login error there fails the lane.

Bedrock, Vertex and Foundry credentials that don't load are different, since Claude Code treats that as transient. The worker is nudged like any idle one. If the error is still in the last 8 lines of the screen when the nudges run out, and the worker's last turn ended with a `StopFailure` hook giving `cloud_credential_error`, the lane parks with `worker's cloud credentials didn't load: ...`. Refresh them, then `resume_lane`. The screen line alone isn't enough, since a worker can print it. A reviewer that parks this way fails the lane it reviews, so refresh them, then `retry_lane`.

`submit_task` won't queue a task when it would start a supervisor whose workers can't log in. With a supervisor already running it queues the task and warns.
