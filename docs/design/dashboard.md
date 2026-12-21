# A local dashboard: `ak dash`

**Status:** Proposed
**Author:** vsowrirajan

## What and why

`ak dash` is a web page that the `ak` binary serves on localhost. It shows the whole fleet at once and lets you act on it. Chat stays the main interface, but it's slow for a fleet view. With 20 live lanes you end up asking `list_lanes`, then `show_lane` for each odd one, then `needs_attention` and `recent_events`, and the model relays every answer as text. Nothing shows a lane's history as a timeline, which PRs are red, or which pushes are still in flight.

VISION.md already asks for this: "a second place to see the same state and act on it, answering questions and discarding lanes included" (`VISION.md:62`). The architecture table lists it as planned (`docs/architecture.md:126`).

We picked server-rendered Go templates with a small script that swaps in HTML fragments, htmx style. `html/template` escapes by context, so worker text is safe by default. There's no build step, and the view model is the same Go code that answers chat.

**Alternatives.** An SPA would need node in CI (or a checked-in bundle nobody reviews), a JSON API to version next to MCP and the CLI, and client-side escaping where one `innerHTML` on worker text breaks the rules. A TUI fits SSH but adds a dependency, renders links and long quotes badly, overlaps `ak status` and the board, and makes forms awkward. Since the view model has no HTML in it, a TUI can still render it later. We also chose not to vendor htmx: it's another file to audit and needs CSP exceptions.

## Requirements

- **One writer.** The dashboard never writes lane state. Reads go through a read-only connection. An action is an event, built with the same checks `supervisor.Send` runs for the CLI (`internal/supervisor/captain.go:435`), and the supervisor applies or rejects it.
- **Localhost only.** It binds to a loopback address and refuses any other. Each start makes a fresh single-use token.
- **Worker text is data.** Anything a worker, reviewer, forge or repo wrote is escaped, quoted and labelled, never rendered as HTML or markdown (`VISION.md:43-49`). Advice and `next:` lines use kernel words only.
- **Nothing hosted.** No fonts, scripts or images from the network.
- **One static binary.** Templates, CSS and JS are embedded with `go:embed`. CI builds no node project, and `CGO_ENABLED=0` still works.
- **Works with no supervisor.** It shows the last committed state, says no supervisor runs, and queues actions the way the CLI does. It never starts a supervisor. (`ak dash -supervise` could do that later through `captain.Starter.Ensure`.)
- **Never slows the tick.** The tick is single-threaded (`docs/known-gaps.md:53`). The dashboard runs in its own process, never takes a write lock to read, never holds a read transaction while rendering, and adds at most one event row per action.
- **The boundary is visible.** Every page says the kernel never merges, closes PRs or deletes remote branches. No button does any of those.
- **An action means what you saw.** An answer applies only to the question the page showed, and any action applies only if the lane hasn't moved since the page rendered.
- **Apps add panels.** Kernel panels know nothing about PRs. The factory and future apps (the feeds) add their own.

## How it works

`ak dash [-addr 127.0.0.1:0] [-open]` is its own process. It never takes the leader lock, never probes the flock and never ticks. It holds a read-only handle for pages and opens a write handle (`store.Open`, as the CLI does) only on the first action. Until you act, it makes no change to the database's contents.

### Opening the database

`store.OpenReadOnly(path)` opens `file:<path>?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(2000)`. It applies no schema and adds no columns. On a WAL database SQLite still creates `ak.db-wal` and `ak.db-shm` beside it if they're missing, the same pair the supervisor makes. Three cases get a clear message instead of a raw SQLite error:

- **No `ak.db` yet** (error 14 on a fresh install). The page says there are no lanes yet and retries every 2 seconds.
- **A directory it can't write** (error 1544, `SQLITE_READONLY_DIRECTORY`). The page says SQLite needs to create the two files and to run `ak dash` as the home's owner.
- **Another schema generation.** `user_version` is fixed at 1 and new tables arrive through `CREATE ... IF NOT EXISTS`, so checking `added` columns isn't enough. `store.Open` stamps a `store.SchemaGen` constant into `meta` as `schema_gen`. A test hashes `schema.sql` and the `added` list (`internal/store/store.go:193`) and fails if the hash changes without a bump. An older stamp says to run `ak status` once to upgrade, and a newer one says to use the newer `ak`. Either way the page shows nothing else.

### The snapshot

Every page comes from one snapshot, collected in one short read transaction that closes before rendering. Panels agree with each other, and no WAL snapshot is held while HTML is written.

`supervisor.Status` reads every lane ever and runs about six queries per lane (`internal/supervisor/status.go:92`). Nothing prunes lanes or events, so 3,000 old lanes means tens of thousands of reads per refresh. So we add `supervisor.StatusOf(q, now, busyStale, Scope)` on top of `ReadStatus`. It loads every lane that isn't `closed`, every closed lane that can still raise attention, and the newest 50 other closed ones. A closed lane can still raise attention when the poller keeps reading its PR (`forge_prs.finished = 0`, the set `store.ForgeDue` covers at `internal/store/forge.go:74-80`) or when it has a dead event. `forgeItems` skips any lane missing from the views (`internal/supervisor/forge.go:564`), so without that rule an old lane's red CI or new review would show in chat but not on the page. It batches decisions, messages, dead events, runs and last moves into one `lane_id IN (...)` query each. `Status` becomes `StatusOf` with everything in scope, so chat doesn't change. The snapshot calls it once and passes the views to the existing `AttentionFrom` (`internal/supervisor/attention.go:207`). Older closed lanes page by `updated_at`, and a lane's timeline pages by 100 rows, outside the live snapshot.

The timeline needs `events_lane ON events(lane_id, id)`. The supervisor builds it once in `supervisor.Open` (`internal/supervisor/supervisor.go:235`), not in `schema.sql`, since every `store.Open` (hooks included) runs that file in an IMMEDIATE transaction. The dashboard never builds it, and the timeline just scans until it exists.

### Live updates

The dashboard checks `PRAGMA data_version` on one dedicated connection once a second. When it moves, it collects one snapshot and tells every open page. A supervisor can die without committing anything, so every 2 seconds it also calls `captain.Leader(home)`, which reads the lock's owner record and checks the pid and start time without probing the flock (`internal/captain/leader.go:23-31`). Pages listen on `/stream`, read with `fetch` so it carries the same credential, and refetch only their fragments. Idle cost is one pragma read a second and one owner-record read every 2 seconds. Times that depend on now, like a run's age, idle time and a wait's countdown, don't wait for a commit. The page renders each one from its stored timestamp (`started_at`, `last_activity_at`, `wait_until`) and `dash.js` updates it every second in the browser, so the numbers keep moving between snapshots.

## Panels

**Header.** Whether a supervisor runs (from the leader poll) and your presence mode from the `presence` row, read-only.

**Workers.** One row per live run: agent (`runs.adapter`), repo, lane, age, phase, busy state, the activity line `Status` already derives, and "last hook". `runs.last_hook_at` is when the last hook event was created, not a tick, so it reads "none yet" at 0. With no supervisor, the heading says these rows are what the last supervisor recorded.

**Who owes the next move.** A column on workers and lanes. `dash.Owes(view, items, leaderUp)` takes the lane's attention items too, since `merge_ready` comes from verdicts and PR reads, not the lane row. The first match wins:

| # | Lane | Owes |
|---|---|---|
| 1 | has a dead event | you: fix the cause, then redrive |
| 2 | has an open question, or is parked blocked, stale, paused or on its PR | you |
| 3 | has a `merge_ready` item | you: merge it on the forge |
| 4 | running, busy | the worker |
| 5 | running, in a declared wait | the worker, until `wait_until` |
| 6 | running, idle, nudges left | the kernel: it will nudge |
| 7 | running, idle, no nudges left | the kernel: it will park it as stale |
| 8 | queued | the kernel: launch, or backoff with its `RelaunchWait` |
| 9 | verifying | the kernel: checks, review or judge |
| 10 | following | the forge: reviewers and CI |
| 11 | done, a report or `no_change` | you: read the report |
| 12 | done, delivered | you: review it, then clean up |
| 13 | failed | you: retry or discard |
| 14 | cancelled | you: retry, discard or leave it |
| 15 | closed | nobody |

With no supervisor, rows 1 to 3 and 11 to 14 read "you, then the kernel once a supervisor runs", and rows 4 to 10 read "nobody until a supervisor runs". Rows 3 and 10 never meet: a followed lane gets no `merge_ready` item (`docs/known-gaps.md:46`).

**Attention inbox.** Items from `AttentionFrom`, grouped as questions, blocked, ready (`review`, `merge_ready`), reports, failures, dead events and the rest. Each shows the kernel's `next:` text and its buttons. A question shows its options as buttons, the worker's recommendation quoted, and any judge draft labelled as the judge's.

**Lanes and the lane page.** A filterable table (state, repo, agent) with done and closed lanes folded. A lane's page has its header (state, repo, branch, delivery, PR, worktree) and one timeline, newest first: events, runs and how each ended, relaunches and nudges, questions and answers, messages and whether they were read, checks, review rounds and findings, PR follow rounds and replies, judge verdicts, side findings and effects. Each row names its actor from `audit.actor`. Review and judge lanes nest under their lane. The page ends with the attach command from `ak show`.

**Failures.** Failed lanes with `outcome_reason`, and every dead event with its attempts, error and a redrive button.

**Outbox.** Effect rows and dead events stay in separate tables, because nothing links them. `app.RunEffect` never writes `failed`. A failed call leaves the row at `intent` (`internal/app/effect.go:33`), and the row stores no event id. So an old `intent` reads "not finished for N minutes", never "failed". Notifications read "attention recorded, delivery unknown", because `noteAttention` records every item even with no notify command or a held item, and the notifier can drop one when its queue is full (`internal/supervisor/notify.go:44`).

**PR health** (a factory panel). Head SHA and whether it's the head the kernel pushed, CI (runs, checks, required checks, or "required checks unknown"), the latest review per reviewer, conflicts, follow rounds against the limit, and when the PR was last read, with failures. All of it comes from `forge_prs.status`, which holds a `devlane.PRStatus`. The dashboard makes no `gh` call. A read older than the poll interval shows its age.

Once gated merging ([#205](https://github.com/venkata91/agent-kernel/issues/205)) lands, PR health shows each gate and whether it held, still with no merge button.

**Cost.** Claude Code runs only, from their transcripts. At launch the adapter records the transcript path in a new `runs.transcript` column, since it depends on the run's `CLAUDE_CONFIG_DIR` and the worktree. A resumed run reuses the earlier session (`internal/supervisor/runs.go:741`), so lane totals count each distinct transcript once, and a run's share is the entries between its `started_at` and `ended_at`. The worker can write its transcript, so counts read "reported by the agent's transcript" and dollars always say "estimate" (`VISION.md:41`). It reads at most 64 MiB per file, off the request path, cached by size and mtime, and marks a longer file partial. Older runs, Copilot and agy show "not measured".

**Session groups.** Borrowed from Paloma: related lanes side by side, with state, owes, PR health, cost and a shared inbox. For now a group is a lane plus its review (`review_of`) and judge (`judge_of`) lanes. There's no bulk action, since "discard all" is the kind of destructive shortcut the vision warns against.

## Acting

Actions need the page script. With scripts off the page is read-only, and buttons say actions need JavaScript.

Each action is a guarded event. `Command` gets two fields:

```go
// Decision is the open question the user answered.
Decision int64 `json:"decision,omitempty"`
// AtMove is store.LastMove for the lane when the page rendered.
AtMove int64 `json:"at_move,omitempty"`
```

Today any open question takes an answer and `CloseDecisions` closes them all (`internal/supervisor/captain.go:638-651`), so a stale page could answer a newer question. The supervisor now rejects an answer whose `Decision` isn't the lane's open question ("lane L's question N is no longer open, and it now asks M"), and any command whose `AtMove` isn't the lane's last move ("lane L moved since you looked"). The dashboard sends these with source `dash`. A supervisor without this change rejects that source as unknown (`internal/supervisor/supervisor.go:690`), even for an event queued while none ran. A new supervisor writes `dash_guards` = `"<epoch>:1"` to `meta` at start, as it does for its list of agents. If the live leader hasn't, every button is disabled with a note to restart it with this `ak`.

`Send`'s checks (empty text, text that looks like a secret) move into `supervisor.CheckCommand`, so the CLI and the dashboard share one copy. The dedup key is `dash:<kind>:<lane>:<nonce>`. `dash.js` makes one nonce per submitted action, disables the button before it sends, and reuses the same nonce if it retries. So a double click or a retry hits the `events.dedup_key` unique index and makes one event. That matters most for Steer, which saves a message without moving the lane, so `AtMove` alone wouldn't stop a second copy. A POST answers `303` to `/events/<id>`, so refresh and back never resend. The lane then shows a pending row and keeps its buttons disabled until the verdict arrives on the stream. With no supervisor, the row says the event is queued and runs when one starts.

**Which buttons show.** Each button is one captain command the supervisor accepts (`answer`, `steer`, `pause`, `resume`, `cancel`, `retry`, `discard`, `redrive`, `follow`), mapped by hand to the `lane.Table` rules it fires (`internal/lane/lane.go:131`). A button shows in a state only when its rule there has actor `Captain`. Not every captain rule is a command. `review_continue` and `review_abort` (`lane.go:162-163`) are what answering a review-limit question does through `answerReviewLimit` (`internal/supervisor/captain.go:608-609`), so they stay choices under Answer, never buttons of their own. On top of that, review and judge lanes get none (the supervisor rejects them), Answer needs an open question and carries its id, and Follow and Stop following on a parked lane need it parked on its PR. Steer shows on any lane that isn't done or closed, and Redrive on each dead event. Cleanup isn't offered, since its landed check can block the tick for minutes, and neither is `follow_up`.

**Discard** asks you to type the lane id and says exactly what goes: "This deletes the local branch `ak/<lane>` and the worktree `<path>`. Commits on that branch that were never pushed are lost. A pushed branch or open PR stays on the forge." That's what `Release` with force does, down to `git branch -D` (`internal/devlane/git.go:519`).

## Security

A cookie can't be scoped to a port (RFC 6265 section 8.5), and `SameSite` treats every port on `127.0.0.1` as one site. So any local server your browser talks to gets the dashboard's cookie. We keep three separate secrets because of that.

- **Start token.** 32 random bytes, good for one exchange within 2 minutes. `ak dash` prints `http://127.0.0.1:<port>/login?t=<token>`. `-open` writes a 0600 page under `$AK_HOME/dash/` that redirects to that URL and opens the file, so the token never shows in argv. The server deletes the file after the exchange or after 2 minutes.
- **Read cookie.** `/login` sets `ak_dash_<port>` (`HttpOnly`, `SameSite=Strict`). The port in the name keeps two dashboards from signing each other out. It allows GETs only.
- **Action secret.** The login page puts it in a `<meta>` tag that `dash.js` copies to `localStorage`, which is scoped by origin, port included. Every POST sends it in an `X-Ak-Dash` header. It's never in a cookie or in any later page, so a server that got the cookie can read pages but can't act.
- **Host and Origin.** Every request needs a loopback `Host` with the right port, which stops DNS rebinding. Every POST needs a matching `Origin`. These checks and the header secret are the real CSRF defense.
- **Headers.** A CSP of `'self'` for scripts, styles and images, with `frame-ancestors 'none'` and `form-action 'self'`, plus `nosniff`, `no-referrer`, and `no-store` on login. There's no inline script or style.
- **Untrusted text.** Other people's words are `panel.Untrusted`, following the `worker_words` rule from `ak attention -json` (`docs/attention.md:42`). Only `quote` renders them, inside a labelled `<blockquote class="untrusted">` with `pre-wrap`. Links in quoted text aren't clickable. The only links are PR URLs the kernel stored, and only when they parse as `https://`. Run tokens and dashboard secrets never appear.

A restart makes new secrets, and old tabs say to use the new URL. On a shared host, other users can reach the port, and the page says not to run it there.

## Kernel and app panels

Kernel panels live in `internal/dash`: the supervisor header, workers and owes, inbox, lanes and timelines, failures, outbox and notifications, groups and cost. The factory adds PR health, checks and review, follow rounds, judge verdicts and side findings, and a read-only repo settings panel. A feed app could add a "today's feed" panel without touching `internal/dash`.

Apps use a small leaf package, `internal/dash/panel`, so the factory can import it while `internal/dash` imports the supervisor without a cycle:

```go
type Panel struct {
	ID       string // e.g. "factory.pr"
	Title    string
	Scope    Scope  // Home, Lane or Group
	Data     func(ctx context.Context, q store.Q, laneIDs []string) (any, error)
	Template string   // html/template, parsed with the kernel's funcs
	Kinds    []string // lane kinds for a Lane panel, empty for all
}

// Untrusted is text the kernel didn't write. Only quote renders it.
// String returns "[untrusted text not quoted]", which the tests look for.
type Untrusted struct{ text, who string }

func Words(who, text string) Untrusted

type Panels interface{ Panels() []Panel }
```

A panel returns data and a template, and the kernel renders it, so an app can't skip escaping. `Data` gets the read handle, which is read-only because of `mode=ro`. `store.Q` has `Exec` and `query_only` can be turned off on the same connection, so neither of those enforces it. A panel can only offer kernel command buttons, through the guarded path. App actions of their own wait for `CaptainExtension` (kernel/app split phase 2). Factory panels register the same way any app's do, through `Manifest.Panels` in the [app platform](app-platform.md) design (proposed). The dashboard reads each registered app's manifest and never calls its hooks.

## Phases

| Phase | Work | Files | Days |
|---|---|---|---|
| 1 | Read-only open, `SchemaGen`, `StatusOf`, the `events_lane` index, the snapshot, `Owes` | `internal/store/readonly.go`, `internal/store/store.go`, `internal/supervisor/status.go`, `internal/supervisor/supervisor.go`, `internal/dash/snapshot.go`, `internal/dash/owes.go`, `internal/dash/timeline.go`, with tests | 4 |
| 2 | Read-only server: login, cookie, Host and Origin checks, headers, templates, `dash.js` and CSS, `/stream` with the leader poll, kernel panels, the banner | `internal/dash/server.go`, `auth.go`, `live.go`, `leader.go`, `embed.go`, `templates/*.html`, `assets/dash.js`, `assets/dash.css`, `cmd/ak/dash.go`, `cmd/ak/main.go`, with tests | 5 |
| 3 | Guarded actions: `Decision`, `AtMove`, the `dash` source, `dash_guards`, `CheckCommand`, buttons from `lane.Table`, POST-redirect-GET, pending rows, the discard step | `internal/supervisor/captain.go`, `internal/supervisor/supervisor.go`, `internal/store/store.go`, `internal/dash/actions.go`, `internal/dash/buttons.go`, `templates/actions.html`, `cmd/ak/dash_test.go`, with tests | 4 |
| 4 | App panels and groups: the `panel` package, factory panels, the group view | `internal/dash/panel/panel.go`, `internal/dash/funcs.go`, `internal/apps/factory` (its `Manifest.Panels`, after split phase 3 moves the factory there), `internal/dash/group.go`, `templates/group.html`, with tests | 3 |
| 5 | Cost: `runs.transcript`, the reader, the price table | `internal/store/store.go`, `internal/store/records.go`, `internal/adapter/adapter.go`, `internal/adapter/claude/claude.go`, `internal/supervisor/runs.go`, `internal/dash/cost.go`, `docs/cost.md`, with tests | 3 |
| 6 | User docs | `docs/dashboard.md`, `docs/cli.md`, `docs/architecture.md`, `docs/known-gaps.md`, `README.md` | 1 |

About 20 days. Phases 1 to 3 stand alone. Phase 4 needs `Manifest` from app platform phase A1.

## Tests

- **Opening.** Writes fail through the read handle, even after `PRAGMA query_only = 0`, and a dump of every table is unchanged. A database with no `-wal` or `-shm` opens and the files appear. A read-only directory, a missing `ak.db`, and older or newer `schema_gen` each get their message without changing `schema_version`. The `SchemaGen` hash test.
- **Snapshot.** With everything in scope, `StatusOf` plus `AttentionFrom` match `Status` and `Attention` item for item. With 5,000 closed lanes and 10 live ones, a counting `store.Q` shows the query count doesn't grow with history. A closed lane older than the newest 50 whose PR is still read, with a failing check, still shows its item in the inbox, the same as `Attention` gives chat. One read transaction, and none open when rendering starts.
- **Owes.** Each row, with and without a supervisor. Two done lanes that differ only in a green verdict. A following lane never owes "merge it".
- **Liveness.** SIGKILL an idle supervisor with no lanes, and the header says not running within two leader polls. A `last_hook_at` of 0 reads "none yet". With no commits for a minute, a run's age and idle time still advance in the page.
- **Security.** No credential, a wrong, reused, expired or old token, a wrong `Host`, a foreign or missing `Origin`, and a cookie without the header all get 403 and insert nothing. Two dashboards on two ports with one cookie jar don't sign each other out, and a third server that got both cookies can read but not act. `-open` puts no token in argv, and its 0600 file is gone after login. A non-loopback `-addr` is refused.
- **Escaping.** Hostile worker text, findings, `last_error`, review bodies and titles (`<script>`, `onerror`, `javascript:`, markdown, ANSI) render escaped inside `blockquote.untrusted`, and no page shows the placeholder. A lint fails any template using `template.HTML` or `safeHTML`.
- **Actions.** Answering question A after chat answered it and the worker asked B is rejected, and B stays open. A pause on a lane that parked meanwhile is rejected. An old leader disables buttons, and an old supervisor rejects source `dash`. Payloads match what `Send` builds, plus the two guards, and the same refusals apply. The 303 refetch inserts nothing. Buttons stay disabled while pending. Two quick clicks and a retry with the same nonce make one event, and the button is disabled before the first request leaves. Every rendered button is a supported command whose rule in `lane.Table` has actor `Captain`, or is Steer or Redrive, and no `review_continue` or `review_abort` button renders. Review and judge lanes get none. The discard step names the branch and worktree. An end-to-end test in `cmd/ak` answers a question and sees the lane requeue and run. The banner says "remote branches", and no form posts anything but kernel commands.
- **The tick.** No wall-clock gates. A wrapping driver fails on any write or `BEGIN IMMEDIATE` through the read handle. Render asserts no open read transaction. With three clients connected, a writer's `wal_checkpoint(PASSIVE)` checkpoints every frame. `BenchmarkTickWithDash` reports tick time but doesn't gate.
- **Panels and cost.** An `echo` panel renders on every scope with no factory code. An unquoted `Untrusted` shows the placeholder and fails. Tokens match a recorded transcript, two incarnations sharing one transcript count once, and a file past 64 MiB is read to the cap and marked partial.

## Out of scope

Remote access, more than one user, a phone channel, and editing repo settings, memory notes or presence mode. All three write to `ak.db` directly from the captain today (`docs/cli.md:39`), outside the event path. A `lanes.goal` key for groups waits for a second app that needs it.

## Risks

- **Changing `Status` touches chat.** `Status` keeps its output, and the snapshot test checks it item for item.
- **WAL is subtle in read-only mode.** Clear messages for each failure, one short transaction per snapshot, and the tests above.
- **Any local server the browser visits gets the read cookie** and can read the dashboard's pages. It can't act without the header secret.
- **Stale pages.** The decision id and last move travel with every action, and the supervisor checks them when it applies the event.
- **Scope creep.** Actions stay limited to captain commands that already exist.

## Open questions

- Should the supervisor record each notification's outcome, and the event id and failure on an effect row? Then the outbox could say "delivered" or "failed".
- Should `ak status` render from the same snapshot as the page?
- Should presence and memory move onto the event path so the dashboard can offer them?
- When a second app arrives, does a goal key belong in the kernel or in each app?
