# Workspaces

A workspace groups the repos of one body of work, such as one employer's repos and your open source ones. Every kernel has the `default` workspace, which holds every repo not homed in a named one. With no named workspace, the kernel behaves as it did before workspaces.

This page covers what ships today: workspace settings, where repos go, which workspace a captain session serves, which workspace a lane belongs to and which gh account the kernel uses for it. Lanes use a workspace's defaults and max live too. The rest of the plan is in [the design](design/workspaces.md).

## Adding one

```sh
ak workspace add mai -dirs ~/src -account github.com=vsowrirajan_microsoft
ak workspace add oss -dirs ~/git -account github.com=venkatsowrirajan
ak workspace list
ak workspace show mai
ak workspace set oss -max-live 4 -model claude-opus-5-6
```

The MCP tools `add_workspace`, `list_workspaces` and `show_workspace` do the same from a captain session. `ak workspace set` changes a workspace from a terminal.

A workspace has:

- **dirs**: the checkout dirs its repos live in, such as `~/src`. Each is absolute and stored with symlinks resolved. Dirs of two workspaces can't overlap, and neither can two dirs of one workspace, so a path is under at most one workspace. `-dirs` takes a comma-separated list, and on `set` it replaces the list (`-dirs ''` clears it).
- **accounts**: the gh login for the workspace's GitHub work on each host, as `HOST=LOGIN`. On `set`, `HOST=none` drops a host.
- **defaults**: worker and reviewer harness, model and reasoning effort. A lane takes them after its own settings and its repo's, and before the supervisor's `AK_*` variables. `show_lane` marks a value taken from them `[workspace]`. They apply when the lane is submitted, as a repo's do, so a change doesn't reach lanes already queued.
- **max live**: a cap on the workspace's live lanes, under `AK_MAX_LIVE`. 0 means no cap of its own. A queued lane over its workspace's cap waits, and `status` says `workspace NAME's cap reached (2/2 live)`, while lanes of other workspaces launch into the free slots. `AK_MAX_LIVE` stays the ceiling for all of them.
- **scope**: your sentence for what belongs in it.
- **root**: `$AK_HOME/workspaces/<name>`, the kernel's own storage for it. It isn't one of your checkout dirs.

Lanes use a workspace's defaults and max live as the list above says, and its accounts as the next section says.

## GitHub account

The kernel's own GitHub work for a repo homed in a workspace runs as the workspace's account for the host of the repo's origin, unless the repo has an account of its own. So with `-dirs ~/src -account github.com=vsowrirajan_microsoft`, a fresh `ak repo add -path ~/src/app` needs no `-account`: the kernel pushes, opens, follows and reads the lane's PR as that login, and so does an `ak repo add -origin` clone into the workspace. The order is:

1. the repo's own `account`;
2. else its workspace's account for the origin's host;
3. else gh's active account.

It works the same way as a repo's own account (see [GitHub account](repos.md#github-account)). The token is read per call and passed only to that call's process, so `gh auth switch` is never run and `gh auth status` stays as it was. A worker's own gh calls run as that account too, through the [gh shim](repos.md#workers-gh-calls). `list_repos`, `ak repo list`, `show_lane` and `ak show` name the account and say `from workspace mai` when it came from one. A submit checks the login as it does a repo's, and a missing login is refused with the workspace named and the `ak workspace set` that changes it. While a supervisor from before workspace accounts runs, such a submit is refused, and that ak can't start supervising while a repo that takes its account from a workspace has an open lane or a queued submit.

## Where repos go

`ak repo add -path DIR` (`add_repo` with `path`) homes the repo:

1. in the workspace `-workspace` names, or in `default` with `-workspace default`;
2. else in the named workspace it's already in;
3. else in the workspace whose dirs hold its path;
4. else in `default`.

`ak repo list` shows a `workspace:` line for a repo in a named workspace.

`ak repo add -origin URL -workspace mai` clones into mai's first dir, so `~/src/<name>`, and registers the clone as a kernel clone homed in mai. Without `-workspace`, or for a workspace with no dirs, the clone goes to `$AK_HOME/repos/<name>` as before. Since that target can be your own directory, a target that already exists is refused with its path, and nothing in it is touched. A clone that fails removes only what it created.

## Which workspace a captain session serves

A captain session serves at most one workspace. Its captain MCP server binds it as it starts, to:

1. the workspace `ak mcp-captain -workspace` names, else the one `AK_WORKSPACE` names (`default` leaves the session unbound);
2. else the workspace the same harness session was bound to before, so a resumed session keeps its binding;
3. else the workspace whose dirs hold the session's directory (`CLAUDE_PROJECT_DIR` under Claude Code, the session's cwd under Copilot CLI);
4. else none: the session is unbound and works as it did before workspaces.

`bind_workspace` switches a running session to another workspace, or unbinds it with `default`. `whoami` says which session this is and which workspace it serves, and the SessionStart banner and the MCP server's instructions name the workspace too. The binding is kept in `captain_sessions.workspace_id`.

Only one live session serves a workspace. A second session asking for a workspace that another live session holds is refused, and the refusal names the holder (harness, session id, pid, directory, last seen) and how to free it. A session refused at start runs unbound and says why in `whoami` and its instructions. A binding is released once its holder is gone: its server process isn't running any more (the pid and its start time are checked, so a reused pid doesn't count), or its row hasn't been seen for 10 minutes. A bound server touches its row every minute while it runs. Then the next session to ask binds with no manual step. The same harness session coming back, as on a resume, rebinds rather than being refused.

The binding also decides where a submit's lane goes (below).

## What a bound session sees

A bound session reads only its own workspace's lanes. `list_lanes`, `needs_attention`, `wait_attention`, `catch_up` and `bearings` leave out lanes in other workspaces, and `list_lanes` counts the ones it hid. A worker's question, a failure or a PR ready to merge in another workspace never wakes the session's `wait_attention` or its background watch: the watch command it's given carries `-workspace`, as in `ak attention -wait -captain -workspace mai`. The snapshot a session gets after a compaction is scoped the same way. A workspace's notes and its memory budget show only in that workspace's sessions. Other items with no lane, such as a dead event without one or the user's notes over their budget, show in every session.

Each of those tools takes `workspace`: `all` reads every workspace, and a workspace's name reads that one. So no workspace can be named `all`. `show_lane` shows any lane, whatever its workspace. An unbound session sees every lane, as it did before workspaces.

`catch_up` keeps a last-seen mark per user and workspace. A session's first catch-up of its workspace starts from the user's own mark. A catch-up with `workspace: "all"`, or from an unbound session, moves the user's mark. `ak attention`, `ak bearings` and `ak catchup` take `-workspace` the same way, and read every workspace without it.

## What a bound session changes

A bound session reads across workspaces but acts only in its own. `answer_question`, `steer_lane`, `retry_lane`, `resume_lane`, `pause_lane`, `cancel_lane`, `discard_lane`, `cleanup_lane`, `follow_lane`, `set_lane_checks`, `approve_pr_replies` and `redrive_event` refuse a lane in another workspace (`default` included) and say what to do instead:

```text
lane l1a2b3c is in workspace oss and this session is bound to mai: ask in the oss captain session, or run `ak cancel l1a2b3c` from a terminal
```

The lane and its events are left as they were. A dead event belongs to its lane's workspace. The `ak` CLI is never refused, and neither is an unbound session.

Captain todos belong to the workspace of the session that added them, and `default` for an unbound session or `ak todo add`. A bound session's `list_todos`, `catch_up` and `bearings` list only its workspace's todos, and `list_todos` takes `workspace` like the reads above. `done_todo` refuses another workspace's todo, as the lane tools do. An unbound session and `ak todo ls` list every workspace's todos and name the workspace of each one outside `default`.

## Which workspace a lane is in

A submit (`ak submit`, `submit_task`) or an adoption (`ak adopt`, `adopt_pr`) puts the new lane:

1. in the workspace `ak submit -workspace` (`submit_task`'s `workspace`) names, or in `default` with `-workspace default`;
2. else in the workspace its repo is homed in;
3. else in the workspace the submitting captain session serves;
4. else in `default`.

The workspace is resolved once, when the submit is queued, so a queued submit keeps it if its repo is homed elsewhere before the supervisor takes it, and across a supervisor restart. A submit queued by an `ak` from before workspaces carries no workspace, so the supervisor puts it in the workspace its repo is homed in when it takes it. The result names a named workspace, as in `queued lane l1a2b3c in workspace mai`. A review, judge or PR review lane is in its parent lane's workspace. A lane's workspace changes nothing about where its worktree is or how it runs yet.

## Upgrading

Every repo, lane and note starts in `default`. To move what you have into a workspace, restart the supervisor with this `ak`, add the workspace with its dirs, then run:

```sh
ak workspace adopt mai
```

It homes every registered repo under mai's dirs in mai, and moves those repos' open lanes and queued submits there. No files move: a running lane keeps its worktree and delivers from it.

A supervisor started by an `ak` from before lanes had a workspace would put every new lane in `default`. While one runs, a submit that would land in a named workspace and `ak workspace adopt` are refused, with a note to restart the supervisor with the newer `ak`. Such an `ak` also refuses to take over `ak.db` while a repo is homed in a named workspace, or an open lane or a queued submit is in one.
