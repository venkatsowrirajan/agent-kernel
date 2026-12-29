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

- **Decisions** is the home page. Every item that needs you is a card: worker questions, the kernel's own questions (review limit, diff size, no checks), blocked, stale and failed lanes, dead events, reports to read and PRs ready for you. They sit in sections, Needs you, Ready for you and Tidy-up, oldest first in each, and an empty section doesn't show. A review reply to GitHub that may or may not have posted (its event went dead while the kernel still had it at intent) gets a Needs you card that asks "A reply to GitHub may not have posted. Did it?". Check the PR, then pick "It's not there: send it again" or "It's there: mark it as sent". The kernel never sends it again until you pick one. Workers' notes wait on the Memory tab, which a line on Decisions links to, and side findings sit on Activity. A merged PR's lane gets no card, since the kernel removes its worktree itself. The first Needs you card starts open. A worker's question leads with its first line, labelled "The worker asks", then its options by their full text, "Write your own", one button and Later, which moves the card to the end of its section in this browser only. The rest of the question and the card's facts sit folded under "What's behind this". Running now lists each live lane with its last note and a note you can send it. Tidy-up and Running now start folded. The page header holds your presence mode, a Message captain box that writes to your terminal captain and shows its reply ([attention](attention.md)), and New task. New task's Review a PR kind starts the kernel's review of one PR, by its number or link, the same review the captain's `submit_task` starts with `pr` set: a factory-reviewer report lane on the PR's head that ends in a typed verdict. A Dev or Report task that only asks for a review of one PR on the repo's origin, such as "Review PR 489", starts that review too. A task that names several PRs, a PR on another repo, or more work goes as typed. A line under the task says what Start will start. `/captain`, where these used to live, opens Decisions, and so does `/admin`.
- **Memory** shows the notes workers' briefs carry, grouped by scope, with their budgets. You can confirm, revise, forget and restore a note ([memory](memory.md)).
- **Activity** opens on **Summary**, with **Lanes** one click away on its switch. Summary says in plain words how the factory did today, this week or this month, compared with the window before: how many PRs merged, which lanes are stuck (or a green "Nothing is stuck" chip), what shipped, where a typical task's time goes, how often a task waited on you, and what went wrong. It reads the same numbers as `ak metrics`, at most once a minute for each window and workspace, and `ak metrics` keeps the raw ones (time in state, p50 and p90, run counts and cause codes). **Lanes** is a board with a section per stage, from blocked on you through running, checks, review, queued, PR open and stopped by you / cleanup to merged, and each lane a card in its section. `/metrics` opens Summary and `/lanes` opens the board.

Once you add a named [workspace](workspaces.md), every lane and decision card names its workspace, and Decisions, Lanes and Summary get a chip per workspace to filter by.

## Acting from the page

A decision card carries the actions its lane allows in its current state: answer a question (pick an option or type your own), send the worker a note, pause, resume, retry, cancel, follow or stop following the PR, redrive a dead event, and discard after you type the lane's id. Each action becomes an event, checked by the same rules as the CLI and the chat tools, and the supervisor applies it or refuses it with its reason. An action is refused when its question or lane moved since the page rendered, so a click always means what you saw. Your chat's next catch-up lists what you did from the page.

Nothing on the page merges, closes a PR or deletes a remote branch.

## What it shows about itself

Every page has a live dot in its header. Open it to see whether the supervisor is running, when it last checked in and how long it has been up, the stream's age, how many workers are running and how many of them are busy, that workers run unsandboxed as your OS user, and that `ak supervise -restart` restarts the supervisor from a terminal. The page itself has no restart button. A banner says when actions won't do what the buttons say. While the page is offline, every button is off until it reconnects. While `ak.db`'s schema comes from a different `ak` than the dashboard, the lane and memory buttons are off, and the banner says which command fixes it. While the supervisor is from an `ak` too old to check the dashboard's guards, the lane buttons are off until you restart it with this `ak`. While no supervisor runs, the page shows the state it left, and lane actions queue until one starts. That banner's link opens the status panel.

The dashboard works with no supervisor and never starts one. It reads `ak.db` read-only and opens a write handle only for an action.
