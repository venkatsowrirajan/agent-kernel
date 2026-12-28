# Workspaces

**Status:** Partly built. Phase 1 and the P0 (one captain per workspace, tracker #383) have
shipped: workspace config, binding and scoping, accounts, defaults and the memory scope. Artifacts,
run dirs, archive, move, remove and handoffs come next. [Workspaces](../workspaces.md) documents
what ships.
**Author:** vsowrirajan

A workspace is the durable home for one body of work. Its repos, worktrees, lanes, memory notes,
artifacts and data are found from it, and its files live under one root,
`$AK_HOME/workspaces/<name>` by default. You can list, archive, move and remove workspaces, and
nothing in one goes away when a lane is cleaned up.

## Why

Today the pieces of a project are spread out and keyed different ways. Repos sit in a global
registry (`internal/store/schema.sql:399-408`). Worktrees are per lane at
`$AK_HOME/worktrees/<lane>` (`internal/supervisor/captain.go:947`). Run dirs are at
`$AK_HOME/runs/<lane>/<inc>` (`internal/supervisor/runs.go:60-63`). Memory has only user and repo
scopes (`internal/memory/memory.go:24-28`). A report's findings live only in `lanes.report`, and
anything else a lane made (a screenshot, an eval result) sits in a worktree that cleanup removes
(`internal/devlane/git.go:491`).

So you can't ask for "everything about the billing migration", there's no place for a lesson that
holds across one project's three repos, and cleanup loses files. Users of Paloma, another
coding-agent tool we compared, complain about that last one as "my previous workspace is gone".

## Requirements

- Every lane has a workspace: the one named at submit, else the repo's home, else `default`.
  Nobody has to name one.
- Upgrading changes no behavior. Existing lanes, repos, notes and paths stay put, and a default
  lane's memory section is byte-identical. The only brief change is one line about `AK_ARTIFACTS`.
- The kernel never deletes user data on its own (`VISION.md:22-23`). Only an explicit remove
  deletes files, and only the parts the kernel made.
- Workspace is a kernel concept that apps (the factory, later the feeds) use. The kernel's
  workspace code never runs git.
- A move, or a crash halfway through one, never strands a lane, clone or worktree.

## Layout and roots

```
<root>/
  .ak-workspace            marker holding the workspace id
  repos/<repo>/            clones the kernel makes for repos homed here
  worktrees/<lane>/        removed by cleanup_lane, as today
  artifacts/<lane>/<inc>/  saved run outputs, never removed by the kernel
  runs/<lane>/<inc>/       run dirs (phase 6)
  data/                    the user's files, never written by the kernel
```

`default` has id 0 and its root is `$AK_HOME` itself, worked out at runtime. So its paths are
today's paths and nothing moves on upgrade. Its artifacts go in `$AK_HOME/artifacts`. Names follow
the repo name rule (`internal/store/repos.go:33-37`), and `default` is reserved.

A root under `$AK_HOME` is stored relative to it, so moving `$AK_HOME` keeps working. A root the
user picks elsewhere with `-root` is stored absolute and marked `adopted`. On add and move, the
target must be absent or empty. It's resolved through symlinks, and it can't be inside or contain
another root, `$AK_HOME` (except the `$AK_HOME/workspaces/<name>` layout), a registered repo or a
lane's worktree. Before deleting anything the kernel checks that the root still resolves to the
same place and that the marker holds this id.

## Data model

```sql
CREATE TABLE workspaces (
  id INTEGER PRIMARY KEY,                -- immutable, 0 is default
  name TEXT NOT NULL,                    -- unique among rows not removed
  root TEXT NOT NULL DEFAULT '',         -- '' for default, relative when under $AK_HOME
  adopted INTEGER NOT NULL DEFAULT 0,
  scope TEXT NOT NULL DEFAULT '',        -- the user's sentence for what belongs here
  status TEXT NOT NULL DEFAULT 'active', -- active | archived | removed
  moving_to TEXT NOT NULL DEFAULT '',    -- set before a move's rename
  move_token TEXT NOT NULL DEFAULT '',   -- random, proves a -copy staging dir is ours
  repair INTEGER NOT NULL DEFAULT 0,     -- a move committed, git repair still owed
  moved_from TEXT NOT NULL DEFAULT '',
  disk_bytes INTEGER NOT NULL DEFAULT 0, disk_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL, archived_at INTEGER NOT NULL DEFAULT 0,
  removed_at INTEGER NOT NULL DEFAULT 0
)
CREATE TABLE artifacts (
  id INTEGER PRIMARY KEY, workspace_id INTEGER NOT NULL,
  lane_id TEXT NOT NULL, run_id INTEGER NOT NULL,
  name TEXT NOT NULL,      -- under artifacts/<lane>/<inc>, in worker/ or kernel/
  source TEXT NOT NULL,    -- the worker's original name if cleaning changed it
  kind TEXT NOT NULL,      -- report | log | image | eval | file, from the extension
  bytes INTEGER NOT NULL, sha256 TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'saved', created_at INTEGER NOT NULL,
  UNIQUE (run_id, name)
)
```

New columns go in through the `added` list (`internal/store/store.go:193`), with defaults that
mean today's behavior: `workspace_id` on `lanes` (fixed at submit), `repos` (the home) and
`memory`, `run_id` and `promoted_from` on `memory`, `layout` on `runs` (`''` is the legacy
`$AK_HOME/runs`), and `workspace_epoch` on `leader`.

History points at ids, not names. A removed workspace stays as a tombstone with its old root, and
a new one with the same name gets a new id, so it never inherits old lanes, notes or artifacts. A
review or judge lane takes its parent's workspace. A workspace's repos are those homed there plus
any its lanes ran on. The list isn't exclusive, so two workspaces can use one repo.

`RootWork` (new, in `internal/store/workspaces.go`) finds every lane that isn't closed and every
pending, claimed or dead submit, in any workspace, whose repo, worktree or payload `$.repo` is
under a root. It uses the prefix match `RepoWork` uses for submits
(`internal/store/repos.go:285-286`), for lanes too.

## Picking a workspace

The captain resolves it at submit: an explicit `workspace`, else the repo's home, else `default`.
An unknown or archived workspace is refused with the fix, and so is an archived home. The resolved
id goes into the submit payload and the supervisor uses it as written, so changing a repo's home
never reroutes queued work. A payload from an older client has no id, so the supervisor resolves
that one from the home.

A lane may run in a workspace that isn't its repo's home. `add_repo -workspace` sets a home, and
`-workspace default` clears it. The submit result says where the lane went and why. New worktrees
go to `<root>/worktrees/<lane>`, which for `default` is today's path.

An older supervisor would misfile named lanes, so two checks stop it, the same pair that guards
repo accounts. At submit or `add_repo -workspace`, the captain refuses if the live leader lacks
`workspace_epoch` (like `internal/supervisor/registry.go:153-157`). And a `leader_workspace`
trigger (like `leader_account`, `internal/store/store.go:420-426`) refuses leadership to an old
supervisor while there's an open named lane, a pending, claimed or dead submit naming a workspace,
or any repo with a home. Closed lanes don't count.

## Memory

The brief lists three scopes in order, and where notes disagree the earlier one wins.

| scope | budget (bytes) | default tier |
|---|---|---|
| user | 3000 | pinned |
| workspace | 4000, plus 2000 unreviewed | aging |
| repo | 6000, plus 2000 unreviewed | aging |

`default` has no workspace notes, since a note for all work is a user note. That's what keeps
default briefs unchanged. In code, `Workspace` joins the scopes, and `Add`, `find`, `fit` and
`Curate` key on `(scope, workspace_id, repo)`. `Reinforce` (`internal/memory/memory.go:728-742`)
skips another workspace's notes, because `memory_used` is worker input. `Load` and `Section`
(`internal/memory/brief.go:20-88`) add an "About this workspace" list between user and repo, count
it in the empty check and give it stale labels. The 16 KB cap stays. Repo notes drop before
workspace notes, which drop before user notes.

A worker's `remember` gains `scope` (`repo`, the default, or `workspace`, refused in `default`).
The note is saved unreviewed with its `lane_id` and `run_id` and stays out of briefs until the user
confirms it, as `docs/memory.md:18-20` describes. `confirm_memory scope=...` can confirm it into a
wider scope, which is a promotion.

A promotion never edits in place. It writes a new note with `promoted_from` set and the old
`source`, `lane_id` and `run_id`, and archives the old one with `replaced_by`. So `list_memory` can
say who suggested a note, in which run, and when you confirmed it. `promote_memory` does the same
for any live note. It takes the workspace from the note's lane, needs `-workspace` when there's no
lane and refuses `default`. With `-keep` it leaves the original in place. Without it, a repo note
stops covering other workspaces, and the result says so. Workers can't promote, confirm or write
user notes.

Notes in an archived workspace don't age, since `Curate` skips them.

## Artifacts

Each run gets `AK_ARTIFACTS`, a fresh `<run dir>/artifacts`, and every brief has one line about it.
There's no fallback in the worktree. Git doesn't read `info/exclude` from a linked worktree, so
files there would get committed or block landing. Under the sandbox, `<run dir>/artifacts` is the
one writable path in the run dir (`docs/sandbox.md` gets updated to say so).

They're saved when any run ends, not only on `complete`. Every end goes through `endRun`
(`internal/supervisor/runs.go:253`), which writes an `artifacts` effect intent for the run in the
same transaction. After the commit the supervisor runs the effect off the event path, and restart
picks up any intent a crash left behind. `Find` checks for rows with the run id. `Do` copies
outside any transaction into `<inc>.partial/`, renames it to `<inc>/`, and inserts the rows in one
short transaction. Then the run dir's copy is removed (or it was a hard link on the same
filesystem), so nothing is stored twice.

A retry starts from what's on disk. A leftover `<inc>.partial/` is replaced. If `<inc>/` is there
with no rows, the crash came after the rename, so the retry doesn't copy again. It rebuilds the
rows from `<inc>/` (size and sha256 of each file) and commits them.

Worker files go under `worker/` and the kernel's under `kernel/`. A report lane's findings become
`kernel/report.md`, outside the worker's quota, and `lanes.report` stays the source for
`show_lane`. Worker files are data, so the kernel sets the rules: regular files only, at most 200
files and 100 MB per run, names cleaned like memory text, and two names that clean the same get
`-2`, `-3` in sorted order so retries match. Every skip and rename lands in the audit by name.
`complete` takes an optional `artifacts` list for captions.

Sizes come from artifact rows plus a daily measure (or `ak workspace du`) saved in `disk_bytes`.
Nothing walks a tree on list. `ak artifacts save-logs LANE` copies a run's kernel logs into
`kernel/logs/`.

`<root>/data` is the user's. Workers see it read-only as `AK_WORKSPACE_DATA`. An app saves its own
output under `$AK_HOME/apps/<app>/out/`, to match `docs/design/kernel-app-split.md`, through the same
effect path.

## Archive, move and remove

All three refuse while `RootWork` finds anything for the root, the workspace has open lanes or
queued submits, or an `artifacts` effect for one of its lanes is still pending or running. A lane
can close while its last run's files are still being copied, so the effect counts on its own.
`default` refuses all of them.

**Archive** stops new submits and hides the workspace from lists. Files stay. `-force` lets the
workspace's own open lanes finish and withdraws its open handoffs. It never stops or discards a
lane.

**Move** renames the root on the same filesystem.

1. Check refusals and set `moving_to`. Submits into the workspace or under its root are refused
   until the move is done.
2. Rename the root.
3. In one transaction, set `root` and `moved_from`, clear `moving_to`, set `repair`. The factory's
   `WorkspaceMoved` hook rewrites `repos.path`, `lanes.repo` and `lanes.worktree` for every lane
   under the old root.
4. The factory's `RepairMoved` hook runs `git -C <lane.repo> worktree repair <lane.worktree>` for
   each moved lane whose `worktree_state` is `present`, clones outside the root included. A
   cleaned-up lane's path was rewritten in step 3 for history, but there's nothing to repair.
   Then `repair` is cleared.

Across filesystems, `move_workspace -copy` takes the same steps with a copy in step 2. Step 1 also
requires `<target>.partial` to be absent and stores a random `move_token`. Step 2 creates
`<target>.partial` with an exclusive mkdir, writes `.ak-workspace-staging` with the id and token
before copying anything, then renames it to the target only once the copy is complete. The
workspace keeps its id. Next the old root's marker becomes `.ak-workspace-moved` and names the new
root. The target's `.ak-workspace-staging` is removed last, in step 3. The kernel never deletes
the old root, and the result tells the user it's safe to delete.

`store.Open` never runs git. A plain `ak` command just reports an unfinished move. The supervisor
fixes it at startup, or `ak workspace repair` does when no supervisor runs. With `moving_to` set:

- the old root is still there and the target is absent or empty: roll back. For `-copy`, roll back
  removes `<target>.partial` only when its `.ak-workspace-staging` holds this id and `move_token`.
- the target has our marker, and the old root is gone or marked moved: roll forward.
- for `-copy`, the target still has `.ak-workspace-staging` with this id and `move_token` and the
  old root still has its plain marker: the crash came between the rename and the old marker's
  change. The rename only happens after a full copy, so recovery marks the old root moved and
  rolls forward.
- anything else, including a staging dir without that proof: leave it and raise an attention item.

With only `repair` set, step 4 runs again.

**Remove** needs an archived workspace with no repos homed there. Without `-delete-files` it marks
the row removed, archives its notes ("workspace removed") and leaves every file. With it, after
checking the marker, it deletes only `worktrees/`, `runs/`, `artifacts/`, `data/` and managed
clones in `repos/`. The factory's `RemoveCheck` runs the `remove_repo` clone checks first, and any
clone that would lose work refuses the whole remove. Other files stay and get named. The root goes
only if it's then empty. An adopted root always stays, and its subdirs go only with
`-delete-files -adopted`.

Retention is the same as today: the kernel removes worktrees on cleanup and a run's artifact source
once it's saved. It never removes artifacts, data, run logs or workspace rows on its own, and notes
are archived, not deleted. `list_workspaces` shows sizes and catch-up flags any workspace over
your threshold.

## Routing between workspaces

This borrows from firstmate, another agent supervisor, where each "second mate" is a persistent
supervisor for one domain with a scope sentence. Here each workspace has a `scope` sentence, like
"MAI data pipelines work" or "OSS Apache Spark and Celeborn", shown next to its repos. A captain
session can bind to one with `bind_workspace` or `ak mcp-captain -workspace`. A bound session sees
only its own lanes and inbox, `catch_up` included, unless a read passes `workspace: "all"`. An
unbound session works as today.

When a submit names no workspace, the order is the repo's home, then the bound session's
workspace, then `default`. An explicit `workspace` always wins. So a bound session's submit on a
repo homed elsewhere goes to the home and says so. Matching a request to a scope is the captain's
call. If nothing fits, it keeps the work or offers `add_workspace`.

To pass work across, a session calls `handoff(workspace, text)`. The kernel stores it with a
correlation id and raises a `handoff` attention item in the target. A session bound there gets it
from `wait_attention`. If none is bound, it waits in the inbox for `catch_up` or the next session
to bind. That session calls `take_handoff`, and later `reply_handoff`, which raises
`handoff_reply` back in the sender's workspace. The sender never reads the other chat. Handoff
text is secret-checked and quoted as data. `withdraw_handoff` and `list_handoffs` round it out.
User notes stay global, and a handoff carries no notes. Archive and remove refuse while handoffs
are open, unless forced.

This adds `handoffs` (id, corr, from_ws, to_ws, from_session, text, status
open|taken|answered|withdrawn, taken_by, reply, times), `captain_sessions` (id, workspace_id, pid,
pid_start, harness, harness_session_id, cwd, bound_at, seen_at), and `workspace_id` on
`attention`. `captain_sessions` already exists without workspaces, to show which assistant session
was captain and how to resume it, with `workspace_id` left NULL. Binding reuses it rather than
adding a second table.

## Interfaces

New tools: `list_workspaces`, `show_workspace`, `add_workspace [-root] [-scope]`,
`archive_workspace [-force]`, `unarchive_workspace`, `move_workspace [-copy]`,
`remove_workspace [-delete-files]` (destructive, only on request), `list_artifacts`,
`promote_memory`, plus the routing tools above. CLI only: `ak workspace repair` and
`ak workspace du`. `submit_task`, `add_repo`, `list_lanes`, `list_repos`, `list_memory`,
`add_memory` and `confirm_memory` take `workspace` or `scope`. Worker `remember` takes `scope` and
`complete` takes `artifacts`. The captain's MCP instructions list each workspace and its scope in
one line each. Claude Code cuts them at 4096 characters (`docs/memory.md:12`), so the workspace
lines share a 600-character budget, each scope is cut at 80 characters, and what doesn't fit becomes
one line saying how many more `list_workspaces` has. The user's notes keep the room they have today.

The kernel owns the tables, the memory scope, artifacts, root checks, the rename and deletes, and
handoffs. The factory owns `repos.workspace_id` (it moves into the factory's tables in phase 4 of
`docs/design/kernel-app-split.md`), picking a workspace from a repo, clones and worktrees under the
root, and the `WorkspaceMoved`, `RepairMoved` and `RemoveCheck` hooks. The `Kernel` interface
(`internal/app/app.go:178-191`) gains `Workspace(id)`, and an app's `Submit` can suggest a
workspace. The comments on `Acquire` and `Release` that call the working dir a "workspace" get
renamed. The dashboard (`docs/design/dashboard.md`) just reads the same store calls.

## Phases

The P0 changed the order. Running a captain per workspace, each seeing and acting on only its own
lanes, mattered more than a root per workspace, so binding and scoping moved from phase 8 to right
after the store. Worktrees stay under `$AK_HOME` for now. The P0 also added config this design
lacked: a workspace's checkout `dirs`, its gh `accounts` per host, worker and reviewer defaults and
`max_live`. Phases 4 to 6 come after the P0, then handoffs. Phase 1 touches only `internal/store`,
so it doesn't wait on the kernel/app split.

| Order | Phase | Work | Main tests | Status |
|---|---|---|---|---|
| 1 | 1 | Store: tables, columns, `default` row, root checks, `RootWork`, guard trigger | an old `ak.db` opens unchanged, bad roots refused, reused names get fresh history, guard cases | shipped (PR #280) |
| 2 | 8, part | Binding and scoping: `bind_workspace`, `whoami`, `ak mcp-captain -workspace` and `AK_WORKSPACE`, reads scoped to the bound workspace, writes on another workspace's lanes refused, todos and away and quiet per workspace, workspace in the dashboard and status line | one live session per workspace, a bound session hears only its own lanes, a write on another workspace's lane is refused and changes nothing, away in one workspace leaves another present | shipped in the P0 |
| 3 | 2, part | `ak workspace` and the workspace tools with dirs, accounts, defaults and `max_live`, submit stamping, live leader check, gh account from the workspace for the kernel and the worker | resolution order, queued work keeps its workspace, both startup orders, a lane's gh calls run as its workspace's login | shipped in the P0 |
| 4 | 3 | Memory scope, brief, `Reinforce`, `remember` scope | default memory section byte-identical, no cross-workspace reinforce | shipped in the P0, except promotion (`promote_memory`, provenance) |
| 5 | 7 | Docs and the captain skill | skill text matches the tools | shipped in the P0 |
| 6 | 4 | Artifacts and the sandbox bind | saved on `needs_decision` and `fail`, a crash on either side of the `<inc>/` rename saves each file once, name clashes, report survives cleanup | after the P0 |
| 7 | 5 | Archive, move, remove, recovery, factory hooks | `RootWork` refusals, a pending `artifacts` effect refuses, no prunable worktrees after a move, cleaned-up lanes skipped by repair, a crash at each step of both move kinds (including between the `-copy` rename and the old marker's change), an existing `<target>.partial` refuses and stays, remove keeps unknown files | after the P0 |
| 8 | 6 | Run dirs and worktrees under the root, per-run `layout`, `RunWorkDir`, `LastScreen`, `LastCheckLog` | a lane with runs in both layouts, a judge lane in a named workspace, an e2e lane under a root | after the P0 |
| 9 | 8, rest | Handoffs between workspaces | handoff survives reopen, only the target's session sees it, reply carries the id, forced archive withdraws | after the P0 |

## Risks

- Worker files reach the user's disk. The kernel never runs them, and a file's name or content
  never shapes its advice.
- Handoffs could turn into chat between models. A handoff stays one request and one reply, with
  the user's session on each side, and the kernel never acts on its text.
- Nothing ages out, so disk use grows. Sizes show in `list_workspaces`, and removing stays your
  call.

## Alternatives

Tags on lanes, like Paloma's session groups, have no root, memory or lifecycle. One workspace per
repo breaks for work that spans repos or has none. Infinitary, another agent tool we looked at,
keeps knowledge at org, project and task levels and retrieves it by relevance. We kept the layering,
but retrieval by a model would put a model call where a rule decides, so we dropped it.

## Out of scope

Agent swarms, sharing workspaces across users or machines, syncing to a remote, and nested
workspaces.

## Open questions

- Should workspaces be renamable? With ids it's one column.
- Should repo notes follow a repo into a workspace? Right now they stay global, since build and
  test facts hold everywhere.
- Could the workspace scope replace repo scope as the kernel's generic memory key
  (`docs/design/kernel-app-split.md` Q1)?
- Unarchive and aging: notes would age from their real `reinforced_at` after unarchive. I'd rather
  skip the archived stretch in `Expired` than rewrite `reinforced_at`. That's a follow-up.
