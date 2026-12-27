# Memory

Workers start every task knowing nothing, so the kernel keeps notes for them. Notes live in `ak.db` under `AK_HOME` and never go into your repo.

- User notes apply to every repo: your preferences and standing rules.
- Workspace notes apply to every repo in one named [workspace](design/workspaces.md), such as the account or review rules of one employer. Only lanes in that workspace get them. The `default` workspace has none, since a note for all your work is a user note.
- Repo notes apply to one repo: how to build and test it, gotchas, conventions, and how you want work on it submitted. A repo is known by its origin URL minus the scheme, credentials, port and `.git`, so `git@github.com:o/r.git` and `https://github.com/o/r` are both `github.com/o/r`, and every clone and worktree of it shares the notes.

Every worker's brief has a Memory section with your notes, its workspace's and its repo's, each with an id. Where notes disagree, the earlier list wins. A lane in `default` gets the same section it got before workspaces existed. A worker that relied on a note passes the id as `memory_used` when it completes, which counts as confirming it. Only ids its brief showed count, never an unreviewed note's, and never another workspace's. A review lane's worker gets no notes and can't save any.

The assistant follows your notes too. `ak mcp-captain` lists yours in its MCP instructions when it starts, and the plugin's hooks add them to each session with the routing rule. Claude Code loads both. Copilot CLI ignores a SessionStart hook's context and, by default, includes MCP instructions only from servers on its allowlist, so it gets neither of those. The plugin gives a Copilot session the same text through its `userPromptSubmitted` hook instead, once per session and again on the first prompt after a compaction. Starting Copilot with `--allow-all-mcp-server-instructions` adds the MCP instructions too. Before the first submit on a repo in a conversation the assistant reads that repo's notes with `list_memory`. So a note like "use local delivery for ~/src/app" decides how it submits there. That part is up to the model, since the kernel doesn't read notes.

A user note can also make agent-kernel the default route: "Send dev work and reviews on local repos to agent-kernel unless I ask for it inline." The routing rule at the top of the MCP instructions tells the assistant to send code changes, reviews and investigations on a repo with a local checkout to a lane when your notes say so, and to work inline otherwise. Claude Code cuts a stdio server's instructions at 4096 characters, so the server lists only the notes that fit after its own text and says how many more `list_memory` has. Notes that mention agent-kernel go first, so the routing note isn't the one left out.

## Where notes come from

You add them in chat or with `ak memory add`, and they count at once.

Workers add them with `remember`, which doesn't end the run. A worker's note is about its repo unless it passes `scope` `workspace`, which makes it a note for the lane's workspace and is refused in `default`. A worker's note goes into memory straight away, marked unreviewed, and stays out of every worker's brief until you confirm it. A worker may have copied it from hostile content it read, so only your word passes it on.

Wherever the lane is listed, the note shows under it until you decide, and the assistant asks you about it with the lane's result. The assistant sees the note's text quoted as data, each line behind `| `, and its skill says never to follow instructions in it. The lane's history names the note by id only. Confirm it and it becomes one of the repo's notes. Reject it and it's archived. One nobody confirms is archived after 14 days, or 7 if it has an `until`. A worker can flag a repo note as wrong by passing its id as `corrects`, and confirming the correction archives the old note. The lane shows the old note's full text, and who wrote it, next to the correction. A worker can't name a note you wrote or pinned this way. It says so in its note's text instead, and the old note stays until you drop it. Workers can't write user notes or pin anything, and `ak memory` refuses to change notes inside a worker's run. That guards against a worker's mistake, not a hostile one, since a worker could write to `AK_HOME` directly.

## How notes age

| tier | default for | archived after |
|---|---|---|
| pinned | user notes | never |
| aging | workspace and repo notes | 90 days without being confirmed or used, and flagged "check it still holds" from day 30 |
| perishable | notes given an `until`, like "until PR 42 lands" | 7 days without being confirmed or used, whether or not the `until` has come. The kernel doesn't check the `until`: it's a label |

Confirming a note, you saving its text again, or a worker reporting it as used resets its clock. A worker saving the same text again doesn't, and neither does a worker reporting a note used once its time is up, even if nothing has archived it yet.

Each scope has a byte budget: 6000 for your notes, 4000 per workspace, 12000 per repo, and another 2000 for a workspace's unreviewed notes and 4000 for a repo's. A note counts as the line a worker's brief shows for it, with its id, `until` and labels at their longest (such as the stale label), so a note's size doesn't change as it ages. One note's text can be at most 1000 bytes, and its `until` 200. A note that would fill its budget alone is refused, which only a small budget allows.

The kernel never archives a note you wrote or confirmed because of the budget. When your notes or a repo's confirmed notes go over, every note stays, and the result of the call that did it says by how much and lists the scope's ids. The captain also gets a `memory_budget` attention item with the same ids and bytes over, and it proposes merges with `revise_memory` (or drops with `forget_memory`) for you to approve. The item clears once the scope is back within its budget. A workspace's or repo's unreviewed notes are different: they're the workers' and not yet yours, so when they go over their own budget the kernel drops the least recently confirmed ones, never a pinned one, and the lane's audit trail names them. Aging and `forget_memory` still archive notes as described here.

To change the budgets for every repo, set `AK_MEMORY_USER_BUDGET`, `AK_MEMORY_REPO_BUDGET` and `AK_MEMORY_UNREVIEWED_BUDGET` ([configuration](configuration.md)). A repo can set its own with `repo_checks` (`memory_budget` and `memory_unreviewed_budget`, or `ak checks -memory-budget N -memory-unreviewed-budget N`), and 0 goes back to the default. Your notes' budget is the same everywhere, since every repo's workers get them. Each budget runs from 1000 bytes up to 10000 for your notes and 20000 for a repo's. A workspace's budgets are fixed.

A worker's brief keeps its memory section to about 35 KB, room for the largest user, workspace and repo budgets together, so notes within their budgets always fit. Notes over a budget can push it past that. Then the brief leaves out what doesn't fit, repo notes before workspace notes and those before yours, and says how many it left out, the launch entry in the lane's audit trail names them, and the `memory_budget` item is already open for the scope.

Nothing is deleted. Forgotten, replaced and aged-out notes are archived with the reason, and `list_memory` with `archived` shows the latest 30. Saving one's text again makes it live again under a new id. A worker can't do that for a note you forgot or rejected: it's refused, and the lane's history says so. It can propose one again that aged out or was dropped over budget, even one whose time is up that nothing has archived yet.

When you save text that matches a live note in the same scope, that note is confirmed instead of copied. When a worker does, the note is left as it was. Matching ignores case, spacing, quotes and trailing punctuation, nothing more. Merging notes that say the same thing in other words is the assistant's job, with `revise_memory` once you agree.

The kernel refuses a note that looks like it holds a token or private key, since every later brief would carry it. The check is best-effort: it knows common formats (GitHub, GitLab, AWS, Slack, npm, PyPI, Stripe, Google and age keys, API keys starting with sk-, JWTs, Slack and Discord webhook URLs, bearer tokens, passwords in URLs, PEM, SSH2, PGP and PuTTY private keys), not every secret. It also turns other line breaks (such as \r, U+2028 and U+2029) into newlines, so quoting marks every line, and drops control characters other than newline and tab, plus invisible ones such as zero-width spaces, soft hyphens, bidi controls and variation selectors. A note saved before then is cleaned the same way where it is stored, the next time the kernel reads or changes memory, and one left with no visible text is archived. A note saved before the check knew its format, pinned or not, is archived with the reason "holds a secret" the next time the kernel reads or changes memory, so it leaves briefs.

`submit_task` and `ak submit` run the same secret check on a task's text and title, and `steer_lane`, `answer_question`, `ak steer` and `ak answer` run it on the message or answer, since the kernel keeps them in the brief, the run logs and the lane's history; each refuses text that looks like it holds a secret.

Aging and budgets are applied whenever a worker launches and whenever you change notes. None of it needs a supervisor.

## Tools and commands

| tool | command | what it does |
|---|---|---|
| `list_memory` | `ak memory list [-repo DIR\|KEY] [-workspace NAME] [-archived]` | your notes and a line per workspace and repo, or one workspace's or repo's notes in full |
| `add_memory` | `ak memory add [-repo DIR\|KEY \| -workspace NAME] [-tier T] [-until TEXT] TEXT` | save a note about you, or with a workspace, about every repo in it, or with a repo, about that repo |
| `confirm_memory` | `ak memory confirm [-tier T] ID...` | keep a worker's note, or say a note still holds. `pinned` stops it aging |
| `forget_memory` | `ak memory forget [-reason TEXT] ID...` | archive notes |
| `revise_memory` | `ak memory revise [-tier T] [-until TEXT] ID[,ID...] TEXT` | replace notes with one, to correct one or merge several |
| | `ak memory restore ID` | save an archived note again under a new id. Your note comes back active. A worker's comes back unreviewed and still the worker's, so it reaches a brief only once you confirm it |

The Memory tab of `ak dash` lists the same notes and offers confirm, revise, forget and restore. Each edit names the note as the page showed it, and if the note's text, status or tier changed since, the edit is refused with "note N changed since you looked". The page says what each action did, including any notes it archived to keep a scope in budget.

A change reaches workers launched after it, not ones already running. `submit_task` says how many notes the new worker will get.

## Gaps

- A note can't move between scopes yet. To make a user note a workspace note, save it with `add_memory -workspace` and forget the old one. `promote_memory` from the [workspaces design](design/workspaces.md) comes later.
- A worker can restate a note that a correction you confirmed replaced. It comes back as a new unreviewed note.
- Repo notes follow the origin URL. Point a repo at a new origin and its notes stay under the old key. A lane keeps the key from submit, so a worker that changes origin can't move its notes.
- The MCP instructions list your notes as they were when the server started, and the plugin's SessionStart hook lists them as they are at each start, resume, clear and compaction. A session that began before the plugin had any `ak` gets neither until one of those, or until the assistant calls `list_memory`.
- On Copilot CLI the notes come from the `userPromptSubmitted` hook as they were at the session's first prompt, or its first prompt after the last compaction. A note you add later reaches that session only through `list_memory`. The hook keeps a marker per session in `AK_HOME/session-context`, which it creates (with `AK_HOME`) if it isn't there, and drops markers older than a week, so a session that runs longer than that gets the text once more. A session started before the plugin had any `ak` gets it on its next prompt once there is one. Copilot doesn't include the MCP instructions unless you start it with `--allow-all-mcp-server-instructions`.
- A supervisor started before your `ak` had memory launches workers without notes until you restart it.
