# A local dashboard: `ak dash`

**Status:** Proposed
**Author:** vsowrirajan

## What and why

`ak dash` is a web page that the `ak` binary serves on localhost. Its home page answers one question: what's waiting on me right now? Every pending decision shows as a card with its options, a recommendation that names who made it, a box to type your own answer, and two bars, confidence and risk. The tabs are Decisions (home), Lanes, Memory and Admin (P1). The Decisions and Memory tabs follow an approved mock, which we'll polish during the build. It has to work on a phone-sized screen.

Chat stays the main interface, but it's slow for this. With 20 live lanes you ask `list_lanes`, `show_lane` and `needs_attention`, and decisions end up scattered across the model's replies with nothing saying how much is at stake. VISION.md already asks for the page: "a second place to see the same state and act on it, answering questions and discarding lanes included" (`VISION.md:62`). The architecture table lists it as planned (`docs/architecture.md:126`).

We picked server-rendered Go templates with a small script that swaps in HTML fragments, htmx style. `html/template` escapes by context, so worker text is safe by default. There's no build step, and the view model is the same Go code that answers chat. An SPA would need node in CI (or a checked-in bundle nobody reviews), a JSON API next to MCP and the CLI, and client-side escaping where one `innerHTML` on worker text breaks the rules. A TUI renders links and long quotes badly and can't run on a phone. Since the view model has no HTML in it, a TUI can still render it later. We don't vendor htmx either: it's another file to audit and needs CSP exceptions.

## Requirements

- **The kernel's writer stays the writer.** Lane actions are events, built with the same checks `supervisor.Send` runs for the CLI (`internal/supervisor/captain.go:435`), and the supervisor applies or rejects them. Memory edits call the same `internal/memory` functions as `ak memory`, which writes notes directly today (`docs/cli.md:39`). Reads go through a read-only connection.
- **Localhost only.** It binds to a loopback address and refuses any other. Each start makes a fresh single-use token.
- **Worker text is data.** Anything a worker, reviewer, forge or repo wrote is escaped, quoted and labelled, never rendered as HTML or markdown (`VISION.md:43-49`). Advice, `next:` lines, risk reasons and confidence reasons use kernel words only.
- **No model call to fill the page.** Risk comes from a rule table, confidence from evidence the kernel already holds. A model runs only where rules run out, and a bar is never that place.
- **Nothing hosted, one static binary.** No fonts, scripts or images from the network. Templates, CSS and JS are embedded with `go:embed`. CI builds no node project, and `CGO_ENABLED=0` still works.
- **Small screens first.** Mobile-first CSS, one column of cards on a narrow screen, tap targets at least 44 px, and no control that only shows on hover.
- **Works with no supervisor.** It shows the last committed state, says no supervisor runs, and queues lane actions the way the CLI does. It never starts one.
- **Never slows the tick.** The tick is single-threaded (`docs/known-gaps.md:53`). The dashboard runs in its own process, never takes a write lock to read, never holds a read transaction while rendering, and adds at most one event row per lane action.
- **The boundary is visible.** Every page says the kernel never merges, closes PRs or deletes remote branches. No button does any of those.
- **An action means what you saw.** An answer applies only to the question the page showed. A lane action applies only if the lane hasn't moved since the page rendered, and a memory edit only if the note hasn't changed.

## Foundation

`ak dash [-addr 127.0.0.1:0] [-open]` is its own process. It never takes the leader lock, never probes the flock and never ticks. It holds a read-only handle for pages and opens a write handle (`store.Open`, as the CLI does) only on the first action.

**Opening.** `store.OpenReadOnly(path)` opens `file:<path>?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(2000)` and applies no schema. On a WAL database SQLite still creates `ak.db-wal` and `ak.db-shm` if they're missing. A missing `ak.db` says there are no lanes yet and retries every 2 seconds. A directory it can't write (`SQLITE_READONLY_DIRECTORY`) says to run `ak dash` as the home's owner. `user_version` is fixed at 1 and new tables arrive through `CREATE ... IF NOT EXISTS`, so `store.Open` stamps a `store.SchemaGen` constant into `meta` as `schema_gen`. A test hashes `schema.sql` and the `added` list (`internal/store/store.go:193`) and fails if the hash changes without a bump. An older stamp says to run `ak status` once to upgrade, and a newer one says to use the newer `ak`.

**The snapshot.** Every page comes from one snapshot, collected in one short read transaction that closes before rendering. `supervisor.Status` reads every lane ever with about six queries each (`internal/supervisor/status.go:92`), and nothing prunes lanes. So `supervisor.StatusOf(q, now, busyStale, Scope)` loads every lane that isn't `closed`, every closed lane that can still raise attention (its PR is still read, the set `store.ForgeDue` covers at `internal/store/forge.go:74-80`, or it has a dead event), and the newest 50 other closed ones. Without that rule an old lane's red CI would show in chat but not here, since `forgeItems` skips lanes missing from the views (`internal/supervisor/forge.go:564`). It batches decisions, messages, dead events, runs and last moves into one `lane_id IN (...)` query each. `Status` becomes `StatusOf` with everything in scope, so chat doesn't change. The snapshot passes the views to the existing `AttentionFrom` (`internal/supervisor/attention.go:207`). A lane's timeline pages by 100 rows outside the snapshot and needs `events_lane ON events(lane_id, id)`, which the supervisor builds once in `supervisor.Open` (`internal/supervisor/supervisor.go:235`). Every `store.Open` runs `schema.sql` in an IMMEDIATE transaction, hooks included, so the index stays out of that file.

**Live updates.** One connection checks `PRAGMA data_version` once a second. When it moves, the dashboard takes one snapshot and tells every open page. A supervisor can die without committing anything, so every 2 seconds it also calls `captain.Leader(home)`, which reads the lock's owner record without probing the flock (`internal/captain/leader.go:23-31`). Pages listen on `/stream`, read with `fetch` so it carries the same credential, and refetch only their fragments. Ages, idle times and wait countdowns render from stored timestamps, and `dash.js` ticks them in the browser.

## Decisions (the home page)

One card per pending decision, newest-blocking first. A card covers everything that needs you today: worker questions, the kernel's review-limit and diff-size questions, `merge_ready`, blocked, stale and failed lanes, dead events, unread steers, unreviewed memory notes and side findings. Most come from `AttentionFrom`. Unreviewed notes come from the memory table, and side findings from `side_findings` rows still `open` or `escalated`. A paused lane isn't a card, since you paused it. Every other `AttentionFrom` kind (`review`, `report`, `judge`, `follow`, `merged`, `pr_closed` and the rest) gets a card too, so nothing in chat is missing from the page.

`internal/dash` normalizes them into one view type. It's `dash.Decision`, apart from `store.Decision`, which is just the question row:

```go
type Decision struct {
	Key      string // the attention key: one occurrence of one thing
	Kind     string // an attention kind, "memory" or "side_finding"
	Lane     string
	Since    int64  // when it started blocking, for the order
	Question Text   // kernel words, or worker words quoted
	Options  []Option
	Rec      int    // index into Options, -1 for none
	RecBy    string // "kernel", "judge" or "worker"
	Confidence, Risk Bar
	Input    string // "answer", "steer" or "" for no free text
	// Guards, sent back with every action.
	DecisionID int64  // the open question's id
	AtMove     int64  // store.LastMove when the snapshot was taken
	NoteHash   string // a memory card's note text, hashed
}

type Option struct {
	Label            Text
	Action           Action // one kernel command or memory call, or none
	Confidence, Risk Bar
}

// Bar is low, medium, high or unknown, with a one-line reason in kernel words.
type Bar struct{ Level, Why string }
```

`Text` is either a kernel string or a `panel.Untrusted`, so a template can't mix them up. A worker's question and options are untrusted. A kernel question is the kernel's words, except the reviewer findings the review-limit question quotes.

**Options and the recommendation.** A worker question offers the worker's options as answers. The review-limit question offers "ship anyway", "give it N more rounds" and "fail", and the diff-size question offers "deliver anyway" and "split". Other cards offer the lane commands `lane.Table` allows in that state (see Acting). The recommendation always says whose it is:

- **The kernel's rule default.** Only kernel-asked questions have one: "give it N more rounds" (`internal/supervisor/rotation.go:93`) and "split" (`internal/supervisor/sizegate.go:87`).
- **The judge's draft,** labelled as the judge's, when the judge left a question to you (`decisions.draft`) or a hard rule refused its answer.
- **The worker's,** quoted. It's the worker's words and nothing more.

Most cards have none, and that's fine. A `merge_ready` card never gets one from the kernel. Its only option is a link to the PR, since you merge on the forge.

**Free input.** A worker question has a text box that sends an answer with your words. A lane that isn't done or closed has one that sends a steer. Neither shows on a kernel question, which takes only its own options (the supervisor rejects a steer there, `internal/supervisor/captain.go:590-595`). "N" in "give it N more rounds" is a number field.

**Risk.** Risk comes only from this table, never from a model or a worker. Each option gets the risk of the action it maps to. The card shows the highest risk among its options, so you see what's at stake before you open it. Every bar shows its reason line.

| Risk | Rule | Actions | Reason shown, for example |
|---|---|---|---|
| High | irreversible, deletes your data, outward-facing, or loosens a gate | discard, deliver anyway, ship anyway, skipping checks or review, the merge link, approving PR replies, redriving an event that pushes or posts | "deletes branch `ak/L` and its worktree" |
| Medium | changes a lane's scope or direction, or costs another full run | any answer to a worker question, any steer, split, N more rounds, fail, retry, confirming a worker's memory note | "starts another full run" |
| Low | reversible bookkeeping | pause, resume, cancel (keeps the worktree), follow, stop following, revise, forget and restore a note, redriving any other event | "reversible: resume picks it up" |

Redrive takes the risk of the event it redrives. A steer is medium even when it only clarifies. The kernel can't tell a clarifying steer from one that changes direction without reading it, and reading it would take a model call. Confirming a worker's note is medium because its words then reach every later brief in that repo.

**Confidence.** Confidence comes from evidence the kernel already has: local checks (`lanes.checked_head`), CI and reviews on the PR (`forge_prs.status`), the kernel reviewer's verdict and its blocking findings (`store.ReviewCycle`), and the judge's typed verdict confidence, `high` or `low` (`internal/worker/judge.go:111`, stored in `verdicts.confidence`). The card's bar is about the lane's current head. An option's bar is about what that option would do.

| Level | Rule |
|---|---|
| High | the evidence agrees: checks passed on the head, the reviewer approved it with no blocking finding, and the PR's required checks are green if there's a PR. For an option that delivers nothing, the judge picked it with `high` |
| Medium | some evidence for it and none against, such as checks passed but no review yet |
| Low | any evidence against: a failed check, an open blocking finding, red CI, a judge verdict at `low`, or judge tiers that disagreed |
| Unknown | no evidence. Most dead events, memory notes and steers read this way |

A judge's verdict can lower the bar on an option that delivers but never raise it, since a verdict can't stand in for the reviewer's approval. A worker's stated confidence is worker text. It shows quoted and labelled, and it never sets a bar.

**Layout.** On a phone each card is one column: the question, the two bars, then one row per option with its own bars, then the box. Bars are three segments plus the word and the reason, so they don't rely on colour. On a wide screen cards sit in two columns. A badge on the tab counts the cards.

## Acting

Actions need the page script. With scripts off the page is read-only, and buttons say actions need JavaScript.

Each lane action is a guarded event. `Command` gets two fields:

```go
// Decision is the open question the user answered.
Decision int64 `json:"decision,omitempty"`
// AtMove is store.LastMove for the lane when the page rendered.
AtMove int64 `json:"at_move,omitempty"`
```

Today an answer closes every open question on the lane (`internal/supervisor/captain.go:644-658`, through `store.CloseDecisions`), so a stale page could answer a newer question. The supervisor now rejects an answer whose `Decision` isn't the lane's open question ("lane L's question N is no longer open, and it now asks M"), and any command whose `AtMove` isn't the lane's last move ("lane L moved since you looked"). The dashboard sends these with source `dash`. A supervisor without this change rejects that source as unknown (`internal/supervisor/supervisor.go:690`). A new supervisor writes `dash_guards` = `"<epoch>:1"` to `meta` at start. If the live leader hasn't, every lane button is disabled with a note to restart it with this `ak`.

`Send`'s checks (empty text, text that looks like a secret) move into `supervisor.CheckCommand`, so the CLI and the dashboard share one copy. The dedup key is `dash:<kind>:<lane>:<nonce>`. `dash.js` makes one nonce per action, disables the button before it sends, and reuses the nonce on a retry, so a double click hits the `events.dedup_key` unique index and makes one event. A POST answers `303` to `/events/<id>`, so refresh and back never resend. The card then shows a pending row until the verdict arrives on the stream. With no supervisor, it says the event is queued.

**Which buttons show.** Each button is one captain command (`answer`, `steer`, `pause`, `resume`, `cancel`, `retry`, `discard`, `redrive`, `follow`), mapped by hand to the `lane.Table` rules it fires (`internal/lane/lane.go:131`). A button shows in a state only when its rule there has actor `Captain`. `review_continue` and `review_abort` (`internal/lane/lane.go:162-163`) are what answering a review-limit question does (`internal/supervisor/captain.go:612`), so they stay options under Answer. Review and judge lanes get no buttons. Cleanup isn't offered, since its landed check can block the tick for minutes. Approving PR replies and acting on side findings stay in chat for now, so those cards are read-only and say so.

**Discard** asks you to type the lane id and says exactly what goes: "This deletes the local branch `ak/<lane>` and the worktree `<path>`. Commits on that branch that were never pushed are lost. A pushed branch or open PR stays on the forge." That's what `Release` with force does, down to `git branch -D` (`internal/devlane/git.go:519`).

## Memory

Notes grouped by scope and state: your notes, each repo's, unreviewed, and archived. Workspace notes join once [workspaces](workspaces.md) lands, and a captain scope if a captain-memory design does. Each note shows its tier (pinned, aging or perishable), its age, when it was last confirmed (`reinforced_at`), and where it came from: you or a worker, the lane, the note it corrects, and why it was archived. Once [#276](https://github.com/venkata91/agent-kernel/issues/276) lands, it shows the note's citation too. A worker's note renders quoted, like any worker text.

The actions are confirm, revise, forget and restore. They call the same functions `ak memory` and the captain's memory tools use (`memory.Confirm`, `memory.Revise`, `memory.Forget`, `memory.Add` in `internal/memory/memory.go`), in one write transaction each. They don't go through the lane event path, because notes aren't lane state. Forget archives and never deletes (`internal/memory/memory.go:894-896`), and the page says the note can be restored. Restore saves the archived note's text again in its scope, with its tier and `until`, which makes it live again under a new id (`docs/memory.md:34`). Unreviewed notes also show as cards on the Decisions tab.

Each edit carries a stale guard: the note's id and a hash of its text and status. If the note was revised, forgotten or confirmed since the page rendered, the edit is refused with "note N changed since you looked" and the page refetches. The guard skips `reinforced_at`, since a worker using the note moves it without changing anything you saw.

Presence mode stays read-only in the header. It writes `ak.db` directly from the captain, and nothing here needs to change it.

## Lanes

A flow board: one column per stage, and each lane a card in its column. On a phone the columns stack into one list, a heading per stage. The column comes only from lane state the kernel already stores (`lanes.state`, `parked_reason`, `verify_step`, `follow_end`), with no new column or query. The first match wins:

| Column | Lanes |
|---|---|
| merged | `done` with `follow_end` = `merged`, newest 20 |
| waiting on you | `parked` (any reason), `failed`, `cancelled`, or `done` with its worktree still present |
| PR open | `following` |
| review | `verifying` with `verify_step` = `review` |
| checks | `verifying` with any other step |
| running | `running` |
| queued | `queued` |

`closed` lanes, and `done` lanes that match no column, aren't on the board. They sit in a folded list below it, paged by `updated_at`. Review and judge lanes show inside the card of the lane they serve, not as cards of their own. A card shows the title, repo, agent, age, who owes the next move, and a badge when the lane has a decision card. Tapping the badge opens that card. Tapping the lane opens its page: the header (state, repo, branch, delivery, PR, worktree), its open decision as the same card, and the attach command from `ak show`. Filters for repo and agent sit above the board.

A full timeline on the lane page (events, runs, checks, review rounds, follow rounds, verdicts and effects, each row naming its actor from `audit.actor`) is a possible later addition for wide screens. The foundation's `events_lane` index and timeline query are there for it.

`dash.Owes(view, items, leaderUp)` takes the lane's attention items too, since `merge_ready` comes from verdicts and PR reads, not the lane row. The first match wins:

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

## Admin (P1)

Kernel health and observability, after the rest. **Supervisor:** whether one runs (from the leader poll), its epoch, `schema_gen` against this binary's, and whether it wrote `dash_guards`. **Workers:** one row per live run with agent, repo, lane, age, phase, busy state, the activity line and "last hook" (`runs.last_hook_at`, which reads "none yet" at 0), plus who owes the next move. With no supervisor, the heading says these rows are what the last supervisor recorded. **Failures:** failed lanes with `outcome_reason`, and every dead event with its attempts, error and a redrive button. **Outbox:** effect rows and dead events in separate tables, since nothing links them. A failed call leaves an effect at `intent` (`internal/app/effect.go:33`), so an old one reads "not finished for N minutes", never "failed". Notifications read "attention recorded, delivery unknown", because the notifier can drop one when its queue is full (`internal/supervisor/notify.go:42-46`). **Cost** joins later (see Phases).

## Security

A cookie can't be scoped to a port (RFC 6265 section 8.5), and `SameSite` treats every port on `127.0.0.1` as one site. So any local server your browser talks to gets the dashboard's cookie. We keep three separate secrets because of that.

- **Start token.** 32 random bytes, good for one exchange within 2 minutes. `ak dash` prints `http://127.0.0.1:<port>/login?t=<token>`. `-open` writes a 0600 page under `$AK_HOME/dash/` that redirects to that URL and opens the file, so the token never shows in argv. The server deletes the file after the exchange or after 2 minutes.
- **Read cookie.** `/login` sets `ak_dash_<port>` (`HttpOnly`, `SameSite=Strict`). It allows GETs only.
- **Action secret.** The login page puts it in a `<meta>` tag that `dash.js` copies to `localStorage`, which is scoped by origin, port included. Every POST sends it in an `X-Ak-Dash` header. It's never in a cookie or a later page, so a server that got the cookie can read pages but can't act.
- **Host and Origin.** Every request needs a loopback `Host` with the right port, which stops DNS rebinding. Every POST needs a matching `Origin`.
- **Headers.** A CSP of `'self'` for scripts, styles and images, with `frame-ancestors 'none'` and `form-action 'self'`, plus `nosniff`, `no-referrer`, and `no-store` on login. No inline script or style.
- **Untrusted text.** Other people's words are `panel.Untrusted`, following the `worker_words` rule (`docs/attention.md:42`). Only `quote` renders them, inside a labelled `<blockquote class="untrusted">` with `pre-wrap`. Links in quoted text aren't clickable. The only links are PR URLs the kernel stored, and only when they parse as `https://`. Run tokens and dashboard secrets never appear.

A restart makes new secrets, and old tabs say to use the new URL. On a shared host, other users can reach the port, and the page says not to run it there.

**Phones.** The server is localhost only, so a phone reaches it through a tunnel. An SSH forward keeps a loopback `Host` and works as is. A forward that rewrites `Host`, like Coder's web port forwarding, is refused by the Host check. Remote access stays out of scope.

## Kernel and app panels

Kernel views live in `internal/dash`. The factory adds PR health (head SHA and whether the kernel pushed it, CI, the latest review per reviewer, conflicts, follow rounds, when the PR was last read), all from `forge_prs.status` with no `gh` call. A feed app could add a "today's feed" panel without touching `internal/dash`. Apps use a small leaf package, `internal/dash/panel`, so the factory can import it while `internal/dash` imports the supervisor without a cycle:

```go
type Panel struct {
	ID       string // e.g. "factory.pr"
	Title    string
	Scope    Scope  // Home, Lane or Tab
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

A panel returns data and a template, and the kernel renders it, so an app can't skip escaping. `Data` gets the read handle, read-only because of `mode=ro` (`query_only` alone can be turned off). A panel can only offer kernel command buttons, through the guarded path. Panels register through `Manifest.Panels` in the [app platform](app-platform.md) design (proposed).

**Cost** (an Admin panel and a lane column). Claude Code runs only, from their transcripts. At launch the adapter records the transcript path in a new `runs.transcript` column, since it depends on `CLAUDE_CONFIG_DIR` and the worktree. A resumed run reuses the earlier session (`internal/supervisor/runs.go:734-735`), so lane totals count each distinct transcript once. The worker can write its transcript, so counts read "reported by the agent's transcript" and dollars say "estimate" (`VISION.md:41`). It reads at most 64 MiB per file, off the request path, and marks a longer file partial. Other agents show "not measured".

## Phases

Each phase is one PR of at most about 1,000 changed lines, tests included. Line counts are estimates.

| Phase | Work | Main files | Lines |
|---|---|---|---|
| 1 | Foundation, already being built: read-only open, `SchemaGen`, `StatusOf`, the `events_lane` index, the snapshot, `Owes` | `internal/store/readonly.go`, `internal/supervisor/status.go`, `internal/dash/snapshot.go`, `owes.go`, `timeline.go` | 900 |
| 2 | The Decision model: `dash.Decision` from `AttentionFrom`, memory and side findings, the risk table, the confidence rules. No HTML | `internal/dash/decision.go`, `risk.go`, `confidence.go` | 800 |
| 3a | Server shell: login, cookie, Host and Origin checks, headers, layout and tabs, mobile-first CSS, `/stream`, the leader poll, `ak dash` | `internal/dash/server.go`, `auth.go`, `live.go`, `embed.go`, `assets/*`, `cmd/ak/dash.go` | 900 |
| 3b | Read-only Decisions tab: cards, bars, quoted text, the badge | `templates/decisions.html`, `internal/dash/decisions.go` | 600 |
| 4 | Decision actions: `Decision`, `AtMove`, the `dash` source, `dash_guards`, `CheckCommand`, buttons from `lane.Table`, nonces, POST-redirect-GET, pending rows, free input, the discard step | `internal/supervisor/captain.go`, `internal/dash/actions.go`, `buttons.go` | 1,000 |
| 5 | Memory tab and memory cards' actions, with the stale guard | `internal/dash/memory.go`, `templates/memory.html` | 700 |
| 6 | Lanes tab: the flow board, the lane page, owes on each card | `internal/dash/lanes.go`, `templates/lanes.html`, `lane.html` | 700 |
| 7 | Admin tab (P1): supervisor, workers, failures, outbox | `internal/dash/admin.go`, `templates/admin.html` | 600 |
| 8a | App panels (later): the `panel` package and factory PR health | `internal/dash/panel/panel.go`, the factory's `Manifest.Panels` | 700 |
| 8b | Cost (later): `runs.transcript`, the reader, the price table | `internal/adapter/claude/claude.go`, `internal/dash/cost.go`, `docs/cost.md` | 700 |
| 9 | User docs | `docs/dashboard.md`, `docs/cli.md`, `docs/architecture.md`, `docs/known-gaps.md`, `README.md` | 300 |

Each UI phase (3b and every later one that renders a page) starts from a mock the user approved. Decisions and Memory have one. Lanes and Admin need theirs approved first. Phases 1 to 4 give a working Decisions page, and each later phase stands alone. A desktop timeline on the lane page could follow as its own phase. Phase 8a needs `Manifest` from app platform phase A1.

## Tests

- **Opening and snapshot.** Writes fail through the read handle, even after `PRAGMA query_only = 0`, and a dump of every table is unchanged. Each open failure gets its message. The `SchemaGen` hash test. With everything in scope, `StatusOf` plus `AttentionFrom` match `Status` and `Attention` item for item. With 5,000 closed lanes, a counting `store.Q` shows the query count doesn't grow with history. An old closed lane whose PR is still read still shows its card. One read transaction, none open while rendering.
- **Decisions.** Every attention kind maps to a card, and a paused lane doesn't. Every action maps to exactly one risk row, with a reason. A worker question whose text says "high confidence, recommended" renders that quoted, with `RecBy` "worker" and confidence unknown. A judge verdict at `high` doesn't raise a delivering option above its checks and review. A kernel question shows no free-text box.
- **Actions.** Answering question A after chat answered it and the worker asked B is rejected, and B stays open. A pause on a lane that parked meanwhile is rejected. An old leader disables buttons. Payloads match what `Send` builds, plus the guards. Two quick clicks and a retry make one event. Every button is a command whose `lane.Table` rule has actor `Captain`, or is Steer or Redrive. The discard step names the branch and worktree. An end-to-end test in `cmd/ak` answers a question and sees the lane requeue and run.
- **Memory.** Forget archives, restore brings the text back under a new id, and nothing is deleted. An edit after a revise from the CLI is refused and changes nothing. A worker using the note doesn't trip the guard. A worker's note renders quoted.
- **Security and escaping.** Missing or wrong credentials, `Host` or `Origin` get 403 and insert nothing. A server with the cookie can read but not act. `-open` puts no token in argv. Hostile text (`<script>`, `onerror`, `javascript:`, markdown, ANSI) renders escaped inside `blockquote.untrusted` in cards, notes and lane pages. A lint fails any template using `template.HTML`.
- **Small screens.** Every page has the viewport tag. A CSS lint fails a `:hover` rule that changes `display` or `visibility`. At a phone's width the board's columns stack into one list. Each lane state lands in exactly one column or the folded list, never both.
- **The tick.** A wrapping driver fails on any write or `BEGIN IMMEDIATE` through the read handle. `BenchmarkTickWithDash` reports tick time but doesn't gate.

## Out of scope

Remote access, more than one user, a phone channel, editing repo settings or presence mode, and a dismiss button for cards (a card leaves when its cause clears). A goal key for grouping lanes waits for a second app that needs it.

## Risks

- **Changing `Status` touches chat.** `Status` keeps its output, and the snapshot test checks it item for item.
- **Bars can look more certain than they are.** Each one shows its reason, "unknown" is a real level, and no model fills one in.
- **Any local server the browser visits gets the read cookie** and can read the pages. It can't act without the header secret.
- **Stale pages.** The decision id, last move and note hash travel with every action and are checked when it applies.
- **Scope creep.** Lane actions stay limited to captain commands that already exist, and memory actions to the ones `ak memory` has.

## Open questions

- **Phone access.** Should `ak dash` accept a named tunnel host (an explicit `-host`), or should phones stay on SSH forwarding?
- Should the supervisor record each notification's outcome, and the event id and failure on an effect row, so the outbox can say "delivered" or "failed"?
- Should presence move onto the event path so the dashboard can change it?
- Should `ak status` render from the same snapshot as the page?
