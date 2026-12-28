# Captain memory

**Status:** Proposed. Nothing here is built. Its prerequisites (workspaces, `captain_sessions` and the Copilot `userPromptSubmitted` hook) shipped.
**Author:** vsowrirajan

The user wants to purge the captain session on a schedule and start a fresh one, on any harness, without losing what matters: the standing rules, the open work, the decisions in flight and how to resume. Long sessions bloat, and compaction drops detail at a moment nobody picks. Today a fresh captain gets lanes, decisions, todos and bearings back from the store, but anything that lived only in the chat is lost.

Three changes make a purge safe:

1. **A `captain` memory scope** for standing rules only the captain follows. Workers never load it.
2. **Open records next to todos.** `captain_todos` gains a `kind` (`todo`, `decision`, `finding`, `raise`), so calls being formed, unfiled findings and trade-offs to raise live in the store.
3. **A seal, then one digest.** Before a purge the captain files its open records and calls `seal_captain`. The kernel checks the seal by rule and refuses a purge without a fresh one. The next session calls `resume_captain` and gets one digest.

No model call is added. The model writes down what's in its chat, since only it has read the chat. The kernel checks that a save happened and is current. It can't prove the save is complete, and the digest says so. We borrow two ideas from firstmate, which restarts its mates the same way: persist open items before the restart and wait for the mate's own answer, and rebuild state in one ordered digest.

## Decisions

### 1. Where standing rules live

The kernel's memory is the one store every harness's captain loads. Rules split by who follows them:

| scope | loaded by | budget (bytes) | tier |
|---|---|---|---|
| user | every worker and the captain | 6000 | pinned |
| captain (new) | the captain only | 2500 | pinned |

A rule longer than a note stays in the user's own file and the note points at it, the way briefs point at `~/write-like-me.md`. The kernel never reads or edits `~/AGENTS.md` or Copilot Memory. Moving rules in is a one-time `stow` rules pass that proposes `user` or `captain` notes and writes only after a yes. Until the scope exists, rules the captain acts on before a submit or a merge live as user or repo notes, and `stow` proposes pinning them so they don't age out.

Session context is capped at 9000 characters, and the header and routing rule take about 2900. With the user budget at 6000 since #335, a full user budget already goes past the cap before any captain notes, so how to split the room is still open. `fitNotes` cuts cleanly, so an over-full context drops notes, never the routing rule. MCP instructions keep only routing text and user notes, plus one line pointing at `resume_captain`.

### 2. Save, seal, then purge

1. **Trigger.** The user's scheduler sends "stow for handoff", or the user says it. The kernel adds no timer, since only the harness can type into the chat.
2. **Save.** `stow` in handoff mode files open work as `todo`, a call being formed as `decision` (question, options so far, the user's last word), an unfiled review finding as `finding`, and a question for the user as `raise`. Notes still need a yes, so while the user is away a proposed rule becomes a `raise`.
3. **Seal.** `seal_captain` takes a summary of at most 1000 bytes and either the ids of the open records it vouches for or `nothing_open`.
4. **Purge.** `ak captain rotate -check` exits 0 only for a valid seal and prints the commands for a fresh session and for resuming the old one. The kernel never kills, starts or deletes a captain session.

The seal checks only what rules can decide: the caller is a known captain session, the summary passes the todo text and secret checks, every vouched id is an open record this session filed or last changed, and exactly one of `nothing_open` and a list is set. Every captain write (todo add, update and done, memory add, forget, confirm and revise) bumps a `captain_mark` counter in `meta` in the same transaction, and the seal stores it. A write after the seal voids it. Events can't do this job, since those writes raise none and timestamps are whole seconds.

`resume_captain` builds the digest in one read transaction: captain then user notes with provenance, the last session (harness, seal or no seal, resume command, quoted summary), open records by kind, presence and the away mandate in the user's own words, bearings, and a reminder to read decisions and raises back to the user before acting. It marks the seal taken, so a second fresh session sees who took it.

If a scheduled rotation has no valid seal, it's skipped and the old session keeps running. We take bloat over loss.

### 3. Captain knowledge stays apart from worker notes

Lasting rules go in the `captain` scope, reusing memory's tiers, budgets, secret check, dedupe and archive. `Load` and `Section` never read it, so no worker brief carries it, and `Add` refuses it from a worker as it refuses `user`. Open records go in `captain_todos`, since they stay open until done and don't age out the way notes do. A decision nobody closed would vanish from a perishable note in 7 days. `captain_todos` gains `kind`, `ref` (the lane or PR a record is about, unlike `blocker`, what it waits on), `session_id`, `updated_by` and `updated_at`, and `memory` gains `session_id`. Existing rows read as `todo`, so today's lists don't change.

Captain notes stay global, like user notes. Records and seals gain `workspace_id`, and a bound session's digest shows its workspace's records plus unscoped ones. Workspace notes reach workers, so captain material never goes there.

### 4. Provenance, freshness and what a stale record can't do

Every digest item shows where it came from (you, a session on a harness, or a worker you confirmed), its age, whether its `ref` moved since it was filed, and whether the last seal vouched for it. All of it comes from stored fields, never from parsing record text.

- **Kernel state outranks records.** A record whose ref changed is flagged and shown next to the current lane or PR state.
- **The user outranks a session.** Rules come only through `add_memory` with the user's yes. A record a session filed is labeled with that session and quoted.
- **Records carry no authority.** A `decision` or `raise` is read back to the user before anything acts on it, and record text never feeds a `next:` line.
- **Old records are flagged, not dropped.** A record not updated for 7 days shows "old: check it still holds". A captain note unconfirmed for 30 days shows "unconfirmed for 30 days" but stays pinned.

### 5. Checked against VISION.md

It fits. The seal checks, the void rule, the freshness flags and the digest are Go and SQL. Records are quoted on read and never reach worker briefs or kernel advice. A crash before the seal leaves none, and the digest says so. The kernel files nothing outward and deletes no transcript. A judge deciding whether a session is safe to purge would be a model call where a rule decides, so seal validity stays a rule. One gap stays as it is today: `add_memory` from the captain counts as the user's word, so a captain model could save a rule the user never said. `memory.session_id` makes the saving session visible.

## Rollout

Each phase is one PR of about 1,000 lines or less.

1. The `captain` scope, its budget and worker refusal, `memory.session_id`, the stale label, and captain notes in session context. A worker brief stays byte-identical.
2. Open records: the new `captain_todos` columns, `add_todo` and `list_todos` args, ref freshness flags, kinds in bearings and catch-up.
3. `captain_seals`, the `captain_mark` counter, `seal_captain`, the void rule and `ak captain rotate -check`.
4. `resume_captain`, the hook and instruction pointer, `stow` handoff mode and rules pass, and the docs.
5. `workspace_id` on records and seals.

Out of scope: a kernel scheduler that types into the chat, syncing `~/AGENTS.md` or Copilot Memory, a model summarizing the transcript (it would run after the chat is gone, so nobody could correct it), and picking the next captain's harness.

## Open questions

- How to split session context between user and captain notes now that the user budget is 6000.
- Should a rotation skipped for lack of a seal raise an attention item? It would need a kind that isn't about a lane.
- Copilot's cap on hook context isn't known. If it's under 9000, the captain budget or the routing text shrinks for Copilot.
- Should only the sealing session's own writes void its seal? That needs writes to carry the session.
