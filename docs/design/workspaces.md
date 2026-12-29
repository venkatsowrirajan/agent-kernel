# Workspaces

**Status:** Partly built. Phase 1 and the P0 (one captain per workspace, tracker #383) shipped: the store tables, binding and scoping, workspace config (dirs, gh accounts, worker and reviewer defaults, `max_live`) and the memory scope. [Workspaces](../workspaces.md) documents what ships. This page keeps only what's left: promotion, artifacts, run dirs under the root, archive, move, remove and handoffs.
**Author:** vsowrirajan

A workspace is the durable home for one body of work. Its repos, worktrees, lanes, notes, artifacts and data are found from it, and its files live under one root, `$AK_HOME/workspaces/<name>` by default. Nothing in it goes away when a lane is cleaned up. The kernel never deletes user data on its own: only an explicit remove deletes files, and only the parts the kernel made. The kernel's workspace code never runs git.

## Layout

```
<root>/
  .ak-workspace            marker holding the workspace id
  repos/<repo>/            clones the kernel makes for repos homed here
  worktrees/<lane>/        removed by cleanup_lane, as today
  artifacts/<lane>/<inc>/  saved run outputs, never removed by the kernel
  runs/<lane>/<inc>/       run dirs
  data/                    the user's files, never written by the kernel
```

`default` has id 0 and its root is `$AK_HOME`, so its paths are today's and nothing moves on upgrade. A root under `$AK_HOME` is stored relative to it. A root picked elsewhere is stored absolute and marked `adopted`. The store takes one (`CheckRoot`), but `ak workspace add` has no `-root` flag yet. On add and move the target must be absent or empty and can't overlap another root, a registered repo or a lane's worktree. Before deleting anything the kernel checks that the root still resolves to the same place and its marker holds this id. Worktrees and run dirs stay under `$AK_HOME` until phase 6.

## Memory promotion

A promotion never edits in place. `confirm_memory scope=...` or `promote_memory` writes a new note with `promoted_from` and the old note's source, lane and run, and archives the old one with `replaced_by`. So `list_memory` can say who suggested a note, in which run, and when you confirmed it. `promote_memory` takes the workspace from the note's lane, needs `-workspace` when there's no lane, and refuses `default`. With `-keep` it leaves the original. Workers can't promote.

## Artifacts

Each run gets `AK_ARTIFACTS`, a fresh `<run dir>/artifacts`, and every brief says so in one line. There's no fallback in the worktree, since git doesn't read `info/exclude` from a linked worktree and the files would get committed. Under the sandbox it's the one writable path in the run dir.

Artifacts are saved when any run ends, not only on `complete`. `endRun` writes an `artifacts` effect intent in the same transaction, and restart picks up any intent a crash left. `Find` checks for rows with the run id. `Do` copies into `<inc>.partial/`, renames it to `<inc>/` and inserts the rows. If `<inc>/` exists with no rows, the crash came after the rename, so the retry rebuilds the rows from disk instead of copying again.

Worker files go under `worker/` and the kernel's under `kernel/`. A report lane's findings become `kernel/report.md`. Worker files are data: regular files only, at most 200 files and 100 MB per run, names cleaned like memory text, and every skip and rename logged by name. `<root>/data` is the user's, and workers see it read-only as `AK_WORKSPACE_DATA`.

## Archive, move and remove

All three refuse while any lane or queued submit still uses the root (`RootWork`), or an `artifacts` effect for one of its lanes is unfinished. `default` refuses all of them.

- **Archive** stops new submits and hides the workspace from lists. Files stay. `-force` lets its open lanes finish and withdraws its open handoffs.
- **Move** renames the root on one filesystem: set `moving_to`, rename, then in one transaction set `root` and `repair` while the factory rewrites repo and worktree paths, then run `git worktree repair` for each moved lane that still has a worktree. `-copy` does the same across filesystems through a `<target>.partial` staging dir that's renamed only once the copy is complete. The kernel never deletes the old root, and says when it's safe to.
- **Recovery.** The supervisor (or `ak workspace repair`) finishes an unfinished move at startup. It rolls back when the old root is still there and the target is empty, rolls forward when the target has our marker and the old root is gone or marked moved, and otherwise leaves both alone and raises attention.
- **Remove** needs an archived workspace with no repos homed there. Without `-delete-files` it marks the row removed and archives its notes. With it, it deletes only `worktrees/`, `runs/`, `artifacts/`, `data/` and managed clones, after the factory's `remove_repo` checks pass for every clone. An adopted root always stays.

## Handoffs

To pass work to another workspace, a session calls `handoff(workspace, text)`. The kernel stores it with a correlation id and raises a `handoff` item in the target, which a bound session gets from `wait_attention` and anyone else from `catch_up`. That session calls `take_handoff`, then `reply_handoff`, which raises `handoff_reply` back in the sender's workspace. The sender never reads the other chat. Handoff text is secret-checked and quoted as data, and a handoff stays one request and one reply. User notes stay global, and a handoff carries no notes.

## Phases

The P0 reordered the original phases: a captain per workspace mattered more than a root per workspace, so binding and scoping (phase 8) moved up. Numbers are the original phase numbers.

| Phase | Work | Main tests | Status |
|---|---|---|---|
| 1 | Store: tables, columns, `default` row, root checks, `RootWork`, guard trigger | an old `ak.db` opens unchanged | shipped (#280) |
| 2, 3, 7, part of 8 | The workspace tools and config, the memory scope, docs, binding and scoping | one live session per workspace, scoped reads and writes | shipped in the P0, except promotion |
| 4 | Artifacts and the sandbox bind | saved on `needs_decision` and `fail`, a crash on either side of the rename saves each file once, report survives cleanup | next |
| 5 | Archive, move, remove, recovery, factory hooks | `RootWork` refusals, a crash at each step of both move kinds, remove keeps unknown files | after 4 |
| 6 | Run dirs and worktrees under the root, per-run `layout` | a lane with runs in both layouts | after 5 |
| 8, rest | Handoffs | survives reopen, only the target sees it, forced archive withdraws | after 6 |

## Open questions

- Should workspaces be renamable? With ids it's one column.
- Should repo notes follow a repo into a workspace? They stay global for now, since build and test facts hold everywhere.
- Could the workspace scope replace repo scope as the kernel's generic memory key ([kernel-app-split.md](kernel-app-split.md#open-questions) Q1)?
- After unarchive, notes would age from their real `reinforced_at`. I'd rather skip the archived stretch in `Expired` than rewrite it.
