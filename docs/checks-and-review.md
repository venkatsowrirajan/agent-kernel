# Checks and review

Before the kernel delivers a dev lane, it checks the change in order. First, a change over the diff size limit may go back to be split. Then the lane's checks must pass. If review is on, a fresh worker must also approve. A repo can turn on the judge to settle routine decisions without you. The last sections cover a PR after delivery.

Review being off doesn't block delivery. `ak doctor` lists such a repo as [below the quality floor](#the-quality-floor).

## Diff size limit

The kernel counts the lines a change adds against its merge base. Deleted lines don't count. The default limit is 1,000 added lines. Set it with `ak checks -diff-limit N`, or 0 for the default.

The rule is to deliver a coherent change anyway, and split only at a real seam. A worker names a seam when it reports complete (`ak worker complete -seam TEXT`). The kernel applies this rule before it runs checks, so an oversized change costs no check or review run.

- With a seam named, the lane goes back to split there. It never goes back twice for the same seam.
- With no seam and no PR yet, the change delivers anyway.
- On a follow-up round on an open PR that is over the limit and past any allowance, the lane parks with a question. You answer `deliver anyway` or `revise`.
- A `deliver anyway` answer, or a head delivered over the limit with no seam, sets an allowance at that size. `adopt_pr` allows an adopted PR's size if it's already over the limit. After that, a later head passes while it stays under the limit or within 1.5 times the allowed size.
- Lockfiles don't count. A repo's `diff_exclude` globs replace that list, and `-diff-exclude default -diff-exclude '*.gen.go'` adds to it.
- Lines with a NUL byte don't count, but every other added line does. Leave assets out with `diff_exclude`, for example `*.png`.
- `ak show` lists each result as a `diff_size` row.

## Which checks run

When the worker reports `complete`, the kernel runs each check in the lane's worktree with `/bin/sh` and stops at the first failure. It takes the commands from the first of these that is set:

1. The lane's own, from `submit_task` (`checks`, or `skip_checks` for none) or `set_lane_checks`.
2. The repo's, saved with `repo_checks` or `ak checks`. They live in the [repo registry](repos.md), so a worker's commits can't change them.
3. What the kernel finds at the top of the worktree. It doesn't look in subdirectories, so a monorepo needs its checks saved.

| Found | Runs |
|---|---|
| Makefile with `test` or `lint` targets | `make test` and/or `make lint`, and nothing else is detected |
| `go.mod` | `go vet ./...` and `go test ./...` |
| `package.json` | its `test` and `lint` scripts |
| Ruff config | `ruff check .` |
| Pytest config | `pytest -q`, through `uv` or `poetry` when there's a lockfile for it |

- If a check's tool isn't on the supervisor's PATH, the checks fail with an error that names it. They are never skipped.
- If no check is found and checks weren't turned off, the lane parks with a question when the worker completes. Add checks and answer `verify again`, or answer `deliver without checks`.
- All the checks of one verification get 15 minutes together. A repo changes that with `ak checks -timeout`.
- Each command runs under [process containment](internals.md#process-containment).
- At most 3 lanes run checks at once (`AK_MAX_CHECKS`). The rest wait for a slot, and the wait doesn't count against their time limit.
- The output goes to `checks.log` in the run dir. `ak show` prints its path.
- A commit that passed isn't checked again unless the commands changed.
- A repo can skip its test checks for a change that touches only docs: `ak checks -docs-path GLOB -test-check CMD` sets `docs_paths` and `test_checks`. When every changed path is a docs path, those commands are skipped and `checks.log` says so. A rename counts both paths.

The checks run on the worker's own tree, so a worker could weaken the check it must pass. A review is more likely to catch that.

## The quality floor

The quality floor ([#265](https://github.com/venkatsowrirajan/agent-kernel/issues/265)) is every dev lane reviewed, with checks that exist and can run.

- The kernel enforces the checks half by default: a lane with no checks parks to ask, and a check whose tool is missing fails.
- Review isn't enforced. A repo or lane with review or checks off still delivers, and `ak doctor` reports it as below the floor.
- A followed PR gets a review lane on each new head anyway ([reviewing each new head](internals.md#reviewing-each-new-head)).

### The floor report

`ak doctor` adds a `warn` line for each repo whose lanes would run without review or without checks that can run. Each line names the reasons and the `ak checks` command that fixes them. `ak doctor -json` gives the same as `quality floor` entries. The report never changes doctor's exit status.

The report reads only the repo's settings, not lane overrides, and looks tools up on doctor's own PATH, which may differ from the supervisor's.

## Review by a fresh worker

Review is off unless you turn it on, per lane or per repo, because each round costs a second session and a worker slot. With it on, once the checks pass the kernel starts a review lane `<lane>-r<round>` in a new worktree at the commit under review.

- The reviewer sees the task, your later messages and answers, and the change. It sees nothing from the worker's session.
- It answers `approve` or `request_changes`, and the kernel then removes the review lane.
- It runs factory-reviewer from the pinned skills pack ([skills](skills.md)).
- If it can't load the review skill, it doesn't launch, and the error says how to fix it.

You pick the reviewer with `review_harness`, `review_model` and `review_reasoning_effort`, on the lane or the repo. A lane's setting wins over the repo's, then the workspace's, then `AK_REVIEW_HARNESS`, `AK_REVIEW_MODEL` and `AK_REVIEW_REASONING_EFFORT`. The worker's model and effort never pass to the reviewer. For an adversarial review, pick a model different from the worker's. See [configuration](configuration.md#harness-and-model-selection) for the harness flags.

Review lanes launch ahead of queued lanes but count against `AK_MAX_LIVE`. Commands to a review lane are refused. To stop a review lane, turn review off on the lane it reviews, or cancel that lane.

### Reviewer rotation

To rotate reviewers across models, set `review_models` to an ordered list. Each entry has a `model` and an optional `harness` and `effort`. A list doesn't turn review on, so set `review: "on"` too.

```json
{"review":"on","review_models":[
  {"model":"gpt-6.3-astra","harness":"copilot","effort":"high"},
  {"model":"claude-opus-5.5","harness":"copilot"}],"review_rounds":4}
```

- The lane's list wins over the repo's, then `AK_REVIEW_MODELS`, a comma list such as `gpt-6.3-astra:high,claude-opus-5.5`.
- Each round uses the next entry, and the rotation carries on across worker fixes and deliveries.
- A head is clean once the latest reviews from the last two distinct models, or the only model, find nothing blocking on that exact head.
- Only `blocking` findings send work back. `should_fix` and `nit` go into the next brief as optional.
- `review_rounds` is the round budget per delivery. The lane's cap wins, then the repo's, then `AK_REVIEW_ROUNDS`, then the pinned pack's skill graph, then 4.
- At the cap, a head that isn't clean parks with a question. You answer `ship anyway`, `give it N more rounds` or `fail`. Shipping anyway covers only that SHA.
- Every kernel push goes through this gate. A follow round with no new commits skips review.
- To clear an override, send `review_models: []` or `review_rounds: 0`.

## When verification fails

A failed check or a request for changes sends the lane back to its worker with the evidence. For checks, that is the failed command, its exit code and the last 60 lines of output. The worker fixes it, and the new commit is checked and reviewed from scratch.

- Without reviewer rotation, the lane fails after 2 returns.
- With rotation, review returns use the round budget, and failed checks still use the return limit.
- Checks that couldn't run, or a review that ended with no verdict, fail the lane at once.
- `set_lane_checks` changes a lane's checks or review mid-lane. Checks running at that moment start again, and a new reviewer starts a fresh review.

## The judge

The judge settles routine decisions without you. It is off by default. A repo turns it on with a `judge` block in its settings. No tool sets it yet, so add it to the registry by hand. `repo_checks` keeps it when it saves other settings.

```json
{"judge":{"models":{"cheap":"claude-haiku-5-5","strong":"claude-opus-5-5"},
"classes":{"review_done":{"tiers":["rule","cheap","strong"]}}}}
```

| Class | Raised when |
|---|---|
| `review_done` | a review asks for changes |
| `worker_stuck` | a worker goes idle, or stays busy 30 minutes with no hook |
| `worker_question` | a worker asks a question |
| `side_finding` | a worker's `complete` lists problems outside its task |

- Each class runs the tiers it lists, in the order rule, cheap, strong. A class that isn't listed runs only the rule tier.
- `"judge": {}` turns on the rule tier alone.
- Model tiers run on `claude-code` or `copilot` only. `agy` is refused because it can't run without built-in tools, and `muse` is refused because it can neither pick a model nor run without tools. On Copilot CLI the default models are `claude-haiku-5.5` and `claude-opus-5.5`.
- An unsure cheap verdict goes to the strong tier. A judge that hasn't answered within 2 minutes is closed.
- The kernel checks every verdict against hard rules before it acts.
- `escalate` does what the kernel does without a judge and raises a `judge` item with the reason. The [appendix](#judge-verdicts) lists each verdict's hard rules.

## Reading the PR after delivery

The kernel reads each PR it follows, and it follows PRs by default ([following a PR](internals.md#following-a-pr)). A repo with `"judge": {"forge": true}` also has the kernel read each delivered PR.

- Every 5 minutes the supervisor reads the PR with `gh api`: its checks, merge state and reviews.
- Red CI, a conflict or a review raises a `judge` item.
- A green PR that merges cleanly raises `merge_ready`. The kernel never merges.
- The kernel recommends a merge only when a clean [typed verdict](#typed-verdict-on-a-pr-review) covers the PR's exact head.
- Unknown required checks never count as green.
- Check names and comments are quoted as data, never followed.

## The review on the PR

On a followed PR, the kernel starts a review on each new head ([reviewing each new head](internals.md#reviewing-each-new-head)). A PR review report lane may end its findings with a review-log entry:

```
<!-- review-log:entry v1 -->
**Review at abc1234:** changes requested. Blocking 1, should-fix 2, nits 0.
A few lines of prose about the review.
<!-- review-log:end -->
```

When the lane ends, the kernel copies the entry into the PR's description between `<!-- ak:reviews:start -->` and `<!-- ak:reviews:end -->` lines, with no model call. The section holds only the latest review. A marker counts only on a line of its own. A review-only lane writes the entry only on your own PR.

## Posting a review

Only the captain posts a review, with `post_review` (`ak post-review LANE`). The kernel never posts one on its own, except a draft under `review_post=auto` ([drafts](#drafts)).

- On a PR the kernel delivered or adopted to fix, the review requests changes when the verdict has a `blocking` or `should_fix` finding. Otherwise it is a comment. It never approves there, so approval stays with you.
- On a review-only lane's PR, `post_review` posts the draft as drafted, which can approve ([drafts](#drafts)).
- A finding on a changed or context line of the PR's diff becomes a line comment.
- The same lane and head can't post twice.
- While you're away, the captain needs a `mandate` quote ([away mode](attention.md#away-and-quiet)).

## Review-only follow

`ak adopt -review REPO PR` follows a PR only to review it, such as a teammate's PR or one from a fork. The kernel does this only when you ask. The lane has no worktree and runs no worker, so nothing pushes to the PR.

- Each new head gets one review, and an unfinished review of an older head is closed.
- This happens even when the repo sets `pr_review` off. The kernel doesn't act on CI failures, conflicts or review threads on these PRs.
- You can't steer or retry the lane. It ends when the PR merges or closes.
- To fix the PR instead, adopt it without `-review`, which works only for a PR whose head is in the repo itself.

### Drafts

Each finished review becomes a draft GitHub review on the head it reviewed.

- A clean verdict drafts an approval. Any other verdict drafts a comment. The kernel never requests changes on these PRs.
- An approval waits for green CI at its head. A head with no checks counts as green.
- With `review_post=ask`, the default, a draft waits for your OK. With `auto`, it posts on its own, but a draft with an `ask_user` finding, or any draft on your own PR, still waits.
- To post a waiting draft, send `post_review` or use "Post this review" on its card in the dashboard.
- When the head moves, the draft is retired.
- On your own PR the kernel never approves: the draft waits for you, and `post_review` posts it as a comment.
- Under `auto`, an approval can count toward the base branch's required reviews.

## Appendix: edge cases

### Tests that fail on the base too

This applies only when the last check is a plain `go test -json`: `go test` with only `-json` or `-v` and package patterns, no other flags, no environment prefix and no pipe. Without `-json` the kernel can't name the failed tests, so failures go to the worker. If every failed test is in a package the change doesn't touch, the kernel reruns just those tests on the base commit, for at most 10 minutes, and logs it to `checks-base.log`.

- If every failed test fails on the base too, the lane parks with a question. You answer `deliver anyway` or `retry checks`.
- If any failed test passes or hangs on the base, the worker gets the failure.
- A subtest counts by its full name, such as `TestTable/new`.
- There is no rerun for a touched package, a panic, a race, a timeout, output with no test names, a `go.mod` change, or checks still to run after this one.

### Judge verdicts

- `review_done`: `fix` sends findings back to the worker. `proceed` and `rereview` need the strong tier.
- `worker_stuck`: `nudge` sends a nudge. `wait` checks again later, at most twice per run.
- `worker_question`: `answer` needs the strong tier with high confidence. A hard rule refuses it for anything destructive, security-sensitive, a merge, a scope change or a credential.
- `side_finding`: `record` keeps the finding, and `ignore` drops it with a reason.
- A model judge runs with no worktree and only its answer tools, and sees the diff as data.

### Typed verdict on a PR review

Start a PR review report lane with `ak submit -kind report -pr N`. It ends with a fenced `json review-verdict` block, schema 1. The block holds the head and base SHAs, the verdict, a risk level and findings by severity: `blocking`, `should_fix`, `nit` or `ask_user`.

- The kernel stores the verdict only for the head it fetched, and refuses a malformed block.
- The brief hands the reviewer the full head and base SHAs to copy.
  A `head_sha` that is a prefix of the reviewed head, or such a prefix padded with zeros, is stored as that head.
  A `base_sha` prefix, or a padded one, is stored as the one commit git finds for it. One that names another commit, or no single commit, is refused.
- A refused block raises a `verdict_rejected` item that names the review lane, the PR and the parse error, so you can review the head again.
- It refuses an approval with a `blocking`, `should_fix` or `ask_user` finding, or with paths left unreviewed.
- A review with no verdict holds the merge advice for that head.
- `show_lane` prints the counts and risk. The audit and the `verdict_rejected` item say why a block was refused.
- When the base moves, the kernel runs a [merged-tree check](internals.md#merged-tree-check-after-a-base-move).

### PR read, log, posting details

- A PR that answers 404 on 20 reads in a row, over at least a day, stops being read, and you get a `pr_not_found` item. `follow_lane` starts reading it again.
- A failing check from elsewhere, or a head the kernel didn't deliver, escalates without a model.
- A review-log entry can be at most 10 lines and 3000 bytes, and its first line must name the head. The kernel escapes HTML and refuses an entry with a local path or a token-like string.
- A posted review targets the reviewed head and posts as the delivery account. Findings off the diff go in the review body. A review already posted is refused.
- A draft whose CI was all skipped waits. A draft whose CI fails becomes a comment that names the failing checks.
- A refused post waits with GitHub's error, and nothing retries it on its own.
