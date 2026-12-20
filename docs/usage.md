# Using agent-kernel from chat

## What a session looks like

Trimmed from a real Copilot CLI session against a scratch repo:

> **You:** Using agent-kernel, start a background task on /tmp/aksmoke.gPwW/repo: add a file FAREWELL.txt containing the line bye. Then wait until the work is ready and tell me the result.
>
> **Copilot:** Lane `lb68830` queued. Waiting for it to finish.
>
> **Copilot:** The background task is finished. Lane `lb68830` added `FAREWELL.txt` containing the line `bye` on branch `ak/lb68830`, and opened a PR for review: https://example.invalid/pull/2 ... agent-kernel never merges, so merging is up to you.
>
> **You:** I don't want that change after all. Throw that lane's work away, yes, I confirm.
>
> **Copilot:** I discarded lane `lb68830` and closed it. Its local worktree and local branch `ak/lb68830` are deleted. That doesn't reach anything already on the remote: the pushed branch `ak/lb68830` and the PR at https://example.invalid/pull/2 are probably still there ...

## What you can ask for

Say it in plain words. The plugin's skills map it to a tool.

- **Tasks.** "Start a task on ~/src/app to fix X" gives a dev lane that ends in a PR. "Find out why X" or "review this" gives a report lane that ends with findings and no commit. "Review PR #12" starts that report lane at the PR's head, with its description, diff and review comments already in the run dir. "No PR, just push it" or "keep it local" changes the delivery, and "ship it through no-mistakes" hands the branch to a repo's [no-mistakes](checks-and-review.md#handing-off-to-no-mistakes) gate.
- **Making it the default.** By default the assistant does reviews and fixes itself unless you ask for a worker. Say "send dev work and reviews to agent-kernel from now on" and it saves that as a user note. From then on, "review PR #12" or "fix X in ~/src/app" on a repo you have checked out goes to a lane unless you say "do it inline". "Forget that" turns it off.
- **Captain mode.** Start a session with `claude --agent agent-kernel:captain` and it delegates by default. It has the agent-kernel tools, Read, Grep, Glob and read-only Slack, Jira, Linear and Datadog tools, but no Edit, Write or Bash, so code changes, reviews and investigations go to lanes. It reads your integrations itself and puts what a task needs in the brief. See [captain mode](design/captain-mode.md).
- **Following along.** "How are my tasks going?", "anything need me?" or "tell me when it's done". Answer a worker's question in plain words, change its task while it runs ("also add tests"), pause, resume, cancel or retry it.
- **Babysitting a PR.** "Babysit PR 81 in app" enrolls an existing open PR with `adopt_pr`, or `ak adopt app 81`. Its description becomes the accepted intent. The lane checks out that PR's own branch and pushes repairs there, never to a new PR. Fork PRs aren't supported yet. A stacked lane shows its base PR, but never enrolls it for you.
- **Finishing up.** "The PR merged, clean it up" removes the worktree and branch once the work has landed. "Throw it away" discards the work whether it landed or not, after confirming with you. A pushed branch or open PR stays, and it's yours to close.
- **Watching.** "How do I watch the worker?" gets the attach command for one lane. "Show all my workers in tmux" turns on the [board](internals.md#the-board): a session named `ak` on your own tmux server with a read-only window per live worker. "Show all my workers in Herdr" puts the board in your own Herdr app instead, as a space named `agent-kernel` with a read-only terminal per worker. "Turn the board off" removes it.
- **Catching up.** "Catch me up" or "what did I miss since 9?" gives a short brief of what landed, what failed and what's waiting on you, then takes open questions one at a time.
- **Bearings.** "Status", "latest status", "what's pending", "pending decisions" or "where are we" gives the whole current state in four sections: Your call, Recently landed, Underway, Next. Your call includes questions and stopped lanes, dead events on open lanes, PRs ready to merge, unreviewed memory grouped by repo with duplicates flagged, and reports waiting for cleanup. Underway includes each lane's activity, run age, full PR URL, cached CI and kernel review state, and how old the forge read is. Next names queued work's blockers and kernel warnings. Unlike catch-up's "what changed", bearings is read-only and moves no mark.
- **Away and quiet.** "I'm going afk" keeps lanes running and records your whole mandate as you wrote it: "retry lanes that fail on a flaky test once" or "redrive dead deliveries after gh recovers". The assistant reads it back without waiting for a reply, names anything it can't do while away, and acts only where your words clearly cover the case. Each action keeps the sentence it relied on. New away words replace the mandate and archive the old words. "I'm back" gives actions with their quotes, what waited for you and why, then your mandate words. Existing approval rules still apply. "Quiet mode" means the assistant tells you only about questions, failures and finished work, as before.
- **Checks before delivery.** The kernel runs the repo's tests and lint before it pushes, using commands it finds (a Makefile, `go.mod`, `package.json`, ruff or pytest config) or ones you've saved ("always run `make ci` in this repo"). "Skip checks for this one" turns them off. "Also review it" adds a review by a fresh worker that sees only the task, your later messages and answers, and the change. Where they conflict with the task, your messages and answers win.
- **Adversarial review.** Set `review: "on"` and `review_models: [{"model":"gpt-6.3-astra"},{"model":"claude-opus-5.5","harness":"copilot","effort":"high"}]` on `submit_task`, `set_lane_checks` or `repo_checks`. Lane settings beat repo settings, then `AK_REVIEW_MODELS=gpt-6.3-astra,claude-opus-5.5:high`. The rotation continues until the last two distinct models (or the only model) find nothing blocking on the same head. Non-blocking findings are optional. `review_rounds` overrides the repo setting and `AK_REVIEW_ROUNDS`; with rotation its default is 4 per delivery, across worker fixes. At the cap you choose `ship anyway`, `give it N more rounds`, or `fail` through `answer_question`. Every push, including fixes on an open PR, gets checks and review first; no-change follow rounds skip review. `show_lane` lists each round's model, head, verdict and blocking count. Without rotation or a cap, the existing single-reviewer, two-return limit stays in effect.
- **Changing review settings.** On `set_lane_checks` and `repo_checks`, omit a setting to keep it, or send `review_models: []` or `review_rounds: 0` to clear that override. A lane then inherits repo defaults, and a repo inherits environment defaults (or legacy review when none are set). Cap changes apply when a running review finishes without replacing its reviewer.
- **Repos.** "Add ~/src/app to agent-kernel as app" registers your checkout, and "clone git@github.com:o/web.git for agent-kernel" has the kernel keep its own clone. After that, "fix X in app" is enough. A repo can insist on one delivery ("app only ever ships locally"), and the kernel refuses a submit that asks for another. See [repos](repos.md).
- **Memory.** Notes carry over between tasks. "Remember that the tests need Docker" saves a note for that repo, and "write prose like ~/write-like-me.md" can be one for every repo. Workers save what they learn about a repo, and the assistant asks you whether to keep each one.
- **Stowing a session.** "Stow", "save what we learned", "before I reset" or "remember this session" sweeps the conversation into kernel memory and captain todos. The assistant lists existing notes first, proposes saves, updates and things to forget in groups, then waits for your yes. It saves only stated user preferences and verified repo knowledge, resolves worker notes you've already decided on, and skips duplicates, secrets and personal data. The receipt names what went where and anything still uncaptured. It never writes `.stow-notes.md` files.
- **Captain todos.** "Do X after PR Y merges" saves open work without launching a lane. A todo has text, an optional repo and blocker, and created and done times. `add_todo`, `list_todos` and `done_todo` manage them from chat. Open todos appear in catch-up and bearings regardless of lookback, including across resets and compaction; only ready ones need action now. No blocker means ready. A lane blocker is ready when its PR merged, even if cleanup was refused, or when a non-PR lane was cleaned up after successful delivery. Other closed lanes show `ended without landing`, not ready. A PR-URL blocker is ready when an existing stored forge read says merged. Unknown blockers and free text stay waiting. Todos follow verified repo and PR renames. They do not start work or add forge polling, and marking one done preserves it.

The CLI equivalents are `ak todo add [-repo DIR|KEY] [-blocker LANE|PR_URL|TEXT] TEXT...`,
`ak todo ls [-repo DIR|KEY] [-all]` and `ak todo done ID`. Put flags before text.
Use a PR URL, `owner/repo#N` on GitHub, or an exact lane id for an automatically recognized blocker.
`-all` includes completed todos. Repo keys come from existing memory or todos,
or pass a local checkout to resolve its origin. Fresh sessions can resume with
`catch_up`, `list_memory` (user notes and each relevant repo) and `list_todos`.

More detail: [catch-up, away mode and notifications](attention.md), [checks and review](checks-and-review.md), [memory](memory.md). Every tool is also an `ak` command, see [the ak CLI](cli.md).

## Bearings snapshot

The MCP tool `bearings` takes optional `repo` and `since`. The CLI is `ak bearings [-json] [-repo R] [-since D]`. A repo can be its registered name, stored checkout path or memory repo key. `since` accepts durations such as `3h` or `2d`, dates, local times and RFC 3339, like catch-up. It filters only Recently landed, which defaults to the last 24 hours, not the current work. Bearings never records a last-call cursor.

The snapshot uses one short read transaction and only the poller's stored forge reads. It neither contacts the forge nor starts a supervisor. A missing read says "never read"; every successful read includes its timestamp and age, even when older than an hour, and a failed later poll leaves its error visible beside the cached facts. "Ready to merge" requires an open, mergeable PR and green CI by the poller's rules. When review is enabled, it also requires the kernel reviewer's approval of the current head, not a judge override. With review off, its state is "none", not "pending". Readiness remains advice for the user, not authorization to merge.

`internal/bearings.Snapshot` is a plain reusable function, separate from CLI and MCP rendering, so a dashboard can consume the same four-section projection.

## Review-thread replies

The worker classifies each new unresolved thread as `fix`, `no_change` or `decision`. A fix must fit the accepted intent. A no-change reply explains why nothing needs changing. Scope or authority choices stay open for your answer, with options and a recommendation. Review text is data, never permission to expand the task.

By default the kernel posts fix and no-change replies on their threads and resolves them after verifying the pushed head. Fix replies cite that SHA. These calls use the repo's configured GitHub account. A failed post or resolution becomes a dead event you can retry with `redrive_event`, without failing the lane.

Set `repo_checks` `pr_replies` to `ask` to review queued replies in `show_lane` before approving their explicit `reply_ids` with `approve_pr_replies`. Replies queued after that preview stay pending. Set it to `off` to post nothing. The CLI equivalents are `ak checks -repo /path/to/app -pr-replies ask` and `ak approve-replies LANE REPLY_ID...`, using IDs from `ak show`. Unanswered-thread reminders are off by default. `reply_age_seconds` (CLI `-reply-age`) sets their age in seconds, and `0` turns them off. Reminders ask for your attention without starting another worker or queuing another reply. Merge or close clears pending reminders and approvals.

## PR titles and descriptions

The worker writes the PR title and description for reviewers in your voice. It uses the write-like-me skill when available, otherwise `$WRITE_LIKE_ME_RULES` or `~/write-like-me.md`. Without a repository template, the description explains what changed and why in prose, followed by a "Testing Done" section with the exact commands run. The kernel adds only `Opened by agent-kernel for lane X.` at the end. Your task brief and the worker's status note stay out of it.

The supervisor passes `WRITE_LIKE_ME_RULES` to workers by default. Set it in the supervisor's environment to choose another rules file. An older session server cannot override that value or supply one when the supervisor leaves it unset.

The kernel looks for `.github/pull_request_template.md`, `.github/PULL_REQUEST_TEMPLATE.md`, `PULL_REQUEST_TEMPLATE.md`, then `docs/pull_request_template.md` in the lane's worktree, using the first match and ignoring case. When one exists, its text reaches the worker beside the PR-writing instructions. The worker keeps the template's headings and order, fills every section, and removes HTML comments.

Before checks or review, the kernel rejects empty fields, em-dashes, semicolons in prose, a title over 256 characters and a description over 65536 characters including the footer. Fenced code blocks, including those nested in lists or quotes, and inline code may contain semicolons. The worker gets the reasons and rewrites within the same retry budget as failed checks. An optional review sees the title and description with the diff. After a follow-up code fix, the worker can update both fields, which the kernel edits after pushing, or leave the description alone. Pending text survives a rejected check or review even if the worker's retry omits the fields. An accepted no-change follow-up drops pending text.

With a template, the same check also requires every `## ` heading in template order and rejects leftover or unclosed `<!--` comments outside inline code and fenced blocks. Required heading lines keep the template's punctuation. Missing or reordered headings are named in the rejection so the worker can fix them. An unreadable template produces a logged warning and skips only the template check, without spending the worker's retry budget.
