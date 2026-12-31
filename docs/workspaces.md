# Workspaces

A workspace groups repos that belong together, such as one employer's repos or your open source ones. A repo in a workspace is homed there. Every kernel has the `default` workspace, which holds every repo not homed in a named one. If you never add a named workspace, you can skip this page.

A named workspace gives its repos and lanes:

- a GitHub account, so the kernel and its workers run `gh` as the right login without `gh auth switch`
- worker and reviewer defaults, a cap on its live lanes, and [attention budget](attention.md#attention-budget) caps
- a captain session of its own, which sees and acts on that workspace's lanes, todos and notes
- notes every worker in it gets ([memory](memory.md))
- its own away or quiet mode and mandate ([away and quiet](attention.md#away-and-quiet))

Future work: saved artifacts, run dirs under the workspace's root, and archiving, moving and removing a workspace.

## Getting started

Add a workspace per body of work, then move what the kernel already has into them:

```sh
ak workspace add work -dirs ~/src -account github.com=octocat_corp -scope "work repos"
ak workspace add oss -dirs ~/git -account github.com=octocat -scope "open source"
ak workspace adopt work
ak workspace adopt oss
```

`ak workspace adopt` homes every registered repo under the workspace's dirs in it. Their open lanes and queued submits move with them. No files move, so a running lane keeps its worktree. An older supervisor that predates workspaces refuses to adopt. Restart it with this `ak`, then adopt again.

Then start one captain session per workspace, each in its own terminal:

```sh
AK_WORKSPACE=work claude --agent agent-kernel:captain
AK_WORKSPACE=oss claude --agent agent-kernel:captain
```

Each session hears only about its own workspace's lanes. Its status line reads `ak: captain@work, 2 need you`. Starting a session in a directory under a workspace's dirs also ties it to that workspace, with no variable. `AK_WORKSPACE=work copilot` works the same way. A session with no workspace sees everything.

## Adding one

`add` creates a workspace, as above. `list` and `show` read workspaces back, and `set` changes one:

```sh
ak workspace list
ak workspace show work
ak workspace set oss -max-live 4 -model claude-opus-5-6
```

`add_workspace`, `list_workspaces` and `show_workspace` do the same from a captain session. A workspace has:

- **dirs**: the checkout dirs its repos live in, such as `~/src`. Dirs can't overlap, so a path is under at most one workspace. On `set`, `-dirs` replaces the list.
- **accounts**: the gh login for each host, as `HOST=LOGIN`. On `set`, `HOST=none` drops a host.
- **defaults**: worker and reviewer harness, model and reasoning effort. For each setting, the lane's own value wins, then its repo's, then the workspace's, then the supervisor's `AK_*` variables. Worker defaults apply at submit, so a change doesn't reach lanes already queued. Reviewer defaults apply at each review, so a change reaches the next review of every lane. `show_lane` marks a value taken from them `[workspace]`.
- **max live**: a cap on the workspace's live lanes, within the global `AK_MAX_LIVE`. 0 means no cap of its own. A lane over the cap waits, and `status` says `workspace NAME's cap reached (2/2 live)`. Other workspaces' lanes can still take the free slots.
- **attention budget caps**: `-max-open-prs N` caps its open PRs. `-max-wait D` (such as `24h`) caps how long its oldest open item may wait for you. Both start at 0, which means no cap. `add_workspace` takes them as `max_open_prs` and `max_wait`. At or over a cap, the kernel holds the workspace's new dev lanes and reports ([attention budget](attention.md#attention-budget)).
- **scope**: your sentence for what belongs in it.
- **root**: `$AK_HOME/workspaces/<name>`, the kernel's own storage for it.

## GitHub account

A repo homed in a workspace runs its GitHub work as the workspace's account for the host of the repo's origin. So with `-dirs ~/src -account github.com=octocat_corp`, a fresh `ak repo add -path ~/src/app` needs no `-account`. The order is:

1. the repo's own `account`
2. else its workspace's account for the origin's host
3. else gh's active account

It works the same way as a repo's own [account](repos.md#github-account). The token is read per call and passed only to that call, so `gh auth status` stays as it was. A worker's own gh calls go through the [gh shim](repos.md#workers-gh-calls). `ak repo list` and `ak show` say `from workspace work` when the account came from one. A submit that delivers by `pr` or `push`, or a report on a PR, is refused when the login is missing or can't push to the repo. The refusal names the `ak workspace set` that fixes it.

## Where repos go

`ak repo add -path DIR` homes the repo:

1. in the workspace `-workspace` names (`-workspace default` for `default`)
2. else in the named workspace it's already in
3. else in the workspace whose dirs hold its path
4. else in `default`

`ak repo add -origin URL -workspace work` clones into work's first dir, so `~/src/<name>`. A target that already exists is refused, and nothing in it is touched.

## Which workspace a captain session serves

A captain session serves at most one workspace. When a captain session starts, its captain MCP server binds it to:

1. the workspace `ak mcp-captain -workspace` or `AK_WORKSPACE` names (`default` leaves it unbound)
2. else the workspace the same harness session had before, so a resumed session keeps it
3. else the workspace whose dirs hold the session's directory
4. else none, and the session sees everything

`bind_workspace` switches a running session, or unbinds it with `default`. If another session holds the workspace, the switch is refused and the session keeps the binding it had. `whoami` says which workspace a session serves.

Only one live session serves a workspace. A second one that asks for it at start is refused, told who holds it and how to free it, and runs unbound. The binding is released once its holder's process exits, or after 10 minutes without a heartbeat. A bound server sends one every minute. The next session then binds with no manual step.

## What a bound session sees

A bound session reads only its own workspace's lanes. `list_lanes`, `needs_attention`, `wait_attention`, `catch_up` and `bearings` leave the others out, and `list_lanes` counts what it hid. Something that needs you in another workspace never wakes this session. The workspace's notes and memory budget show only in its sessions. Items that belong to no lane, such as a kernel event that kept failing, show in every workspace.

Each of those tools takes `workspace`: `all` reads every workspace, and a name reads that one. `show_lane` shows any lane. The CLI (`ak attention`, `ak bearings`, `ak catchup`) reads every workspace unless you pass `-workspace`. `catch_up` keeps a last-seen mark per workspace.

## What a bound session changes

A bound session acts only in its own workspace. The lane tools (`answer_question`, `steer_lane`, `retry_lane`, `cancel_lane`, `discard_lane`, `follow_lane` and the rest) refuse a lane in another workspace and say what to do instead:

```text
lane l1a2b3c is in workspace oss and this session is bound to work: ask in the oss captain session, or run `ak cancel l1a2b3c` from a terminal
```

The `ak` CLI is never refused, and neither is an unbound session.

Captain todos belong to the workspace of the session that added them, or `default`. A bound session lists only its own, and `done_todo` refuses another workspace's.

## Which workspace a lane is in

A submit or an adoption (`ak adopt`, `adopt_pr`) puts the new lane:

1. in the workspace `ak submit -workspace` (`submit_task`'s `workspace`) names
2. else in the workspace its repo is homed in
3. else in the workspace the submitting captain session serves
4. else in `default`

The kernel picks the workspace once, when the submit is queued. Review, judge and PR review lanes are in their parent lane's workspace. A lane's workspace doesn't change where its worktree or run dir is.

## Notes, modes and the dashboard

A workspace's notes sit between your notes and a repo's, for something like an account or a team rule that holds for every repo in it. Only its lanes' workers get them. Use `add_memory` with `workspace`, or `ak memory add -workspace work TEXT`. `default` has no workspace notes, since a note for all your work is a user note ([memory](memory.md)).

Each workspace has its own mode and mandate, so you can be away from `work` and present in `oss`. `set_mode` in a bound session sets only its workspace. `ak mode` sets every workspace, and `ak mode -workspace work` sets one ([away and quiet](attention.md#away-and-quiet)).

Once a named workspace exists, `ak dash` names each card's workspace and adds workspace chips to Decisions, Lanes and Summary. With a workspace's chip on, Decisions shows only that workspace's cards and lanes, and its header acts on that workspace alone:

- the mode control shows and sets its mode
- New task puts the new lane in it
- Message captain goes only to the session bound to it, or to an unbound one. If neither is connected, the message box says no captain is connected.

The All chip shows every workspace.
