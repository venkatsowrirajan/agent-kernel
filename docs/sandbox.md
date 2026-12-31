# Sandboxing workers, checks and the reviewer

This is a design, not a feature. Only its groundwork, [phase 1](#plan), is built. Until the rest lands, [Safety](safety.md) holds: workers run as you, with every credential you have. Part of #10.

[Process containment](internals.md#process-containment) shipped separately. Each lane run and check gets its own user namespace and a process cap. That stops a runaway from loading the host. It hides no files, credentials or network, so it's no sandbox.

Names like `AK_SANDBOX` are proposed, not built.

IDs like L6 and R3 refer to [sandbox experiments](https://github.com/venkatsowrirajan/agent-kernel/blob/4dc177b7429aebdeccbb2139588e14e52a91139d/docs/sandbox-experiments.md). That page has the commands and results.

The short version:

- **Linux:** bubblewrap (`bwrap`), with no fallback. Where `bwrap` can't run, as on the test host (the container this design was tested on), lanes refuse to launch in any mode but `off`, and the error says to set `AK_SANDBOX=off`.
- **macOS:** Seatbelt through `/usr/bin/sandbox-exec`. Unverified, since there was no Mac to test on.
- **Windows** is out of scope. `ak` doesn't build for Windows (`internal/proc` uses `syscall.Kill`). WSL2 may work through the Linux path (untested).
- **Strict by default.** Once [phase 5](#plan) lands on your OS, lanes run in `workspace-write` with proxy-only network, unless you ask for less. If no backend works on a host, lanes refuse to launch. They never run unconfined by default.
- **No extra accounts.** The kernel pushes and opens PRs from outside the box. Workers would log in through a local proxy outside the box, so no token that can push ever enters it.
- **The whole agent goes in the box**, Claude Code included. Its file tools run in-process, so they can't be confined separately. [evener](https://github.com/prime-radiant-inc/evener/blob/main/docs/sandboxing.md) differs here: it keeps its model client outside and boxes only tools. That is why network "off" means "proxy only" here.

## Threat model

The sandbox stops a worker, its checks or the reviewer from doing damage outside the lane, whether by accident or through a prompt injection. That damage includes:

- reading credentials (SSH keys, the `gh` login, cloud and registry tokens, other lanes' logins)
- writing outside the lane's worktree, including other lanes' worktrees, `ak.db` and run dirs
- getting the kernel to run code outside the box, through git config, hooks, a planted submodule, `checks.pid` or the session server
- reaching credentials and services outside `$HOME`: workload identity tokens under `/var/run/secrets`, `$XDG_RUNTIME_DIR`, services on host loopback and cloud metadata endpoints
- the reviewer reading the first worker's session, which [known gaps](known-gaps.md) lists today

Out of scope: the worker sending code it can read to the model (that is the job), the worker using the model login, and bugs in the kernel, Claude Code or the OS sandbox. Other processes running as you, outside the box, are also out of scope.

## What has to stay reachable

The kernel pushes and opens the PR itself, and the brief tells workers not to, so a sandboxed worker needs no push access, `gh` login, SSH keys or SSH agent. It does need:

- **Its worktree**, read-write for a worker and read-only for the reviewer.
- **Enough git metadata to commit:** `objects/`, the `ak/` branches and their logs, and its own `worktrees/<lane>/` entry in the repo's common `.git`. Not `config`, `hooks/`, your branches or the pointer files ([git metadata](#git-metadata)).
- **Its run dir, read-only:** `launch.sh`, `prompt.md`, `mcp.json`, `settings.json` and the `env.pipe` FIFO. A read-only FIFO still delivers the login (L2).
- **The model API**, through the login proxy outside the box ([one login](#one-model-login-one-github-account)).
- **Kernel state** through `ak.sock` in its run dir, which the supervisor serves ([the broker](#the-akdb-broker)).
- **Its agent config dir**, read-write, for transcripts and settings ([agent login](#agent-login-and-config-dirs)).
- **Binaries, toolchains and caches.** `ak`, the agent binary, `/usr`, and the Go or Node install: read-only. Build caches: writable, but private to the run.

## What has to be hidden

- **Credentials in `$HOME`.** Typical ones are `~/.ssh`, `~/.config/gh` (and any second gh config dir), `~/.git-credentials`, `~/.npmrc`, `~/.kube` and the agent logins `~/.claude`, `~/.claude.json`, `~/.copilot` and `~/.gemini`. Others add `~/.aws`, `~/.config/gcloud`, `~/.netrc`, `~/.gnupg` and `~/.docker/config.json`. Toolchain dirs can hold them too, like `~/.cargo/credentials.toml` or npm's global `etc/npmrc`. No list catches them all, so `$HOME` is an [allowlist](#home-is-an-allowlist).
- **Credentials outside `$HOME`.** A cloud workload identity can leave a readable token file outside `$HOME`, like one under `/var/run/secrets`. The box starts from `--ro-bind / /` (the whole filesystem, read-only), so each such path is masked by name: `/var/run/secrets`, `/run/secrets`, `$XDG_RUNTIME_DIR` and whatever else the host keeps.
- **Sockets.** The tmux socket takes commands, and so do the hc socket, `SSH_AUTH_SOCK`, `/run/user/<uid>`, and the docker, podman, containerd and dbus sockets. A worker that reaches one can run anything outside the box (L6). Your own tmux server or hc core counts too, when the [board](internals.md#the-board) is on. The profile masks the sockets actually configured.
- **All of `$AK_HOME`** except the lane's worktree and run dir: `ak.db` and the repo settings in it, the logs, and other lanes' worktrees and run dirs. A readable `ak.db` would undo most of the box, and a writable one would let a worker approve its own work. A writable `checks.pid` would let it pick a process group for the supervisor to kill.
- **Other processes.** The supervisor and session server hold your login in their environment. Without a PID namespace, `/proc/<pid>/environ` reads straight past any mount mask, and `kill` reaches the supervisor (L4, L5).
- **Other lanes' transcripts and session state**, like `~/.claude/projects/`.
- **Every environment variable not on an allowlist.** Today `launch.sh` unsets the pass list, the parent session's variables, tmux and hc variables, and git's repo variables. Anything else in the session server's environment reaches the worker. `GH_TOKEN` and `SSH_AUTH_SOCK` are examples. A sandboxed launch starts empty. It adds back the pass list, minus its login and cloud variables: `ANTHROPIC_*`, `CLAUDE_CODE_OAUTH_TOKEN`, `CLAUDE_CODE_USE_*`, `AWS_*` and the Google ones. Then it adds the lane's login. That is the proxy's address and key, or only the env-var login you picked.

## `$HOME` is an allowlist

The box hides all of `$HOME`. It grants back, read-only, what a lane needs (captain's call, 2026-11-30). A denylist misses things like a second gh config dir. The cost is setup. A toolchain under `$HOME` doesn't work in the box until it's granted. Three proposals make that easier. None is built:

1. **Default grants** for common toolchain paths when they exist: `~/.local/bin`, `~/go`, `~/.cargo/bin`, `~/.cargo/registry`, `~/.cargo/git`, `~/.rustup`, `~/.nvm`, `~/.pyenv`, and a filtered copy of `~/.gitconfig` with only safe keys like `user.name`.
2. **Name the missing path.** When a launch or check fails naming a hidden path under `$HOME`, the lane's status names the setting that grants it, say `AK_SANDBOX_READ=~/.sdkman`.
3. **A setup probe** (say `ak sandbox probe`) that lists what `PATH`, the repo's checks and the agent's launcher resolve to under `$HOME`.

No default grant, hint or probe ever covers a credential path above. Where a granted dir holds one, like npm's global config under `~/.nvm`, the box masks it inside the grant.

## One model login, one GitHub account

One model login, one GitHub account and one set of SSH keys are enough. Every lane shares them, quota included.

- **GitHub and SSH stay outside the box.** The kernel delivers from the supervisor, so no lane needs a GitHub login.
- **The login stays outside the box** (decided). The supervisor would run a local login proxy outside the box. A login proxy launcher works that way today ([worker login](worker-login.md#launchers)). The box gets the proxy's address and key, not the login. This matters most for Copilot. Its login is a GitHub token (#192). A token that can push, inside the box, would let a worker push past the checks and the review, so the proxy forwards only the model API's endpoints.
- **Env-var login is the fallback.** An API key or `CLAUDE_CODE_OAUTH_TOKEN` comes in through the FIFO, as today. The worker can read it there, so this fits only a login that can't push.

## Modes

One setting, say `AK_SANDBOX`, picks the mode:

- **`off`**: today's behavior. Once [phase 5](#plan) lands on your OS, you have to ask for it.
- **`read-only`**: nothing writable except the lane's agent config dir, a private `/tmp` and private caches. The reviewer always runs this way when sandboxing is on, since the kernel runs checks itself and the reviewer reports through MCP.
- **`workspace-write`**: the worktree and the git metadata a commit needs are writable. Everything else is read-only or hidden. The default once phase 5 lands.

A second setting, say `AK_SANDBOX_NET`, picks `proxy` (the default) or `on` ([network](#network)). A network setting per lane kind gives [report lanes](#report-lanes) their own posture (captain's call, 2026-12-05). Until phase 4 brings proxy-only network, the network setting defaults to `on`, so a lane that asks for a mode isn't refused over a network the kernel can't build yet.

Checks run in the lane's box, in `workspace-write`. They get the box's environment, not the supervisor's. They are code the worker wrote, so they get the worker's limits. With a PID namespace, killing the box also kills a daemon the checks started with `setsid`.

## Failing closed

Any mode but `off`, the default included, either runs fully or the lane doesn't launch. No silent downgrade.

- **Probe the real thing.** At start, the supervisor runs the backend with a trivial command: `bwrap <profile> -- /bin/true`. Sysctls aren't enough. The test host allows user namespaces, yet `bwrap` fails there with `Failed to make / slave: Permission denied`.
- **Refuse and say why.** If the probe fails, no lane launches, and `check_setup`, `ak doctor` and `needs_attention` show the error and that `AK_SANDBOX=off` runs lanes unconfined.
- **Fail at launch too.** If `bwrap` can't set up a namespace or mount, it exits before it execs the agent, and the lane fails with `sandbox: <why>`. A `--resume` relaunch follows the same rule.
- **No fallback backend.** On Linux it's `bwrap` only (captain's call, 2026-11-30). A Landlock fallback with a seccomp filter worked on the test host (L1 to L10). It was still rejected. It can't do proxy-only network. It leaves file existence and other processes' command lines visible, prompts included (L10). And it needs a second, loopback broker for `ak.db`.
- **The network fails closed.** If proxy-only can't be set up, the lane doesn't launch. It never falls back to network on.
- **The test host** can't run bwrap. Whoever builds the container image turns on what bwrap needs (unprivileged user namespaces and mount propagation), and until then lanes there run with `AK_SANDBOX=off` (captain's call, 2026-12-05).

## Network

Proxy-only is the default. Network on is the opt-in (captain's call, 2026-11-30). The model client runs inside the box, so "off" can't mean off.

1. **Proxy only.** The box gets its own network namespace. It reaches only two proxies outside the box: the login proxy for the model API, and a per-lane egress proxy for the registries the repo lists ([dependencies](#dependencies)). Under the env-var login fallback, there is no login proxy, and the egress proxy also allows the model API's host. A network namespace also cuts off host loopback (L7) and the host's abstract Unix sockets (R4).
2. **On.** Filesystem limits are the only guarantee. The worker can send anything it can read to anyone, and it reaches host loopback services, cloud metadata endpoints and abstract sockets. Landlock's `LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET` (ABI 6, Linux 6.12) can close the last one where the kernel has it.

Landlock's TCP rules filter by port, not host, so they don't help here. Unix sockets with a path ignore network namespaces: `tmux ls` still worked under `unshare -n` (L6). Hiding those is a job for the filesystem masks.

### Dependencies

Go, npm and pip fetch during builds and tests, so checks and the worker's builds go through the egress proxy with a per-repo list of registry hosts (captain's call, 2026-11-30):

- The list lives in the repo registry, where the worker can't edit it, and is empty by default.
- An unlisted host fails with an error naming it, taken from the proxy's refusal record, not from check output the worker writes. Nothing offers a one-step way to list it.
- Each listed registry is still a way out (the Go module proxy fetches any public path it's asked for), so keep the list short.
- A repo can opt out to network on with an explicit setting, unset by default. `AK_SANDBOX_NET=proxy` wins over it.

### Report lanes

Report lanes research as well as read code, so they get a public-web posture on the egress proxy instead (captain's call, 2026-12-05). The public internet is allowed. Loopback, private ranges, link-local and metadata addresses are refused. Dev lanes stay proxy-only. A report on a PR reads the PR from files the kernel writes into the run dir, not with `gh`.

## Agent login and config dirs

Claude Code keeps its state in `~/.claude.json` and `~/.claude/`. It writes there constantly. Each sandboxed lane gets its own config dir, say `$AK_HOME/agents/<lane>`. Only that lane can write it. For Claude Code, `launch.sh` sets `CLAUDE_CONFIG_DIR` to that dir after it reads the FIFO.

- **Trust and the API key answer.** `Trust` writes into the lane's own `.claude.json`, and only the `customApiKeyResponses` key the login check needs ([worker login](worker-login.md#when-a-worker-cant-log-in)) is copied in.
- **Stored logins don't carry over.** A login kept only in `~/.claude` or the macOS Keychain isn't copied in. Use the proxy or an env-var login.
- **Login checks run in the box.** Otherwise `claude auth status` and the login probe would pass for a lane that can't log in inside.
- **Cloud logins.** Bedrock and Vertex files and variables stay out by default. That means `~/.aws` and gcloud's files. You opt in one path at a time, read-only. That may stop a login that refreshes its files (unverified).
- **Resume and review.** A per-lane dir keeps the transcript for `--resume`. The reviewer's dir has no copy of the worker's transcript. That closes the [known gap](known-gaps.md) where the reviewer can read the worker's session.
- **Launchers.** The supervisor starts the login proxy outside the box. It checks the proxy is up before each launch. A proxy a launcher started inside would die with the box (unverified).
- **Other agents.** Each adapter declares its config paths, trust store, config dir variable and login variables in `Profile` (`internal/adapter/adapter.go`). The box takes them from there. Copilot's variable is `COPILOT_HOME`. Its login can also come from `gh`'s config ([worker login](worker-login.md#copilot-cli-workers)). agy (Antigravity CLI) is a gap: no variable is known to move its config dir, so a per-lane dir needs another way.

Claude Code's own sandbox covers only Bash and its children. Its file tools, MCP servers and hooks run outside it. It is off by default. It also falls back to unsandboxed, unless told not to. It is a bonus, not a replacement.

## The captain's session

The box is for lanes, never the captain. The captain's ak MCP server starts the supervisor. That supervisor would inherit the captain's box, and it needs `gh` and SSH to deliver, so boxing the captain breaks delivery. Turning on Copilot CLI's local sandbox there breaks it too. Captain mode limits the captain with its tool list instead ([captain mode](setup.md#captain-mode-and-the-sessionstart-hook)).

## Git metadata

The kernel runs `git` on a worktree after the worker has had it (`status`, `fetch`, `reset --hard`, `clean`, `push`, `worktree add`). A worker could make those calls run its code outside the box, or point them at another repo, in seven ways:

- **The common `.git`:** `core.fsmonitor`, `core.hooksPath`, `core.sshCommand` or a hook in `config` or `hooks/`, or a submodule's `modules/<name>/config`.
- **The pointer files:** the worktree's `.git` file, or `worktrees/<lane>/commondir` or `gitdir`, pointed at a repo the worker made.
- **`worktrees/<lane>/config.worktree`**, which git reads once `extensions.worktreeConfig` is on (R7).
- **A planted submodule** committed inside the worktree. `status`, `diff` and `fetch` recurse into it and run its config, and `push` does too under your `submodule.recurse` (R3, R9, R13). Nothing outside the worktree changes, so no filesystem rule stops this one.
- **Hooks in the worktree**, through a relative `core.hooksPath` like husky's `.husky/_` (R12).
- **Hooks defined in config** (`hook.<name>.command`), which `core.hooksPath` doesn't cover and which run a relative path from the worktree (R15).
- **Your filter and merge drivers**, which run with the worktree as their working directory on files the worker picks through `.gitattributes` (R20).

The kernel already guards against most of these, under every backend and in `off` mode (#120, #188 and later PRs):

- Every kernel `git` call turns off fsmonitor, hooks (both kinds), submodule recursion and auto maintenance (`safeFlags`, `internal/devlane/git.go`). On git 2.54, which runs config hooks but has no `hook.<event>.enabled`, the kernel lists the hook names and turns each off through `GIT_CONFIG_COUNT`.
- The same listing overrides your filters and merge drivers to pass content through, except git-lfs's own filter, kept only when its values are exactly what `git lfs install` writes (R21). The judge's diff passes `--no-ext-diff` and `--no-textconv`.
- Kernel `git` calls drop relative and empty `PATH` entries, so a `git-lfs` the worker committed doesn't run. All LFS downloads and uploads run in your checkout, and lane worktrees pin `lfs.url` to a dead endpoint, so a worker's `.lfsconfig` can't send a request or your credentials anywhere (R22).
- `Dirty` passes `--ignore-submodules=dirty`, since a committed `.gitmodules` can override a `-c` setting (R9).
- Before each `git` call in a lane worktree, the kernel checks that the `.git` file, `gitdir` and `commondir` point where they should and `config.worktree` sets only sparse-checkout keys (`Worktree.check`, `internal/devlane/worktree.go`).

Three gaps stay open. `core.sshCommand` and similar keys in the common `.git`'s `config` aren't covered. They wait for the bwrap binds below. A worker that changes a pointer right after the check still wins that race. And `gh` reads the pointers unchecked.

Under bwrap the box binds the common `.git` read-only, then binds back writable only `objects/`, `refs/heads/ak/`, `logs/refs/heads/ak/` and `worktrees/<lane>/`, with the pointer files read-only again. Three problems remain:

- **Narrow ref grants break some git commands.** In a Landlock box with the same grants, commits landed, but `git stash`, `git branch` outside `ak/`, `git config` and remote-tracking updates in `git fetch` failed (R14, R17). The worker brief should say so. Per-directory grants don't work with the reftable backend.
- **`pack-refs` outside the box removes `refs/heads/ak/`**, and git's auto maintenance runs it in ordinary use. A running box then can't commit (R14, R16). The kernel would have to spot that, recreate the directory and relaunch the lane.
- **Shared objects.** Git doesn't check a loose object's hash on read, so a worker with writable `objects/` can swap the content behind a blob on `main` (R5), or delete objects you haven't pushed. A shared ref store lets it move other lanes' `ak/` branches, though their delivery re-verifies any head before it ships.

A repo per lane that borrows the main object store read-only (`git clone --shared`) fixes all three: the box writes only its own objects and refs, and the kernel fetches the lane's branch back, which checks what it receives (R8).

## The ak.db broker

This part is built. `ak mcp`, `ak hook` and `ak worker` run inside the worker's process tree. They used to open `ak.db` themselves, guarded only by `AK_TOKEN`. Now the supervisor serves each run on a Unix socket, `ak.sock` in the run dir (`internal/worker/broker.go`). Those commands are thin relays. A socket answers only its own run's token. The supervisor does the writes, with the code the commands used to run. Each tick keeps a socket for every run that hasn't ended, so a restarted supervisor serves the runs it inherited. A socket path too long for a socket address goes through a symlink in a short temp dir.

While the supervisor is down, as during a restart:

- `ak worker` and `ak mcp` tool calls retry for 30 seconds, then fail with "can't reach the supervisor ... try again in a minute". `ak mcp` won't start if it can't learn whether its run is a reviewer, so a reviewer never gets a worker's tools.
- A busy or activity hook tries once and drops the report, since Claude Code waits on hooks after every tool call. The next one corrects it.
- An idle or fatal hook (`Stop`, `StopFailure`) waits 30 seconds, within its 45-second hook timeout. A dropped idle report leaves the run busy until it reads `busy-stale` 30 minutes later.
- No hook reports a run's end, so a hook can't drop a `complete` or `fail`.
- When a run ends, the supervisor closes its socket and leaves an `ended` mark, so a late call gets the stale-token error at once.

`launch.sh` still exports `AK_HOME`, so with the sandbox `off` a worker can still open `ak.db`. The kernel's own worker-side commands no longer do, so a box can mask all of `$AK_HOME`. `TestWorkerSideOpensNoDB` (`cmd/ak/main_test.go`) checks that.

## Per OS

### Linux: bubblewrap

The profile for a `workspace-write` lane, in the order bwrap applies it:

```
bwrap --unshare-user --unshare-pid --unshare-ipc --unshare-uts --unshare-cgroup-try
      --disable-userns --die-with-parent
      --unshare-net                                    # proxy-only, the default. Left out for network on
      --ro-bind / / --dev /dev --proc /proc --tmpfs /tmp --tmpfs /run/user/$UID
      --tmpfs /run/secrets                             # and every other secret dir outside $HOME that exists
      --tmpfs $HOME                                    # then grant back, read-only:
      --ro-bind $RUN/gitconfig $HOME/.gitconfig        # a filtered copy, then each toolchain under $HOME
      --tmpfs $AK_HOME
      --bind    $AK_HOME/worktrees/$LANE  $AK_HOME/worktrees/$LANE   # --ro-bind for the reviewer
      --ro-bind $RUN $RUN
      --bind    $AK_HOME/agents/$LANE     $AK_HOME/agents/$LANE
      --ro-bind $COMMON $COMMON                        # then bind back what a commit needs:
      --bind    $COMMON/objects $COMMON/objects
      --bind    $COMMON/refs/heads/ak $COMMON/refs/heads/ak
      --bind    $COMMON/logs/refs/heads/ak $COMMON/logs/refs/heads/ak
      --bind    $COMMON/worktrees/$LANE $COMMON/worktrees/$LANE
      --ro-bind $COMMON/worktrees/$LANE/commondir ...  --ro-bind .../gitdir ...  --ro-bind .../config.worktree ...
      --ro-bind $AK_HOME/worktrees/$LANE/.git $AK_HOME/worktrees/$LANE/.git
      --ro-bind /dev/null /run/docker.sock ...         # each daemon socket that exists
      --clearenv --setenv PATH ... --setenv HOME $HOME --setenv CLAUDE_CONFIG_DIR $AK_HOME/agents/$LANE
      --chdir $AK_HOME/worktrees/$LANE
      -- bash $RUN/launch.sh
```

`$RUN` is the run dir and `$COMMON` the repo's common `.git`. bwrap can't bind a path that doesn't exist, so the kernel creates `refs/heads/ak/`, `logs/refs/heads/ak/` and an empty `config.worktree` first. Things to get right:

- **A private `/proc` in a new PID namespace.** Today the prompt is a command-line argument, so any process that reads `/proc/<pid>/cmdline` sees every worker's prompt (L10).
- **Masks only for paths that exist**, outside `$HOME` and for daemon sockets.
- **Caches.** bwrap 0.11 and later can overlay a shared cache privately (`--overlay-src`, `--tmp-overlay`). Otherwise each run gets its own `GOCACHE` and so on, and `TMPDIR` must be writable.
- **The terminal.** `--new-session` stops `TIOCSTI` injection but may break resizing. Kernels from 6.2 block it with `dev.tty.legacy_tiocsti=0`, so require that or test under `--new-session`.
- **Stopping the lane.** `--die-with-parent` and the PID namespace take everything inside down. Whether SIGHUP reaches Claude Code in time to save its session needs a live test.

None of this ran here. `bwrap` can't mount on the test host (N1, N2, N4, N5). The profile comes from the bwrap manual and evener's design.

### macOS: Seatbelt (unverified)

`ak` builds and runs on macOS. It has no process containment there, since that needs Linux user namespaces.

The backend would be `/usr/bin/sandbox-exec` with a generated profile. Call it by full path, so `PATH` can't swap it. Apple marks it deprecated. The design uses it anyway.

The profile would allow by default, then deny three things. It denies `file-write*`, except in the worktree, git dirs, config dir and a private temp dir. It denies `file-read*` under `$HOME`, except granted paths. And it denies outbound connections to Unix sockets outside granted paths. Paths must be canonical: `/tmp` is `/private/tmp`.

There are no namespaces on macOS. The profile's `signal` and `process-info*` rules must block `kill` and reads of other processes' environments instead, and those rules need testing. The Keychain can be blocked, since the login proxy runs outside the box.

## Plan

Each phase ships on its own and leaves `off` working as today. Until phase 5, `off` stays the default.

1. **Groundwork, no sandbox.** Done: the [git metadata](#git-metadata) guards, the [`ak.db` broker](#the-akdb-broker), and `Adapter.Profile` for each harness's config dirs and login variables.
2. **Linux bwrap, network on.**
    - Add `AK_SANDBOX` with the three modes. The reviewer always runs `read-only`.
    - Add the login proxy. It forwards only the model API, and a test proves it refuses the rest.
    - Run checks in the box.
    - Start launches with an empty environment. A test proves a worker sees no `AWS_*` or Google variable, unless you opted in.
    - Add per-lane config dirs and the fail-closed probe.
    - Add the `$HOME` allowlist and its helpers, masks outside `$HOME`, the filtered `.gitconfig` and the narrow `.git` binds.
    - Use a repo per lane. If not, write up shared `objects/` as a residual risk, plus recovery from `pack-refs`.
    - Add unit tests for the profile builder, and live tests that skip when the probe fails.
    - Update [Safety](safety.md) and [known gaps](known-gaps.md).
3. **macOS Seatbelt.** Needs a Mac to build and test on.
4. **Proxy-only network.** Each box gets its own network namespace and bridges only to the login proxy and the per-lane egress proxy, with the registry allowlist and the per-repo opt-out ([dependencies](#dependencies)).
5. **Strict by default.** On each OS, once its backend and proxy-only network are in, an unset `AK_SANDBOX` means `workspace-write` with proxy-only network. Where no backend works, lanes refuse until you set `AK_SANDBOX=off`.

Every open question is decided. The captain's calls are marked above, where they apply.
