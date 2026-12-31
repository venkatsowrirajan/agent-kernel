# Memory

Workers start each task knowing nothing of past tasks.
The kernel keeps notes in `ak.db` under `AK_HOME`, never in your repo.

## Scopes

- **User notes:** your preferences and standing rules, for every repo.
- **Workspace notes:** for repos in one named [workspace](repos.md#workspaces). Only its lanes get them.
- **Repo notes:** build and test steps, gotchas, conventions, and submission rules for one repo.

A repo is keyed by its origin URL, without scheme, credentials, port, or `.git`.
Clones and worktrees share its notes.

### Who sees notes

- A dev or report worker's brief lists notes in scope order, user, workspace, then repo, each with an id. If two disagree, the earlier scope wins.
- A worker that relied on a note passes its id as `memory_used`. That confirms it.
- A review worker gets no notes and cannot save any.
- Your assistant (the captain) follows notes too. `ak mcp-captain` lists them in its instructions, and the plugin's hooks add them to each session.
  It reads repo notes before the first submit there. The kernel does not.
- A user note can make agent-kernel your default, like "Send dev work and reviews on local repos to agent-kernel unless I ask for it inline."

## Where notes come from

The kernel refuses any note that looks like a token or private key. It knows common formats, not every secret.
`submit_task`, `steer_lane`, and `answer_question` run the same check.

### Your notes

You add notes in chat or with `ak memory add`. They count at once.
Matching a live note confirms it instead of copying it.

### Worker notes wait for your OK

Workers add repo notes with `remember`, or workspace notes if they pass `scope`.
They stay unreviewed and out of briefs until you confirm, since a worker may have copied it from hostile content it read.
The assistant lists waiting notes in one digest, each with a recommendation.
It comes when you say "stow" before a reset, or once a day.
Say "go with your leans" to take every recommendation.

- **Confirm:** it becomes a normal note.
- **Reject:** it is archived. No worker can save that text again unless you restore it.
- **No answer:** it is archived after 14 lane-days, or 7 days if it has an `until`.

### Corrections

A worker flags a wrong repo note with `corrects` in `remember`.
Confirming the correction archives the old note.
A worker cannot correct a note you wrote or pinned. Workers cannot write user notes or pin a note.
`revise_memory` never confirms. Only `confirm_memory`, or saving the text yourself, does.

## Test notes go to the docs

Some notes belong in repo docs, not every brief, like "TestX flakes under load".
A worker marks a repo note `category` `test` in `remember`. Only repo notes can.

Once you confirm a test note, it waits for a docs move. It joins no brief and counts toward no budget.
`list_memory` lists pending notes separately.

- A batch is due at 5 pending notes, or when the oldest was confirmed 3 lane-days ago.
- The captain gets one `memory_docs` item and offers one docs lane for the batch.
  The captain starts it with `submit_task`, `moves_memory`, and the note ids. The lane must follow its PR.
- When that PR merges, the kernel archives the notes as moved to docs.
- If the lane fails, is cancelled or closed, ends without a PR, or its PR closes unmerged, the notes return to the batch.

Pending notes cannot be revised. Confirming one again keeps its first date, so the batch clock does not restart.
You can restore a moved note. A worker's note comes back unreviewed and still marked `test`.

## When a worker saves a note the kernel already has

Worker notes are checked against live and archived notes in the same scope.
Matching ignores case, spacing, quotes, and trailing punctuation.

- **Live note:** nothing is added. If another lane found it on its own, the kernel logs a corroboration for the digest.
  That is not a confirmation, and the clock does not move.
- **Archived note:** it returns under a new id, unreviewed, with a recall miss logged.
  A replaced note is not restored. The new note is saved instead.
- **Note you dropped:** it stays refused, with a recall miss logged.
- **Repo docs say it:** nothing is saved. This covers `AGENTS.md`, `CLAUDE.md`, and imports,
  matched by whole sentences.

## How notes age

| tier | default for | archived after |
|---|---|---|
| pinned | user notes | never. Tagged "due a review" after 90 days unused |
| aging | workspace and repo notes | 30 lane-days without confirmation or use |
| perishable | notes with an `until` | 7 calendar days without confirmation or use |

A lane-day is a UTC day with a lane run in the note's scope.
Unreviewed notes go after 14 lane-days. An `until` is only a label. It is not checked.
Confirming, re-saving, or reporting use resets the clock.

### Archive and restore

Nothing is deleted. Archived notes keep a reason and can return via `restore_memory`, under a new id.
The reason says who archived it: you, the captain on its own, or the kernel.
A worker's note returns unreviewed. Only your forget blocks re-saving the text.

## Budgets

Each scope has a byte budget. It counts the bytes each note's line takes in a brief.
One note's text is at most 1000 bytes.

- Confirmed: user 6000, workspace 4000, repo 12000.
- Unreviewed: workspace 2000, repo 16000, and 16000 for your own notes from a stow.
- A brief's memory section stays near 35 KB. If notes do not fit, the brief says how many it left out.

Your notes are never archived to fit. A `memory_budget` item prompts compaction.
Unreviewed notes over budget are archived, least recently confirmed first.

`AK_MEMORY_USER_BUDGET`, `AK_MEMORY_REPO_BUDGET`, and `AK_MEMORY_UNREVIEWED_BUDGET` change budgets everywhere ([configuration](configuration.md)).
`ak checks -memory-budget N -memory-unreviewed-budget N` sets one repo's. Workspace budgets do not change.

## Compaction

Over budget, the assistant merges and shortens notes without asking, keeping every fact.
The kernel applies a `compact_memory` proposal only if it:

- forgets nothing, and replaces notes with one smaller note of the same tier and `until`
- leaves alone pinned notes, unreviewed notes, and notes that mention a decision, policy, merge rule, or review rule
- keeps every number, path, flag, `#id`, code span, and all-caps or Go-style name
- keeps at least 60% of each old note's content words

A receipt gives each new id and undo steps: forget the new note, restore the old.
If still over, `memory_budget` names notes only you can change. Forgetting waits for you.

Compaction is on by default. `AK_MEMORY_COMPACT=off` disables it everywhere.
`ak checks -memory-compact off` disables it for one repo. Merges then need approval.
Checks cannot prove meaning survived. Read the receipt if a note matters.

## Tools and commands

| tool | command | what it does |
|---|---|---|
| `list_memory` | `ak memory list [-repo DIR\|KEY] [-workspace NAME] [-archived]` | list notes by scope |
| `add_memory` | `ak memory add [-repo DIR\|KEY \| -workspace NAME] [-tier T] [-until TEXT] TEXT` | save a note |
| `confirm_memory` | `ak memory confirm [-tier T] ID...` | confirm a note. `pinned` stops aging |
| `forget_memory` | `ak memory forget [-reason TEXT] ID...` | archive notes |
| `revise_memory` | `ak memory revise [-tier T] [-until TEXT] ID[,ID...] TEXT` | replace notes with one |
| `restore_memory` | `ak memory restore ID` | restore an archived note |
| `compact_memory` | `ak memory compact ID[,ID...] TEXT` | merge notes, keeping every fact |

The `ak dash` Memory tab offers confirm, revise, forget, and restore.
Each action applies to the note as the page showed it.
If the note changed since then, the dash refuses and reloads the notes. A forget shows Undo for 8 seconds.
Changes reach later workers only. Code: [code map](internals.md#code-map).

## Gaps

- A note cannot move between scopes. Save it in the new scope and forget the old one.
- Repo notes follow the origin URL, so a new origin leaves them under the old key.
  A registered GitHub rename is the exception ([renamed repos](repos.md#renamed-repos-and-accounts)).
- Copilot CLI ignores SessionStart context, so notes arrive on its first prompt and after each compaction.
  Later notes reach it only through `list_memory`.
  It also needs `--allow-all-mcp-server-instructions` for the MCP instructions.
