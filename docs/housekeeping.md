# Housekeeping

The kernel makes files for itself as lanes run. It removes them once they're provably unused, and never deletes a branch or a worktree outside a lane's own cleanup and its guards.

## Scratch dirs

Each lane gets a scratch dir, `$AK_HOME/tmp/<lane>`. Its workers run with `TMPDIR` and `GOTMPDIR` set to it, on every harness, so a `go test` or `go build` that's killed leaves its `Test*` and `go-build*` dirs there instead of in `/tmp` or your home. Tests make Unix sockets under `TMPDIR`, and a socket path can't pass 108 bytes, so when a plain lane's `$AK_HOME/tmp/<lane>` would be longer than 40 bytes the lanes use `/tmp/ak-<hash of AK_HOME>/<lane>` instead. That is the same limit the lane checks use for their own `TMPDIR`, which is unchanged: the checks still get a fresh `ak-chk-*` dir of their own. A review or judge lane's id adds `-rN` or `-jN`, so its dir can be a few bytes longer. The scratch root must be a dir only you can write, not a symlink, or the kernel neither makes nor removes scratch dirs in it.

The scratch dir goes when the lane's worktree goes: on cleanup, on discard, when a review lane is dropped and when a judge lane closes. If that removal fails, the supervisor logs it and the dir stays.

## PRs closed without merging

When a followed PR merges, the kernel cleans up the lane at once. When one closes without merging, the lane stays `done` with its worktree for `AK_UNMERGED_CLEANUP_DAYS` (7, at most 3650) days. Then the kernel reads the PR again. If it's still closed, or merged after all, it runs the usual cleanup with all its guards. The landed check passes only when the worktree is clean and its HEAD is reachable from an origin ref, is in a merged PR, or its content is already on the base branch, so every commit is safe elsewhere. Files git ignores, such as build output or a local `.env`, are not checked and go with the worktree. If the PR reads open or can't be read, or a guard refuses (uncommitted changes, an unpushed commit, a branch deleted from origin), the lane stays `done` and a `cleanup_refused` item says why. Each close gets one try: following the lane again and closing the PR again starts a new grace period.

On upgrade, the first supervisor tick also finds lanes whose PR closed before this change. Each one whose PR closed more than the grace period ago gets the same cleanup and guards at once, so expect a batch of cleanups or `cleanup_refused` items right after the upgrade. Set `AK_UNMERGED_CLEANUP_DAYS` higher first if you want more time.
