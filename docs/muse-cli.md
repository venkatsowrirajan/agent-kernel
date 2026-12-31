# Meta Muse (`muse` harness, experimental)

`muse` runs workers. A Muse session can also act as captain. It cannot
review yet.

`demo/muse-cli` is a shim, not a native muse-cli. It speaks the Claude
Code CLI surface the kernel's claude adapter drives. It hands the work
to a Muse agent through files. A native muse-cli can replace it by
meeting the contract below, with no kernel change.

## Roles

- **Worker.** Pick it per lane, as a repo or workspace default, or with
  `AK_HARNESS=muse` / `ak supervise -harness muse`:

  ```
  ak submit -repo ~/src/app -harness muse -review-harness claude-code "Fix the flaky retry test"
  ```

  `AK_MUSE` names the binary. The default is `muse-cli`. If that default
  is not on PATH, the supervisor skips it at start, unless `muse` is the
  default harness. A missing custom `AK_MUSE` path fails the start.
  Model and effort cannot be picked. Defaults are ignored. A lane that
  sets one is refused, like `agy`.
- **Reviewer.** Muse cannot review yet. It cannot load the factory
  skills pack, so a review lane on it would fail at launch. Setting
  `review_harness: muse` on a lane, repo, workspace or rotation entry,
  or `judge.harness: muse`, is refused at once.
  `AK_REVIEW_HARNESS=muse` is not checked at supervisor start. A lane
  that would review on muse is refused at submit, and again if
  `set_lane_checks` turns review on. That covers a muse worker whose
  reviewer falls back to muse. If review still starts on muse, say the
  repo turned review on later, the lane parks with a question. Change
  its review with `set_lane_checks` and answer `verify again`, or answer
  `fail`. A muse worker with review on needs another reviewer, such as
  `-review-harness claude-code`, `copilot` or `agy`. Or turn review off.
- **Captain.** A Muse session drives the kernel through the same `ak`
  CLI and MCP tools as any captain: submit, steer, approve replies,
  read bearings. `ak doctor` and captain setup check
  `AK_MUSE` for version and login. Bearings warns when a muse run used
  a version outside the verified set. There is no captain skills pack
  for Muse yet.
- **Judge.** Model tiers need a harness that can pick a model and run
  with no tools. Judge `harness` accepts `claude-code` or `copilot`
  only. `agy` and `muse` are refused when the config is checked. The
  rule tier does not depend on the harness.

## Bridge protocol v1

The shim starts like Claude Code. `--version` prints
`0.1.0 (Meta Muse)`. `auth status` prints a JSON login object. A run
gets the prompt as its last argument. `AK_LANE`, `AK_RUN_DIR` and
`AK_BIN` are in its environment. Liveness goes through
`ak hook claude <event>`: `UserPromptSubmit` at start, `PostToolUse`
heartbeats while it waits, `Stop` after it reports.

Work crosses through `$MUSE_BRIDGE_DIR`, default
`$AK_HOME/muse-bridge`, scoped to one kernel, directories mode 0700.
Files are keyed by lane and run, so a relaunch never replays an earlier
result. The shim clears the lane's stale bridge files at start. It
deletes the outbox only after `ak worker complete` succeeds. Write the
outbox to a temp file in the same directory, then rename it into place,
so the shim never reads a half-written file. Bad JSON, a
non-object outbox, or a `summary`, `pr_title` or `pr_body` that is not
a string fails the run with `StopFailure`. No traceback.

- `inbox/<lane>-<run>.json`, written by the shim:
  `{"protocol": 1, "lane", "run", "cwd", "prompt", "run_dir", "ts"}`.
  `cwd` is the lane worktree. The agent works and commits there.
- `outbox/<lane>-<run>.json`, written by the Muse agent:
  `{"summary", "pr_title", "pr_body"}` for a change, or
  `{"no_change": true, "summary"}` for none. `pr_title` and `pr_body`
  fit only a change on `pr` delivery. The shim retries `complete`
  without them only on that one kernel refusal. If `complete` still
  fails, the shim exits nonzero.

The shim then calls `ak worker complete`, or its no-change form, fires
`Stop`, and stays alive for the kernel to end the session. No outbox
file within 30 minutes fails the run. The shim never reads its
terminal, so it cannot be interrupted (`CanInterrupt` is false) and
steer messages or nudges typed at it are lost. V1 carries no worker
questions and no resume either. A relaunch starts fresh from the brief.
The lane's stored state is what carries over.

## Limits

Verified on muse-cli 0.1.0 only. Other versions need
`AK_ALLOW_UNVERIFIED=1`. There is no skills pack, resume, interrupt,
model or effort selection. No usage is recorded for muse runs.

The bridge directory is trusted local state. Whoever can write the
outbox can complete the lane. Keep it on the operator's machine, like
the rest of `AK_HOME`.
