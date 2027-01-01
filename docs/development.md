# Development

How to build and test the kernel, write tests, and work on the docs site.

- [Build and test](#build-and-test)
- [Running the tests in a lane](#running-the-tests-in-a-lane)
- [Slow and optional tests](#slow-and-optional-tests)
- [Writing tests](#writing-tests)
- [Captain tools and package layout](#captain-tools-and-package-layout)
- [Trying real Claude Code](#trying-real-claude-code)
- [Docs site](#docs-site)

## Build and test

### Run the suite

`go test ./...` runs offline.
It drives the real `ak` binary over real tmux and Herdr Core (hc). Workers and GitHub are fakes: `demo/fake-claude`, `demo/fake-copilot`, `demo/fake-gh`.

It also runs a lane with a skills pack, and kills and restarts the push-and-PR step before and after each git and gh call.
It covers the store, lane table, supervisor, every captain tool, memory rules and dashboard.

For a quick demo, run `go test ./cmd/ak -run '^TestEndToEndTmux$'`.
`-run EndToEnd` runs all five end-to-end tests.

### CI

CI runs on every PR and on pushes to main:

- Linux: gofmt, vet, full suite, plus vet for darwin/amd64.
- macOS: build and vet every package. Tests only packages that don't assume `/proc`, process containment or Chrome on `PATH`.

Run the Linux checks before you open a PR:

```sh
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test ./... # offline, fake claude and gh over real tmux
gofmt -l .                  # should print nothing
```

#### Race runs

The race run is slow, so CI runs it only on pushes to main:

```sh
CGO_ENABLED=1 go test -race -timeout 40m ./... # needs cgo and a C compiler
```

So a PR's new tests get no race run before they merge.
Run new tests yourself with `CGO_ENABLED=1 go test -race -count=10 -run ...`.
The `ak` binaries the `cmd/ak` tests build get `-race` too. Their stderr ends up in tmux panes no test reads, so their race reports go to files that fail the run.

The `Race repeat` workflow also runs the supervisor, captain, Claude adapter and `cmd/ak` tests under `-race -count=5` daily, to catch timing flakes.

#### Skipped tests

CI pipes `go test -json` through `scripts/testskips`, listing every skipped test.
It fails on a skip not in `.github/expected-skips` (or `.github/expected-skips-darwin` on macOS).
A test that skips in CI goes in the matching file too.

## Running the tests in a lane

A lane's worker gets `TMPDIR` and `GOTMPDIR` set to a private dir.
The kernel removes it when the run ends ([run tmp dirs](configuration.md#housekeeping)).

Run tests in a fresh dir under it, so `t.TempDir` and `go build` leave nothing in your home or `/tmp`.
Clear the worker's own `AK_*` variables and the parent session's Claude and Copilot variables too, since tests read them:

```sh
D=$(mktemp -d)   # under the run's tmp dir
env $(env | grep -oE '^(AK_|ANTHROPIC_|CLAUDE|COPILOT_)[A-Z_]*' | sed 's/^/-u /') \
  TMPDIR=$D GOTMPDIR=$D CGO_ENABLED=0 go test ./...
```

For slow packages, load flakes and race runs, see [Temp dirs, timeouts and flakes](#temp-dirs-timeouts-and-flakes).

### Cleaning up

Leave `$D` for the kernel to remove.
Claude Code's guard blocks `rm` on a path built from a shell variable, even with permissions skipped, so `rm -rf "$D/x"` stalls an unattended worker.
If something must go, use its literal path.

### Keys and tools on PATH

Keep `ANTHROPIC_API_KEY` unset for mutant and fault-injection runs too.
If `TestSendEnv` in `internal/adapter/term` fails, its message includes the inherited key.
A real key would land in logs and reports.

In a worker session, `gofmt` may not be on `PATH`. Call `"$(go env GOROOT)/bin/gofmt"`.
`rg` is a shell function there, not a binary, so a bash script uses `grep`.

## Slow and optional tests

### Chaos and load

- `TestChaosSupervisorKill` SIGKILLs `ak supervise` at random points and restarts it.
- `TestLoadLanes` runs many lanes under a `-max-live` cap. The captain answers, steers, pauses and cancels them.
- Both check every lane ended where it should, with one push and one PR per delivered lane, and nothing stuck, duplicated or left over.

`go test ./...` runs short versions.
`scripts/soak [COUNT]` runs the long ones under `-race` (`AK_SOAK=1`), and the Soak workflow runs it nightly.

A failure logs its seed and how to replay it with `AK_CHAOS_SEED` or `AK_LOAD_SEED`.
The seed fixes the schedule, not the timing, so a replay isn't exact.

### Recorded GitHub responses

The forge poller's and `FindPR`'s gh calls run against recorded responses in `internal/devlane/testdata/gh`.
A replay `gh` applies their real `--jq` filters with `jq -rc`. They skip without `jq`, except in CI.

The `-r` matters, because `gh api --jq` prints a bare string result unquoted.
So a filter that yields a string, like `.current_user_can_bypass`, can't go through `jsonValues` in `internal/devlane`.
Wrap it in an object (`{can: .x}`).

This repo's `main` is protected only by a ruleset, so `GET branches/main` reads `protected: true` with `protection.enabled: false` (see `internal/devlane/testdata/gh/agent-kernel/branch.json`).
The classic read returns 404 "Branch not protected" and `demo/fake-gh` answers `protected: false`.
Test branch-protection reads against the recorded shape.

[`testdata/gh/README.md`](https://github.com/venkatsowrirajan/agent-kernel/blob/main/internal/devlane/testdata/gh/README.md) says how to record more.

### Herdr Core

The hc backend is tested against a fake `hc`.
`TestHcLive` and `TestEndToEndHc` need a real core and skip unless `AK_HC_LIVE_SESSION` and `AK_HC_LIVE_SOCKET` name one.
Use a throwaway core with its own XDG dirs, never one you work in.

### Known bugs

Each `TestKnown*` test pins an open product bug.
They skip unless `AK_KNOWN_BUGS=1`, and with it set they fail until their bug is fixed.

## Writing tests

### Homes and supervisors

A test that runs `ak` or a supervisor gets its own home from `testenv.NewHome`: a fresh `AK_HOME` under `t.TempDir()` with its own `ak.db`, never `~/.agent-kernel`.

Call `Home.CheckDB` on the DB path a command or `Config` ends up with, to prove it stayed in that home.
Start `ak supervise` through `Home.Supervise`.

`Home.Supervise` stops and reaps the supervisor, kills its process group in `t.Cleanup`, and logs its output on failure.
Older tests build homes by hand.

The fleet harness in `cmd/ak/fleet_test.go` starts its own supervisors, because it retries starts and tracks exits itself.

Wait until the supervisor is ready, not only until it holds the leader lock.
The lock comes before the store exists, so an early leader or meta read fails with "no such table".
`Home.Supervise` returns once it has printed its supervising line and `ak.db` names it leader.

### Git env in tests

Each package whose tests run git calls `testenv.ScrubGit` in `TestMain`.
It drops `GIT_DIR`, git's other repo-local variables, and config passed through `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_n`, `GIT_CONFIG_VALUE_n` or `GIT_CONFIG_PARAMETERS`.

A hook or agent harness that sets them can't change what the tests' git does.
A new package that runs git should do the same.

### Temp dirs, timeouts and flakes

#### Temp dirs and sockets

`t.TempDir` makes its dirs under `GOTMPDIR` when that's set. It only falls back to `TMPDIR`.
So a test that steers `TMPDIR` sets both, as `internal/testenv/home_test.go` does.

Give `go test` a clean absolute dir with no `..` either way.
`TestPinRelativeRepoPath` in `internal/skills` and `TestProcResources` in `internal/supervisor` compare against the uncleaned `t.TempDir` path.

A Unix socket path holds about 104 bytes, so a long `TMPDIR` (such as Copilot CLI's) breaks tests that make sockets under it.
Packages whose `TestMain` calls `testenv.WithTmux` put their tmux sockets under `/tmp` when `TMPDIR` is long. Other sockets don't move.

For example, `internal/captain` tests like `TestLoginReachesCaptain` and `TestCaptainStaleAnswerRefused` fail at a `TMPDIR` of about 110 bytes.
The stub worker can't bind `.../d/ak.sock` ("bind: invalid argument").

So `MakeRunTmp` in `internal/housekeep/runtmp.go` puts each run's `TMPDIR` in an `ak-run-*` dir under the user cache dir (`~/.cache`), or `/tmp` when that path is too long.
It never goes in the kernel home. `testenv.NewHome` refuses a test home there.

Clean up only inside your own run's dir.
Never clean `/tmp`, `~/.akt.*` or `~/.agent-kernel` as a whole.

#### Slow packages

Run the slow packages in the background in parallel.
On a loaded host, run them alone and give them room.

| Package | Full run | Timeout |
| --- | --- | --- |
| `internal/supervisor` | about 11 minutes | `-timeout 35m`, or `-timeout 45m` on a loaded host |
| `internal/devlane` | about 11 minutes | `-timeout 35m`, or `-timeout 45m` on a loaded host |
| `cmd/ak` | about 5.5 minutes | `-timeout 35m` |
| `internal/captain` | not measured | `-timeout 30m` on a loaded host |

Under `-race`, `internal/devlane` takes over 10 minutes even on an idle host.
Pass `-timeout 40m` as CI does, or `-skip Crash`.
A package that exits with -1 and no FAIL or panic was killed. Rerun it.

#### Flakes under load

These tests have flaked under load. They are examples from past runs: new flakes won't be listed, and fixed ones may stay until pruned.

`TestDeliverRestartMidDelivery`, `TestCheckLogin`, `TestReviewTools`, `TestShowLaneJudge`, `TestConcurrentWorktreesMovedOrigin`, `TestDiscardStopsCleanupOriginRead`, `TestLoadLanes`, `TestMainTopKilled`, `TestDashAnswerNews`, `TestBindLostWhileStale`, `TestNotifyCommand` and `TestKillKeepsItsBudget`.

If a test fails in a way that looks like load, listed or not, rerun it alone with `-run '^Name$' -count=5`. Go after a bug only if it still fails.

#### Known flake signatures

Signatures from past runs, to tell a known flake from a new bug. A matching name with a different signature is a new failure.

- `TestMainTopKilled` fails nearly every run under heavy load (80 busy loops, 15-CPU quota) with "still alive: [pid ... "git" ...]".
  Its SIGKILLed git processes still show in `/proc` when the sweep gives up, even with a 3.3s step.
- `TestDashAnswerNews` in `internal/captain` fails when its first wait returns before the second lane's attention row exists.
- `TestBindLostWhileStale` in `internal/captain` fails on `TempDir` cleanup with "directory not empty", and also with "lapsed session not bound again".
- `TestNotifyCommand` in `internal/supervisor` trips its 1.5s wall-clock bound (`attention_test.go:146`).
- `TestKillKeepsItsBudget` in `internal/proc` fails with "Kill took 771ms, want about 400ms".
- `TestDeadlineLeavesNoRefLock` in `internal/devlane` fails now and then with "cannot lock ref ... File exists", on the fetch after the deadline. Its cause isn't known.
- `TestHcFake` in `internal/session` failed once in a full check, 2.5s in, with "Has must match only this kernel's exact session".
  `Has` reads false if the core misses its 1s dial, the fake's `ls` fails, or the fake reaps the terminal's `sleep 60` as dead. The log doesn't say which.
  It passed 100 runs alone under heavy load.

#### Killed test binaries

A full check's `internal/devlane` test binary can die partway with "signal: terminated". At times `internal/captain` and `internal/supervisor` die with it. The signal reaches only those binaries, and `go` and the other packages run on to the end. Its sender isn't known, so rerun the check.

To find when a check was killed, list the runs it hit with `rg -l "signal: terminated" ~/.agent-kernel/runs/*/*/checks.log`. Then compare those `checks.log` mtimes with the "running checks" lines in the supervisor's log under `~/.agent-kernel/`.

#### Reproducers

Two reproducers help:

- `TestHalfAddedWorktree` reproduces the worktree `commondir` race behind `TestConcurrentWorktreesMovedOrigin` every time.
- A `time.Sleep` before the `recordFingerprint` call in `Open` (`internal/supervisor/supervisor.go`) reproduces another race.
  A test sees the supervisor after it takes the lock but before it writes its fingerprint.

#### Sizing work in a container

In a cgroup v2 container, size work from the cgroup (`cpu.max`, `memory.max`).
`/proc/loadavg`, `/sys/devices/system/cpu/online` and `MemAvailable` show the whole host.

`memory.current` can sit near the limit because of active file cache.
Count file pages less shmem as reclaimable, or read `memory.pressure`.
Go takes `GOMAXPROCS` from `cpu.max` only when `go.mod` says `go 1.25` or later.

A plain `ulimit -u` counts the uid's processes host-wide.
Test a low `RLIMIT_NPROC` in a user namespace: `unshare -U --map-current-user bash -c "ulimit -u N && ..."`.

### macOS

Shell code that runs on macOS must work in bash 3.2, whose `.` and `source` read a FIFO or `<(...)` as empty. That is why launch scripts read the env pipe with `term.EnvLine`, which uses `cat` and `eval`.

On macOS, `os.UserCacheDir` is `$HOME/Library/Caches`, whatever `XDG_CACHE_HOME` says.
Only root can `mknod` a socket (see `makeSocket` in `internal/worker/spool_test.go`).

### Fakes, shims and fixtures

- **Git shims.** Never find real git through an env var or a `PATH` lookup made after another shim went on `PATH`. A second shim would call itself and fork without end.
  Resolve git once at package load (`var realGit, realGitErr = exec.LookPath("git")` in `internal/devlane/prep_test.go`) and bake it into the script.
  Start the script with `[ "$REAL_GIT" -ef "$0" ] && exit 97` (see `cutShortGit`).
- **Time zone.** Never assign `time.Local` in a test, since that races every ticker reading it. Call `testenv.UTC()` in `TestMain` before `m.Run`.
- **Workspace ids.** `bindKit` in `internal/captain/bind_test.go` adds the workspaces `work` and `oss` from a Go map, so their ids change from run to run. Look them up by name.
- **Copilot and gh fakes.** A `cmd/ak` test starting a real supervisor sets `AK_COPILOT` to `demo/fake-copilot`, as `newDemo` does.
  Without it, Copilot unpacks into the test's `HOME` and `t.TempDir` cleanup fails with "directory not empty".
  `demo/fake-gh` hands out `https://example.invalid/pull/N` PR URLs.
  The kernel can't parse them unless `FAKE_GH_REPO=owner/repo` is set. `newFleet` sets `ak-test/fleet`.
- **Real ak binaries.** `cmd/ak` tests build a real `ak` with `buildAK` in `cmd/ak/e2e_test.go` (`TestEnsure`, launcher and restart tests).
  They run `main()` without the test binary's `TestMain`, so nothing set under `AK_TEST_MAIN` reaches them, including `hookWait` from `AK_TEST_HOOK_WAIT`.
  They see only the env the test hands them.
  `newLaunchEnv` in `cmd/ak/launcher_test.go` sets `AK_DASH_ADDR` itself, because `ak ensure` starts a real dash.
- **PR lanes.** A pr lane stays `following`, not `done`, until its PR merges or closes. A test waits for the state that matches.

### The store

- **Schema generations.** Two PRs can bump `store.SchemaGen` to the same number. Git merges `const SchemaGen` cleanly. Only `schemaHashes` in `internal/store/readonly_test.go` conflicts.
  Keep main's hash for that generation, then bump to the next with the merged schema's hash. `TestSchemaGenHash` checks it.
- **Run spans.** A run row is inserted with `started_at` 0 in phase launching, and a launch that fails keeps it at 0.
  `endRun` and `runLost` in `internal/supervisor/runs.go` set only `ended_at`.
  Any query over run spans must filter `started_at != 0`.
  `internal/store/metrics.go` and the memory clock in `internal/memory/clock.go` do this.
- **Pruning.** No store table uses `AUTOINCREMENT`. Each prune in `internal/store/prune.go` keeps its table's `MAX(id)` row, or the next insert reuses the id.
  A reused timer id makes its `timer:<id>` event a dedup no-op in `Store.FireDueTimers`, so it never fires.
  A reused event or outbox id rebinds rows pointing at it.
- **Removed workspaces.** Names are unique only among non-removed workspaces. Removed ones stay as tombstones.
  `store.ListWorkspaces` and `Snapshot.Workspaces` list them by id, older first.
  A name-to-id lookup must skip `Status == "removed"`, as `Snapshot.In` does.

### Dashboard browser tests

The dash's browser tests drive headless Chrome through `browse` in `internal/dash/browser_test.go`. It can open any tab.

`chrome()` takes Chrome from `AK_TEST_CHROME`, else from `PATH`. With neither, the tests fail on GitHub Actions and skip anywhere else, silently unless you pass `-v`. So export `AK_TEST_CHROME` when Chrome isn't on `PATH`, and list each new browser test in `.github/expected-skips`.

`AK_DASH_SHOTS=<dir> go test ./internal/dash -run TestScreenshots` writes the screenshots for a PR.

#### Visibility and refetches

- **Visibility.** A closed `<details>` child still has a nonzero rect. Check `el.checkVisibility()`, not size.
  Decisions folds Tidy-up, Running now, Message captain and New task in closed `<details>`. Open one first, like `reveal()` in `internal/dash/browser_act_test.go`.
- **Refetches.** `demoServer` refuses writes. `decisionsVisit` takes edit funcs for its snapshot, and its `"bump"` step moves the generation so the page refetches and swaps.
  To change what the refetch brings (say, a `<details open>` card staying open), patch `DOMParser.prototype.parseFromString` before `step("bump")`.
  Or serve a real `ak.db` as `modeVisit` does. Its bump refreshes the snapshot first.

#### Ad hoc pages and Chrome flags

- **An ad hoc page.** Serve a `dash.Server` from a throwaway test on `New`'s `127.0.0.1` port.
  Add a handler that sets the read cookie (`srv.CookieName()`) before it calls `ServeHTTP`.
  For a scripts-off view, curl the page, strip `dash.js`, point the CSS at the server and screenshot the file.
- **Chrome flags.** `--enable-logging=stderr --v=0 --dump-dom` prints console errors. Grep the output for `CONSOLE`.
  `--virtual-time-budget=4000` gives the fonts time to load.

## Captain tools and package layout

- **Registering a tool.** `NewServer` in `internal/captain/mcp.go` registers kernel tools with `addTool(srv, kernelTools, ...)`, so it can refuse a taken app-tool name.
  Plain `mcp.AddTool(srv, ...)` compiles and passes tests but escapes that check.
  A `-Xtheirs` merge can quietly revert neighbouring tools to `mcp.AddTool`. Check the diff.
- **The skills contract.** A new captain tool must also go in `cmd/ak/testdata/skills-contract.json`.
  Regenerate it with `go test ./cmd/ak -run Contract -update-contract` and check the diff.
  A new rule in `worker.ParsePRVerdict` must also hold in `internal/worker/prverdict.schema.json`.
  `TestContractPRVerdictSchema` in `internal/worker/contract_test.go` runs every `badVerdicts` case through both.
  A branch cut before the contract landed passes its own CI, and fails these only after a rebase.
- **Import cycles.** `internal/worker` can't import `internal/skills`: `skills` imports `internal/adapter/term`, which imports `internal/session`, whose `hc_test.go` imports `worker`.
  `go vet` fails with "import cycle not allowed in test". Hand `worker` what it needs from `skills` through an interface or function. `cmd/ak` wires it up.

## Trying real Claude Code

To try real Claude Code without a GitHub repo, use a scratch repo with a local bare origin and `demo/fake-gh`:

```sh
D=$(mktemp -d)
git init -q --bare -b main "$D/origin.git"
git init -q -b main "$D/repo" && echo '# greeter' > "$D/repo/README.md"
git -C "$D/repo" add . && git -C "$D/repo" commit -qm init
git -C "$D/repo" remote add origin "$D/origin.git"
git -C "$D/repo" push -q -u origin main && git -C "$D/repo" remote set-head origin main
mkdir -p bin
CGO_ENABLED=0 go build -o bin/ak ./cmd/ak
export AK_HOME="$D/home" AK_GH="$PWD/demo/fake-gh" FAKE_GH_DIR="$D/gh"
bin/ak supervise > "$D/supervise.log" 2>&1 &
bin/ak submit -repo $D/repo "Add a POSIX shell script greet.sh that prints 'Hello, NAME!' ..."
```

Export the same three variables before you start Claude Code or Copilot CLI with the plugin.
The chat path then runs against the scratch repo too.

Starting the supervisor inside Claude Code or Copilot CLI is fine. The launch script unsets the parent session's variables.
A worker that inherited `CLAUDE_CODE_CHILD_SESSION` would save no transcript and couldn't `--resume`.

## Docs site

https://venkatsowrirajan.github.io/agent-kernel/ is built from `docs/` with MkDocs Material. `mkdocs.yml` is at the repo root.

`.github/workflows/docs.yml` runs `mkdocs build --strict` on PRs touching `docs/`, `mkdocs.yml` or the workflow, and deploys from `main`.
Strict fails on a broken link or anchor, or a page in neither `nav` nor `not_in_nav`.

### Adding a page

- Add each new page to the nav in `mkdocs.yml`.
- Add it to `docs/llms.txt` too, the plain-text index for agents. No test keeps that file in step with the nav.
- Keep links inside `docs/`. A file outside it isn't on the site, so use a full GitHub URL for those.

### Preview locally

Preview with the versions CI pins:

```sh
uvx --from mkdocs==1.6.1 --with-requirements docs/requirements.txt mkdocs serve
```

`pip install -r docs/requirements.txt` then `mkdocs serve` works too.
Swap `serve` for `build --strict` to run CI's check.

### Docs checks

`go test ./cmd/ak -run Docs` keeps the docs in line with the code. It checks four things:

- Every `docs/` path cited in Go comments, non-test Go strings, Markdown or CI files resolves. Anchors and quoted section names resolve too.
- Every `ak` command and flag in a docs code span or block exists.
- Every `AK_*` setting named in the docs is read by the code.
- No site page links a page that `mkdocs.yml` excludes from the site.

It doesn't check code paths like `internal/...` or Go symbol names.
Check those by hand when you rename or cite one.
