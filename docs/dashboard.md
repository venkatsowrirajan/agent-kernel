# The dashboard

`ak dash` serves a local web page for the lanes, decisions and notes your chat sees. Use it when many lanes run at once and you want everything that needs you in one view. Chat stays the main interface. The page fits a phone-sized screen.

```sh
ak dash -open      # start it if none serves, and open a login in your browser
ak dash login      # a fresh login address from the dash already serving
ak dash status     # whether one serves, and where
ak dash stop       # stop it (ak dash restart starts a new one)
```

One dashboard serves each `AK_HOME`. It runs in its own process, so it outlives the shell or chat that started it. `ak ensure` (or `ensure_setup` from chat) starts it too if none is serving.

It listens on `127.0.0.1:43781`. If another process holds that port, it picks a free one. Each login address works once and expires in 2 minutes. [The ak CLI](cli.md#dash) covers the flags, login and which requests the page refuses.

## Tabs

Once you name a [workspace](workspaces.md), each card names its workspace. Decisions, Summary and Lanes get filter chips: one per workspace, plus All. Memory has no chips.

### Decisions

- The home page: a card for each thing that needs you, from a worker's question to a PR ready for you.
- Under the greeting, one line per workspace gives its [attention budget](attention.md#attention-budget).
- Pick an option or write your own answer. Running now lists the live lanes, each with a note box when a note can reach it.
- A merge-ready PR card lists the merge gates still unmet. The ones already met, and the ones only the kernel's own merge waits on, fold under one line.
- A [decision doc](attention.md#decision-docs) from the captain is a card too, and Send saves your picks.
- The header holds your presence mode (Present, Away or Quiet), Message captain ([attention](attention.md)) and New task. New task starts a dev lane, a report or a PR review in a repo you pick.

### Memory

The notes workers' briefs carry, grouped by scope, with each scope's budget. You can confirm, revise, forget and restore a note ([memory](memory.md)).

### Activity

Summary says in plain words how the factory did today, this week or this month, from the same numbers as `ak metrics`. Its switch leads to Lanes, a board with a column per stage and a card per lane. `/metrics` opens Summary and `/lanes` opens Lanes.

## Acting from the page

A card carries the actions its lane allows in its current state. You can answer a question (pick an option or type your own), send the worker a note, pause, resume, retry, cancel, follow or stop following the PR, retry a step that failed for good (redrive a dead event), mark a stuck reply as sent, and discard after you type the lane's id.

A draft review held for your OK leads with one line, such as "Approve PR #12 at abc1234?". It keeps the draft folded under "What's behind this" and offers "Post this review", which sends `post_review` for its review lane ([review-only follow](checks-and-review.md#review-only-follow)).

Each action becomes an event. It passes the same checks as a CLI command or chat tool. The supervisor applies it, or refuses it with its reason. An action is also refused when its question or lane moved since the page rendered, so a click always means what you saw. Your chat's next [catch-up](attention.md#what-you-did-from-the-dashboard) lists what you did from the page.

Nothing on the page merges, closes a PR or deletes a remote branch. A merge-ready card links to the PR, and you merge it on GitHub.

These buttons write to GitHub under your account:

- "Post this review"
- an answer that delivers a PR lane's change, such as a size check's "deliver anyway"
- a redrive that pushes or posts, such as a stuck reply's "It's not there: send it again"

## What it shows about itself

Every page has a live dot in its header. Open it to see:

- whether the supervisor is running, when it last checked in, and how long it has been up
- whether the page is live, and when it last updated
- how many workers are running, and how many of them are busy
- that workers run unsandboxed as your OS user
- that `ak supervise -restart` restarts the supervisor from a terminal (the page has no restart button)

Banners say when a button won't do what it says:

- While the page is offline, every button is off until it reconnects.
- While `ak.db`'s schema comes from a different `ak` than the dashboard, the lane and memory buttons are off. The banner says which command fixes it.
- While the supervisor is from an `ak` too old to check the dashboard's guards, the lane buttons are off. Restart it with this `ak` to turn them on.
- While no supervisor runs, the page shows the state it left, and lane actions queue until one starts. That banner's link opens the status panel.

The dashboard works with no supervisor and never starts one. It reads `ak.db` read-only and opens a write handle only for an action.
