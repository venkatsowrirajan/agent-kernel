# Repos

Register a repo once, then submit lanes to it by name. The registry lives in the `repos` table of `ak.db`. Each entry has a name, the checkout that lanes branch from, the `origin` remote, and these optional settings:

- **delivery**: how a dev lane hands back its work, one of `pr`, `push` or `local`. Once set, it is the default and the only one a dev lane may use. `any` stops enforcing one. A repo that an older ak saved with the removed `no-mistakes` delivery refuses dev lanes until you set a new one.
- **base**: the default base branch. Empty means origin's default branch. A lane can also start from a PR's head or another remote's branch ([submit](cli.md#submit)). Once set, `add_repo` cannot clear a base back to empty. To go back to origin's default, set that branch by name.
- **account**: the `gh` login the kernel's GitHub work for the repo runs as. `none` clears it. See [GitHub account](#github-account).
- **harness, model, effort**: worker defaults. A lane's own setting wins over the repo's, and the repo's wins over the workspace's and the environment's ([configuration](configuration.md#harness-and-model-selection)). An empty value clears one. In `add_repo`, effort is `reasoning_effort`.
- **workspace**: the [workspace](workspaces.md) the repo is homed in. Name one when you register, or `default` for the default workspace. If you name none, a checkout inside a workspace's dirs is homed in that workspace.
- **checks**: the check and review settings `repo_checks` and `ak checks` save ([checks and review](checks-and-review.md)). The judge block lives here too, but no tool sets it yet ([the judge](checks-and-review.md#the-judge)).
- **review_post**: what happens to a review the kernel drafts on a PR it follows only to review. `ask`, the default, holds each draft until you OK it. `auto` posts it on its own, except a draft with an `ask_user` finding. Set it with `repo_checks` or `ak checks -review-post` ([review-only follow](checks-and-review.md#review-only-follow)).
- **merge grant**: `off`, `shadow` or `on`, set only with `ak repo merge` and kept apart from the entry, so removing, renaming or re-adding the repo turns it off. The kernel does not merge PRs yet ([merge](cli.md#merge)).

A name starts with a letter or digit, then takes letters, digits, `.`, `_` and `-`, up to 64 characters. A name never has a slash, so a submit can tell it from a path. With no name given, the kernel makes one from the directory or the URL's last part, adding `-2`, `-3` and so on if it is taken.

## Adding, listing and removing

Give `add_repo` (`ak repo add`) a `path` or an `origin`, not both:

```sh
ak repo add -path ~/src/app
ak repo add -origin https://github.com/o/web.git
```

A `path` is your own checkout, and the kernel only branches worktrees from it. With an `origin` URL, the kernel makes and owns a clone. It goes in the first dir of the workspace you name, if that workspace has dirs, and otherwise at `$AK_HOME/repos/<name>`. Lanes fetch the base from origin before they branch, so a kernel clone does not go stale.

Register a path again to change its settings, or pass `-name` to rename the entry. Settings you leave out keep their values, and the checks stay. One exception: if you leave out the workspace and the repo is in the default one, it moves to a workspace whose dirs now hold its checkout.

`list_repos` (`ak repo list`) shows each repo, its settings, its lanes that are not closed, and submits not handled yet.

`remove_repo` (`ak repo remove NAME`) takes a repo and its settings out of the registry. It deletes a clone the kernel made. It never touches your own checkout. Removal is refused while a lane of the repo is not closed, or a submit for it is waiting. For a kernel clone it is also refused while the clone has uncommitted changes, other worktrees, or commits no remote has.

## Submitting by name

`submit_task` and `ak submit -repo` take a registered name as well as a path:

```sh
ak submit -repo app "fix the login timeout"
```

The repo's settings apply either way, by name or by a path inside the registered checkout. A submit with no base gets the repo's base. A dev lane with no delivery gets the repo's, and one that asks for another is refused. The supervisor applies both again when it picks up the submit, so a change you make to the repo while a submit waits still applies.

## GitHub account

Set `account` when gh's active account cannot reach the repo, for example when the active account is an Enterprise Managed User account and the repo is personal. Log the other account in first with `gh auth login` (gh keeps every login), then:

```sh
ak repo add -path ~/src/app -account octocat
```

For the repo's lanes, these run as that login:

- every `gh` call, such as opening, finding and following the PR
- every `git push`, `fetch` and `ls-remote` to the repo's https remote

The kernel reads the token with `gh auth token --user ACCOUNT` for each call. It hands the token only to that call's process, so your git and gh config stay as they are. The token never goes into `ak.db`, logs, events or attention text. An ssh remote uses your ssh key, so for git the account applies only to https remotes.

A submit that delivers by `pr` or `push` checks first that the login exists and can push to the repo. If not, the submit is refused, and the error says how to fix it. `list_repos` and `show_lane` name the account, never the token. An empty `account` means gh's active account, unless the repo's workspace sets an account for its host ([workspaces](workspaces.md#github-account)).

### Workers' gh calls

A worker's own `gh` calls run as the lane's account too. The supervisor writes a `gh` shim into the run dir and puts it first on the worker's PATH. Each call through the shim reads the token and passes it only to the real gh, so `gh api user` in the worktree answers with the account's login. The token is not in the worker's environment, the shim or the brief. If the login has no token, the call fails rather than running as gh's active account. A lane with no account gets no shim.

The shim does not make anything safer. A worker runs as you and can still run your gh with any login it holds.

## Renamed repos and accounts

Update the checkout's origin, then register it again with the current GitHub login:

```sh
git -C DIR remote set-url origin https://github.com/OWNER/REPO.git
ak repo add -path DIR -account NEW
```

Log in with `gh auth login` first if gh does not know `NEW` yet. Update a separate push URL too, if you set one.

The kernel checks the new name against GitHub, then the old name. If both names have the same repository id, the repo's memory notes move with it. If the new name does not resolve, nothing changes. Fix access and retry. If the old name returns 404 or 410, or the two names have different ids, the registration changes but the notes stay with the old name. A lane whose delivery already failed for good (a dead event) still needs a redrive ([internals](internals.md#events-and-the-supervisor)).
