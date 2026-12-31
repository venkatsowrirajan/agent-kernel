# Checks and review

Before the kernel delivers a dev lane, the lane's checks must pass. If review is on, a fresh worker must also approve the change. A diff size limit caps how much one delivery can add. The judge and the PR sections cover decisions after delivery: reading the PR, reviewing each new head, and posting a review.

## Which checks run

When the worker reports `complete`, the kernel runs each check command in the lane's worktree with `/bin/sh` and stops at the first failure. The commands come from the first of these that's set:

1. The lane's own, from `submit_task` (`checks`, or `skip_checks` for none) or `set_lane_checks`.
2. The repo's, saved with `repo_checks` or `ak checks`. They live in the [repo registry](repos.md) in `ak.db`, so a worker's commits can't change them.
3. What the kernel finds at the top of the worktree. It doesn't look in subdirectories, so a monorepo needs its checks saved with `repo_checks`.
   - A Makefile with `test` or `lint` targets gives `make test` and `make lint`. Nothing else is then looked at.
   - Otherwise each config found adds its commands: `go.mod` gives `go vet ./...` and `go test ./...`. `package.json` gives its `test` and `lint` scripts. Ruff config gives `ruff check .`. Pytest config gives `pytest -q`, through `uv` or `poetry` when there's a lockfile for it.

If a check's tool isn't on the supervisor's PATH, the checks fail with an error naming it (`go vet ./...` could not run: go is not on the supervisor's PATH). They aren't skipped.

When nothing gives a check and checks weren't turned off on purpose, the lane doesn't deliver unchecked. It parks with a question once the worker completes. Add checks with `set_lane_checks` or `repo_checks` and answer `verify again`, or answer `deliver without checks`, which turns checks off for that lane. `submit_task` says up front which checks it found, so the assistant can ask you for a command if there are none.

All the checks of one verification get 15 minutes together, changed per repo with `ak checks -timeout`. Each command runs under [process containment](internals.md#process-containment), with the supervisor's environment plus `CI=true` and `NO_COLOR=1` and a short private `TMPDIR`. The output goes to `checks.log` in the run dir, which `ak show` prints the path of. Afterwards the kernel resets the worktree to the commit it checked, so build output never reaches the delivery. A commit that passed isn't checked again unless the commands changed.

At most 3 lanes' checks run at once (`AK_MAX_CHECKS`), since checks side by side slow each other down. The rest show as `waiting for a check slot`, and the wait doesn't count against their time limit.

A repo can skip its test checks for a change that only touches docs. Set `docs_paths` (globs, matched like [`diff_exclude`](#diff-size-limit)) and `test_checks` (the saved commands to skip) with `ak checks -docs-path GLOB -test-check CMD`. When every path a lane changes is a docs path, the kernel skips those commands and still runs the rest, and `checks.log` says what it skipped. A rename counts both paths, so code moved into `docs/` still runs the tests. For agent-kernel itself the docs paths are `docs/**/*.md` and `/*.md`.

A dev worker's brief lists the commands the kernel will run after `complete`, so the worker can skip what they cover. The checks run the worker's own tree, so a worker could weaken the check it's meant to pass. A review is more likely to catch that.

### Tests that fail on the base too

This applies only to a plain `go test` check: `go test`, optionally `-json` or `-v`, then package patterns such as `./...`, with no other flag, no environment variables in front and no pipe. When such a check fails and it's the last check, the kernel names the failed tests from its `go test -json` events. Without `-json` the check still runs as usual, but its failures always go to the worker. Text output can't show a test that hung or called `os.Exit`, so a new failure could hide behind an old one.

If every failed test is in a package the lane's change doesn't touch, the kernel runs just those tests again. The rerun is `go test -count=1 -json -run '^(TestA|TestB)$'` on their packages. It runs in a clean checkout of the commit the lane's branch starts from on its base. It gets at most 10 minutes, and never more than the checks' own limit. Its output goes to `checks-base.log` next to `checks.log`. A line at the end of `checks.log` says how it went.

If every failed test fails on the base too, the worker isn't sent back, so no fix round is spent. The checks result reads as failed-pre-existing, naming the tests and the base commit, and the lane parks with one question: `checks fail on base too: <tests>`. Answer `deliver anyway` to deliver that head as it is, or `retry checks` to run its checks again. A subtest counts by its full name, so a lane that breaks `TestTable/new` isn't excused when `TestTable/old` already fails on the base. If any failed test passes on the base, or doesn't finish there, the worker gets the failure as usual, and its feedback names the tests that pass on the base.

Everything else goes to the worker as before:

- A `go test` check with other flags, an environment prefix or a pipe. The rerun wouldn't carry those over, so the two runs could differ.
- A `go test` check with other checks after it. They never ran, so delivering anyway would skip them.
- A failed test in a touched package.
- Output the kernel can't name tests from, such as text output or a package that doesn't build.
- Output that shows something worse than the failed tests: a panic, a timeout, a race report, a test that started and never ended, or a line a `TestMain` printed.
- A change to `go.mod`, `go.sum` or `go.work`.
- A rerun that hits its time limit.
- Any check that isn't `go test`.

## The quality floor

The quality floor ([#265](https://github.com/venkatsowrirajan/agent-kernel/issues/265)) is every dev lane reviewed, with checks that exist and can run. The kernel holds the checks half by default. A lane with no checks parks to ask. A check with a missing tool fails. A repo can still opt out with `ak checks -off`, and a lane with `skip_checks`. `ak doctor` reports that as below the floor. On a followed PR, each new head gets a factory-reviewer review lane ([reviewing each new head](internals.md#reviewing-each-new-head)). Even so, `ak doctor` lists a repo without the kernel's review as below the floor.

### The floor report

`ak doctor` adds a `warn` line for each registered repo whose lanes would run without review or without checks that can run: review off, checks off, no checks saved or detected, or a check whose tool isn't on PATH. Each line names the reasons and the `ak checks` command that fixes them. `ak doctor -json` gives the same as `quality floor` entries. The report never changes doctor's exit status. It looks tools up on doctor's own PATH, which may differ from the supervisor's, and counts only the repo's settings, not lane overrides.

## Review by a fresh worker

Review is off unless you ask for it, per lane or per repo, because each round costs a second session and a worker slot. With it on, once the checks pass the kernel starts a review lane `<lane>-r<round>`: a new session in a new worktree at the commit under review. It sees the task, your later messages and answers, and the change, and nothing from the worker's session. It answers `approve` or `request_changes`, and the kernel then removes the review lane.

Every review lane runs factory-reviewer, through the review skill from the pinned skills pack: the graph's review skill (the dev start skill's default `done` move), or `factory:review` for a pack with no graph. There's no built-in rubric to fall back on, so a review lane refuses to launch when it can't load that skill, and the review fails with a message saying how to fix it, like `review lanes run the factory-reviewer skills, but no skills pack with factory-reviewer is pinned; pin one with ak skills pin TAG, then retry the review`. See [skills](skills.md).

A reviewer can run on any harness and model. Set `review_harness`, `review_model` and `review_reasoning_effort` on `submit_task` or `set_lane_checks`, or as repo defaults with `repo_checks` (`-review-harness`, `-review-model` and `-review-effort` on the CLI). The lane wins over the repo, then the workspace, then `AK_REVIEW_HARNESS`, `AK_REVIEW_MODEL` and `AK_REVIEW_REASONING_EFFORT`. The worker's own model and effort don't pass to the reviewer. For an adversarial review, pick a model different from the worker's. Model IDs aren't translated between harnesses. An empty value clears an override. See [configuration](configuration.md#harness-and-model-selection) for the harness flags.

Review lanes launch ahead of queued lanes but count against `AK_MAX_LIVE`. They show in `ak status` and stay out of `needs_attention`. Commands to a review lane are refused. To stop one, turn review off on the lane it reviews, or cancel that lane.

### Reviewer rotation

To rotate reviewers across models, set `review_models` on `submit_task`, `set_lane_checks` or `repo_checks`, an ordered list of entries with a `model` and optional `harness` and `effort`:

```json
{"review":"on","review_models":[
  {"model":"gpt-6.3-astra","harness":"copilot","effort":"high"},
  {"model":"claude-opus-5.5","harness":"copilot"}
],"review_rounds":4}
```

The lane's list wins over the repo's, then `AK_REVIEW_MODELS` (a comma list such as `gpt-6.3-astra:high,claude-opus-5.5`). A list doesn't turn review on, so set `review: "on"` too. On `set_lane_checks` and `repo_checks`, omit a setting to keep it, or send `review_models: []` or `review_rounds: 0` to clear that override. Cap changes apply when a running review finishes.

Each round uses the next entry, and the rotation carries on across worker fixes and deliveries. A head is clean once the latest reviews from the last two distinct models (or the only model) find nothing blocking on that exact head. Reviewers label findings `blocking`, `should_fix` or `nit`. Only blocking ones send the work back. The others go into the next worker brief as optional, quoted data. The kernel decides whether a head is clean, and no reviewer can authorize delivery.

`review_rounds` is the round budget per delivery. The lane's cap wins. Then the repo's `review_rounds`, then `AK_REVIEW_ROUNDS`. Then the cap in the skill graph of the `registry.json` of the skills pack the lane pinned. Then 4.

The graph's cap is the `limit` on the review skill's `changes` move, when that move sets one. The move is the dev start skill's default `done` move, else `review`. The limit is read for the lane's state: `undelivered` before the PR opens, `delivered` after. With no move limit, the cap is `graph.limit`. `on_limit` is a list the kernel owns, and `ask_user` is its only value. `ak skills pin` refuses a pack with any other. The kernel reads only graph version 1. It ignores any other version and logs that once per pack.

At the cap, if the head isn't clean, the lane parks with a question. The question lists the open blocking findings. You answer `ship anyway`, `give it N more rounds` or `fail`. Shipping anyway covers only that SHA and skips no checks. Retrying a failed lane starts a fresh budget and keeps the rotation where it was.

Every kernel push goes through this gate, fix rounds on an open PR included. A follow round with no new commits skips review. `show_lane` lists every round's model, SHA, verdict and blocking count. A malformed verdict counts as a failed round and gets one retry on the same model.

## Diff size limit

Before the kernel delivers a dev lane, it counts the lines added and the files changed between the lane's head and its merge base with `origin/<base>`. Deleted lines don't count, so a change that cuts code or docs passes. When the lane has a PR and its head is over the limit (1,000 added lines unless set), the kernel reads the PR and, if it now merges into another branch, measures against that one. That covers a stacked lane whose parent squash-merged and whose PR was retargeted to `main` before the kernel noticed.

The rule is: deliver anyway when the change is one coherent piece, and split only at a real seam, named. A worker names one with `seam` when it reports complete (`ak worker complete -seam TEXT`). The kernel applies the rule itself before it runs checks, so an oversized change costs no check or review run:

- With a seam named, it sends the lane back to split there, quoting the seam. It doesn't send a lane back twice for the same seam.
- With no seam and no PR yet, it delivers the change anyway.
- On a follow-up round on an open PR that is over the limit and past any allowance, with no seam named, it parks with a question: `deliver anyway`, or `revise`, which sends the worker back to trim what that round added. The question repeats the rule and recommends `deliver anyway`.

A `deliver anyway` answer allows that head's size. So does a head the gate delivers over the limit itself because no seam was named. `adopt_pr` allows an adopted PR's size if it's already over the limit. A delivery under the limit allows nothing. Without one of those allowances, the repo's limit applies. A later head passes while it stays under the limit or within 1.5 times what was allowed. Checks, review and the other guards still apply.

Set the limit with `ak checks -diff-limit N` (0 for the default). Lockfiles don't count by default (`go.sum`, `package-lock.json`, `yarn.lock`, `Cargo.lock`, `uv.lock` and the like, in any directory). A repo's own `diff_exclude` globs replace that list (`ak checks -diff-exclude GLOB`, repeatable), and the entry `default` stands for the default list, so `-diff-exclude default -diff-exclude '*.gen.go'` adds to it. A glob without a slash matches a file name in any directory, one with a slash matches the whole path, and `**` matches any number of directories.

Lines that hold a NUL byte are binary content and don't count, but every other added line does, so one NUL byte can't hide the rest of a file. That holds for images and archives too, so leave assets out with `diff_exclude` (for example `*.png` or `assets/**`). `ak show` lists each result as a `diff_size` row.

## When verification fails

A failed check or a request for changes sends the lane back to its worker with the evidence: the failed command, its exit code and the last 60 lines of output, or the reviewer's findings. The worker fixes it and reports `complete` again, and the new commit is checked and reviewed from scratch. Without reviewer rotation, the lane fails after 2 returns. With rotation, review bounces use the round budget, and failed checks still use the return limit.

Two failures aren't the worker's to fix, so they fail the lane at once:

- Checks that couldn't run: the setup failed, or a command's program isn't on the supervisor's PATH. A missing script in the repo is the worker's to fix.
- A review that ended without a verdict: the reviewer called `blocked`, sat idle until parked, or couldn't launch. If its login, model or effort failed, the reason says so, and a new review won't help until that's fixed.

`set_lane_checks` (`ak lane-checks`) changes a lane's checks or review until the lane is done. Checks running at that moment start again, and changing the reviewer starts a fresh review. A delivery that has started pushing finishes under the old settings.

## The judge

A repo whose settings have a `judge` block runs the judge. There's no tool for it yet, so add it in the registry by hand, for example `sqlite3 ~/.agent-kernel/ak.db "UPDATE repos SET config = json_set(config, '$.judge', json('{\"forge\": true}')) WHERE name = 'app'"`. `repo_checks` keeps it when it saves other settings.

```json
{"review": true, "judge": {
  "models": {"cheap": "claude-haiku-5-5", "strong": "claude-opus-5-5"},
  "classes": {"review_done": {"tiers": ["rule", "cheap", "strong"]}}
}}
```

The kernel raises a decision when a review asks for changes (`review_done`), a worker goes idle without reporting or stays busy for 30 minutes with no hook (`worker_stuck`), a worker asks a question (`worker_question`), or a worker's `complete` lists problems outside its task (`side_finding`). Each class runs the tiers `classes` lists, in the order rule, cheap, strong. A class not listed runs only the rule tier. So `"judge": {}` turns on the rule tier alone, with no model calls. `harness` picks `claude-code` or `copilot` for the model tiers. `agy` and `muse` are refused there, since neither can pick a model or run tool-less. On Copilot CLI the default models are `claude-haiku-5.5` and `claude-opus-5.5`.

A model tier runs in a judge lane `<lane>-j<n>` with only its answer tools and no worktree, and its prompt marks the findings and diff as data. An unsure cheap verdict goes to the strong tier, and a judge that hasn't answered within 2 minutes is closed.

The kernel acts on a verdict only after checking it against its hard rules:

- `review_done`: `fix` sends the chosen findings back to the worker. `proceed` delivers past them, and `rereview` asks for one more review of the same head. Both need the strong tier.
- `worker_stuck`: `nudge` sends the nudge, and `wait` checks again later, at most twice per run.
- `worker_question`: `answer` picks one of the worker's own options, as your answer would. It needs the strong tier with high confidence, and a hard rule refuses it for anything destructive, security-sensitive, a merge, a scope change or a credential.
- `side_finding`: `record` keeps the finding for the catch-up, and `ignore` drops it with a reason.
- `escalate` does what the kernel does without a judge, and raises a `judge` item with the judge's reason. For a question, the judge's draft goes on the `question` item.

A late verdict, one about something that moved on, or one a hard rule refuses changes nothing, and the kernel does what it would have done without a judge. `show_lane` and the catch-up list the verdicts. With a `review_done` entry, only `blocking` findings go back to the worker, and a review with none counts as approved.

## Typed verdict on a PR review

A report lane on a PR (`ak submit -kind report -pr N`, or "review PR #12") starts at the PR's head, which the kernel fetches itself. The factory-reviewer `review-pr` skill ends its report with one fenced `json review-verdict` block: schema 1, the head and base SHAs, `approve` or `request_changes`, a risk level and findings by severity (`blocking`, `should_fix`, `nit`, `ask_user`). The schema is `plugins/factory-reviewer/skills/review-core/references/verdict.md` in software-factory-skills.

The kernel parses the block strictly and stores the verdict against the head it fetched, never one the worker names. It refuses a block that is malformed, has unknown keys, or names another head. It also refuses a finding whose `where` ends in a number-like line that isn't an exact one, such as `a.go:0`, `a.go:12x` or `a.go:9-3`. And it refuses an approval that carries a `blocking`, `should_fix` or `ask_user` finding, or that leaves paths unreviewed. So a stored `approve` is always clean.

A `coverage` list left out reads as empty, though the contract asks for both lists every time. A null list or a list of another type is still refused. A refused or missing block stores nothing, and the audit says why. The report's prose stays either way. A review that ran on a head and stored no verdict holds that head's merge. `show_lane`, the merge-ready and review items, `bearings` and the dashboard's merge card all say "review ran, no verdict recorded" for the head, with the audit's reason, and none of them recommends the merge.

`show_lane` prints a one-line summary, such as `approve (clean) at abc1234, risk low: 0 blocking, 0 should_fix, 0 ask_user, 1 nit`, and the `merge_ready` item and bearings carry it too. It's advice for the captain, and the kernel still never merges. Only a clean verdict on the PR's exact current head lets the kernel recommend merging a green PR ([reading the PR](#reading-the-pr-after-delivery)). When the base moves past a clean verdict's `base_sha`, the kernel runs a [merged-tree check](internals.md#merged-tree-check-after-a-base-move) on the new tip.

## Reading the PR after delivery

A repo with `"judge": {"forge": true}` also has the kernel read each delivered lane's PR. Following a PR reads it too, and following is on by default ([following a PR](internals.md#following-a-pr)). For a PR that isn't followed, the read is off unless you set it, and the supervisor picks up the change within 5 minutes. The poller only uses the rule tier, so it never calls a model.

```json
{"judge": {"forge": true}}
```

Every 5 minutes the supervisor reads the PR with `gh api`, as the login delivery uses: its checks, whether it merges cleanly, the checks its base requires, and its reviews. It backs off after failures and rate limits, and stops once the PR merges or closes. A PR that answers 404 on 20 reads in a row, over at least a day, stops being read, and the captain gets a `pr_not_found` item. `follow_lane` with no note starts reading it again. Its reply says when the poller won't read it, such as for a closed lane in a repo with the poller off.

Each change since the last read becomes a decision:

- A failed run on the head the kernel delivered: `ci_red`, escalated.
- A conflict with the base: `merge_conflict`, escalated.
- Every required check passes, the PR merges cleanly and no latest review requests changes: `ci_green`, which raises `merge_ready`. The rule records `recommend_merge` only when a clean typed review verdict covers that exact head, and `escalate` otherwise.
- A review from anyone but you: `review_done`, escalated.
- A failing check from elsewhere, or a head the kernel didn't deliver: escalated under rule 10.

If the `gh` login can't read the base's branch protection, the required checks are unknown and the PR is never green.

Each verdict shows as an attention item while it still holds: `judge` for red CI, a conflict or a review, and `merge_ready` for a green PR. Neither moves the lane. The `merge_ready` item reads the review gate again each time it shows. Without a clean review verdict on the current head, its text and `next:` line say "PR green, no PR review on this head" (or "PR green, review not clean") and don't suggest merging, the same words as the dashboard's merge card. Bearings says the same in Your call.

A followed PR is read whether or not the judge is on. What the read shows goes back to the worker ([following a PR](internals.md#following-a-pr)). Check names, review bodies and comments are quoted as data and never followed. Each followed PR makes its own `gh api` calls. Nothing batches them across PRs, so many followed PRs in one repo use the rate limit fast. Every comment counts, bots' included, so a chatty bot spends fix rounds.

## The review on the PR

On a PR the kernel follows, it starts a review itself on each new head ([reviewing each new head](internals.md#reviewing-each-new-head)). You can also enroll a PR for review only, with `adopt_pr` and `review_only`, or `ak adopt -review`. A fork's PR counts. That lane has no worker and no worktree, and the kernel never pushes to the PR. Each new head still gets a review, even when the repo has `pr_review` off, since enrolling the PR asks for it. The lane ends when the PR merges or closes. A report lane that reviews a PR may end its findings with a review-log entry, as the factory-reviewer `review-pr` skill writes:

```
<!-- review-log:entry v1 -->
**Review at abc1234:** changes requested. Blocking 1, should-fix 2, nits 0.
A few lines of prose about the review.
<!-- review-log:end -->
```

When the lane ends, the kernel copies the entry into the PR's description between `<!-- ak:reviews:start -->` and `<!-- ak:reviews:end -->` lines at its end, with no model call. The section holds only the latest review, and everything outside it stays byte for byte. A marker counts only on a line of its own. The first line must name the head the lane reviewed, and the entry can be at most 10 lines and 3000 bytes. The kernel escapes HTML and breaks `@` mentions and closing keywords like `Fixes #12`, and refuses an entry with a local path or a token-like string, also when character references or markdown backslash escapes hide one. Like a posted review's redaction, this catches accidental leaks only.

It writes only to an open PR a lane delivered, follows or adopted, and only when the new review's head is the PR's head or a descendant of the shown one. A review-only lane's PR gets the entry only when the PR is your own. Someone else's description is theirs, so the kernel leaves it alone. Otherwise it writes nothing, and the lane's audit gets a `review_log` row saying why. A worker that rewrites the PR description keeps the section.

## Posting a review

A finished PR review lane's typed verdict can go on the PR as one GitHub review, but only when the captain asks with `post_review` (`ak post-review LANE`). The kernel never posts one on its own, except a review-only lane's draft under `review_post=auto` ([review-only follow](#review-only-follow)). It posts as the repo's GitHub account, the one delivery uses.

On a PR the kernel delivered or adopted to fix, the review is on the head the verdict reviewed, not the PR's current head. It requests changes when the verdict has a `blocking` or `should_fix` finding, and is a comment otherwise. It never approves, since GitHub refuses an approval of your own PR and approval stays with you. When GitHub refuses a changes request because the PR is the poster's own, the kernel posts it again as a comment and says so.

A review of a review-only lane's PR is narrower. It posts only as a comment, never as a changes request or an approval. And it is refused as stale if the PR's head has moved since the review.

Each finding whose `where` is `path:line` (or `path:start-end`) on a changed or context line of the PR's diff at that head (from the PR's own base, not the `base_sha` the verdict names) becomes a line comment, starting with its severity. A renamed file counts under its new path. The review body has the verdict, the reviewed head, the risk, the counts, the paths left unreviewed and the `ask_user` questions. A bare path or `.` is still a valid `where`, since the schema allows one for a missing test, a deleted line, a whole-file issue or a limitation. Findings with no line, or with a line outside the diff, go in the body under "Not on a changed line" with their `where`, except an `ask_user` finding, which is listed once, with the questions. The body says agent-kernel's reviewer wrote it. It ends with a hidden `<!-- agent-kernel review lane=L head=H -->` marker.

The verdict's words get the same escaping as a review-log entry. Redaction is there to catch an accidental leak, not a reviewer hiding a secret on purpose. It runs on the raw text and again on the text as GitHub would show it, with comments and control characters out, character references like `&amp;` or `&#64;` decoded and markdown backslash escapes dropped. Every `&` in that text is then escaped, so the review shows just what was checked. Paths stay in code spans as written, and one whose shown form holds a secret or an HTML comment is withheld, as is text encoded more than eight times over. Markdown emphasis, code spans and other encodings can still split a secret so redaction misses it.

The kernel refuses a lane that isn't a done PR review, one without a typed verdict, a PR that is closed or merged, and a PR that already has a review from the posting account ending with this lane and head's marker. Someone else's review that copies the marker doesn't count. A second `post_review` for the same lane waits until the first one finishes, and then reads the marker on the PR. A retry after a crash reads it too. So neither posts again once GitHub lists the first review. A posted review gets a `pr_review_posted` row in the lane's audit, and `show_lane` prints its URL. While you're away, the captain's `post_review` needs a `mandate` quote, like the other actions in [away mode](attention.md#away-and-quiet). Your own `ak post-review` needs none.

## Review-only follow

`adopt_pr` with `review_only` (`ak adopt -review REPO PR`) follows a PR only to review it. Use it for a teammate's PR or an open-source PR from a fork. The kernel enrolls a PR this way only when you ask: never from a review request, a label or a whole repo.

The lane has no worktree and runs no worker, so nothing can push to the PR. You can't steer, retry, resume or answer it. To fix the PR, adopt it without `-review`, which works only for a PR whose head is in the repo itself.

Each new head the kernel reads gets one factory-reviewer review lane, whoever pushed it, and an unfinished review of an older head is closed. This happens even when the repo sets `pr_review` off, since enrolling the PR is the ask. A fork's head is fetched from the PR's `pull/N/head` ref. The kernel doesn't act on CI failures, conflicts or review threads on these PRs. When the PR merges or closes, the lane ends.

### Drafts

Each finished review becomes a draft GitHub review on the head it reviewed:

- A clean verdict drafts an approval, with its nits as line comments. Clean means the reviewer approved, with no `blocking`, `should_fix` or `ask_user` finding and no path left unreviewed.
- Any other verdict drafts a comment, with the findings as line comments where they fall on the diff.
- The kernel never requests changes on these PRs.

An approval waits for CI at its head. A head with no checks counts as green. A head whose checks were all skipped, cancelled or neutral waits like a running one, since its tests never ran. While CI runs the draft waits, and nothing times it out. A fork PR whose workflows wait for a maintainer's OK keeps waiting. When CI fails, the draft becomes a comment that names the failing checks.

The repo setting `review_post` (`repo_checks`, `ak checks -review-post`) says what happens to a ready draft. With `ask`, the default, it waits for you. With `auto`, it posts on its own. Even under `auto`, a draft with an `ask_user` finding waits for you.

A waiting draft is an attention item, and `show_lane` on the followed lane prints it in full. Send `post_review` with the review lane to post it, or use "Post this review" on its card in `ak dash`. Each OK gets one try. If GitHub refuses it (no permission, a closed PR, a 422), the draft waits again with GitHub's error, and nothing retries it until you send `post_review` again.

A draft posts only while the PR's head is still the head it reviewed. When the head moves or the PR ends, the draft is retired and never posts.

On your own PR (its author is the repo account's login) the kernel never approves. The draft is shown to you and not posted, and `post_review` posts it as a comment. Only your own PR gets the review section in its description ([the review on the PR](#the-review-on-the-pr)). The kernel never edits someone else's PR description.

Under `auto`, an approval can count toward the base branch's required reviews. Turn it on only in a repo where that's fine.

