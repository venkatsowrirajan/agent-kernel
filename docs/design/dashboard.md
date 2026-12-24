# A local dashboard: `ak dash`

**Status:** Being built. Phases 1, 2 and 3a are in: the foundation, the Decision model (#287), and the server shell (`ak dash`, login, the security checks, the `data_version` poll and snapshot, the tabs, mobile-first CSS and `/stream`). The supervisor's heartbeat landed separately (#304). The read-only Decisions cards (3b) come next.
**Author:** vsowrirajan

## What and why

`ak dash` is a web page that the `ak` binary serves on localhost. Its home page answers one question: what's waiting on me right now? Every pending decision shows as a card with its options, a recommendation that names who made it, a box to type your own answer, and two bars, confidence and risk. The tabs are Decisions (home), Lanes, Memory and Admin (P1). Every tab follows a [mock](mocks/README.md). The user approved earlier versions, and this round's revisions are pending re-approval. We'll polish them during the build. It has to work on a phone-sized screen.

Chat stays the main interface, but it's slow for this. With 20 live lanes you ask `list_lanes`, `show_lane` and `needs_attention`, and decisions end up scattered across the model's replies with nothing saying how much is at stake. VISION.md already asks for the page: "a second place to see the same state and act on it, answering questions and discarding lanes included" (`VISION.md:62`). The architecture table lists it as planned (`docs/architecture.md:126`).

We picked server-rendered Go templates with a small script that swaps in HTML fragments, htmx style, without vendoring htmx. `html/template` escapes by context, there's no build step, and the view model is the same Go code that answers chat. An SPA would need node in CI, a JSON API next to MCP and the CLI, and client-side escaping where one `innerHTML` on worker text breaks the rules. A TUI can't run on a phone, but since the view model has no HTML in it, one could render it later.

## Requirements

- **The kernel's writer stays the writer.** Lane actions are events, built with the same checks `supervisor.Send` runs for the CLI (`internal/supervisor/captain.go:454`), and the supervisor applies or rejects them. Memory edits call the same `internal/memory` functions as `ak memory`, which writes notes directly today (`docs/cli.md:41`). Reads go through a read-only connection.
- **Localhost only.** It binds to a loopback address and refuses any other. Each start makes a fresh single-use token.
- **Worker text is data.** Anything a worker, reviewer, forge or repo wrote is escaped, quoted and labelled (`VISION.md:43-49`). Advice and bar reasons use kernel words only.
- **No model call to fill the page.** Bars come from rules and stored evidence.
- **Nothing hosted, one static binary.** Templates, CSS and JS are embedded with `go:embed`. No network assets, no node in CI, and `CGO_ENABLED=0` still works.
- **Small screens first.** Mobile-first CSS, one column of cards on a narrow screen, tap targets at least 44 px, and no hover-only control. The phone layout runs up to 860 px wide in the mocks, where the landed shell switches at 641 px (`internal/dash/static/dash.css:32`). The build picks one breakpoint. On a phone every link gets a 44 px hit area. Above it, card-title links and links in tables keep that hit area, and only links inside a line of text, such as a card's meta line, fall under WCAG 2.5.8's inline exception. No page scrolls sideways at any width from 320 px up.
- **Works with no supervisor.** It shows the last committed state, says so, and queues lane actions the way the CLI does. It never starts one.
- **Never slows the tick.** The tick is single-threaded (`docs/known-gaps.md:55`). The dashboard runs in its own process, never takes a write lock to read, never holds a read transaction while rendering, and adds at most one event per lane action.
- **Nothing looks fresher than it is.** Every page shows whether its stream is live, when it last updated and when the supervisor last ticked. Every fact read from the forge shows how old that read is. See [the status layer](#the-status-layer).
- **The boundary is visible.** Every page says the kernel never merges, closes PRs or deletes remote branches, and no button does. While any lane may run unconfined, the same line says workers run unsandboxed ([#206](https://github.com/venkatsowrirajan/agent-kernel/issues/206), running unsandboxed with a warning, `VISION.md:10`), as your OS user with your credentials (`README.md:70`), since VISION.md asks the kernel to say so everywhere the user looks (`VISION.md:63`). That holds until the sandbox ([#10](https://github.com/venkatsowrirajan/agent-kernel/issues/10), `docs/sandbox.md:3`) is built, and after that whenever `AK_SANDBOX=off` lets lanes run unconfined (`docs/sandbox.md:128`). Where VISION.md's no-opt-in line and `docs/sandbox.md` disagree, the notice follows `docs/sandbox.md`, as VISION.md says the docs win (`VISION.md:11`). `ak dash` runs as its own process, so once #10 lands it needs a way to learn that the supervisor's lanes run with `AK_SANDBOX=off`, such as a `meta` key the supervisor writes at start. When gated merging ([#205](https://github.com/venkatsowrirajan/agent-kernel/issues/205)) lands, this line changes to say the kernel merges only behind the user's gates.
- **An action means what you saw.** Guards reject an action when its question, lane or note changed since the page rendered.

## Foundation

`ak dash [-addr 127.0.0.1:0] [-open]` is its own process. It never takes the leader lock, never probes the flock and never ticks. It holds a read-only handle for pages and opens a write handle (`store.Open`, as the CLI does) only on the first action.

**Opening.** `store.OpenReadOnly(path)` opens `file:<path>?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(2000)` and applies no schema. `mode=ro` covers only the main database, since an `ATTACH`ed copy opens read-write, so an authorizer on every connection refuses `ATTACH`. A missing `ak.db` says there are no lanes yet and retries every 2 seconds. A directory it can't write, or an `ak.db` it can't read, says to run `ak dash` as the home's owner. `user_version` is fixed at 1 and new tables arrive through `CREATE ... IF NOT EXISTS`, so `store.Open` stamps a `store.SchemaGen` constant into `meta`. A test hashes `schema.sql` and the `added` list (`internal/store/store.go:218`) and fails if the hash changes without a bump. An older stamp says to run `ak status` once, and a newer one says to use the newer `ak`.

**The snapshot.** Every page comes from one snapshot, read in one short transaction that closes before rendering. `supervisor.Status` is `StatusOf(q, now, busyStale, ScopeAll)` (`internal/supervisor/status.go:93-99`), which reads every lane ever. The dashboard calls `StatusOf` with a narrower scope, `store.StatusLanes` (`internal/store/batch.go:16-31`), which loads every lane that isn't `closed`, every closed lane that can still raise attention (its `forge_prs` row isn't finished, it has a dead event, a reply effect awaiting approval or a reply reminder), and the newest 50 other closed ones. Without that rule an old lane's red CI would show in chat but not here, since `forgeItems` skips lanes missing from the views (`internal/supervisor/forge.go:605-607`). It batches decisions, messages, dead events and runs into one `lane_id IN (...)` query each. Last moves aren't batched today: `store.LastMove` runs once per lane (`internal/supervisor/attention.go:299`) and once per card (`internal/dash/decision.go:143`). Chat keeps `ScopeAll`, so it doesn't change. The snapshot passes the views to `AttentionFrom` (`internal/supervisor/attention.go:210`). A lane's timeline pages by 100 rows and needs `events_lane ON events(lane_id, id)`, which the supervisor builds in `supervisor.Open` (`internal/supervisor/supervisor.go:251`, `:282`), not in `schema.sql`, which every `store.Open` runs in an IMMEDIATE transaction.

**Live updates.** One connection checks `PRAGMA data_version` once a second. When it moves, the dashboard takes one snapshot and tells every open page. Each read checks the schema generation in its transaction, since a newer `ak` can upgrade ak.db under a running dashboard. A supervisor can die without committing anything, so every 2 seconds it also calls `captain.Leader(home)`, which reads the lock's owner record without probing the flock (`internal/captain/leader.go:23-31`). On that same 2 second tick it re-collects even when `data_version` hasn't moved, since some state comes from the clock: a busy worker that went silent or a relaunch wait that grew old commits nothing. Pages listen on `/stream` through `fetch`, so it carries the same credential, and refetch only their fragments. `/stream` pings every 25 seconds today (`internal/dash/live.go:19`), and the status layer below needs a ping every 2 seconds, so phase 3b shortens it. `dash.js` ticks ages and countdowns from stored timestamps.

### The status layer

A page whose dashboard died, or whose phone tunnel dropped, would otherwise look live, since `dash.js` keeps counting ages. So every page carries the same status strip in its header, and a banner when actions don't do what the buttons say.

- **Stream.** "live · updated 3s ago", where the age is since the last snapshot the page applied. With no ping for 5 seconds it turns amber and reads "reconnecting… · updated 9s ago", in the strip only. After 30 seconds it reads "offline" in bold ink with a hollow dot, a solid dark banner says the page is offline, and every button is off until the stream comes back. While offline the tick age isn't judged, since the page can't read it. A restarted `ak dash` makes new secrets, so the banner says to open its new URL.
- **Supervisor tick.** "supervisor · last tick 2s ago". A live PID only says the process exists (`internal/captain/leader.go:23-31`), and cleanup's landed check runs inside the tick with up to `DeliverTimeout`, 5 minutes by default (`internal/supervisor/captain.go:1123-1128`, `internal/supervisor/supervisor.go:143-144`), so a live supervisor can go minutes without finishing a tick. So the supervisor records a heartbeat in `meta` under the key `heartbeat` (`internal/store/heartbeat.go`, landed in #304): its epoch, when it last finished a tick (or opened, before its first tick finishes), the last event it handled and its tick interval, written at most every 5 seconds. The snapshot already reads it through `supervisor.ReadHeartbeat` (`internal/dash/snapshot.go:69`). The tick age turns amber past half of `StuckAfter`, 30 seconds or one and a half tick intervals, whichever is longer, so a supervisor run with a long `-interval` doesn't look late between ticks. Past `supervisor.StuckAfter`, 60 seconds or three tick intervals, whichever is longer (`internal/supervisor/heartbeat.go:24`), it reads "supervisor stuck", still amber, the same limit `check_setup` and `ak doctor` warn at. Before the first tick it reads "started 8s ago, no tick yet". Stuck shows in the strip only, with no banner, since actions still queue and apply once the tick ends. A supervisor that records no heartbeat, as one built before #304 doesn't, reads "last tick unknown", never stuck.
- **Forge reads.** Every fact that comes from the forge (CI, reviews, merge state, conflicts) shows its read's age, "PR read 2m ago", from `forge_prs.read_at`. A read older than 15 minutes, or a PR whose last read failed (`forge_prs.failures` > 0), shows the age in amber. A finished PR (`forge_prs.finished` = 1, merged or closed) is read no more, so its age is never stale. A confidence bar that rests on that read is capped at unknown, with the reason "the PR read is stale" or "the last N PR reads failed".
- **Banner.** One line under the header on every page, for the four states that change what the buttons do. Offline: solid dark, as above. No supervisor runs: amber, "you see the state it left N minutes ago, and lane actions queue until one starts". `dash_guards` isn't written: solid dark, every lane button is off, restart the supervisor with this `ak`. `schema_gen` doesn't match: solid dark, every lane and memory button is off, and it says which `ak` command fixes it. Each supervisor banner links to Admin's supervisor section once phase 7 builds Admin. Until then Admin is a placeholder (`internal/dash/view.go:19`), so the link waits for phase 7. Phase 3b ships the offline, no-supervisor and schema banners. The guards banner ships with phase 4, since `dash_guards` comes with that phase's supervisor change.
- **Screen readers.** The strip's ages change every second, so the strip itself is not a live region. A separate visually hidden `role="status"` region announces only state changes: live, reconnecting, offline, supervisor stuck, no supervisor, and buttons off or back on.

### Colours

Each colour means one thing on every page, and the bars never rely on colour alone.

- **Red** means only that you are blocking something now: a card in "Blocking a lane", its count, the "Blocked on you" column and its decision badges, and Map's flags for those same cards, if Map is built. Nothing else is red.
- **Amber** means degraded or stale: a slow stream, a stale or failing PR read, a late or stuck tick, no supervisor, an idle worker. Amber text is `#7a5500`. `#b07800` is for fills and dots only, since it reaches only about 3.8:1 on white.
- **Solid dark** (white on ink) means buttons are off: the offline, guards and schema banners, a card's buttons-off row, and "offline" in the strip in bold ink with a hollow dot.
- **Violet** means caution: the risk bar's fill at medium and high, low confidence, and danger buttons, which are the high-risk actions such as Discard and redriving an event that pushes or posts. Forget is low risk, so it's a plain button. It's the same on every card, blocking or not. The risk bar fills ink at low. A confidence bar fills green at high and ink at medium.
- **Green** means live or passing. **Blue** is for links, the primary action and a kernel or judge recommendation.
- Who-owes chips are neutral grey, apart from "you", which is solid ink.

Text and its background meet WCAG AA (4.5:1). Control borders, bar segments and other UI parts meet 3:1 (WCAG 1.4.11), and an empty bar segment has a visible outline. The mocks are light only. A dark theme, when it comes, re-checks every pair in this list against its own background: red count and blocking text, amber text and fills, white on ink, violet bars and danger text, green and blue.

## Decisions (the home page)

One card per pending decision. A card covers everything that needs you today: worker questions, the kernel's review-limit and diff-size questions, `merge_ready`, blocked, stale and failed lanes, dead events, unread steers, unreviewed memory notes and side findings. Most come from `AttentionFrom`. Unreviewed notes come from the memory table, and side findings from `side_findings` rows still `open` or `escalated`. A paused lane isn't a card, since you paused it. Every other attention kind gets a card too, so nothing in chat is missing here.

Cards sit in three groups, in this order, and longest blocked first (`Since` ascending) inside each. The group comes from the item's kind and its lane's state together:

| Group | Kinds |
|---|---|
| Blocking a lane | `question` (worker and kernel questions, the review-limit and diff-size questions), `blocked`, `stale`, `silent`, `follow`. `dead` only when that event is one the lane can't move past until it's redriven, an event `stalled` matches (`internal/supervisor/attention.go:348-367`). `judge` and `unread` only while the lane is queued, running, parked, verifying or following, and `judge` only when it isn't a side finding |
| Ready for you (PRs) | `merge_ready`, `judge` (not a side finding) on a done, closed, failed or cancelled lane, `review` (a following lane, or a done lane that still has its worktree and no report), `pr_reminder`, `pr_replies`, `merged`, `pr_closed`, `cleanup_refused` |
| Housekeeping | `memory`, `side_finding`, a `judge` item whose verdict class is a side finding (`supervisor.ClassSideFinding`, `internal/dash/decision.go:185-193`) on any lane, `report`, `failed`, `dead` whose event doesn't stall its lane (on any lane, or with no lane), `unread` on a done, closed, failed or cancelled lane |

The tab's red count is the first group's cards only, so it reaches zero when nothing waits on you. The other two groups get one grey count. A lane's `review` card is dropped when the same lane has a `merge_ready` card, which says the same and more. This follows the user's rule, which is settled: done, closed and failed lanes never count as blocking, and red means only that you are blocking something. So a `failed` item, and a `judge` or `unread` item on a done, closed, failed or cancelled lane, is never red and never puts the lane under "Blocked on you", and neither does a side-finding `judge` item on any lane. A dead event blocks only when that event itself holds its lane, as one of `stalled`'s cases: a dead `kernel.checked`, `kernel.reviewed` or `kernel.deliver` on a verifying lane, or a dead run exit, launch check or idle check on a running one. A dead `kernel.thread_reply` on a following lane, a review-thread reply that didn't post, leaves the lane working, so it's a grey Housekeeping card, even when another dead event on the same run does stall the lane. `stalled(v)` answers for the whole lane, true when any dead event on the current run matches (`internal/supervisor/attention.go:351-366`), so the build needs a per-event form of the same cases. Whether such a dead event should count as blocking is open (i). A dead `kernel.deliver` can't sit on a following lane: delivery needs the lane to be verifying (`internal/supervisor/runs.go:1200-1202`), and a stalled delivery keeps it there (`internal/supervisor/attention.go:358-359`). Each card carries its attention key as is as its anchor (`#question:4410`, `#merge_ready:731`, `#failed:l2d6e7f:8812`), so a link can open that card.

**Where the landed phase-2 code differs.** The build changes the code to match this spec:

- `internal/dash/decision.go:133` sorts every card newest first, with no groups. It needs the three groups, longest blocked first, and blocking from kind and state.
- The merge link sets the card's risk: `internal/dash/decision.go:174-177` makes it the card's only option and `cardRisk` (`:271-277`) takes the highest. The spec exempts it (see Risk).
- Nothing drops a lane's `review` card when it also has `merge_ready`.
- `follow` is rated Low (`internal/dash/bars.go:82`), and there is no medium send-back action for a note.
- Question cards get no steer input (`internal/dash/decision.go:204-207`, `DecisionID == 0`), while the spec and mocks offer "Send a note, don't answer" on a worker question.
- A `merge_ready` card has `Rec` -1. It needs the kernel's merge recommendation, by the rule below, once 7b lands (after R1 to R3), since the card shows one only with its `merge_recs` row. It also needs a send-back option.
- The forge tier already recommends merging on green CI alone: a `ci_green` verdict's action is `recommend_merge` (`internal/supervisor/forge.go:557-560`, `docs/checks-and-review.md:123`), with no PR review. The user decided that a merge recommendation comes only from a clean `review-pr` round on the current head, so no dashboard surface ever shows that verdict action as a recommendation. A `merge_ready` card without a `merge_recs` row shows the rule's facts and no recommendation. Whether the verdict action itself changes in chat and `show_lane` is open (h), and the skill pipeline asks the same as its P2.
- `evidence.bar` (`internal/dash/bars.go`) reads a head whose local checks failed, with no PR, as unknown. The confidence table says Low.
- No confidence bar caps at unknown on a stale or failing PR read. `headBar` (`internal/dash/decision.go:453-496`) reads only the read's `status`, and nothing in `internal/dash` reads `forge_prs.read_at` or `failures`, so the cap in the status layer and the confidence table needs adding.
- `Owes` returns "you" for any open question (`internal/dash/owes.go:42-44`), including one the judge still holds. The spec puts that lane under review, owing the kernel "waiting on the judge" (see Lanes), so `Owes` needs the `HeldUntil` check.
- `Owes` returns "you" with "the PR is green and waits for you to merge it" for any `merge_ready` item (`internal/dash/owes.go:39`), and that item comes from a `ci_green` verdict alone. Proposed, pending (h): name the merge only when the card would show the recommendation, an open `merge_recs` row for the lane and head with every fact holding on this render ("PR ready to merge"), and otherwise say "PR green, see the merge facts". Until (h) is answered, this wording isn't decided, and phase 6, which shows owes on each Lanes card, waits on it. `merge_recs` arrives with 7b, after phase 6, so phase 6 uses only the no-row wording until 7b lands.
- `Owes.Why` reads as a sentence (`internal/dash/owes.go:35-75`), where the Lanes cards and Admin's Workers rows show a short reason with the lane's own detail. Phase 6 changes it to these, and the mocks use them: an open question reads "open question", a dead event "dead event: " and what it holds up, a busy worker "busy · hook 6s ago" on a Lanes card and "busy" in Admin, whose Busy · last hook column already shows the hook age, a declared wait "declared wait, 18m left", a running lane the kernel watches "nudge or park as stale next" with what it sees ("launching", "idle 12m"), a verifying lane its step ("reviewer running", "waiting on the judge"), a queued lane why ("waiting for a worker slot", "requeued after your answer"), a following lane what the PR read waits on ("waiting on CI for 7d01a9e"), failed, paused, cancelled and done lanes who stopped them and what's left ("the kernel stopped it: checks failed 3 times, retry or discard", "you paused it", "you cancelled it, the worktree stays", "done, worktree still present", "done, PR read as merged"), and a closed lane "closed after the merge".
- The landed `Decision` has `Draft` (the judge's draft, quoted), `WorkerRec` (a worker recommendation that isn't one of its options) and `ReadOnly` (actions that stay in chat), and `Text` is `struct{Kernel, Quote, Who}` (`internal/dash/decision.go:35-74`). The type below now shows that shape. The merge rule adds one field, `Facts`, for the rule's facts on the card.
- Grouping isn't in the code yet, so a side-finding `judge` item and the lane-state rules above come with the groups.
- `Since` starts as the lane's `updated_at` (`internal/dash/decision.go:141`). Judge and `merge_ready` items replace it with the verdict's time (`:158`), dead events with the event's failure time (`:163`), and unread items with when the kernel gave up on the steer (`:196`). Questions use the question's `CreatedAt` (`:215`). Plain lane-state items (`blocked`, `stale`, `silent`, `failed`, `follow`, `review`) keep `updated_at`, which a follow read, a reminder or any other lane write moves, so "longest blocked first" resets on activity that doesn't unblock anything. They need the time the lane entered its state.

**Where the landed phase-3a shell differs.** #299 built the shell before this review, so 3b changes it to match:

- `/stream` pings every 25 seconds (`internal/dash/live.go:19`). The status layer needs a ping every 2 seconds for its 5 and 30 second limits.
- The header says "supervisor running" or "no supervisor running" and a count of lanes moving, with no stream state and no tick age (`internal/dash/templates/layout.html`). A lost stream shows the amber `.notice` "This page lost touch with ak dash", where the spec has the solid dark offline banner with buttons off.
- The palette (`internal/dash/static/dash.css:6`) has `--hi` red, used only for the nav count (`:20`), and `--md` `#d39a17`, used only for `.dot.warn` (`:16`). The spec uses violet for risk and low confidence, `#7a5500` for amber text and `#b07800` for amber fills only.
- `sameView` (`internal/dash/live.go:120-130`) compares `Busy`, each item's key and kind, and the decisions, but not `Snapshot.Heartbeat`, so on a quiet system the generation never moves and "last tick" freezes. It must compare the heartbeat's time and whether it's stuck.
- The Decisions page's `h1` reads "Waiting on you", where the mocks have "Decisions" with the three group headings under it.
- The boundary line (`internal/dash/templates/layout.html:13`) covers merging only. The spec and every mock start it with "Workers run unsandboxed, as your OS user with your credentials."
- Above 640 px `nav a` shrinks to a 36 px minimum height (`internal/dash/static/dash.css:32-35`), under the 44 px rule.

`internal/dash` normalizes them into one view type. It's `dash.Decision`, apart from `store.Decision`, which is just the question row:

```go
type Decision struct {
	Key      string // the attention key: one occurrence of one thing
	Kind     string // an attention kind, "memory" or "side_finding"
	Lane     string
	Since    int64  // when it started blocking, for the order
	Question Text   // kernel words, or worker words quoted
	Draft    Text   // the judge's draft answer or note, quoted
	WorkerRec Text  // a worker's recommendation that isn't one of its options, quoted
	Options  []Option
	Rec      int    // index into Options, -1 for none
	RecBy    string // "kernel", "judge" or "worker"
	Facts    []Fact // the merge rule's facts on a merge_ready card (new)
	Confidence, Risk Bar
	Input    string // "answer", "steer" or "" for no free text
	ReadOnly bool   // its actions stay in chat for now
	// Guards, sent back with every action.
	DecisionID int64  // the open question's id
	AtMove     int64  // store.LastMove when the snapshot was taken
	NoteHash   string // a memory card's note text, status and tier, hashed
}

type Option struct {
	Label            Text
	Action           Action // one kernel command or memory call, or none
	Confidence, Risk Bar
}

// Fact is one condition of the merge rule, in kernel words, with whether it
// holds and the value it read ("0 blocking, 0 should-fix, 2 nits on 3f9c1e2").
type Fact struct {
	Name  string // "PR review", "CI", "changes request", "lane", "forge read", "mergeable", and "following" only under (f)'s second option
	Holds bool
	Value string
}

// Text keeps the kernel's words apart from anyone else's, which render only quoted.
type Text struct{ Kernel, Quote, Who string }

// Bar is low, medium, high or unknown, with a one-line reason in kernel words.
type Bar struct{ Level, Why string }
```

`Text` holds kernel words, a quote with who wrote it, or both, and only `quote` renders the quoted part, so a template can't mix them up. A worker's question and options are untrusted. A kernel question is the kernel's words, except the reviewer findings the review-limit question quotes.

**Options and the recommendation.** A worker question offers the worker's options as answers. The review-limit question offers "ship anyway", "give it N more rounds" and "fail", and the diff-size question offers "deliver anyway" and "split". Other cards offer the lane commands `lane.Table` allows in that state (see Acting). The recommendation always says whose it is:

- **The kernel's rule default.** Kernel-asked questions have one: "give it N more rounds" (`internal/supervisor/rotation.go:93`) and "split" (`internal/supervisor/sizegate.go:87`). A `merge_ready` card has one too, by the merge rule below.
- **The judge's draft,** labelled as the judge's, when the judge left a question to you (`decisions.draft`) or a hard rule refused its answer.
- **The worker's,** quoted. It's the worker's words and nothing more.

Most cards have none. Only a kernel or judge recommendation is pre-selected. The worker's pick shows as "worker's pick: N" next to the options and is never pre-selected, so one tap on Answer can't send worker words you didn't choose. Each option is a full-row `<label>` at least 44 px tall, with its radio inside. The one exception is an option with its own field, such as "give it N more rounds": a label wraps the radio and its words, and the number field sits beside it in the same 44 px row, since a field inside a radio's label makes the label's name and click target ambiguous.

A `merge_ready` card offers the PR link, since you merge on the forge, and "Send it back with a note", folded under it. A `merge_ready` item shows only on a `done` lane whose PR is open. `judgeItem` returns nothing for a lane that isn't done, closed or failed, read from its current state (`internal/supervisor/forge.go:628-631`), and the `ci_green` case drops failed lanes (`:662`) and closed ones (`:718`). So send-back on that card, from phase 4, is a `follow` carrying your note, then a steer round. Today `follow` takes no note, and it alone starts no run: it moves the lane to `following` and reopens its PR read (`internal/supervisor/captain.go:877-893`), so the worker would only run on the PR's next finding. Phase 4 adds the note to `follow` and has it queue a steer round with the note in the same transaction, so the worker runs on it at once. If (f) picks raising `merge_ready` on a followed lane, send-back there is a `steer`, which starts a round on the PR with your note (`internal/supervisor/captain.go:783-786`). Both paths are medium risk, since each starts another full run.

**The merge recommendation.** The kernel recommends "merge it" on a `merge_ready` card only on the outcome of the factory's PR review loop, by rule, never by a model call and never from worker text. All of these must hold on the PR's current head:

- The most recent PR review lane on that head ran the factory-reviewer `review-pr` skill, and the run's record shows the skill ran. A latest review run on the head that failed, is still running or has no verdict leaves no recommendation, even when an earlier run on that head was clean.
- That review returned a structured verdict with zero blocking and zero should-fix findings. Nits don't count against it.
- The kernel reads only that structured verdict, its severity counts and the head it reviewed, never the review's free text.
- The review is of the current head. A review of an older head doesn't count, so each new head needs a new round. Rounds repeat (the findings go back to the dev lane, it pushes, the PR is reviewed again) until one comes back clean.
- CI is green on that head.
- The PR has no outstanding changes request (`f.changesAsked`, `internal/supervisor/forge.go:718-719`).
- The lane has no open question, no open steer and no failed gate. An open steer is a steer or follow round that hasn't finished: a steer message the worker hasn't read yet, or a follow round queued or running, whatever started it. A failed gate is a kernel check that failed on the current head, a review-limit or diff-size question still open, or a follow round stopped at its budget (a `follow` item). Whether an unresolved PR review thread also counts as open is (j).
- The forge read is fresh (see the status layer).
- The PR is mergeable, with no conflict.
- Only if (f) picks ending following on a clean round: the kernel no longer follows the PR. Under the other option this fact doesn't exist.

**On a followed lane, as written, the rule can't show.** If R2 requires following (c), its review loop runs only on followed lanes. But the `ci_green` verdict behind `merge_ready` comes only from a done lane: `raiseForge` returns early for anything but done, closed and failed lanes (`internal/supervisor/forge.go:476-479`), skips CI facts on a failed one (`:489`), and `judgeItem` shows the item only while the lane is done, closed or failed (`:628-631`), then drops a failed one (`:662`) and a closed one (`:718`). It reads the lane's current state, so an item raised while the lane was done disappears once following starts. So a followed lane whose loop came back clean never gets the card. A lane that isn't followed has another limit: the forge reads its PR only when the repo sets `judge.forge` (`internal/supervisor/forge.go:77-82`, `:146-149`), so without it a done lane never gets `merge_ready` either. Two fixes are possible, and which one is the user's call, (f) under Open questions: raise `merge_ready` on a followed lane when the rule holds, or end following once a review round comes back clean so the lane is done and the forge raises it as today, which works only on a repo that sets `judge.forge`.

The kernel's own pre-delivery review is never enough on its own. The card lists each fact with its value next to the recommendation, so you can check it. The card computes the facts on every render, but it shows the recommendation only when `merge_recs` has an open row for that lane and head and every fact still holds on this render. So it never shows a recommendation that wasn't recorded, nor one whose facts have lapsed since, such as a read gone stale or failing or a later review that isn't clean. The outcome table has no row for a lapse, and `judgeItem` keeps a `ci_green` item on a stale read (`internal/supervisor/forge.go:718-719`), so the card checks the facts itself. The card's kind line reads "PR ready to merge" only when the card shows the recommendation, and "PR green" otherwise. That wording is proposed, pending (h), like the `Owes` wording. When every fact holds but no row exists yet, it says "every fact holds, recorded on the next PR read". Until every fact holds, the card shows no merge recommendation and says what's missing, for example "PR review pending on abc1234" or "review round 2 not clean (1 blocking, 2 should-fix), sending it back". Once the findings go back, the lane leaves `done` and the card goes (`internal/supervisor/forge.go:628-631`), so the lane page's Recent block carries the round from then on. The recommendation never merges anything. The kernel doesn't merge on it, and your click on GitHub is still the merge.

Every recommendation is recorded so the kernel can measure how often it is wrong. A new table, `merge_recs` (id, lane, PR URL, head, the rule's inputs as JSON, made at, outcome, outcome at, detail), gets one row each time the supervisor first sees the rule hold for a lane and head. The inputs include the review lane's id, its skill record and its severity counts. The supervisor evaluates the same rule function the card uses, inside the tick that saves the PR read, so the row and the read commit together. It fills the outcome later:

| Outcome | How it's read | Counts as |
|---|---|---|
| held up | a PR read says `MERGED` with the recommended head, and 14 days pass with no row below | right |
| merged, not settled | merged with the recommended head less than 14 days ago, with no row below yet | not settled |
| sent back | "Send it back" from the merge card after the row, before a merge | wrong |
| steered | any other captain steer on the lane after the row, before a merge | outside accuracy until (d) is decided |
| superseded | a new head from a CI or conflict fix round, or a push of your own, before a merge. A push of your own is any new head the kernel didn't push | outside accuracy |
| merged a different head | `MERGED` at a head other than the recommended one, when the new head came from neither of the rows above | wrong |
| closed | a PR read says `CLOSED` without merging | wrong |
| reverted or fixed | within 14 days of the merge, a merged commit on the base branch that git records as reverting the merge (the `This reverts commit <sha>` line git writes), or a lane you submit with `-fixes <lane>` | wrong |

If (f) picks raising `merge_ready` on a followed lane, send-back there is a plain steer, so the outcome read can't tell it from any other steer by its type. The merge card's send-back then carries the open `merge_recs` row's id in the command (`MergeRec`, next to `Decision` and `AtMove`), and the event keeps it, so "sent back" means a steer that names the row and "steered" means one that doesn't. This lands with 7b and only under that answer to (f). Each recommendation lands in exactly one bucket: open (no outcome yet), merged but not settled, held up, wrong, or outside accuracy (steered or superseded). A recommendation is wrong when its outcome is any wrong row. Admin counts recommendations made in the last 30 days and shows "N made, H held up, W wrong" with W as a share of the settled ones (held up plus wrong), plus how many aren't settled. It lists the wrong ones with lane, head, outcome and the rule inputs that held, so you can see why the rule let them through.

Reading "reverted" takes data the kernel doesn't keep today. When a PR read first says `MERGED`, the supervisor stores the PR's merge commit in the row. A merged lane is usually cleaned up and closed, which ends its PR reads, so for 14 days after the merge the supervisor fetches the base branch on its forge pace and looks for a commit whose message reverts that merge commit. The fetch runs in the registered repo's own clone, the one lane worktrees come from, into a ref under `refs/ak/base/`, so it never moves your branches or touches a lane's worktree. The row settles as held up when the 14 days pass with none.

Recording and the Admin count are their own phase, 7b. The recommendation and its accuracy tracking both need three things that don't exist yet, listed as phases R1 to R3.

**Where this differs from the skill pipeline design.** [skill-pipeline.md in PR 310](https://github.com/venkatsowrirajan/agent-kernel/pull/310), still open, says it supersedes this section's rule and data. Which document owns the rule is open (g). Until it's decided, this section stands, and these are the differences:

- **`merge_recs` schema.** Here, one row per lane and head with the rule's inputs as JSON. There, one span per stretch of time a recommendation held, with `verdict_id`, `forge_read`, `given_at` and `ended_at`, plus a `pr_outcomes` table per delivered PR.
- **Outcomes.** There, `superseded` (a CI or conflict round) and `withdrawn` (a condition lapsed with no user action) sit outside accuracy, a merge at a head with no span counts under "merges without a recommendation" rather than wrong, and `sent_back` covers a steer, a changes request, or a human review, comment or thread that starts a round. Here, a different head merged is wrong unless a CI or conflict round or your own push produced it, and only a send-back from the card is wrong.
- **Fix lanes.** Here, `-fixes <lane>` on submit. There, `fixes_pr: N` on `submit_task`.
- **Windows.** Both use 14 days after the merge and a 15-minute fresh read. There, both are pending decisions.
- **Open steer and failed gate.** There, nothing open means no follow round running or pending whatever started it (a steer, a human review, red CI, a conflict or findings), and no failed check, refused stage gate or round at its budget. Here, an open steer is a steer message not yet read or a follow round queued or running, and a failed gate includes an open review-limit or diff-size question. The two definitions differ.
- **The verdict.** There, the latest run must end with an `accepted` verdict. Here, the verdict's counts are read, with no named status.
- **Which repos.** There, the rule applies only to followed `pr` lanes on repos with `pr_review: auto`. On a `pr_review: shadow` repo, if its P10 adds that value, reviews run but no recommendation is given. Here, no repo setting limits it.
- **Harnesses without skill evidence.** There, a run whose harness can't record skill evidence (Copilot, until its K5) gets no recommendation under its P12(a), and the card says "skill evidence unsupported on this harness". Here, a run with no skill record simply fails the fact.
- **Green CI alone.** There, whether unfollowed lanes keep today's `recommend_merge` on green CI is its P2, recommending they lose it. Here, the same question is (h).
- **Rotation.** There, with `review_models` set, a head is clean only when the latest review from each of the last two distinct models is clean. This section has no rotation rule.
- **Phases.** Here, R1 to R3 and 7b. There, K3 (skill evidence), K8 to K10 (the verdict contract, PR review lanes and findings rounds), K11 (the rule and `merge_recs`) and K12 (outcomes).
- **Followed lanes.** There, raising `merge_ready` on a followed lane is its P7(a). Here, it's (f).

**Free input.** A worker question has a text box that sends an answer with your words. A lane that isn't done or closed has one that sends a steer, folded under the card's options when the card has other actions. A `merge_ready` card has one for its send-back note, a steer or a `follow` with the note as above. None of them shows on a kernel question, which takes only its own options (the supervisor rejects a steer there, `internal/supervisor/captain.go:609-614`). "N" in "give it N more rounds" is a number field.

**Risk.** Risk comes only from this table, never from a model or a worker. Each option gets the risk of its action, and the card shows the highest among its options and the free text it takes, so a steer box makes the card at least medium (`cardRisk`, `internal/dash/decision.go:271-277`). The merge link is the exception: it keeps High on its option, but it doesn't set the card's bar, since the dashboard never carries it out. A card whose only other option is lower shows a neutral bar, "you merge on GitHub · outward-facing", so the best outcome doesn't look like the most alarming one. Every bar shows its reason line.

| Risk | Rule | Actions | Reason shown, for example |
|---|---|---|---|
| High | irreversible, deletes your data, outward-facing, or loosens a gate | discard, cleanup (`internal/dash/bars.go:65`, not offered as a button), deliver anyway, ship anyway, skipping checks or review, the merge link, approving PR replies, redriving an event that pushes or posts | "deletes branch `ak/L` and its worktree" |
| Medium | changes a lane's scope or direction, or costs another full run | any answer to a worker question, any steer, follow with a note (send back), split, N more rounds, fail, retry, confirming or restoring a worker's memory note | "starts another full run" |
| Low | reversible bookkeeping | pause, resume, cancel (keeps the worktree), follow without a note, stop following, revise, forget, confirming or restoring your own note, redriving any other event | "reversible: resume picks it up" |

Redrive takes the risk of the event it redrives. A steer is medium even when it only clarifies, since telling the two apart would take a model call. Confirming or restoring a worker's note is medium because it puts a worker's words back on the path to every later brief in that repo.

**Confidence.** Confidence comes from evidence the kernel already has: local checks (`lanes.checked_head`), CI and reviews on the PR (`forge_prs.status`), the kernel reviewer's verdict and its blocking findings (`store.ReviewCycle`), and the judge's typed verdict confidence, `high` or `low` (`internal/worker/judge.go:111`, stored in `verdicts.confidence`). The card's bar is about the lane's current head. An option's bar is about what that option would do.

| Level | Rule |
|---|---|
| High | the evidence agrees: checks passed on the head, the reviewer approved it with no blocking finding, and the PR's required checks are green if there's a PR. For an option that delivers nothing, the judge picked it with `high` |
| Medium | some evidence for it and none against, such as checks passed but no review yet |
| Low | any evidence against: a failed check, an open blocking finding, red CI, a judge verdict at `low`, or judge tiers that disagreed |
| Unknown | no evidence. Most dead events, memory notes and steers read this way. A bar that rests on a stale or failing PR read is capped here (see the status layer) |

A judge's verdict can lower the bar on an option that delivers but never raise it, since a verdict can't stand in for the reviewer's approval. A worker's stated confidence is worker text. It shows quoted and labelled, and it never sets a bar.

**Layout.** Each card is an `<article>` with a heading, so a screen reader can jump between cards. The heading is the lane's title, linked to the lane page, and the meta line under it starts with the lane id, also a link. On a phone each card is one column: the heading, the card's bars, the quoted question with its options, the options' bars, then the box and the buttons. When every option has the same bars, as answers to a worker question do, the card shows them once under the options and drops its own risk bar, which would repeat them. Secondary options and the steer box fold under a "Send the worker a note" or "Send it back with a note" row. A bar is three segments plus the word and the reason, set in 14 px ink, so it doesn't rely on colour. Wide screens get two columns. Filter chips are buttons with `aria-pressed`.

**A card's action states.** The card itself shows what happened to an action, since you act from Decisions, often on a phone, without opening Admin:

- **Pending:** "Answer sent as event N. Waiting for the supervisor to apply it." The buttons are off until the verdict.
- **Queued:** amber, "Queued as event N. No supervisor runs, so it applies when one starts."
- **Refused as stale:** amber, "Not sent. Lane L's question N is no longer open, and it now asks question M." The card shows the new question, clears the choice and keeps your typed text.
- **Buttons off:** solid dark (white on ink), when guards aren't written or the schema doesn't match, with the same fix the banner names.

## Acting

Actions need the page script. With scripts off the page is read-only, and buttons say actions need JavaScript.

Each lane action is a guarded event. `Command` gets two fields:

```go
// Decision is the open question the user answered.
Decision int64 `json:"decision,omitempty"`
// AtMove is store.LastMove for the lane when the page rendered.
AtMove int64 `json:"at_move,omitempty"`
```

Today an answer closes every open question on the lane (`internal/supervisor/captain.go:663-677`), so a stale page could answer a newer question. The supervisor now rejects an answer whose `Decision` isn't the lane's open question ("lane L's question N is no longer open, and it now asks M"), and any command whose `AtMove` isn't the lane's last move ("lane L moved since you looked"). The dashboard sends these with source `dash`. A supervisor without this change rejects that source as unknown (`internal/supervisor/supervisor.go:744-756`, the reject at `:756`). A new supervisor writes `dash_guards` = `"<epoch>:1"` to `meta` at start. If the live leader hasn't, every lane button is disabled, and the dark banner and each card say to restart it with this `ak`. A schema mismatch and an offline page turn the buttons off the same way.

`Send`'s checks (empty text, text that looks like a secret) move into `supervisor.CheckCommand`, shared by the CLI and the dashboard. The dedup key is `dash:<kind>:<lane>:<nonce>`. `dash.js` makes one nonce per action and reuses it on a retry, so a double click hits the `events.dedup_key` unique index and makes one event. A POST answers `303` to `/events/<id>`, so refresh never resends. The card shows a pending row until the verdict arrives, or says the event is queued when no supervisor runs. A refusal shows on the card, as above.

**Which buttons show.** Each button is one captain command (`answer`, `steer`, `pause`, `resume`, `cancel`, `retry`, `discard`, `redrive`, `follow`), mapped by hand to the `lane.Table` rules it fires (`internal/lane/lane.go:131`). A button shows in a state only when its rule there has actor `Captain`. `review_continue` and `review_abort` (`internal/lane/lane.go:162-163`) are what answering a review-limit question does (`internal/supervisor/captain.go:630-631`), so they stay options under Answer. Steer and Redrive are the exceptions: Steer sends a message on any lane that isn't done or closed, and Redrive acts on a dead event rather than a lane rule. Review and judge lanes get no buttons. Cleanup isn't offered, since its landed check can block the tick for minutes. Approving PR replies and acting on side findings stay in chat for now, so those cards are read-only and say so.

| Lane state | Buttons |
|---|---|
| queued | steer, pause, cancel, discard |
| running | steer, pause, cancel |
| parked | answer (with an open question), steer, resume, cancel, discard. Follow or stop following when it's parked for its PR. Resume doesn't show on a lane parked on a question, since answering resumes it, or on one parked for its PR, where Follow does the same (`internal/dash/decision.go:369-372`). While a review-limit or diff-size question is open, steer doesn't show either, since the supervisor refuses it until it's answered (`internal/supervisor/captain.go:609-614`) |
| verifying | steer, cancel |
| following | steer, stop following, discard |
| done | follow (with an open PR), discard |
| failed, cancelled | steer, retry, discard |
| closed | none |

**Discard** asks you to type the lane id and says exactly what goes: "This deletes the local branch `ak/<lane>` and the worktree `<path>`. Commits on that branch that were never pushed are lost. A pushed branch or open PR stays on the forge." That's what `Release` with force does, down to `git branch -D` (`internal/devlane/git.go:538`).

## Memory

Notes grouped by scope and state, with filter chips that are buttons: your notes, each repo's, unreviewed, and archived. Workspace notes join once [workspaces](workspaces.md) lands, and a captain scope if the [captain memory design](captain-memory.md) (Proposed) does. Each note shows its tier, age, when it was last confirmed (`reinforced_at`), and where it came from (you or a worker, the lane, the note it corrects, why it was archived). Once [#276](https://github.com/venkatsowrirajan/agent-kernel/issues/276) lands, it shows the note's citation too. A worker's note renders quoted, like any worker text.

The actions are confirm, revise, forget and restore, and the buttons use those words. A note that's aging and due a check shows its tier with a "check it still holds" flag, and Confirm. On a phone each note is a card. They call the same functions `ak memory` and the captain's memory tools use (`memory.Confirm`, `memory.Revise`, `memory.Forget` in `internal/memory/memory.go`), plus a new `memory.Restore` the CLI shares, in one write transaction each. They don't go through the lane event path, because notes aren't lane state. Forget archives and never deletes (`internal/memory/memory.go:894-896`), and the page says the note can be restored. Restore saves the archived note's text again in its scope, with its tier and `until`, under a new id, as saving it again does today (`docs/memory.md:34`). It can't just call `memory.Add`, which turns any note not marked as a worker's into yours (`internal/memory/memory.go:394-396`) and refuses a worker's copy of a note you forgot. So `memory.Restore` keeps the source, lane and `corrects`. Your note comes back active. A worker's note comes back unreviewed and quoted, and reaches a brief only once you confirm it. Unreviewed notes also show as cards on the Decisions tab.

Each edit carries a stale guard: the note's id and a hash of its text, status and tier. If the note was revised, forgotten or confirmed since the page rendered, the edit is refused with "note N changed since you looked" and the page refetches. The guard skips `reinforced_at`, since a worker using the note moves it without changing anything you saw.

Presence mode stays read-only in the header.

## Lanes

A flow board: one column per stage, and each lane a card in its column. Left to right the columns are queued, running, checks, review, blocked on you, stopped by you / cleanup, PR open and merged. On a phone they stack into one list with what needs you first: blocked on you, running, checks, review, queued, PR open, stopped by you / cleanup, then merged, a heading per stage. The HTML lists the columns in that phone order, so a screen reader and a phone both reach Blocked on you first, and wide screens place each column with `grid-column`. CSS `order` would change only what you see, not the reading order. On a wide screen, keyboard focus and screen readers also reach Blocked on you before Queued. That's intentional: what needs you comes first for everyone, and only the visual left-to-right follows the flow. The column comes only from state the kernel already stores: `lanes.state`, `parked_reason`, `verify_step`, `follow_end`, the state in the latest `forge_prs.status`, which the snapshot already reads for attention, and the lane's decision cards. A lane with follow off never gets a `follow_end` (`internal/supervisor/forge.go:975-982`, `:1081-1103`), so the PR read is what places it. The table is in match priority, not board order, and the first match wins:

| Column | Lanes |
|---|---|
| blocked on you | the lane has a card in the "Blocking a lane" group. Red, with the decision badge |
| merged | `done` or `closed`, with `follow_end` = `merged` or a latest PR state of `MERGED`, newest 20 |
| stopped by you / cleanup | `parked` because you paused it, `cancelled`, or `failed` (the card says the kernel stopped it). Grey |
| PR open | `following`, or `done` with a latest PR state of `OPEN` |
| review | `verifying` with `verify_step` = `review` or `judge`, or `parked` on a worker question the judge holds (`HeldUntil` in the future, `internal/supervisor/attention.go:285`), which has no card yet and owes the kernel "waiting on the judge" |
| checks | `verifying` with any other step |
| running | `running` |
| queued | `queued` |
| stopped by you / cleanup | `done` with its worktree still present |

A merged lane usually ends `closed`, since the kernel cleans up and closes it after the merge (`internal/supervisor/forge.go:1082-1096`, `internal/lane/lane.go:187`). The other `closed` lanes, and `done` lanes that match no column, sit in a folded list below the board, paged by `updated_at`. Review and judge lanes show inside the card of the lane they serve, not as cards of their own. A card shows the title, the lane id in monospace, repo, agent, the age as "<state> <age>" ("running 24m", "parked 2h", using the lane's state name, apart from "paused" for a lane parked because you paused it and "in review" for a verifying lane at its review or judge step), who owes the next move, and a badge when the lane has a decision card. The badge is red for a blocking card and outlined grey otherwise, and it links to that card's anchor on Decisions. A forge fact on a card carries its read age. With no supervisor, a running or verifying lane's age stops at the last tick and says so. Filters for repo and agent sit above the board, each label kept with its chips.

Tapping the lane opens its page, which is where you control and diagnose one lane:

- **The header:** state, repo, branch, delivery, PR with its read age, worktree and who owes the next move.
- **An action bar** with the buttons `lane.Table` allows in the lane's state (see Acting), each with its risk. Steer jumps to a note box. Discard opens the confirm step described under Acting. The bar comes last in the page's HTML and sticks to the bottom of the screen while the page above it scrolls, so its buttons stay in reach on a phone. A bar placed mid-page would scroll away, since `position: sticky` only holds an element that hasn't reached its own place yet.
- **The open decision,** as the same card as on Decisions, headed with the kernel's name for it ("The worker asks a question"), since the page heading already names the lane and the question itself is quoted below it.
- **Recent:** why the lane is where it is (`outcome_reason` or the park reason), the tail of the last check or error, quoted, the last activity line and the last hook with its age, and the last 5 events, each naming its actor.
- **Attach,** folded: the attach command from `ak show`, since it's no use on a phone.

A full timeline on the lane page (events, runs, checks, rounds, verdicts and effects, each naming its actor) could come later for wide screens, on the foundation's `events_lane` index.

**Who owes the next move.** `dash.Owes(view, items, leaderUp)` names one party with a short reason, first match wins. A dead event, an open question, a parked lane or a `merge_ready` item means you (`internal/dash/owes.go:35-39` for dead events and `merge_ready`, `:42-44` for questions). That includes a dead event that doesn't stall its lane, which Decisions draws grey. Whether `Owes` should say "you" for it is part of (i). It takes the lane's attention items for that, since `merge_ready` comes from verdicts and PR reads, not the lane row. A running lane owes the worker while it's busy or in a declared wait, then the kernel, which nudges it or parks it as stale. Queued and verifying lanes owe the kernel, following lanes the forge, and done, failed and cancelled lanes you. Closed lanes owe nobody. With no supervisor, the kernel's and worker's turns read "nobody until a supervisor runs". A followed lane never has a `merge_ready` item: the forge raises verdicts only for done, closed and failed lanes (`internal/supervisor/forge.go:476-479`, `docs/known-gaps.md:48`), and `judgeItem` shows the item only on a done lane, by its current state (`internal/supervisor/forge.go:628-631`), and drops it on a failed lane (`:662`) and a closed one (`:718`), so one raised while the lane was done goes when following starts. `Owes` skips `merge_ready` on a following lane anyway (`internal/dash/owes.go:37-38`). The Lanes cards and Admin's Workers rows show the shorter reasons listed as an `Owes` delta under Decisions.

## Admin (P1)

Kernel health and observability, after the rest. In-page jumps at the top are plain links, not chips. **Supervisor:** whether one runs (from the leader poll), the last tick from the `heartbeat` key, its epoch, `schema_gen` against this binary's, and whether it wrote `dash_guards`. The states that turn buttons off get a solid dark edge, and the degraded ones amber. **Workers:** one row per live run with the lane's title and id, agent, repo, age, phase, busy state with the last hook's age, the activity line and who owes the next move. On a phone each row is a card with the title and id, busy state, activity and the owes chip. With no supervisor, the heading says the last supervisor recorded these rows. **Failures:** failed lanes with `outcome_reason`, a retry button and a link to the lane, and dead events with their type, attempts, error, a redrive button and a link to their card. **Outbox:** effect rows. A dead `kernel.thread_reply` shares its effect's key, since the first event's dedup key is the effect's idem key (`internal/supervisor/threads.go:46-53`, `:67-68`), so its Outbox row links to the dead event under Failures, in a cell phones keep. A reply you approved gets a new event whose key adds `:approved` (`:312-313`), so the link strips that suffix. Other dead events, and the other effect kinds, have no such link. A `thread_reply` effect moves through these statuses. It starts at `intent`, or at `approval` while it waits for you, and goes back to `intent` when you approve it (`internal/supervisor/threads.go:316-318`). It reads `posted` once the reply is on the PR, then `done`, and posted and done are set only after the reply call succeeds (`:194-221`). It reads `skipped` when replies are off, the lane ended, the PR closed or merged, the thread resolved without a reply, or the round was retired (`:59-62`, `:93-97`, `:140-183`, `:252-254`), and `superseded` when the thread changed under the reply (`:192-193`, `:210-212`). Only the PR-summary `reply` effect reads `approved` after your approval (`:297-302`). A failed call leaves an effect at `intent`, since `RunEffect` records it first and finishes it only on success (`internal/app/effect.go:34`, `:50`), so an old one reads "not finished for N minutes", never "failed". Notifications read "attention recorded, delivery unknown", because the notifier can drop one when its queue is full (`internal/supervisor/notify.go:42-46`). **Merge recommendations:** the last 30 days' buckets and the wrong ones, from `merge_recs` (see Decisions). **Cost** joins later (see Phases). On a phone every row keeps its lane id.

## Security

A cookie can't be scoped to a port (RFC 6265 section 8.5), so any local server your browser talks to gets the dashboard's cookie. That's why there are three separate secrets.

- **Start token.** 32 random bytes, good for one exchange within 2 minutes. `ak dash` prints `http://127.0.0.1:<port>/login?t=<token>`. `-open` opens a 0600 redirect page under `$AK_HOME/dash/` instead, so the token never shows in argv, and deletes it after use or 2 minutes.
- **Read cookie.** `/login` sets `ak_dash_<port>` (`HttpOnly`, `SameSite=Strict`). It allows GETs only.
- **Action secret.** The login page hands it to `dash.js`, which keeps it in `localStorage` (scoped by origin, port included) and sends it in an `X-Ak-Dash` header on every POST. A server that got the cookie can read pages but can't act.
- **Host and Origin.** Every request needs a loopback `Host` with the right port, which stops DNS rebinding. Every POST needs a matching `Origin`.
- **Headers.** A CSP of `'self'` for scripts, styles and images, with `frame-ancestors 'none'` and `form-action 'self'`, plus `nosniff`, `no-referrer`, and `no-store` on login. No inline script or style.
- **Untrusted text.** Other people's words are `panel.Untrusted`, following the `worker_words` rule (`docs/attention.md:42`). Only `quote` renders them, inside a labelled `<blockquote class="untrusted">`. Links in quoted text aren't clickable. The only links are `https://` PR URLs the kernel stored. Run tokens and dashboard secrets never appear.

A restart makes new secrets, and old tabs say to use the new URL. On a shared host, other users can reach the port, and the page says not to run it there.

**Phones.** The server is localhost only, so a phone reaches it through a tunnel. An SSH forward keeps a loopback `Host` and works as is. A forward that rewrites `Host`, like Coder's web port forwarding, is refused by the Host check. Remote access stays out of scope.

## Kernel and app panels

Kernel views live in `internal/dash`. Apps add panels through a small leaf package, `internal/dash/panel`, so the factory can import it without a cycle. The factory adds PR health (head, CI, latest reviews, conflicts, follow rounds), all from `forge_prs.status` with no `gh` call.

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
type Untrusted struct{ text, who string }

func Words(who, text string) Untrusted

type Panels interface{ Panels() []Panel }
```

A panel returns data and a template, and the kernel renders it, so an app can't skip escaping. `Data` gets the read handle, read-only because of `mode=ro` and the `ATTACH` guard (`query_only` alone can be turned off). A panel can only offer kernel command buttons, through the guarded path. Panels register through `Manifest.Panels` in the [app platform](app-platform.md) design (proposed).

**Cost** (an Admin panel and a lane column). Claude Code runs only, from their transcripts. At launch the adapter records the transcript path in a new `runs.transcript` column. A resumed run reuses the earlier session (`internal/supervisor/runs.go:734-735`), so lane totals count each transcript once. The worker can write its transcript, so counts read "reported by the agent's transcript" and dollars say "estimate" (`VISION.md:41`). It reads at most 64 MiB per file, off the request path. Other agents show "not measured".

## Phases

Each phase is one PR of at most about 1,000 changed lines, tests included. Line counts are estimates.

| Phase | Work | Lines |
|---|---|---|
| 1 | Foundation, landed: read-only open, `SchemaGen`, `StatusOf`, the `events_lane` index, the snapshot | 900 |
| 2 | The Decision model, landed in #287: `dash.Decision` from `AttentionFrom`, memory and side findings, the risk table, the confidence rules, `Owes`. No HTML. The deltas listed under Decisions come back to it in the phase that uses each: the sort, groups, `Since`, risk and confidence deltas in 3b, send-back and steer input on questions in 4, the `Owes` deltas in 6, and the `merge_ready` recommendation in 7b | 900 |
| 3a | Server shell, landed in #299: login, cookie, Host and Origin checks, headers, layout and tabs, mobile-first CSS, `/stream`, the leader poll, `ak dash` | 900 |
| 3b | No open decision blocks it. Its merge facts on the card follow the current spec and change with the answers to (f), (g) and (j), its merge card's kind line with (h), and the group of a dead event that doesn't stall its lane with (i). Read-only Decisions tab, plus the status strip, the offline, no-supervisor and schema banners and the 2 second `/stream` ping on every page: the three groups, cards, bars, quoted text, PR read ages, the badges, the merge rule's facts on the card ("PR review pending" until R1 to R3 land), and the shell changes listed under Decisions, including the boundary line's unsandboxed notice and 44 px nav tabs at every width | 700 |
| 4 | No open decision blocks it. Its followed-lane steer follows the current spec and changes with the answer to (f). Decision actions: `Decision`, `AtMove`, the `dash` source, `dash_guards` and the guards banner, `CheckCommand`, buttons from `lane.Table`, nonces, POST-redirect-GET, the card's action states, free input, send-back as `follow` with a note plus a steer round on a done lane (and as a steer on a followed lane if (f) picks raising it there), the discard step | 1,000 |
| 5 | No open decision. Memory tab and memory cards' actions, `memory.Restore`, the stale guard | 700 |
| 6 | Waits on (f) only for the PR open card's text under its first option, and on (h) only for the owes wording on a `merge_ready` lane. Whether (i) also gates its owes wording on a lane whose dead event doesn't stall it is open. Lanes tab: the flow board, the lane page with its action bar and Recent block, owes on each card | 800 |
| 7 | No open decision. Admin tab (P1): supervisor with the last tick, workers, failures, outbox | 600 |
| R1 | Waits on (g). Prerequisite of the merge recommendation and its tracking: structured review findings stored per PR head (verdict, blocking, should-fix and nit counts, reviewed head) | 500 |
| R2 | Waits on (c), (f) and (g). Prerequisite: a PR review lane queued automatically on each new head of a delivered PR, with its findings sent back to the dev lane until a round comes back clean. Whether it may post, its round budget and whether it forces following are open (see Open questions) | 700 |
| R3 | Waits on (g). See (k) for the caveat that a worker can write `ak.db` while any lane may run unconfined. Prerequisite: a record of which skill each run used (`run_skills`), so the rule can check that `review-pr` ran. The record comes only from the kernel or the harness's own hook when the skill loads, never from anything the review worker writes, says or reports | 400 |
| 7b | After R1 to R3, and waits on (b), (d), (f), (g), (j) and (k). Merge recommendation and its record: the rule, `merge_recs`, the supervisor's writes and outcome reads, the merge commit from the PR read, 14 days of base-branch reads after the merge, `-fixes` on submit, the Admin buckets and misses | 700 |
| 8a | No open decision. App panels (later): the `panel` package and factory PR health | 700 |
| 8b | No open decision. Cost (later): `runs.transcript`, the reader, the price table | 700 |
| 9 | No open decision. User docs | 300 |

Each UI phase (3b and every later one that renders a page) starts from a mock the user approved. Decisions, Memory, Lanes and Admin all have one in [mocks](mocks/README.md), revised in this round and pending re-approval, so each UI phase also waits for its mock's re-approval. Phases 1 to 4 give a working Decisions page, and each later phase stands alone. A desktop timeline on the lane page could follow as its own phase. Phase 8a needs `Manifest` from app platform phase A1.

## Tests

- **Opening and snapshot.** Writes fail through the read handle, even after `PRAGMA query_only = 0`. Each open failure gets its message. The `SchemaGen` hash test. With everything in scope, `StatusOf` plus `AttentionFrom` match `Status` and `Attention` item for item. With 5,000 closed lanes the query count doesn't grow with history. An old closed lane whose PR is still read still shows its card.
- **Decisions.** Every attention kind maps to a card in exactly one group, and a paused lane doesn't. A lane with both `merge_ready` and `review` gets one card. Inside a group the longest-blocked card comes first. The red count is the first group's size. A worker's recommended option is never `checked`, and a kernel or judge one is. A PR read older than 15 minutes, or a failed one, caps a confidence bar at unknown. Every action maps to exactly one risk row. A worker question saying "high confidence, recommended" renders that quoted, with `RecBy` "worker" and confidence unknown. A judge verdict at `high` doesn't raise a delivering option above its checks and review. A kernel question shows no free-text box. A `merge_ready` card's merge link doesn't raise the card's risk bar. The merge rule recommends merge only when every fact holds, and each failing fact alone removes the recommendation and names what's missing. A clean review of an older head, a review that isn't `review-pr`, a run with no skill record, one should-fix finding, or the kernel's pre-delivery review alone each leaves no recommendation. An outstanding changes request alone leaves none too. Nits don't. Worker text never changes the rule's result. Send-back on a done lane is a `follow` with a note plus a steer round, medium, and an end-to-end test sees the worker run on the note. No `merge_ready` card shows on a failed or closed lane, nor on a following one unless (f) picks raising it there. A `failed` item, and a `dead`, `judge` or `unread` item on a done, closed, failed or cancelled lane, lands outside Blocking a lane, while a dead event blocks only when that event is one of `stalled`'s cases, so a dead `kernel.checked` on a verifying lane is blocking and a dead `kernel.thread_reply` on a following lane isn't. A verifying lane with both a dead `kernel.checked` and a dead event that doesn't stall it gets one blocking card and one Housekeeping card. A side-finding `judge` item lands in Housekeeping on any lane. A card whose facts all hold shows no recommendation until `merge_recs` has its row. With an open `merge_recs` row and a stale or failing PR read, or a review on the head that isn't clean, the card shows no recommendation, its kind line reads "PR green", and `Owes` doesn't name the merge. The "no longer follows" fact is tested only if (f) picks ending following.
- **Merge recommendations.** One `merge_recs` row per lane and head where the rule first holds. Each outcome row in the table is read correctly, and a revert or `-fixes` lane within 14 days of the merge turns a merged one wrong. A steer other than send-back, a CI or conflict round's new head, and your own push each leave the row outside accuracy. A revert found on the base branch after the lane closed counts. Every row is in exactly one Admin bucket, and the counts match the rows. If (f) picks raising `merge_ready` on a followed lane, a send-back steer that carries the row's `MergeRec` reads sent back, and a plain steer on the same lane reads steered.
- **Actions.** Answering question A after chat answered it and the worker asked B is rejected, and B stays open. A pause on a lane that parked meanwhile is rejected. An old leader disables buttons. Two quick clicks and a retry make one event. Every button is a command whose `lane.Table` rule has actor `Captain`, or is Steer or Redrive. The discard step names the branch and worktree. An end-to-end test in `cmd/ak` answers a question and sees the lane requeue and run.
- **Memory.** Forget archives, restore brings the text back under a new id, and nothing is deleted. `TestRestoreWorkerNote`: restoring a forgotten worker note brings it back unreviewed, still the worker's and quoted, rated medium, and absent from the next brief until confirmed. An edit after a revise or a tier change from the CLI is refused and changes nothing. A worker using the note doesn't trip the guard.
- **Security and escaping.** Missing or wrong credentials, `Host` or `Origin` get 403 and insert nothing. A server with the cookie can read but not act. `-open` puts no token in argv. Hostile text (`<script>`, `javascript:`, markdown, ANSI) renders escaped inside `blockquote.untrusted` everywhere. A lint fails any template using `template.HTML`.
- **Status.** With no ping for 5 seconds the strip turns amber, and after 30 it reads "offline", the dark banner shows and the buttons go off. A heartbeat older than `StuckAfter` reads "supervisor stuck" in amber, and no heartbeat reads "last tick unknown". Nothing red shows outside a blocking card, its count, column or badge. Each banner shows for its state on every page.
- **Small screens.** Every page has the viewport tag. No page scrolls sideways at any width from 320 to 1440 px, and at 320 and 390 px every control and link is at least 44 px tall, with no padded link covering another. Above the phone breakpoint, card-title links and links in tables are still at least 44 px tall. A CSS lint fails a `:hover` rule that changes `display` or `visibility`. At a phone's width the board's columns stack into one list. Every lane lands in exactly one column or the folded list, never both: a closed lane whose PR merged is under merged, a verifying lane with a dead `kernel.checked` is under blocked on you, a following lane with a dead review-thread reply is under PR open, a lane you paused is under stopped by you, a failed lane is under stopped by you / cleanup with a grey badge, and a lane whose question the judge holds is under review. The lane page shows exactly the buttons `lane.Table` allows for its state. With follow off on a repo that sets `judge.forge`, a delivered lane sits under PR open while its PR is open and moves to merged once a read says `MERGED`. Without `judge.forge` nothing reads its PR, so it stays where its lane state puts it.
- **The tick.** A wrapping driver fails on any write or `BEGIN IMMEDIATE` through the read handle.

## Out of scope

Remote access, more than one user, a phone channel, editing repo settings or presence mode, and a dismiss button for cards (a card leaves when its cause clears). A goal key for grouping lanes waits for a second app that needs it.

## Risks

- **Changing `Status` touches chat.** `Status` keeps its output, and the snapshot test checks it item for item.
- **Bars can look more certain than they are.** Each one shows its reason, and "unknown" is a real level.
- **Any local server the browser visits can read the pages.** It can't act without the header secret.
- **Scope creep.** Lane actions stay limited to captain commands that already exist, and memory actions to the ones `ak memory` has, plus restore.

## Open questions

- **Phone access.** Should `ak dash` accept a named tunnel host (an explicit `-host`), or should phones stay on SSH forwarding? Blocks no phase.
- Should the supervisor record each notification's outcome, and the event id and failure on an effect row, so the outbox can say "delivered" or "failed"? Blocks no phase, since Admin says "delivery unknown" until then.
- Should presence move onto the event path so the dashboard can change it? Blocks no phase, since presence stays read-only.
- Should `ak status` render from the same snapshot as the page? Blocks no phase.

The user has settled three rules this spec follows. Done, closed and failed lanes never count as blocking. Red means only that you are blocking something. A merge recommendation comes only from a clean `review-pr` round on the current head. The lettered items below keep their letters so earlier references hold. (a) is settled and (e) is closed as not applicable. The rest are user decisions pending, and each has a recommendation.

- **(a) Failed lanes as blocking.** Settled by the user: done, closed and failed lanes never count as blocking. Nothing here is open, and the letter stays so earlier references hold.
- **(b) The merge recommendation on a followed lane.** Open only if (f) picks raising `merge_ready` on a followed lane. Today no `merge_ready` item sits on a `following` lane (see Who owes the next move). Under that option the question is whether the card shows the recommendation while the kernel still follows and answers the PR. Blocks phase 7b. Recommendation: show the facts and the recommendation, and say "the kernel is still following this PR", since under that option the item is raised only when the rule holds. Under the other option of (f), (b) is dropped.
- **(c) R2's scope.** Blocks phase R2. Whether the PR review lane may post its findings on the PR, how many rounds it gets, and whether it turns following on. Recommendation: it doesn't post (findings go to the dev lane only), it shares the lane's fix-round budget, and it requires following, since only a followed lane sends findings back.
- **(d) Steers unrelated to quality.** Blocks phase 7b. Whether a steer after the recommendation counts as wrong even when it only adds scope. Until it's decided, only a send-back from the merge card counts as wrong, and other steers are recorded as "steered", outside accuracy. Recommendation: keep it that way.
- **(e) Send-back on a failed lane's `merge_ready` card.** Closed as not applicable. A failed lane never gets a `merge_ready` item, since `judgeItem` drops `ci_green` on a failed lane (`internal/supervisor/forge.go:662`). A failed lane's card offers Retry, with a note box that queues a steer for the next run.
- **(f) How a followed lane gets `merge_ready`.** Blocks phases 7b and R2, and phase 6 only for the PR open card's text under its first option. As written the rule can't show on a followed lane (see the merge recommendation). Options: raise `merge_ready` on a followed lane when the rule holds, as the skill pipeline's P7(a) proposes, and drop (b). Or end following once a review round comes back clean, and add "the kernel no longer follows the PR" as a fact. That option works only on repos that set `judge.forge`, since otherwise nothing reads the PR of a lane that isn't followed (`internal/supervisor/forge.go:77-82`). Recommendation: raise it on the followed lane. Ending following would stop the kernel answering new review comments and red CI on a PR you haven't merged yet. The first option also changes `Owes`, which skips `merge_ready` on a following lane (`internal/dash/owes.go:37-38`): it must return "you", with the wording of the `Owes` delta under Decisions, or the lane sits under PR open with nothing owed by you. The Lanes card under PR open then reads "you · PR ready to merge" when the card shows the recommendation (an open `merge_recs` row and every fact holding on this render) and "you · PR green, see the merge facts" otherwise if (h) takes the `Owes` delta, with the badge to its card, as a done lane's does. This option opens (b), and the other drops it.
- **(g) Which document owns the merge rule and its data.** Blocks phases 7b and R1 to R3. This spec or [skill-pipeline.md in PR 310](https://github.com/venkatsowrirajan/agent-kernel/pull/310), with the differences listed under the merge recommendation. Recommendation: the skill pipeline owns the rule and the data, since it designs the review loop the rule rests on, and this spec keeps the card and Admin's view of it.
- **(h) The forge tier's `recommend_merge` verdict action in chat and `show_lane`.** Blocks phase 6 only for the owes wording on a `merge_ready` lane. The verdict action itself shows on no dashboard surface. A `ci_green` verdict carries `recommend_merge` (`internal/supervisor/forge.go:557-560`, `docs/checks-and-review.md:123`) with no PR review behind it. The question is whether that action changes where chat and `show_lane` still show it. The skill pipeline asks the same as its P2. It also covers whether `Owes`, the Lanes card and a `merge_ready` card's kind line stop saying "ready to merge" on green CI alone, as the `Owes` delta under Decisions proposes. Phase 6 builds that wording. Options: keep it there, or drop it and say "no PR review on this head", and the same for the owes wording. Recommendation: drop it, so "recommend merge" means the same everywhere, and take the `Owes` delta. The gating differs between phases today: 3b builds the merge card's kind line to the current spec and changes it with (h), while phase 6 waits on (h) for the owes wording. Whether both should wait or both follow the current spec is also the user's call.
- **(i) A dead event that doesn't stall its lane.** Whether it gates phase 6's owes wording for such a lane is open too. It blocks no other phase. Should a dead event whose lane keeps working, such as a review-thread reply that didn't post on a following lane, count as blocking, and should `Owes` say "you" for it? The spec draws it grey in Housekeeping, while `Owes` says "you" for any dead event (`internal/dash/owes.go:35-36`), so the Lanes card reads "you" while the card says the lane doesn't wait on it. Recommendation: keep it grey, since the lane isn't waiting on you, and the card's Redrive is one tap away. `Owes` then names the lane's usual party, with the dead event in its badge. A sub-question stays open too: whether (i) also covers phase 7's Admin Workers owes column, since `Owes` returns "you" for a running follow-round lane with a dead `kernel.thread_reply` (`internal/dash/owes.go:35-36`).
- **(j) Unresolved review threads in the merge rule.** Blocks phase 7b. Whether "no open question, no open steer and no failed gate" also requires that the PR has no unresolved review threads. Today an unresolved thread with no changes request doesn't fail any fact. Recommendation: count an unresolved thread as open, since a reviewer's comment the kernel hasn't answered shouldn't sit under a merge recommendation.
- **(k) A shadow period for merge recommendations.** Blocks phase 7b. VISION.md says every model-driven step ships in shadow first (`VISION.md:39`). The rule itself is no model call, but it rests on a model's review. Should 7b first record `merge_recs` rows without showing any recommendation, for a stated period, before it shows them? A sub-question stays open too: whether (k) also gates R2's automatic review lanes, which today's R2 row doesn't list. Recommendation: yes, with a stated shadow period, so Admin's accuracy count exists before any card shows a recommendation. While any lane may run unconfined, with no sandbox built ([#10](https://github.com/venkatsowrirajan/agent-kernel/issues/10)) or with `AK_SANDBOX=off`, a worker runs as your OS user and can write `ak.db` (`README.md:70`), so R3's skill record and R1's stored findings keep out worker text by design, not by a boundary a worker can't cross.
