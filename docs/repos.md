# Repos and workspaces

Register a repo once, then submit lanes to it by name. A workspace groups repos that belong together, such as your work repos or your open source ones. A repo in a workspace is homed there, and a repo homed in no named workspace sits in the `default` workspace. If you never add a named workspace, skip from [Workspaces](#workspaces) to [Renamed repos and accounts](#renamed-repos-and-accounts).

## Registering repos

### Adding, listing and removing

`add_repo` (`ak repo add`) takes `path` or `origin`, not both:

```sh
ak repo add -path ~/src/app
ak repo add -origin https://github.com/o/web.git
```

- `path` is your own checkout. The kernel only branches worktrees from it.
- `origin` has the kernel make and own a clone. It goes in the first dir of the workspace you name, if that workspace has dirs, and otherwise in `$AK_HOME/repos/<name>`. Lanes fetch the base from origin before they branch, so the clone doesn't go stale.

Register a path again to change its settings, or pass `-name` to rename the entry. Settings you leave out keep their values, and the checks stay. One exception: if you leave out the workspace and the repo is in `default`, it moves to a workspace whose dirs now hold its checkout ([where repos go](#where-repos-go)).

`list_repos` (`ak repo list`) shows each repo, its settings, its open lanes and its waiting submits.

`remove_repo` (`ak repo remove NAME`) takes the repo out of the registry and deletes a clone the kernel made. It never touches your own checkout. Removal is refused while one of the repo's lanes is open or a submit for it waits. For a kernel clone, it is also refused while the clone has uncommitted changes, other worktrees, or commits no remote has.

A name starts with a letter or digit, then takes letters, digits, `.`, `_` and `-`, up to 64 characters. It never has a slash, so a submit can tell a name from a path. With no name given, the kernel takes one from the directory or the URL and adds `-2`, `-3` and so on if that name is taken. The registry is the `repos` table in `ak.db`.

### Submitting by name

`submit_task` and `ak submit -repo app "fix the login timeout"` take a registered name or a path inside the checkout. The repo's settings apply either way. A submit with no base gets the repo's base. A dev lane with no delivery gets the repo's, and one that asks for another delivery is refused. The supervisor applies both again when it picks up the submit, so a change to the repo while the submit waits still counts.

## Delivery and repo settings

| Setting | Meaning |
|---|---|
| **delivery** | How a dev lane hands back its work: `pr`, `push` or `local`. Once set, it is the default and the only one allowed. `any` stops enforcing one. A repo saved with the removed `no-mistakes` delivery refuses dev lanes until you set a new one. |
| **base** | The default base branch. Empty means origin's default. A lane can also start from a PR's head or another remote's branch ([submit](cli.md#submit)). Once set, it can't go back to empty: set origin's default branch by name instead. |
| **account** | The `gh` login for the repo's GitHub work. `none` clears it. See [GitHub account](#github-account). |
| **harness, model, effort** | Worker defaults. An empty value clears one. In `add_repo`, effort is `reasoning_effort`. |
| **workspace** | The workspace the repo is homed in, or `default`. |
| **checks** | Check and review settings, saved by `repo_checks` and `ak checks` ([checks and review](checks-and-review.md)). The judge block lives here too, but no tool sets it yet ([the judge](checks-and-review.md#the-judge)). |
| **review_post** | `ask` (default) holds each review draft on a review-only PR for your OK. `auto` posts it ([review-only follow](checks-and-review.md#review-only-follow)). |
| **merge grant** | `off`, `shadow` or `on`, set only with `ak repo merge`. Removing, renaming or re-adding the repo turns it off. The kernel doesn't merge PRs yet ([merge](cli.md#merge)). |

## GitHub account

Set `account` when gh's active account can't reach the repo, for example when the active account is an Enterprise Managed User account and the repo is personal. Log the other account in with `gh auth login` (gh keeps every login), then run `ak repo add -path ~/src/app -account octocat`. A workspace can set the account for all its repos instead. The kernel uses the first of these that is set:

1. the repo's `account`
2. its workspace's account for the origin's host
3. gh's active account

For the repo's lanes, every `gh` call runs as that login, and so does every `git push`, `fetch` and `ls-remote` to the repo's https remote. An ssh remote uses your ssh key. The kernel reads the token with `gh auth token --user ACCOUNT` for each call and hands it only to that call's process, so your git and gh config stay as they are. The token never goes into `ak.db`, logs, events or attention text.

A dev lane that delivers by `pr` or `push`, or a report on a PR, is refused when the login is missing or can't push to the repo. The error says how to fix it, such as the `ak workspace set` to run. `list_repos` and `show_lane` name the account, never the token, and add `from workspace work` when the account came from a workspace.

### Workers' gh calls

A worker's own `gh` calls run as the lane's account too. The supervisor writes a `gh` shim into the run dir and puts it first on the worker's PATH. The shim reads the token for each call and passes it only to the real gh, so `gh api user` answers with the account's login. The token isn't in the worker's environment, the shim or the brief. If the login has no token, the call fails rather than falling back to gh's active account. A lane with no account gets no shim.

The shim doesn't make anything safer. A worker runs as you and can still run gh with any login you hold.

## Workspaces

A named workspace gives its repos and lanes:

- a GitHub account, so `gh` runs as the right login without `gh auth switch`
- worker and reviewer defaults, and [caps](#caps)
- a captain session of its own
- notes every worker in it gets ([memory](memory.md))
- its own away or quiet mode ([away and quiet](attention.md#away-and-quiet))

### Getting started

Add a workspace, then move what the kernel already has into it:

```sh
ak workspace add work -dirs ~/src -account github.com=octocat_corp -scope "work repos"
ak workspace adopt work
```

`ak workspace adopt work` homes every registered repo under work's dirs in it. Their open lanes and queued submits move with them. No files move, so a running lane keeps its worktree. A supervisor older than workspaces refuses to adopt: restart it with this `ak`, then adopt again.

Then start one captain session per workspace, as in `AK_WORKSPACE=work claude --agent agent-kernel:captain` (`AK_WORKSPACE=work copilot` works too). It hears only about its own workspace's lanes, and its status line reads `ak: captain@work, 2 need you`. A session started under a workspace's dirs binds to it with no variable. A session with no workspace sees everything.

### Listing and changing a workspace

`ak workspace list` and `ak workspace show work` read workspaces back. `ak workspace set work -max-live 4 -model claude-opus-5-6` changes one. From a captain session, use `add_workspace`, `list_workspaces` and `show_workspace`. A workspace has:

- **dirs**: the checkout dirs its repos live in, such as `~/src`. Dirs can't overlap. On `set`, `-dirs` replaces the list.
- **accounts**: the gh login for each host, as `HOST=LOGIN`. On `set`, `HOST=none` drops a host.
- **defaults**: worker and reviewer harness, model and effort ([defaults and precedence](#defaults-and-precedence)).
- **caps**: see [caps](#caps).
- **scope**: your sentence for what belongs in it.
- **root**: `$AK_HOME/workspaces/<name>`, the kernel's own storage for it.

### Where repos go

`ak repo add -path DIR` homes the repo:

1. in the workspace `-workspace` names (`-workspace default` for `default`)
2. else in the named workspace it's already in
3. else in the workspace whose dirs hold its path
4. else in `default`

`ak repo add -origin URL -workspace work` clones into work's first dir, so `~/src/<name>`. A target that already exists is refused, and nothing in it is touched.

## Defaults and precedence

For harness, model and effort, the first value set wins: the lane's, then its repo's, then its workspace's, then the supervisor's `AK_*` variables ([configuration](configuration.md#harness-and-model-selection)). Worker defaults apply at submit, so a change doesn't reach lanes already queued. Reviewer defaults apply at each review, so a change reaches the next review of every lane. `show_lane` marks a value taken from the workspace `[workspace]`.

## Caps

Each cap is 0, meaning no cap, until you set it:

- `-max-live` (`max_live`) caps the workspace's live lanes, within the global `AK_MAX_LIVE`. A lane over the cap waits, and `status` says `workspace NAME's cap reached (2/2 live)`. Other workspaces' lanes can still take the free slots.
- `-max-open-prs N` (`max_open_prs`) caps its open PRs.
- `-max-wait D` (`max_wait`, such as `24h`) caps how long its oldest open item may wait for you.

At or over either of the last two, the kernel holds the workspace's new dev lanes and reports ([attention budget](attention.md#attention-budget)).

## Captain sessions

### Which workspace a captain session serves

A captain session serves at most one workspace. At start, it binds to:

1. the workspace `ak mcp-captain -workspace` or `AK_WORKSPACE` names (`default` leaves it unbound)
2. else the workspace the same harness session had before, so a resumed session keeps it
3. else the workspace whose dirs hold the session's directory
4. else none, and the session sees everything

`bind_workspace` switches a running session, or unbinds it with `default`. If another session holds the workspace, the switch is refused and the session keeps its binding. `whoami` says which workspace a session serves.

Only one live session serves a workspace. A second one is refused, told who holds it and how to free it, and runs unbound. The binding is released when its holder exits, or after 10 minutes without a heartbeat. A bound session sends one every minute.

### What a bound session sees

A bound session reads only its own workspace's lanes. `list_lanes`, `needs_attention`, `wait_attention`, `catch_up` and `bearings` leave the others out, and `list_lanes` counts what it hid. Something that needs you in another workspace never wakes it. The workspace's notes and memory budget show only in its sessions. Items that belong to no lane show in every workspace.

Each of those tools takes `workspace`, set to `all` or a workspace name. `show_lane` shows any lane. CLI reads such as `ak attention` cover every workspace unless you pass `-workspace`. `catch_up` keeps a last-seen mark per workspace.

### What a bound session changes

A bound session acts only in its own workspace. The lane tools (`answer_question`, `steer_lane`, `retry_lane`, `cancel_lane`, `discard_lane`, `follow_lane` and the rest) refuse a lane in another workspace and say to ask in that workspace's captain session or run the `ak` command from a terminal. The `ak` CLI is never refused, and neither is an unbound session.

Captain todos belong to the workspace of the session that added them, or `default`. A bound session lists only its own todos, and `done_todo` refuses another workspace's.

### Which workspace a lane is in

A submit or an adoption (`ak adopt`, `adopt_pr`) puts the new lane:

1. in the workspace `ak submit -workspace` (`submit_task`'s `workspace`) names
2. else in the workspace its repo is homed in
3. else in the workspace the submitting captain session serves
4. else in `default`

The kernel picks it once, when the submit is queued. Review, judge and PR review lanes take their parent lane's workspace. A lane's workspace never moves its worktree or run dir.

## Notes, modes and the dashboard

A workspace's notes sit between your notes and a repo's. Only its lanes' workers get them. Use `add_memory` with `workspace`, or `ak memory add -workspace work TEXT`. `default` has no workspace notes, since a note for all your work is a user note ([memory](memory.md)).

Each workspace has its own mode and mandate, so you can be away from one and present in another. `set_mode` in a bound session sets only its workspace. `ak mode` sets every workspace, and `ak mode -workspace work` sets one ([away and quiet](attention.md#away-and-quiet)).

Once a named workspace exists, `ak dash` names each card's workspace and adds workspace chips to Decisions, Lanes and Summary ([dashboard](dashboard.md)). With a workspace's chip on, Decisions shows only that workspace's cards, and its header acts on that workspace alone:

- the mode control shows and sets its mode
- New task puts the new lane in it
- Message captain goes only to the session bound to it, or to an unbound one. If neither is connected, the message box says no captain is connected.

The All chip shows every workspace.

## Renamed repos and accounts

Update the checkout's origin (and a separate push URL, if you set one), log in with `gh auth login` if gh doesn't know the new login, then register it again:

```sh
git -C DIR remote set-url origin https://github.com/OWNER/REPO.git
ak repo add -path DIR -account NEW
```

The kernel checks the new name against GitHub, then the old name. If both names have the same repository id, the repo's memory notes move with it. If the new name doesn't resolve, nothing changes: fix access and retry. If the old name returns 404 or 410, or the two names have different ids, the registration changes but the notes stay with the old name. A lane whose delivery already failed for good (a dead event) still needs a redrive ([internals](internals.md#events-and-the-supervisor)).
