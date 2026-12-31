# Memory

Workers start each task knowing nothing of past tasks, so the kernel keeps notes in `ak.db` under `AK_HOME`, never in your repo. There are three scopes:

- **User notes** apply to every repo: your preferences and standing rules.
- **Workspace notes** apply to every repo in one named [workspace](workspaces.md), such as one employer's account or review rules. Only lanes in that workspace get them.
- **Repo notes** apply to one repo: build and test steps, gotchas, conventions, and submission rules. The kernel keys a repo by its origin URL without scheme, credentials, port, or `.git`, so clones and worktrees share its notes.

A dev or report worker's brief lists the notes that apply, each with an id, in scope order: user, workspace, then repo. If notes disagree, the earlier scope wins, so a user note beats a repo note on the same point. A worker that relied on a note passes its id as `memory_used` when it completes. That counts as confirming it. A review lane's worker gets no notes and cannot save any.

Your assistant follows your notes too. `ak mcp-captain` lists them in its MCP instructions, and the plugin's hooks add them to each session with the routing rule. Before the first submit on a repo, the assistant reads that repo's notes, so "use local delivery for ~/src/app" can decide how it submits there. That step is up to the model, since the kernel does not read notes. A user note can also make agent-kernel the default route for local dev work and reviews.

## Where notes come from

You add notes in chat or with `ak memory add`, and they count at once.

Workers add notes with `remember`. A worker's note is about its repo, unless it passes `scope` `workspace`. The kernel saves it at once and marks it unreviewed. It stays out of every brief until you confirm it, since a worker may have copied it from hostile content it read.

The assistant shows the note with the lane's result, quoted as data, and saves the question for the memory digest. The digest runs at stow or once a day, whichever comes first, and lists every waiting note with a summary and recommendation. You answer it all at once. "Go with your leans" takes every recommendation. Confirm a note and it becomes a normal note. Reject it and the kernel archives it, and the worker cannot save that text again unless you bring it back. A note nobody confirms is archived after 14 lane-days, or 7 days if it has an `until`. [How notes age](#how-notes-age) defines a lane-day.

A worker can flag a repo note as wrong with `corrects` and its id. Confirming the correction archives the old note. It cannot do this to a note you wrote or pinned, and says so in its own note instead. Workers cannot write user notes or pin anything. This guards against mistakes, not a hostile worker, which could write to `AK_HOME` directly.

## Test notes go to the docs

Some notes belong in the repo's docs, not in every brief, like "TestX flakes under load" or "the browser tests need Chrome on PATH". A worker marks one with `category` `test` in `remember`, or `ak worker remember -category test` from a shell. Only a repo note can take a category.

You confirm a test note like any other. Once confirmed, it waits as pending a docs move instead of joining the repo's notes, so no brief shows it and it does not count toward the repo's budget. `list_memory` with the repo lists these notes separately, and a plain `list_memory` gives the pending count on the repo's line. Workers read the repo's docs anyway, so a lane that needs the fact finds it there once moved. The docs lane gets the notes in its task, which the captain writes.

The kernel batches test notes. A batch is due at 5 pending notes, or when the oldest was confirmed 3 lane-days ago. The captain then gets one `memory_docs` item listing them all. It offers one docs lane for all of them, through `submit_task` with `moves_memory` and the ids.

That lane must be a dev lane that opens a PR and follows it, since the kernel archives the notes when the PR merges. So `submit_task` refuses `moves_memory` with `follow` off, or on a repo that does not follow PRs unless the task sets `follow` on. The kernel will not stop following the lane while it holds the notes. Taken notes leave the item, and later notes start the next batch. On merge, the kernel archives each taken note as "moved to docs by lane L, whose PR merged", even if it merges after the kernel saw it close. There is no step per note.

The notes go back into the batch, and the item comes back, only if the lane fails, is cancelled, discarded, or cleaned up before its PR merges, ends without a PR, or its PR closes without merging.

A pending note cannot be revised, since a revision would be active in briefs again. Forget it, or let its docs lane fix the wording. Confirming it again keeps its first confirmation date, so the batch clock does not restart. A moved note stays restorable. A worker's note returns unreviewed and marked `test`, so confirming it again queues the next docs move. Notes without a category, or confirmed before categories existed, work as before.

## When a worker saves a note the kernel already has

Before adding a worker's note, the kernel checks its text against every live and archived note in the same scope. A match needs the same words after case, spacing, quotes, and trailing punctuation are dropped. Only that kind of match changes anything.

- **A live note already says it.** No note is added. If the worker's lane did not write it and its brief did not show it, the kernel logs a corroboration, with lane and time: another lane found the same fact on its own. That is digest evidence, not a confirmation. The clock does not move, and the note stays unreviewed until you say yes. `memory_used` never counts, since it is only the worker's claim.
- **An archived note says it.** The kernel restores it under a new id and logs a recall miss with both ids. A worker's hit is never your word, so it comes back unreviewed, even if you wrote it, and a pin is yours to give again. The worker's `until` or `corrects` replaces the old note's. A note another note replaced is not restored, since its replacement may say it was wrong. The worker's note is saved as new, and the miss is still logged.
- **You dropped it.** It stays refused, and the refusal is logged as a recall miss, so the digest can show a worker found it again.
- **The repo's docs already say it.** This covers `AGENTS.md`, `CLAUDE.md`, and files they import with `@path`, on the default branch, when the text matches whole sentences of one paragraph or list item. Nothing is saved, since workers read those files anyway. The kernel reads them with git and never runs a command a doc or note names. Part of a sentence is not refused, like "Use rg" against "Use rgb colors".

A second matcher runs in shadow. It scores shared distinctive words and logs its best match at 0.4 or above, with both ids, score, lane, and time. It changes nothing. Its log can show how precise it would be before anyone lets it act. These records live in `memory_matches` in `ak.db`. A wrong record is set aside through `undone_at`, never deleted. No command lists or sets them yet. The digest will.

`revise_memory` is never a confirmation. It archives the old notes and saves a new one, so a worker's note you only revised does not count as confirmed. Only `confirm_memory`, or saving a note's text yourself, records that.

## How notes age

| tier | default for | archived after |
|---|---|---|
| pinned | user notes | never. After 90 days without being confirmed or used, it is tagged "due a review" |
| aging | workspace and repo notes | 30 lane-days without being confirmed or used |
| perishable | notes with an `until`, like "until PR 42 lands" | 7 days without being confirmed or used. The kernel does not check the `until`. It is only a label |

A lane-day is a UTC day with at least one lane run in the note's scope: its repo, its workspace, or anywhere for a user note. A run counts on each day from start to end, so notes do not age while nobody works there. Unreviewed notes also count lane-days and go after 14. Perishable notes count calendar days, since `until` names a point in time.

Confirming a note, saving its text again yourself, or a worker reporting it as used resets its clock. `list_memory` shows when each live note was last confirmed, whatever its tier.

Each scope has a byte budget, counting each note's brief line, not just its text. One note's text can be at most 1000 bytes. Confirmed budgets are 6000 bytes for user notes, 4000 per workspace, and 12000 per repo. Unreviewed budgets are 2000 per workspace and 16000 per repo.

The kernel never archives your notes to fit a budget. Over budget, it keeps every note, raises a `memory_budget` item, and the assistant compacts it ([below](#compaction)). Unreviewed notes are still the workers', so over budget the kernel archives the least recently confirmed. They never enter a brief, so their budget costs a worker nothing. A repo's 16000 bytes holds about a day of busy notes.

`AK_MEMORY_USER_BUDGET`, `AK_MEMORY_REPO_BUDGET`, and `AK_MEMORY_UNREVIEWED_BUDGET` change the user, repo, and repo unreviewed budgets ([configuration](configuration.md)). A repo can set its own with `ak checks -memory-budget N -memory-unreviewed-budget N`. The workspace budgets do not change. A brief keeps its memory section to about 35 KB, so notes within their budgets always fit. Confirmed notes over a budget may not all fit, and the brief says how many it left out.

Nothing is deleted. Forgotten, replaced, aged-out, and moved notes are archived with a reason, and `restore_memory` (or `ak memory restore ID`) brings one back under a new id. A worker's note comes back unreviewed.

The reason says who archived the note. "forgotten by the user" or "rejected by the user" means you said so. "forgotten by the captain" means your assistant did it on its own, as a stow sweep may, via `by` `captain` in `forget_memory`. A reason starting "by the kernel" means it aged out, went over the unreviewed budget, held no text or a secret, or moved to the docs. Only your forget blocks a worker saving the same text again. Saving text that matches a live note in the same scope confirms it instead of copying it. Merging notes that say the same thing in other words is the assistant's job.

The kernel refuses a note that looks like it holds a token or private key, since every later brief would carry it. The check knows common formats, not every secret. `submit_task`, `steer_lane`, and `answer_question` run the same check on what you send.

## Compaction

When a scope is over its budget, the assistant merges and shortens its notes without asking you, as long as every fact stays. It sends proposals to `compact_memory`, and the kernel applies each one that passes these checks:

- It forgets nothing. Every proposal replaces notes with one new note, and an empty text is refused.
- It leaves alone pinned notes, decision or merge or review policy notes, and unreviewed worker notes. Pinning is the marker to rely on. It also skips text saying "decision", "policy", "merge rule", or "review rule", in case it is not pinned yet.
- It keeps every number, path, flag, `#id`, code span, all-caps name, and Go-style name the old notes hold, each as a whole word. So `11` is not kept by `110`.
- It keeps at least 60% of each old note's content words, so a merge cannot quietly turn into a forget.
- The new note is smaller than the notes it replaces, and they all share one tier and `until`.

The receipt gives one line for you, then each new id and its undo: forget the new note and restore each old one with `restore_memory`. A confirmed worker note comes back confirmed. Old notes are archived as "compacted into #N", so archived `list_memory` shows them.

What compaction cannot fix still needs you. If the scope is still over after a pass, the `memory_budget` item stays open and names the notes only you can change. Forgetting a note always waits for your word.

Compaction is on by default, since the checks leave you nothing to approve. `AK_MEMORY_COMPACT=off` turns it off everywhere. `ak checks -memory-compact off` turns it off for one repo. Then the assistant proposes merges with `revise_memory` for your approval. The checks cannot prove a rewording keeps the meaning, so read the receipt if a note matters.

## Tools and commands

| tool | command | what it does |
|---|---|---|
| `list_memory` | `ak memory list [-repo DIR\|KEY] [-workspace NAME] [-archived]` | your notes and a line per workspace and repo, or one scope in full |
| `add_memory` | `ak memory add [-repo DIR\|KEY \| -workspace NAME] [-tier T] [-until TEXT] TEXT` | save a note |
| `confirm_memory` | `ak memory confirm [-tier T] ID...` | keep a worker's note, or say a note still holds. `pinned` stops it aging |
| `forget_memory` | `ak memory forget [-reason TEXT] ID...` | archive notes, with `by` `captain` when the assistant acts on its own |
| `revise_memory` | `ak memory revise [-tier T] [-until TEXT] ID[,ID...] TEXT` | replace notes with one, to correct one or merge several |
| `restore_memory` | `ak memory restore ID` | save an archived note again under a new id |
| `compact_memory` | `ak memory compact ID[,ID...] TEXT` | merge or shorten notes, keeping every fact, with no approval step ([compaction](#compaction)) |

The Memory tab of `ak dash` lists the same notes and offers confirm, revise, forget, and restore. A change reaches workers launched after it, not ones already running.

## Gaps

- A note cannot move between scopes yet. Save it again in the new scope and forget the old one.
- Repo notes follow the origin URL. Point a repo at a new origin and its notes stay under the old key, unless it is a GitHub rename you register again ([renamed repos](repos.md#renamed-repos-and-accounts)).
- Copilot CLI ignores SessionStart hook context, so the plugin uses its `userPromptSubmitted` hook, on the first prompt and after each compaction. Later notes reach that session only through `list_memory`. Copilot also skips MCP instructions unless started with `--allow-all-mcp-server-instructions`.
