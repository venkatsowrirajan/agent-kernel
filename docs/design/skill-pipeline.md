# The skill pipeline

**Status:** Proposed
**Version:** 1.3 (2026-12-25)
**Supersedes:** the parts of [toolchain-composition.md](toolchain-composition.md), [skills.md](../skills.md), [checks-and-review.md](../checks-and-review.md) and PR 305's [dashboard.md](dashboard.md) listed in [§12](#12-what-this-supersedes).

## 1. Goal

We want agent-kernel and software-factory-skills to work as one system. Every lane on any repo runs the pack's required skills for its kind. The kernel records that each required skill was invoked and gates on that evidence, not on a fixed sequence. The aim is principal-engineer quality without giving up velocity, and agent-kernel is the first repo to dogfood it.

The split of jobs comes from VISION.md:

- The pack owns **how** each stage is done and **which** skill does it.
- The kernel owns **when** a stage runs, the **evidence** that it ran, the **gates** and the **measurements**. All of it is rule code with no model call (VISION.md:35, :82).
- Worker and reviewer text is data. The kernel reads only typed fields from it, never prose (VISION.md:45-47).

Anything marked **pending** is the doc's recommendation, not a decision. The user decides those, and [§13](#13-pending-decisions-and-open-questions) lists them. The implementation lanes are at the end, in [§14](#14-implementation-lanes).

## 2. Decisions

These are decided, and later lanes build to them.

**D1. The kernel's own review is removed.** There's no kernel-written rubric anymore. Review is done only by factory-reviewer skills, and every review the kernel starts reports through the verdict contract in [§7](#7-review-verdict-contract).
- `reviewLook`, `reviewRequest` and their severity variants (`brief.go:348-360`) go, and so do the PR-text criteria in `reviewDescription` (`brief.go:340-346`). They stay only while a `kernel` or `''` review cycle is still running ([§6](#6-review-settings-migration)), and K18 removes them once none is.
- On a PR, review repeats until a round comes back with 0 blocking and 0 should_fix, the same bar as D9. In the user's words: "It should always go through the review lanes and get reviewed thoroughly until no blockers or serious fixes that should be done before a merge recommendation from kernel".
- Report lanes the captain submits on a PR stay prose. Where each review runs is in [§4.3](#43-where-review-runs).
- Since only pack skills review, review with no reviewer plugin (unpinned, or a pin without `factory-reviewer`) is refused, with advice to pin a pack or turn review off (K8).

**D2. The pack owns which skill each stage runs**, through `registry.json` `roles.*.entry` (software-factory-skills PR 22). The kernel owns when it runs, validates the map at pin time, and keeps PR 308's built-in map as the fallback.

**D3. implement chains validate, then simplify, inside the pack.** The kernel doesn't run each stage as its own run. It gates on recorded evidence that each required stage's skill was invoked.

**D4. Missing evidence is recorded in shadow first,** then refused per repo through `require_stages`.

**D5. `pr_review` is `auto` for agent-kernel and `off` elsewhere.** It's a repo knob of its own, separate from `review`. On agent-kernel the kernel runs the pack's `review-pr` (factory-reviewer) itself on each new head, never a kernel rubric, live from day one (D13).

**D6. One global skills pin** for now (meta `skills_pin`, `internal/skills/skills.go:33`).

**D7. The relay duplicates in `~/.copilot/skills` are the user's to remove.** They are `implement`, `review`, `review-pr`, `validate`, `simplify`, `pr-fix`, `open-pr`, `deliver-pr`, plus the enabled `ship-it` and `prepare-pr`. This doc only notes them. Worker homes are already isolated from them (`docs/skills.md:70`, :93).

**D8. The merge recommendation is a kernel rule,** never a model call ([§9](#9-merge-recommendation)).

**D9. The merge-recommendation bar is the user's.** In their words, "agent-kernel should strictly rely on the review skills for merge recommendation".
- A recommendation needs the latest review-pr run on the PR's current head to have recorded skill evidence and a structured verdict with 0 blocking and 0 should_fix. Nits don't block.
- It also needs green required CI, no open question, steer or failed gate, and a fresh read of a mergeable PR.
- The kernel reads only the verdict's severity counts and reviewed head ([§9](#9-merge-recommendation)).
- Each recommendation and its outcome are recorded and its accuracy measured ([§10](#10-data-model), [§11](#11-quality-measurement)), because, in the user's words, "this can be used to incrementally improve the system to measure how many times the recommendations were wrong".

**D10. No outstanding changes request is part of the bar.** The user made it required: no reviewer's latest review on the PR may be `CHANGES_REQUESTED` (condition 4 of [§9](#9-merge-recommendation)). Today's code and VISION already require it. The green item isn't raised while changes are asked (`internal/supervisor/forge.go:718-719`), and VISION.md:17 lists it among the standing-approval gates.

**D11. The pre-delivery reviewer switch ships live.** K8 swaps the kernel rubric for the pack's `review` with no shadow period. This is a user-approved exception to VISION.md:39 ("shadow first"), because the swap is like for like: a reviewer that already gates every push is replaced by another one, and no new step starts acting on a model's verdict. We don't build a `review: shadow` value for pre-delivery.

**D12. Kernel questions on a followed or done lane are answered without parking it.** Today an answer reaches a kernel handler only on a parked lane (`internal/supervisor/captain.go:632-641`), and the kernel's questions park the lane they ask about (`internal/supervisor/rotation.go:83-96`). The PR loop's questions ([§5.5](#55-questions-in-the-loop)) are asked on a `following` lane, and the one after an unfollow on a lane that is no longer followed. Each gets its own answer handler, routed by the open question rather than by the lane's state. Answering it neither parks the lane nor stops it following, unless the chosen answer is `unfollow`.

**D13. The PR loop ships live on agent-kernel.** The kernel runs the pack's `review-pr` on each new head, with findings rounds and the merge recommendation, from day one. There's no `pr_review: shadow` value. This is a user-approved exception to VISION.md:39 ("shadow first") for the PR loop, next to D11's for the pre-delivery switch.

**D14. A PR unfollowed before any clean head gets an acknowledge-only question.** When following is turned off (`ak follow -off`) before any head came back clean, and not by a loop question's `unfollow` answer, the kernel asks one question saying no AI review has passed the PR's code. Its only answer is `acknowledge`. The lane stays `done`, and nothing else runs.

**D15. agent-kernel turns the pack's pre-delivery `review` off.** Its PRs get the PR loop (`pr_review: auto`, the pack's `review-pr` live, D5 and D13) plus the captain's factory-reviewer report lane, and no pre-delivery review. The user's reason: a pre-delivery review would be a third review of the same change. So on agent-kernel every push goes out after the kernel checks only, whatever [P1](#p1-no-pre-delivery-review-on-pr-lanes) decides for other repos.

## 3. Why: what the audit found

The gap audit (report lane l5dcfdb, 2026-12-23) found five problems.

- **No stage's skill is guaranteed.** The dev brief names only write-like-me (`internal/devlane/brief.go:109`). The follow brief (`internal/devlane/follow.go:381-419`) and the review brief (`brief.go:288-338`) name no skill. Skills load by lane kind (`internal/skills/skills.go:48-56`) and get picked up only from their descriptions. The pack's implement ends with "no next skill was invoked" (software-factory-skills `plugins/factory-worker/skills/implement/SKILL.md:96` at cf08285), so validate and simplify never run.
- **The kernel's review is the weakest gate.** It carries its own rubric (`brief.go:348-360`). Severities are set only by rotation or the judge config (`internal/supervisor/review.go:58`), and they were off on all 194 agent-kernel review lanes. Across PRs #257 to #303 the audit classified 66 defects: about 14 caught by kernel review, about 42 by the owner's PR review, 3 by Greptile and 7 after merge. Kernel review approved heads in which the owner then found High or must-fix bugs (#294, #295, #274, #263, #291, #292).
- **Nothing records that a stage ran.** The PostToolUse hook fires on every tool (`internal/adapter/claude/claude.go:149-151`). `ak hook` reads the payload only for Claude's stop and login checks (`cmd/ak/main.go:2087-2090`), so for PostToolUse and every Copilot event it keeps only the event kind. `ak mine` attributes evidence by matching skill names in text (`internal/captain/mine.go:255-262`), and it filed 42 of 43 lanes as `unattributed`.
- **Rules are written twice.** Fix-round triage is in `follow.go:400-410` and in pr-fix. The review rubric is in `brief.go:348-360` and in review-core. The pack's review defaults to light depth (`plugins/factory-reviewer/skills/review/SKILL.md:23-25`).
- **Defects by the earliest stage that should have caught them:** implement about 32, validate about 17, clarify/plan about 12, simplify about 5.

## 4. How a lane runs

### 4.1 Stages

| Stage | Skill (role context) | Triggered by | Evidence recorded | Gate |
|---|---|---|---|---|
| Clarify, plan | factory-captain `clarify`, `plan` | the captain, in the user's chat, before `submit_task` | the optional `plan` field on `submit_task` (K16), stored on the lane | none, measured only (**pending**, [Q3](#q3-plan-artifact)) |
| Implement | `implement` (`dev`) | the kernel, at each dev run, through PR 308's `## Skill` section | `run_skills` row | `require_stages.dev` |
| Validate | `validate` | the pack: implement invokes it before returning | `run_skills` row, plus the new `validation` field on `complete` (K6) | `require_stages.dev` |
| Simplify | `simplify` | the pack: implement invokes it after validate, on every diff (**pending**, [Q2](#q2-simplify-always-or-above-a-size)) | `run_skills` row | `require_stages.dev` |
| Kernel checks | none | the kernel, after `complete` (unchanged) | the check run (unchanged) | a failing check returns the lane (unchanged) |
| Pre-delivery review | `review` (`review`) | the kernel, after checks pass, when `review` is on. Which delivery modes get it is in [§4.3](#43-where-review-runs) | `run_skills` row in the review lane, and a `review_verdicts` row | clean verdict on the checked head |
| PR review (`pr` lanes) | `review-pr` (`review.pr`, new) | the kernel, when `pr_review` is `auto`: on delivery, on each new head of a followed PR, and once more on a clean head when rotation needs a second model (under P14(a)) ([§5](#5-pr-review-lanes)) | `run_skills` row in the PR review lane, and a `review_verdicts` row | findings start a fix round. A clean verdict feeds the merge recommendation |
| Captain-submitted PR review | `review-pr` (`report.pr`) | the captain, as today (`plugins/agent-kernel/skills/agent-kernel/SKILL.md:25`) | `run_skills` row | none. It stays a report lane with prose findings |
| Fix round | `pr-fix` (`dev.follow`) | the kernel, on each follow round (unchanged trigger) | `run_skills` rows | `require_stages.dev.follow` |

Inside implement, the pack runs simplify after validate, so validate's verdict doesn't cover simplify's edits. Simplify must not change behavior, and the kernel checks run after `complete` on the final tree.

When a repo turns `require_stages` on, the default is D3's skills plus the fix round's entry skill. If [Q2](#q2-simplify-always-or-above-a-size) goes to (b), `simplify` leaves the `dev` default, since it would no longer run on every diff:

```json
"require_stages": {"dev": ["implement", "validate", "simplify"], "dev.follow": ["pr-fix"]},
"stage_mode": "shadow"
```

Adding `validate` to `dev.follow`, and gating the `review` and `review.pr` contexts, goes beyond D3 and is **pending** ([P5](#p5-stage-gates-beyond-d3)). K6 builds it under P5(b).

### 4.2 What evidence counts

The gate asks one thing: did each required skill run in this attempt? It's checked per attempt, not per run, and the order inside an attempt isn't gated in v1. The order is recorded (`run_skills.seq`) for measurement only.

An attempt is the runs of the lane in one context since the last of these:
- the lane's start
- its last delivered head
- a review bounce (a pre-delivery `changes` verdict that returned it)
- the start of a follow, steer or findings round. A round that ends `no_change` delivers no head, so without this boundary a second round on the same head would reuse the first round's evidence.

A retry after a failed check, a relaunch or a resume is a new `store.Run` (`internal/supervisor/runs.go:744-746`) whose brief carries the kernel's feedback (`brief.go:133-134`). It stays in the same attempt, so a lint-only retry that doesn't run validate again isn't refused. A run that fixes review findings starts a new attempt and must show its own evidence.

### 4.3 Where review runs

| Delivery | `pr_review: off` | `pr_review: auto` |
|---|---|---|
| `pr` | `review` on: the pack's `review` before each push, as today's review runs before each push (`docs/checks-and-review.md:71`) | the PR loop ([§5](#5-pr-review-lanes)). Whether pre-delivery review is also dropped is **pending** ([P1](#p1-no-pre-delivery-review-on-pr-lanes)). On agent-kernel it's off anyway (D15) |
| `local`, `push` | `review` on: the pack's `review` before delivery | same, `pr_review` doesn't apply |
| `no-mistakes` | `review` on: the pack's `review` before the hand-off | same |

If P1 drops pre-delivery review, it drops it only for a lane that will be followed. `follows(l)` can't tell us that on a first push: it's false while `PRURL` is empty (`internal/supervisor/forge.go:836-850`, :837), and `deliver()` picks the review step in its step switch (`internal/supervisor/verify.go:434-438`) before the first push sets `PRURL` (:283). So K9b adds `willFollow(l)`: a dev lane with `pr` delivery, a `PRFollower` forge, and `Follow` and `NoFollow` read as `follows` reads them (`forge.go:840-850`), without the `PRURL` check. `deliver()`'s step switch uses it.

**no-mistakes** (`internal/devlane/deliver.go:22-24`). The kernel never sees a PR for these lanes, so it treats them like `push`. The pipeline's own review runs after the hand-off, as today (`docs/checks-and-review.md:148`). A user who wants only one AI pass turns `review` off for that repo.

### 4.4 Harnesses

| | Claude Code | Copilot CLI |
|---|---|---|
| Entry call in the brief | `call the Skill tool with skill "factory-worker:implement"` (PR 308) | `call the skill tool with skill "implement"` (PR 308) |
| Skills loaded | `--plugin-dir <pack>/plugins/<plugin>` in an isolated `CLAUDE_CONFIG_DIR` (`docs/skills.md:93-103`) | `--plugin-dir` in an isolated `COPILOT_HOME` (`docs/skills.md:70-77`) |
| Evidence source | `PostToolUse` with `tool_name: "Skill"` and the skill in `tool_input` (to be confirmed by K3's fixture). It shows the skill was invoked, not that the stage finished | `postToolUse` (`internal/adapter/copilot/copilot.go:132`, :142). The payload shape is a **spike** ([§8.2](#82-copilot-spike)) |
| Gate before the spike lands | shadow or enforce, per repo | shadow only. A Copilot run is never refused for missing evidence |
| Merge recommendation | normal | none until K5 (D9). P12(b) would amend that ([P12](#p12-copilot-reviewed-repos-before-k5)) |
| Captain stage | factory-captain plugin in `~/.claude/settings.json` | factory-captain plugin, plus the user's relay duplicates (D7) |

Bare names are ambiguous on Copilot when two loaded plugins ship the same skill (software-factory-skills PR 22, tested on Copilot CLI 1.0.130-3). A worker loads one plugin dir, so worker lanes don't hit this. A captain session that loads factory-captain and factory-reviewer does.

## 5. PR review lanes

The automatic PR review is a **review lane** (`lane.KindReview`), not a report lane, because only review lanes get the `approve` and `request_changes` tools (`internal/worker/relay.go:83-84`) that `ParseReview` checks (`internal/worker/review.go:26-44`). It differs from a pre-delivery review lane in two ways. Its role context is `review.pr`, whose entry is `review-pr`. And it carries the PR number and its saved PR context the way report lanes do (`brief.go:81-94`). The pack adds the `review.pr` context to PR 22's list (F1). Report lanes on a PR keep `report.pr` and stay as they are.

### 5.1 When a PR review runs

- **One at a time per lane, and never during a fix round.** A PR review starts only when the dev lane is `following` and no round is running.
- **A steer during a PR review.** The steer starts its round at once, as a steer to a followed lane does today, and the running PR review is dropped. After the round, a PR review starts on the lane's head, whether or not the round pushed.
- **A new head mid-review.** The kernel pushes only in a round, and no PR review runs during one, so a new head mid-review is someone else's push. Today a read that sees it twice parks the lane (`internal/supervisor/forge.go:1008-1018`). That park writes no question. It sets only the reason and an Ask step, which becomes `FollowStop` (`internal/lane/lane.go:177`). Decisions are inserted only at `events.go:164`, `checksgate.go:37`, `rotation.go:94` and `sizegate.go:81`. So `answer_question` on that lane is refused with "has no open question" (`captain.go:668-675`), and resume (`captain.go:628-629`) or `ak follow` brings the lane back. The running PR review is dropped as `stale` when the lane leaves `following`, and its findings aren't routed.
- **A stale run on an unchanged head.** `seen.Moved` can be set by a read racing the kernel's own push, and the next matching read clears it (`forge.go:1020`) with the head unchanged. So if the latest PR review run on the unchanged delivered head is `stale`, the lane is still `following` with nothing running, and `seen.Moved` is empty, the kernel starts a new PR review of that head (K9b).
- **Budget.** Findings rounds count against the follow-round budget, `MaxFollowRounds` (`internal/devlane/checks.go:94-99`, used at `forge.go:1053-1060`). Using `review_rounds` instead is **pending** ([P8](#p8-pr-loop-budget)).

### 5.2 Deferred forge items

Forge events that a read finds while a PR review runs (human comments, red CI, a conflict) start no round. They're **deferred**. Today any non-empty read starts a round (`internal/supervisor/forge.go:1049-1060`), so K10 adds the deferral.

A deferred item isn't stored at all. The read leaves it unseen, as the budget check does (`forge.go:1053-1055`), so every later read finds it again from the PR's current state. A CI failure that a rerun fixed, or a comment that was deleted, just isn't found again. The read only records that something was deferred, in a new `FollowSeen.Deferred` field holding the kinds it found. Each read overwrites it, and a round's start clears it. Items are still marked seen when their round ends, as today (`FollowSeen.Pending` at `forge.go:1061`, `seen.Pending.Mark` at `forge.go:1158`).

No round starts from `prReviewed()` itself. When the PR review ends, the kernel asks for a forge read at once, and that read builds the round:
- `changes`: `prReviewed()` records the verdict as owed ([§5.3](#53-findings-rounds)), and the read starts one round with the findings plus everything it finds.
- `approve`, `failed` or `invalid`: if the read finds anything, it starts one round with only that, before any retry, second rotation review or dead-end question. The PR review after that round reviews its head.
- `stale` from a steer: the steer's round runs, and the first read after it ends finds the deferred items, as it would any others.
- `stale` because the lane left `following`: nothing reads the PR, and the items stay unseen, as for any unfollowed lane.

Under [P14](#p14-additions-to-d9)(a), a non-empty `FollowSeen.Deferred` counts as a pending round for condition 5 of [§9](#9-merge-recommendation), so no recommendation is given while anything is deferred.

### 5.3 Findings rounds

A verdict with blocking or should_fix findings adds the kind `findings` to the round. A head with 0 blocking and 0 should_fix (D9's bar) starts no findings round.

- **Kinds.** `FollowFound.Kinds()` (`internal/devlane/follow.go:124-137`) gains `findings` after `conflict`, so `FollowRound` stays a comma list, for example `review,findings`. `FollowFound.Empty()` (`follow.go:120-122`) counts findings too, and the `MaxFollowRounds` check (`forge.go:1053-1060`) applies to findings rounds too. The pack's findings reach the worker quoted.
- **Routing a verdict exactly once.** `prReviewed()` handles an accepted `changes` verdict in the same transaction that stores it, by setting a new `FollowSeen.Owed` field (next to `follow.go:61-76`) to the verdict's id. The next read builds a `FollowFound` with that verdict's findings plus whatever it finds, and starts the round through the existing follow path (`forge.go:1061`). When the round ends, `Mark` marks its forge items as today (`forge.go:1158`), a new `FollowSeen.Verdict` field is set to the owed id, and `Owed` is cleared. A verdict whose id is at or below `FollowSeen.Verdict`, or equal to `Owed` while its round runs, is never routed again, so a restart or a second read can't start a second round from it.
- **No PR reply for findings.** Today a no-thread round whose kinds contain `review` posts the worker's summary on the PR (`internal/supervisor/forge.go:1167-1180`). The new rule:
  - Kinds without `review` (a findings-only round, alone or with `ci` or `conflict`): no reply. The summary stays in the kernel.
  - `review` without `findings`: unchanged.
  - `review` and `findings` with no threads: the reply is created at `approval` status, as `pr_replies: ask` does (`forge.go:1174-1177`), so the user sees it before the pack's findings can reach the PR through the summary.
  - Any round with threads: only the thread replies are posted, as today.
  - In every case `pr_replies: off` still posts nothing (`forge.go:1167`).

### 5.4 Leaving following

A following lane can't be cancelled or paused. Its only exits are a fix round, a kernel park, unfollow, the PR merging or closing, cleanup and discard (`internal/lane/lane.go:175-185`). On every exit but a fix round, which no PR review overlaps, the kernel finds the running PR review by its `running` row, drops it and stores it `stale` (K9b).

If following was turned off (`ak follow -off`) before any head came back clean, and not by answering a loop question with `unfollow`, no AI review has passed the PR's code. The kernel asks D14's question, whose only answer is `acknowledge`, and the lane stays `done`.

### 5.5 Questions in the loop

The loop asks three kinds of question: the dead-end question below, the no-reviewer question at a PR review's start ([§7](#7-review-verdict-contract)), and D14's question after an unfollow.

**Answering them (D12).** They're raised as kernel questions without an Ask step, so the lane keeps its state. Each records which handler answers it, and `answer_question` routes to that handler ahead of today's parked-lane checks (`internal/supervisor/captain.go:632-641`). The handler does what the answer says and nothing else. The lane stays `following` (or `done`) unless the answer is `unfollow`, and every loop question's `unfollow` ends the loop without D14's question. While a question is open, condition 5 of [§9](#9-merge-recommendation) gives no recommendation.

**Dead ends.** Three cases leave the loop with nothing to start. How to handle them is **pending** ([P15](#p15-pr-loop-dead-ends)). Until the user picks, the kernel raises a question in each, so a lane is never left `following` with nothing owed:
- a findings round ends `no_change` on the same head, so the latest verdict there is still `changes`
- a PR review ends `failed`, with no verdict
- a second PR review on the same head ends `invalid`, right after an `invalid` one.

The dead-end question works like `reviewLimit`'s (`internal/supervisor/rotation.go:83-96`), but it's raised without leaving `following`. Its options are **pending** too (P15). Proposed:
- `review again` starts one more PR review of the same head, on the next model in the rotation, or the same model without one.
- `wait for a new head` starts no PR review on this head and gives it no recommendation. The next head (a steer's push, or a foreign push the user accepts) starts one as usual.
- `unfollow` turns following off as `ak follow -off` does, and ends the loop without D14's question, since the user just answered one about this head.

**Recommend** `review again`.

**When the lane leaves following with a loop question open.** Today an open review-limit, size or no-checks question refuses a steer (`internal/supervisor/captain.go:609-617`). A loop question doesn't. On every exit from `following`, an open loop question (dead end or no reviewer) is withdrawn and recorded `stale`:
- a fix round: a steer, or a read that starts a human, CI or conflict round (`lane.go:175-176`)
- a park (:177)
- `ak follow -off` (:178)
- the PR merging or closing (:180, :182)
- cleanup and discard (:184-185).

So `review again` can never start a PR review on a merged or closed PR, and an unfollow with a dead-end question open leaves only D14's question. If the lane comes back to `following` in the same situation (the same head and latest verdict for a dead end, or a pin still without `factory-reviewer`), the kernel asks again. D14's own question is withdrawn as `stale` when `ak follow` takes the done lane back to `following` (`lane.go:173`), since the loop runs again. A foreign-push park (`FollowStop`, `lane.go:177`) raises no question at all (`internal/supervisor/forge.go:1015-1018`). `answer_question` on that lane is refused (`captain.go:668-675`), and resume (`captain.go:628-629`) or `ak follow` brings it back to `following`, where a withdrawn loop question is asked again if its situation still holds.

### 5.6 Rotation

With `review_models` set, each PR review takes the next model.
- Under [P14](#p14-additions-to-d9)(a), a head is clean when the latest review from each of the last two distinct models in the rotation, on that head, is clean, as `docs/checks-and-review.md:63` defines it for pre-delivery. So after a clean verdict on a head, the kernel starts one more PR review of that head with the next distinct model.
- Without P14(a), one clean run is enough. A single-model rotation, or no rotation, needs one clean run either way.
- Runs that ended `invalid`, `failed` or `stale` are skipped when finding those two. Pre-delivery `cleanRounds` counts them as not clean (`internal/supervisor/rotation.go:331-333`), which there only means another round. In the PR loop such a run says nothing about the code. It goes to the retry and dead-end handling above, and condition 1 of [§9](#9-merge-recommendation) already withholds the recommendation while the latest run on the head isn't clean. Counting it again would only start a review that repeats one already owed.

### 5.7 State and routing

A PR review must not touch the pre-delivery review state. `startReview` writes `VerifyStep`, `ReviewLane` and `ReviewCycle` on the dev lane (`internal/supervisor/review.go:65-71`), and `reviewed()` drops any verdict for a lane that isn't `verifying` at `StepReview` (`review.go:147-148`). A following lane is neither. So K9a builds the review lane the way `startReview` does (`review.go:55-59`), skips the dev-lane writes, and keeps its own state:

- **ID.** `<lane>-p<n>`, where n is one more than the dev lane's `kind = 'pr'` rows in `review_verdicts`, inserted in the same transaction. Pre-delivery rounds keep `<lane>-r<round>` (`review.go:49-50`), so the two never collide on `lanes.id` (`internal/store/schema.sql:50`).
- **Rotation position and retry.** These come from the dev lane's `kind = 'pr'` rows, not from `ReviewCycle.Next` and `Retry`. The next model follows the latest row's model in the rotation. A latest row that's `invalid` is retried once on the same model. A second `invalid` row in a row, or a `failed` row, is a dead end ([P15](#p15-pr-loop-dead-ends)).
- **Kind on the review lane.** A new `lanes.review_kind` column: `''` for pre-delivery, `pr` for PR reviews.
- **Routing.** `reviewEnded` (`review.go:92-111`) sends a `pr` lane's end to a separate `prReviewed()` path instead of the `kernel.reviewed` event. `prReviewed()` checks four things: the dev lane is `following`, its `running` row names this lane, the review lane's `StartAt` is the dev lane's delivered head (`DeliveredHead`, `forge.go:1004`), which the last read matched, and `seen.Moved` is empty. The last check matters because a read that sees a foreign head for the first time only sets `seen.Moved` and saves, with no question yet (`forge.go:1011-1013`). Without it, a verdict on the old head would still be routed. A verdict that fails any check is stored `stale` and not routed.
- **Scorecard.** The blocking-per-PR count reads every review lane with `review_of` set (`internal/store/scorecard.go:34-37`). It filters on `review_kind = ''`, and so does `blockingFindings` (`scorecard.go:167-191`), which today reads every `changes` review lane with `review_of` set. PR review findings get their own measures in [§11](#11-quality-measurement) and their own path into `ak mine` (K14).

## 6. Review settings migration

| Setting | Today | After |
|---|---|---|
| `review` (`ak submit -review`, `ak checks -review`, `ak lane-checks -review`: `cmd/ak/main.go:698`, :883, :941) | a fresh worker reviews before every push with the kernel rubric | Same knob and precedence, now the pack's `review`, where [§4.3](#43-where-review-runs) says. agent-kernel turns it off (D15) |
| `pr_review` (new repo knob) | none | `auto` or `off`, default `off`. `auto` starts the PR loop on `pr` lanes. It needs following: `auto` is refused on a repo with `no_follow` (`internal/devlane/checks.go:52-55`) and on a lane with following off, and `ak follow -off` on a lane in the loop before any head came back clean raises D14's question ([§5.4](#54-leaving-following)). Refusing rather than falling back to pre-delivery review is **pending** ([P16](#p16-pr_review-auto-with-following-off)). There's no `shadow` value (D13) |
| Review with no reviewer plugin (unpinned, or a pin without `factory-reviewer`) | kernel rubric, user's own setup | `review: on` and `pr_review: auto` both refused with advice, per D1 (K8, K9b) |
| `Severities` (`internal/store/records.go:89-91`, set at `review.go:58`) | off unless rotation or judge config | Always on for PR review lanes. For pre-delivery lanes, **pending** ([P4](#p4-clean-bar-and-severities)). The column stays for old lanes |
| Clean rule | no blocking finding. `should_fix` and `nit` go to the worker as optional (`brief.go:135-142`, `docs/checks-and-review.md:63`) | PR loop: 0 blocking and 0 should_fix (D1, D9). Pre-delivery: **pending** ([P4](#p4-clean-bar-and-severities)) |
| `review_models` rotation (`docs/checks-and-review.md:50-69`) | picks the reviewer per round. A clean head needs the latest review from each of the last two distinct models clean | Unchanged for pre-delivery. The PR loop applies the two-model rule only under [P14](#p14-additions-to-d9)(a), as in [§5.6](#56-rotation) |
| `review_rounds` | round budget per delivery, then a captain question | Unchanged for pre-delivery. The PR loop uses the follow budget (**pending**, [P8](#p8-pr-loop-budget)) |
| `review_harness`, `review_model`, `review_reasoning_effort` | reviewer selection | Unchanged, and they apply to PR review lanes |
| In-flight lanes | | The new `lanes.review_brief` column, below |

**In-flight lanes and `review_brief`.** Each review round is a new lane (`internal/supervisor/review.go:49-50`), so the brief kind is recorded on the **dev** lane, in a new `lanes.review_brief` column set when its review cycle starts (K7).
- **What a cycle is.** `ReviewCycle` lives as long as the lane (`internal/store/review.go:10-25`), so a cycle here is the span between budget resets. A new one starts at each delivery (`internal/supervisor/verify.go:298`), each lane retry (`factory.go:160`) and each follow round that completes `no_change` (`forge.go:1206`, :1213). Those are the three places that call `resetReviewBudget` (`rotation.go:16-19`).
- **Its kind.** The kernel's setting at that moment: `pack` once K8 is live and the pin has `factory-reviewer`. A followed lane delivers at each fix round, so it moves to `pack` at its next push instead of keeping the rubric.
- **Values.** `''` (no cycle yet, or a lane from before K7, which reads as `kernel`), `kernel` (today's rubric brief) and `pack` (the contract brief of [§7](#7-review-verdict-contract)).
- **Who reads it.** Every round of that cycle reads it from there, as PR 308 does with `lanes.skills_start`. Each review lane gets a copy when it's built, next to `Severities` (`review.go:58`), and the verdict parser takes it from the lane as it takes `Severities` today (`internal/supervisor/events.go:80`). Every new contract field and rule of [§7](#7-review-verdict-contract) applies only to `pack`, so no running cycle changes behavior midway.

Migration steps for a user: `ak skills pin v0.3.0` (the first tag with roles and the verdict contract), then `ak checks -repo DIR -review on` where pre-delivery review is wanted (agent-kernel leaves it off, D15), and `pr_review: auto` where wanted. `ak doctor` gets a line for each repo with `review: on` or `pr_review: auto` and no reviewer plugin in the pin.

## 7. Review verdict contract

One contract covers pre-delivery review lanes and PR review lanes.

**Emitted** through the brief's terminal tools, not prose. The kernel already has `approve` and `request_changes` (`internal/worker/mcp.go:50-60`, :163-178). The contract, with severities on:

| Field | Type | Rule |
|---|---|---|
| verdict | the tool chosen. Stored as `approve` or `changes` (`internal/worker/worker.go:36-37`) | `changes` if and only if at least one finding is `blocking` or `should_fix` |
| `reviewed_head` | 40-hex sha | required on both tools. Must equal the lane's `StartAt`, or the verdict is `invalid` |
| `findings[]` | `{severity, where, text}` (`internal/store/records.go:133-137`) | `severity` in `blocking`, `should_fix`, `nit`. `approve` may carry nits only |
| `summary` | string | on both tools. Quoted to the user. Never parsed |

If [P4](#p4-clean-bar-and-severities) goes to (b), pre-delivery lanes without severities keep today's free-text `request_changes` (`FindingsIn`, `mcp.go:54-56`), add `reviewed_head`, and store one blocking finding, as `review.go:172-174` does now.

**What K8 changes.** All of it applies only to a review lane whose `review_brief` is `pack` ([§6](#6-review-settings-migration)). A `kernel` or `''` lane keeps today's tools, payload and `ParseReview` rules, so a cycle that started before K8 finishes as it began. The tool inputs are validated strictly, so the new fields are optional in the tool schemas and `ParseReview` requires them for `pack` only.
- `ApproveIn` (`mcp.go:50-52`) has only `summary`. It gains `reviewed_head` and `findings` (nits only).
- `SeverityFindingsIn` (`mcp.go:58-60`) has only `findings`. It gains `reviewed_head` and `summary`.
- `ParseReview` refuses any finding on `approve` today (`internal/worker/review.go:34-37`). With severities on, it allows nits there and refuses `changes` unless a finding is `blocking` or `should_fix`. With severities off it keeps today's rule (`review.go:38-40`), so a free-text `changes` under P4(b) still parses.
- `ParseReview` requires `reviewed_head` as 40 hex characters.

**No reviewer plugin at cycle start.** A review cycle can start with no reviewer plugin, for example after a pin change or on a lane submitted before K8. Then the dev lane parks with a kernel question, "review is on but the pin has no factory-reviewer". The answers are `review again` (after the user pins a pack with it), `deliver without review` (this head only) and `fail`, recommending `review again`. A PR review that would start with no reviewer plugin raises the same question without leaving `following`, and starts no review (K9b). It's answered without parking (D12): `review again` starts the PR review, `skip review for this head` leaves the head with no recommendation until the next one, and `unfollow` ends the loop without D14's question.

`review-pr`'s `report.md` and `drafts.md` content goes in `summary` or in files the brief allows. The kernel stores them as worker text and posts nothing, since VISION.md:29 allows only the lane's own delivery and replies on its review threads.

**Parsed** strictly, extending `worker.ParseReview` (`internal/worker/review.go:13-46`): one JSON object, duplicate keys refused, unknown fields refused, enums checked, and the verdict checked against the severities. Text fields are redacted and length-capped like other worker text.

**Untrusted.** The kernel derives the counts itself from `findings[].severity`. It reads only the verdict, the three counts and `reviewed_head`, and only to decide. `where`, `text` and `summary` reach the user and the dev lane quoted, as `follow.go:390` does for PR text.

**Tied to a head.** The head bound to a verdict is the lane's `StartAt`, which the kernel checked out. `reviewed_head` is a consistency echo, not proof. It catches a reviewer that looked at the wrong tree. A mismatch is treated like a malformed verdict: it's `invalid` and gets the existing one retry (`internal/supervisor/review.go:162-167`), so a pre-delivery lane leaves `StepReview` the same way a malformed verdict does today. `stale` is only for a review the kernel dropped. Each review lane writes one `review_verdicts` row, unique by `review_lane` and indexed by (`lane_id`, `head`, `started_at`) for the per-head lookups.

## 8. Skill-run evidence

### 8.1 Claude Code

`ak hook claude PostToolUse` already gets the payload on stdin (`cmd/ak/main.go:2075`). The change:

1. Parse it. When `tool_name` is `Skill`, take the skill from `tool_input`, split `plugin:name`, and drop anything that isn't a skill of the lane's pinned plugin.
2. Append one JSON line to `$AK_RUN_DIR/skills.jsonl` before relaying. PostToolUse is an activity hook (`internal/adapter/claude/claude.go:126-127`), and activity hooks try the relay only once (`cmd/ak/main.go:2098-2104`), so the spool keeps evidence through a supervisor restart.
3. The supervisor reads the spool into `run_skills` when it consumes the run's `complete`, and again when the run ends, keyed by (run, seq) so a reread is idempotent.

K3's fixture confirms the payload fields, captured from the Claude Code versions the kernel has verified.

**What it proves.** A `Skill` call shows the skill was invoked, not that its stage finished or passed. `validate`'s outcome comes separately, in the `validation` field (K6), and it's measured, not gated.

**Trust.** The worker can write its run dir and could run `ak hook` itself. So evidence is a process check for gates and measurement, not a security boundary, the same as the other hooks (**pending**, [Q4](#q4-evidence-forgery)).

### 8.2 Copilot spike

We don't know yet whether Copilot's `postToolUse` payload names the skill a skill-tool call loaded, or under which field. A report lane runs Copilot CLI with a one-skill pack, dumps the hook payloads, and records the fields and version in `docs/skills.md`. Until then Copilot runs record evidence as `unsupported`, count as unknown in the scorecard, and are never refused.

## 9. Merge recommendation

The kernel shows a rule-based recommendation on the `merge_ready` card. It never calls a model and never merges on it (VISION.md:15-18). Conditions 1 (without its rotation sentence), 2, 3, 6 and the question, steer and failed-gate parts of 5 are the user's bar (D9), and condition 4 is the user's too (D10). The parts marked **added** are this doc's additions to D9, for the user to confirm ([P14](#p14-additions-to-d9)).

A recommendation is given only when all of these hold on the PR's current head:

1. **Review.** The latest PR review run on that head, by start time, ended with an `accepted` verdict with 0 blocking and 0 should_fix. Nits don't block. If the latest run failed, is still running or has no verdict, there's no recommendation, even if an earlier run on the head was clean. **Added:** with rotation, the head must also be clean by [§5.6](#56-rotation)'s rule.
2. **Skill evidence.** That run's lane has `run_skills` evidence for `review-pr`. The user's rule asks for it, so this one gate rests on evidence that is otherwise shadow-only under D4. When the harness's evidence is `unsupported`, the card names that as its own missing condition, "skill evidence unsupported on this harness", and gives no recommendation, as D9 requires. Relaxing that before K5 would amend D9, and that's the user's call ([P12](#p12-copilot-reviewed-repos-before-k5)).
3. **CI.** Green by the existing rule: every required check known and passing, pinned to its app where the rule pins one, and nothing failing (`internal/supervisor/forge.go:428-436`, :450-451, VISION.md:17).
4. **No outstanding changes request** (D10). No reviewer's latest review on the PR is `CHANGES_REQUESTED`. Today's green item already requires this (`forge.go:440-449`, :718-719, `docs/checks-and-review.md:136`), as does VISION.md:17.
5. **Nothing open on the lane.** No open question, no open steer, and no failed check or refused stage gate (D9). An open steer is a steer message the worker hasn't finished. **Added:** no follow round running or pending, whatever started it (a human review, red CI, a conflict or findings), counting deferred forge items ([§5.2](#52-deferred-forge-items)) as pending, and no round at its budget.
6. **Fresh, mergeable read.** The last forge read is fresh (15 minutes, **pending** [P6](#p6-windows-and-fixes_pr)), saw that head, and says the PR merges cleanly.

Otherwise the card names what's missing, one line per failed condition, in the kernel's own words. The kernel reads only verdict fields, never review prose, so worker words never shape its advice (VISION.md:47, :82).

**Which lanes get which rule.** The two rules cover disjoint lanes. This rule is for followed `pr` lanes on `pr_review: auto` repos, since the PR loop runs only on followed lanes. The forge rule's `recommend_merge` (`forge.go:557-560`) serves only lanes whose PR the kernel doesn't follow (`docs/checks-and-review.md:144`), with `judge.forge` on. Whether the forge rule keeps recommending on green CI alone is **pending** ([P2](#p2-recommend_merge-without-pr-review)), and K11 builds P2(b)'s card if the user picks it.

**Followed lanes and `merge_ready`.** A followed lane today never gets `merge_ready` (`internal/dash/owes.go:37-38`, `docs/known-gaps.md:48`). `raiseForge` raises nothing for a lane that isn't done, closed or failed (`forge.go:476-479`), and the green item comes from the `ci_green` verdict (`forge.go:715-724`). The dashboard also wouldn't show one as owed by the user: `owes.go:37-38` skips a `merge_ready` item on a `following` lane, so the lane falls through to `owes.go:68-69` and shows as owed by the forge. Lifting that is **pending** ([P7](#p7-merge_ready-on-followed-lanes)). If the user agrees, K11 raises a kernel-owned `merge_ready` item from this rule and changes both.

docs/design/dashboard.md (PR 305) renders the card. This doc owns the rule and the data.

## 10. Data model

New tables, all `CREATE TABLE IF NOT EXISTS` in `internal/store/schema.sql`.

```sql
CREATE TABLE IF NOT EXISTS run_skills (
  run_id   INTEGER NOT NULL,
  seq      INTEGER NOT NULL,          -- order within the run
  lane_id  TEXT NOT NULL,
  skill    TEXT NOT NULL,             -- bare name: implement
  plugin   TEXT NOT NULL,             -- factory-worker, or '' on Copilot
  harness  TEXT NOT NULL,             -- claude-code | copilot
  at       INTEGER NOT NULL,
  PRIMARY KEY (run_id, seq));

CREATE TABLE IF NOT EXISTS stage_checks (
  lane_id  TEXT NOT NULL,
  run_id   INTEGER NOT NULL,          -- the run whose complete was checked
  context  TEXT NOT NULL,             -- dev | dev.follow | review | review.pr
  head     TEXT NOT NULL,
  since    INTEGER NOT NULL,          -- first run of the attempt
  missing  TEXT NOT NULL,             -- JSON array of stages, [] when complete
  mode     TEXT NOT NULL,             -- shadow | enforce | unsupported
  refused  INTEGER NOT NULL,          -- 1 when enforce returned the lane
  at       INTEGER NOT NULL,
  PRIMARY KEY (lane_id, run_id));

CREATE TABLE IF NOT EXISTS review_verdicts (
  id           INTEGER PRIMARY KEY,
  lane_id      TEXT NOT NULL,         -- the dev lane reviewed
  review_lane  TEXT NOT NULL UNIQUE,  -- one row per review lane
  kind         TEXT NOT NULL,         -- pre_delivery | pr
  pr           INTEGER NOT NULL,      -- 0 for pre_delivery
  head         TEXT NOT NULL,         -- the review lane's StartAt
  started_at   INTEGER NOT NULL,      -- orders runs on one head
  status       TEXT NOT NULL,         -- running | accepted | stale | invalid | failed
  verdict      TEXT NOT NULL,         -- approve | changes | '' until accepted
  blocking     INTEGER NOT NULL,
  should_fix   INTEGER NOT NULL,
  nit          INTEGER NOT NULL,
  findings     TEXT NOT NULL,         -- JSON, quoted worker text
  skills       TEXT NOT NULL,         -- reviewer tag@sha or none
  harness      TEXT NOT NULL,
  model        TEXT NOT NULL,
  at           INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS review_verdicts_head ON review_verdicts (lane_id, head, started_at);
```

`review_verdicts.status` is per review lane, and every status but `running` is final for that lane:

- `running`: from the review lane's insert until it reports or ends.
- `accepted`: a verdict that parsed with a matching head.
- `stale`: a lane the kernel dropped for a new head or a steer, or when the dev lane left `following`. Also one whose verdict arrived after that, or while `seen.Moved` was set ([§5.7](#57-state-and-routing)).
- `invalid`: a malformed verdict, or a `reviewed_head` that isn't the lane's `StartAt`. The retry is a new review lane (`<lane>-r<round>`, or `<lane>-p<n>` for a PR review), which writes its own row. Today's retry and its lane ID are at `internal/supervisor/review.go:38-48` and :49-50.
- `failed`: the review lane ended with no verdict. It failed, was cancelled, or was blocked.

```sql
-- One row per span during which a recommendation held on one head.
CREATE TABLE IF NOT EXISTS merge_recs (
  id          INTEGER PRIMARY KEY,
  lane_id     TEXT NOT NULL,
  pr          INTEGER NOT NULL,
  head        TEXT NOT NULL,
  verdict_id  INTEGER NOT NULL,       -- review_verdicts.id it rests on
  forge_read  INTEGER NOT NULL,       -- the read's time
  given_at    INTEGER NOT NULL,
  ended_at    INTEGER NOT NULL DEFAULT 0,
  outcome     TEXT NOT NULL DEFAULT 'open',
  outcome_ref TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS merge_recs_lane ON merge_recs (lane_id, head);
CREATE UNIQUE INDEX IF NOT EXISTS merge_recs_open ON merge_recs (lane_id) WHERE ended_at = 0;

-- One row per PR the kernel delivered, written when it merges or closes,
-- whether or not it was ever recommended.
CREATE TABLE IF NOT EXISTS pr_outcomes (
  lane_id     TEXT NOT NULL,
  pr          INTEGER NOT NULL,
  ended       TEXT NOT NULL,          -- merged | closed
  head        TEXT NOT NULL,          -- head at merge or close
  merge_sha   TEXT NOT NULL,
  rec_id      INTEGER NOT NULL,       -- merge_recs.id matched below, 0 if none
  after       TEXT NOT NULL DEFAULT '', -- '' | reverted | fixed_after
  after_ref   TEXT NOT NULL DEFAULT '',
  at          INTEGER NOT NULL,
  PRIMARY KEY (lane_id, pr));
```

**When a span ends.** Only a fresh forge read or a lane event ends a span, never time alone. While reads back off or wait out a rate-limit hold (`internal/supervisor/forge.go:262-270`), the card shows no recommendation, since condition 6 fails, but the span stays open. A fresh read that passes every condition carries it on, and one that fails a condition ends it with the cause. When one read both fails a condition and starts a follow round, the round's cause wins. A round with `review` or a steer ends the span `sent_back`, and a round whose kinds are only `ci` or `conflict` ends it `superseded`. A lapse that starts no round ends it `withdrawn`.

| Outcome | Cause | Counts in accuracy |
|---|---|---|
| `open` | still holds | no |
| `merged` | the PR merged at this span's head | yes, right unless `after` is set |
| `sent_back` | a steer, a changes request, or a human review, comment or thread that starts a follow round | yes, wrong |
| `closed` | the PR closed unmerged | yes, wrong |
| `superseded` | a follow round whose kinds are only `ci` or `conflict` started | no |
| `withdrawn` | any other condition lapsed with no user action, such as CI rerunning or mergeability lost | no |
| `reverted`, `fixed_after` | set on a `merged` span when its `pr_outcomes.after` is set | yes, wrong |

**Matching a merge.** `pr_outcomes.rec_id` is the latest span on the merged head, open or ended `withdrawn`. The matched span's outcome becomes `merged`, so it counts in accuracy as well as in defects. A `merged` span is **not settled** until the window after its merge passes (14 days, **pending** [P6](#p6-windows-and-fixes_pr)), and it stays out of accuracy until then. A merge at a head with no such span has `rec_id = 0`, and that includes a merge at another head than the one recommended. It counts under "merges without a recommendation", not in accuracy ([§11](#11-quality-measurement)).

**Where `pr_outcomes` comes from.** Only lanes whose PR the kernel reads get a row: followed lanes, and unfollowed lanes on repos with `judge.forge` on (`docs/checks-and-review.md:122-124`). Other PRs have no source, so they're outside every measure.

- `ended` and `head`: the PR read's state and head (`internal/devlane/prstatus.go:40-42`).
- `merge_sha`: the PR's merge commit. Today's read doesn't fetch it, so K12 adds it to the read, stored when a read first says `MERGED`.
- `after`: a merged lane usually closes, which ends its PR reads. So for the window after the merge, the supervisor fetches the base branch on its forge pace in the registered repo's own clone, into a ref under `refs/ak/base/`. It never moves the user's branches or a lane's worktree. This is the same approach as PR 305.

`pr_outcomes.after`, within a window (14 days, **pending** [P6](#p6-windows-and-fixes_pr)):

- `reverted`: a commit on the base says `This reverts commit <merge_sha>`.
- `fixed_after`: a lane submitted with `fixes_pr: N` (K16, **pending** [P6](#p6-windows-and-fixes_pr)) merged.

**Lane, pin and repo changes:**

- `lanes.plan` and `lanes.fixes_pr` (K16), `lanes.review_brief` (K7), `lanes.review_kind` (K9a), and the run's `validation` (K6).
- `decisions.handler` (K9b), naming the answer handler of a question asked without parking (D12).
- `skills_pin` meta gains `schema` and `roles` (`{"dev": "implement", "dev.follow": "pr-fix", "review": "review", "review.pr": "review-pr", "report.pr": "review-pr"}`), validated at pin time (K2).
- Repo config gains `pr_review`, `require_stages` and `stage_mode` (`shadow` by default, `enforce` per repo).
- `FollowSeen` gains `Deferred`, `Owed` and `Verdict` (K10). It's stored as JSON, so these need no column.

**SchemaGen.** It's 4 today (`internal/store/store.go:77`), and PR 308 takes the next number. Each lane that changes `schema.sql` or adds a column bumps it by one and adds the new hash to `schemaHashes` in `internal/store/readonly_test.go`, which fails until it does (`store.go:72-76`). Two such lanes must land in order, since they'd both claim the same number. New data goes in new tables where it can, since a table needs no column migration and an older read-only opener ignores it.

## 11. Quality measurement

`ak scorecard` today groups dev lanes by skills version only (`internal/store/scorecard.go:43-50`). We add:

| Measure | Definition | Source |
|---|---|---|
| `-repo`, `-harness` | group by repo and by harness as well as version | `lanes` |
| Stage evidence rate | per stage and harness: attempts with evidence / attempts where the stage was required | `stage_checks`, `run_skills` |
| Review escape rate | PR reviews only, see below | `review_verdicts`, forge reads, `pr_outcomes` |
| Defects after merge | merged PRs with `after` set, per merged PR. Split by `rec_id != 0` and `rec_id = 0` | `pr_outcomes` |
| Recommendation accuracy | settled `merged` spans with no `after` / settled `merged` spans plus spans that ended `sent_back`, `closed`, `reverted` or `fixed_after`. `open`, `superseded`, `withdrawn` and `merged` spans younger than the window are out of both, and the count of unsettled ones is shown. Every miss is listed with its PR | `merge_recs` |
| Merges without a recommendation | count of `pr_outcomes` with `ended = merged` and `rec_id = 0`, with their defect rate. Shown next to accuracy, not inside it | `pr_outcomes` |
| Rounds to clean | PR review runs until the first clean head, per PR | `review_verdicts` |

**Review escape rate.** It's computed by rule with no classifier, over `review_verdicts` rows with `kind = 'pr'` only. Pre-delivery verdicts aren't in it, since nothing reviews their head again in a way the kernel can match. A clean verdict is an `accepted` row with 0 blocking and 0 should_fix on head H. It **escaped** if any of these happened after it:

1. A forge read shows a `CHANGES_REQUESTED` review on the PR from anyone but the PR's author, whose commit is H.
2. A follow round started on H with at least one review thread.
3. The PR merged at H and its `pr_outcomes.after` is set.

Escape rate = escaped clean PR verdicts / clean PR verdicts. The JSON output carries raw counts, and ratios with nothing to divide by are `null`, as today (`docs/skills.md:48`).

**Stage attribution for `ak mine`.** A rule table over `stage_checks`, `run_skills` and `review_verdicts` replaces the text regex (`internal/captain/mine.go:255-262`). The rules are **pending** ([P9](#p9-q6-q7-q8-and-mine-attribution)). Recommended, first match wins:

1. A required stage had no evidence in the attempt: that stage.
2. A failed first kernel check: `validate`.
3. A PR review finding on a lane whose attempt had full evidence: `implement`.
4. An escaped clean verdict: `review-pr`.
5. A question or an undone ruling: `plan` when the lane has no plan, else `implement`.

## 12. What this supersedes

- `docs/design/toolchain-composition.md`:
  - R7 (:51), "A lane gets at most one automatic AI review", becomes one pack review per head under P1(a) or (c), or one per distinct rotation model on a head where rotation needs two. Under P1(b) a `pr` lane gets two per head, the pack's `review` before the push and `review-pr` on the PR. A no-mistakes lane with `review` on gets two in all: the pack's `review` and the pipeline's own.
  - The job table: AI review (:32) is the pack's review or review-pr, never a kernel rubric. Other people's PRs (:34) and requirements and plan (:35) move to factory-reviewer `review-pr` and factory-captain `clarify` and `plan`, not `oss-pr-review` or relay. TDD, cleanup and evidence (:38) are factory-worker, chained per D3.
  - :71 and :75 (relay `clarify`, `plan`, `oss-pr-review`, write-like-me disabled) are replaced by the pack's captain and reviewer plugins.
  - §5 review precedence (:121) keeps the lane-then-repo order. Its rule that a no-mistakes lane with pipeline review on skips the kernel review gives way to [§4.3](#43-where-review-runs): with `review` on, the pack's `review` runs before the hand-off, and the user turns `review` off for one AI pass.
- `docs/skills.md`:
  - :3, the kind-to-plugin rule, gives way to role entries (D2).
  - :43, "a review that asks for changes with no severities counts as one", no longer applies to lanes with severities.
  - :60, mine's text matching, gives way to stage attribution.
- `docs/checks-and-review.md`:
  - :36, the review lane, and the reviewer's own criteria it relies on (`brief.go:348-360`).
  - :63, "Only blocking findings require a worker fix", for the PR loop.
  - :71, "Every kernel push uses this gate, including steers and PR-comment fix rounds", on `pr_review: auto` repos if [P1](#p1-no-pre-delivery-review-on-pr-lanes) drops pre-delivery review there. A `pr` lane's first push and every fix-round push then go out after the kernel checks only. On agent-kernel this already holds by D15, which turns pre-delivery review off. **The safeguard is relaxed:** unreviewed code is on the PR until the PR review comes back, and only the merge recommendation, which needs a clean review on that head, stands behind it. The user's sign-off for other repos is **pending** ([P11](#p11-sign-off-on-the-relaxed-pre-push-safeguard)).
  - :136, the `ci_green` to `recommend_merge` bullet, only as [P2](#p2-recommend_merge-without-pr-review) decides.
- `docs/design/dashboard.md` in PR 305 (open, at 9e7855a), its merge-recommendation section, for the rule and the data. Which document owns them is PR 305's open question (g), **pending** for the user. Both give no recommendation while a follow round is queued or running, both leave merges younger than 14 days unsettled, and both read a fresh forge read as 15 minutes. They differ on:
  - **Schema.** PR 305 has one row per lane and head, with the rule's inputs as JSON. This doc has spans in `merge_recs` plus `pr_outcomes`.
  - **Outcomes.** PR 305 counts only its card's send-back as `sent back`, keeps other steers outside accuracy, counts a merge at a different head as wrong unless a CI or conflict round or the user's own push made it, and counts the user's own push as `superseded`. This doc counts any steer, changes request or human review that starts a round as `sent_back`, has `superseded` only for a CI or conflict round, adds `withdrawn`, and puts a merge with no span under "merges without a recommendation".
  - **Open steer.** PR 305 counts a steer message not yet read. This doc counts one the worker hasn't finished, and under P14(a) any follow round running or pending, including deferred forge items.
  - **Failed gate.** PR 305's includes an open review-limit or diff-size question and a round at its budget. This doc's is a failed check or refused stage gate, with a round at its budget only under P14(a). Those questions still block here, as open questions.
  - **Verdict status.** This doc needs the latest run to end with an `accepted` verdict. PR 305 reads the verdict's counts, with no named status.
  - **Repos.** This doc's rule applies only to followed `pr` lanes on `pr_review: auto` repos. PR 305 has no repo setting that limits it.
  - **Harness evidence.** Under P12(a), a run whose harness can't record skill evidence gets no recommendation, and the card says so. In PR 305 a run with no skill record simply fails the fact.
  - **Rotation.** This doc's two-model rule (under P14(a)) has no counterpart there.
  - **Green CI alone.** PR 305's (h) is this doc's [P2](#p2-recommend_merge-without-pr-review). Both are pending.
  - **Facts on render.** PR 305's card recomputes every fact on each render, and shows the recommendation only when `merge_recs` has an open row for that lane and head and every fact still holds on that render. This doc ends a span only on a fresh read or a lane event ([§10](#10-data-model)) and doesn't say what the card checks between reads. The two fit together: the span records what the kernel advised, and the render check keeps a lapsed fact from showing as advice before the next read ends the span.
  - **Unresolved review threads.** PR 305's open question (j), **pending**, asks whether an unresolved review thread with no changes request blocks the recommendation, including one left open on purpose after a `no_change` reply. This doc's conditions don't count such a thread. Only a `CHANGES_REQUESTED` review (condition 4, D10) or a thread that starts a round (condition 5) blocks.
  - **Shadow.** PR 305's open question (k) asks whether `merge_recs` rows are first recorded without being shown. This doc has no shadow period: by D13 the PR loop and the recommendation are live on agent-kernel from day one, so (k) would have to amend D13.
  - **Fix lanes.** PR 305 has `-fixes <lane>`. This doc has `fixes_pr: N`, a PR number, which also works for a fix PR the kernel didn't deliver.
  - The 15-minute fresh-read bound exists only in these documents, not in the code on main. The card's layout stays PR 305's.
- `VISION.md:39`, "shadow first", for the pre-delivery reviewer switch (D11) and the PR loop (D13), by the user's exceptions. Every other new model-driven step still ships in shadow.
- `VISION.md:17`: "an approval from the kernel's reviewer" in the standing-approval gates is read, under D1, as an approval from the pack's reviewer in a review lane the kernel starts. The kernel's own rubric reviewer is gone.
- `plugins/agent-kernel/skills/agent-kernel/SKILL.md:15` tells the captain to submit reviews instead of using `code-review`. That still holds. The automatic PR review is a separate review lane, not one of those report lanes.

## 13. Pending decisions and open questions

### Pending decisions

Each has options and the doc's recommendation. The user decides.

#### P1. No pre-delivery review on pr lanes

- (a) On `pr_review: auto` repos, `pr` lanes skip pre-delivery review, and the PR loop is their only review.
- (b) Keep both: the pack's `review` before each push and `review-pr` on the PR.
- (c) As (a), but the kernel opens the PR as a draft and marks it ready after the first clean head (K17).

K9b drops pre-delivery review under (a) or (c), and only when `willFollow(l)` ([§4.3](#43-where-review-runs)) is true, including on the first delivery, before the PR exists. A `pr` lane whose PR the kernel won't follow keeps pre-delivery review. What happens when following is turned off later is D14. With `pr_review: off`, pre-delivery review stays in every option. For agent-kernel this is moot, since D15 turns pre-delivery review off there.

**Recommend (c).** It keeps a single review loop and the velocity, and the draft state tells human reviewers the code hasn't been reviewed yet. (b) runs two AI passes per head.

Under (c), whether K17 marks the PR ready only once the first head is clean, or opens it ready from day one with a label instead, is also the user's call. **Recommend** ready once clean.

#### P2. recommend_merge without PR review

- (a) Unfollowed lanes keep today's green-CI `recommend_merge` (`forge.go:557-560`).
- (b) They keep the `merge_ready` card but get no recommendation, and the card says "no pack review on this head".

Option (a) conflicts with the user's words in D9, "agent-kernel should strictly rely on the review skills for merge recommendation", since it recommends with no review at all. It stays listed for the user to confirm or drop.

**Recommend (b),** so "recommended" always means the full bar.

#### P4. Clean bar and severities

- (a) Pre-delivery review uses the 0/0 bar, and severities are always on.
- (b) Pre-delivery keeps "no blocking", and severities stay as today ([§7](#7-review-verdict-contract) covers its verdicts).

K8 builds (a)'s should_fix bounce.

**Recommend (a).** One bar for every review, and the bar needs severities. If [P18](#p18-does-d1-cover-pre-delivery-review) goes to (a), (a) here follows from D1.

#### P5. Stage gates beyond D3

- (a) Gate only D3's skills and `pr-fix` on fix rounds.
- (b) Also require pr-fix to invoke validate, and gate `review` and `review.pr` lanes on their entry skill.

**Recommend (b) in shadow** first, enforced only after its evidence rate is known.

#### P6. Windows and fixes_pr

This covers the 15-minute fresh-read bound (taken from PR 305), the 14-day post-merge window, and the `fixes_pr` field.

- (a) Take all three as written.
- (b) Drop `fixes_pr` and rely on revert detection alone.

**Recommend (a).** Without `fixes_pr`, a fix PR like #303 never counts against the PR it fixed.

#### P7. merge_ready on followed lanes

- (a) Lift the rule so a followed lane with a clean loop gets `merge_ready` and the recommendation (K11).
- (b) Keep it, and show the recommendation only in `show_lane`.

**Recommend (a).** The PR loop runs only on followed lanes, so (b) means agent-kernel never sees a card.

#### P8. PR loop budget

- (a) Findings rounds count against the follow budget (`MaxFollowRounds`).
- (b) They count against `review_rounds`.
- (c) Both, whichever runs out first.

**Recommend (a).** A findings round is a fix round, and one budget is easier to reason about.

#### P9. Q6, Q7, Q8 and mine attribution

The rule table in [§11](#11-quality-measurement) and three questions:

- **Q6. When to enforce.** (a) After 20 consecutive Claude dev attempts with full evidence. (b) After two weeks of shadow. (c) Only by hand. **Recommend (a)**, applied by hand through C3.
- **Q7. AI marker on follow replies.** The kernel marks them as an automated agent's (`internal/devlane/follow.go:280-282`, and the brief says so at `follow.go:412`). The pack's VISION says no marker, worker replies included. (a) Keep the kernel's marker and drop the pack rule for kernel lanes. (b) Drop the marker. **Recommend (a).** The kernel posts under the user's account, and reviewers should know an agent wrote it.
- **Q8. PR review harness before the Copilot spike.** (a) PR review lanes default to Claude Code until K5 lands. (b) Use the repo's reviewer harness. **Recommend (a)** for agent-kernel, where 20 of 22 report lanes already ran on Claude, which also keeps it clear of [P12](#p12-copilot-reviewed-repos-before-k5). Elsewhere, (b) together with P12's answer.
- **Attribution rules.** **Recommend** the five rules as written, revisited after the first `ak mine` run with them.

#### P11. Sign-off on the relaxed pre-push safeguard

[§12](#12-what-this-supersedes) describes it: under P1(a) or (c), `pr` lanes push before any AI review.

- (a) Accept it.
- (b) Don't, which means P1(b).

For agent-kernel the user has already accepted it, by turning pre-delivery review off (D15). P11 covers other repos with `pr_review: auto`.

**Recommend (a) with P1(c),** so the draft state carries the warning.

#### P12. Copilot-reviewed repos before K5

Condition 2 of [§9](#9-merge-recommendation) needs skill evidence that Copilot can't record until K5.

- (a) No recommendation on Copilot-reviewed PRs until K5. The card names "skill evidence unsupported on this harness".
- (b) An amendment to D9, for the user: exempt `unsupported` evidence before K5, and the card says the review's skill run is unverified.

**Recommend (a).** The bar stays the user's bar, and Q8(a) keeps agent-kernel unaffected.

#### P14. Additions to D9

[§9](#9-merge-recommendation) adds two conditions to the user's bar: the two-model rotation rule, and no follow round running, pending or at its budget. No outstanding changes request was a third, and it's now the user's own (D10).

- (a) Confirm both.
- (b) Keep D9 and D10 as the user wrote them and drop the additions.
- (c) Confirm one.

**Recommend (a).** Each covers a case where the user's bar holds but a merge would still be wrong: a second model hasn't looked, or a fix is on its way.

#### P15. PR loop dead ends

Three cases leave the PR loop with nothing to start ([§5.5](#55-questions-in-the-loop)). Until the user picks, each raises a question. K10 builds the picked option.

**A findings round ends `no_change` on the same head.** The latest verdict there is still `changes`.

- (a) Re-review the same head once, with the next model in the rotation, then ask the captain if it's still `changes`.
- (b) Ask the captain at once.

**Recommend (a).** The worker may be right that a finding doesn't apply, and a second reviewer settles most of those without the user.

**A PR review ends `failed`, with no verdict.**

- (a) Retry once on the same model, then ask the captain.
- (b) Retry once on the next model in the rotation, then ask.
- (c) Ask the captain at once.

**Recommend (a).** It matches the one retry a failed pre-delivery review gets today with rotation (`internal/supervisor/review.go:38-48`). Without rotation, the legacy path fails the lane instead (`review.go:220-239`, `docs/checks-and-review.md:85-88`), which a delivered PR can't do without leaving it unreviewed.

**A second PR review in a row on one head ends `invalid`.** The first `invalid` already got its one retry on the same model.

- (a) Ask the captain at once.
- (b) Retry once more on the next model in the rotation, then ask. Without rotation, (a).

**Recommend (b).** Two malformed verdicts from one model point at that model, and a different one often finishes.

**The interim question.** Until the cases above are decided, each raises a kernel question. Its options are **pending** too:

- (a) The three in [§5.5](#55-questions-in-the-loop): `review again` starts one more PR review of the head, on the next model in the rotation or the same model without one. `wait for a new head` starts no PR review on the head and gives it no recommendation, and the next head starts one as usual. `unfollow` turns following off as `ak follow -off` does, and the lane leaves the loop with no recommendation and no D14 question.
- (b) As (a), plus `ship anyway`, which records the head as clean for condition 1, as `reviewLimit`'s `ship anyway` does for one SHA (`internal/supervisor/rotation.go:83-96`).

**Recommend (a),** with `review again` as the question's recommendation. (b) would let a merge recommendation stand on a head no reviewer passed, against D9.

#### P16. pr_review auto with following off

The PR loop runs only while `follows(l)` is true (`internal/supervisor/forge.go:836-850`). It's false on a repo with `no_follow` (`internal/devlane/checks.go:52-55`) and on a lane with following off, and `ak follow -off` can turn it off mid-loop.

**Following off when the lane is configured.** Until the user picks, K9b refuses.

- (a) Refuse `pr_review: auto` together with `no_follow` on the repo, and on a lane submitted with following off.
- (b) Accept it, and fall back to pre-delivery review for those lanes.

**Recommend (a).** The user asked for the PR loop, and a fallback the user doesn't see would hide that it can't run.

Following turned off before the first clean head is decided (D14).

#### P18. Does D1 cover pre-delivery review?

D1's quoted rule is about reviews "before a merge recommendation". If it covers pre-delivery review too, it sets the same 0 blocking and 0 should_fix bar there.

- (a) Yes. Then [P4](#p4-clean-bar-and-severities)(a)'s bar follows, and the only open choice for pre-delivery is which skill runs it, the pack's `review` or `review-pr`.
- (b) No. D1 sets the bar for the PR loop only, and P4 stays open as written.

**Recommend (a).** The user's words name no stage, and one bar is easier to reason about. The doc keeps `review` for pre-delivery, since `review-pr` expects a PR that doesn't exist yet.

### Open questions

The doc uses each recommendation below as a working assumption and marks it **pending** where it does.

Some earlier items have moved. Q1 (one review knob or two) was removed when D5 made `pr_review` its own knob. P13 (shadow for the pre-delivery reviewer switch) became D11. P10 (`pr_review: auto` and VISION's shadow rule) became D13, and P17 (gating during shadow) went with it. The unfollow part of P16 became D14, and the changes-request part of P14 became D10. Q5 (review without a pin) became P3, and P3 was removed in turn because D1 allows only pack review, so the refusal is part of D1. Q6 to Q8 moved under P9.

#### Q2. Simplify always or above a size

- (a) Always, and simplify returns at once on a tiny diff.
- (b) Only above a changed-line threshold set by the pack.

**Recommend (a).** The gate stays a plain presence check, and a no-op simplify costs about one skill load (an estimate, not measured).

#### Q3. Plan artifact

- (a) `plan` is optional on `submit_task` and only measured.
- (b) Add `plan` to `require_stages` for repos that want it.

**Recommend (a)** now, then (b) if the scorecard ties specs that don't match the code to lanes without a plan.

#### Q4. Evidence forgery

- (a) Accept hook evidence as a process check.
- (b) Cross-check it against the session transcript at run end.

**Recommend (a).** A worker gains nothing by faking a stage it could run, and the sandbox work is the real boundary. Revisit if the evidence rate and escape rate disagree.

## 14. Implementation lanes

Each item is one lane, under about 1,000 changed lines, with the test that must fail without it. F is pack (factory) work, K is kernel work and C is agent-kernel config. An item tied to a pending decision ships only in the form the user picks.

### 14.1 Pack

| # | Work | Test |
|---|---|---|
| F1 | Merge PR 22 (roles with `entry`, `schema: 1`), rebased on pack #23, with a `review.pr` context whose entry is `review-pr` | skillcheck tests in PR 22, plus one for `review.pr` |
| F2 | implement ends by invoking validate, then simplify, and passes validate's verdict as `complete`'s `validation` field. Drop "no next skill was invoked". pr-fix invokes validate only if [P5](#p5-stage-gates-beyond-d3) says so | eval task asserting both skills ran and the field is set, on both harnesses |
| F3 | review and review-pr in kernel review lanes: thorough depth, finish through `approve` or `request_changes` with `reviewed_head`, `summary` and severities. review-core gains the PR-text-vs-code role that leaves the kernel with D1 | reviewer eval with a golden diff and expected severities |
| F4 | Cut v0.3.0 after a fresh eval run | release tool's checks |
| F5 | Under [P9](#p9-q6-q7-q8-and-mine-attribution) Q7(a): the pack's VISION and pr-fix drop the no-marker rule for replies the kernel posts. The kernel adds the marker itself (`internal/devlane/follow.go:280-282`), so this is a docs change in the pack | skillcheck passes, and a skillcheck rule fails if pr-fix tells a kernel-lane worker to write a marker or to avoid one |

### 14.2 Kernel

**K1. Land PR 308.** Entry skill per role and `lanes.skills_start`, at the next SchemaGen (5, since main is at 4).
- Tests: those listed in PR 308.

**K2. Roles at pin time.** Read `roles.*.entry` at pin time. Refuse an unknown `schema`, an entry naming a missing or non-invocable skill, or an unknown context. Record roles in the pin. PR 308's map is the fallback for a legacy pack.
- Tests: fake packs with valid roles, a missing skill, schema 2, and a legacy pack.

**K3. Claude evidence.** Parse `PostToolUse`, spool, `run_skills`, and show it in `ak show` and `show_lane`. SchemaGen bump.
- Tests: a captured payload fixture, a spool reread after restart, non-Skill tools ignored.

**K4. Copilot payload spike** (a report lane, [§8.2](#82-copilot-spike)).
- Tests: none, it's a report.

**K5. Copilot evidence parser,** from K4's fixture.
- Tests: a fixture test.

**K6. Stage gates.** `require_stages`, `stage_mode` and `stage_checks`, counted per attempt ([§4.2](#42-what-evidence-counts)). Shadow records. Enforce returns the lane like a failed check, inside the same retry budget. Under [P5](#p5-stage-gates-beyond-d3)(b), the `review` context too, and the `review.pr` context once K9a has landed (that part ships with or after K9a). `complete` takes an optional `validation` object (`verdict` `pass` or `fail`, and a count of failures), stored on the run, quoted on show, never gated. SchemaGen bump.
- Tests:
  - Evidence in run 1 and a check-failed retry with none passes.
  - A run after a review bounce with no validate is refused in enforce and only recorded in shadow.
  - A Copilot run is never refused before K5.
  - A malformed `validation` is refused.
  - In enforce, after a follow round 1 that ends `no_change`, a round 2 with no `pr-fix` evidence is refused even though round 1 had it.
  - Under P5(b), a review lane with no `review` evidence is recorded in shadow.

**K7. `lanes.review_brief`** on the dev lane (`''`, `kernel` or `pack`), set when its review cycle starts and read by every round of the cycle ([§6](#6-review-settings-migration)). SchemaGen bump.
- Tests: rounds r1 and r2 of one cycle get the same brief kind after the kernel's default changes between them, and a lane with `''` gets the `kernel` brief.

**K8. D1 for pre-delivery,** for cycles whose `review_brief` is `pack`. `kernel` and `''` cycles keep today's rubric brief until they end. SchemaGen bump.
- The contract changes listed in [§7](#7-review-verdict-contract), and `validReview` (`internal/supervisor/rotation.go:174-192`) accepts a nit-only `approve` with severities on.
- Under [P4](#p4-clean-bar-and-severities)(a): severities always on, should_fix bounces the lane as blocking does today (`rotation.go:69`, `review.go:182`), and `cleanRounds` (`rotation.go:331`) counts should_fix as not clean.
- `review_verdicts` with every status, backfilled from `ReviewCycle.History` (`review.go:169-180`). A round with `approve` or `changes` becomes `accepted`. A round with `failed` or an empty `Verdict` (a review that ended without one, `review.go:169-181`, :221-239) becomes `failed`. History records a malformed verdict and a lane that ended with none both as `failed` (`rotation.go:33-35`), so no backfilled row is `invalid`. `started_at` is the review lane's `created_at`, and `skills` is the review lane's recorded skills version or `none`.
- Refuse review with no reviewer plugin (D1), with a doctor line. Park a cycle that starts with none ([§7](#7-review-verdict-contract)), answered on the parked lane through its own handler next to `answerReviewLimit` (`internal/supervisor/rotation.go:122`).
- Tests:
  - A `pack` cycle's brief has no rubric text, and a `kernel` cycle's still does.
  - `approve` with a nit passes on a plain and on a rotation lane, and with a should_fix is refused.
  - `changes` with only nits is refused with severities on. A free-text `changes` with severities off still parses (P4(b)).
  - A missing or short `reviewed_head` is refused on a `pack` lane. An in-flight `kernel` and an `''` review lane still parse today's payload, with no `reviewed_head` and with a free-text `changes`.
  - A head mismatch is `invalid` and retried once. Findings are quoted on show.
  - Review on with no reviewer plugin is refused at submit. A lane submitted with a reviewer plugin whose pin then drops it parks with the kernel question at its next review cycle and starts no review lane, and each answer does what [§7](#7-review-verdict-contract) says.
  - Backfill fixtures: a `failed` round and an empty-`Verdict` round both become `failed`.
  - Under P4(a), a should_fix-only verdict returns the lane, and a two-model rotation with a should_fix on one model isn't clean.

**K9a. PR review lanes and their routing** ([§5.7](#57-state-and-routing)). About 700 lines. SchemaGen bump.
- `KindReview` with context `review.pr`, PR number and PR context, ID `<lane>-p<n>`, `lanes.review_kind`, built without writing `VerifyStep`, `ReviewLane` or `ReviewCycle`. The `running` `review_verdicts` row as state, rotation and retry derived from rows, `reviewEnded` routing to `prReviewed()`, and the scorecard and `blockingFindings` filters.
- Tests:
  - A following lane gets its verdict stored and routed, where today's `reviewed()` would drop it as not verifying.
  - Two PR reviews on one lane get `-p1` and `-p2` with no ID clash.
  - A PR review's end raises no `kernel.reviewed` event.
  - The dev lane's pre-delivery review fields are unchanged after a PR review.
  - An `invalid` verdict ends that lane, and the retry is a new lane with its own row on the same model.
  - A PR review's findings don't change `blocking/PR` in the scorecard or the `Blocking` list of `ScoreFailures`.
  - A read that sees a foreign head once sets `seen.Moved`, and a `changes` verdict on the delivered head that ends after it is stored `stale` and starts no round.

**K9b. PR review triggers.** About 500 lines. SchemaGen bump (`decisions.handler`).
- The `pr_review` knob, refused with no reviewer plugin (D1), with a doctor line.
- Start on delivery and on each new head when the lane is idle. Drop on a steer. Drop the running PR review (found by its `running` row, stored `stale`) when the dev lane parks, is unfollowed, cleaned up or discarded, or its PR merges or closes. Start a new PR review when the latest run on the unchanged delivered head is `stale` and the lane is still following.
- Under [P1](#p1-no-pre-delivery-review-on-pr-lanes)(a) or (c), no pre-delivery review on `pr` lanes of `pr_review: auto` repos when `willFollow(l)` is true as `deliver()`'s step switch picks the step ([§4.3](#43-where-review-runs)).
- Refuse `pr_review: auto` on a repo with `no_follow` and on a lane with following off. Raise D14's question when following is turned off before a clean head.
- The answer route of D12: a question records its handler (a new `decisions.handler` column), and `answer_question` routes to it on a `following` or `done` lane without parking. Handlers for the no-reviewer question and D14's unfollow question, whose only answer is `acknowledge`.
- Under [P9](#p9-q6-q7-q8-and-mine-attribution) Q8(a), PR review lanes default to Claude Code until K5 unless the lane or repo sets `review_harness`.
- Tests, with a fake forge:
  - Two kernel pushes start one review per head, and none for an unchanged head or during a round.
  - A foreign push seen twice parks the lane with no question, and its running review is stored stale.
  - Each of park, unfollow, cleanup, discard, merge and close drops the running review as stale.
  - A read racing the kernel's push sets `seen.Moved`, the verdict is stored `stale`, and once the next matching read clears it a new PR review of the same head starts.
  - A steer drops the running review, and a new one starts after its round.
  - `pr_review: auto` with a pin that has no `factory-reviewer` is refused, and `ak doctor` names it.
  - Under P1(a)/(c), a `pr` lane with review on delivers with no pre-delivery review lane on an `auto` repo and still gets one on an `off` repo, and one whose forge isn't a `PRFollower` still gets one. These run on a first delivery, with `PRURL` still empty, and on a later round of the same lane.
  - `pr_review: auto` is refused together with `no_follow` on the repo, and on a lane submitted with following off.
  - `ak follow -off` on a lane in the loop, before any clean head, stores the running review `stale` and raises D14's question.
  - A `following` lane whose PR review meets no reviewer plugin gets the question, stays `following`, and after `review again` with a fixed pin starts one PR review and is still `following`.
  - D14's question on a `done` lane offers only `acknowledge`, any other answer is refused, and after `acknowledge` the lane stays `done` with no review or round started.
  - A question with no handler on a lane that isn't parked is refused, as today.
  - `unfollow` chosen on the no-reviewer question ends the loop and raises no D14 question.
  - An open no-reviewer question is withdrawn as `stale` when a steer starts a round, and asked again when the lane is back to `following` with the pin unchanged.
  - With a dead-end or no-reviewer question open, each of a steer round, a CI round, a park, `ak follow -off`, a merge, a close, cleanup and discard withdraws it as `stale`, and after the merge or close `review again` is refused.
  - `ak follow -off` with a dead-end question open leaves exactly one open question, D14's.
  - `ak follow` on a done lane with D14's question open withdraws it as `stale`.
  - After a foreign push parks the lane, `answer_question` is refused with "has no open question", and resume or `ak follow` brings the lane back to `following`, where a loop question whose situation still holds is asked again.
  - Under Q8(a), a Copilot repo's PR review launches on Claude Code.

**K10. Findings rounds** ([§5.2](#52-deferred-forge-items), [§5.3](#53-findings-rounds)).
- `findings` in `Kinds()`, `FollowFound.Empty()` and the `MaxFollowRounds` check (`forge.go:1053-1060`). Routing through `prReviewed()` with `FollowSeen.Verdict`, findings quoted in the brief, and the reply rule.
- Deferring forge-found items while a PR review runs, with `FollowSeen.Deferred` and `FollowSeen.Owed`.
- The dead-end question and its handler on D12's answer route, and whichever [P15](#p15-pr-loop-dead-ends) options the user picks.
- Under [P14](#p14-additions-to-d9)(a), rotation's second clean run on a head. Under [P8](#p8-pr-loop-budget)(b), findings rounds count against `review_rounds` per PR, and under P8(c) against both budgets.
- Tests:
  - One `changes` verdict starts exactly one round, even after a restart and a second read.
  - A findings-only read starts a round, and one past the budget parks the lane.
  - A human comment read while a PR review runs starts no round until the verdict, then one round carries both.
  - A red CI run deferred during a review and fixed by a rerun before the verdict isn't in the round.
  - A findings-only round creates no `reply` effect. A `review,findings` round with no threads creates it at `approval`. A `review` round with no threads still posts. `pr_replies: off` posts nothing.
  - A clean verdict starts no round.
  - A human comment read while a PR review runs that ends `approve` still starts exactly one round, and the comment is found again if the lane restarts before that round starts.
  - A `no_change` findings round on the same head, a `failed` PR review, and a second `invalid` PR review in a row on one head each raise the question until P15 is decided, each answer does what [§5.5](#55-questions-in-the-loop) says, and then they follow the picked option.
  - `unfollow` chosen on that question ends the loop and raises no D14 question.
  - A `following` lane's dead-end question answered `review again` or `wait for a new head` leaves the lane `following`, never `parked`, and the next forge read still runs on it.
  - An open dead-end question is withdrawn as `stale` when a CI round starts, and asked again when the round ends `no_change` on the same head with the same latest verdict.
  - Under P14(a), a two-model rotation starts a second review on a clean, unchanged head and skips a failed run when counting.
  - Under P8(b), the `review_rounds` cap parks the lane, and under P8(c) whichever cap is lower.

**K11. The merge recommendation** ([§9](#9-merge-recommendation)). The rule, `merge_recs` spans, and the card's missing-condition lines. SchemaGen bump.
- Condition 4 always ships (D10). The added part of 5 and the rotation sentence of 1 ship only under [P14](#p14-additions-to-d9)(a). Under P14(b) none of them ship, and under P14(c) only the confirmed ones.
- Under [P7](#p7-merge_ready-on-followed-lanes)(a), a kernel-owned `merge_ready` item raised from this rule for followed lanes (today none is: `forge.go:476-479`, :715-724), and the dashboard's owes rule changed to match: `internal/dash/owes.go:38` drops its `following` exception for that item, and the `following` case at `owes.go:68-69` yields to an open `merge_ready` item.
- Under [P2](#p2-recommend_merge-without-pr-review)(b), an unfollowed lane's green-CI card shows no recommendation and says "no pack review on this head".
- [P12](#p12-copilot-reviewed-repos-before-k5) as the user picks.
- Tests:
  - A table test with one case per condition.
  - A `CHANGES_REQUESTED` review with green CI and a clean verdict gives none, under every P14 answer.
  - Under P14(a), a comment deferred during an `approve` review gives none while it's deferred or its round runs.
  - A failed run after a clean one gives none. A pending CI round gives none. A stale read gives none and keeps the span open. Review prose that says "merge it" has no effect.
  - P12(a): `unsupported` evidence names its own line and gives none. P12(b): it names its line and still gives one.
  - Under P7(a), a followed lane with a clean loop gets `merge_ready`, and `owes` shows it as owed by the user, not the forge.
  - Under P2(b), an unfollowed green PR gets the card with that line and no recommendation.

**K12. Outcomes** ([§10](#10-data-model)). `pr_outcomes` for read lanes only, the merge commit added to the PR read, the 14-day base fetch into `refs/ak/base/`, span outcomes by cause, merge matching, `after` detection, and unsettled merges kept out of accuracy. SchemaGen bump.
- Tests, store fixtures for each outcome:
  - A rate-limit hold then a merge matches the open span and counts in accuracy.
  - A merge matching a `withdrawn` span relabels it `merged`.
  - A read that fails CI and starts a `ci` round ends the span `superseded`. A read that fails a condition and starts no round ends it `withdrawn`. A human thread ends it `sent_back`.
  - A merge at another head gets `rec_id = 0`. A lane the kernel doesn't read gets no row.
  - A merge 5 days old is unsettled and outside accuracy. A revert found after the lane closed counts.

**K13. Scorecard additions** from [§11](#11-quality-measurement).
- Tests: store fixtures per measure, `null` ratios, a no-rec merge outside accuracy, a pre-delivery verdict outside the escape rate.

**K14. `ak mine` stage attribution.** PR review findings enter `ScoreFailures` (`internal/store/scorecard.go:124-126`, read by `internal/captain/mine.go:86`) through a new `pr_findings` count (the lane's accepted `kind = 'pr'` verdicts with blocking or should_fix findings) added to its `WHERE`, and a new `LaneFailure.PRFindings` list of those findings, quoted. Until K14, mine misses a lane whose only failures are PR findings.
- Tests: fixture lanes hit each rule, and the regex path is removed. A fixture lane with a passing first check, no pre-delivery blocking, no questions and one PR review `changes` verdict appears in `ScoreFailures` with its finding under `PRFindings`, not `Blocking`, and `ak mine` reads it.

**K15. Docs.** Rewrite the review sections of `docs/skills.md` and `docs/checks-and-review.md`, and mark the superseded parts of toolchain-composition. Under P7(a), update `docs/known-gaps.md:48`.
- Tests: docs review.

**K16. Plan and `fixes_pr`.** `plan` on `submit_task` and `ak submit -plan FILE`, stored in `lanes.plan` and quoted in the dev and review briefs. Under [P6](#p6-windows-and-fixes_pr)(a), also `fixes_pr` (`-fixes-pr N`, `lanes.fixes_pr`). SchemaGen bump.
- Tests: a submitted plan reaches both briefs quoted, and an oversized plan is refused. Under P6(a), `fixes_pr` on a PR number the kernel never delivered is refused.

**K17. Draft PRs,** only under [P1](#p1-no-pre-delivery-review-on-pr-lanes)(c). Open `pr_review: auto` PRs as drafts and mark them ready once the first head is clean by [§5.6](#56-rotation)'s rule (two models under [P14](#p14-additions-to-d9)(a), one otherwise), recorded as effects like delivery. Whether to mark ready from day one instead is **pending** (P1).
- Tests: fake gh sees `--draft` at create and `pr ready` exactly once, when the first head is clean, and no draft change after a later finding.

**K18. Remove the kernel rubric** (`brief.go:340-360`) and the `kernel` brief path. It lands only after the drain: once no lane has a running `kernel` or `''` review cycle, which a store query checks before the lane starts. (K18 was first the `review: shadow` value for the reviewer switch, which D11 dropped.)
- Tests: no brief contains rubric text, and a store with no `kernel` or `''` running cycle opens and runs a review cycle as `pack`.

### 14.3 Config

| # | Work | Test |
|---|---|---|
| C1 | `ak skills pin v0.3.0` after F4. Update the captain's factory-captain to the same commit | `ak skills show`, `ak show` on the next lane |
| C2 | agent-kernel: `review` off per D15, `pr_review: auto` per D5 and D13, running the pack's `review-pr` live, add `gofmt -l` and the testskips run so the checks match `.github/workflows/ci.yml:21-30`, `require_stages` in shadow | the next lane's `ak show` lists them |
| C3 | agent-kernel: `stage_mode: enforce` when [P9](#p9-q6-q7-q8-and-mine-attribution)'s bar is met | scorecard evidence rate |

### 14.4 Order and dependencies

MCP inputs are strict (the go-sdk validates each tool call against its inferred schema), so a pack that sends a new field must wait for the kernel that accepts it.

- F1 before K2. F2 and F3 before F4. F4 before C1. F5 after F1 and before F4, so v0.3.0 carries it.
- The pack's evals run a real `ak` (software-factory-skills `tools/eval/run.go:389`, :506-509), so K3 and K6 come before F2, and K8 before F3.
- K6 and K8 before C1, since v0.3.0 sends `validation`, `reviewed_head` and nits on `approve`.
- K1 before K2 and K8. K2 before K9a. K3 before K5, K6 and K11. K4 before K5. K6 before K11.
- K7 before K8. K8 and F3 before K9a. K8 before C1, since v0.3.0 carries the contract the PR review lanes use. K8 and C1 before K18. K9a before K9b. K9b before K10. K10 before K11 and K17. K11 before K12. K12 before K13 and K14.
- K3 and K6 before K14. K6 before K13. K9a before K6's `review.pr` part. K16 before K12's `fixed_after` and before K14.
- K15 after K11.
- SchemaGen bumps land in this order, one number each: K1 (5), K3, K6, K7, K8, K9a, K9b, K10 (`FollowSeen` is JSON, so none unless K10 adds a column), K16, K11, K12. A lane that lands out of order takes the next free number and updates `schemaHashes`.
- C1, K6, K9b, K10 and K11 before C2, and K17 too under P1(c). K6 and K13 before C3.
