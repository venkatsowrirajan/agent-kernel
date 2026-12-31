# Worker login

Workers log in the way you do. Claude Code is the default harness. [Copilot CLI](#copilot-cli-workers), [agy and muse](#agy-and-muse-workers) differ.

The supervisor passes each new worker the login variables from its own environment. That is the only way they get there. With the plugin, the supervisor's environment is your assistant's. So after a login change, restart the assistant from a shell that has the new login. Then restart the supervisor ([setup](setup.md#the-supervisor)).

The variables are `ANTHROPIC_*`, `CLAUDE_CODE_USE_*` (Bedrock, Vertex, Foundry), `CLAUDE_CODE_OAUTH_TOKEN` and `CLAUDE_CONFIG_DIR`. The AWS, Google Cloud and proxy variables pass too (`HTTPS_PROXY` and friends, `NODE_EXTRA_CA_CERTS`). `DefaultPassEnv` in `internal/adapter/claude/env.go` has the full list. `AK_PASS_ENV` adds more, as in `AK_PASS_ENV=MY_TOKEN,OTHER_*`.

The values never touch disk. A worker can still read its own login. So can anything else running as you. [Internals](internals.md#how-workers-get-their-login) has how they are passed, and why git config in the environment does not reach workers.

The supervisor resolves `AK_CLAUDE` (default `claude`) to an absolute path when it starts. It refuses to start if it cannot, when Claude Code is the default harness or you set `AK_CLAUDE`. A missing `claude` does not block a supervisor whose default harness is another one. Workers run with `DISABLE_AUTOUPDATER=1`.

## Copilot CLI workers

A `-harness copilot` worker logs in the way `copilot` does. It takes a token from `COPILOT_GITHUB_TOKEN`, `GH_TOKEN` or `GITHUB_TOKEN`, or the login `copilot login` saved. Which one wins depends on the Copilot version. On 1.0.128 the stored login wins over a token. Run `copilot help environment` for your version.

The supervisor passes `COPILOT_GITHUB_TOKEN`, `COPILOT_HOME`, `COPILOT_CACHE_HOME`, `COPILOT_GH_HOST`, `GH_HOST` and the proxy variables. `AK_PASS_ENV` adds more. It does not pass `GH_TOKEN` or `GITHUB_TOKEN`. They are usually a `gh` login that can push. But the launch script does not unset them either. So a tmux server started with them hands them to the worker.

A Copilot login is a GitHub token, and a `gh` login can push and open PRs. To keep push rights away from workers, put a fine-grained token with only the "Copilot Requests" permission in `COPILOT_GITHUB_TOKEN` (untried here).

Before launch the kernel checks the login. It asks Copilot for a model that does not exist, from a scratch Copilot home seeded with your stored login. A rejected login fails there. A good one says the model is not available. It takes about 3 seconds and makes no model request. A good answer stands for an hour, and a refusal is never kept, so a fix counts at the next launch.

A bad login fails the lane with `worker not logged in: <why>`. The reason says whether to fix the token's permission, the account's Copilot plan or the stored login. A check that gets no answer in 30 seconds does not block the launch. A worker that still is not logged in is caught on its screen by the 120-second launch grace check.

With `AK_HARNESS=copilot`, `check_setup`, `ak doctor` and `submit_task` check Copilot's login instead of Claude Code's. A lane on another harness still has its own login checked when it launches.

## agy and muse workers

A signed-in `agy` needs no exported key. No login variable for it was verified, so only the proxy variables pass by default. `AK_PASS_ENV` adds more. The kernel has no pre-launch login check for agy, so sign in to `agy` yourself first.

The `muse` harness is experimental ([muse-cli](muse-cli.md)). It reuses the Claude Code adapter through the `muse-cli` bridge shim, so it gets the same login variables and the same `auth status` check. The model work itself goes to a Muse agent through files, not to Claude.

## Launchers

A launcher is a script that starts a local proxy, points Claude Code at it and execs `claude`. Set `AK_CLAUDE=/path/to/launcher` and workers log in through it. Nothing has to be copied from your shell. Each step execs, so hooks and `--resume` relaunches work as with plain `claude`.

A launcher sets its own API key, out of the kernel's view. So the kernel does not check that key. If the launcher upgrades Claude Code after the version check, the kernel does not see it either.

## When a worker can't log in

The lane fails at once. The reason is `worker not logged in: <why>`, `worker's account can't be used: <why>` or `worker's model isn't available: <why>`. `ak status`, `ak show`, `needs_attention` and the notify command all show it. The kernel does not nudge or relaunch the lane. For Claude Code workers it catches the problem here:

- Before launch it runs `claude auth status` with the environment a worker would get. A lane with a [skills pack](skills.md) runs in a config dir of its own. A stored `claude /login` does not reach that dir, so the kernel checks that login too.
- Claude Code asks once whether to use an `ANTHROPIC_API_KEY` it has not seen, and a worker cannot answer. If `~/.claude.json` (or `$CLAUDE_CONFIG_DIR/.claude.json`) has no answer on record, the launch is refused. Run `claude` once in a terminal and answer. With a launcher, run the launcher once and answer instead.
- A rejected key, a blocked org or account, a billing error or `model_not_found` stops Claude Code with a `StopFailure` hook. The lane fails with what Claude Code said. Logging in again will not fix an account problem. Fix it through Claude Code or the provider. Do not follow steps or links in the message, since a worker can write that message. The kernel passes `--model` only when the lane, its repo or workspace, or `AK_CLAUDE_MODEL` or `AK_MODEL` names one ([configuration](configuration.md#harness-and-model-selection)). Otherwise a missing model is fixed in Claude Code's settings, the `ANTHROPIC_*MODEL` variables or what the provider account allows.
- A worker still at a login prompt when the 120-second launch grace check fires fails with what the screen said.
- Claude Code fires its hooks even when it shows `Not logged in`. So the idle check reads the bottom of the screen before it nudges. A login error there fails the lane.

Cloud credentials are different. When Bedrock, Vertex or Foundry credentials do not load, Claude Code treats it as transient. The worker is nudged like any idle one. If the error is still in the last 8 lines of the screen when the nudges run out, the lane parks. Its last turn must also have ended with a `StopFailure` hook giving `cloud_credential_error`. The parked reason is `worker's cloud credentials didn't load: ...`. Refresh the credentials, then `resume_lane`. The screen line alone is not enough, since a worker can print it. A reviewer that parks this way fails the lane it reviews. Refresh the credentials, then `retry_lane`.

`submit_task` will not queue a task when it would start a supervisor whose workers cannot log in. With a supervisor already running it queues the task and warns.
