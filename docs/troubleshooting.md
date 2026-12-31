# Troubleshooting

Start with `ak doctor`. It runs the same checks as `check_setup`, and each problem comes with its fix.

Then run `ak ensure`. It fixes what it can on its own.

`ak ensure` never does these things:

- Install packages.
- Change logins.
- Edit shell profiles.
- Install a service.

## Problems `ak doctor` names

For each symptom below, `ak doctor` names the failing check and its fix.

### No Go, no source, or a failed build

`check_setup` or `ak doctor` reports one of these. The fix names what to install or set.

`ak ensure` builds nothing in two cases:

- `AK_BIN` is set.
- No plugin launcher is found.

### A submit is refused and nothing queues

No tool starts the supervisor while a check it needs is failing.

Fix the failing check first. Then submit again.

### Workers are refused over the harness version

`ak doctor` names the verified versions.

To run outside the verified versions on purpose, set `AK_ALLOW_UNVERIFIED=1` in the environment the supervisor starts from. See [running it daily](setup.md#running-it-daily).

### A worker is not logged in

`ak doctor` checks the login a worker would get.

`check_setup` with `live: true` also sends one small test prompt. That costs a model call. See [worker login](setup.md#worker-login).

### The supervisor is stuck

`ak doctor` warns when the last finished tick is over 60 seconds old. `ak doctor -json` marks this with `stuck` on its `supervisor` check.

1. Read `supervise.log`.
2. Stop the supervisor with the `kill` command `ak doctor` gives.
3. Run `ak ensure`.

`ak supervise -restart` cannot help here. The stuck supervisor would have to run it. See [the supervisor](setup.md#the-supervisor).

### The supervisor is out of date

`ak doctor` names each difference and one fix.

- A new build alone needs `ak supervise -restart`.
- Changed settings need a full stop and start.

## Setup and the plugin

### Only a `check_setup` tool shows up

Wait, then call `check_setup` again.

`ak` is still building. The full tool set shows up when the build finishes.

### `gh` is not logged in

Run `gh auth login`.

This is only a warning in `check_setup`. PRs can still work when `gh`'s own check fails.

### The installed plugin is behind the clone

Run:

```sh
claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user
```

Pulling the clone changes nothing. Claude Code loads the copy it made at install time.

Then run `/reload-plugins` or start a new session. See [updating the plugin](setup.md#updating-the-plugin).

### A login or environment change has no effect

1. Restart the assistant from a shell that has the change.
2. Stop the supervisor. [The supervisor](setup.md#the-supervisor) gives the command.
3. Run `ak ensure`.

A new supervisor takes the assistant's environment. `ak ensure` starts one only when none is running.

## Dashboard and database

### Dashboard buttons are off

The banner names the command that fixes it. Run that command.

- A schema from a different `ak` turns the lane and memory buttons off.
- An old supervisor turns the lane buttons off. Restart it with this `ak`: run `ak supervise -restart`.

See [status and banners](usage.md#status-and-banners).

### The dashboard shows old state and lane actions queue

Run `ak ensure`.

No supervisor is running. The dashboard never starts one. `ak ensure` does.

### You need a fresh dashboard login address

Run `ak dash login`. It prints a fresh one-time login address.

The first one is in `$AK_HOME/dash.log`.

### The database needs a migration or is newer than this build

Run `ak upgrade -n`.

It reports what an upgrade would change. It also reports whether the database needs a migration.

`ak doctor` shows the same schema check.

## Attention and the status line

### Nothing tells you when a lane needs you

Run `ak attention`. It lists what needs you now.

- `ak attention -wait` blocks until something new needs you.
- For a push when no session is open, set `AK_NOTIFY_CMD`.

See [running it daily](setup.md#running-it-daily).

### The status line shows no count

Run `ak attention`.

The status line gives the database 500ms. When that runs out or the read fails, it shows only the session's [mode](setup.md#the-two-modes-and-the-banner).

`ak attention` lists the same items without that limit.
