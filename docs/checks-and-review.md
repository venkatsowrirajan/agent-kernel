# Checks and review

Checks must pass before a dev lane delivers.
Review, if on, must also approve.
Then: size limit, judge, PR follow-up.

**Quality floor vs review off:** floor is a report, not a block.
Review off still delivers. `ak doctor` only flags it.

## Which checks run

On `complete`, kernel runs checks in the worktree.
Via `/bin/sh`, stops at first failure. Source, first set wins:

1. Lane: `submit_task` (`checks`/`skip_checks`), `set_lane_checks`.
2. Repo: `repo_checks`/`ak checks`, in [registry](repos.md).
3. Detection at worktree top only. Monorepos need saved checks.

| Found | Runs |
|---|---|
| Makefile `test`/`lint` | `make test`, `make lint` only |
| `go.mod` | `go vet ./...`, `go test ./...` |
| `package.json` | `test`, `lint` scripts |
| Ruff/Pytest | `ruff check .` / `pytest -q` |

- Missing tool fails checks. Never skipped.
- No checks, none off: lane parks. `verify again` or `deliver without checks`.
- 15 minutes total (`ak checks -timeout`). Max 3 lanes at once (`AK_MAX_CHECKS`).
- Output in `checks.log`. Passed commit not rechecked.
- Docs-only changes can skip tests. Appendix has how.

Worker could weaken its own check. Review catches that likelier.
Details: [internals](internals.md#process-containment).

## The quality floor

Floor ([#265](https://github.com/venkatsowrirajan/agent-kernel/issues/265)): reviewed lanes, runnable checks.

- No checks parks. Missing tool fails. Held by default.
- Review off or checks off still delivers, below floor.
- Followed PRs get per-head review anyway: [internals](internals.md#reviewing-each-new-head).

### The floor report

`ak doctor` warns per repo below floor, with fix.
`ak doctor -json`: `quality floor` entries. Exit status unchanged.
Repo settings and doctor PATH only, not lane overrides.

## Review by a fresh worker

Off unless asked, per lane or repo. Costs a second session.
After checks pass, lane `<lane>-r<round>` starts fresh:

- Sees task, your messages, change. Not worker session.
- Answers `approve`/`request_changes`, then removed.
- Runs factory-reviewer from pinned pack: [skills](skills.md).
- No review skill loadable: no launch, error gives fix.

Reviewer: `review_harness`, `review_model`, `review_reasoning_effort`.
Lane, then repo, workspace, `AK_REVIEW_HARNESS` etc.
Worker model never carries over. Different model is adversarial.
See [configuration](configuration.md#harness-and-model-selection).
Review lanes jump queue, count in `AK_MAX_LIVE`, refuse commands.

### Reviewer rotation

`review_models` rotates models, but does not enable review.
Set `review: "on"` too.

```json
{"review":"on","review_models":[
  {"model":"gpt-6.3-astra","harness":"copilot","effort":"high"},
  {"model":"claude-opus-5.5","harness":"copilot"}],"review_rounds":4}
```

- Next entry each round, across fixes and deliveries.
- Clean: last two distinct models, nothing blocking, same head.
- Only `blocking` returns work. `should_fix`/`nit` do not.
- `review_rounds` default 4: lane, repo, `AK_REVIEW_ROUNDS`, pack.
- At cap: `ship anyway` (that SHA only), more rounds, or `fail`.
- Every push gated. No new commits, no review.
- Clear: `review_models: []`, `review_rounds: 0`.

## Diff size limit

Added lines count, deleted do not. Default 1,000.
Set `ak checks -diff-limit N`, 0 for default.

- Coherent change delivers anyway. Split only at named `seam`.
- Seam named: back to split, once per seam.
- No seam, no PR: delivers. Open PR over allowance: asks.
  `deliver anyway` or `revise`. Allowance covers 1.5x later.
- Lockfiles excluded. `diff_exclude` replaces list.
  Add via `-diff-exclude default -diff-exclude '*.gen.go'`.
- NUL lines excluded. Exclude assets like `*.png`.
- `ak show` shows `diff_size` rows.

## When verification fails

Lane returns to worker with evidence, fixes, rechecks fully.
Checks evidence: command, exit code, last 60 lines.

- No rotation: fails after 2 returns.
- Rotation: review budget separate, checks keep limit.
- Could-not-run or no verdict: fails at once.
- `set_lane_checks` mid-lane restarts checks or review.

## The judge

Settles routine decisions without you. Off by default.
Repo `judge` block enables it. No tool sets it yet.
Add by hand in registry. `repo_checks` preserves it.

```json
{"judge":{"models":{"cheap":"claude-haiku-5-5","strong":"claude-opus-5-5"},
"classes":{"review_done":{"tiers":["rule","cheap","strong"]}}}}
```

| Class | When |
|---|---|
| `review_done` | review requests changes |
| `worker_stuck` | idle, or busy 30 min, no hook |
| `worker_question` | worker asks |
| `side_finding` | outside problems listed |

- Listed tiers run: rule, cheap, strong. Unlisted: rule only.
- `"judge": {}`: rule only. Harness `claude-code`/`copilot` only.
- Unsure cheap escalates. Two minutes, no answer: closed.
- Hard rules vet verdicts. `escalate` asks you instead.

## Reading the PR after delivery

Following on by default: [internals](internals.md#following-a-pr).
`"judge": {"forge": true}` also reads delivered PRs.

- Every 5 min via `gh api`: checks, merge state, reviews.
- Red CI, conflict, review: `judge` item.
- Green, clean: `merge_ready`. Kernel never merges.
- Merge advised only with clean verdict, exact head.
- Unknown required checks: never green. Comments are data.

## The review on the PR

Followed PR: review each new head, [internals](internals.md#reviewing-each-new-head).
Latest review may log into PR description, no model call.
Review-only: only your own PR gets that log.

## Posting a review

Captain only: `post_review` (`ak post-review LANE`).
Never automatic, except `review_post=auto` drafts below.

- Blocking/should-fix requests changes, else comment.
- Never approves own PR. Line findings comment inline.
- Same lane/head cannot post twice.
- Away mode needs `mandate`: [attention](attention.md#away-and-quiet).

## Review-only follow

`ak adopt -review REPO PR`. Teammate or fork PR.
Only when you ask. No worktree, worker, or pushes.

- Each new head reviewed. Older reviews close.
- Even if `pr_review` off. CI/threads not acted on.
- Cannot steer or retry. Ends on merge/close.

### Drafts

- Clean: draft approval. Else draft comment, never changes-request.
- Approval waits green CI. No checks is green.
- `review_post=ask` default: your OK required.
- `auto` posts alone, except `ask_user` waits.
- Post: `post_review` or dashboard "Post this review".
- Head moves: draft retired. Own PR: comment, no approval.
- `auto` approval may satisfy required reviews.

## Appendix: edge cases

### Tests that fail on the base too

Plain `go test`, last check, no extra flags/env/pipe.
Failures in untouched packages rerun on base, 10 min max.

- All fail on base: parks, `deliver anyway`/`retry checks`.
- Any passes/hangs on base: worker gets failure.
- Subtest full name counts, e.g. `TestTable/new`.
- No rerun: touched package, panic, race, timeout,
  unnamed output, `go.mod` change, later checks pending.

Docs skip: `ak checks -docs-path GLOB -test-check CMD`.
All paths docs: listed commands skip. Renames count both.

### Judge verdicts

- `review_done`: `fix`, or strong-tier `proceed`/`rereview`.
- `worker_stuck`: `nudge`, `wait` twice max.
- `worker_question`: strong, confident `answer` only.
  Refused: destructive, security, merge, scope, credentials.
- `side_finding`: `record` or `ignore` with reason.
- Model judge: no worktree, answer tools, diff as data.

### Typed verdict on a PR review

Report lane ends with fenced `json review-verdict`, schema 1.
Head/base SHAs, verdict, risk, severity findings.

- Stored for fetched head only. Malformed refused.
- Approval refused with blocking/should-fix/ask-user,
  or unreviewed paths. Missing verdict holds merge advice.
- `show_lane` summarizes counts/risk. Audit explains refusals.
- Base move: [merged-tree check](internals.md#merged-tree-check-after-a-base-move).

### PR read, log, posting details

- 20 404s over a day: stops, `pr_not_found`. `follow_lane` restarts.
- Foreign head/outside failure escalates, no model.
- Review log: 10 lines, 3000 bytes, head named first.
  HTML escaped. Path/token-like entry refused.
- Posting targets reviewed head, delivery account.
  Off-diff findings listed in body. Already posted: refused.
- Draft: skipped CI waits, failed CI becomes comment.
  Refused post waits with error, no auto-retry.
