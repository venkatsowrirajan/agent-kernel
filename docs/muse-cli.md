# Meta Muse (`muse` harness, experimental)

`muse` is an experimental harness, first-class for workers, and the captain
can drive the factory from a Muse session. It cannot review yet. The transport is still a bridge:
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
- **Reviewer.** Muse cannot review yet: the harness cannot load the factory
  skills pack, so a review lane on it would be refused at launch.
  `review_harness: muse` on a lane, repo, workspace or rotation entry is
  refused when it is set, the way `judge.harness: muse` is.
  `AK_REVIEW_HARNESS=muse` is not checked at supervisor start. A lane
  that would review on muse, whether from that env setting or from a muse
  worker's fallback, is refused when it is submitted with review on (or
  on for its repo) and when `set_lane_checks` turns review on. If review
  starts on muse anyway, say because the repo turned review on later, the
  lane parks with a question: change its review with `set_lane_checks`
  and answer `verify again`, or answer `fail`. A muse worker lane with
  review on needs an explicit `-review-harness copilot` or `claude-code`,
  or review off.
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

Work crosses through `$MUSE_BRIDGE_DIR` (default `$AK_HOME/muse-bridge`,
scoped to one kernel, directories mode 0700). Files are keyed by lane and
run, so a relaunch never replays an earlier result: the shim clears the
lane's stale bridge files at start and deletes the outbox only after
`ak worker complete` succeeds. Write the outbox to a temp file in the same
directory and rename it into place, so the shim never reads a half-written
file. Malformed JSON, or a `summary`, `pr_title` or `pr_body` that isn't
a string, fails the run with `StopFailure`, no traceback.

- `inbox/<lane>-<run>.json`, written by the shim:
  `{"protocol": 1, "lane", "run", "cwd", "prompt", "run_dir", "ts"}`.
  `cwd` is the lane worktree; the agent works and commits there.
- `outbox/<lane>-<run>.json`, written by the Muse agent:
  `{"summary", "pr_title", "pr_body"}` for a change, or
  `{"no_change": true, "summary"}` for none. `pr_title`/`pr_body` are
  only accepted on `pr` delivery; the shim retries `complete` without
  them only on that specific kernel refusal, and exits nonzero if
  `complete` ultimately fails.

The shim then calls `ak worker complete` (or the no-change form), fires
the `Stop` hook, and stays alive until the kernel ends the session. A
30-minute wait with no outbox file fails the run. The shim never reads
its terminal, so it cannot be interrupted and steer messages or nudges
typed at it are lost (`CanInterrupt` is false). Worker questions and
resume are not carried by v1 either: a relaunch starts fresh from the
brief, and the lane's stored state is what carries over.

## Limits

Experimental until a native muse-cli exists. Verified on muse-cli 0.1.0
only; other versions need `AK_ALLOW_UNVERIFIED=1`. No skills pack,
resume, interrupt, model or effort selection. The bridge directory is trusted local state: whoever can write
the outbox can complete the lane, so keep it on the operator's machine,
like the rest of `AK_HOME`.
