# Meta Muse (`muse` harness, experimental)

`muse` runs workers on Meta's Muse Code CLI.
The kernel starts `muse` in tmux or hc, as it starts the other harnesses.
The worker reports through `"$AK_BIN" worker`, as an `agy` worker does.

It is experimental.
The adapter follows Muse Code 0.1.0 as others recorded it, and hasn't yet been run against a live `muse` here.

## Run a worker on muse

Pick `muse` per lane, as a repo or workspace default,
or with `AK_HARNESS=muse` or `ak supervise -harness muse`:

```
ak submit -repo ~/src/app -harness muse -review-harness claude-code "Fix the flaky retry test"
```

Muse can't review yet, so the example names another reviewer.

- `AK_MUSE` names the binary. The default is `muse`.
- If `muse` (the default) is not on PATH, the supervisor starts without muse.
  A `-harness muse` submit is then refused.
- If `muse` is the default harness, or `AK_MUSE` names a missing path,
  the supervisor fails to start.

## Login

Muse logs in with `META_API_KEY` or a stored `~/.config/muse/auth.json`
(under `XDG_CONFIG_HOME` when that is set).
Run `muse login` or `muse auth set --api-key-stdin` once to store one.

- Workers get `META_API_KEY`, the proxy variables and `WRITE_LIKE_ME_RULES` from the supervisor.
  `AK_PASS_ENV` adds more.
- The kernel checks for one of the two before launch.
  With neither, the lane fails with `worker not logged in`.
- Without a login, muse waits forever at a device-code sign-in screen.
  The kernel reads that screen and fails the lane the same way, instead of waiting.

## How the kernel drives it

- **Launch.** `muse --yolo` with the brief as its prompt.
  `--yolo` skips approvals and the workspace trust dialog.
- **Rules.** Every launch sets `MUSE_EXPERIMENTAL_FOREIGN_PERSONAL_CONTEXT_KILL=on`.
  Otherwise muse sends your `~/.claude` rules to Meta-hosted inference.
  The repo's own `AGENTS.md` still loads.
- **Busy and idle.** Muse has no hooks.
  The kernel reads each turn's start and end from the session log,
  `$XDG_DATA_HOME/muse/sessions/YYYY/MM/DD/<session>/session.jsonl`.
  So launch grace, idle checks, nudges and steering work as with the other harnesses.
- **Interrupt.** One Escape ends the turn, then Ctrl+U clears the prompt muse puts back.
- **Resume.** A relaunch after a session that did work runs `muse resume <session>`,
  then types a pointer to the new brief.
  With no session on record, it starts fresh.
- **Versions.** Verified on 0.1.0.
  Muse updates itself every hour, so a newer 0.1 patch runs with a warning.

## Limits

- No skills pack, so it can't review. `review_harness: muse` is refused.
- The kernel doesn't select a model or effort on muse yet.
  It ignores the defaults, and refuses a lane that sets either.
- The judge's model tiers refuse muse. Its rule tier works.
- No usage is recorded for muse runs.
