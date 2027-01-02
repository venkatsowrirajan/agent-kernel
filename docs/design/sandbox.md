# Sandbox design

A design, not a feature. Tracked in [#10](https://github.com/venkatsowrirajan/agent-kernel/issues/10).
Until it lands, [safety](../safety.md) holds: workers, checks and the reviewer run as you.
Proposed settings: `AK_SANDBOX` picks the mode and `AK_SANDBOX_NET` picks the network. Neither is in code.

## Built today

Only groundwork:

- [Git guards](../internals.md#git-guards-in-lane-worktrees): planted config cannot run worker code in kernel `git` calls.
- [The ak.sock broker](../internals.md#the-aksock-broker): worker-side commands stay out of `ak.db`.
- `Adapter.Profile` (`internal/adapter/adapter.go`): each harness's config dirs and login variables.
- [Process containment](../internals.md#process-containment): Linux task cap only. It hides nothing.
- Egress and login proxies (`internal/egress`): standalone allowlist proxy with SSRF guards and credential-injecting login reverse proxy, not yet wired into live worker launches.
- Per-repo `egress_allow` config (`ak checks -egress-allow`, `repo_checks`): stored and validated in the repo registry, not yet enforced at launch.

## What it must stop

Damage outside the lane:

- Reading credentials in or outside `$HOME`: SSH, `gh`, cloud tokens, other lanes' logins.
- Writing outside the worktree: other lanes, `ak.db`, run dirs, `checks.pid`.
- Making the kernel run code outside the box, via git config, hooks, submodules or command sockets.
- Reaching host loopback, cloud metadata and runtime or daemon sockets.
- The reviewer reading the first worker's session.

Out of scope: code sent to the model, use of the model login, kernel, harness or OS sandbox bugs, and other processes running as you.

## What stays reachable

- Worktree: read-write for a worker, read-only for the reviewer.
- Git metadata a commit needs, not `config`, `hooks/` or your branches.
- Run dir read-only, kernel state through `ak.sock`, own agent config dir read-write.
- Binaries and toolchains read-only. Caches writable but private to the run.
- Model API through a login proxy outside the box.

Kernel pushes and PRs happen outside the box.
No lane needs a push token, `gh` login, SSH keys or an SSH agent.

## Design choices

- **Linux:** bubblewrap (`bwrap`), no fallback. **macOS:** Seatbelt via `/usr/bin/sandbox-exec`, unverified and deprecated by Apple.
- **Windows:** out of scope, `ak` does not build there. WSL2 may work via Linux, untested.
- **Whole agent in the box.** Harness file tools run in-process and cannot be boxed alone.
- **Captain never boxed.** Its supervisor needs `gh` and SSH to deliver. Tools are limited instead ([setup](../setup.md#captain-mode-and-the-sessionstart-hook)).
- **`$HOME` and environment are allowlists.** Hide all, grant back only what a lane needs. A denylist misses credential paths.
- **Mask secrets and sockets by name**, including paths outside `$HOME` and configured tmux, hc and daemon sockets.
- **Hide all of `$AK_HOME`** except the worktree, run dir and agent config dir.
- **Login stays outside.** The proxy forwards only model API endpoints. That matters for Copilot, whose login can push ([launchers](../setup.md#launchers)).
- **Env-var login is the fallback.** The worker can read it, so only for a login that cannot push.
- **Per-lane config dirs.** Stored logins don't carry over, so login checks run in the box. agy has no known config-dir variable.
- **Setup help:** default toolchain grants, errors that name the missing path, and a setup probe. Never for a credential path.

## Modes and network

| Mode | Writable | Who |
| --- | --- | --- |
| `off` | Everything, as today | Today's behavior. After [phase 5](#plan), only when you ask for it |
| `read-only` | Agent config, private `/tmp` and caches | Reviewer, when sandboxing is on |
| `workspace-write` | Worktree and commit metadata | Worker and checks. Proposed default |

The proposed network default is proxy-only:

1. The box reaches only two proxies: a login proxy for the model API and an egress proxy for registry hosts the repo lists.
2. The registry list is empty by default, and the worker cannot edit it.
3. Report lanes also reach the public web through the egress proxy, but not loopback, private, link-local or metadata addresses.

Network on is an opt-in. It keeps only the filesystem limits, so host loopback and cloud metadata stay reachable.

## Failing closed and open risks

- Any mode but `off` runs fully or does not launch. No silent downgrade.
- Probe the real backend before launch: a host can allow user namespaces and still fail to run `bwrap`.
- Failed probe, launch or proxy setup refuses the lane and says why, naming `off` as the unconfined escape.
- Landlock fallback was tested and rejected: no proxy-only network, other processes stay visible.
- With writable shared objects, a worker could swap the content behind a blob on `main`, since git doesn't check a loose object's hash on read.
- `git pack-refs` outside the box removes `refs/heads/ak/`, so a running box can't commit.
- Granting only `ak/` refs breaks `git stash` and work on other branches.
- A repo per lane that borrows objects read-only fixes these. The kernel then fetches the branch back and checks it.
- Still open: `core.sshCommand` in the repo's shared `config`, a worktree pointer file changed right after the kernel checks it, and `gh` reading those pointer files unchecked.

## Plan

1. **Groundwork.** Done: git guards, broker, `Adapter.Profile`.
2. **Linux bwrap, network on.** Modes, login proxy, checks in box, empty environment, per-lane config, probe, `$HOME` allowlist.
3. **macOS Seatbelt.** Needs a Mac.
4. **Proxy-only network.** Login and egress proxies, registry allowlist, per-repo opt-out.
5. **Strict by default.** On an OS with a working backend and proxy network, an unset mode means `workspace-write` with proxy-only network. With no backend, lanes refuse to launch until you choose `off`.
