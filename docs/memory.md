# Memory

Workers start every task knowing nothing, so the kernel keeps notes for them. Notes live in `ak.db` under `AK_HOME` and never go into your repo. There are three scopes:

- **User notes** apply to every repo: your preferences and standing rules.
- **Workspace notes** apply to every repo in one named [workspace](workspaces.md), such as one employer's account or review rules. Only lanes in that workspace get them.
- **Repo notes** apply to one repo: how to build and test it, gotchas, conventions, and how you want work on it submitted. A repo is known by its origin URL without the scheme, credentials, port and `.git`, so every clone and worktree of it shares the notes.

Every worker's brief has a Memory section with your notes, its workspace's and its repo's, each with an id. Where notes disagree, the earlier scope wins. A worker that relied on a note passes its id as `memory_used` when it completes, which counts as confirming it. A review lane's worker gets no notes and can't save any.

Your assistant follows your notes too. `ak mcp-captain` lists them in its MCP instructions, and the plugin's hooks add them to each session with the routing rule. Before the first submit on a repo, the assistant reads that repo's notes, so a note like "use local delivery for ~/src/app" decides how it submits there. That part is up to the model, since the kernel doesn't read notes. A user note can also make agent-kernel the default route: "Send dev work and reviews on local repos to agent-kernel unless I ask for it inline."

## Where notes come from

You add them in chat or with `ak memory add`, and they count at once.

Workers add them with `remember`. A worker's note is about its repo unless it passes `scope` `workspace`. It's saved straight away but marked unreviewed, and it stays out of every brief until you confirm it, since a worker may have copied it from hostile content it read. The assistant shows it with the lane's result, quoted as data, and saves the question for its memory digest: one message, at stow or once a day, whichever comes first, that lists every waiting note with a one-line summary and a recommendation. You answer the whole digest at once, and "go with your leans" takes every recommendation it printed. Confirm a note and it becomes a normal note. Reject it and it's archived, and the worker can't save that text again unless you bring it back. One nobody confirms is archived after 14 lane-days, or 7 days if it has an `until`.

A worker can flag a repo note as wrong by passing its id as `corrects`, and confirming the correction archives the old note. It can't do that to a note you wrote or pinned. It says so in its own note instead. Workers can't write user notes or pin anything. That guards against a worker's mistake, not a hostile one, since a worker could write to `AK_HOME` directly.

## Test notes go to the docs

A note like "TestX flakes under load" or "the browser tests need Chrome on PATH" belongs in the repo's docs, not in every brief. So a worker marks it: `remember` with `category` `test` (`ak worker remember -category test` from a shell) says the note is about a test flake or a test gotcha. Only a repo note takes a category.

You confirm a test note like any other. Once confirmed, it doesn't join the repo's notes. It waits as pending a docs move: no brief shows it, and it doesn't count toward the repo's budget. `list_memory` with the repo lists those notes in their own section, and the repo's line in a plain `list_memory` says how many are pending. Workers read the repo's docs anyway, so a lane that needs the fact finds it there once it's moved. The docs lane itself gets the notes it moves in its task, which the captain writes.

The kernel batches them. Once a repo has 5 notes pending a docs move, or the oldest was confirmed 3 lane-days ago, the captain gets one `memory_docs` item for the repo. It lists every pending note and offers one docs lane for all of them: `submit_task` with `moves_memory` and the note ids. That lane must be a dev lane that opens a PR and follows it, since the kernel archives the notes when it sees the PR merge. So `submit_task` refuses `moves_memory` with `follow` off, or on a repo that doesn't follow PRs unless the task sets `follow` on, and the kernel won't stop following the lane while it holds the notes. Its notes leave the item, and notes confirmed later start the next batch. When the lane's PR merges, the kernel archives each note it took with the reason "moved to docs by lane L, whose PR merged". That holds for a PR that merges after the kernel saw it close, too. There's no step per note. The notes go back into the batch, and the item comes back, only when the lane fails, is cancelled, discarded or cleaned up before its PR merges, or ends without a PR, or its PR closes without merging.

A note pending a docs move isn't revised, since a revised note would be an active note in briefs again. Forget it instead, or let its docs lane fix the wording. Confirming it again keeps the date it was first confirmed, so the batch's clock doesn't restart.

A moved note stays restorable like any archived note. A worker's note comes back unreviewed and still marked `test`, so confirming it again queues it for the next docs move. Notes without a category, and notes confirmed before categories existed, work as before.

## When a worker saves a note the kernel already has

Before it adds a worker's note, the kernel checks the text against every note in the same scope, live or archived. A match needs the same words once case, spacing, quotes and trailing punctuation are dropped, and only that kind of match changes anything.

- A live note says it already. No note is added. If the worker's lane didn't write that note and its brief didn't show it, the kernel logs a corroboration: another lane found the same fact on its own, and the kernel saw it happen, with the lane and the time. That's evidence for your digest, not a confirmation. The note's clock doesn't move and it stays unreviewed until you say yes. A worker's `memory_used` never counts as corroboration, since it's only the worker's claim.
- An archived note says it. The kernel restores it under a new id and logs a recall miss with both ids. A worker's hit is never your word, so the restored note comes back unreviewed, even one you wrote, and a pin is yours to give again. An `until` or `corrects` the worker gives replaces the old note's, since it's what the worker found now. A note another note replaced isn't restored, since its replacement may say it was wrong: the worker's note is saved as new and the miss is still logged.
- You dropped it. It stays refused, and the refusal is logged as a recall miss so the digest can show a worker found it again.
- The repo's `AGENTS.md` or `CLAUDE.md` on its default branch, or a file they import with `@path`, already says it as whole sentences of one paragraph or list item. The worker is told so and nothing is saved, because every worker reads those files anyway. The kernel reads the files with git and never runs a command a doc or a note names. A note that's only part of a doc sentence, like "Use rg" against "Use rgb colors", isn't refused.

A second matcher runs in shadow. It scores how many distinctive words a new note shares with each note in its scope and logs its best match at 0.4 or above, with both ids, the score, the lane and the time. It changes nothing, so its log can show how precise it would be before anyone decides to let it act. All of these records live in the `memory_matches` table in `ak.db`. A record that turns out wrong is set aside through its `undone_at` column, never deleted. No command lists or sets them yet. The memory digest will.

`revise_memory` is never a confirmation. It archives the old notes and saves a new one, so a worker's note you only revised doesn't count as one you confirmed. Only `confirm_memory`, or saving a note's text yourself, records that you confirmed it.

## How notes age

| tier | default for | archived after |
|---|---|---|
| pinned | user notes | never. After 90 days without being confirmed or used, it's tagged "due a review" |
| aging | workspace and repo notes | 30 lane-days without being confirmed or used |
| perishable | notes with an `until`, like "until PR 42 lands" | 7 days without being confirmed or used. The kernel doesn't check the `until`, it's only a label |

A lane-day is a UTC day on which at least one lane ran in the note's scope: on its repo for a repo note, in its workspace for a workspace note, and anywhere for a user note. A run counts on every day from its start to its end. So a note doesn't age over a month nobody works on its repo. An unreviewed note counts lane-days too, and goes after 14 of them. A perishable note counts calendar days, since its `until` names a point in time.

Confirming a note, saving its text again yourself, or a worker reporting it as used resets its clock. `list_memory` shows when each live note was last confirmed, whatever its tier.

Each scope has a byte budget: 6000 for your notes, 4000 per workspace and 12000 per repo, plus 2000 for a workspace's unreviewed notes and 16000 for a repo's. One note can be at most 1000 bytes. The kernel never archives your notes to fit a budget. When a scope goes over, it keeps every note and raises a `memory_budget` item, and the assistant compacts it ([below](#compaction)). Unreviewed notes are different. They're still the workers', so when they go over the kernel archives the least recently confirmed ones. Unreviewed notes never go into a brief, so their budget costs a worker nothing, and 16000 bytes holds about a day of notes on a busy repo.

`AK_MEMORY_USER_BUDGET`, `AK_MEMORY_REPO_BUDGET` and `AK_MEMORY_UNREVIEWED_BUDGET` change the budgets everywhere ([configuration](configuration.md)), and a repo can set its own with `ak checks -memory-budget N -memory-unreviewed-budget N`. A worker's brief keeps its memory section to about 35 KB, so notes within their budgets always fit.

Nothing is deleted. Forgotten, replaced, aged-out and moved notes are archived with the reason, and `restore_memory` (or `ak memory restore ID`) brings one back under a new id. A worker's note comes back unreviewed.

The reason says who archived the note. "forgotten by the user" or "rejected by the user" means you said so. "forgotten by the captain" means your assistant did it on its own, as a stow sweep may, by passing `by` `captain` to `forget_memory`. A reason that starts "by the kernel" means the note aged out, went over the unreviewed budget, held no text or a secret, or moved to the docs. Only your own forget keeps a worker from saving the same text again. Your assistant's forget and the kernel's don't. Saving text that matches a live note in the same scope confirms that note rather than copying it. Matching ignores case, spacing, quotes and trailing punctuation, and merging notes that say the same thing in other words is the assistant's job.

The kernel refuses a note that looks like it holds a token or private key, since every later brief would carry it. The check knows common formats, not every secret. `submit_task`, `steer_lane` and `answer_question` run the same check on what you send.

## Compaction

When a scope is over its budget, the assistant merges and shortens its notes without asking you, as long as every fact stays. It sends its proposals to `compact_memory`, and the kernel applies each one that passes these checks:

- It forgets nothing. Every proposal replaces notes with one new note, and an empty text is refused.
- It leaves alone a pinned note, a note about a decision or a merge or review policy, and a worker's note you haven't reviewed. Pinning is the marker to rely on. The kernel also skips a note whose text says "decision", "policy", "merge rule" or "review rule", in case it isn't pinned yet.
- It keeps every number, path, flag, `#id`, code span, all-caps name and Go-style name the old notes hold, each as a whole word. So `11` isn't kept by `110`.
- It keeps at least 60% of each old note's content words, so a merge can't quietly turn into a forget.
- The new note is smaller than the notes it replaces, and they all share one tier and `until`.

The result is a receipt: one line for you, then each new note's id and how to undo it. To undo one, forget the new note and restore each old one with `restore_memory`. A worker's note you had confirmed comes back confirmed. The old notes are archived as "compacted into #N", so `list_memory` with archived shows them too.

What compaction can't fix still needs you. If the scope is still over after a pass, the `memory_budget` item stays open and names the notes only you can change. Forgetting a note always waits for your word.

Compaction is on by default, since the checks above leave you nothing to approve. `AK_MEMORY_COMPACT=off` turns it off everywhere, and `ak checks -memory-compact off` turns it off for one repo. With it off, the assistant proposes merges with `revise_memory` for you to approve, as it did before. The checks can't prove that a reworded sentence still means the same thing, so read the receipt if a note matters to you.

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

The Memory tab of `ak dash` lists the same notes and offers confirm, revise, forget and restore. A change reaches workers launched after it, not ones already running.

## Gaps

- A note can't move between scopes yet. Save it again in the new scope and forget the old one.
- Repo notes follow the origin URL. Point a repo at a new origin and its notes stay under the old key, unless it's a GitHub rename you register again ([renamed repos](repos.md#renamed-repos-and-accounts)).
- Copilot CLI ignores a SessionStart hook's context, so the plugin hands it your notes through its `userPromptSubmitted` hook on the first prompt and after each compaction. A note you add later reaches that session only through `list_memory`. Copilot also skips the MCP instructions unless you start it with `--allow-all-mcp-server-instructions`.
