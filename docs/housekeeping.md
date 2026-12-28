# Housekeeping

The kernel makes files for itself as lanes run. It removes them once they're provably unused, and never deletes a branch or a worktree outside a lane's own cleanup and its guards.

## Run tmp dirs

Each worker run gets a fresh private dir of its own, mode 0700, and runs with `TMPDIR` and `GOTMPDIR` set to it on every harness. So a `go test` or `go build` that's killed leaves its `Test*` and `go-build*` dirs there instead of in `/tmp` or your home, and workers don't need to make a tmp dir themselves. The dir is `ak-run-*` in your cache dir (`$XDG_CACHE_HOME`, else `~/.cache`). It isn't directly in `/tmp`, where other sessions on the host may delete entries mid-run, and it isn't under `$AK_HOME`, since `testenv.NewHome` refuses a test home inside `~/.agent-kernel` and the repo's tests would fail there. Tests make Unix sockets under `TMPDIR`, and a socket path can't pass 108 bytes. So when the cache dir is longer than 40 bytes the dir goes in `/tmp` instead, the same limit the lane checks use. The checks still get a fresh `ak-chk-*` dir of their own, as before.

The run dir's `run.tmp` names the dir. The kernel removes it when the run ends, however it ends: complete, fail, lost, cancel or discard. A supervisor that starts removes the dirs recorded for runs that aren't live anymore. It only removes a dir `run.tmp` names when that dir is an `ak-run-*` dir in the cache dir or `/tmp` that you own and no one else can write. If removal fails, the supervisor logs it and the dir stays.

Kernels before this gave each lane a scratch dir, `$AK_HOME/tmp/<lane>` (or `/tmp/ak-<hash of AK_HOME>/<lane>`), instead. One that's left still goes when the lane's worktree goes: on cleanup, on discard, when a review lane is dropped and when a judge lane closes.

## PRs closed without merging

When a followed PR merges, the kernel cleans up the lane at once. When one closes without merging, the lane stays `done` with its worktree for `AK_UNMERGED_CLEANUP_DAYS` (7, at most 3650) days. Then the kernel reads the PR again. If it's still closed, or merged after all, it runs the usual cleanup with all its guards. The landed check passes only when the worktree is clean and its HEAD is reachable from an origin ref, is in a merged PR, or its content is already on the base branch, so every commit is safe elsewhere. Files git ignores, such as build output or a local `.env`, are not checked and go with the worktree. If the PR reads open or can't be read, or a guard refuses (uncommitted changes, an unpushed commit, a branch deleted from origin), the lane stays `done` and a `cleanup_refused` item says why. Each close gets one try: following the lane again and closing the PR again starts a new grace period.

On upgrade, the first supervisor tick also finds lanes whose PR closed before this change. Each one whose PR closed more than the grace period ago gets the same cleanup and guards at once, so expect a batch of cleanups or `cleanup_refused` items right after the upgrade. Set `AK_UNMERGED_CLEANUP_DAYS` higher first if you want more time.

## Old events and timers

Each worker hook writes an event to `ak.db`, and nothing reads it again once its run exits. Left alone, those rows grow the file by a few MB a day. So once a day, starting on its first tick, the leading supervisor deletes:

- `done` events of type `hook.*` whose run has exited and that are older than `AK_EVENT_RETENTION_DAYS` (default 3, at most 3650) days.
- Fired or cancelled timers older than that window whose run has exited or whose lane has closed, unless the event the timer fired isn't `done` yet.
- Outbox notes that were sent, expired or folded into a digest before that window.

Pending, claimed and dead events stay, and so do the events of live runs and every event that isn't a hook's. Outbox notes that are pending, sending, held, failed or unknown stay too, since each still waits on a send or on the captain. Each table's newest row also stays whatever its age. None of these tables uses AUTOINCREMENT, so deleting the newest row would let the next insert take its id, and a new timer with an old timer's id would be stamped fired without ever running. The supervisor deletes at most 2,000 rows per transaction, so other writers never wait long, and logs one line with the counts. A prune that fails is logged and tried again an hour later, and the rest of the tick goes on. Until a row is pruned, `ak events` still lists it. Set `AK_EVENT_RETENTION_DAYS=0` to keep every row.

Audit, attention, runs, effects, messages and lanes are never pruned. The kernel doesn't VACUUM either, so `ak.db` doesn't shrink after a prune. SQLite reuses the freed pages, so the file stops growing at that pace instead.
