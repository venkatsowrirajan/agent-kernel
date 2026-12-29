# Decision docs in dash

## Problem

The captain builds HTML with lavish-axi every time it needs a decision from you, and your picks come back through `lavish-axi poll`, outside kernel state.
So a restart loses the wait, nothing shows in dash, and the page is a one-off design job each time.

## Recommendation

The captain writes plain markdown in one fixed shape (this file is the first example and the first test fixture) and registers it with `register_doc`.
Dash Decisions shows it as a v2 card: the problem as the lead line, each numbered decision as radio options in full text with the recommended one marked, an optional note, and one Send.
Your picks go into a new `docs` row, the supervisor raises a `doc_answer` attention item, and the captain reads them with `doc_answers`, the same way it wakes on a dashboard message today.
A doc that breaks the shape shows raw with a warning naming the line, never with content dropped.
This is kernel core (store, dash, captain tools), not the factory app, since any app's captain can ask you through it.
lavish-axi stays only for visual one-offs you ask for.

## PRs

| # | What it lands | Size (estimate) | Depends on |
|---|---|---|---|
| 1 | `internal/docmd`: the grammar parser and the never-drop check, with this plan as the fixture | ~450 lines | none |
| 2 | `docs` table (SchemaGen 22), `register_doc`, `doc_answers`, `close_doc`, `ak doc`, the `doc_answer` item | ~800 lines | 1 |
| 3 | Dash read: the doc card on Decisions and the `/docs/<id>` page with the appendix | ~650 lines | 2 |
| 4 | Dash write: `POST /docs/answer` through `Config.Write`, guarded by the doc's sha, with browser tests | ~550 lines | 3 |
| 5 | factory-captain skills: plan and report skills write this shape and register it, lavish-axi drops out of those flows | ~150 lines | 2 |

## Decisions

1. Does lavish-axi stay?
   - Only for visual one-offs you ask for, like a diagram or a mock [rec] it can't take markdown and publishes to a third-party host on share
   - Drop it from the captain's flows entirely
   - Keep it for decision docs beside the dash card
2. Where do docs and answers live?
   - A new `docs` table, with the answers as JSON on the doc's row [rec] answers stay typed and tied to one revision
   - Reuse `captain_messages`, posting the picks as message text
   - Reuse the `decisions` table, which needs a lane and a run
3. Does registering copy the file or point at it?
   - Copy the text and its sha256 into the store at register time [rec] dash never reads files and an edit can't change what you answered
   - Store the path and read the file on each page load
4. How does the appendix open?
   - A linked page, `/docs/<id>`, with the full doc and then the appendix [rec] the card stays one screen
   - A closed `<details>` inside the card
5. Where does a doc's card sit?
   - Needs you while a decision is unanswered, Ready for you when it has none [rec]
   - A new section of its own on Decisions
6. How do you send picks?
   - One Send for the whole doc, and any decision can stay blank [rec]
   - One Send per decision
7. Who registers a doc?
   - The captain only, through `register_doc` or `ak doc add` [rec] a report lane writes the file and the captain decides to ask
   - Report lanes too, through a worker tool

Appendix: decision-docs-plan-appendix.md
