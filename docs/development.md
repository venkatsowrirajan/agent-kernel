# Development

`go test ./...` runs offline. It covers the store, lane table, lock and landed check against local bare repos, the Claude Code adapter launching a fake `claude` in real tmux, the supervisor over a stub adapter, check detection and verification end to end, delivery SIGKILLed before and after each git and gh call and then restarted, every captain tool and setup check, the memory rules, the dashboard, and in `cmd/ak` the real binary end to end over tmux and hc with `demo/fake-claude`, `demo/fake-copilot` and `demo/fake-gh`, a lane with a skills pack, plus the plugin launcher with a fake `go`.

`go test ./cmd/ak -run '^TestEndToEndTmux$'` is the quickest demo, and `-run EndToEnd` runs all five end-to-end tests. CI runs vet, the tests and gofmt on every PR and on pushes to main. The slow race run is on pushes to main only. A PR should pass all four:

```sh
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test ./...                    # offline, fake claude and gh over real tmux
CGO_ENABLED=1 go test -race -timeout 40m ./... # race detector, needs a C compiler, main only in CI
gofmt -l .                                     # should print nothing
```

`CGO_ENABLED=1 go test -race ./...` runs the suite under the race detector, which needs cgo and a C compiler. The `ak` binaries that the `cmd/ak` tests build get `-race` too, and their race reports go to files that fail the run, since their stderr ends up in tmux panes and logs that no test reads.

Two `cmd/ak` tests run many fake lanes at once. `TestChaosSupervisorKill` SIGKILLs `ak supervise` at random points and restarts it. `TestLoadLanes` runs lanes under a `-max-live` cap while the captain answers, steers, pauses and cancels them from the CLI and MCP. Both then check that every lane ended where it should, with one push and one PR per delivered lane and no stuck event, duplicate effect, leftover worker or tmux session. `go test ./...` runs short versions. `scripts/soak [COUNT]` runs the long ones under `-race` (`AK_SOAK=1`), and the Soak workflow runs it nightly. Each run logs its seed, and a failure says how to replay it with `AK_CHAOS_SEED` or `AK_LOAD_SEED`. The seed fixes the schedule, not the processes' timing, so a replay isn't exact.

The tests' `TestMain`s call `testenv.ScrubGit`, which drops `GIT_DIR`, the other repo-local git variables and config injected through `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_n`, `GIT_CONFIG_VALUE_n` or `GIT_CONFIG_PARAMETERS`, so a hook or agent harness that sets them can't change what the tests' git does. A new test package that runs git should do the same.

A lane's worker runs with `TMPDIR` and `GOTMPDIR` set to a private tmp dir of its run's own, removed when the run ends (see [run tmp dirs](configuration.md#housekeeping)). Inside a lane, run the tests with the worker's own variables cleared and a fresh dir from that tmp dir, so `t.TempDir` and `go build` leave nothing behind in your home or `/tmp`:

```sh
D=$(mktemp -d)   # under the run's tmp dir
env $(env | grep -oE '^(AK_|ANTHROPIC_|CLAUDE_CONFIG_DIR)[A-Z_]*' | sed 's/^/-u /') \
  TMPDIR=$D GOTMPDIR=$D CGO_ENABLED=0 go test ./...
```

Leave `$D` for the kernel to remove at run end. Claude Code's dangerous-rm guard blocks an `rm` of a path built from a shell variable even with permissions skipped, so an unattended worker that runs `rm -rf "$D/x"` stalls until the prompt times out and is denied. The worker brief says the same. If something must be deleted, use its literal path.

CI pipes `go test -json` through `scripts/testskips`, which lists every skipped test and fails on one missing from `.github/expected-skips`. The `Race repeat` workflow runs the supervisor, captain, Claude adapter and `cmd/ak` tests under `-race -count=5` every day to catch timing flakes.

The hc backend is tested against a fake `hc`. `TestHcLive` and `TestEndToEndHc` need a real core and skip unless `AK_HC_LIVE_SESSION` and `AK_HC_LIVE_SOCKET` name one. Use a throwaway core with its own XDG dirs, never one you work in.

The forge poller's and `FindPR`'s gh calls also run against real GitHub responses recorded in `internal/devlane/testdata/gh`, through a replay `gh` that applies their real `--jq` filters and `--json` field lists with `jq`. Those tests need `jq`; they skip without it, except in CI. [`testdata/gh/README.md`](https://github.com/venkatsowrirajan/agent-kernel/blob/main/internal/devlane/testdata/gh/README.md) says how to record more.

Each `TestKnown*` test pins an open product bug. These tests skip unless `AK_KNOWN_BUGS=1`, and with it set they fail until their bug is fixed. A fix turns its test green.

## Writing tests

A new test that runs the `ak` binary or a supervisor gets its own kernel home from `testenv.NewHome`, a fresh `AK_HOME` under `t.TempDir()` with its own `ak.db`, and never `~/.agent-kernel`. Call `Home.CheckDB` on the DB path a command or `Config` ends up with to prove it stayed in that home. Start `ak supervise` through `Home.Supervise`, which stops it, reaps it and kills its process group in `t.Cleanup`, and logs its output when the test fails. Older tests still build homes from `t.TempDir()` by hand, and the fleet harness in `cmd/ak/fleet_test.go` starts its own supervisors because it retries starts and tracks exits itself.

Wait for the supervisor's ready signal, not only the leader lock. The lock is taken before the store exists, so a read of the leader or meta right after it fails with "no such table". `Home.Supervise` returns once the supervisor has printed its supervising line for this home and `ak.db` there names it the leader.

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

Export the same three variables before you start Claude Code or Copilot CLI with the plugin, and the chat path runs against that scratch repo too.

The launch script unsets a parent Claude Code or Copilot CLI session's variables, so starting the supervisor from inside either is fine. A worker that inherited `CLAUDE_CODE_CHILD_SESSION` would save no transcript and couldn't `--resume`.

## Docs site

The site at https://venkatsowrirajan.github.io/agent-kernel/ is built from `docs/` with MkDocs Material (`mkdocs.yml` at the repo root). `.github/workflows/docs.yml` runs `mkdocs build --strict` on every PR that touches `docs/`, `mkdocs.yml` or the workflow, and deploys from `main`. The strict build fails on a broken link or anchor, or on a page that isn't in `nav` or `not_in_nav`, so add each new page to the nav. Links must stay inside `docs/`, since a file outside it isn't on the site. Use a full GitHub URL for those.

To preview locally, with the same pinned versions CI uses:

```sh
uvx --from mkdocs==1.6.1 --with-requirements docs/requirements.txt mkdocs serve
```

`pip install -r docs/requirements.txt` then `mkdocs serve` works too. Swap `serve` for `build --strict` to run CI's check.
