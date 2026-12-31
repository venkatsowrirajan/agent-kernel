# Repos and workspaces

Register a repo once, submit lanes by name. Workspaces group repos, such as work or open source. Unhomed repos sit in `default`. No named workspace: only repo sections apply.

## Add a repo

### Adding, listing and removing

`add_repo` (`ak repo add`) takes `path` or `origin`, not both:

```sh
ak repo add -path ~/src/app
ak repo add -origin https://github.com/o/web.git
```

- `path`: your checkout, branched from only.
- `origin`: kernel-owned clone, in the named workspace's first dir if any, else `$AK_HOME/repos/<name>`. Lanes fetch first.

Re-register to change settings, or pass `-name` to rename. Omitted settings and checks persist. A `default` repo with no workspace named moves to one whose dirs now hold it ([where repos go](#where-repos-go)).

`list_repos` (`ak repo list`): repos, settings, open lanes, unhandled submits. `remove_repo` (`ak repo remove NAME`) drops the entry, deletes a kernel clone, never your checkout. Refused while a lane is open, a submit waits, or the clone has uncommitted changes, other worktrees, or unpushed commits.

Names: letter/digit first, then letters, digits, `.`, `_`, `-`, max 64, no slash. Unnamed: derived from directory/URL, `-2`, `-3` if taken. Registry: `repos` in `ak.db`.

### Submitting by name

`submit_task` and `ak submit -repo app "fix the login timeout"` take name or path. Settings apply either way. Missing base or delivery comes from the repo. Another delivery is refused. Both reapply at pickup, so edits while waiting count.

## Delivery and repo settings

| Setting | Meaning |
|---|---|
| **delivery** | `pr`, `push`, `local`. Once set, default and only one allowed. `any` stops enforcing. Saved `no-mistakes` refuses dev lanes until replaced. |
| **base** | Default branch. Empty means origin's default. PR heads, other remotes work ([submit](cli.md#submit)). Once set, cannot clear. |
| **account** | `gh` login, `none` clears. Below. |
| **harness, model, effort** | Worker defaults. Empty clears. `add_repo`: `reasoning_effort`. |
| **workspace** | Home, or `default`. |
| **checks** | Via `repo_checks`, `ak checks`. Judge block included, unset by any tool ([checks](checks-and-review.md#the-judge)). |
| **review_post** | `ask` (default) or `auto` ([review-only follow](checks-and-review.md#review-only-follow)). |
| **merge grant** | `off`, `shadow`, `on`, only via `ak repo merge`. Remove, rename, re-add resets it. No merging yet ([merge](cli.md#merge)). |

## GitHub account

Set `account` when gh's active account cannot reach the repo, such as Enterprise Managed User versus personal. `gh auth login`, then `ak repo add -path ~/src/app -account octocat`. Workspaces can set it instead. Order:

1. the repo's `account`
2. its workspace's account for the origin's host
3. gh's active account

It covers every `gh` call and `git push`, `fetch`, `ls-remote` to the https remote. SSH uses your key. Tokens come from `gh auth token --user ACCOUNT` per call, go only to that process, never enter `ak.db`, logs, events or attention. Config stays unchanged.

`pr` and `push` submits check the login can push, else refuse with the fix. Listings name the account, never the token, adding `from workspace work` when applicable.

### Workers' gh calls

Workers use it through a shim first on PATH in the run dir, passing the token only to real gh. `gh api user` returns the account. No token in environment, shim or brief. Missing token fails, no fallback. No account, no shim. No added safety: workers run as you.

## Workspaces

Named workspaces give repos an account (no `gh auth switch`), defaults, caps, a captain, notes ([memory](memory.md)), away mode ([away and quiet](attention.md#away-and-quiet)).

### Getting started

```sh
ak workspace add work -dirs ~/src -account github.com=octocat_corp -scope work
ak workspace adopt work
```

`adopt` homes repos under its dirs. Open lanes and queued submits move. No files move. Pre-workspaces supervisors refuse. Restart with this `ak`, retry.

One captain each: `AK_WORKSPACE=work claude --agent agent-kernel:captain`, hearing only its lanes (`ak: captain@work, 2 need you`). Starting under its dirs binds automatically. Copilot too. Unbound sees everything.

### Adding one

`ak workspace list`, `show work`, `set oss -max-live 4 -model claude-opus-5-6`. Captain tools: `add_workspace`, `list_workspaces`, `show_workspace`.

- **dirs**: such as `~/src`. No overlaps. `set -dirs` replaces.
- **accounts**: `HOST=LOGIN`. `set` with `HOST=none` drops one.
- **defaults**: harness, model, effort, worker and reviewer.
- **caps**: [below](#caps). **scope**: what belongs. **root**: `$AK_HOME/workspaces/<name>`.

### Where repos go

`ak repo add -path DIR` homes it in:

1. `-workspace` if named (`default` allowed)
2. else its current named workspace
3. else the workspace holding its path
4. else `default`

`-origin URL -workspace work` clones into its first dir. Existing targets refused untouched.

## Defaults and precedence

Harness, model, effort: lane, repo, workspace, supervisor `AK_*` ([configuration](configuration.md#harness-and-model-selection)). Account order above. Worker defaults apply at submit, reviewer defaults per review. `show_lane` marks workspace values `[workspace]`.

## Caps

Caps start at 0 (none):

- `-max-live`: live lanes, within `AK_MAX_LIVE`. Excess waits. `status`: `workspace NAME's cap reached (2/2 live)`. Others can use free slots.
- `-max-open-prs N` (`max_open_prs`): open PRs.
- `-max-wait D` (`max_wait`, such as `24h`): oldest waiting item.

At attention caps, new dev lanes hold and report ([attention budget](attention.md#attention-budget)).

## Captain sessions

### Which workspace a captain session serves

Sessions bind at start to:

1. `ak mcp-captain -workspace` or `AK_WORKSPACE` (`default`: unbound)
2. else its previous workspace (resumes keep it)
3. else the workspace holding its directory
4. else none, seeing everything.

`bind_workspace` switches or unbinds (`default`). Held workspaces refuse. `whoami` reports binding. One live session each: a second is refused with holder and fix, runs unbound. Bindings release on exit, or 10 minutes without heartbeat (sent every minute).

### What a bound session sees

Only its lanes. `list_lanes`, `needs_attention`, `wait_attention`, `catch_up`, `bearings` omit others. `list_lanes` counts hidden. Others never wake it. Notes and memory budget show only there. Lane-less items show everywhere.

Tools take `workspace`: `all`/name. `show_lane` shows any. CLI reads cover all unless `-workspace`. `catch_up` marks last-seen per workspace.

### What a bound session changes

Only its workspace. Lane tools (`answer_question`, `steer_lane`, `retry_lane`, `cancel_lane`, `discard_lane`, `follow_lane`, rest) refuse other lanes, naming the fix: that session, or CLI. CLI and unbound sessions are never refused. Todos belong to the adder's workspace or `default`. `done_todo` refuses others'.

### Which workspace a lane is in

Submits and adoptions (`ak adopt`, `adopt_pr`) pick at queue time:

1. `ak submit -workspace` (`submit_task`: `workspace`)
2. else repo's home
3. else submitter's workspace
4. else `default`

Review, judge, PR review lanes inherit the parent's. Worktrees and run dirs never move.

## Notes, modes and the dashboard

Workspace notes sit between user and repo notes, for its workers only: `add_memory` with `workspace`, or `ak memory add -workspace work TEXT`. `default` has none ([memory](memory.md)).

Mode and mandate are per workspace: bound `set_mode` one, `ak mode` all, `-workspace work` one ([away and quiet](attention.md#away-and-quiet)).

`ak dash` labels cards, adds chips to Decisions, Lanes, Summary ([dashboard](dashboard.md)). Chips filter Decisions. Header mode, New task, Message captain act on that workspace. Message captain needs its bound or an unbound session, and says if neither connects.

## Renamed repos and accounts

Update origin/push URL, log in, re-register:

```sh
git -C DIR remote set-url origin https://github.com/OWNER/REPO.git
ak repo add -path DIR -account NEW
```

- New name checked on GitHub, then the old.
- Same repository id: memory notes move.
- Unresolved new name: no change. Fix access, retry.
- Old name 404/410, or ids differ: registration changes, notes stay.
- Dead deliveries still need redrive ([internals](internals.md#events-and-the-supervisor)).
