# Meta Muse (`muse` harness, experimental)

`muse` is an experimental harness that runs workers on Meta Muse agents.
A Muse session can also act as captain. Muse cannot review yet.

`demo/muse-cli` is a shim, not a native muse-cli. It takes the same
command line as Claude Code, so the kernel launches it the way it
launches Claude Code. It passes the work to a Muse agent through files.
A native muse-cli can replace the shim by following the
[bridge protocol](#bridge-protocol-v1), with no kernel change.

## Roles

- **Worker.** Pick it per lane, as a repo or workspace default, or with
  `AK_HARNESS=muse` or `ak supervise -harness muse`:

  ```
  ak submit -repo ~/src/app -harness muse -review-harness claude-code "Fix the flaky retry test"
  ```

  The example names another reviewer because Muse can't review (see
  Reviewer below).

  `AK_MUSE` names the binary. The default is `muse-cli`. If `muse-cli`
  is not on PATH, the supervisor starts without the muse harness, and a
  `-harness muse` submit is refused. If `muse` is the default harness,
  or `AK_MUSE` names a path that doesn't exist, the supervisor fails to
  start.

  Like `agy`, Muse can't pick a model or effort. It ignores the model
  and effort defaults, and refuses a lane that sets either.
- **Reviewer.** Muse cannot review yet, because it cannot load the
  factory skills pack. A muse worker with review on needs another
  reviewer, such as `-review-harness claude-code`, `copilot` or `agy`,
  or review off. The kernel refuses muse as a reviewer at each step:
  - `review_harness: muse` on a lane, repo, workspace or rotation entry
    is refused when you set it.
  - `AK_REVIEW_HARNESS=muse` is not checked at supervisor start. A lane
    that would review on muse is refused when it is submitted with
    review on, and when `set_lane_checks` turns review on. This also
    covers a muse worker with no reviewer set, since the reviewer
    defaults to the worker's harness.
  - If review still starts on muse, for example because the repo turned
    review on later, the lane parks with a question. Change its review
    with `set_lane_checks` and answer `verify again`, or answer `fail`.
- **Captain.** A Muse session drives the kernel through the same `ak`
  CLI and MCP tools as any captain: submit, steer, approve replies,
  read [bearings](usage.md#bearings-snapshot). When `muse` is the
  default harness, `ak doctor` and captain setup check `AK_MUSE` for
  version and login. Bearings warns when a muse run used a version
  outside the verified set. There is no captain skills pack for Muse
  yet.
- **Judge.** The [judge](checks-and-review.md#the-judge)'s model tiers
  need a harness that can pick a model and run with no tools, so judge
  `harness` accepts only `claude-code` or `copilot`. Config validation
  refuses `agy` and `muse`. The rule tier works with any harness.

## Bridge protocol v1

The shim starts like Claude Code. `--version` prints
`0.1.0 (Meta Muse)`. `auth status` prints a JSON login object. A run
gets the prompt as its last argument. `AK_HOME`, `AK_LANE`,
`AK_RUN_DIR`, `AK_BIN` and `AK_TOKEN` are in its environment. The shim
reports that it is alive through `ak hook claude <event>`:
`UserPromptSubmit` at start, `PostToolUse` heartbeats while it waits,
`Stop` after it reports.

Work crosses through `$MUSE_BRIDGE_DIR`. It defaults to
`$AK_HOME/muse-bridge`, so each kernel has its own. The shim creates
its directories with mode 0700. Files are keyed by lane and run, so a
relaunch never replays an earlier result. The shim clears the lane's
stale bridge files at start. It deletes the outbox only after
`ak worker complete` succeeds.

- `inbox/<lane>-<run>.json`, written by the shim:
  `{"protocol": 1, "lane", "run", "cwd", "prompt", "run_dir", "ts"}`.
  `cwd` is the lane worktree. The agent works and commits there.
- `outbox/<lane>-<run>.json`, written by the Muse agent:
  `{"summary", "pr_title", "pr_body"}` for a change, or
  `{"no_change": true, "summary"}` for none. Write it to a temp file in
  the same directory, then rename it into place, so the shim never
  reads a half-written file. Send `pr_title` and `pr_body` only for a
  change on a lane with `pr` delivery. If the kernel refuses them
  because the lane isn't one, the shim retries `complete` without them.
  If `complete` fails for any other reason, the shim exits nonzero.

If the outbox is not valid JSON, is not an object, or has a `summary`,
`pr_title` or `pr_body` that is not a string, the shim fails the run
with a `StopFailure` hook. Otherwise it calls `ak worker complete`, or
its no-change form, fires `Stop`, and stays alive for the kernel to end
the session. If no outbox file appears within 30 minutes, the run
fails. The shim never reads its terminal, so it cannot be interrupted
(`CanInterrupt` is false) and steer messages or nudges typed at it are
lost. V1 has no worker
questions, so the agent can't ask the captain anything. It has no
resume either. A relaunch starts fresh from the brief, and only the
lane's stored state carries over.

## Limits

Verified on muse-cli 0.1.0 only. Other versions need
`AK_ALLOW_UNVERIFIED=1`. Muse has no skills pack, resume or interrupt,
and can't pick a model or effort. No usage is recorded for muse runs.

The bridge directory is trusted local state. Whoever can write the
outbox can complete the lane. Keep it on the operator's machine, like
the rest of `AK_HOME`.
