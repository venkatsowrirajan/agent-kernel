# The dashboard

`ak dash` serves a web page on localhost that shows the same state your chat sees, and lets you act on it. Chat stays the main interface. The page is a second place to look, built for when 20 lanes are going and you want everything that needs you in one view. It works on a phone-sized screen.

```sh
ak dash -open      # start it if none serves, and open a login in your browser
ak dash login      # a fresh login address from the dash already serving
ak dash status     # whether one serves, and where
ak dash stop       # stop it (ak dash restart starts a new one)
```

The dashboard is a headless service, one per `AK_HOME`, in its own process, so it outlives the shell or chat that started it. `ak ensure` (or `ensure_setup` from chat) starts it too if none is serving. It serves on `127.0.0.1:43781`, or a free port when something else holds that one. Each login address works once, within 2 minutes. [The ak CLI](cli.md#dash) covers the flags, login and what the page refuses.

## Tabs

With a named [workspace](workspaces.md), each card names its workspace, and Decisions, Lanes and Summary get a chip per workspace to filter by.

### Decisions

- The home page: a card for each thing that needs you, from a worker's question to a PR ready for you.
- Pick an option or write your own answer. Running now lists the live lanes, each with a note box.
- A [decision doc](attention.md#decision-docs) from the captain is a card too, and Send saves your picks.
- The header holds your presence mode, Message captain ([attention](attention.md)) and New task.

### Memory

The notes workers' briefs carry, grouped by scope, with their budgets. You can confirm, revise, forget and restore a note ([memory](memory.md)).

### Activity

Summary says in plain words how the factory did today, this week or this month, from the same numbers as `ak metrics`. Its switch leads to Lanes, a board with a card per lane in a section per stage. `/metrics` opens Summary and `/lanes` opens Lanes.

## Acting from the page

A decision card carries the actions its lane allows in its current state: answer a question (pick an option or type your own), send the worker a note, pause, resume, retry, cancel, follow or stop following the PR, redrive a dead event, and discard after you type the lane's id. A draft review held for your OK leads with one line, such as "Approve PR #12 at abc1234?", keeps the draft folded under "What's behind this", and offers "Post this review", which sends `post_review` for its review lane ([review-only follow](checks-and-review.md#review-only-follow)). Each action becomes an event, checked by the same rules as the CLI and the chat tools, and the supervisor applies it or refuses it with its reason. An action is refused when its question or lane moved since the page rendered, so a click always means what you saw. Your chat's next catch-up lists what you did from the page.

Nothing on the page merges, closes a PR or deletes a remote branch. These buttons write to GitHub under your account: "Post this review", an answer that delivers a PR lane's change, such as a size check's "deliver anyway", and a redrive of a dead event that pushes or posts, such as a stuck reply's "It's not there: send it again".

## What it shows about itself

Every page has a live dot in its header. Open it to see whether the supervisor is running, when it last checked in and how long it has been up, the stream's age, how many workers are running and how many of them are busy, that workers run unsandboxed as your OS user, and that `ak supervise -restart` restarts the supervisor from a terminal. The page itself has no restart button. A banner says when actions won't do what the buttons say. While the page is offline, every button is off until it reconnects. While `ak.db`'s schema comes from a different `ak` than the dashboard, the lane and memory buttons are off, and the banner says which command fixes it. While the supervisor is from an `ak` too old to check the dashboard's guards, the lane buttons are off until you restart it with this `ak`. While no supervisor runs, the page shows the state it left, and lane actions queue until one starts. That banner's link opens the status panel.

The dashboard works with no supervisor and never starts one. It reads `ak.db` read-only and opens a write handle only for an action.
