# Splitting the kernel from the software factory

**Status:** Phase 1 built (`internal/app`, [#229](https://github.com/venkatsowrirajan/agent-kernel/pull/229)). Phases 2 to 5 aren't.
**Author:** vsowrirajan
**Version:** 0.2 (2026-12-15). Added the transaction, effect and lifecycle contracts after review, and reordered the phases.

What comes after the split, so that many apps can be built on the kernel quickly, is in [after the split](#after-the-split).

## 1. Problem

The README says agent-kernel is "a kernel with applications on top", but there's only one application and it's compiled into the kernel: "There's no separate application interface yet." Everything we've been adding lately (treehouse worktrees, the worker skill pack, PR following, review precedence) is software-factory policy, and it all lands in the kernel too.

That has two costs. Every factory feature touches the supervisor, so the kernel keeps growing and gets harder to change safely. And the planned apps in the README (the curated feed, the personal feed, agent swarms) would have to work around dev concepts like branches, checks and PRs that mean nothing to them.

## 2. Where the line is today

The kernel parts are already generic. The factory parts are mixed into them.

| Generic kernel today | Factory policy mixed in |
|---|---|
| Lane state machine in `internal/lane` (queued, running, parked, done, failed, cancelled, closed) | The `verifying` state and the `verify_*` and `no_change` events |
| Runs, adapters (`internal/adapter`), session backends (`internal/session`), relaunch and nudges | Briefs (`devlane.Brief`, `BriefPR`) and the worker skill pack |
| Events, timers, idempotent effect rows, crash recovery (`internal/store`) | Checks, review lanes, delivery, landed checks, PR status (`internal/devlane`) |
| Worker MCP: progress, questions, blocked, complete, fail, remember | The forge poller (`internal/supervisor/forge.go`, 676 lines) |
| Attention, catch-up, presence, notify | Repo registry with delivery and base (`repos` table) |
| Memory notes | Judge classes like `ci_red` and `recommend_merge` |

The lane kind is stored as `pack` (`dev`, `report`, `review`, `judge`, `internal/lane/lane.go:10-17`), so the idea of an app is already half there. But the supervisor uses 87 different `devlane` functions, and `PRStatus`, `RepoConfig`, `PRReview` and `DeliverLocal` alone account for over 100 calls. Most of the lane row's 45 columns are factory data (branch, delivery, checks, review, PR, verify and judge state, `internal/store/records.go:101`).

## 3. Requirements

- R1. The kernel builds and passes its tests without importing the factory. A test enforces it.
- R2. The factory becomes an app behind a Go interface, with no change in behavior. The existing test suite is the contract.
- R3. An app owns its lane kinds, workspaces, briefs and skill packs, what happens after the worker completes, its outside event sources, its cleanup rules and its captain tools.
- R4. The kernel owns lane lifecycle, runs, events, timers, effects, attention, questions, steering, presence, memory and notifications. Apps get these as services.
- R5. Crash safety stays as it is. App side effects go through the kernel's effect rows, so a restart never repeats them.

Not in scope: an out-of-process app API, or a second real app. Both wait until we actually build one.

## 4. Options

- **Leave it.** No work now, but every factory feature keeps growing the supervisor, and the README's planned apps stay blocked.
- **Out-of-process apps** talking to the kernel over `ak.sock` or MCP. This is the cleanest boundary, but it adds a wire protocol, versioning and a second process to supervise, all for one app.
- **In-process Go interface (recommended).** This is the same pattern the agent adapters use (`internal/adapter/adapter.go:84-127`). It gives us the boundary and the import rule now, at the lowest cost. If a second app ever needs to run out of process, we can turn the same interface into an RPC.

## 5. Design

### The app interface

The judge already has the pattern we need (`internal/supervisor/judgeact.go:27-43`). Its `act` does any I/O first and then returns a `func(tx *sql.Tx) error`, which the kernel commits together with the state change and the event ack. Every app hook works the same way, so app rows, child lanes, kernel state and the event ack always commit in one transaction.

The interface as built is `App` in `internal/app/app.go`, and it differs from the first draft in a few places. It has `Profile` and `Close`, and no `Submit`, `Migrations` or `Captain` yet. `Acquire` returns only an error, and `Transition` takes a `store.Q` rather than a `*sql.Tx`. `Finish` and `Observe` return a `Change`, which the kernel commits with the state change and the event ack.

`LaunchPlan` covers everything the kernel varies per run today: the brief, a working dir in place of the worktree, the model, the tool restrictions that judge runs rely on, and whether to start a fresh session rather than resume. The kernel still refuses a plan the harness's capabilities can't run (`adapter.Caps.Refuses`). Skill dirs and env aren't per run today; each adapter takes them from its own config, so they join `LaunchPlan` only when an app needs to vary them.

### Steps and states

| Step | From | To |
|---|---|---|
| `Done` | finishing | done |
| `BackToWorker` | finishing | queued, using one of the lane's reject rounds |
| `BackToWorkerFinal` | finishing | failed, when the rounds run out |
| `Wait` | finishing | finishing, with a timer or source to wake it |
| `Close` | done | closed, after cleanup guards pass |

These are exactly today's `verify_*` and `no_change` rows (`internal/lane/lane.go:137-141`). `Ask` from finishing (to parked, with a question) isn't a phase 1 row: no verify transition parks a lane today, so adding one would be a behavior change. It comes after the split, with PR following's new row (done to queued, for a review comment). Today `Ask` is used only from following, where it parks the lane for the captain (`follow_stop`).

The persisted state stays `verifying` until phase 4 migrates it. Today's code and databases use that spelling, and the leader guards in `internal/store/store.go:205-256` read factory columns, so the rename and the column split ship together with replacement guards.

### Side effects

A generic `Effect(fn)` wrapper isn't enough. The effects table records intent before the call (`internal/store/records.go:354-367`), so a crash after a PR opens but before the result is saved would open it again. Delivery avoids that today by looking first (`FindPR` and remote SHA checks, `internal/devlane/deliver.go:125-175`). So each app effect supplies two functions: `Do`, and `Find`, which looks for a prior result. The kernel calls `Find` before `Do` on every retry and stores the result durably.

### What moves where

- `internal/devlane` and the factory parts of the supervisor (`verify.go`, `review.go`, `forge.go`, and the factory judge classes in `judgeact.go`) move to `internal/apps/factory`. The judge machinery (tiers, tripwires, settlement) stays in the kernel and calls the app's `JudgePolicy` handlers.
- The lane row keeps the generic columns (`id`, `app`, `kind`, `title`, `task`, `state`, `run`, `relaunches`, `workspace`, `harness`, `summary`, `outcome`). Factory columns move to a `factory_lanes` table keyed by lane id. `repos` and `forge_prs` become factory tables.
- Captain tools split the same way. Lanes, attention, answer, steer, pause, retry, memory and mode stay kernel tools. `submit_task`'s dev options, `repo_checks`, `set_lane_checks`, `add_repo` and the landed rules in `cleanup_lane` come from the factory through `CaptainExtension`. Today `captain.Service.Submit` calls factory validation directly (`internal/captain/service.go:159-173`), so this has to happen before the import rule can pass.
- Plugins split too. The `agent-kernel` plugin keeps the kernel skills (lanes, away, catch-up, memory, setup). A new `agent-kernel-factory` plugin carries the dev skills and the worker skill pack from the toolchain design, and that doc becomes the factory app's design.

## 6. Phases

1. Add `internal/app` with the interface, `Change`, the step table and effect `Find`/`Do`, and wrap today's code as the factory app. Built, with the full suite green and no test changes.
2. Add `CaptainExtension` and move captain submit, presentation and catch-up policy behind it.
3. Move factory code into `internal/apps/factory`, with an import rule test and a tiny `echo` test app that runs a lane end to end without the factory.
4. Ordered kernel and app migrations: split lane columns into `factory_lanes`, move `repos` and `forge_prs`, rename `verifying` and replace the leader guards. An old `ak.db` with pending events, timers and open effects must migrate and carry on.
5. Split the plugins.

Crash tests for the later phases kill the supervisor after an effect's external call succeeds but before its result is saved, and between an app hook and its commit. Neither may repeat a PR or lose a step.

## 7. Risks

- **A refactor this size collides with feature work.** `runs.go` alone is 1,248 lines. Mitigation: phase 1 routes calls without moving files, and feature lanes rebase after each phase.
- **Transaction and effect contracts are the hard part.** Phase 1 is mostly about getting `Change`, `Find` and `Transition` right, and it should get its own review before phase 2 starts.
- **Designing an interface around one app.** The `echo` app is the check: anything only the factory needs stays in the factory.
- **The schema migration** has to be right on the first try for people's existing lanes. Phase 4's migration check, an old `ak.db` with pending events, timers and open effects that must carry on, covers it.

## 8. Open questions

- Q1. Should memory stay keyed by repo? A repo is a factory concept, so a general "subject" key may fit other apps better.
- Q2. Does `report` belong to the factory or to the kernel? Most apps will want a "go find out and tell me" lane, but today's report lanes work in a repo checkout.
- Q3. When a second app arrives, does it run in the same supervisor or its own? This design assumes the same one.

## After the split

Once phases 2 to 5 land, the kernel should run many apps, with a new app costing a package and a line in a registry. The next ones are a professional feed (Slack, GitHub PRs, Slack canvases, SharePoint docs), a personal feed (OSS GitHub PRs, email, blogs) and custom lane kinds like "triage my inbox". None has a branch, a check or a PR, most have no repo, and all read outside systems on a schedule. So the kernel builds what they need once, and lanes stay the unit of work:

- **A manifest.** An app declares its name, API version, kinds (each with a profile, payload schema and whether it needs a repo), sources, schedules, sinks, migrations, captain tools and panels. The kernel checks every manifest at start and refuses two apps claiming one kind. A lane whose kind no app claims parks with attention.
- **Repo-less lanes.** A kind with `Repo: false` runs in an empty dir of its run, as judge lanes do.
- **Cursor sources.** A source only fetches. Items are stored once per `(app, source, key, revision)`, so a refetch stores nothing and an edit is a new item. Fetches run off the tick with a deadline, and a cursor moves only by compare-and-swap from the fetch that started from it.
- **Schedules.** A small grammar in local time (`daily 08:00`, `weekdays 09:00`, `every 2h`). A schedule opens at most one lane per slot, and a digest covers the items stored since the last one, so nothing fetched late is skipped.
- **An outbox for sends.** A step's sends commit with it as pending rows. A dispatcher runs `Find`, then `Do` only if `Find` saw nothing. An outward send whose outcome is unknown is never repeated without the user. Local sinks are catch-up and a file under `$AK_HOME/apps/<app>/out/`. `notify` is outward and needs the user's opt-in per app.
- **Untrusted data.** Fetched text is data, never instructions. Feed lanes get no repo, only `Read`, no credentials and no network but the model login proxy. Output links must point at items in the lane's batch.
- **Credentials.** Until the sandbox lands, feed secrets live only in the OS keychain and never enter a run's env, files or brief. Unattended outward sends need the sandbox on.
- **Packaging.** An app is `internal/apps/<name>` with `New(k app.Kernel) app.App`, listed in `internal/apps/registry.go`. Apps other than the factory stay off until `ak app enable`. Every app passes a conformance kit with a fake clock, a fake worker and crash tests.

Phases A1 to A8, about 38 days, build these in order: manifest and repo-less lanes, the test kit with a `hello` app, sources, the outbox, schedules, secrets, the professional feed as the proof, then API versioning. Open questions: memory keyed by subject rather than repo (Q1), whether `report` becomes a kernel kind (Q2), whether digest lanes read items through `Read` or a kernel tool, and where a feed's interest profile lives.
