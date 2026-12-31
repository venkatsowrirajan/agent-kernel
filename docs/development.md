# Development

`go test ./...` runs offline. It drives the real `ak` binary over real tmux and hc with `demo/fake-claude`, `demo/fake-copilot` and `demo/fake-gh`, runs a lane with a skills pack, kills delivery before and after each git and gh call and restarts it, and covers the store, the lane table, the supervisor, every captain tool, the memory rules and the dashboard along the way. `go test ./cmd/ak -run '^TestEndToEndTmux$'` is the quickest demo, and `-run EndToEnd` runs all five end-to-end tests.

CI runs vet, the tests and gofmt on every PR and on pushes to main. A PR should pass all four:

```sh
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test ./...                    # offline, fake claude and gh over real tmux
CGO_ENABLED=1 go test -race -timeout 40m ./... # race detector, needs a C compiler, main only in CI
gofmt -l .                                     # should print nothing
```

The race run is slow, so CI runs it only on pushes to main. It needs cgo and a C compiler. The `ak` binaries the `cmd/ak` tests build get `-race` too, and their race reports go to files that fail the run, since their stderr ends up in tmux panes no test reads. The `Race repeat` workflow also runs the supervisor, captain, Claude adapter and `cmd/ak` tests under `-race -count=5` every day to catch timing flakes.

CI pipes `go test -json` through `scripts/testskips`, which lists every skipped test and fails on one that isn't in `.github/expected-skips`. So a test that skips in CI goes in that file too.

## Running the tests in a lane

A lane's worker gets `TMPDIR` and `GOTMPDIR` set to a private dir that's removed when the run ends ([run tmp dirs](configuration.md#housekeeping)). Inside a lane, clear the worker's own variables and use a fresh dir under it, so `t.TempDir` and `go build` leave nothing in your home or `/tmp`:

```sh
D=$(mktemp -d)   # under the run's tmp dir
env $(env | grep -oE '^(AK_|ANTHROPIC_|CLAUDE_CONFIG_DIR)[A-Z_]*' | sed 's/^/-u /') \
  TMPDIR=$D GOTMPDIR=$D CGO_ENABLED=0 go test ./...
```

Leave `$D` for the kernel to remove. Claude Code's guard blocks an `rm` of a path built from a shell variable even with permissions skipped, so an unattended worker running `rm -rf "$D/x"` stalls until the prompt times out. If something must go, use its literal path.

Keep `ANTHROPIC_API_KEY` unset for mutant and fault-injection runs too. When the launch line doesn't load the pipe's value, `TestSendEnv` in `internal/adapter/term` fails with the inherited key in its message, so a real key would land in logs and reports.

For slow packages, load flakes and race runs, see [Temp dirs, timeouts and flakes](#temp-dirs-timeouts-and-flakes).

## Slow and optional tests

- **Chaos and load.** `TestChaosSupervisorKill` SIGKILLs `ak supervise` at random points and restarts it. `TestLoadLanes` runs many lanes under a `-max-live` cap while the captain answers, steers, pauses and cancels them. Both then check every lane ended where it should, with one push and one PR per delivered lane and nothing stuck, duplicated or left over. `go test ./...` runs short versions. `scripts/soak [COUNT]` runs the long ones under `-race` (`AK_SOAK=1`), and the Soak workflow runs it nightly. A failure logs its seed and how to replay it with `AK_CHAOS_SEED` or `AK_LOAD_SEED`. The seed fixes the schedule, not the timing, so a replay isn't exact.
- **Real GitHub responses.** The forge poller's and `FindPR`'s gh calls also run against responses recorded in `internal/devlane/testdata/gh`, through a replay `gh` that applies their real `--jq` filters with `jq -rc`. They skip without `jq`, except in CI. The `-r` matters: `gh api --jq` prints a bare string result unquoted, so a filter that yields a string, like `.current_user_can_bypass`, can't go through `jsonValues` in `internal/devlane`. Wrap it in an object (`{can: .x}`). This repo's `main` is protected only by a ruleset, so `GET branches/main` reads `protected: true` with `protection.enabled: false` (see `internal/devlane/testdata/gh/agent-kernel/branch.json`) and the classic protection read returns 404 "Branch not protected". `demo/fake-gh` answers `protected: false`, so test anything that reads branch protection against the recorded shape. [`testdata/gh/README.md`](https://github.com/venkatsowrirajan/agent-kernel/blob/main/internal/devlane/testdata/gh/README.md) says how to record more.
- **Herdr Core.** The hc backend is tested against a fake `hc`. `TestHcLive` and `TestEndToEndHc` need a real core and skip unless `AK_HC_LIVE_SESSION` and `AK_HC_LIVE_SOCKET` name one. Use a throwaway core with its own XDG dirs, never one you work in.
- **Known bugs.** Each `TestKnown*` test pins an open product bug. They skip unless `AK_KNOWN_BUGS=1`, and with it set they fail until their bug is fixed.

## Writing tests

A test that runs the `ak` binary or a supervisor gets its own kernel home from `testenv.NewHome`: a fresh `AK_HOME` under `t.TempDir()` with its own `ak.db`, never `~/.agent-kernel`. Call `Home.CheckDB` on the DB path a command or `Config` ends up with, to prove it stayed in that home. Start `ak supervise` through `Home.Supervise`, which stops it, reaps it and kills its process group in `t.Cleanup`, and logs its output when the test fails. Older tests build homes by hand, and the fleet harness in `cmd/ak/fleet_test.go` starts its own supervisors because it retries starts and tracks exits itself.

Wait until the supervisor is ready, not only until it holds the leader lock. The lock comes before the store exists, so reading the leader or meta right after it fails with "no such table". `Home.Supervise` returns once the supervisor has printed its supervising line and `ak.db` names it the leader.

The `TestMain` of each package whose tests run git calls `testenv.ScrubGit`. It drops `GIT_DIR`, git's other repo-local variables and config passed through `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_n`, `GIT_CONFIG_VALUE_n` or `GIT_CONFIG_PARAMETERS`, so a hook or agent harness that sets them can't change what the tests' git does. A new package that runs git should do the same.

### Temp dirs, timeouts and flakes

`t.TempDir` makes its dirs under `GOTMPDIR` when that's set, and only falls back to `TMPDIR`. So a test that steers `TMPDIR` sets both, as `internal/testenv/home_test.go` does. Give `go test` a clean absolute dir with no `..` either way: `TestPinRelativeRepoPath` in `internal/skills` and `TestProcResources` in `internal/supervisor` compare against the uncleaned `t.TempDir` path.

A Unix socket path holds about 104 bytes, so a long `TMPDIR`, such as Copilot CLI's, breaks tests that make sockets under it. Packages whose `TestMain` calls `testenv.WithTmux` put their tmux sockets under `/tmp` when `TMPDIR` is long. Other sockets don't move: `internal/captain` tests like `TestLoginReachesCaptain` and `TestCaptainStaleAnswerRefused` fail under a `TMPDIR` of about 110 bytes, because the stub worker can't bind its `.../d/ak.sock` ("bind: invalid argument"). That's why `MakeRunTmp` in `internal/housekeep/runtmp.go` puts each run's `TMPDIR` in an `ak-run-*` dir under the user cache dir (`~/.cache`), or under `/tmp` when that path is too long, and never in the kernel home, where `testenv.NewHome` refuses to make a test home. Clean up only inside your own run's dir, never `/tmp`, `~/.akt.*` or `~/.agent-kernel` as a whole.

A full run of `internal/supervisor` or `internal/devlane` takes about 11 minutes, and `cmd/ak` about 5.5, so give them `-timeout 35m` and run them in the background in parallel. On a loaded host, run the slow packages alone and give them room: `-timeout 45m` for `internal/supervisor` and `internal/devlane`, `-timeout 35m` for `cmd/ak` and `-timeout 30m` for `internal/captain`. Under `-race`, `internal/devlane` takes over 10 minutes even on an idle host, so pass `-timeout 40m` as CI does, or `-skip Crash`. A package that exits with -1 and no FAIL or panic was killed, so rerun it. These tests flake under load: `TestDeliverRestartMidDelivery`, `TestCheckLogin`, `TestReviewTools`, `TestShowLaneJudge`, `TestConcurrentWorktreesMovedOrigin`, `TestDiscardStopsCleanupOriginRead`, `TestLoadLanes`, `TestMainTopKilled`, `TestDashAnswerNews`, `TestBindLostWhileStale`, `TestNotifyCommand` and `TestKillKeepsItsBudget`. Under heavy load (80 busy loops on a 15-CPU quota), `TestMainTopKilled` fails nearly every run with "still alive: [pid ... "git" ...]": the git processes its sweep sent SIGKILL still show in `/proc` when the sweep gives up, even with a 3.3s step. `TestDashAnswerNews` in `internal/captain` fails when its first wait returns before the second lane's attention row exists. `TestBindLostWhileStale` in `internal/captain` fails on `TempDir` cleanup with "directory not empty", or with "lapsed session not bound again". `TestNotifyCommand` in `internal/supervisor` trips its 1.5s wall-clock bound (`attention_test.go:146`). `TestKillKeepsItsBudget` in `internal/proc` fails with "Kill took 771ms, want about 400ms". `TestDeadlineLeavesNoRefLock` in `internal/devlane` fails now and then with "cannot lock ref ... File exists" on the fetch after the deadline. It passed 50 runs in a row under heavy load, and 10 more with `WaitDelay` in `command` (`internal/devlane/git.go`) cut to a nanosecond, so a SIGKILL landing before git's SIGTERM cleanup isn't shown to be the cause. A full check's `internal/devlane` test binary, and at times `internal/captain` and `internal/supervisor` with it, can die partway with "signal: terminated". The signal reaches only those test binaries: `go` and the other packages' binaries run on to the end. In December 2026 it hit several lanes' checks within the same few minutes. Its sender isn't found. None of the repo's SIGTERM senders (`proc.Kill` by run token or check tag, the git deadline's `Cancel` in `internal/devlane/git.go`, `proc.Signal` with a start time) picks out single test binaries this way, and a canary process next to two concurrent runs of `go test ./internal/devlane ./internal/contain ./internal/proc ./internal/adapter/term` got no signal. Rerun the check. `TestHcFake` in `internal/session` failed once in a full check with "Has must match only this kernel's exact session", 2.5s in. `Has` reads false when the core doesn't answer within its 1s dial, when the fake's `ls` fails, or when the fake reaps the terminal's `sleep 60` as dead, and the log doesn't say which. It passed 100 runs in a row alone under heavy load. `TestHalfAddedWorktree` reproduces the worktree `commondir` race behind `TestConcurrentWorktreesMovedOrigin` every time. A `time.Sleep` before `recordFingerprint` in `internal/supervisor/supervisor.go` reproduces the race where a test sees the supervisor after it takes the lock but before it writes its fingerprint. If one fails, rerun it alone with `-run '^Name$' -count=5` before you go after a bug.

To find when a check was killed, list the runs it hit with `rg -l "signal: terminated" ~/.agent-kernel/runs/*/*/checks.log`. Then compare those `checks.log` mtimes with the "running checks" lines in the supervisor's log under `~/.agent-kernel/`.

In a cgroup v2 container with a CPU and memory quota (`cpu.max`, `memory.max`), `/proc/loadavg`, `/sys/devices/system/cpu/online` and `MemAvailable` show the whole host, so size work from the cgroup. `memory.current` can sit near the limit because of active file cache, so count file pages less shmem as reclaimable, or read `memory.pressure`. Go takes `GOMAXPROCS` from `cpu.max` only when `go.mod` says `go 1.25` or later. A plain `ulimit -u` counts the uid's processes host-wide, so test a low `RLIMIT_NPROC` in a user namespace: `unshare -U --map-current-user bash -c "ulimit -u N && ..."`.

CI runs `-race` only on pushes to main, so a PR's new tests get no race run before they merge. Run them yourself with `CGO_ENABLED=1 go test -race -count=10 -run ...`.

In a worker session, `gofmt` may not be on `PATH`, so call `"$(go env GOROOT)/bin/gofmt"`. And `rg` is a shell function there, not a binary, so a bash script uses `grep`.

### macOS

Shell that runs on macOS must work in bash 3.2, whose `.` and `source` read a FIFO or `<(...)` as empty. That's why launch scripts read the env pipe with `term.EnvLine`, which uses `cat` and `eval`. On macOS, `os.UserCacheDir` is `$HOME/Library/Caches` whatever `XDG_CACHE_HOME` says, and only root can `mknod` a socket (see `makeSocket` in `internal/worker/spool_test.go`).

### Fakes, shims and fixtures

- **Git shims.** A git shim must never find its real git through an env var or a `PATH` lookup made after another shim went on `PATH`, or a second shim calls itself and forks without end (one PR's test forked about 216k processes). Resolve git once at package load, as `internal/devlane/prep_test.go` does with `var realGit, realGitErr = exec.LookPath("git")`, bake that path into the script, and start the script with `[ "$REAL_GIT" -ef "$0" ] && exit 97` (see `cutShortGit`).
- **Time zone.** Never assign `time.Local` in a test, since that races every ticker reading it. Call `testenv.UTC()` in `TestMain` before `m.Run`.
- **Workspace ids.** `bindKit` in `internal/captain/bind_test.go` adds the workspaces `work` and `oss` from a Go map, so their ids change from run to run. Look them up by name.
- **Copilot and gh fakes.** A `cmd/ak` test that starts a real supervisor sets `AK_COPILOT` to `demo/fake-copilot`, as `newDemo` does. Without it, Copilot unpacks into the test's `HOME` and the `t.TempDir` cleanup fails with "directory not empty". `demo/fake-gh` hands out `https://example.invalid/pull/N` PR URLs, which the kernel can't parse, unless `FAKE_GH_REPO=owner/repo` is set. `newFleet` sets `ak-test/fleet`.
- **Real ak binaries.** `cmd/ak` tests that build a real `ak` with `buildAK` in `cmd/ak/e2e_test.go`, such as `TestEnsure` and the launcher and restart tests, run its `main()` without the test binary's `TestMain`. So nothing `TestMain` sets under `AK_TEST_MAIN`, like `hookWait` from `AK_TEST_HOOK_WAIT`, reaches them, and they see only the env the test hands them. `newLaunchEnv` in `cmd/ak/launcher_test.go` sets `AK_DASH_ADDR` itself for that reason, since `ak ensure` starts a real dash.
- **PR lanes.** A pr lane stays `following`, not `done`, until its PR merges or closes, so a test waits for the state that matches.

### The store

- **Schema generations.** When two PRs each bump `store.SchemaGen` to the same number, git merges `const SchemaGen` without a conflict. Only `schemaHashes` in `internal/store/readonly_test.go` conflicts. Keep main's hash for that generation, then bump to the next one with the merged schema's hash. `TestSchemaGenHash` checks it.
- **Run spans.** A run row is inserted with `started_at` 0 in phase launching, and a launch that fails keeps it at 0, since `endRun` and `runLost` in `internal/supervisor/runs.go` set only `ended_at`. Any query over run spans must filter `started_at != 0`, as `internal/store/metrics.go` and the memory clock in `internal/memory/clock.go` do.
- **Pruning.** No table in the store uses `AUTOINCREMENT`, so each prune in `internal/store/prune.go` keeps its table's `MAX(id)` row. Otherwise the next insert reuses the id. A reused timer id turns its `timer:<id>` event into a dedup no-op in `Store.FireDueTimers`, and that timer never fires. A reused event or outbox id rebinds rows that point at it.
- **Removed workspaces.** A workspace name is unique only among workspaces that aren't removed. A removed one stays as a tombstone, and `store.ListWorkspaces` and the dash's `Snapshot.Workspaces` both list it, ordered by id, so the older one comes first. A name-to-id lookup has to skip `Status == "removed"`, as `Snapshot.In` does.

### Dashboard browser tests

The dash's browser tests drive headless Chrome through `browse` in `internal/dash/browser_test.go`, which can open any tab. `chrome()` takes Chrome from `AK_TEST_CHROME`, else from `PATH`. It fails without one on GitHub Actions and skips anywhere else, so list each new browser test in `.github/expected-skips`. When no Chrome is on `PATH` (as on the kernel host, where a headless shell is under `~/.cache/puppeteer/chrome-headless-shell/`), export `AK_TEST_CHROME` with its path, or `-race` runs skip them without a word.

`AK_DASH_SHOTS=<dir> go test ./internal/dash -run TestScreenshots` writes the screenshots for a PR.

- **Visibility.** A closed `<details>` child still has a nonzero rect, so check `el.checkVisibility()`, not its size. Decisions folds Tidy-up, Running now, Message captain and New task in closed `<details>`, so a test that acts on something inside one opens it first, like `reveal()` in `internal/dash/browser_act_test.go`.
- **Refetches.** `demoServer` refuses writes. `decisionsVisit` takes edit funcs for the snapshot it serves, and its `"bump"` step moves the generation, so the page refetches and swaps. To change what the refetch brings, for example to test that a `<details open>` card stays open, patch `DOMParser.prototype.parseFromString` in the driver before `step("bump")`, or serve a real `ak.db` the way `modeVisit` does, whose bump refreshes the snapshot first.
- **An ad hoc page.** Serve a `dash.Server` from a throwaway test on `New`'s `127.0.0.1` port, with a handler that adds the read cookie (`srv.CookieName()`) before it calls `ServeHTTP`. For a scripts-off view, curl the page, strip `dash.js`, point the CSS at the server and screenshot the file.
- **Chrome flags.** `--enable-logging=stderr --v=0 --dump-dom` prints console errors, so grep the output for `CONSOLE`. `--virtual-time-budget=4000` gives the fonts time to load.

## Captain tools and package layout

- **Registering a tool.** `NewServer` in `internal/captain/mcp.go` registers every kernel captain tool with `addTool(srv, kernelTools, ...)`, so it can refuse an app tool whose name is taken. A tool added with a plain `mcp.AddTool(srv, ...)` still compiles and passes the tests, but its name escapes that check. A merge that takes an older branch's side, like `-Xtheirs`, can quietly turn neighbouring tools back into `mcp.AddTool` calls too, so check the diff.
- **The skills contract.** A new captain tool must also go in `cmd/ak/testdata/skills-contract.json`. Regenerate it with `go test ./cmd/ak -run Contract -update-contract` and check the diff. A new rule in `worker.ParsePRVerdict` must also hold in `internal/worker/prverdict.schema.json`, because `TestContractPRVerdictSchema` in `internal/worker/contract_test.go` runs every `badVerdicts` case through both. A branch cut before the contract landed passes its own CI and fails these only after a rebase.
- **Import cycles.** `internal/worker` can't import `internal/skills`. `skills` imports `internal/adapter/term`, which imports `internal/session`, and `session`'s `hc_test.go` imports `worker`, so `go vet` fails with "import cycle not allowed in test". Hand `worker` what it needs from `skills` through an interface or function that `cmd/ak` wires up.

## Trying real Claude Code

To try real Claude Code without a GitHub repo, use a scratch repo with a local bare origin and `demo/fake-gh`:

```sh
D=$(mktemp -d)
git init -q --bare -b main $D/origin.git
git init -q -b main $D/repo && echo '# greeter' > $D/repo/README.md
git -C $D/repo add . && git -C $D/repo commit -qm init
git -C $D/repo remote add origin $D/origin.git
git -C $D/repo push -q -u origin main && git -C $D/repo remote set-head origin main
CGO_ENABLED=0 go build -o bin/ak ./cmd/ak
export AK_HOME=$D/home AK_GH=$PWD/demo/fake-gh FAKE_GH_DIR=$D/gh
bin/ak supervise > $D/supervise.log 2>&1 &
bin/ak submit -repo $D/repo "Add a POSIX shell script greet.sh that prints 'Hello, NAME!' ..."
```

Export the same three variables before you start Claude Code or Copilot CLI with the plugin, and the chat path runs against the scratch repo too.

Starting the supervisor from inside Claude Code or Copilot CLI is fine. The launch script unsets the parent session's variables, since a worker that inherited `CLAUDE_CODE_CHILD_SESSION` would save no transcript and couldn't `--resume`.

## Docs site

The site at https://venkatsowrirajan.github.io/agent-kernel/ is built from `docs/` with MkDocs Material (`mkdocs.yml` at the repo root). `.github/workflows/docs.yml` runs `mkdocs build --strict` on every PR that touches `docs/`, `mkdocs.yml` or the workflow, and deploys from `main`. The strict build fails on a broken link or anchor, or on a page that isn't in `nav` or `not_in_nav`, so add each new page to the nav. Add it to `docs/llms.txt` too, the plain-text index for agents. No test keeps that file in step with the nav. Links must stay inside `docs/`, since a file outside it isn't on the site. Use a full GitHub URL for those.

To preview locally with the versions CI pins:

```sh
uvx --from mkdocs==1.6.1 --with-requirements docs/requirements.txt mkdocs serve
```

`pip install -r docs/requirements.txt` then `mkdocs serve` works too. Swap `serve` for `build --strict` to run CI's check.

`go test ./cmd/ak -run Docs` keeps the docs in line with the code, but it checks only `docs/*.md` cites with their anchors, `ak` commands and flags in code spans, and `AK_*` settings. It doesn't check code paths like `internal/...` or Go symbol names, so check those by hand when you rename or cite one.
