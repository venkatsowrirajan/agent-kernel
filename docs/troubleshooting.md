# Troubleshooting

Start with `ak doctor`. It runs the same checks as `check_setup`, and each problem comes with its fix. `ak ensure` then fixes what it can on its own. It never installs packages, changes logins, edits shell profiles or installs a service.

## Symptom to command

| Symptom | Run | What it tells you |
| --- | --- | --- |
| Only a `check_setup` tool shows up | Wait, then call `check_setup` | `ak` is still building. The full tool set shows up when the build finishes. |
| `check_setup` says no Go, no source, or a failed build | `ak doctor` | The fix names what to install or set. Ensure builds nothing while `AK_BIN` is set, or when no plugin launcher is found. |
| A submit is refused and nothing queues | `ak doctor` | No tool starts the supervisor while a check it needs is failing. Fix the failing check first. |
| Workers are refused at launch over the harness version | `ak doctor` | It names the verified versions. Set `AK_ALLOW_UNVERIFIED=1` where the supervisor starts only if you mean to run outside them. See [running it daily](setup.md#running-it-daily). |
| A worker would not be logged in | `ak doctor` | It checks the login a worker would get. `check_setup` with `live: true` also sends one small test prompt. That costs a model call. |
| `gh` is not logged in | `gh auth login` | This is only a warning in `check_setup`. PRs can still work when `gh`'s own check fails. |
| The supervisor is stuck | `ak doctor` | It warns when the last finished tick is over 60 seconds old. Read `supervise.log`. Then stop it with the `kill` command `check_setup` gives, and start a new one with `ak ensure`. `ak supervise -restart` won't help. The stuck supervisor would have to do it. |
| The supervisor is out of date | `ak doctor` | It names each difference and one fix. A new build alone needs `ak supervise -restart`. Changed settings need a full stop and start. |
| The installed plugin is behind the clone | `claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user` | Pulling the clone changes nothing. Claude Code loads the copy it made at install time. Then run `/reload-plugins` or start a new session. See [updating the plugin](setup.md#updating-the-plugin). |
| Dashboard buttons are off, or a banner says actions won't do what the buttons say | `ak doctor` | The banner says which command fixes it. A schema from a different `ak` turns the lane and memory buttons off. An old supervisor turns the lane buttons off until you restart it with this `ak`. |
| The dashboard shows old state and lane actions queue | `ak ensure` | No supervisor is running. The dashboard never starts one. Ensure does. |
| You need a fresh dashboard login address | `ak dash login` | It prints a fresh one-time login address. The first one is in `$AK_HOME/dash.log`. |
| The database needs a migration, or is newer than this build | `ak upgrade -n` | It reports what an upgrade would change, and whether the database needs a migration. `ak doctor` shows the same schema check. |
| Nothing tells you when a lane needs you | `ak attention` | It lists what needs you now. `ak attention -wait` blocks until something new does. For a push when no session is open, set `AK_NOTIFY_CMD`. See [running it daily](setup.md#running-it-daily). |
| The status line shows no count | `ak attention` | The status line only reads. It shows the mode alone if the database is slow or can't be read. |

## Still stuck

Run `ak doctor -json` when you want the checks as data. The `supervisor` check carries `stuck` when the supervisor is stuck.

After a login or environment change, restart the assistant from a shell that has the change first. A new supervisor takes the assistant's environment, so it only sees the change if the assistant does.
