# Troubleshooting

Start with `ak doctor`. It runs the same checks as `check_setup`, and each problem comes with its fix. `ak ensure` then fixes what it can on its own. It never installs packages, changes logins, edits shell profiles or installs a service. `ak doctor -json` gives the checks as data, and the `supervisor` check carries `stuck` when it is stuck.

## Symptom to command

| Symptom | Run | What it tells you |
| --- | --- | --- |
| Only a `check_setup` tool shows up | Wait, then call `check_setup` | `ak` is still building. The full tool set shows up when the build finishes. |
| `check_setup` says no Go, no source, or a failed build | `ak doctor` | The fix names what to install or set. Ensure builds nothing while `AK_BIN` is set, or when no plugin launcher is found. |
| A submit is refused and nothing queues | `ak doctor` | No tool starts the supervisor while a check it needs is failing. Fix the failing check first. |
| Workers are refused at launch over the harness version | `ak doctor` | It names the verified versions. Set `AK_ALLOW_UNVERIFIED=1` where the supervisor starts only if you mean to run outside them. See [running it daily](setup.md#running-it-daily). |
| `check_setup` says a worker isn't logged in | `ak doctor` | It checks the login a worker would get. `check_setup` with `live: true` also sends one small test prompt. That costs a model call. See [worker login](setup.md#worker-login). |
| `gh` is not logged in | `gh auth login` | This is only a warning in `check_setup`. PRs can still work when `gh`'s own check fails. |
| The supervisor is stuck | `ak doctor` | It warns when the last finished tick is over 60 seconds old. Read `supervise.log`. Then stop the supervisor with the `kill` command `ak doctor` gives, and run `ak ensure`. `ak supervise -restart` can't help, since the stuck supervisor would have to run it. See [the supervisor](setup.md#the-supervisor). |
| The supervisor is out of date | `ak doctor` | It names each difference and one fix. A new build alone needs `ak supervise -restart`. Changed settings need a full stop and start. |
| The installed plugin is behind the clone | `claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user` | Pulling the clone changes nothing. Claude Code loads the copy it made at install time. Then run `/reload-plugins` or start a new session. See [updating the plugin](setup.md#updating-the-plugin). |
| Dashboard buttons are off, or a banner says actions won't do what the buttons say | The command the banner names | A schema from a different `ak` turns the lane and memory buttons off. An old supervisor turns the lane buttons off until you restart it with this `ak` (`ak supervise -restart`). See [the dashboard](usage.md#dashboard). |
| The dashboard shows old state and lane actions queue | `ak ensure` | No supervisor is running. The dashboard never starts one. Ensure does. |
| You need a fresh dashboard login address | `ak dash login` | It prints a fresh one-time login address. The first one is in `$AK_HOME/dash.log`. |
| The database needs a migration, or is newer than this build | `ak upgrade -n` | It reports what an upgrade would change, and whether the database needs a migration. `ak doctor` shows the same schema check. |
| Nothing tells you when a lane needs you | `ak attention` | It lists what needs you now. `ak attention -wait` blocks until something new does. For a push when no session is open, set `AK_NOTIFY_CMD`. See [running it daily](setup.md#running-it-daily). |
| The status line shows no count | `ak attention` | The status line gives the database 500ms and shows the mode alone when that runs out or the read fails. `ak attention` lists the same items without that limit. |
| A login or environment change has no effect | Restart the assistant from a shell that has the change, stop the supervisor, then `ak ensure` | A new supervisor takes the assistant's environment, and ensure starts one only when none is running. See [the supervisor](setup.md#the-supervisor) for the stop command. |
