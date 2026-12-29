# Splitting the kernel from the software factory

**Status:** Phase 1 built (`internal/app`, [#229](https://github.com/venkatsowrirajan/agent-kernel/pull/229)). Phases 2 to 5 are open, tracked in [#429](https://github.com/venkatsowrirajan/agent-kernel/issues/429).
**Author:** vsowrirajan
**Version:** 0.3 (2026-12-28). Cut to the design and what's left.

## Problem

The README calls agent-kernel a kernel with apps on top, but there's one app and it's compiled into the kernel. Everything we add for the software factory (worktrees, the skills pack, PR following, review) lands in the supervisor. So every factory feature touches the kernel, and the apps we want next (feeds, swarms) would have to work around branches, checks and PRs that mean nothing to them.

The kernel parts are already generic: the lane state machine, runs and adapters, events, timers and effect rows, the worker MCP, attention and memory. The factory parts are mixed into them: the `verifying` state, briefs, checks, review, delivery, the forge poller, the repo registry, and most of the lane row's columns.

The user decided (D1, 2026-12-27) that the factory stays in this repo as an app, `internal/apps/factory`, and reaches the kernel only through the same `internal/app` interface any new app would use. Skills-pack knowledge (the pin, role builds, start skills, the verdict contract) belongs on the factory side.

## Requirements

- R1. The kernel builds and passes its tests without importing the factory. A test enforces it.
- R2. The factory becomes an app behind a Go interface, with no change in behavior. The existing suite is the contract.
- R3. An app owns its lane kinds, workspaces, briefs and skill packs, what happens after the worker completes, its outside event sources, its cleanup rules and its captain tools.
- R4. The kernel owns lane lifecycle, runs, events, timers, effects, attention, questions, steering, presence, memory and notifications, and offers them to apps as services.
- R5. Crash safety stays as it is. App side effects go through the kernel's effect rows, so a restart never repeats one.

An out-of-process app API and a second real app are out of scope until we build one. We picked an in-process Go interface, the pattern the agent adapters use, since it gives us the boundary and the import rule for the least work. It can become an RPC later if an app needs its own process.

## Design

**The app interface.** `App` in `internal/app/app.go` follows the judge's `act`: a hook does its I/O first and returns a `Change`, which the kernel commits with the lane's transition and the event's ack in one transaction. So app rows, child lanes, kernel state and the ack always commit together. `LaunchPlan` covers what the kernel varies per run: the brief, the working dir, the model, the tool limits judge runs need, whether to start a fresh session, and a plugin dir to load. The factory picks the skills pack, clones it in `Acquire` and builds the role plugin and starting skill in `Launch`, so the kernel never reads the pin. It only checks the plugin dir against the harness, gives the app the harness's skill call text, and runs the plan's `Record` in the transaction that records the run. The kernel still refuses a plan the harness can't run.

**Steps and states.** An app moves a finishing lane with a step: `Done`, `BackToWorker` (queued, using a reject round), `BackToWorkerFinal` (failed when the rounds run out), `Wait` (with a timer or source to wake it) and `Close` (after cleanup guards). These are today's `verify_*` and `no_change` rows. `Ask` from finishing comes after the split, since no verify transition parks a lane today. The stored state stays `verifying` until phase 4, because the leader guards read factory columns and the rename has to ship with their replacements.

**Side effects.** The effects table records intent before the call, so a crash after a PR opens but before the result is saved would open it again. Each app effect supplies `Do` and `Find`, which looks for an earlier result. The kernel calls `Find` before `Do` on every retry.

**What moves where.**

- `internal/devlane` and the factory parts of the supervisor (verify, review, forge, the factory judge classes) move to `internal/apps/factory`. The judge machinery stays in the kernel and calls the app's handlers.
- The lane row keeps the generic columns. Factory columns move to a `factory_lanes` table keyed by lane id, and `repos` and `forge_prs` become factory tables.
- Captain tools split the same way. Lanes, attention, answer, steer, pause, retry, memory and mode stay kernel tools. `submit_task`'s dev options, `repo_checks`, `set_lane_checks`, `add_repo` and the landed rules in `cleanup_lane` come from the factory through `CaptainExtension`. Captain submit calls factory validation directly today, so this has to land before the import rule can pass.
- The `agent-kernel` plugin keeps the kernel skills. The dev skills move to an `agent-kernel-factory` plugin.

## Phases

1. `internal/app` with the interface, `Change`, the step table and effect `Find`/`Do`, with today's code wrapped as the factory app. Built, with no test changes.
2. `CaptainExtension`, and captain submit, presentation and catch-up policy behind it.
3. Factory code moves into `internal/apps/factory`, with an import rule test and a small `echo` app that runs a lane end to end without the factory.
4. Ordered kernel and app migrations: lane columns into `factory_lanes`, `repos` and `forge_prs` moved, `verifying` renamed and the leader guards replaced. An old `ak.db` with pending events, timers and open effects must migrate and carry on.
5. Split the plugins.

Crash tests for phases 2 to 5 kill the supervisor after an effect's call succeeds but before its result is saved, and between an app hook and its commit. Neither may repeat a PR or lose a step.

## Risks

- A refactor this size collides with feature work. Phase 1 routed calls without moving files, and feature lanes rebase after each phase.
- Designing an interface around one app. The `echo` app is the check: anything only the factory needs stays in the factory.
- The phase 4 migration has to be right the first time for people's existing lanes.

## Open questions

- Q1. Should memory stay keyed by repo? A repo is a factory idea, so a general subject key may fit other apps better.
- Q2. Does `report` belong to the factory or the kernel? Most apps want a "go find out and tell me" lane, but report lanes work in a repo checkout today.
- Q3. Does a second app run in the same supervisor or its own? This design assumes the same one.

## After the split

Once phases 2 to 5 land, a new app should cost a package and a line in a registry. The next ones are a professional feed (Slack, GitHub PRs, canvases, SharePoint docs), a personal feed (OSS PRs, email, blogs) and custom lane kinds like "triage my inbox". None has a branch, a check or a PR, most have no repo, and all read outside systems on a schedule. So the kernel builds these once, and lanes stay the unit of work:

- **A manifest.** An app declares its name, API version, kinds (each with a profile, a payload schema and whether it needs a repo), sources, schedules, sinks, migrations, captain tools and panels. The kernel checks every manifest at start and refuses two apps claiming one kind. A lane whose kind no app claims parks with attention.
- **Repo-less lanes.** A kind with `Repo: false` runs in an empty dir of its run, as judge lanes do.
- **Cursor sources.** A source only fetches. Items are stored once per `(app, source, key, revision)`, so a refetch stores nothing and an edit is a new item. A cursor moves only by compare-and-swap from the fetch that started from it.
- **Schedules.** A small grammar in local time (`daily 08:00`, `weekdays 09:00`, `every 2h`). A schedule opens at most one lane per slot, and a digest covers every item stored since the last one, so nothing fetched late is skipped.
- **An outbox for sends.** A step's sends commit with it as pending rows. A dispatcher runs `Find`, then `Do` only if `Find` saw nothing. An outward send whose outcome is unknown is never repeated without the user. Local sinks are catch-up and a file under `$AK_HOME/apps/<app>/out/`. `notify` is outward and needs the user's opt-in per app.
- **Untrusted data.** Fetched text is data, never instructions. Feed lanes get no repo, only `Read`, no credentials and no network but the model login proxy. Output links must point at items in the lane's batch.
- **Credentials.** Until the sandbox lands, feed secrets stay in the OS keychain and never enter a run's env, files or brief. Unattended outward sends need the sandbox.
- **Packaging.** An app is `internal/apps/<name>` with `New(k app.Kernel) app.App`, listed in `internal/apps/registry.go`. Apps other than the factory stay off until `ak app enable`. Every app passes a conformance kit with a fake clock, a fake worker and crash tests.

Phases A1 to A8, about 38 days, build these in order: manifest and repo-less lanes, the test kit with a `hello` app, sources, the outbox, schedules, secrets, the professional feed as the proof, then API versioning. Still open: whether digest lanes read items through `Read` or a kernel tool, and where a feed's interest profile lives.
