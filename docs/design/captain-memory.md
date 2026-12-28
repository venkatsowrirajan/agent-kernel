# Captain memory

**Status:** Proposed. Nothing here is built. Its prerequisites, workspaces, `captain_sessions` and the Copilot `userPromptSubmitted` hook, shipped. Line references below date from when it was written and may have drifted.
**Author:** vsowrirajan

A captain session can be purged on a schedule and replaced by a fresh one, on any harness, without
losing what matters. Three changes make that safe:

1. **A `captain` memory scope** for standing rules only the captain follows. Workers never load it.
   User notes stay the rules for everyone, captain and workers alike.
2. **Open records next to todos.** `captain_todos` gains a `kind` (`todo`, `decision`, `finding`,
   `raise`), so decisions being formed, unfiled findings and trade-offs to raise live in the store
   and not only in a chat.
3. **A seal, then one digest.** Before a purge the captain files its open records and calls
   `seal_captain`. The kernel checks the seal with rules and refuses a purge without a fresh one. The
   next session calls `resume_captain` and gets one digest: rules, the last session's handoff, open
   records with provenance and freshness, and bearings.

No model call is added. The model's part is what only it can do, writing down what's in its chat.
The kernel checks that a save happened and is current. It can't prove the save is complete, and the
digest says so.

## Why

The captain is the assistant session that drives the kernel. Long sessions bloat, and compaction
drops detail at a moment nobody picks. The user wants to restart on a schedule instead, and come
back to a captain that knows the standing rules, the open work, the decisions in flight and how to
resume. Today a fresh captain gets some of that and loses the rest.

## What exists today

- **Memory has three scopes, all written for workers' briefs.** `user`, `workspace` and `repo`
  (`internal/memory/memory.go`, [memory](../memory.md)). `Load` reads the user's active notes
  for every brief (`internal/memory/brief.go`), and `Section` lists them under "From the user".
  The user budget is 6000 bytes by default (`AK_MEMORY_USER_BUDGET`). A note saved through the
  captain's tools counts as the user's. There's no `captain` scope.
- **The captain sees user notes in two places.** MCP instructions at server start, capped at 4096
  characters (`internal/captain/mcp.go:22`, `:262`), and the SessionStart hook's
  `ak session-context`, capped at 9000 (`internal/captain/session.go:9-21`). The routing
  instructions take 2757 of the 4096, so MCP instructions have room for about 1300 bytes of notes.
- **The user's rules aren't in the kernel.** On the user's machine the kernel holds no user notes.
  Their standing rules live in Copilot Memory, `~/AGENTS.md` and `~/write-like-me.md`. A Claude
  Code or agy captain sees none of Copilot Memory and may not load `~/AGENTS.md`. The kernel
  already points at a rules file instead of copying it: a worker's brief names
  `$WRITE_LIKE_ME_RULES` or `~/write-like-me.md` (`voiceRule` in `internal/devlane/brief.go`),
  and every adapter passes that variable through (`internal/adapter/claude/env.go:21`,
  `internal/adapter/copilot/copilot.go:39`, `internal/adapter/agy/agy.go:37`).
- **Captain state that survives a restart.** Lanes, decisions and attention items
  (`internal/store/schema.sql:49`, `:130`, `:287`). Presence, away windows and mandates with the
  user's own words (`schema.sql:304-328`). Captain todos with a blocker the kernel resolves from
  lane and forge state (`schema.sql:3-10`, `internal/store/todos.go:41-82`). `bearings` reads lanes,
  calls, memory, landed work and todos in one read transaction (`internal/bearings/bearings.go:70`,
  `:100-131`), but not presence, away windows or mandates. `catch_up`
  says what changed since the last look (`internal/captain/catchup.go:163`, todos at `:132`).
- **What doesn't survive.** Anything only in the chat: a decision being formed with the user, review
  findings not yet filed, trade-offs to raise, and which session was the captain. The `stow` skill
  sweeps a chat into notes and todos after a yes from the user
  (`plugins/agent-kernel/skills/stow/SKILL.md:9-14`, `:170-174`). Its receipt says whether the session
  is safe to reset (`:191-192`), but nothing checks that it ran.
- **Captain sessions.** The `captain_sessions` table keeps the 20 most recently seen captain
  sessions with their harness session id and a resume command, which bearings and catch-up print
  ([bearings](../usage.md#bearings-snapshot)). This design uses its row id and doesn't redesign it.

firstmate, another agent supervisor, already restarts its mates this way. Its restart script runs
a PERSIST phase first: each mate is asked to record every open item it holds only in conversation,
and the restart waits for that mate's own answer, never a wall clock (`bin/fm-secondmate-restart.sh`,
header and phase A). Its session-start script rebuilds the whole state in one ordered digest
instead of many reads (`bin/fm-session-start.sh`, header). We keep both ideas. We drop the parts
that rely on the supervisor typing into the mate's chat, since the kernel can't type into the
user's assistant.

## Decisions

### 1. Where standing rules live

**Decision.** The kernel's memory is the one store every harness's captain loads. Rules split by
who follows them:

| scope | who loads it | holds | budget (bytes) | default tier |
|---|---|---|---|---|
| user | every worker and the captain | rules for everyone, like "PR descriptions follow ~/write-like-me.md" or "at most about 1000 changed lines per PR" | 6000 (the default since #335, unchanged here) | pinned |
| captain (new) | the captain only | rules for the captain, like "ask before any invasive action", "never send Slack without approval", "show URLs as plain text", "review order: correctness, robustness, scale, speed" | 2500 | pinned |

A rule longer than a note stays in the user's own file, and the note points at it, the way the
brief already points at `~/write-like-me.md`. The kernel never reads `~/AGENTS.md` or calls Copilot
Memory, and never edits either. Moving rules in is a one-time sweep: `stow` gains a rules pass that
lists the standing rules the captain can see in its context, proposes `user` or `captain` notes for
them, and writes only after a yes. The user then trims the copies in their own files, or replaces
them with one line saying agent-kernel holds their standing rules.

Until this scope exists, the rules the captain acts on before `submit_task` or a merge (routing,
delivery, base, review or merge policy) live as user or repo notes. Workers rarely reinforce them,
so an aging repo note ages out after 90 days
(`internal/memory/memory.go:683`). `stow` and the memory skill propose pinning any such
note that isn't pinned, with `confirm_memory` and `tier: pinned`, after the same yes as their other
writes.

**Why 2500.** Session context is capped at 9000 characters. The header and routing rule take about
2900. When this was written, user notes took up to 3000 and the resume pointer about 250, which left
about 2850, so 2500 kept a margin. Since #335 the user budget is 6000, so a full user budget and the
resume pointer come to about 9150 with the header, over the 9000 cap, before any captain notes. How
to split the room between user and captain notes is an open question for this design. `fitNotes`
(`internal/captain/memory.go`) already cuts cleanly with a "call list_memory" line, so an over-full context drops notes, not
the routing rule. MCP instructions stay as they are: routing text and user
notes, never captain notes, since only about 1300 bytes are free there. They gain one line telling a
new captain to call `resume_captain`. A harness with no session hook, like agy, gets captain rules
only through `resume_captain`.

**Trade-off.** During the move a rule can sit in two places, and Copilot Memory may drift from the
kernel. The kernel can't see the drift. The digest says "these are agent-kernel's rules. If your
harness remembers a different one, ask the user." The split also means 8500 bytes of rules in all,
without adding a byte to any worker's brief. Raising the user budget instead would cost every brief.

### 2. Save, seal, then purge

**Decision.** A purge waits for a seal from the session being purged. The flow:

1. **Trigger.** The user's scheduler sends the captain "stow for handoff", or the user says it. The
   harness's own scheduler is the only thing that can type into the chat. The kernel adds no timer.
2. **Save.** `stow` in handoff mode files what lives only in the chat:
   - open work as `todo` records (as today),
   - a call being formed with the user as a `decision` record: the question, options so far and
     the user's last word,
   - a review finding not yet filed as a `finding` record. Filing it outward stays with the user,
   - a trade-off or question to put to the user as a `raise` record.
   Memory notes still need the user's yes. When the user is away, a rule the captain would have
   proposed becomes a `raise` record ("ask whether to save ...") instead of a note.
3. **Seal.** The captain calls `seal_captain` with a summary of at most 1000 bytes, the ids of the
   open records it vouches for, or `nothing_open`.
4. **Purge.** A wrapper or the user runs `ak captain rotate -check`. It exits 0 only for a valid
   seal and prints the command that starts a fresh session on the same harness and the old
   session's resume command, both from `captain_sessions`. The kernel never kills, starts or deletes
   a captain session, and the old transcript stays where the harness keeps it.

`seal_captain` checks only what rules can decide:

- the caller is a known captain session in `captain_sessions`,
- the summary passes the same text and secret checks as todos (`internal/captain/todos.go:45-54`),
- every vouched id is an open record whose `session_id` (filer) or `updated_by` (last writer) is
  this session,
- `nothing_open` and a non-empty list aren't both set, and one of them is.

Events can't serve as the mark. On main, `AddTodo`, `DoneTodo` (`internal/captain/todos.go:60`,
`:131`) and memory `Add`, `Forget`, `Confirm` and `Revise` (`internal/captain/memory.go:415-518`)
write rows with no event, and `sealed_at` is in whole seconds, so a write in the seal's second
would tie. So every captain write bumps one counter, `captain_mark` in `meta`
(`internal/store/schema.sql:296`), in the same transaction as the row it writes: todo add, update
and done, and memory add, forget, confirm and revise. The seal stores the counter. `rotate -check`
voids the seal when the counter is past it, and names the newest captain-written row. Read-only
calls and `seal_captain` itself don't bump it. Until writes carry the session, any captain
session's write voids the seal, which errs toward sealing again. A session that ends without a seal
(crash, closed terminal, compaction) leaves no seal, and the next digest says so.

```sql
CREATE TABLE captain_seals (
  id INTEGER PRIMARY KEY,
  session_id INTEGER NOT NULL,             -- captain_sessions.id
  sealed_at INTEGER NOT NULL,
  mark INTEGER NOT NULL,                   -- captain_mark at the seal
  summary TEXT NOT NULL,                   -- the session's words, quoted on read
  records TEXT NOT NULL DEFAULT '[]',      -- JSON ids of the open records it vouched for
  nothing_open INTEGER NOT NULL DEFAULT 0,
  away_id INTEGER NOT NULL DEFAULT 0,      -- the away window open at the seal, if any
  taken_by INTEGER NOT NULL DEFAULT 0,     -- the captain_sessions.id that resumed from it
  taken_at INTEGER NOT NULL DEFAULT 0
)
```

**The digest.** `resume_captain` builds one digest in one read transaction, reusing
`bearings.Snapshot` and reading the away tables itself, since bearings doesn't:

1. rules: captain notes, then user notes, each with provenance (Decision 4),
2. the last session: the newest `captain_sessions` row other than the caller (the caller records
   its own row first), its harness, when it sealed or that it didn't, its resume command, its
   summary quoted,
3. open records by kind (`decision`, `raise`, `finding`, `todo`), quoted, each with its freshness
   flags,
4. presence and the away mandate: the open away window, if any, with the mandate in the user's own
   words, quoted (`schema.sql:304-328`),
5. bearings: Your call, Recently landed, Underway, Next,
6. what to do first: read decisions and raises back to the user before acting on them.

It marks the seal taken by the calling session, so a second fresh session sees "taken by session N
at T" and the same records. The SessionStart hook (Claude Code) and the `userPromptSubmitted` hook
(Copilot CLI, from the lane fixing that) carry captain and user notes plus one line pointing at
`resume_captain`. MCP instructions carry only that pointer on top of what they hold today. The
full digest stays a tool call, since it can outgrow a hook's cap.

**Trade-off.** The kernel proves a save happened after the session's last write. It can't prove
the save is complete, because only the model has read the chat. firstmate's gate has the same
limit: the mate's answer is the gate. A scheduled rotation with no valid seal is skipped and the
old session keeps running, so context keeps growing until the user looks. We take bloat over loss.

### 3. Captain knowledge stays apart from worker notes

**Decision.** Yes, captain knowledge is separate. It splits by lifecycle:

- **Lasting rules** go in the `captain` memory scope. They reuse memory's tiers, budgets, secret
  check, dedupe and archive. `Load` and `Section` never read the scope
  (`internal/memory/brief.go:20-38`, `:61-94`), so no worker brief can carry it. `remember` stays
  repo-only, and `Add` refuses `captain` from a worker the way it refuses `user`
  (`memory.go:379-382`). `ak memory` refuses changes inside a worker's run, as today.
- **Open records** go in `captain_todos` with a `kind`. They're open until done, like todos, and
  don't age out like notes. Workers never see `captain_todos`.

```sql
ALTER TABLE captain_todos ADD COLUMN kind TEXT NOT NULL DEFAULT 'todo';  -- todo|decision|finding|raise
ALTER TABLE captain_todos ADD COLUMN ref TEXT NOT NULL DEFAULT '';       -- lane id or PR URL it is about
ALTER TABLE captain_todos ADD COLUMN session_id INTEGER NOT NULL DEFAULT 0;  -- the session that filed it
ALTER TABLE captain_todos ADD COLUMN updated_by INTEGER NOT NULL DEFAULT 0;  -- the session that last changed it
ALTER TABLE captain_todos ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory ADD COLUMN session_id INTEGER NOT NULL DEFAULT 0;     -- the captain session that saved it
```

`ref` is what a record is about, and `blocker` stays what it waits on. A decision about lane `l9`
isn't blocked by `l9`. `add_todo` gains `kind` and `ref`, and `list_todos` filters by kind. Existing
rows are `todo` with no ref, so today's lists and catch-ups don't change.

**With workspaces.** Captain notes stay global, like user notes (`docs/design/workspaces.md:270`).
Records and seals gain `workspace_id` when workspaces land, and a bound session's digest shows its
workspace's records and seal, plus unscoped ones. Workspace notes reach workers
(`workspaces.md:124-141`), so captain-only material never goes there.

**Trade-off.** A third place to look, next to user notes and todos. We could store open records as
perishable notes instead, but notes age out on a clock and user and repo notes reach briefs. A
decision nobody closed would vanish in 7 days. Todos already have the right lifecycle and a
blocker the kernel resolves.

### 4. Provenance, freshness and what a stale note can't do

**Decision.** Every item in the digest shows where it came from and how current it is, from stored
fields only:

| field | shown as | from |
|---|---|---|
| source | "you", "filed by session 14 on copilot, updated by 15", or "worker in lane l3, confirmed by you" | `memory.source`, `session_id`, `updated_by`, `lane_id` |
| age | "saved 12d ago, confirmed 2d ago" | `created_at`, `reinforced_at` or `updated_at` |
| ref state | "lane l9 closed since filed", "PR merged since filed" | `ref` joined to `lanes` and `forge_prs`, as `ListTodos` does for blockers |
| vouched | "vouched for at seal 7" or "filed after the last seal" | `captain_seals.records` |
| harness | "the last session didn't seal: anything only in its chat is lost" | no seal for the newest `captain_sessions` row other than the caller |

Rules that keep a stale or wrong record from steering a fresh captain:

- **Kernel state outranks records.** A record whose `ref` changed after it was filed is flagged and
  shown next to the current lane or PR state. A record is never shown as current fact.
- **The user outranks a session.** Rules come only through `add_memory` and need the user's yes
  under `stow`. A record a session filed is labeled with that session, quoted behind `| ` like
  worker notes (`docs/memory.md:20`), and never becomes a rule without a yes.
- **Records carry no authority.** A `decision` or `raise` record is read back to the user before
  anything acts on it. Outward actions still need the user's word, as today. Record text never
  feeds a kernel `next:` line or advice.
- **Old records are flagged, not dropped.** A `decision`, `finding` or `raise` record not updated
  for 7 days is flagged "old: check it still holds". The kernel never closes a record on its own,
  since it's the user's open work. Today only an aging repo note can go stale
  (`internal/memory/memory.go:717-720`, `brief.go:98-111`), so captain notes get a new label: a
  `captain` note unconfirmed for `StaleDays` (30, `memory.go:65`) shows "unconfirmed for 30 days:
  check it still holds". It stays pinned and never archives. `widest()` reserves that label's width
  for every active captain note, so `fitNotes` stays within budget when a note turns stale.

**Trade-off.** The kernel can't tell whether a record's words are still true, only whether what it
points at moved. A record with no `ref` gets only its age. The digest is longer for the labels.
Fewer, clearer records beat a long list nobody trusts.

### 5. Accept/resist check against VISION.md

| VISION.md asks | here |
|---|---|
| Move unambiguous bookkeeping into deterministic code | The seal checks, the void rule, freshness flags and the digest are Go and SQL over the store. |
| Rules first, models where the rules run out | No model call is added. The model writes down its chat because only it has read the chat. The kernel checks the result's shape and currency with rules. A model that summarizes the transcript is rejected below. |
| Worker text is data | Records and seal summaries can quote what workers wrote, so they're quoted on read, never in worker briefs, never in the kernel's advice or `next:` lines. Freshness comes from `ref` and timestamps, never from parsing record text. Worker notes still need the user's confirmation, and a session can't confirm one by filing a record about it. |
| Survive a restart at every external call | Records and seals are rows. The digest reads one snapshot. A crash between seal and purge leaves a valid seal, and one before the seal leaves none, which the digest reports. |
| Leave outward actions and deletes with the user | `finding` records are never filed outward by the kernel. The kernel never kills a captain or deletes a transcript. A purge only starts a fresh session, and the old one stays resumable. |
| Don't hide a missing safeguard | The digest says a seal can't prove completeness and names an unsealed session. |
| Resist a model call where a rule decides | A judge deciding whether a session is "safe to purge" would be one. Seal validity is a rule. |

It aligns. One thing to watch: `add_memory` from the captain counts as the user's word
(`memory.go:394-396`), so a captain model could save a rule the user never said. `stow` asks for a
yes, and `memory.session_id` makes the saving session visible in the digest, but the kernel can't
tell the user's words from the model's on its own MCP connection. That gap exists today and stays
documented in `docs/memory.md`.

## Rollout

Each phase is one PR of at most about 1000 lines, tests included.

| | Work | Main tests | Needs |
|---|---|---|---|
| 1 | `captain` memory scope: `Add`, `List`, budget 2500, worker refusal, `memory.session_id`, the "unconfirmed for 30 days" label and its `widest()` width. Session context lists captain notes before user notes. MCP instructions add only the `resume_captain` line. | A worker brief is byte-identical with captain notes present. `remember` and worker `ak memory` refuse the scope. Session context stays under 9000 with both budgets full and every captain note stale. | nothing |
| 2 | Open records: `kind`, `ref`, `session_id`, `updated_by`, `updated_at` on `captain_todos`, `add_todo` and `list_todos` args, ref freshness flags, kinds grouped in `bearings` and `catch_up`. | Old rows read as `todo` and old JSON is unchanged. A ref to a lane that closed after filing is flagged. Record text never reaches a `next:` line. | nothing |
| 3 | `captain_seals`, the `captain_mark` counter bumped by every captain write, `seal_captain`, the void rule, `ak captain rotate -check` and its exit codes. | Each refusal. Every captain write after the seal voids it, including one in the same second, and a read doesn't. A crash before the seal leaves none. | `captain_sessions` |
| 4 | `resume_captain` digest, taking a seal, the hook and instruction pointer, `stow` handoff mode and rules pass, `docs/memory.md` and `docs/setup.md`. | One snapshot builds the digest. A second session sees "taken by". An unsealed session is named. Skill text matches the tools. | Copilot hook fix, phases 1 to 3 |
| 5 | `workspace_id` on records and seals, the bound session's digest. | A bound session sees only its workspace's records and the unscoped ones. | workspaces phase 8 |

## Out of scope

- A kernel-side scheduler that types into the chat. The harness's scheduler or the user starts a
  rotation.
- Reading, syncing or editing `~/AGENTS.md`, `~/write-like-me.md` or Copilot Memory.
- Summarizing a transcript with a model.
- Deciding which harness the next captain runs on. `captain_sessions` records it, and the user picks.

## Alternatives

- **A model reads the old transcript and writes the handoff.** It would run after the chat is gone,
  so nobody could correct it, and transcripts hold worker text that would lose its quoting. The
  formats differ per harness too. Rejected.
- **Open records as perishable notes.** Wrong lifecycle, and user and repo notes reach briefs
  (Decision 3).
- **Raise the user budget to fit captain rules.** It costs every worker brief, and workers don't
  need "never send Slack without approval".
- **A seal that needs the user's yes.** It breaks scheduled rotation while the user is away. Notes
  still need a yes. Records don't, since they carry no authority.

## Open questions

- Should a scheduled rotation with no valid seal raise an attention item? It would need a kind that
  isn't about a lane (`internal/supervisor/attention.go` picks kinds by lane state). For now
  `rotate -check` reports it to whatever ran it.
- Copilot's cap on hook context isn't known yet. If it's below 9000, the captain budget or the
  routing text has to shrink for Copilot. The hook-fix lane should measure it.
- Should captain writes carry the session in the `captain_mark` bump, so only the sealing session's
  own writes void its seal? That's a small change once `captain_sessions` lands.
