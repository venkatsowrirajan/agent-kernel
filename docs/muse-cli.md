# Meta Muse (`muse` harness)

`muse` is a first-class harness for workers and reviewers, and the captain
can drive the factory from a Muse session. The transport is still a bridge:
`demo/muse-cli` speaks the Claude Code CLI surface the kernel's claude
adapter drives, and hands the model work to a Muse agent through files.
A native muse-cli can replace the shim by implementing the contract below;
nothing in the kernel changes when it does.

## Roles

- **Worker.** `ak submit -harness muse`, a repo or workspace default, or
  `AK_HARNESS=muse` / `ak supervise -harness muse`. `AK_MUSE` names the
  binary (default `muse-cli`, skipped at supervisor start if not on PATH
  unless it is the default harness). Model and effort cannot be selected:
  defaults are ignored and a lane that sets one is refused, like `agy`.
- **Reviewer.** `-review-harness muse`, `AK_REVIEW_HARNESS=muse`, or a repo
  `review_harness` of `muse` runs review lanes on Muse. The verdict comes
  back through the same worker report path as every harness. Review-model
  rotation needs named models, so a muse reviewer is a single reviewer,
  not a rotation entry.
- **Captain.** A Muse session drives the factory through the same `ak`
  CLI and MCP tools as any captain: submit, steer, approve replies, read
  bearings. `ak doctor` and captain setup probe `AK_MUSE` for version and
  login, and bearings warns when a muse run is outside the verified
  versions. There is no captain skills pack for Muse yet.
- **Judge.** Model tiers need a harness that can pick a model and run
  tool-less, so judge `harness` accepts `claude-code` or `copilot` only;
  `agy` and `muse` are refused at config validation. The rule tier is
  harness-independent.

## Bridge protocol v1

The shim is launched like Claude Code: `--version` prints
`0.1.0 (Meta Muse)`, `auth status` prints a JSON login object, and a run
gets the prompt as its last argument with `AK_LANE`, `AK_RUN_DIR` and
`AK_BIN` in the environment. It reports liveness through
`ak hook claude <event>`: `UserPromptSubmit` at start, `PostToolUse`
heartbeats while waiting, `Stop` after reporting.

Work crosses through `$MUSE_BRIDGE_DIR` (default `~/.muse-bridge`):

- `inbox/<lane>.json`, written by the shim:
  `{"protocol": 1, "lane", "cwd", "prompt", "run_dir", "ts"}`. `cwd` is
  the lane worktree; the agent works and commits there.
- `outbox/<lane>.json`, written by the Muse agent:
  `{"summary", "pr_title", "pr_body"}` for a change, or
  `{"no_change": true, "summary"}` for none. `pr_title`/`pr_body` are
  only sent on `pr` delivery; the shim retries `complete` without them
  when the kernel refuses.

The shim then calls `ak worker complete` (or the no-change form), fires
the `Stop` hook, and stays alive until the kernel ends the session. A
30-minute wait with no outbox file fails the run. Steer messages, worker
questions and resume are not carried by v1: a relaunch starts fresh from
the brief, and the lane's stored state is what carries over.

## Limits

Verified on muse-cli 0.1.0 only; other versions need
`AK_ALLOW_UNVERIFIED=1`. No skills pack, resume, model or effort
selection. The bridge directory is trusted local state: whoever can write
the outbox can complete the lane, so keep it on the operator's machine,
like the rest of `AK_HOME`.
