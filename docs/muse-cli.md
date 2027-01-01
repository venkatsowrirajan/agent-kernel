# Meta Muse (`muse` harness, experimental)

`muse` is an experimental harness that runs workers on Meta Muse agents.
A Muse session can also act as captain.

`demo/muse-cli` is a shim, not a native muse-cli.
It takes the same command line as Claude Code, so the kernel launches it the same way.
It hands the work to a Muse agent through files.

A native muse-cli can replace the shim by following the
[bridge protocol](#bridge-protocol-v1), with no kernel change.

## Roles

| Role | Supported |
| --- | --- |
| Worker | Yes |
| Captain | Yes |
| Reviewer | No. See [Reviewer](#reviewer). |
| Judge | Rule tier only. See [Judge](#judge). |

### Worker

Pick `muse` per lane, as a repo or workspace default,
or with `AK_HARNESS=muse` or `ak supervise -harness muse`:

```
ak submit -repo ~/src/app -harness muse -review-harness claude-code "Fix the flaky retry test"
```

The example names another reviewer.
Muse cannot review. See [Reviewer](#reviewer).

- `AK_MUSE` names the binary. The default is `muse-cli`.
- If `muse-cli` (the default) is not on PATH, the supervisor starts without muse.
  A `-harness muse` submit is then refused.
- If `muse` is the default, or `AK_MUSE` names a missing path,
  the supervisor fails to start.

### Reviewer

Muse cannot review yet.
It cannot load the factory skills pack.

A muse worker with review on needs one of these:

- another reviewer, such as `-review-harness claude-code`,
  `copilot` or `agy`
- review off

The kernel refuses muse as a reviewer at each step:

- `review_harness: muse` on a lane, repo, workspace or rotation
  entry is refused when you set it.
- `AK_REVIEW_HARNESS=muse` is not checked at supervisor start.
  A lane that would review on muse is refused when it is submitted
  with review on, and when `set_lane_checks` turns review on.
  This covers a muse worker with no reviewer set, since the
  reviewer defaults to the worker's harness.
- If review still starts on muse, for example because the repo
  turned review on later, the lane parks with a question.
  Change its review with `set_lane_checks` and answer
  `verify again`, or answer `fail`.

### Captain

A Muse session drives the kernel through the same `ak`
CLI and MCP tools as any captain: submit, steer, approve
replies, read [bearings](cli.md#bearings-snapshot).

- When `muse` is the default harness, `ak doctor` and captain
  setup check `AK_MUSE` for version and login.
- Bearings warns when a muse run used a muse-cli version other than the verified 0.1.0.
- There is no captain skills pack for Muse yet.

### Judge

The [judge](checks-and-review.md#the-judge)'s model tiers need
a harness that can pick a model and run with no tools.

- Judge `harness` accepts only `claude-code` or `copilot`.
- Config validation refuses `agy` and `muse`.
- The rule tier works with any harness.

## Bridge protocol v1

A native muse-cli implements three parts: the shim surface,
the inbox and outbox files, and the run end.

Work crosses through files in `$MUSE_BRIDGE_DIR`.
It defaults to `$AK_HOME/muse-bridge`.
Each kernel has its own bridge directory.

- The shim creates its directories with mode 0700.
- Files are keyed by lane and run, and the shim clears the lane's stale files at start, so a relaunch never replays an earlier result.
- It deletes the outbox only after `ak worker complete` succeeds.

### Shim surface

The shim starts like Claude Code:

- `--version` prints `0.1.0 (Meta Muse)`.
  `auth status` prints a JSON login object.
- A run gets the prompt as its last argument.
  Its environment has `AK_HOME`, `AK_LANE`, `AK_RUN_DIR`,
  `AK_BIN` and `AK_TOKEN`.
- It reports alive through `ak hook claude <event>`:
  `UserPromptSubmit` at start, `PostToolUse` heartbeats while
  it waits, `Stop` after it reports.

### Inbox and outbox

- `inbox/<lane>-<run>.json`, written by the shim:
  `{"protocol": 1, "lane", "run", "cwd", "prompt", "run_dir", "ts"}`.
  `cwd` is the lane worktree.
  The agent works and commits there.
- `outbox/<lane>-<run>.json`, written by the Muse agent:
  `{"summary", "pr_title", "pr_body"}` for a change,
  or `{"no_change": true, "summary"}` for none.

Write the outbox to a temp file in the same directory, then rename it into place, so the shim never reads a half-written file.

Send `pr_title` and `pr_body` only for a change
on a lane with `pr` delivery.

### Run end and failure

- If no outbox file appears within 30 minutes, the run fails.
- Invalid outbox JSON, a non-object outbox, or a non-string
  `summary`, `pr_title` or `pr_body` fails the run
  with a `StopFailure` hook.
- Otherwise the shim calls `ak worker complete`, or its no-change form.
  If the kernel refuses `pr_title` and `pr_body` because the lane has no `pr` delivery,
  the shim retries without them. Any other failure fails the run.
- On success the shim fires `Stop` and stays alive for the kernel to end the session.

For implementation detail, read `demo/muse-cli` and the [code map](internals.md#code-map).

## Limits

- Verified on muse-cli 0.1.0 only.
  Other versions need `AK_ALLOW_UNVERIFIED=1`.
- No skills pack. That is why it cannot review.
- No model or effort choice (`agy` has the same limit).
  It ignores the model and effort defaults.
  It refuses a lane that sets either.
- No resume. A relaunch starts fresh from the brief.
  Only the lane's stored state carries over.
- No interrupt. The shim never reads its terminal.
  Steer messages or nudges typed at it are lost.
- No worker questions in v1.
  The agent cannot ask the captain anything.
- No usage is recorded for muse runs.

The bridge directory is trusted local state.
Whoever can write the outbox can complete the lane.
Keep it on the operator's machine, like the rest of `AK_HOME`.
