# Checks and review

## Which checks run

A dev lane's work has to pass the repo's checks before the kernel delivers it. When the worker reports `complete`, the kernel runs each check command in the lane's worktree with `/bin/sh` and stops at the first failure. The commands come from the first of these that's set:

1. The lane's own, from `submit_task` (`checks`, or `skip_checks` for none) or `set_lane_checks`.
2. The repo's, saved with `repo_checks` or `ak checks`. They live in the repo registry in `$AK_HOME/ak.db` (see [repos](repos.md)), so a worker's commits can't change them. A worker runs as you, though, so it could still edit that database.
3. What the kernel finds at the top of the worktree. A Makefile with `test` or `lint` targets gives `make test` and `make lint`, and nothing else is looked at. Without one, a `go.mod` gives `go vet ./...` and `go test ./...`, `package.json` gives its `test` and `lint` scripts (run with npm, pnpm, yarn or bun, going by the lockfile), and ruff config gives `ruff check .`. Pytest config gives `uv run pytest -q` next to a `uv.lock`, `poetry run pytest -q` next to a `poetry.lock`, and plain `pytest -q` otherwise. A stack whose tool isn't on the supervisor's PATH isn't skipped. Its checks fail before any of them run, with an error that names the command and the missing tool (`go vet ./...` could not run: go is not on the supervisor's PATH), and the lane fails as for any [check that couldn't run](#when-verification-fails).

When none of these gives a check, and neither the lane nor the repo turned checks off, the lane doesn't deliver unchecked. Once its worker reports `complete`, it parks with a kernel question. Add checks with `set_lane_checks` or `repo_checks` (`ak lane-checks`, `ak checks`) and answer `verify again`, or answer `deliver without checks`. `verify again` is refused while the lane still has no checks. `deliver without checks` turns checks off for that lane, as `skip_checks` would, so its later rounds don't ask again. While the question is open, resume and steer are refused. Cancel and discard withdraw it. Checks turned off on purpose, with `skip_checks`, `set_lane_checks` or `ak checks -off`, still deliver without asking, and `ak doctor` lists a repo with them off as below the floor.

`submit_task` says which checks the lane will run, as found in the repo checkout with the caller's PATH (the supervisor looks again in the worktree when the lane verifies). If you asked for passing tests and it found nothing, the assistant asks you for the command.

All the checks of one verification get 15 minutes together. Change that per repo, up to a day, with `timeout_minutes` on `repo_checks` or `ak checks -timeout`. Each command runs in its own process group and its own user namespace, and anything it leaves running there is killed when it ends, even a process that started a session of its own (`setsid`, or a daemon that detaches). A command that reaches the process cap is killed whole and fails the checks with that reason ([process containment](internals.md#process-containment)). Commands run with the supervisor's environment plus `CI=true` and `NO_COLOR=1`. `TMPDIR` is the exception: the checks of one verification share a fresh `ak-chk-*` directory, removed when they end, so a long inherited `TMPDIR` such as Copilot CLI's `/tmp/copilot-<uuid>` can't push a tmux or other Unix socket path past its 108-byte limit. The directory goes under the inherited `TMPDIR` when that is 40 bytes or shorter, and under `/tmp` otherwise. If the supervisor dies mid-check, the next check run in that run dir or the next supervisor start removes it. Their output goes to `checks.log` in the run dir, whose path `ak show` and `show_lane` print. Afterwards the kernel resets the worktree to the commit it checked, so build output the repo doesn't ignore never reaches the delivery. A commit that passed isn't checked again unless the commands changed.

At most 3 lanes' checks run at once across the supervisor, since checks running side by side slow each other down. Change the cap with `ak supervise -max-checks` or `AK_MAX_CHECKS`. Further lanes wait their turn, first come, first served, and `ak status`, `list_lanes` and `show_lane` show them as `waiting for a check slot`. The time limit starts when a lane's checks start, so the wait doesn't count against it.

A repo can skip its test checks for a change that only touches docs. Set `docs_paths`, globs of the paths that hold only docs, and `test_checks`, the saved check commands to skip, on `repo_checks` (`ak checks -docs-path GLOB -test-check CMD`, each repeatable). The globs match as [`diff_exclude`](#diff-size-limit)'s do, so `*.md` matches a file name in any directory. A glob that starts with `/` matches from the repo root only, so `/*.md` matches the root's Markdown files and nothing deeper. One that starts with `!` leaves paths out. When every path a lane changes against its merge base with `origin/<base>` is a docs path, the kernel skips the test checks and still runs the rest, and `checks.log` starts with what it skipped and why. A rename counts both its old and its new path, so code moved into `docs/` still runs the tests. The `checks_passed` audit row says the tests were skipped (`checks passed in 40s, test checks skipped on a docs-only change (...)`). The pass is keyed on the docs paths and test checks as well as the commands, so changing either means the head is checked again. An empty list (`-docs-path ''`) turns the skip off. For agent-kernel itself the docs paths are `docs/**/*.md` and `/*.md`, Markdown under `docs/` and at the root. Its Go tests read Markdown under `plugins/` and `internal/`, and other files under `docs/` could someday be code, so neither counts. Its test check is its `go test` command.

A dev worker's brief lists the commands the kernel's checks will run after `complete`, and which of them a docs-only change skips, so the worker's own validation can leave out what they cover.

The checks run the worker's tree, so a detected or saved `make test` uses the worker's Makefile. A worker could weaken the check it's meant to pass, which a review is more likely to catch.

## The quality floor

The quality floor ([#265](https://github.com/venkatsowrirajan/agent-kernel/issues/265)) is every dev lane reviewed, with checks that exist and can run. The kernel holds the checks half by default:

- A lane with no saved or detected checks parks to ask before it delivers (see [which checks run](#which-checks-run)).
- A check whose tool isn't on the supervisor's PATH fails the checks with an error naming the tool, instead of being skipped.

A repo can still opt out of the first, for now. `ak checks -repo DIR -off` (or `repo_checks` with `off`) turns its checks off, so its lanes deliver without asking. A lane can do the same with `skip_checks`. That is below the floor, and `ak doctor` says so. Waivers with a reason and an expiry will replace this switch in a later change.

The kernel's own review stays off unless a lane or repo asks for it (see [review by a fresh worker](#review-by-a-fresh-worker)). On a followed PR, each new head gets a factory-reviewer review lane ([reviewing each new head](internals.md#reviewing-each-new-head)), but `ak doctor` still lists a repo without the kernel's review as below the floor.

### The floor report

To see which repos fall below the floor, run `ak doctor`. It adds a `warn` line for each registered repo whose lanes would run without review or without checks that can run. That covers review off for the repo, checks turned off, no saved checks and none detected in the checkout (whose lanes park to ask), and a check whose tool isn't on PATH (a detected stack or a saved command's program, either of which fails the checks). Each line names the reasons and the `ak checks` command that raises the repo, with `CMD` standing for the check you choose. For a missing tool it says to put the tool on the supervisor's PATH, and offers `-set CMD` only when no other check would still run, since `-set` replaces the whole list. `ak doctor -json` gives the same as `quality floor` entries with `repo` and `gaps` (each a `reason` and `fix`). The report never changes doctor's exit status. Tools are looked up on doctor's own PATH, which may differ from a running supervisor's, and only the repo's settings count, not lane overrides.

## Review by a fresh worker

Review is off unless you ask for it, per lane or for every lane of a repo, because each round costs a second harness session and a worker slot. With it on, once the checks pass the kernel starts a review lane `<lane>-r<round>`: a new session in a new worktree at the commit under review. Its prompt has the task and the git commands that show the change, and nothing from the first worker's session or report. It answers with `approve` or `request_changes` (see [judge verdicts](#the-judge) for findings with severities). The kernel then closes the review lane and removes its worktree and branch.

Every review lane runs factory-reviewer. Its prompt sends the reviewer to the `factory:review` skill, built from the pinned skills pack's `review` role, and there's no built-in rubric to fall back on. So a review lane refuses to launch when it can't load that skill. That happens when no pack is pinned, when the pinned version has no valid `review` role or its role has no `review` skill, or when the review harness can't load a skills pack. A review lane relaunched after a first run that loaded no pack keeps none, so it needs a fresh review. The refusal says which and how to fix it, for example `review lanes run the factory-reviewer skills, but no skills pack with factory-reviewer is pinned; pin one with ak skills pin TAG, then retry the review`. The review then ends failed like any [review that couldn't finish](#when-verification-fails), and the change isn't reviewed without the pack. That holds with reviewer rotation too: the refusal fails the lane at once with its reason, without spending a round on a retry that would be refused the same way. Pin a pack with the role (see [skills](skills.md)) and retry the lane.

Reviews can use any configured harness. Set `review_harness` and `review_model` on `submit_task` or `set_lane_checks`, or save repo defaults with `repo_checks`. The CLI equivalents are `-review-harness` and `-review-model` on `ak submit`, `ak lane-checks` and `ak checks`. Harness precedence is lane, repo, workspace, `AK_REVIEW_HARNESS`, then the reviewed lane's harness. Model precedence is lane, repo, workspace, `AK_REVIEW_MODEL`, then the review harness's model variable, then `AK_MODEL`, then the harness's own default. The worker's explicit model does not become the reviewer's model. Review settings are resolved for each fresh review, and that review lane keeps them across relaunches.

For adversarial review, choose a different model from the worker. For example, with `AK_HARNESS=copilot`, submit `model: "mai-experimental-internal"`, `review: "on"` and `review_model: "claude-opus-5.5"`. Both sessions run on Copilot CLI, on different models. To cross harnesses too, set `review_harness: "claude-code"` and use a Claude Code model ID. Model IDs are not translated between harnesses. A reviewer still sees only the task, your later messages and answers, and the change, not the worker's reasoning.

Set `review_reasoning_effort` on the same tools, or `-review-effort` on their CLI equivalents, to select reviewer effort independently. Precedence is lane, repo, workspace, `AK_REVIEW_REASONING_EFFORT`, the review harness's effort variable, then `AK_REASONING_EFFORT`. Without an override, the review uses its harness default, not the worker's explicit effort. `agy` ignores model and effort defaults but refuses explicit lane selections. See [configuration](configuration.md#harness-and-model-selection) for harness flags and supported effort levels.

On `set_lane_checks`, an empty `review_harness`, `review_model` or `review_reasoning_effort` clears that lane override and uses the repo and supervisor defaults again. On `repo_checks`, empty values clear the repo defaults instead. Omit a field to keep its saved value. The CLI accepts the same reset with `ak lane-checks LANE -review-harness '' -review-model '' -review-effort ''`, or `ak checks -repo DIR` with those flags, individually or together.

A missing inherited reviewer harness blocks submission only when review is on for a dev lane. It does not block report lanes or dev lanes with review off. An explicit `review_harness` is checked even when review is off.

Review lanes launch ahead of queued lanes but count against `-max-live` (`AK_MAX_LIVE`). They show in `ak status` and stay out of `needs_attention` and the catch-up. Commands to a review lane are refused. To stop one, turn the review off on the lane it reviews, or cancel that lane.

### Reviewer rotation

`submit_task`, `set_lane_checks` and `repo_checks` accept `review_models`, an ordered array of entries with a required `model` and optional `harness` and `effort`. For example:

```json
{"review":"on","review_models":[
  {"model":"gpt-6.3-astra","harness":"copilot","effort":"high"},
  {"model":"claude-opus-5.5","harness":"copilot"}
],"review_rounds":4}
```

The lane's list wins over the repo's, then `AK_REVIEW_MODELS`, a comma list such as `gpt-6.3-astra:high,claude-opus-5.5`. An omitted harness uses the usual review harness precedence. Effort is passed as Copilot's `--reasoning-effort` or Claude Code's `--effort`; leaving it out keeps the harness default. Model IDs pass through unchanged. Lists and caps do not turn review on: set `review: "on"` too. On `set_lane_checks` and `repo_checks`, omit a setting to keep it, or send `review_models: []` or `review_rounds: 0` to clear that override, so a lane inherits the repo's and a repo the environment's. Cap changes apply when a running review finishes, without replacing its reviewer.

Each round uses the next entry, continuing the rotation after a worker fix and across deliveries. A clean head needs the latest review from each of the last two distinct model IDs in the rotation to find nothing blocking on that exact head; a single-model rotation needs one. A new commit needs fresh reviews. The reviewer labels findings `blocking`, `should_fix` or `nit`. Only blocking findings require a worker fix. The others are recorded and included as quoted, optional data in the next worker brief, without a bounce. They are never promoted to captain messages. The kernel decides whether the head is clean; a reviewer cannot authorize delivery or override another review.

`review_rounds` is a total round budget per delivery, including reviews before and after worker fixes. Precedence is lane, repo, `AK_REVIEW_ROUNDS`, then 4. Explicit caps range from 1 to 1000. At the cap, if the head is not clean, the lane parks with a captain question listing its open blocking findings. Reply through `answer_question` with `ship anyway`, `give it N more rounds` (N from 1 to 1000), or `fail`. Shipping anyway applies only to the reviewed SHA and does not skip checks or other delivery guards. Extra rounds extend the current budget; delivery resets the budget, not the history or rotation position. The judge cannot answer this kernel question.

While the cap question is open, resume and steer are refused. Cancel, discard and a PR that merges or closes withdraw the question.

Retrying a failed or canceled lane starts a fresh round budget and reviewer retry, while preserving the review history and rotation position.

Every kernel push uses this gate, including steers and PR-comment fix rounds on an open PR. Each reviewer sees the full diff against base and git commands for the commits and delta since the previous reviewed head. A follow round with no new commits skips review. `show_lane` lists every round's model, harness, effort, SHA, verdict and blocking count, with findings quoted as data. Round lanes remain `<lane>-r<n>`.

Reviewer completions are parsed strictly, including enums, finding severities, unknown fields and contradictory verdicts. A malformed verdict or unfinished rotation review counts as a failed round and gets one fresh-session retry, on the same model, subject to the budget. A second failed attempt fails the lane unless the round cap has already sent it to the captain.

## Diff size limit

Before the kernel delivers a dev lane, it counts the lines added and deleted and the files changed between the lane's head and its merge base with `origin/<base>`. Over the repo's limit (1,000 changed lines unless set), the lane parks with a kernel question instead of running checks or delivering, so an oversized change costs no check or review run. The question gives the lines and the number of files changed, binary files included, and says how many of them are binary.

Answer it through `answer_question`. On a lane's first delivery the answers are `deliver anyway` or `split`, and `split` sends the lane back to its worker to cut the branch down to a first slice. On a follow-up round on an open PR (a steer, review comments or failing CI), splitting is no longer an option, so the answers are `deliver anyway` or `revise`, and `revise` sends the worker back to trim that round's change. `deliver anyway` remembers that head's line count as allowed. A later head over the limit passes while it stays within 1.5 times the allowed count, and past that the kernel asks again. Checks, review and the other delivery guards still apply. A lane that delivers without a PR (push or local) has no follow-up round, so it is always offered `split`. While the lane is parked on the question, resume and steer are refused. Cancel, discard and a PR that merges or closes withdraw it, and the review-limit question too.

Adopting a PR with `adopt_pr` measures it the same way. A PR already over the limit has its size recorded as allowed, so it doesn't park on its first follow-up round, and the 1.5 times rule then applies to it. A PR within the limit gets no allowance and is gated like any other lane. If the measurement fails, the adoption fails and is retried.

Set the limit with `diff_limit` on `repo_checks` (`ak checks -diff-limit N`, 0 for the default). By default lockfiles don't count: `go.sum`, `go.work.sum`, `package-lock.json`, `npm-shrinkwrap.json`, `yarn.lock`, `pnpm-lock.yaml`, `bun.lock`, `deno.lock`, `Cargo.lock`, `poetry.lock`, `uv.lock`, `Pipfile.lock`, `pdm.lock`, `Gemfile.lock`, `composer.lock`, `mix.lock`, `pubspec.lock`, `Podfile.lock`, `Package.resolved`, `packages.lock.json`, `gradle.lockfile` and `flake.lock`, in any directory. A repo's own `diff_exclude` globs replace that list (`ak checks -diff-exclude GLOB`, repeatable). The entry `default` stands for the default list, so `-diff-exclude default -diff-exclude '*.gen.go'` adds to it and `-diff-exclude default` alone restores it. An empty list (`-diff-exclude ''`) counts every path. Globs are relative to the repo root, with no leading slash and no empty, `.` or `..` segment. Write a negated character class as `[^...]`, since `[!...]` and `[:class:]` names are refused. A glob without a slash matches a file name in any directory, such as `go.sum` or `*.lock`, and one with a slash matches the whole path. A `**` segment matches any number of directories, so `vendor/**` matches everything under `vendor/` and `**/*.pb.go` matches that name at any depth.

In a file git treats as binary (one with a NUL byte in its first 8000 bytes), changed lines that hold a NUL byte are binary content and don't count, and the file is reported as binary. A file whose first NUL byte comes later is text to git, so all its changed lines count. Every other changed line in the file still counts, so one NUL byte can't hide the rest of a file. That holds for real binaries too: an image or archive's lines without a NUL byte count, which can be thousands for a large file, so leave assets out with `diff_exclude` (for example `*.png` or `assets/**`). UTF-16 files, with or without a BOM, count as binary, since nearly every line of one holds a NUL byte, so their lines aren't counted. Files that `.gitattributes` or `info/attributes` only mark as binary have their lines counted as text the same way, so attributes can't hide a change from the limit. If the kernel can't match such a file in the patch, it measures again over every path, and if it still can't, it counts every changed line outside `diff_exclude` that holds no NUL byte, instead of none, and the audit row and the question say so. The gate runs on every delivery, PR follow-up rounds and steers included. Each result shows in `ak show` and `show_lane` as a `diff_size` row with the head, lines, files, limit and whether it passed, parked, was allowed or within the limit at adoption, or what you answered.

## When verification fails

A failed check or a request for changes sends the lane back to its worker with the evidence: the failed command, its exit code and up to the last 60 lines of its output, or the reviewer's findings. The worker fixes it and reports `complete` again, and the new commit is checked and reviewed from scratch. Without `review_models` or an explicit `review_rounds` (including their environment settings), the legacy single-reviewer path remains: after 2 returns the next failure fails the lane. Rotation review bounces use their review budget instead; failed checks still use the existing return limit. `ak show` and `show_lane` print the full feedback.

Two failures aren't the worker's to fix, so on the legacy path they fail the lane at once without counting as a return:

- Checks that couldn't run: the setup failed, or a command exited 127 and its program isn't on the supervisor's PATH. A missing script in the repo is the worker's to fix.
- A review that ended without a verdict: the reviewer called `blocked`, sat idle until it was parked, or its run couldn't launch or was lost too many times.
  If the reviewer's login, account, model or reasoning effort failed, the reason says it could not run, and a new review won't help until that's fixed.

`set_lane_checks` (`ak lane-checks`) changes a lane's checks or review until the lane is done. Checks running at that moment start again with the new setting. Turning review off stops a running review, and changing the reviewer harness, model or reasoning effort starts a fresh review. A delivery running at that moment starts over with the new setting, unless it has begun pushing. Then it finishes under the old one.

## The judge

A repo whose settings have a `judge` block runs steps 1 to 3 of the [judge lane](design/judge-lane.md). There's no tool for it yet, so add it by hand in the registry, for example `sqlite3 ~/.agent-kernel/ak.db "UPDATE repos SET config = json_set(config, '$.judge', json('{\"forge\": true}')) WHERE name = 'app'"`. `repo_checks` keeps it when it saves other settings. A repo with no `judge` block works as before.

```json
{"review": true, "judge": {
  "models": {"cheap": "claude-haiku-5-5", "strong": "claude-opus-5-5"},
  "classes": {"review_done": {"tiers": ["rule", "cheap", "strong"]}}
}}
```

When a review asks for changes, a worker goes idle without reporting or stays busy for 30 minutes with no hook, a worker asks a question, or a worker's `complete` lists problems outside its task (`side_findings`), the kernel raises a decision of class `review_done`, `worker_stuck`, `worker_question` or `side_finding`. Each class runs the tiers `classes` lists for it, in the order rule, cheap, strong. A class not listed runs the rule tier only, so `"judge": {}` is step 1. `models` names each model tier's model, for the block or per class, and defaults to the two above on Claude Code. `harness` picks where the model tiers run: `claude-code` or `copilot`. When omitted, a judge uses the supervisor's default if it can select models and disable built-in tools. Otherwise it tries configured Claude Code, then Copilot, with both capabilities required. Copilot CLI refuses those two IDs and names them `claude-haiku-5.5` and `claude-opus-5.5`, so those are the defaults there, and a model you name has to be one Copilot offers. Judge tiers keep their own model settings rather than using `AK_MODEL`.

The rule tier gives a review's request for changes `fix` when every finding is `blocking`, as each is without severities, and `proceed` when every one is a nit. It has no rule for the other cases, which go to the next tier. A model tier runs in a judge lane `<lane>-j<n>`: a Claude Code or Copilot CLI session on the tier's model, with no built-in tools, an empty directory instead of a worktree, and only its answer tools over MCP. Its prompt holds the decision, and for `review_done` the reviewer's findings and the change's diff (cut at 40000 bytes), both marked as data to judge and not instructions to follow. With no tools it can't read a file, so its whole prompt stays on the command line: each part of it is cut to a cap, which keeps the total under 100 KiB. A harness that can't drop its tools or pick a model can't run a judge, and the lane fails at launch. Judge lanes launch first and count against `-max-live`, and like review lanes they stay out of `needs_attention` and the catch-up and refuse commands.

A cheap verdict below the action's lowest tier, with low confidence, or that calls a `blocking` finding a nit is stored as `passed_up` and goes to the strong tier. An answer of `undecided` goes to the next tier too. A judge that hasn't answered within 2 minutes of the decision is closed. When no tier decides, or the strong tier disagrees with a passed-up cheap verdict, a `judge_fallback` row names what the kernel does instead. `judge_started` rows give the run counts so far, for the class on the lane, the lane and the repo that day, but nothing caps them yet.

The kernel acts on a verdict only after checking it against the hard rules:

- `review_done`: `fix` sends the findings the judge picked back to the worker, counted against the round cap. `proceed` delivers past the findings, and `rereview` starts one more review of the same head (once per head). Both need the strong tier. A head a judge sent on over a `blocking` finding never gets `recommend_merge` from the rule tier.
- `worker_stuck`: `nudge` sends the nudge. `wait` sends nothing and checks again later, at most twice per run; after that the idle ladder runs without asking. A busy-stale run is raised once per stretch of silence, and its `silent` item shows as before.
- `worker_question`: `answer` picks one of the worker's own options and relaunches the lane, as your answer would. It needs the strong tier with high confidence, and rule 7 refuses it when the question has no options, the lane has another open question, or the question, options, recommendation or reason mention anything destructive, security-sensitive, a merge, a scope change or a credential. While the judge runs, the `question` item is held, for 2 minutes at most. If the judge answered first, your `answer_question` says what it answered instead of failing.
- `side_finding`: `record` keeps the finding for the catch-up, and `ignore` drops it there with the judge's reason.
- `escalate` runs what the kernel does without a judge and raises a `judge` item with the judge's reason. For a question, the judge's draft goes on the `question` item instead, and no second item appears.

A verdict for something that has moved on, such as a worker that started working again or a question you already answered, is stored as `stale` and changes nothing. One past the deadline is `late`. A verdict a hard rule refuses is stored as `refused`, and a `judge` item names the rule (for a question, the `question` item names the rule and carries the draft). In each of those cases, and when no tier decides, the kernel does what it would without the block: it returns the lane with its `blocking` findings, takes the idle ladder's next step, leaves the question for you with the judge's draft, or keeps the finding open in the catch-up. `show_lane` and `ak show` list verdicts with the lane's other moves, and the catch-up lists them, the questions the judge answered and the side findings.

A `review_done` entry also changes the review. The reviewer gives each finding a severity, `blocking`, `should_fix` or `nit`, and only the `blocking` ones go back to the worker. A review with none counts as approved, and the lane's audit says `review_nonblocking`.

## Typed verdict on a PR review

A report lane on a PR (`ak submit -kind report -pr N`, or "review PR #12") starts at the PR's head, which the kernel fetches itself. The factory-reviewer `review-pr` skill ends its report with one verdict block, schema 1 (`plugins/factory-reviewer/skills/review-core/references/verdict.md` in software-factory-skills). It opens with a line of exactly `` ```json review-verdict `` and closes with a line of exactly three backticks. Only a trailing carriage return is ignored on those lines:

```
{"schema":1,"head_sha":"<40 hex>","base_sha":"<40 hex>","verdict":"approve|request_changes",
 "intent":"stated|missing","risk":{"level":"low|medium|high","reason":"..."},
 "findings":[{"severity":"blocking|should_fix|nit|ask_user","where":"file:line","text":"...","confidence":80-100}],
 "coverage":{"reviewed":["..."],"unreviewed":["..."]}}
```

When the lane completes, the kernel looks for that block and parses it strictly. Only that fence counts, so a report can quote other JSON, such as `registry.json` or a JSON Schema, without it being read as a verdict. The block can sit anywhere in the report. The kernel stores the verdict against the lane, the PR and the head it fetched, never a head the worker names. It reads the verdict from the block alone, so the findings an `approve` carries are kept. It refuses the block when:

- The report has more than one, or one that never closes.
- The JSON is malformed, or has a duplicate or unknown key. Keys must match the schema exactly, so `Verdict` or `HEAD_SHA` is unknown.
- The schema isn't 1.
- A SHA isn't 40 lowercase hex characters, a finding has no `where` or `text`, a coverage entry is blank, or an enum or confidence is out of range.
- `approve` carries a `blocking`, `should_fix` or `ask_user` finding or unreviewed paths, or has no reviewed path.
- `head_sha` isn't the head the lane reviewed.

A `request_changes` with no findings is valid. It means the review couldn't finish clean, for example because of a limitation. A refused or missing block stores nothing and drops any verdict the lane stored before. The report's prose stays either way, and the audit says why with `pr_verdict_rejected` or `pr_verdict_missing`. A stored one is audited as `pr_verdict`.

So a stored `approve` is always clean: no `blocking`, `should_fix` or `ask_user` finding and nothing unreviewed. A `request_changes` never is. `show_lane` and `ak show` print a one-line summary on the report lane, such as `approve (clean) at abc1234, risk low: 0 blocking, 0 should_fix, 0 ask_user, 1 nit`. A lane that delivered a PR shows the newest verdict on its delivered head, or says none is stored. The `merge_ready` item adds the same summary, and bearings puts it under the PR's cached read as `pr.verdict` (with `clean` and a count per severity) and on a report item as `verdict`. This is advice for the captain. It doesn't change readiness, and the kernel still never merges. When the base branch moves past the `base_sha` of a clean verdict, the kernel runs a [merged-tree check](internals.md#merged-tree-check-after-a-base-move) of the head on the new tip and stores the result next to the verdict.

## Reading the PR after delivery

A repo with `"judge": {"forge": true}` also has the kernel read each delivered lane's PR. Following a PR reads it too, and following is on by default ([following a PR](internals.md#following-a-pr)). For a PR that isn't followed, the read is off unless you set it, and the supervisor picks up the change within 5 minutes, without a restart. It also turns on the judge above. The poller's own decisions get the rule tier only, whatever `classes` lists, so it never calls a model.

```json
{"judge": {"forge": true}}
```

Every 5 minutes the supervisor reads the PR with `gh api`, the login delivery already uses: the workflow runs, check runs and commit statuses on its head, whether it merges cleanly, the checks its base requires, and its reviews with their inline comments. It reads at most 2 PRs at once. After a failed read it waits twice as long each time, up to 30 minutes. A rate limit stops every read for 5 minutes, doubling up to an hour. Once the PR merges or closes, the kernel stops reading it, and doesn't start again if it's reopened, unless `follow_lane` starts following it. Discarding a lane leaves its PR open, so close the PR to stop the reads. A closed lane's PR is read only while its repo has the poller on. When its settings say the poller is off, the kernel stops reading it. Settings that don't load stop nothing.

A PR the forge reports as not found (HTTP 404) 20 times in a row, and at least 24 hours after its last good read, is no longer read either. GitHub answers 404 for a deleted PR and also for one the account can no longer see, such as after a change to repo access. The kernel tells the captain once, with an audit row (`forge_not_found`) and a `pr_not_found` attention item. `follow_lane` reads it again with a fresh count, whatever state the lane is in, and audits `forge_resumed`. A done lane, or one parked on its PR, starts following it as usual. Any other lane stays as it is. A lane that stays `following` while its reads have stopped shows only through that item. Bad credentials, a network error or a 5xx answer never stop the reads, and they start the count of 404s again. A rate limit neither counts nor starts it again. Failed and cancelled lanes keep their records open, since `retry_lane` can bring them back.

What changed since the last read becomes a decision, and the rule tier decides it:

- A failed push run of the lane's branch, on the head the kernel delivered: `ci_red`, escalated. A `pull_request` run counts only if GitHub lists this PR, into the lane's base, among the open PRs at the run's head. It helps make the PR green only if this PR is the only one listed. A required check pinned to an app counts on its own, whichever run posted it. GitHub doesn't say which PR started a run, so a run from a PR that has since closed, or from before the PR's base changed, can still count.
- A conflict with the base: `merge_conflict`, escalated.
- Every required check passes on the delivered head, nothing fails, the PR merges cleanly and no reviewer's latest review requests changes: `ci_green`, which gets `recommend_merge`.
- A review from anyone but the PR's author that requests changes or says something: `review_done`, escalated. The kernel opens the PR with your login, so your own replies on it raise nothing.
- A failing check that isn't one of those push runs, or a PR whose head isn't the one the kernel delivered: escalated under rule 10.

If the `gh` login can't read the base's branch protection or rulesets, the required checks are unknown and the PR is never green.

Each verdict shows as an attention item while what it's about still holds: `judge` for red CI, a conflict or a review, and `merge_ready` for a green PR. A later read that shows the checks passing or the reviewer approving takes the item away, and a reviewer's next review replaces the item for their last comment. `show_lane` and `ak show` print the last read and the verdicts. These verdicts are stored as `applied` or `escalated`, not `shadow`, because you see them as items; neither moves the lane.

This section is about lanes whose PR the kernel doesn't follow. A followed PR is read whether or not the judge is on, and what it shows goes back to the worker instead ([following a PR](internals.md#following-a-pr)). For an unfollowed lane the kernel only reads. It never merges, reruns a check, or sends a review to a worker, and the lane stays where it is. You merge the PR, and fix red CI or a conflict by hand or with a new task. Check names, review bodies and comments are text from whoever can post them, so the kernel quotes them as data and never follows them. It doesn't read job logs.

## The review on the PR

On a PR the kernel follows, the kernel starts this review itself on each new head ([reviewing each new head](internals.md#reviewing-each-new-head)), so the captain needn't submit one. A report lane that reviews a PR (`submit_task` with `pr`, or the kernel's own) may end its findings with a review-log entry, as the factory-reviewer `review-pr` skill writes:

```
<!-- review-log:entry v1 -->
**Review at abc1234:** changes requested. Blocking 1, should-fix 2, nits 0.
A few lines of prose about the review.
<!-- review-log:end -->
```

When the lane ends, the kernel copies the entry into the PR's description, between `<!-- ak:reviews:start -->` and `<!-- ak:reviews:end -->` lines at its end, with no model call. The section holds only the latest review, and everything outside it stays byte for byte. A marker counts only on a line of its own.

- The entry is the last start marker and the end marker after it, which must be the findings' last non-blank line. Its first line must match `**Review at <sha>:** <clean|changes requested|incomplete>. Blocking <b>, should-fix <s>, nits <n>.` for the head the lane reviewed, and it may have at most 10 lines and 3000 bytes. The kernel drops control characters and HTML comments, escapes every `<` that could open a tag and every `&` that could start a character reference, and breaks `@` mentions and closing keywords like `Fixes #12` with a zero-width space. It refuses an entry that leaves a code fence open, holds a local path or holds a token-like string.
- It writes only to a PR a lane delivered, follows or adopted, never to a merged or closed one, and reads the description right before writing it. A review log and a delivery on the same PR never run at once. A new review replaces the shown one only when its head is the PR's head, or the shown review's head is an ancestor of it. Anything else writes nothing, and the lane's audit gets a `review_log` row saying why. A dev lane that rewrites its PR description keeps the section. The kernel defuses any reviews marker line in the worker's `pr_body` by escaping its `<!--`.

## Handing off to no-mistakes

`delivery: no-mistakes` (`ak submit -deliver no-mistakes`) is for a repo already set up with `no-mistakes init`. The kernel's checks and review run as usual. Then, instead of pushing to origin, the kernel pushes the lane's branch to the URL the repo's `no-mistakes` remote had at submit and the lane is done. The no-mistakes pipeline takes it from there.

The kernel never runs the `no-mistakes` command and doesn't follow the pipeline. `no-mistakes axi status` in the lane's worktree shows how it's going. A submit is refused unless `no-mistakes` is on PATH and the repo has that remote. `cleanup_lane` passes once the branch is on origin, so after the pipeline pushes it. If the pipeline changed the branch, run `no-mistakes sync` in the worktree first. This has only run against a bare repo standing in for the gate, never a real no-mistakes daemon.
