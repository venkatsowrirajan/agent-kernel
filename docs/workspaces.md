# Workspaces

A workspace groups the repos of one body of work, such as one employer's repos and your open source ones. Every kernel has the `default` workspace, which holds every repo not homed in a named one. With no named workspace, the kernel behaves as it did before workspaces.

This page covers what ships today: workspace settings and where repos go. Lanes don't read a workspace yet. The rest of the plan is in [the design](design/workspaces.md).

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
- **defaults**: worker and reviewer harness, model and reasoning effort.
- **max live**: a cap on the workspace's live lanes, under `AK_MAX_LIVE`. 0 means no cap of its own.
- **scope**: your sentence for what belongs in it.
- **root**: `$AK_HOME/workspaces/<name>`, the kernel's own storage for it. It isn't one of your checkout dirs.

Lanes don't use accounts, defaults or max live yet. They're saved so later releases can apply them.

## Where repos go

`ak repo add -path DIR` (`add_repo` with `path`) homes the repo:

1. in the workspace `-workspace` names, or in `default` with `-workspace default`;
2. else in the named workspace it's already in;
3. else in the workspace whose dirs hold its path;
4. else in `default`.

`ak repo list` shows a `workspace:` line for a repo in a named workspace.

`ak repo add -origin URL -workspace mai` clones into mai's first dir, so `~/src/<name>`, and registers the clone as a kernel clone homed in mai. Without `-workspace`, or for a workspace with no dirs, the clone goes to `$AK_HOME/repos/<name>` as before. Since that target can be your own directory, a target that already exists is refused with its path, and nothing in it is touched. A clone that fails removes only what it created.

## Upgrading

Every repo, lane and note starts in `default`. Homing a repo changes nothing for this release's supervisor, which still runs every lane as default's. An `ak` from before this release refuses to lead `ak.db` once a repo is homed in a named workspace, and asks for a newer one.
