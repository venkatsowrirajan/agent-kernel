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

## Slow and optional tests

- **Chaos and load.** `TestChaosSupervisorKill` SIGKILLs `ak supervise` at random points and restarts it. `TestLoadLanes` runs many lanes under a `-max-live` cap while the captain answers, steers, pauses and cancels them. Both then check every lane ended where it should, with one push and one PR per delivered lane and nothing stuck, duplicated or left over. `go test ./...` runs short versions. `scripts/soak [COUNT]` runs the long ones under `-race` (`AK_SOAK=1`), and the Soak workflow runs it nightly. A failure logs its seed and how to replay it with `AK_CHAOS_SEED` or `AK_LOAD_SEED`. The seed fixes the schedule, not the timing, so a replay isn't exact.
- **Real GitHub responses.** The forge poller's and `FindPR`'s gh calls also run against responses recorded in `internal/devlane/testdata/gh`, through a replay `gh` that applies their real `--jq` filters with `jq`. They skip without `jq`, except in CI. [`testdata/gh/README.md`](https://github.com/venkatsowrirajan/agent-kernel/blob/main/internal/devlane/testdata/gh/README.md) says how to record more.
- **Herdr Core.** The hc backend is tested against a fake `hc`. `TestHcLive` and `TestEndToEndHc` need a real core and skip unless `AK_HC_LIVE_SESSION` and `AK_HC_LIVE_SOCKET` name one. Use a throwaway core with its own XDG dirs, never one you work in.
- **Known bugs.** Each `TestKnown*` test pins an open product bug. They skip unless `AK_KNOWN_BUGS=1`, and with it set they fail until their bug is fixed.

## Writing tests

A test that runs the `ak` binary or a supervisor gets its own kernel home from `testenv.NewHome`: a fresh `AK_HOME` under `t.TempDir()` with its own `ak.db`, never `~/.agent-kernel`. Call `Home.CheckDB` on the DB path a command or `Config` ends up with, to prove it stayed in that home. Start `ak supervise` through `Home.Supervise`, which stops it, reaps it and kills its process group in `t.Cleanup`, and logs its output when the test fails. Older tests build homes by hand, and the fleet harness in `cmd/ak/fleet_test.go` starts its own supervisors because it retries starts and tracks exits itself.

Wait until the supervisor is ready, not only until it holds the leader lock. The lock comes before the store exists, so reading the leader or meta right after it fails with "no such table". `Home.Supervise` returns once the supervisor has printed its supervising line and `ak.db` names it the leader.

The `TestMain` of each package whose tests run git calls `testenv.ScrubGit`. It drops `GIT_DIR`, git's other repo-local variables and config passed through `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_n`, `GIT_CONFIG_VALUE_n` or `GIT_CONFIG_PARAMETERS`, so a hook or agent harness that sets them can't change what the tests' git does. A new package that runs git should do the same.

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

The site at https://venkatsowrirajan.github.io/agent-kernel/ is built from `docs/` with MkDocs Material (`mkdocs.yml` at the repo root). `.github/workflows/docs.yml` runs `mkdocs build --strict` on every PR that touches `docs/`, `mkdocs.yml` or the workflow, and deploys from `main`. The strict build fails on a broken link or anchor, or on a page that isn't in `nav` or `not_in_nav`, so add each new page to the nav. Links must stay inside `docs/`, since a file outside it isn't on the site. Use a full GitHub URL for those.

To preview locally with the versions CI pins:

```sh
uvx --from mkdocs==1.6.1 --with-requirements docs/requirements.txt mkdocs serve
```

`pip install -r docs/requirements.txt` then `mkdocs serve` works too. Swap `serve` for `build --strict` to run CI's check.
