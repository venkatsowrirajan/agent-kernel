# The ak CLI

Everything the tools do is also a command. The plugin doesn't need any of them, but they're handy in scripts.

```sh
CGO_ENABLED=0 go build -o bin/ak ./cmd/ak
bin/ak version                     # ak and Claude Code versions, and whether that one is verified
bin/ak doctor                      # the same checks as check_setup, plus repos below the quality floor
bin/ak dash                        # start the dashboard service if none serves, and print a one-use login address
bin/ak ensure                      # one-step setup: check_setup's checks, then build and start the supervisor and ak dash if missing (-no-dash skips the dash)
bin/ak supervise &                 # the one supervisor per AK_HOME
bin/ak submit -repo ~/src/app "Fix the flaky retry test in pkg/client"
bin/ak status                      # whether the supervisor runs, then lanes, activity, open questions, PR links
bin/ak bearings -json              # whole current state, cached forge facts and their ages
bin/ak show <lane>                 # runs, questions, findings, audit trail, attach command (-detail: a typed PR review's full report)
bin/ak attention -wait             # block until something new needs you
bin/ak answer <lane> "use v2"      # answer a worker's question
bin/ak steer <lane> "add tests"    # new instructions for a worker ("-" reads stdin)
bin/ak cleanup <lane>              # after the work has landed
bin/ak follow <lane>               # follow a done lane's PR until it merges, or again once a closed PR is reopened (-off stops)
bin/ak catchup                     # what happened since your last catch-up
bin/ak metrics -since 7d -by harness  # velocity, time in state, staleness, failures, flaky checks, concurrency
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
bin/ak repo add -path ~/src/app -delivery local   # register a repo; its dev lanes stay local
bin/ak repo add -origin git@github.com:o/web.git  # the kernel clones and manages it
bin/ak repo list
bin/ak repo remove web
bin/ak workspace add mai -dirs ~/src -account github.com=octo   # repos under ~/src are homed in mai
bin/ak workspace list
bin/ak workspace set mai -max-live 4  # cap mai's live lanes under AK_MAX_LIVE
bin/ak workspace adopt mai          # home repos under mai's dirs there, with their open lanes
```

`ak session-context` is the plugin's SessionStart hook: it prints the routing rule and your notes as Claude Code hook output, plus a `systemMessage` line that tells you whether the session is a captain or a full session. `ak session-context prompt` and `ak session-context compact` are its Copilot CLI hooks on `userPromptSubmitted` and `preCompact`. The first prints the same text as Copilot hook output once per session, and the second makes the next prompt print it again, with a kernel snapshot. After a compaction (SessionStart's source `compact`) the context also holds that snapshot: the Your call items and the lanes underway, plus the attention cursor and the watch command in a captain session. `ak session-context pre-compact` is the plugin's PreCompact hook. In a captain session it prints plain text that tells Claude Code's summary what to keep and what to drop. In a full session it prints nothing.

`ak statusline` is a status line command. It reads the status line JSON on stdin and prints the mode and how many items need you, like `ak: captain, 2 need you`. A session bound to a workspace names it and counts only its items, like `ak: captain@mai, 1 need you`. `ak statusline copilot` is the Copilot CLI form, which leaves the mode out. See [the status line](setup.md#the-status-line).

`ak mcp-captain` is the plugin's captain MCP server. `-workspace NAME` binds its session to a workspace, over `AK_WORKSPACE` ([which workspace a captain session serves](workspaces.md#which-workspace-a-captain-session-serves)).

The rest are `pause`, `resume`, `cancel`, `retry`, `discard`, `redrive <event>` and `events`. Each command is written to the database as an event, and the CLI waits for the supervisor's verdict. With no supervisor running it stays queued. `catchup`, `mode`, `away-action`, `board`, `memory`, `todo` and `repo` write to the database directly and need no supervisor.

## dash

`ak dash [-addr 127.0.0.1:0] [-open]` runs the dashboard as a headless service, one per `AK_HOME`, in its own detached process with its own session, so it outlives the shell or captain session that started it. If none serves, it starts one the way `ak ensure` does (its log is `$AK_HOME/dash.log`). Then it prints a login address with a token that works once, within 2 minutes. Run it again for another address: it asks the dash already serving for a fresh one and never starts a second. Opening the address sets a cookie for this port, and every later page needs that cookie. `-open` writes a 0600 redirect page under `$AK_HOME/dash/` and opens that in your browser, so the token never shows in a process's argv. It prints the address only if the browser couldn't open. The page is deleted once you log in, or after 2 minutes, or by a later `-open`. `-addr` must be a loopback address, and port 0 picks a free one. Port 80 is refused, since browsers leave it out of the `Host` and `Origin` the checks need.

The running dash is found through `$AK_HOME/dash.pid`, which holds its pid and start time, so a stale record or a pid another process took since never counts:

- `ak dash login [-open]` gets a fresh one-time login address from the running dash without restarting it. It fails if none serves.
- `ak dash status` says whether one serves, on which address, with its pid.
- `ak dash stop` stops it with SIGTERM, then SIGKILL after 5 seconds, and removes the record.
- `ak dash restart [-addr A] [-open]` stops it and starts a new one on the same address, or on `-addr` when given, then prints a login address. Logins to the old one end, since a new dash makes new secrets.
- `ak dash -foreground [-addr A] [-open]` serves in this process until you interrupt it, for debugging. It isn't recorded, so the commands above don't see it. A captain never runs this, or any dash, as a child of its own session.

`ak dash login` works by dropping a request file under `$AK_HOME/dash/` and sending the dash SIGUSR1, and the dash answers in a 0600 file beside it. A dash from before `ak dash login` existed would die of that signal, so `login` refuses one that never recorded its address and says to `ak dash restart`.

Once a named workspace exists, every lane card and decision card names its workspace, and the Lanes and Decisions tabs get workspace chips. A chip adds `?workspace=NAME` to the address, which shows that workspace's lanes and their cards, and cards with no lane, which every workspace shows. The Lanes and Decisions tab links keep it. Memory and Admin always show the whole kernel.

The dashboard never takes the leader lock or ticks, and works with no supervisor, saying so on the page. It reads `ak.db` read-only. A lane action queues an event the supervisor applies or refuses, as the CLI's commands do, and an action on a note in the Memory tab writes it directly, one transaction per action. It refuses any request whose `Host` isn't a loopback name with its port, so a forward that rewrites `Host` doesn't work, but an SSH forward does. A restart makes new secrets, so reopen the new address it prints. Anyone with an account on the machine can reach the port, so don't run it on a shared host. [The dashboard](dashboard.md) says what each tab shows and which actions it takes, and [the design](design/dashboard.md) says what comes next.

## submit

`-repo` takes a name from `ak repo list` as well as a path, and a registered repo's base and enforced delivery apply ([repos](repos.md)).

`-kind report` asks a question instead of asking for a change. `-pr N` (or the PR's URL) makes the report about a PR on the repo's origin: the lane starts at the PR's head, and the kernel writes the PR's `gh pr view` JSON, diff and review comments into the run dir's `pr/` for the worker. A submit whose task or title looks like it holds a token or private key is refused. `-deliver` picks what happens to a dev lane's branch: `pr` (the default) pushes it and opens a PR, `push` pushes it and opens nothing, `local` pushes nothing and leaves the branch in your repo, and `no-mistakes` hands it to the repo's no-mistakes gate. `ak show` says where a local branch is and prints the `git merge` that lands it.

`-follow on|off` says whether the kernel follows a `pr` lane's PR until it merges, sending review comments, red CI and conflicts back to the worker ([following a PR](internals.md#following-a-pr)). Without it the repo's setting applies, and that defaults to on.

`-check CMD` (repeatable) sets the lane's own checks, `-no-checks` runs none, and `-review` or `-no-review` overrides the repo's review setting.

`-harness agy` runs the lane's worker in Google Antigravity's `agy` instead of Claude Code, and `-harness copilot` runs it in GitHub Copilot CLI. The supervisor must have found that binary when it started (`AK_AGY`, `AK_COPILOT`), or the submit is refused. `-review-harness`, `-review-model` and `-review-effort` pick the reviewer's, which otherwise follows [configuration](configuration.md#harness-and-model-selection).

`-workspace NAME` puts the lane in a [workspace](workspaces.md#which-workspace-a-lane-is-in) other than its repo's, and `-workspace default` in `default`.

## checks and lane-checks

`ak checks` shows a repo's settings, with what detection finds right now, and changes them with `-set CMD` (repeatable), `-off`, `-auto` (back to detection), `-timeout MIN`, `-review on|off`, `-follow on|off` (whether the repo's new PR lanes are followed) `-follow-rounds N` (fix rounds per PR, default 5), `-pr-review on|off` (whether the kernel starts a factory-reviewer review lane on each new head of a followed PR, default on), `-diff-limit N` (changed lines before a delivery waits for you, default 1000), `-diff-exclude GLOB` (repeatable, `default` restores the lockfile globs, `''` alone counts every path), `-docs-path GLOB` and `-test-check CMD` (paths that hold only docs, and the checks a docs-only lane skips), `-pr-replies auto|ask|off` and `-reply-age SECONDS` (review-thread replies, see [following a PR](internals.md#following-a-pr)), `-review-harness`, `-review-model` and `-review-effort` (the repo's reviewer defaults), and `-memory-budget N` and `-memory-unreviewed-budget N` (the bytes of the repo's confirmed and unreviewed [memory](memory.md) notes, 0 for the default). `ak lane-checks <lane>` takes `-set`, `-off`, `-auto`, `-review on|off|repo`, the same three reviewer flags and `-wait` (how long to wait for the result, default 1m).

With `-pr-replies ask`, `ak approve-replies LANE REPLY_ID...` posts the queued replies you approve, using the IDs `ak show` lists.

## worker complete

Inside a worker, `ak worker complete -summary TEXT -pr-title TEXT -pr-body TEXT` reports a committed change for an initial `pr` delivery. `summary` is a status note to the kernel, not the PR description. The two PR fields become the title and description reviewers read, with no footer or internal agent information. Write prose about what changed and why, then "Testing Done" with the exact commands run, following the write-like-me skill or `$WRITE_LIKE_ME_RULES` (default `~/write-like-me.md`), which every dev, report and review brief asks workers to use for all their prose. Missing PR text never falls back to the summary or task.

A code follow-up may supply both PR flags to edit the description after the push, or neither to leave it alone. If a check or review rejects that completion, a retry without the flags retains any pending PR text until delivery succeeds or `-no-change` ends the round. Other deliveries, report lanes and `-no-change` refuse the PR flags. Empty text and writing-rule failures return to the worker through verification.

When the repo has a supported PR template, the worker receives its text and keeps its headings and order while filling the sections and removing HTML comments. Required heading lines keep the template's punctuation. The description check names missing or reordered `## ` headings and rejects leftover or unclosed comments outside inline code and fenced blocks. An unreadable template produces a logged warning and skips only the template check, without spending the worker's retry budget. See [the worker protocol](internals.md#the-worker-protocol) for discovery order and the gate.

## repo

`ak repo add` takes `-path DIR` (your checkout) or `-origin URL` (a clone the kernel makes), plus `-name`, `-delivery`, `-base`, `-account` (a gh login the kernel pushes and opens PRs as, for a repo gh's active account can't reach; `none` clears it), and `-harness`, `-model` and `-effort` (the repo's worker defaults; an empty value clears one). `ak repo remove NAME` deletes a kernel clone but never your checkout, and is refused while a lane of the repo isn't closed. `-workspace NAME` homes the repo in a workspace, and with `-origin` clones it into that workspace's first dir. See [repos](repos.md) and [workspaces](workspaces.md).

## todo

`ak todo add [-repo DIR|KEY] [-blocker LANE|PR_URL|TEXT] TEXT...` saves captain work without starting a lane. Put flags before the text. `ak todo ls [-repo DIR|KEY] [-all]` lists open todos, oldest first; `-all` includes completed work. `ak todo done ID` marks one done and preserves its first completion time.

A todo is ready with no blocker, when its blocker lane's PR merged (even if cleanup was refused), when a non-PR lane was cleaned up after successful delivery, or when a stored forge read says its blocker PR URL merged. Discarded lanes, failed or cancelled lanes that were cleaned up, and PR lanes closed without a merge show as `ended without landing`, not ready. Unknown blockers and free text stay waiting. Reads don't poll PRs or launch work. PR URLs accept a trailing slash, and `owner/repo#N` is normalized to a GitHub PR URL. Verified repo and PR renames carry todos along.

## attention and catchup

`ak bearings [-json] [-repo R] [-since D] [-workspace W]` is the whole current state: Your call, Recently landed, Underway, Next. `-repo` accepts a registered name, stored checkout path or repo key. `-since` changes only the landed window (default 24h), using the same time formats as catchup. `-workspace` keeps only one workspace's lanes, as below. Bearings moves no mark, starts no supervisor and never calls the forge. It reports cached read ages, queued blockers and kernel warnings. See [bearings](usage.md#bearings-snapshot).

`ak attention` lists what needs you now. `ak attention -wait` blocks until something new does, or until `-timeout` (default 10m). Each answer ends with a cursor and the command that waits for anything newer. Pass the cursor as `-since` next time to hear only about newer items. `-json` prints the cursor and the items. `-wait` exits 0 with new items, 124 when the timeout passed with nothing new (start it again), 1 on an error such as no running supervisor, and 2 on a bad flag. `-captain` keeps the captain's MCP tool names in the `next:` lines and in the command it ends with. `-detail` gives each item's full `next:` text and every harness setting, where the default gives a standard step in one line. `-workspace W` lists and waits on only workspace W's lanes and items with no lane, and the command it ends with keeps it ([workspaces](workspaces.md#what-a-bound-session-sees)). A captain runs it in the background ([watching without blocking](attention.md#what-needs-you)).

`ak catchup -since 3h` looks back from a time you name, `-keep-mark` leaves your mark where it was, `-workspace W` covers only workspace W's lanes and keeps a mark of its own for it, and `-json` prints the brief as JSON, with `worker_words` set on items whose text may hold a worker's or reviewer's own words, as in `ak attention -json`. Open captain todos appear regardless of that lookback; only ready ones need action now. `ak mode` with no mode prints the current one. `ak board` with no setting prints whether the [board](internals.md#the-board) is on, its target, and what the supervisor last found keeping it. `-target tmux` or `-target herdr` goes with `on`. Without one, `on` takes `AK_BOARD_TARGET`, else the target last set, else tmux.

`ak mode` sets every workspace's mode, and `-workspace W` sets or reports only W's (see [Away and quiet](attention.md#away-and-quiet)). `ak mode away -note TEXT` stores your whole mandate verbatim. `-expected-return RFC3339` adds an optional return time, not a timer. New words replace the mandate and archive the old words. `-preset merge-approved` or `-preset decide` adds a [named mandate](attention.md#away-presets), and `-preset none` drops it. Your own `answer`, `retry`, `steer`, `redrive` and `cleanup` commands still work while away, even without mandate words, and aren't logged as assistant actions. To attribute an assistant action made through the CLI, optionally pass `-mandate TEXT` before the lane or event argument, quoting the sentence covering it. `ak away-action -mandate TEXT -action TEXT` records an action taken outside the kernel and its actual outcome. Under `decide`, `-question TEXT -reason TEXT` records it as a judgement call. Both check the mandate of default, or of the lane's workspace for a lane command, so pass `-workspace W` to quote workspace W's mandate for an away action or a redrive of an event with no lane. It changes no approval rules. Coming back, or catching up over that away window, lists actions with quotes, what waits for you and why, then all mandate versions.

## metrics

`ak metrics [-since T] [-by F] [-json]` reports how the kernel did over a window, from ak.db alone. It opens the database read-only, moves no mark and never calls the forge. `-since` takes the catchup forms and defaults to 7d. `-by` groups by `pack`, `harness`, `model` or `effort`, and a lane with that field empty goes in `(unset)`. For model and effort, a lane's latest run with one set wins, and a lane with none falls back to its own field. The captain tool `metrics` takes the same `since`, `by` and `json` and returns the same text.

- Velocity: p50 and p90 minutes from a lane's creation to its PR opening (its first follow) and to the merge, for PRs that opened or merged in the window, and follow-up rounds per merged PR. An adopted PR is left out, since its lane was made after the PR already existed.
- Time in state: total time in each live state inside the window, from the audit trail's `after` and `at`, and the p50 of the visits that ended in the window.
- Stale now: lanes that have sat in one live state for over 24h, and followed PRs whose last good forge read is over 24h old. These are as of now, whatever the window.
- Reliability: lanes that failed, by the audit action that failed them, captain retries, runs the kernel found lost, and events that went dead.
- Flaky checks: a kernel check run that failed and later passed on the same head with the same commands. Nothing reruns a check to tell, so it's a proxy.
- Concurrent runs: the peak and the average number of runs going at once.

A run with `started_at` 0 can't be placed in time, so it's left out of concurrency. A data quality line counts them across the whole database, whatever the window or grouping. It has no cost or token numbers yet.

## cleanup

The kernel runs this cleanup itself when a PR it follows merges, and again `AK_UNMERGED_CLEANUP_DAYS` (default 7) days after one closes without merging ([housekeeping](configuration.md#housekeeping)). It leaves the lane with the reason if it refuses. `ak cleanup` passes only on a clean tree. For `pr` and `push` lanes it fetches origin and passes when the branch's head is reachable from an origin branch, or is in a merged PR's head, or its content is already in origin's base branch. Right after delivery the pushed branch is on origin, so a delivered lane passes at once. Cleanup checks only the branch's head and the worktree, not reflogs. A commit held only by a reflog, such as one made on a detached HEAD that was then checked away from, or one dropped by a `reset --hard` on the lane branch, isn't checked and is lost when the worktree and branch go. A `local` lane passes only once its work is in the base branch, locally or on origin, by ancestry or content. The content check needs git 2.38, and git 2.45 in a repo with submodules or a history with more than one merge base; on an older git cleanup says it can't tell. The ancestry and content checks against the base branch ignore replace refs and grafts. In a partial clone it also can't tell when it needs objects that aren't local. A report lane skips the landed check and accepts a detached HEAD or any branch, since a reviewer may check out the head it reviews. It is refused if the worker left changes in its worktree, a git operation or bisect in progress, or commits on HEAD or the lane's branch that no ref outliving the worktree holds. The refusal names where those commits are. The lane's own branch, symbolic refs and the worktree's own refs (`refs/worktree/`, `refs/bisect/`) don't count, since removal takes them or they can point at the lane's branch, and replace refs and grafts are ignored. The commit the worktree started from counts as held when the repo has the object, with or without a ref, since a fetched PR head often has none. When HEAD was on another branch, the reply names it as kept. If the worktree is already gone, cleanup closes the lane and keeps the branch. Cleanup is also refused while the worktree has a submodule, checked out or left behind by a deinit: git won't remove one without force, and the kernel doesn't look inside it for work, so the user checks it and discards the lane. The same goes for a git repo inside an ignored directory, such as a dependency cloned there, since neither the clean-tree check nor git looks inside one. A locked worktree is refused until `git worktree unlock` is run on it. Discard removes the worktree whatever its state, lock and read-only directories included. When git still won't remove it and its `.git` looks live, or files in it can't be deleted, discard refuses at once and names the directory to remove by hand.

`cancel` stops the worker and keeps the worktree and branch, if the lane had got that far. A branch or PR a delivery already pushed or opened stays on the forge, and the reply says which.
