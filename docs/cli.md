# The ak CLI

Most captain tools also have a command. The plugin does not need them, but they help in scripts. `ak -h` lists every command and its flags, and `ak <command> -h` gives the details for one. This page covers what the help text doesn't.

```sh
CGO_ENABLED=0 go build -o bin/ak ./cmd/ak
bin/ak version                     # ak and Claude Code versions, and whether that one is verified
bin/ak doctor                      # the same checks as check_setup, plus repos below the quality floor
bin/ak upgrade -n                  # what an upgrade would change: build commits, schema migration, busy lanes
bin/ak upgrade                     # fast-forward the source, back up ak.db, rebuild, restart the supervisor and dash
bin/ak dash                        # start the dashboard service if none serves, and print a one-use login address
bin/ak ensure                      # one-step setup: check_setup's checks, then build and start the supervisor and ak dash if missing (-no-dash skips the dash)
bin/ak supervise &                 # the one supervisor per AK_HOME
bin/ak submit -repo ~/src/app "Fix the flaky retry test in pkg/client"
bin/ak status                      # whether the supervisor runs, then lanes, activity, open questions, PR links
bin/ak bearings -json              # whole current state, cached forge facts and their ages
bin/ak show <lane>                 # runs, questions, findings, the skill graph's next moves after a review, audit trail, attach command (-detail: a typed PR review's full report)
bin/ak attention -wait             # block until something new needs you
bin/ak answer <lane> "use v2"      # answer a worker's question
bin/ak steer <lane> "add tests"    # new instructions for a worker ("-" reads stdin)
bin/ak cleanup <lane>              # after the work has landed
bin/ak follow <lane>               # follow a done lane's PR until it merges, or again once a closed PR is reopened (-off stops)
bin/ak adopt app 81                # follow an open PR you already have and fix it on its own branch
bin/ak adopt -review app 81        # follow any PR, a fork's too, only to review each new head
bin/ak post-review <lane>          # post a finished PR review's typed verdict on the PR as one GitHub review
bin/ak catchup                     # what happened since your last catch-up
bin/ak metrics -since 7d -by harness  # velocity, time in state, staleness, failures, flaky checks, concurrency, queue wait, usage
bin/ak metrics -skills                # the skills runs used, per skill, lane kind and harness
bin/ak scorecard -since 7d            # dev lanes by skills version, plus attention overrides and waits
bin/ak scorecard -since 7d -failures  # also list the lanes that went wrong
bin/ak mode away -note "retry flaky lanes once" -expected-return 2026-12-19T10:00:00Z
bin/ak mode present                # back, with the catch-up for the time away
bin/ak board on                    # a read-only window per live worker in tmux session ak
bin/ak board on -target herdr      # or a viewer terminal per live worker in Herdr, space agent-kernel
bin/ak checks -repo ~/src/app      # the checks this repo's lanes run, and whether they're reviewed
bin/ak checks -repo ~/src/app -set 'make ci' -review on
bin/ak lane-checks <lane> -off     # no checks for this one lane
bin/ak memory add "Write commit subjects in the imperative"
bin/ak todo add -repo ~/src/app -blocker o/app#12 "Follow up after the PR merges"
bin/ak todo ls                     # open captain work and blocker readiness
bin/ak todo done 1                 # keep the todo with its completion time
bin/ak doc add -file ~/.cache/ak-briefs/plan.md   # ask the user through a decision doc
bin/ak repo add -path ~/src/app -delivery local   # register a repo, its dev lanes kept local
bin/ak repo add -origin git@github.com:o/web.git  # the kernel clones and manages it
bin/ak repo list
bin/ak repo remove web
bin/ak repo merge -name web -mode shadow   # set web's merge grant (never from a worker run)
bin/ak merge list                  # grants, pause and the kernel's merge records
bin/ak workspace add work -dirs ~/src -account github.com=octo   # repos under ~/src are homed in work
bin/ak workspace list
bin/ak workspace set work -max-live 4  # cap work's live lanes under AK_MAX_LIVE
bin/ak workspace set work -max-open-prs 15 -max-wait 24h  # attention budget caps, 0 clears one
bin/ak workspace adopt work          # home repos under work's dirs there, with their open lanes
```

Lane commands such as `pause`, `resume`, `cancel`, `retry` and `discard` go to the database as events. So do `redrive <event>` and `notify resend <note>`. The CLI then waits for the supervisor's verdict. With no supervisor running, the event stays queued. `submit`, `adopt`, `follow` and `lane-checks` queue events too, like the lane commands.

`catchup`, `mode`, `away-action`, `board`, `memory`, `todo`, `doc`, `repo`, `merge` and `checks` write to the database directly and need no supervisor. So do read-only commands such as `status`, `show`, `scorecard` and `metrics`.

A few commands are for the plugin, not for you. `ak session-context` is its SessionStart, PreCompact and Copilot CLI prompt hooks, which print the routing rule, your notes and, after a compaction, a snapshot of the kernel. `ak statusline` is a status line command that prints the mode and how many items need you, like `ak: captain@work, 1 need you` ([the status line](setup.md#the-status-line)). `ak mcp-captain` is the captain MCP server, and `-workspace NAME` binds its session to a workspace ([which workspace a captain session serves](repos.md#which-workspace-a-captain-session-serves)).

## dash

`ak dash` runs the dashboard as a headless service, one per `AK_HOME`. It runs in its own process, so it outlives the shell that started it. If none is serving, `ak dash` starts one, logging to `$AK_HOME/dash.log`. It then prints a login address whose token works once, within 2 minutes. Run `ak dash` again for another address.

`-open` opens the address in your browser through a 0600 redirect page, so the token never shows in a process's argv. The dash serves on `127.0.0.1:43781`, so the address stays the same across restarts. If another process holds that port, such as another user's dash on a shared host, it serves on a free port instead and says so in its output and in `dash.log`. `-addr` picks another loopback address, used as given with no fallback. `AK_DASH_ADDR` changes the default.

`ak dash restart` and `ak upgrade` keep the running dash's address. So a dash that fell back to a free port stays there after 43781 frees up. To move it back, run `ak dash stop`, then `ak dash`. `ak dash login`, `status`, `stop` and `restart` manage the running dash. A restart makes new secrets, so old logins end.

The dashboard reads `ak.db` read-only and works with no supervisor. A lane action queues an event the supervisor applies or refuses, the same as the CLI. It refuses any request whose `Host` isn't a loopback name with its port, so an SSH forward works but a proxy that rewrites `Host` doesn't. Anyone with an account on the machine can reach the port, so don't run it on a shared host. [The dashboard](usage.md#dashboard) says what each tab shows.

## submit

`-repo` takes a registered name or a path, and a registered repo's base and enforced delivery apply ([repos](repos.md)). `-kind report` asks a question instead of a change, and `-pr N` (or a URL) makes the report about a PR: the lane starts at the PR's head with its `gh pr view` JSON, diff and review comments in the run dir's `pr/`. `-skill NAME` starts a report with a skill of the pinned pack and loads the role that carries it ([skills](skills.md)). A task or title that looks like it holds a token or private key is refused.

`-deliver` picks what happens to a dev lane's branch: `pr` (the default) pushes it and opens a PR, `push` pushes it, and `local` leaves the branch in your repo for you to merge (`ak show` prints the `git merge`). `-follow on|off` says whether the kernel follows the PR until it merges ([following a PR](internals.md#following-a-pr)), and defaults to the repo's setting, which defaults to on.

`-base` names the branch on origin the lane starts from. It defaults to the repo's base. It also takes two bases that are not on origin:

- `pull/N/head` starts from PR N's head.
- `<remote>/<branch>` starts from a branch of another remote of the repo, such as your fork. If origin already has a branch by that name, origin's wins.

The kernel decides at submit whether `<remote>/<branch>` means origin's branch or the remote's, asking origin itself. It keeps a remote's branch as `refs/remotes/<remote>/<branch>`, so a remote added or removed later does not move the lane. You can give that form too. The kernel fetches either base into its own ref under `refs/ak/base/`. It never changes your git config.

A PR cannot target either base. A dev lane on one needs `-deliver local` or `push`. It lands once its work is on that base. For a PR's head, that means the work was pushed to the PR's branch or merged with the PR. The kernel never pushes to that branch. Push there yourself.

`-harness copilot`, `-harness agy` or `-harness muse` runs the worker on Copilot CLI, Google Antigravity's `agy` or Meta Muse ([muse-cli](muse-cli.md)). The supervisor must have found that binary when it started, or the submit is refused. `-review-harness`, `-review-model` and `-review-effort` pick the reviewer's. `-workspace NAME` puts the lane in a [workspace](repos.md#which-workspace-a-lane-is-in) other than its repo's. [Configuration](configuration.md#harness-and-model-selection) has how harness, model and effort are picked.

`-every WHEN` or `-at TIME` makes a [schedule](usage.md#schedules) instead of starting the lane now. `WHEN` is `daily 08:00`, `weekdays 08:00`, a day and a time such as `mon 09:00`, or a duration of 30m or more such as `6h`. `-at` runs once, at `09:00` (the next one), `2027-01-05 09:00`, an RFC 3339 time or a duration from now such as `90m`. Times are in your zone, from `TZ`, else `/etc/localtime`, else UTC.

`-name` names the schedule. `-key K` makes it safe to retry: a key already used prints that schedule and makes no other. The submit's checks run when you make the schedule, and it prints the schedule's id and next run.

## checks and lane-checks

`ak checks -repo R` shows a repo's settings next to what detection finds right now. It also changes them. Besides the checks and review, it sets:

- whether new PR lanes are followed, and for how many fix rounds (default 5)
- whether each new head of a followed PR gets a factory-reviewer review (default on)
- how many added lines a delivery can have before it waits for you (default 1000)
- which paths hold only docs, and which checks a docs-only lane skips
- how replies to review threads go out ([following a PR](internals.md#following-a-pr))
- the repo's reviewer harness, model and effort
- the repo's [memory](memory.md) budgets

`-diff-exclude GLOB` leaves paths out of the line count. `-diff-exclude default` restores the lockfile globs, and `-diff-exclude ''` alone counts every path. `ak lane-checks LANE` changes one lane's checks, review and reviewer. `-review repo` goes back to the repo's setting.

With `-pr-replies ask`, `ak approve-replies LANE REPLY_ID...` posts the queued replies you approve, using the IDs `ak show` lists.

`-review-post ask|auto` says whether a review the kernel drafts on someone else's PR waits for you (`ask`, the default) or posts on its own (`auto`), except one with an `ask_user` finding ([review-only follow](checks-and-review.md#review-only-follow)).

`ak post-review LANE` posts a finished PR review lane's typed verdict on its PR as one GitHub review, with line comments on the changed lines ([posting a review](checks-and-review.md#posting-a-review)). For a review-only lane's draft, it's your OK to post that draft. `-at-move N` refuses it if the lane moved since `ak show` printed that move.

## adopt

`ak adopt REPO PR` enrolls an open PR whose head is in the repo itself. The lane follows it and pushes fixes to the PR's own branch ([following a PR](internals.md#following-a-pr)). `-review` follows any open PR, a fork's too, only to review each new head. It never pushes, and each review waits as a draft for your OK unless the repo sets `review_post` to `auto` ([review-only follow](checks-and-review.md#review-only-follow)).

## worker complete

`ak worker complete` is how a worker reports a committed change. For an initial `pr` delivery it needs `-pr-title` and `-pr-body`, which become the PR's title and description. `-summary` is a status note for the kernel and never becomes the PR text. A follow-up round can pass both PR flags to update the description after the push, or neither to keep it. When the repo has a PR template, the description must keep its `## ` headings in order and leave no HTML comments. [The worker protocol](internals.md#the-worker-protocol) has the rest.

## repo

`ak repo add` registers your checkout with `-path` or has the kernel clone one with `-origin`. `-harness`, `-model` and `-effort` set the repo's worker defaults, and an empty value clears one. `-account` names a gh login to push and open PRs as, for a repo gh's active account can't reach (`none` clears it). `-workspace NAME` homes the repo in a workspace. `ak repo remove` deletes a kernel clone but never your checkout, and is refused while one of the repo's lanes is still open. See [repos](repos.md) and [workspaces](repos.md#workspaces).

## merge

The kernel does not merge PRs yet. These commands set and read the approval the gated merge (issue 205) will act on.

`ak repo merge -name NAME -mode off|shadow|on` sets a repo's merge grant. With no `-mode`, it prints the grant's history. `shadow` will record what the kernel would merge, without merging it. You set a grant yourself, or your captain session sets it by running this command. The captain has no MCP tool for it. The command refuses in a worker run (`AK_TOKEN` set), so workers cannot set one.

Grants are append-only, and each one is written with a `merge_grant` audit row. A grant with no matching audit row reads as off, and so does one set before its repo was removed, re-added, renamed or replaced by another checkout under that name.

A grant says how PRs merge while the captain is away. It is not a security boundary. A worker can still write `ak.db` or run `gh pr merge` with your login. Every catch-up's header names each repo whose grant is not off, flags a grant with no matching audit row, and says when merges are paused.

`ak merge list [-repo NAME]` shows each repo's grant, whether merges are paused, and the kernel's merge records, newest first. `ak merge show ID` prints one record. `ak merge pause` holds every repo's merges until `ak merge resume`. Anyone can pause, but a worker run can't resume.

## todo

`ak todo add [-repo R] [-blocker LANE|PR_URL|TEXT] TEXT...` saves captain work without starting a lane. Put flags before the text. `ak todo ls` lists open todos, oldest first (`-all` adds done ones), and `ak todo done ID` marks one done.

A todo is ready when it has no blocker, when its blocker lane's PR merged, when its non-PR blocker lane was cleaned up after delivery, or when a stored forge read says its blocker PR merged. A blocker lane that ended without landing shows that, and unknown or free-text blockers stay waiting. Reading todos never polls a PR or starts work. `owner/repo#N` is turned into a GitHub PR URL.

## schedule

`ak schedule list` shows each schedule's id, name, state, when, zone, next run in its zone and last lane. `-all` adds removed ones.

`ak schedule pause ID` stops a schedule from opening lanes. `ak schedule resume ID` starts it again at the first slot after now, with no catch-up for slots missed while paused. `ak schedule remove ID` ends it. Each change leaves an audit row. A worker run can list schedules but can't make or change one.

## doc

`ak doc add -file PATH [-lane LANE]` registers a decision doc, as the captain's `register_doc` tool does (see [decision docs](#decision-docs)). `ak doc list` lists open docs, `ak doc show ID` prints the user's answers without marking them read, and `ak doc close ID` closes one. A worker can't add or close a doc.

## attention and catchup

`ak bearings` is the whole current state: Your call, Recently landed, Underway, Next. It moves no mark, starts no supervisor and never calls the forge, so it shows cached reads with their ages ([bearings](#bearings-snapshot)).

`ak attention` lists what needs you now, and `-wait` blocks until something new does. Each answer ends with a cursor and the command that waits for anything newer. `-wait` exits 0 with new items, 124 when its timeout (default 10m) passed with nothing new, 1 on an error such as no running supervisor and 2 on a bad flag. A captain runs it in the background ([what needs you](attention.md#what-needs-you)).

`ak catchup` covers what happened since your last catch-up and moves your mark. `-since 3h` looks back from a time you name and `-keep-mark` leaves the mark alone. Open captain todos always show, whatever the window.

`ak mode` shows or sets your presence ([away and quiet](attention.md#away-and-quiet)). `ak mode away -note TEXT` stores your mandate word for word, and `-preset` adds a [named one](attention.md#away-presets). Your own CLI commands still work while you're away. `ak away-action` records an action taken outside the kernel against the mandate. `-workspace W` scopes bearings, attention, catchup and mode to one workspace ([what a bound session sees](repos.md#what-a-bound-session-sees)).

## scorecard

`ak scorecard` scores dev lanes by the skills version they loaded, over all time unless `-since T` (the `ak metrics -since` forms) limits it to lanes created since T. `-failures` also lists each lane that went wrong, and `-json` prints JSON. [Scorecard](skills.md#scorecard) says what each number means.

## metrics

`ak metrics` reports how the kernel did over a window (default 7d) from `ak.db` alone. It opens the database read-only and never calls the forge. `-by` groups by `pack`, `harness`, `model` or `effort`. The captain tool `metrics` returns the same text.

- Velocity: p50 and p90 minutes from a lane's creation to its PR opening and to the merge, and follow-up rounds per merged PR. Adopted PRs are left out.
- Time in state: total time in each live state inside the window.
- Stale now: lanes in one live state for over 24h, and followed PRs whose last good forge read is over 24h old.
- Reliability: failed lanes by cause, captain retries, lost runs and dead events.
- Flaky checks: a check that failed and later passed on the same head with the same commands. Nothing reruns a check to tell, so it's a proxy.
- Concurrent runs: the peak and the average.
- Queue wait: p50 and p90 minutes a queued lane waited, by what held it: `backoff` (waiting out a relaunch backoff), `cap` (the live lane cap), `workspace` (its workspace's own cap), `host` (the host gate), `run` (its last run hasn't ended), `skills` (its skills pack is cloning) or `prep` (its worktree is being made).
- Supervisor starts: planned restarts (a restart in place or a clean stop), crashes and reboots, plus how long no supervisor ran.
- Usage, "reported by the agent's transcript, estimate": tokens (output, input, cache read and cache write), Claude Code's own cost estimate, Copilot's nano-AIU and premium requests, and model mismatches, for runs that ended in the window. Runs with no usage row count as not recorded: runs launched before the kernel kept usage, runs on agy or muse, and runs not read yet.

Queue wait and supervisor starts are recorded from the first start of a supervisor that records them. That start counts as neither planned nor a crash, and a window that reaches back before it says "not recorded". A supervisor that fails to start doesn't count as a clean stop, so the start after it counts as a crash.

After a Claude Code or Copilot run ends, the kernel reads its transcript off the tick and keeps one usage row per run. A session resumed across runs is split by time, so each message counts once. A missing, cut or malformed file, or one over 64 MiB, gives a row marked missing or partial. The worker can write its transcript, so these numbers are the harness's word, not proof. The kernel keeps no price table.

`ak metrics -skills` counts instead the skills that runs ending in the window used, per skill, lane kind and harness: each Skill call (with the calls that failed) and each read of review-core's `SKILL.md`, which the review skills read rather than invoke. The same transcript read fills it. Runs whose transcript couldn't be opened count apart, as runs with no transcript, and runs it hasn't read count as not recorded. `-skills` doesn't take `-by`.

## cleanup

`ak cleanup` removes a lane's worktree and branch once the work has landed. The kernel runs it itself when a followed PR merges, and `AK_UNMERGED_CLEANUP_DAYS` after one closes without merging ([housekeeping](configuration.md#housekeeping)).

It passes only on a clean tree. A `pr` or `push` lane passes when its head is on an origin branch, in a merged PR, or already in the base branch by content. So a lane passes right after delivery. A `local` lane passes once its work is in the base branch.

On a `pull/N/head` or `<remote>/<branch>` base, the base is fetched again first. A lane then passes once its work is on the PR's branch or the remote's branch. A report lane skips the landed check.

Cleanup is refused when the worktree has uncommitted changes or a git operation in progress. It is also refused when the worktree has commits no surviving ref holds, a submodule, a git repo inside an ignored dir, or a lock. The refusal says where the work is. Cleanup does not look at reflogs. A commit only a reflog holds is lost.

`discard` removes the worktree whatever its state. `cancel` stops the worker and keeps the worktree and branch. Either way, a branch or PR already pushed stays on the forge, and the reply says which.

## Bearings snapshot

`bearings` (or `ak bearings [-json] [-repo R] [-since D] [-workspace W]`) gives four sections:

- **Your call.** Questions, stopped lanes, dead events, PRs ready to merge, unreviewed memory, reports waiting for cleanup.
- **Recently landed.** Filtered by `since`, 24 hours by default. `since` filters only this section.
- **Underway.** Each lane's activity, PR, cached CI and review state.
- **Next.** What queued work waits on.

It is read-only. It never calls the forge or starts a supervisor.
It uses only the poller's stored reads, each with its age.

### Ready to merge

"Ready to merge" needs all of these:

- an open, mergeable PR with green CI
- the kernel reviewer's approval of the current head, when review is on
- a clean typed PR review verdict on that exact head

A green PR without that verdict shows as "PR green, no PR review on this head".
That is advice for you, not permission to merge.

### Captain session

Bearings and catch-up name the captain session: the chat that made the last captain tool call.
They give the exact command to resume it when the harness gave its id.
They also give the supervisor's last heartbeat.
After a restart, that is how you get back to the chat that was acting as captain.

## Captain tool calls

You do not type these. The assistant does.
Each example is a tool name and its JSON arguments.

### Start work

Start a dev lane:

```text
submit_task {"repo": "app", "task": "Fix the login redirect. Add a test that fails before the fix."}
```

Start a report lane on a PR. The `pr` field is a string holding a number or a URL:

```text
submit_task {"repo": "app", "kind": "report", "pr": "12", "task": "Review PR #12. Lead with blocking findings."}
```

Follow a fork PR in review-only mode. Leave `review_only` out for a same-repo PR you want repaired:

```text
adopt_pr {"repo": "app", "pr": 81, "review_only": true}
```

### Steer and read state

Steer a running lane, then read the whole state:

```text
steer_lane {"lane": "l3fa2c1", "text": "Also add tests for the empty case."}
bearings {"since": "24h"}
```

## Notification kinds

The `kind` values in [notifications](attention.md#notifications), grouped.
Fields named here, such as `pr_url` and `text`, are fields of the JSON item.

### Lanes

| Kind | Meaning |
|---|---|
| `question`, `blocked`, `stale`, `failed`, `silent` | The lane is stopped or waiting on you. |
| `unread` | A worker did not read a steer message. |
| `dead` | An event failed for good, named in `event`. |
| `review` | Work is ready, a PR in `pr_url` or a branch in `text`. |
| `report` | A report lane's findings, or a dev lane's no-change reason, in `text`. |

### PR news

| Kind | Meaning |
|---|---|
| `judge` | A delivered PR's failing checks, conflict or review, or a decision the judge left to you, in `text`. |
| `merge_ready` | A PR in `pr_url` that is green and merges cleanly. It suggests merging only when a clean typed review verdict covers its exact head. Otherwise its text leads with "PR green, no PR review on this head" or "PR green, review not clean". |
| `pr_base_red` | A followed PR's new failures also fail on its base, so no fix round started. |
| `pr_rerun_needed` | A followed PR's CI job lost its runner and the one rerun was spent or failed. Rerun it by hand. The run URL is in `text`. |
| `follow` | The kernel stopped acting on a followed PR: fix rounds used up, or someone else pushed. |
| `merged`, `cleanup_refused`, `pr_closed` | A followed PR merged and was cleaned up, merged but cleanup was refused, or closed without merging. |
| `unreviewed_head`, `review_unacted` | A followed PR's review state ([internals](internals.md#review-state-of-a-followed-pr)). |
| `pr_replies` | Review-thread replies waiting for your approval under `pr_replies` `ask`. |
| `review_post` | A draft review of a review-only PR. It waits for your `post_review`, or for CI before an approval, and names the review lane ([review-only follow](checks-and-review.md#review-only-follow)). |
| `pr_reminder` | Review threads still unanswered after `reply_age_seconds`, named in `text`. |
| `pr_not_found` | A followed PR reported as not found for a day, so the kernel stopped reading it. |

### Other news

| Kind | Meaning |
|---|---|
| `memory_budget` | Your notes, a workspace's or a repo's are over their [budget](memory.md), with bytes over and note ids in `text`. |
| `memory_docs` | A repo's confirmed test notes are due one docs lane ([test notes](memory.md#test-notes-go-to-the-docs)), with note ids in `text`. |
| `model_mismatch` | A run's model differs from the full model ID it launched with, or changed while it ran. The run goes on. News for a day, model names in `text`. |
| `attention_budget` | A workspace is at or over its [attention budget](attention.md#attention-budget). New work waits. Caps and numbers are in `text`. |
| `dash_message` | A dashboard message, id in `message`, your words in `text`. |
| `doc_answer` | Answers on a decision doc, doc id in `doc`. |
| `schedule_refused` | A scheduled lane's slot was refused, reason in `text`. |
| `schedule_skipped` | A slot opened no lane. The schedule's last lane is still open, in `lane`. |
| `schedule_paused` | The kernel paused a schedule after 3 refused slots in a row. |

## Dashboard messages and decision docs

### Messages from the dashboard

Decisions in `ak dash` has a "Message captain" button in its header.
The page saves the message in `ak.db`. While it waits, it is a `dash_message` item.
The kernel records it within seconds, and the captain's watch wakes on it.
Away and quiet never hold one back, since you sent it.
The captain acts on it as your own request.

While away, the captain still answers on the page, but the message is not a mandate.
The [mandate quote](attention.md#mandate-quotes) calls still need a quote from your away words.
If your away words do not cover a request, the reply says it waits for your return.

It answers with `reply_dashboard`, giving the message id and its reply.
From a terminal: `ak reply-dashboard -message ID -text TEXT`.
The page shows the reply quoted, labelled "the captain", with Markdown rendered.
Paragraphs, lists, bold, `code` and http links render. Everything else, raw HTML included, shows as text.
The item then closes. The list puts the newest message first.

- The reply goes to the page, not to chat. A message does not end away mode.
- `ak dash` never starts a model of its own.
- "Captain connected" shows only while a captain watches, by background `ak attention -wait -session N` or `wait_attention`.
- Otherwise it says "No captain connected", and a message waits.

The Clear button hides answered messages in every browser.
The kernel only stamps them cleared. Each message and reply stays in `ak.db`.
An unanswered message stays listed and open.
Clear hides only replies the page has shown.
With the workspace filter on, it hides that workspace's answered messages and those with no workspace.
With it off, it hides every answered message.

### Decision docs

When the captain needs your picks on a plan or report, it writes markdown in the decision doc shape:

- a title, Problem and Recommendation
- an optional PR table
- numbered Decisions with options
- an optional `Appendix:` line

It registers the doc with `register_doc`. From a terminal: `ak doc add -file PATH`.
Only the captain registers docs.
The kernel copies the text and appendix into `ak.db`, with a sha256.
A later edit to the file cannot change what you answered.

Registering the same file name again closes the open doc and adds the next revision.
The new revision's answers start empty.
If the closed one had unread answers, the result names it. `doc_answers` still reads them.
A doc that breaks the shape still registers. The result names each offending line.

Decisions in `ak dash` shows each open doc as a card.
`/docs/<id>` shows the whole doc and appendix ([dashboard](usage.md#dashboard)).
Send on the card saves your picks and note.
The kernel then raises a `doc_answer` item for the captain.

The item stays open until the captain reads your answers.
Away and quiet never hold one back.
`doc_answers` gives each question and your pick by full text, whether it was recommended, and your note.
Reading the answers closes the item. A later send raises a new one.
`close_doc` closes the doc once nothing more is asked.

### What you did from the dashboard

When you act from `ak dash`, the captain hears about it once as a `dash_action` item.
That covers answering, retrying, redriving, pausing, following, steering and discarding.
It also covers marking an effect sent, posting a draft review, submitting a task, and confirming, revising, forgetting or restoring a memory note.
An item reads like `From the dashboard, on lane lcc2cba: you answered question 174 with your words "A"`.

- The watch wakes on it, so the captain stops listing answered questions as waiting.
- It is news, not a decision. It needs no action and never reaches notify.
- It does not count in the dashboard or the status line.
- It clears once `needs_attention`, a wait or `catch_up` shows it.
- The captain's own commands never come back as news.
- Only a captain whose workspace holds the lane hears of it.
- Away and quiet hold it back, like a silent worker.
- Catch-up lists it under what you did from `ak dash`.
