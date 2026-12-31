# Repos

The kernel keeps a registry of the repos its lanes run on, in the `repos` table of `ak.db`. Each entry has a name, the checkout lanes branch from, the `origin` remote, and these optional settings:

- **delivery**: the only delivery the repo's dev lanes may use, and their default. `pr`, `push` or `local`, and `any` stops enforcing one. A repo an older ak saved with `no-mistakes`, a delivery since removed, refuses dev lanes until you set one of these.
- **base**: the default base branch. Empty means origin's default branch. A lane can also start from a PR's head or another remote's branch ([submit](cli.md#submit)).
- **account**: the `gh` login the kernel's GitHub work for the repo runs as. See [GitHub account](#github-account).
- **harness, model, effort**: the repo's defaults for its lanes' workers, over the environment ([configuration](configuration.md#harness-and-model-selection)).
- **workspace**: the [workspace](workspaces.md) the repo is homed in. A repo under a workspace's dirs is homed there when it's registered.
- **checks**: the check, review and judge settings `repo_checks` and `ak checks` save ([checks and review](checks-and-review.md)).
- **review_post**: what happens to a review the kernel drafts on a PR it follows only to review. `ask`, the default, holds each draft until you OK it. `auto` posts it on its own, except a draft with an `ask_user` finding. Set it with `repo_checks` or `ak checks -review-post` ([review-only follow](checks-and-review.md#review-only-follow)).

A name is letters, digits, `.`, `_` and `-`, and never has a slash, so it can't be mistaken for a path.

## Adding, listing and removing

`add_repo` (`ak repo add`) takes either a `path` to your own checkout, which the kernel only branches worktrees from, or an `origin` URL, which the kernel clones into `$AK_HOME/repos/<name>` (or into a workspace's first dir) and owns. Lanes fetch origin before they branch, so the clone doesn't go stale. The name defaults to the directory or the URL's last part. Calling `add_repo` again with a registered path changes its settings and keeps its checks.

`list_repos` (`ak repo list`) shows each repo with its settings and its lanes that aren't closed.

`remove_repo` (`ak repo remove NAME`) takes a repo and its checks out of the registry. It deletes a clone the kernel made and never touches your own checkout. It's refused while any of the repo's lanes isn't closed, or a submit for it is waiting. For a kernel clone it's also refused while the clone has uncommitted changes, other worktrees, or commits no remote has.

## Submitting by name

`submit_task` and `ak submit -repo` take a registered name as well as a path. A submit gets the repo's base when it gives none. When delivery is set, a dev lane that gives none gets it, and one that asks for another is refused. The supervisor applies these again when it takes the submit.

## GitHub account

Set `account` when gh's active account can't reach the repo, for example an Enterprise Managed User account and a personal repo. Log the other account in first with `gh auth login` (gh keeps every login), then:

```
ak repo add -path ~/src/app -account octocat
```

For the repo's lanes, every `gh` call (opening, finding and following the PR) and every `git push`, `fetch` and `ls-remote` to the repo's https remote runs as that login. The kernel reads the token with `gh auth token --user ACCOUNT` for each call and hands it only to that call's process, so your git and gh config stay as they are. The token never goes into `ak.db`, logs, events or attention text. An ssh remote uses your ssh key, so for git the account applies only to https remotes.

A submit that delivers by `pr` or `push` checks first that the login exists and can push to the repo, and is refused with the fix if not. `list_repos` and `show_lane` name the account, never the token. An empty `account` means gh's active account, unless the repo's workspace sets an account for its host ([workspaces](workspaces.md#github-account)).

### Workers' gh calls

A worker's own `gh` calls run as the lane's account too. The supervisor writes a `gh` shim into the run dir and puts it first on the worker's PATH. Each call through the shim reads the token and passes it only to the real gh, so `gh api user` in the worktree answers with the account's login. The token isn't in the worker's environment, the shim or the brief. If the login has no token, the call fails rather than run as gh's active account. A lane with no account gets no shim.

The shim doesn't make anything safer. A worker runs as you and can still run your gh with any login it holds.

## Renamed repos and accounts

Update the checkout's origin and register it again with the current GitHub login:

```sh
git -C DIR remote set-url origin https://github.com/OWNER/REPO.git
ak repo add -path DIR -account NEW
```

Log in with `gh auth login` first if gh doesn't know `NEW` yet, and update a separate push URL too if you set one. The kernel checks the new name, then the old name against GitHub's repository id, and when they match it moves the repo's notes to the new key. If the new name doesn't resolve, nothing changes, so you can fix access and retry. If the old name returns 404 or 410, the registration changes but the notes stay where they are. A delivery already marked dead still needs redriving.
