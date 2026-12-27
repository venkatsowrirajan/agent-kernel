# Process containment

Every lane run and every check runs in a Linux user namespace of its own, with a cap on how many processes and threads it can have at once. When a run ends, the kernel kills everything left in its namespace. This keeps a runaway in one lane, such as a test shim that calls itself and forks without end, from loading the whole host.

## What it does

- **Where it applies.** Worker sessions (dev, report and review runs on hc or tmux) start under `ak contain`. The kernel puts `ak contain -cap N -reason <run dir>/proc-cap --` in front of the launch script it hands the session backend. Each check command starts in its own namespace directly from the supervisor.
- **The cap.** `AK_PROC_CAP`, default 4096, counts processes and threads together, as cgroup `pids.max` does. The kernel watches the count and kills the whole run when it reaches the cap. `RLIMIT_NPROC`, set at twice the cap and at least 1024 above it, is the hard backstop: since Linux 5.14 that limit is counted per user namespace, so it binds every process in the run, orphaned and `setsid`'d ones included. Where your own hard limit (`ulimit -Hu`) is lower than that, the run keeps your limit and its cap drops to fit under it, since only a privileged process can raise a hard limit. Nothing in a run can leave its namespace or raise its hard limit. The watch reads the pid namespace's last pid every 10ms and scans `/proc` only when the run could have reached its cap, so it costs little when nothing forks.
- **Hitting the cap.** A check that hits it fails with `check ... hit the process cap of N`, in the lane's history, `ak show` and `show_lane`, and the worker gets the same reason in its feedback. A worker run that hits it ends with `the run hit its process cap of N (AK_PROC_CAP), so the kernel killed all of its processes`. Its lane fails rather than relaunching, since the next run would likely run away again.
- **When a run ends.** It's done, failed, cancelled, timed out or recovered after a supervisor restart. The kernel kills every process that carries the run's token or shares a user namespace with one. For checks it uses the check's tag in `checks.pid`, which a supervisor that starts after a crash reads too. Killing a run's top process doesn't free what it started: the sweep at the end of the run still finds the namespace.
- **The default.** At 4096 a runaway stops within seconds, at under 1% of the host container's `pids.max` (464276 on the host this was built on). Even 30 live lanes all running away stay far below the roughly 216,000 processes of the fork chain that led to this. `AK_PROC_CAP=0` turns containment off.

## Why not a cgroup

A cgroup v2 child per run with `pids.max` and `cgroup.kill` would be the natural tool. On a host whose kernel runs in a container, like the one this was built on, `/sys/fs/cgroup` is mounted read-only. No capability inside the container can change that, root included, and AppArmor blocks mounting a new one. Delegating a cgroup needs the container runtime or the host. A PID namespace would kill everything when its first process dies. But without a private `/proc`, which AppArmor also blocks, `getpid()` inside it doesn't match `/proc`, and the kernel's own code relies on that. `PR_SET_CHILD_SUBREAPER` on the supervisor misses workers, which are children of the hc core or tmux server, and caps nothing.

## What it can't catch

- Work a run hands to a daemon outside its namespace, such as `hc run`, a command sent to an existing tmux server, `docker run` or `systemd-run --user`. The daemon starts it outside the run, so it isn't counted or killed. A cgroup wouldn't catch it either.
- CPU, memory and disk. Only the number of tasks is capped.
- setuid programs. `sudo` fails inside a run, since the namespace maps only your own uid.
- A run whose every process cleared its environment and that a supervisor restart left behind: the kernel finds a namespace through a process that still carries the run's token or check tag.

## When it isn't available

`ak doctor`, `check_setup` and `ensure_setup` report a `containment` check. Where the host doesn't allow unprivileged user namespaces, it warns and says lanes run with no process cap, and every submit repeats the warning. Lanes still run, uncontained, as before, and `ensure_setup` doesn't count the warning as something that needs you. The supervisor asks once when it starts, says so in its log and drops the cap, so sessions start without `ak contain`.
