# The skill pipeline

**Status:** Proposed
**Version:** 1.5 (2026-12-26)
**Built so far:** the review-submission part of the PR loop (D5, D13). On each new head of a PR it follows, the kernel now starts the factory-reviewer review lane itself, as a report lane on the PR at that head ([docs/internals.md](../internals.md#reviewing-each-new-head)). The repo knob is `pr_review`, on by default with values `on` and `off`, not `auto` and `off`. The review stays a report lane, so its findings reach the captain and don't start a findings round yet. The rest of §5 (review lanes of kind `review`, verdict routing, findings rounds and loop questions, K9a and K9b) is still to build.
**Supersedes:** the parts of [toolchain-composition.md](toolchain-composition.md), [skills.md](../skills.md), [checks-and-review.md](../checks-and-review.md) and [dashboard.md](dashboard.md) listed in [§12](#12-what-this-supersedes).

## 1. Goal

We want agent-kernel and software-factory-skills to work as one system. Every lane on any repo runs the pack's required skills for its kind. The kernel records that each required skill was invoked, and once a repo enforces it, gates on that evidence, not on a fixed sequence. The aim is principal-engineer quality without giving up velocity, and agent-kernel is the first repo to dogfood it.

The split of jobs comes from VISION.md:

- The pack owns how each stage is done and which skill does it.
- The kernel owns when a stage runs, the evidence that it ran, the gates and the measurements. All of it is rule code with no model call (VISION.md:35, :82).
- Worker and reviewer text is data. The kernel reads only typed fields from it, never prose (VISION.md:45-47).

Anything marked pending is the doc's recommendation, not a decision. The user decides those, and [§13](#13-pending-decisions-and-open-questions) lists them. The implementation lanes are in [§14](#14-implementation-lanes).

## 2. Decisions

These are decided, and later lanes build to them.

**D1. The kernel's own review is removed.** Review is done only by factory-reviewer skills, and every review the kernel starts reports through the verdict contract in [§7](#7-review-verdict-contract).
- The rubric (`reviewLook`, `reviewRequest` and their severity variants, `brief.go:357-369`) and the PR-text criteria in `reviewDescription` (`brief.go:349-355`) go. They stay only while a `kernel` or `''` review cycle is still running ([§6](#6-review-settings-migration)), and K18 removes them.
- On a PR, review repeats until a round comes back with 0 blocking and 0 should_fix, the same bar as D9. In the user's words: "It should always go through the review lanes and get reviewed thoroughly until no blockers or serious fixes that should be done before a merge recommendation from kernel".
- Report lanes the captain submits on a PR stay prose.
- Review with no reviewer plugin (unpinned, or a pin without `factory-reviewer`) is refused, with advice to pin a pack or turn review off (K8).

**D2. The pack owns which skill each stage runs,** through `registry.json` `roles.*.entry` (software-factory-skills PR 22). The kernel owns when it runs, validates the map at pin time, and keeps PR 308's built-in map as the fallback.

**D3. implement chains simplify, then validate, inside the pack.** validate is a gate that doesn't edit code (factory-worker `validate/SKILL.md`), so it runs last, on the final tree. simplify edits code, and when it ran last only the kernel checks covered its edits. The kernel doesn't run each stage as its own run. It gates on recorded evidence that each required stage's skill was invoked.

**D4. Missing evidence is recorded in shadow first,** then refused per repo through `require_stages`.

**D5. `pr_review` is `auto` for agent-kernel and `off` elsewhere.** It's a repo knob of its own, separate from `review`. With `auto`, the kernel runs the PR loop: on each new head of a followed PR it runs the pack's `review-pr`, and its blocking or should_fix findings go back to the dev worker as a fix round (a findings round), until a head comes back clean. No kernel rubric is involved.

A lane is `following` while the kernel keeps reading its delivered PR, and a follow round is a worker run started while the lane is following, by a read, a review's findings or a steer. A steer is a captain message to a worker. It also starts a fix round for a lane parked on its PR (`docs/internals.md:141`). A parked lane waits on a question or the user. See [docs/internals.md](../internals.md#following-a-pr) and [Steering a worker](../internals.md#steering-a-worker).

**D6. One global skills pin** for now (meta `skills_pin`, `internal/skills/skills.go:33`).

**D7. The relay duplicates in `~/.copilot/skills` are the user's to remove.** They are `implement`, `review`, `review-pr`, `validate`, `simplify`, `pr-fix`, `open-pr`, `deliver-pr`, plus the enabled `ship-it` and `prepare-pr`. Worker homes are already isolated from them (`docs/skills.md:70`, :93).

**D8. The merge recommendation is a kernel rule,** never a model call ([§9](#9-merge-recommendation)).

**D9. The merge-recommendation bar is the user's:** "agent-kernel should strictly rely on the review skills for merge recommendation".
- A recommendation needs the latest review-pr run on the PR's current head to have recorded skill evidence and a structured verdict with 0 blocking and 0 should_fix. Nits don't block.
- It also needs green required CI, no open question, steer or failed gate, and a fresh read of a mergeable PR.
- The kernel derives the severity counts itself from `findings[].severity` and reads only the verdict, those counts and `reviewed_head` ([§7](#7-review-verdict-contract)).
- Each recommendation and its outcome are recorded and its accuracy measured ([§10](#10-data-model), [§11](#11-quality-measurement)), because "this can be used to incrementally improve the system to measure how many times the recommendations were wrong".

**D10. No outstanding changes request is part of the bar.** No reviewer's latest review on the PR may be `CHANGES_REQUESTED` (condition 4 of [§9](#9-merge-recommendation)). Today's green item already requires it (`internal/supervisor/forge.go:718-719`), as does VISION.md:17.

**D11. The pre-delivery reviewer switch ships live.** K8 swaps the kernel rubric for the pack's `review` with no shadow period. This is a user-approved exception to VISION.md:39 ("shadow first"), because the swap is like for like: one reviewer that gates every push replaces another, and no new step starts acting on a model's verdict. There's no `review: shadow` value.

**D12. The PR loop's questions don't park the lane.** The loop asks its questions while the lane keeps following, and D14's after the lane is `done`. Answering runs that question's own handler and leaves the lane where it is, unless the answer is `unfollow`. Today an answer reaches a kernel handler only on a parked lane (`internal/supervisor/captain.go:632-641`), and kernel questions park their lane (`internal/supervisor/rotation.go:83-96`), so K9b adds a route by the open question rather than by the lane's state.

**D13. The PR loop ships live on agent-kernel,** with findings rounds and the merge recommendation, from day one. There's no `pr_review: shadow` value. This is a second user-approved exception to VISION.md:39.

**D14. A PR unfollowed before any clean head gets an acknowledge-only question.** When following is turned off (`ak follow -off`) before any head came back clean, and not by a loop question's `unfollow` answer, the kernel asks one question saying no AI review has passed the PR's code. Its only answer is `acknowledge`. The lane stays `done`, and nothing else runs.

**D15. agent-kernel turns the pack's pre-delivery `review` off.** Its PRs get the PR loop (D5, D13) plus the captain's factory-reviewer report lane. The user's reason: a pre-delivery review would be a third review of the same change. So on agent-kernel every push goes out after the kernel checks only, whatever [P1](#p1-no-pre-delivery-review-on-pr-lanes) decides for other repos.

**D16. simplify always runs,** and returns at once on a tiny diff. It doesn't wait for a changed-line threshold. The gate stays a plain presence check, and a no-op simplify costs about one skill load (an estimate, not measured).

## 3. Why: what the audit found

The gap audit (report lane l5dcfdb, 2026-12-23) found five problems.

- **No stage's skill is guaranteed.** The only skill any brief names is write-like-me, through `voiceRule` (`internal/devlane/brief.go:23-30`). The dev and report briefs carry it (`brief.go:64`), follow rounds included, since `followBrief` is appended after it (`brief.go:139-141`), and so does the review brief (`brief.go:297-347`, :346). At the audit (2026-12-23) only `pr`-delivery dev briefs named it, and #314 added it to the rest. Skills load by lane kind (`internal/skills/skills.go:48-56`) and get picked up only from their descriptions. The pack's implement ends with "no next skill was invoked" (software-factory-skills `plugins/factory-worker/skills/implement/SKILL.md:96` at cf08285), so validate and simplify never run.
- **The kernel's review is the weakest gate.** It carries its own rubric (`brief.go:357-369`). Severities are set only by rotation or the judge config (`internal/supervisor/review.go:58`), and they were off on all 194 agent-kernel review lanes. Across PRs #257 to #303 the audit classified 66 defects: about 14 caught by kernel review, about 42 by the owner's PR review, 3 by Greptile and 7 after merge. Kernel review approved heads in which the owner then found High or must-fix bugs (#294, #295, #274, #263, #291, #292).
- **Nothing records that a stage ran.** The PostToolUse hook fires on every tool (`internal/adapter/claude/claude.go:149-151`), but `ak hook` reads the payload only for Claude's stop and login checks (`cmd/ak/main.go:2087-2090`). `ak mine` matches skill names in text (`internal/captain/mine.go:255-262`) and filed 42 of 43 lanes as `unattributed`.
- **Rules are written twice.** Fix-round triage is in `follow.go:400-410` and in pr-fix. The review rubric is in `brief.go:357-369` and in review-core. The pack's review defaults to light depth (`plugins/factory-reviewer/skills/review/SKILL.md:23-25`).
- **Defects by the earliest stage that should have caught them:** implement about 32, validate about 17, clarify/plan about 12, simplify about 5.

## 4. How a lane runs

### 4.1 Stages

| Stage | Skill (role context) | Triggered by | Evidence recorded | Gate |
|---|---|---|---|---|
| Clarify, plan | factory-captain `clarify`, `plan` | the captain, before `submit_task` | optional `plan` field on `submit_task` (K16) | none, measured only (pending, [Q3](#q3-plan-artifact)) |
| Implement | `implement` (`dev`) | the kernel, at each dev run, through PR 308's `## Skill` section | `run_skills` row | `require_stages.dev` |
| Simplify | `simplify` | the pack: implement invokes it on every diff (D16) | `run_skills` row | `require_stages.dev` |
| Validate | `validate` | the pack: implement invokes it after simplify | `run_skills` row, plus the `validation` field on `complete` (K6) | `require_stages.dev` |
| Kernel checks | none | the kernel, after `complete` | the check run | a failing check returns the lane (unchanged) |
| Pre-delivery review | `review` (`review`) | the kernel, after checks pass, when `review` is on ([§4.3](#43-where-review-runs)) | `run_skills` row in the review lane, and a `review_verdicts` row | clean verdict on the checked head |
| PR review | `review-pr` (`review.pr`, new) | the kernel, when `pr_review` is `auto`, on each new head of a followed PR ([§5](#5-pr-review-lanes)) | `run_skills` row in the PR review lane, and a `review_verdicts` row | findings start a fix round. A clean verdict feeds the merge recommendation |
| Captain-submitted PR review | `review-pr` (`report.pr`) | the captain, as today (`plugins/agent-kernel/skills/agent-kernel/SKILL.md:25`) | `run_skills` row | none. It stays a report lane |
| Fix round | `pr-fix` (`dev.follow`) | the kernel, on each follow round | `run_skills` rows | `require_stages.dev.follow` |

Validate runs after simplify, so its verdict covers the final tree, simplify's edits included. Simplify still must not change behavior, and the kernel checks run after `complete` on the same tree.

When a repo turns `require_stages` on, the default is D3's skills plus the fix round's entry skill:

```json
"require_stages": {"dev": ["implement", "simplify", "validate"], "dev.follow": ["pr-fix"]},
"stage_mode": "shadow"
```

Gating more than that is pending ([P5](#p5-stage-gates-beyond-d3)).

### 4.2 What evidence counts

The gate asks whether each required skill ran in this attempt. Order inside an attempt isn't gated in v1. It's recorded (`run_skills.seq`) for measurement only.

An attempt is the runs of the lane in one context since the last of these: the lane's start, its last delivered head, a review bounce, or the start of a follow, steer or findings round. The round boundary matters because a round that ends `no_change` delivers no head, and a second round on that head must not reuse the first round's evidence.

A retry after a failed check, a relaunch or a resume is a new `store.Run` (`internal/supervisor/runs.go:744-746`) whose brief carries the kernel's feedback (`brief.go:142-143`). It stays in the same attempt, so a lint-only retry that skips validate isn't refused.

### 4.3 Where review runs

| Delivery | `pr_review: off` | `pr_review: auto` |
|---|---|---|
| `pr` | `review` on: the pack's `review` before each push, where today's review runs (`docs/checks-and-review.md:71`) | the PR loop. Whether pre-delivery review is also dropped is pending ([P1](#p1-no-pre-delivery-review-on-pr-lanes)). On agent-kernel it's off anyway (D15) |
| `local`, `push` | `review` on: the pack's `review` before delivery | same |
| `no-mistakes` | `review` on: the pack's `review` before the hand-off | same |

If P1 drops pre-delivery review, it drops it only for a lane the kernel will follow, which K9b's `willFollow(l)` decides before the first push.

no-mistakes lanes (`internal/devlane/deliver.go:22-24`) are treated like `push`, since the kernel never sees their PR. The pipeline's own review still runs after the hand-off (`docs/checks-and-review.md:148`). A user who wants one AI pass turns `review` off for that repo.

### 4.4 Harnesses

| | Claude Code | Copilot CLI |
|---|---|---|
| Entry call in the brief | `call the Skill tool with skill "factory-worker:implement"` (PR 308) | `call the skill tool with skill "implement"` (PR 308) |
| Skills loaded | `--plugin-dir` in an isolated `CLAUDE_CONFIG_DIR` (`docs/skills.md:93-103`) | `--plugin-dir` in an isolated `COPILOT_HOME` (`docs/skills.md:70-77`) |
| Evidence source | `PostToolUse` with `tool_name: "Skill"` (K3's fixture confirms the fields). It shows the skill was invoked, not that the stage finished | `postToolUse` (`internal/adapter/copilot/copilot.go:132`, :142). Payload shape is a spike ([§8.2](#82-copilot-spike)) |
| Gate before the spike lands | shadow or enforce, per repo | shadow only |
| Merge recommendation | normal | none until K5 (D9, [P12](#p12-copilot-reviewed-repos-before-k5)) |
| Captain stage | factory-captain plugin in `~/.claude/settings.json` | factory-captain plugin, plus the relay duplicates (D7) |

Bare names are ambiguous on Copilot when two loaded plugins ship the same skill (software-factory-skills PR 22, Copilot CLI 1.0.130-3). Worker lanes load one plugin dir, so only a captain session that loads several hits this.

## 5. PR review lanes

The PR review is a review lane (`lane.KindReview`), because only review lanes get the `approve` and `request_changes` tools (`internal/worker/relay.go:83-84`) that `ParseReview` checks (`internal/worker/review.go:26-44`). Its role context is `review.pr`, whose entry is `review-pr` (F1), and it carries the PR number and saved PR context the way report lanes do (`brief.go:90-103`).

### 5.1 When a PR review runs

- One at a time per lane, only while the dev lane is `following` and no round is running.
- A steer during a PR review starts its round at once and drops the review. A new PR review starts after the round.
- When the dev lane leaves `following` for any reason other than a fix round (`internal/lane/lane.go:175-185`), the running review is stored `stale` and its findings aren't routed. That includes a foreign push seen twice, which parks the lane with no question (`internal/supervisor/forge.go:1008-1018`). Resume (`captain.go:628-629`) or `ak follow` brings it back.
- If `ak follow -off` turns following off before any head came back clean (and not through a loop question's `unfollow`), D14's question is asked.
- If the latest run on the unchanged delivered head is `stale`, the lane is still following and idle, and `seen.Moved` (FollowSeen's mark that a read saw a foreign head once, `forge.go:1011-1013`) is empty, the kernel starts a new review of that head.
- Findings rounds count against `MaxFollowRounds` (`internal/devlane/checks.go:94-99`). Using `review_rounds` instead is pending ([P8](#p8-pr-loop-budget)).

### 5.2 Deferred forge items

While a PR review runs, a forge read that finds human comments, red CI or a conflict starts no round. Today any non-empty read starts one (`forge.go:1049-1060`), so K10 adds this.

The read leaves those items unseen, as the budget check does (`forge.go:1053-1055`), so later reads find them again from the PR's current state, and a CI failure a rerun fixed simply isn't found again. The read records only the kinds it deferred, in `FollowSeen.Deferred`, overwritten on each read and cleared when a round starts. Rounds still store their items at start (`FollowSeen.Pending`, `forge.go:1061`) and mark them seen at end (`forge.go:1158`).

When the PR review ends, the kernel reads at once, and that read builds the round:
- `changes`: one round with the findings plus everything found.
- `approve`, `failed` or `invalid`: if anything is found, one round with just that, before any retry, rotation review or dead-end question.
- `stale` from a steer: the first read after the steer's round finds the items.
- `stale` because the lane left `following`: nothing reads the PR, so the items stay unseen.

Under [P14](#p14-additions-to-d9)(a), a non-empty `Deferred` counts as a pending round for condition 5 of [§9](#9-merge-recommendation).

### 5.3 Findings rounds

A verdict with blocking or should_fix findings adds the kind `findings` to the round. A clean head starts none.

- `FollowFound.Kinds()` (`internal/devlane/follow.go:124-137`) gains `findings` after `conflict`, and `Empty()` (`follow.go:120-122`) counts it. The findings reach the worker quoted.
- Each `changes` verdict is routed exactly once, through `FollowSeen.Owed` and `FollowSeen.Verdict` (next to `follow.go:61-76`, K10), so a restart or a second read can't start a second round from it.
- PR replies:
  - Kinds without `review` (findings alone, or with `ci` or `conflict`): no reply.
  - `review` without `findings`: unchanged (`forge.go:1167-1180`).
  - `review` and `findings` with no threads: the reply is created at `approval` status, as `pr_replies: ask` does (`forge.go:1174-1177`), so the user sees it before the pack's findings reach the PR.
  - Any round with threads: only thread replies, as today.
  - `pr_replies: off` still posts nothing (`forge.go:1167`).

### 5.4 Questions in the loop

The loop asks three kinds of question: the dead-end question, the no-reviewer question ([§7](#7-review-verdict-contract)) and D14's. All are answered per D12, and while one is open, condition 5 of [§9](#9-merge-recommendation) gives no recommendation. Every loop question's `unfollow` ends the loop without D14's question.

Three dead ends leave the loop with nothing to start: a findings round ends `no_change` on the same head with `changes` still latest, a PR review ends `failed`, or a second PR review in a row on one head ends `invalid`. How to handle each is pending ([P15](#p15-pr-loop-dead-ends)). Until the user picks, each raises a question whose options P15 lists, recommending `review again`.

Unlike an open review-limit, size or no-checks question (`internal/supervisor/captain.go:609-617`), a loop question doesn't refuse a steer. An open dead-end or no-reviewer question is withdrawn as `stale` on every exit from `following` (`lane.go:175-185`) and asked again if the lane returns to `following` in the same situation. D14's question is withdrawn when `ak follow` takes the lane back to `following` (`lane.go:173`).

### 5.5 Rotation

With `review_models` set, each PR review takes the next model. Under [P14](#p14-additions-to-d9)(a), a head is clean when the latest reviews from the last two distinct models on it are clean, the rule `docs/checks-and-review.md:63` gives for pre-delivery. So after one clean verdict the kernel reviews the head once more with the next model. Without P14(a), or with one model, one clean run is enough.

`invalid`, `failed` and `stale` runs are skipped when finding those two. Pre-delivery handles them differently: a stale review never reaches History (`internal/supervisor/review.go:147-149`), an invalid one is recorded as `failed` (`rotation.go:33-35`), a second failure sends the lane back to the worker for good (`rotation.go:52-57`), and the round limit asks the review-limit question (`rotation.go:48-50`), with `cleanRounds` counting failed rounds as not clean (`rotation.go:331-333`). In the PR loop such a run says nothing about the code. It goes to the retry and dead-end handling, and condition 1 of [§9](#9-merge-recommendation) already withholds the recommendation while the latest run isn't clean.

### 5.6 State and routing

A PR review keeps its own state and never touches the dev lane's pre-delivery fields, which `startReview` writes (`internal/supervisor/review.go:65-71`) and `reviewed()` checks (`review.go:147-148`). K9a builds it as `startReview` builds a lane (`review.go:55-59`), without those writes.

- ID: `<lane>-p<n>`, where n is one more than the dev lane's `pr` rows in `review_verdicts`. Pre-delivery keeps `<lane>-r<round>` (`review.go:49-50`), so the two never collide on `lanes.id` (`internal/store/schema.sql:50`).
- Rotation and retry come from the dev lane's `pr` rows, not `ReviewCycle`. The next model follows the latest row's. An `invalid` latest row is retried once on the same model. A second `invalid` in a row, or a `failed` row, is a dead end.
- Kind: `''` for pre-delivery and `pr` for PR reviews, in both `lanes.review_kind` and `review_verdicts.kind`.
- Routing: `reviewEnded` (`review.go:92-111`) sends a `pr` lane's end to `prReviewed()`. A verdict is routed only if the dev lane is `following`, its `running` row names this lane, the lane's `StartAt` is the delivered head (`forge.go:1004`), and `seen.Moved` is empty. Otherwise it's stored `stale`.
- Scorecard: the blocking-per-PR count (`internal/store/scorecard.go:34-37`) and `blockingFindings` (`scorecard.go:167-191`) filter on `review_kind = ''`. PR findings get their own measures ([§11](#11-quality-measurement)) and their own path into `ak mine` (K14).

## 6. Review settings migration

| Setting | Today | After |
|---|---|---|
| `review` (`ak submit -review`, `ak checks -review`, `ak lane-checks -review`: `cmd/ak/main.go:698`, :883, :941) | off unless asked (`RepoConfig.ReviewOn()`, `internal/devlane/checks.go:80`). When on, a fresh worker reviews before every push with the kernel rubric | Same knob and precedence, now the pack's `review`, where [§4.3](#43-where-review-runs) says. agent-kernel keeps it off (D15) |
| `pr_review` (new) | none | `auto` or `off`, default `off`. `auto` needs following, so it's refused on a repo with `no_follow` (`checks.go:52-55`) and on a lane with following off (pending, [P16](#p16-pr_review-auto-with-following-off)). There's no `shadow` value (D13) |
| Review with no reviewer plugin | kernel rubric | `review: on` and `pr_review: auto` both refused with advice (D1, K8, K9b) |
| `Severities` (`internal/store/records.go:89-91`, set at `internal/supervisor/review.go:58`) | off unless rotation or judge config | always on for PR reviews. Pre-delivery is pending ([P4](#p4-clean-bar-and-severities)) |
| Clean rule | no blocking finding (`brief.go:144-151`, `docs/checks-and-review.md:63`) | PR loop: 0 blocking and 0 should_fix (D1, D9). Pre-delivery: pending (P4) |
| `review_models` (`docs/checks-and-review.md:50-69`) | picks the reviewer per round, and a clean head needs two distinct models | unchanged for pre-delivery. The PR loop uses the two-model rule only under P14(a) ([§5.5](#55-rotation)) |
| `review_rounds` | round budget per delivery, then a question | unchanged for pre-delivery. The PR loop's budget is pending ([P8](#p8-pr-loop-budget)) |
| `review_harness`, `review_model`, `review_reasoning_effort` | reviewer selection | unchanged, and they apply to PR reviews too |

In-flight lanes. The brief kind is recorded on the dev lane in a new `lanes.review_brief` column (K7), set when a review cycle starts: `''` (no cycle yet, or a lane from before K7, read as `kernel`), `kernel` or `pack`. Every cycle started after K8 is `pack`, and one whose pin has no reviewer plugin parks ([§7](#7-review-verdict-contract)). A cycle is the span between budget resets: each delivery (`internal/supervisor/verify.go:298`), each lane retry (`factory.go:160`) and each follow round that ends `no_change` (`forge.go:1206`, :1213), the three callers of `resetReviewBudget` (`rotation.go:16-19`). `ReviewCycle` itself lives as long as the lane (`internal/store/review.go:10-25`). Each review lane copies the kind next to `Severities`, and the parser reads it from there as it reads `Severities` (`internal/supervisor/events.go:80`). Every new rule in [§7](#7-review-verdict-contract) applies only to `pack`, so no running cycle changes midway.

Migration steps for a user: `ak skills pin v0.3.0` (the first tag with roles and the verdict contract), then `ak checks -repo DIR -review on` where pre-delivery review is wanted (agent-kernel leaves it off, D15), and `pr_review: auto` where wanted. `ak doctor` names each repo with `review: on` or `pr_review: auto` and no reviewer plugin in the pin.

## 7. Review verdict contract

One contract covers pre-delivery and PR review lanes. It's emitted through the existing terminal tools `approve` and `request_changes` (`internal/worker/mcp.go:50-60`, :163-178), not prose. With severities on:

| Field | Type | Rule |
|---|---|---|
| verdict | the tool chosen, stored as `approve` or `changes` (`internal/worker/worker.go:36-37`) | `changes` if and only if a finding is `blocking` or `should_fix` |
| `reviewed_head` | 40-hex sha | required on both tools. Must equal the lane's `StartAt`, or the verdict is `invalid` |
| `findings[]` | `{severity, where, text}` (`internal/store/records.go:133-137`) | `severity` in `blocking`, `should_fix`, `nit`. `approve` may carry nits only |
| `summary` | string | on both tools. Quoted to the user, never parsed |

If [P4](#p4-clean-bar-and-severities) goes to (b), pre-delivery lanes without severities keep today's free-text `request_changes` (`FindingsIn`, `mcp.go:54-56`), add `reviewed_head`, and store one blocking finding, as `internal/supervisor/review.go:172-174` does now.

What K8 changes, only for lanes whose `review_brief` is `pack` (a `kernel` or `''` lane keeps today's tools and rules, so an old cycle finishes as it began):
- `ApproveIn` (`mcp.go:50-52`) gains `reviewed_head` and nit-only `findings`. `SeverityFindingsIn` (`mcp.go:58-60`) gains `reviewed_head` and `summary`. The tool schemas mark them optional, and `ParseReview` requires them for `pack`.
- `ParseReview` refuses any finding on `approve` today (`internal/worker/review.go:34-37`). With severities on it allows nits there and refuses `changes` without a blocking or should_fix finding. With severities off it keeps today's rule (`internal/worker/review.go:38-40`).
- `reviewed_head` must be 40 hex characters.

No reviewer plugin at cycle start (after a pin change, or a lane submitted before K8): the dev lane parks with a kernel question, "review is on but the pin has no factory-reviewer", answered `review again` (after pinning a pack with it), `deliver without review` (this head only) or `fail`, recommending `review again`. In the PR loop the same question is asked without leaving `following` and starts no review (K9b). Its answers are `review again`, `skip review for this head` (no recommendation until the next head) and `unfollow`.

`review-pr`'s `report.md` and `drafts.md` go in `summary` or in files the brief allows. The kernel stores them as worker text and posts nothing, since VISION.md:29 allows only the lane's own delivery and replies on its review threads.

Parsing is strict, extending `worker.ParseReview` (`internal/worker/review.go:13-46`): one JSON object, duplicate and unknown keys refused, enums checked, and the verdict checked against the severities. Text fields are redacted and length-capped.

The data is untrusted. The kernel derives the counts itself from `findings[].severity` and reads only the verdict, the counts and `reviewed_head`. `where`, `text` and `summary` reach the user and the dev lane quoted, as `follow.go:390` does for PR text.

The head bound to a verdict is the lane's `StartAt`, which the kernel checked out. `reviewed_head` is a consistency echo that catches a reviewer looking at the wrong tree. A mismatch is `invalid` and gets the existing one retry (`internal/supervisor/review.go:162-167`). `stale` is only for a review the kernel dropped. Each review lane writes one `review_verdicts` row.

## 8. Skill-run evidence

### 8.1 Claude Code

`ak hook claude PostToolUse` already gets the payload on stdin (`cmd/ak/main.go:2075`). The change:

1. When `tool_name` is `Skill`, take the skill from `tool_input`, split `plugin:name`, and drop any skill that isn't the lane's pinned plugin's.
2. Append one JSON line to `$AK_RUN_DIR/skills.jsonl` before relaying. PostToolUse is an activity hook (`internal/adapter/claude/claude.go:126-127`) that tries the relay only once (`cmd/ak/main.go:2098-2104`), so the spool keeps evidence through a supervisor restart.
3. The supervisor reads the spool into `run_skills` when it consumes the run's `complete` and again when the run ends, keyed by (run, seq) so a reread is idempotent.

A `Skill` call shows the skill was invoked, not that its stage passed. `validate`'s outcome comes in the `validation` field (K6), measured and not gated. The worker can write its run dir and could run `ak hook` itself, so evidence is a process check, not a security boundary (pending, [Q4](#q4-evidence-forgery)).

### 8.2 Copilot spike

We don't know yet whether Copilot's `postToolUse` payload names the skill a skill-tool call loaded. A report lane runs Copilot CLI with a one-skill pack, dumps the payloads, and records the fields and version in `docs/skills.md` (K4). Until then Copilot runs record evidence as `unsupported`, count as unknown in the scorecard, and are never refused.

## 9. Merge recommendation

The kernel shows a rule-based recommendation on the `merge_ready` card. It never calls a model and never merges on it (VISION.md:15-18). Conditions 1 (without its rotation part), 2, 3, 6 and the question, steer and failed-gate parts of 5 are D9, and condition 4 is D10. The parts marked "Added" are this doc's, for the user to confirm ([P14](#p14-additions-to-d9)).

A recommendation is given only when all of these hold on the PR's current head:

1. Review. The latest PR review run on that head ended with an `accepted` verdict with 0 blocking and 0 should_fix. A failed, running or verdict-less latest run gives none, even after an earlier clean one. Added: with rotation, the head is also clean by [§5.5](#55-rotation)'s rule.
2. Skill evidence. That run's lane has `run_skills` evidence for `review-pr`. When its harness can't record evidence, the card says "skill evidence unsupported on this harness" and gives none ([P12](#p12-copilot-reviewed-repos-before-k5)).
3. CI. Green by the existing rule: every required check known and passing, pinned to its app where the rule pins one, nothing failing (`internal/supervisor/forge.go:428-436`, :450-451, VISION.md:17).
4. No outstanding changes request (D10, `forge.go:440-449`, :718-719, `docs/checks-and-review.md:136`).
5. Nothing open on the lane: no open question, no steer the worker hasn't finished, no failed check or refused stage gate. Added: no follow round running or pending, counting deferred items ([§5.2](#52-deferred-forge-items)), and no round at its budget.
6. Fresh, mergeable read. The last forge read is within 15 minutes (pending, [P6](#p6-windows-and-fixes_pr)), saw that head, and says the PR merges cleanly.

Otherwise the card names each failed condition in the kernel's own words. The kernel reads only verdict fields, so worker words never shape its advice (VISION.md:47, :82).

This rule covers followed `pr` lanes on `pr_review: auto` repos. The forge rule's `recommend_merge` (`forge.go:557-560`) covers only lanes whose PR the kernel doesn't follow (`docs/checks-and-review.md:144`). Whether it keeps recommending on green CI alone is pending ([P2](#p2-recommend_merge-without-pr-review)).

A followed lane never gets `merge_ready` today (`internal/dash/owes.go:37-38`, `docs/known-gaps.md:48`). Lifting that is pending ([P7](#p7-merge_ready-on-followed-lanes)), and K11 lists what changes.

docs/design/dashboard.md renders the card (`docs/design/dashboard.md:168-200`). This doc proposes to own the rule and the data, which is that doc's open question (g).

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
  kind         TEXT NOT NULL,         -- '' pre-delivery | pr
  pr           INTEGER NOT NULL,      -- 0 for pre-delivery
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

`review_verdicts.status`, final once it leaves `running`:

- `running`: from insert until the review lane reports or ends.
- `accepted`: a verdict that parsed with a matching head.
- `stale`: dropped by the kernel (a new head, a steer, the dev lane leaving `following`), or a verdict that arrived after that or while `seen.Moved` was set.
- `invalid`: malformed, or `reviewed_head` isn't `StartAt`. The retry is a new review lane with its own row (`internal/supervisor/review.go:38-48`, :49-50).
- `failed`: the review lane ended with no verdict.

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

Spans end only on a fresh forge read or a lane event, never on time alone. During a rate-limit hold (`internal/supervisor/forge.go:262-270`) the card shows nothing, since condition 6 fails, but the span stays open. When one read both fails a condition and starts a round, the round's cause sets the outcome.

Each span has one outcome. A span is settled when its outcome can no longer change.

| Outcome | Cause | Settled | In accuracy |
|---|---|---|---|
| `open` | still holds | no | no |
| `sent_back` | a steer, a changes request, or a human review, comment or thread that starts a follow round | at once | yes, wrong |
| `closed` | the PR closed unmerged | at once | yes, wrong |
| `superseded` | a follow round whose kinds are only `ci` or `conflict` | at once | no |
| `withdrawn` | any other lapse with no user action, such as CI rerunning or mergeability lost | at once | no |
| `merged` | the PR merged at this span's head | after 14 days with no revert or fix (pending, [P6](#p6-windows-and-fixes_pr)) | yes, right |
| `reverted`, `fixed_after` | a `merged` span whose `pr_outcomes.after` is set inside the window. The outcome flips from `merged` | at once, without waiting out the window | yes, wrong |

A merge matches the latest span on the merged head that is open or `withdrawn`, which becomes `merged`, and `pr_outcomes.rec_id` points at it. A merge at a head with no such span, including a different head from the one recommended, has `rec_id = 0` and counts under merges without a recommendation, not in accuracy.

Sources for `pr_outcomes`. Only lanes whose PR the kernel reads get a row: followed lanes, and unfollowed lanes on repos with `judge.forge` (`docs/checks-and-review.md:122-124`).
- `ended` and `head` come from the PR read (`internal/devlane/prstatus.go:40-42`).
- `merge_sha` is the merge commit, which K12 adds to the read.
- `after`: for the window after the merge, the supervisor fetches the base branch on its forge pace into a ref under `refs/ak/base/` in the registered repo's clone, never touching the user's branches or a lane's worktree (as dashboard.md does). `reverted` is a base commit saying `This reverts commit <merge_sha>`. `fixed_after` is a merged lane submitted with `fixes_pr: N` (K16, pending P6).

Lane, pin and repo changes:
- `lanes.plan` and `lanes.fixes_pr` (K16), `lanes.review_brief` (K7), `lanes.review_kind` (K9a), and the run's `validation` (K6).
- `decisions.handler` (K9b), naming the answer handler of a question asked without parking (D12).
- `skills_pin` meta gains `schema` and `roles` (`{"dev": "implement", "dev.follow": "pr-fix", "review": "review", "review.pr": "review-pr", "report.pr": "review-pr"}`), validated at pin time (K2).
- Repo config gains `pr_review`, `require_stages` and `stage_mode` (`shadow` by default, `enforce` per repo).
- `FollowSeen` gains `Deferred`, `Owed` and `Verdict` (K10). It's stored as JSON, so no column.

SchemaGen is 4 today (`internal/store/store.go:77`), and PR 308 takes the next number. Each lane that changes `schema.sql` bumps it by one and adds the new hash to `schemaHashes` in `internal/store/readonly_test.go`, which fails until it does (`store.go:72-76`). Two such lanes must land in order. New data goes in new tables where it can, since an older read-only opener ignores a new table.

## 11. Quality measurement

`ak scorecard` today groups dev lanes by skills version only (`internal/store/scorecard.go:43-50`). We add:

| Measure | Definition | Source |
|---|---|---|
| `-repo`, `-harness` | group by repo and by harness as well as version | `lanes` |
| Stage evidence rate | per stage and harness: attempts with evidence / attempts where the stage was required | `stage_checks`, `run_skills` |
| Review escape rate | PR reviews only, see below | `review_verdicts`, forge reads, `pr_outcomes` |
| Defects after merge | merged PRs with `after` set, per merged PR, split by `rec_id != 0` and `rec_id = 0` | `pr_outcomes` |
| Recommendation accuracy | settled `merged` / (settled `merged` + `sent_back` + `closed` + `reverted` + `fixed_after`). Unsettled `merged` spans are counted and shown apart. Every miss is listed with its PR | `merge_recs` |
| Merges without a recommendation | `pr_outcomes` with `ended = merged` and `rec_id = 0`, with their defect rate, shown next to accuracy | `pr_outcomes` |
| Rounds to clean | PR review runs until the first clean head, per PR | `review_verdicts` |

Review escape rate covers `review_verdicts` rows with `kind = 'pr'` only, since nothing re-reviews a pre-delivery head in a way the kernel can match. A clean verdict (an `accepted` row with 0 blocking and 0 should_fix on head H) escaped if, after it:

1. a forge read shows a `CHANGES_REQUESTED` review on H from anyone but the PR's author, or
2. a follow round started on H with at least one review thread, or
3. the PR merged at H and its `pr_outcomes.after` is set.

Escape rate = escaped clean PR verdicts / clean PR verdicts. JSON output carries raw counts, and ratios with nothing to divide by are `null` (`docs/skills.md:48`).

Stage attribution for `ak mine` replaces the text regex (`internal/captain/mine.go:255-262`) with a rule table over `stage_checks`, `run_skills` and `review_verdicts`. The rules are pending ([P9](#p9-q6-q7-q8-and-mine-attribution)). Recommended, first match wins:

1. A required stage had no evidence in the attempt: that stage.
2. A failed first kernel check: `validate`.
3. A PR review finding on a lane whose attempt had full evidence: `implement`.
4. An escaped clean verdict: `review-pr`.
5. A question or an undone ruling: `plan` when the lane has no plan, else `implement`.

## 12. What this supersedes

- `docs/design/toolchain-composition.md`:
  - R7 (:51), "A lane gets at most one automatic AI review", becomes one pack review per head under P1(a) or (c), or one per distinct rotation model where rotation needs two. Under P1(b) a `pr` lane gets two per head. A no-mistakes lane with `review` on gets the pack's `review` and the pipeline's own.
  - The job table: AI review (:32) is the pack's review or review-pr. Other people's PRs (:34) and requirements and plan (:35) move to factory-reviewer `review-pr` and factory-captain `clarify` and `plan`. TDD, cleanup and evidence (:38) are factory-worker, chained per D3.
  - :71 and :75 (relay `clarify`, `plan`, `oss-pr-review`, write-like-me disabled) give way to the pack's captain and reviewer plugins.
  - §5 review precedence (:121) keeps the lane-then-repo order, but its no-mistakes rule gives way to [§4.3](#43-where-review-runs).
- `docs/skills.md`: :3 (kind-to-plugin) gives way to role entries (D2). :43 (a changes request with no severities counts as one) no longer applies to lanes with severities. :60 (mine's text matching) gives way to stage attribution.
- `docs/checks-and-review.md`:
  - :36, the review lane and the rubric it relies on (`brief.go:357-369`).
  - :63, "Only blocking findings require a worker fix", for the PR loop.
  - :71, "Every kernel push uses this gate", on `pr_review: auto` repos if [P1](#p1-no-pre-delivery-review-on-pr-lanes) drops pre-delivery review there, and on agent-kernel already by D15. This relaxes a safeguard: unreviewed code is on the PR until the PR review comes back, and only the merge recommendation stands behind it. Sign-off for other repos is pending ([P11](#p11-sign-off-on-the-relaxed-pre-push-safeguard)).
  - :136, the `ci_green` to `recommend_merge` bullet, only as [P2](#p2-recommend_merge-without-pr-review) decides.
- `docs/design/dashboard.md` (merged in PR 305 as 23472f5), its merge-recommendation section (`docs/design/dashboard.md:168-200`), for the rule and the data. Which document owns them is its open question (g) (`docs/design/dashboard.md:430`), pending. Both leave merges younger than 14 days unsettled and use a 15-minute fresh read, which exists only in these documents, not in code. The dashboard design gives none while a follow round is queued or running. This doc does the same only under P14(a). They differ on:
  - Schema: dashboard.md has one row per lane and head with the inputs as JSON. This doc has spans in `merge_recs` plus `pr_outcomes`.
  - Outcomes: dashboard.md counts only its card's send-back as sent back, counts a merge at a different head as wrong unless a CI or conflict round or the user's push made it, and counts the user's own push as superseded. This doc counts any steer, changes request or human review that starts a round as `sent_back`, uses `superseded` only for CI or conflict rounds, adds `withdrawn`, and counts a merge with no span apart.
  - Open steer: dashboard.md counts a steer message not yet read, or a follow round queued or running (`docs/design/dashboard.md:176`). This doc counts a steer not finished, and under P14(a) any round running or pending, including deferred items.
  - Failed gate: dashboard.md's includes an open review-limit, diff-size or no-checks question and a round at its budget. This doc's is a failed check or refused stage gate, with the budget only under P14(a). Those questions still block here as open questions.
  - Verdict status: this doc needs an `accepted` latest run. The dashboard design reads the counts with no named status.
  - Repos: this rule applies only to followed `pr` lanes on `pr_review: auto` repos. The dashboard design has no such limit.
  - Harness evidence: under P12(a), unsupported evidence gives none and the card says so. In dashboard.md a run with no skill record just fails the fact.
  - Rotation: this doc's two-model rule (P14(a)) has no counterpart there.
  - Green CI alone: dashboard.md's (h) is this doc's [P2](#p2-recommend_merge-without-pr-review). Both pending.
  - Facts on render: dashboard.md recomputes every fact on each render and shows the recommendation only with an open `merge_recs` row for that head. This doc ends spans only on a read or lane event. The two fit: the span records the advice, and the render check hides a lapsed fact before the next read.
  - Unresolved threads: dashboard.md's (j), pending, asks whether an unresolved thread with no changes request blocks. Here only a `CHANGES_REQUESTED` review (condition 4) or a thread that starts a round (condition 5) blocks.
  - Shadow: dashboard.md's (k) asks whether rows are first recorded unshown. By D13 there's no shadow here, so (k) would amend D13.
  - Fix lanes: dashboard.md has `-fixes <lane>`. This doc has `fixes_pr: N`, which also covers a fix PR the kernel didn't deliver.
  - The card's layout stays dashboard.md's.
- `VISION.md:39`, "shadow first", for D11 and D13 only. Every other new model-driven step still ships in shadow.
- `VISION.md:17`: "an approval from the kernel's reviewer" reads, under D1, as one from the pack's reviewer in a kernel-started review lane.
- `plugins/agent-kernel/skills/agent-kernel/SKILL.md:15` (submit reviews, don't use `code-review`) still holds. The automatic PR review is a separate review lane.

## 13. Pending decisions and open questions

### Pending decisions

Each has options and the doc's recommendation. The user decides.

#### P1. No pre-delivery review on pr lanes

- (a) On `pr_review: auto` repos, `pr` lanes skip pre-delivery review, and the PR loop is their only review.
- (b) Keep both.
- (c) As (a), but the kernel opens the PR as a draft and marks it ready after the first clean head (K17).

Under (a) or (c) only a lane that `willFollow(l)` says will be followed skips it (K9b). With `pr_review: off` pre-delivery review stays in every option. Moot for agent-kernel by D15.

**Recommend (c).** One review loop, no lost velocity, and the draft tells human reviewers the code isn't reviewed yet. (b) runs two AI passes per head. Under (c), whether to mark ready once clean or open ready with a label is the user's call. Recommend ready once clean.

#### P2. recommend_merge without PR review

- (a) Unfollowed lanes keep today's green-CI `recommend_merge` (`forge.go:557-560`).
- (b) They keep the `merge_ready` card with no recommendation, and the card says "no pack review on this head".

(a) conflicts with D9's "strictly rely on the review skills", so it's listed for the user to confirm or drop.

**Recommend (b),** so "recommended" always means the full bar.

#### P4. Clean bar and severities

- (a) Pre-delivery uses the 0/0 bar with severities always on (K8 builds the should_fix bounce).
- (b) Pre-delivery keeps "no blocking" and severities as today.

**Recommend (a).** One bar for every review. It follows from D1 if [P18](#p18-does-d1-cover-pre-delivery-review) goes to (a).

#### P5. Stage gates beyond D3

- (a) Gate only D3's skills and `pr-fix` on fix rounds.
- (b) Also require pr-fix to invoke validate, and gate `review` and `review.pr` lanes on their entry skill.

**Recommend (b) in shadow,** enforced once its evidence rate is known.

#### P6. Windows and fixes_pr

The 15-minute fresh read (from dashboard.md), the 14-day post-merge window and `fixes_pr`.

- (a) Take all three.
- (b) Drop `fixes_pr` and rely on revert detection.

**Recommend (a).** Without `fixes_pr`, a fix PR like #303 never counts against the PR it fixed.

#### P7. merge_ready on followed lanes

- (a) A followed lane with a clean loop gets `merge_ready` and the recommendation (K11).
- (b) Show the recommendation only in `show_lane`.

**Recommend (a).** The PR loop runs only on followed lanes, so (b) means agent-kernel never sees a card.

#### P8. PR loop budget

- (a) Findings rounds count against `MaxFollowRounds`.
- (b) Against `review_rounds`.
- (c) Both, whichever runs out first.

**Recommend (a).** A findings round is a fix round, and one budget is easier to reason about.

#### P9. Q6, Q7, Q8 and mine attribution

- Q6. When to enforce. (a) After 20 consecutive Claude dev attempts with full evidence. (b) After two weeks of shadow. (c) Only by hand. **Recommend (a)**, applied by hand through C3.
- Q7. AI marker on follow replies. The kernel marks them (`internal/devlane/follow.go:280-282`, brief at `follow.go:412`), and the pack's VISION says no marker. (a) Keep the kernel's marker and drop the pack rule for kernel lanes. (b) Drop the marker. **Recommend (a).** The kernel posts under the user's account, and reviewers should know an agent wrote it.
- Q8. PR review harness before the Copilot spike. (a) Claude Code until K5. (b) The repo's reviewer harness. **Recommend (a)** for agent-kernel, where 20 of 22 report lanes already ran on Claude, keeping it clear of [P12](#p12-copilot-reviewed-repos-before-k5). Elsewhere (b) with P12's answer.
- Attribution: **Recommend** the five rules in [§11](#11-quality-measurement), revisited after the first `ak mine` run.

#### P11. Sign-off on the relaxed pre-push safeguard

Under P1(a) or (c), `pr` lanes push before any AI review ([§12](#12-what-this-supersedes)).

- (a) Accept it.
- (b) Don't, which means P1(b).

The user already accepted it for agent-kernel (D15). P11 covers other `pr_review: auto` repos.

**Recommend (a) with P1(c),** so the draft carries the warning.

#### P12. Copilot-reviewed repos before K5

- (a) No recommendation on Copilot-reviewed PRs until K5, and the card names the unsupported evidence.
- (b) Amend D9 to exempt `unsupported` evidence before K5, and the card says the skill run is unverified.

**Recommend (a).** The bar stays the user's, and Q8(a) keeps agent-kernel unaffected.

#### P14. Additions to D9

[§9](#9-merge-recommendation) adds two conditions: the two-model rotation rule, and no follow round running, pending or at its budget.

- (a) Confirm both.
- (b) Drop both.
- (c) Confirm one.

**Recommend (a).** Each covers a case where the bar holds but a merge would still be wrong: a second model hasn't looked, or a fix is on its way.

#### P15. PR loop dead ends

The three dead ends of [§5.4](#54-questions-in-the-loop). K10 builds the picked option.

A findings round ends `no_change` on the same head:
- (a) Re-review once with the next model, then ask if still `changes`.
- (b) Ask at once.

**Recommend (a).** The worker may be right that a finding doesn't apply, and a second reviewer settles most of those.

A PR review ends `failed`:
- (a) Retry once on the same model, then ask.
- (b) Retry once on the next model, then ask.
- (c) Ask at once.

**Recommend (a).** It matches the one retry a failed pre-delivery review gets with rotation (`internal/supervisor/review.go:38-48`). Without rotation the legacy path fails the lane (`internal/supervisor/review.go:220-239`, `docs/checks-and-review.md:85-88`), which a delivered PR can't do without leaving it unreviewed.

A second PR review in a row on one head ends `invalid`:
- (a) Ask at once.
- (b) Retry once more on the next model, then ask. Without rotation, (a).

**Recommend (b).** Two malformed verdicts from one model point at that model.

The interim question, until these are decided:
- (a) `review again` (one more PR review of the head, on the next model or the same one without rotation), `wait for a new head` (no review or recommendation on this head, and the next head starts one as usual) and `unfollow` (as `ak follow -off`, with no D14 question).
- (b) As (a), plus `ship anyway`, which records the head as clean for condition 1, as `reviewLimit`'s does for one SHA (`internal/supervisor/rotation.go:83-96`).

**Recommend (a),** with `review again` as the question's recommendation. (b) would let a recommendation stand on a head no reviewer passed, against D9.

#### P16. pr_review auto with following off

The PR loop runs only while `follows(l)` is true (`internal/supervisor/forge.go:836-850`), which is false on a repo with `no_follow` (`internal/devlane/checks.go:52-55`) and on a lane with following off. Until the user picks, K9b refuses.

- (a) Refuse `pr_review: auto` together with `no_follow`, and on a lane submitted with following off.
- (b) Accept it and fall back to pre-delivery review for those lanes.

**Recommend (a).** A fallback the user doesn't see would hide that the loop can't run. `ak follow -off` later is D14.

#### P18. Does D1 cover pre-delivery review?

D1's quote is about reviews "before a merge recommendation".

- (a) Yes. Then [P4](#p4-clean-bar-and-severities)(a)'s bar follows, and the only open choice is the skill, `review` or `review-pr`.
- (b) No. D1 sets the bar for the PR loop only, and P4 stays open.

**Recommend (a).** The user's words name no stage. The doc keeps `review` for pre-delivery, since `review-pr` expects a PR that doesn't exist yet.

### Open questions

The doc uses each recommendation below as a working assumption and marks it pending where it does.

Earlier items that moved: Q1 (one review knob or two) became D5. Q2 (simplify always or above a size) became D16. P13 became D11. P10 became D13, and P17 (gating during shadow) went with it. Part of P16 became D14, and part of P14 became D10. Q5 became P3, and P3 was removed because D1 makes the no-reviewer refusal part of D1. Q6 to Q8 moved under P9.

#### Q3. Plan artifact

- (a) `plan` is optional on `submit_task` and only measured.
- (b) Add `plan` to `require_stages` for repos that want it.

**Recommend (a)** now, then (b) if the scorecard ties specs that don't match the code to lanes without a plan.

#### Q4. Evidence forgery

- (a) Accept hook evidence as a process check.
- (b) Cross-check it against the session transcript at run end.

**Recommend (a).** A worker gains nothing by faking a stage it could run, and the sandbox work is the real boundary. Revisit if the evidence and escape rates disagree.

## 14. Implementation lanes

Each item is one lane, under about 1,000 changed lines, with the test that must fail without it. F is pack work, K is kernel work and C is agent-kernel config. An item tied to a pending decision ships only in the form the user picks.

### 14.1 Pack

| # | Work | Test |
|---|---|---|
| F1 | Merge PR 22 (roles with `entry`, `schema: 1`), rebased on pack #23, with a `review.pr` context whose entry is `review-pr` | skillcheck tests in PR 22, plus one for `review.pr` |
| F2 | implement ends by invoking simplify, then validate, and passes validate's verdict as `complete`'s `validation` field. Drop "no next skill was invoked". pr-fix invokes validate only if [P5](#p5-stage-gates-beyond-d3) says so | eval task asserting both skills ran in that order and the field is set, on both harnesses. The order is the pack's to keep, since the kernel doesn't gate it |
| F3 | review and review-pr in kernel review lanes: thorough depth, finish through `approve` or `request_changes` with `reviewed_head`, `summary` and severities. review-core gains the PR-text-vs-code role that leaves the kernel with D1 | reviewer eval with a golden diff and expected severities |
| F4 | Cut v0.3.0 after a fresh eval run | release tool's checks |
| F5 | Under [P9](#p9-q6-q7-q8-and-mine-attribution) Q7(a): the pack's VISION and pr-fix drop the no-marker rule for replies the kernel posts. The kernel adds the marker itself (`internal/devlane/follow.go:280-282`) | skillcheck passes, and a skillcheck rule fails if pr-fix tells a kernel-lane worker to write or avoid a marker |

### 14.2 Kernel

**K1. Land PR 308.** Entry skill per role and `lanes.skills_start`, at SchemaGen 12.
- Tests: those in PR 308.

**K2. Roles at pin time.** Read `roles.*.entry`. Refuse an unknown `schema`, an entry naming a missing or non-invocable skill, or an unknown context. Record roles in the pin. PR 308's map is the fallback for a legacy pack.
- Tests: fake packs with valid roles, a missing skill, schema 2, and a legacy pack.

**K3. Claude evidence** ([§8.1](#81-claude-code)). Parse `PostToolUse`, spool, `run_skills`, and show it in `ak show` and `show_lane`. SchemaGen bump.
- Tests: a captured payload fixture, a spool reread after restart, non-Skill tools ignored, and `other-plugin:implement` on a lane pinned to factory-worker writes no `run_skills` row.

**K4. Copilot payload spike** ([§8.2](#82-copilot-spike)), a report lane.
- Tests: none.

**K5. Copilot evidence parser,** from K4's fixture.
- Tests: a fixture test.

**K6. Stage gates.** `require_stages`, `stage_mode` and `stage_checks`, counted per attempt ([§4.2](#42-what-evidence-counts)). Shadow records. Enforce returns the lane like a failed check, inside the same retry budget. Under [P5](#p5-stage-gates-beyond-d3)(b), the `review` context too, and `review.pr` once K9a has landed. `complete` takes an optional `validation` object (`verdict` `pass` or `fail`, and a failure count), stored on the run, quoted on show, never gated. SchemaGen bump.
- Tests:
  - Evidence in run 1 and a check-failed retry with none passes.
  - A run after a review bounce with no validate is refused in enforce and only recorded in shadow.
  - A Copilot run is never refused before K5.
  - A malformed `validation` is refused.
  - In enforce, a follow round 2 with no `pr-fix` evidence is refused after a round 1 that had it and ended `no_change`.
  - Under P5(b), a review lane with no `review` evidence is recorded in shadow.

**K7. `lanes.review_brief`** ([§6](#6-review-settings-migration)). SchemaGen bump.
- Tests: rounds r1 and r2 of one cycle get the same brief kind after the default changes between them, and a lane with `''` gets the `kernel` brief.

**K8. D1 for pre-delivery,** for `pack` cycles only. SchemaGen bump.
- The contract changes in [§7](#7-review-verdict-contract). `validReview` (`internal/supervisor/rotation.go:174-192`) accepts a nit-only `approve` with severities on.
- Under [P4](#p4-clean-bar-and-severities)(a): severities always on, should_fix bounces the lane as blocking does (`rotation.go:69`, `internal/supervisor/review.go:182`), and `cleanRounds` (`rotation.go:331`) counts should_fix as not clean.
- `review_verdicts` with every status, backfilled from `ReviewCycle.History` (`internal/supervisor/review.go:169-180`). `approve` or `changes` becomes `accepted`. `failed` or an empty `Verdict` (`review.go:169-181`, :221-239) becomes `failed`. History records malformed and verdict-less ends both as `failed` (`rotation.go:33-35`), so no backfilled row is `invalid`. `started_at` is the review lane's `created_at`, and `skills` its recorded version or `none`.
- Refuse review with no reviewer plugin, with a doctor line. Park a cycle that starts with none, answered through its own handler next to `answerReviewLimit` (`rotation.go:122`).
- Tests:
  - A `pack` cycle's brief has no rubric text, and a `kernel` cycle's still does.
  - `approve` with a nit passes on a plain and a rotation lane, and with a should_fix is refused.
  - `changes` with only nits is refused with severities on. A free-text `changes` with severities off still parses.
  - A missing or short `reviewed_head` is refused on a `pack` lane. `kernel` and `''` lanes still parse today's payload.
  - A head mismatch is `invalid` and retried once. Findings are quoted on show.
  - Review on with no reviewer plugin is refused at submit. A lane whose pin then drops it parks with the question at its next cycle, starts no review lane, and each answer does what [§7](#7-review-verdict-contract) says.
  - Backfill: a `failed` round and an empty-`Verdict` round both become `failed`.
  - Under P4(a), a should_fix-only verdict returns the lane, and a two-model rotation with a should_fix on one model isn't clean.

**K9a. PR review lanes and their routing** ([§5.6](#56-state-and-routing)). About 700 lines. SchemaGen bump.
- `KindReview` with context `review.pr`, PR number and context, ID `<lane>-p<n>`, `lanes.review_kind`, the `running` row as state, rotation and retry from rows, `reviewEnded` routing to `prReviewed()`, and the scorecard and `blockingFindings` filters.
- Tests:
  - A following lane gets its verdict stored and routed, where `reviewed()` would drop it.
  - Two PR reviews on one lane get `-p1` and `-p2`.
  - A PR review's end raises no `kernel.reviewed` event, and the dev lane's pre-delivery fields are unchanged.
  - An `invalid` verdict ends that lane, and the retry is a new lane with its own row on the same model.
  - A PR review's findings don't change `blocking/PR` or the `Blocking` list of `ScoreFailures`.
  - After a read sets `seen.Moved`, a `changes` verdict on the delivered head is stored `stale` and starts no round.

**K9b. PR review triggers and loop questions.** About 500 lines. SchemaGen bump (`decisions.handler`).
- The `pr_review` knob, refused with no reviewer plugin, with a doctor line.
- Start on delivery and on each new head when idle. Drop on a steer, and on every exit from `following` (stored `stale`). Restart on a `stale` latest run on an unchanged head when `seen.Moved` is empty. A read racing the kernel's push sets `seen.Moved`, and the next matching read clears it (`forge.go:1020`).
- `willFollow(l)` for [P1](#p1-no-pre-delivery-review-on-pr-lanes)(a) or (c): a dev lane with `pr` delivery, a `PRFollower` forge, and `Follow` and `NoFollow` read as `follows` reads them (`forge.go:840-850`), but without its `PRURL` check. `follows(l)` can't be used, because it's false while `PRURL` is empty (`forge.go:837`), and `deliver()` picks the review step (`internal/supervisor/verify.go:434-438`) before the first push sets `PRURL` (`verify.go:283`).
- Refuse `pr_review: auto` with `no_follow` and on a lane with following off. Raise D14's question when `ak follow -off` turns following off before a clean head, other than through a loop question's `unfollow`.
- D12's route: a new `decisions.handler` column, and `answer_question` routes to it on a `following` or `done` lane ahead of the parked checks. Handlers for the no-reviewer question and D14's. A foreign-push park (`FollowStop`, `lane.go:177`) inserts no decision, since the only insert sites are `events.go:164`, `checksgate.go:37`, `rotation.go:94` and `sizegate.go:81`, so `answer_question` there stays refused (`captain.go:668-675`).
- Withdraw open loop questions on every exit from `following`, and D14's on re-follow ([§5.4](#54-questions-in-the-loop)).
- Under [P9](#p9-q6-q7-q8-and-mine-attribution) Q8(a), PR reviews default to Claude Code until K5 unless `review_harness` is set.
- Tests, with a fake forge:
  - Two kernel pushes start one review per head, and none for an unchanged head or during a round.
  - A foreign push seen twice parks the lane with no question and stores its running review stale.
  - Park, unfollow, cleanup, discard, merge and close each drop the running review as stale.
  - A read racing the kernel's push sets `seen.Moved`, the verdict is stored `stale`, and once the next matching read clears it a new review of the same head starts.
  - A steer drops the running review, and a new one starts after its round.
  - `pr_review: auto` with no `factory-reviewer` in the pin is refused, and `ak doctor` names it.
  - Under P1(a)/(c), a `pr` lane delivers with no pre-delivery review on an `auto` repo and still gets one on an `off` repo or a non-`PRFollower` forge, on a first delivery with `PRURL` empty and on a later round.
  - `pr_review: auto` is refused with `no_follow` and on a lane with following off.
  - `ak follow -off` before any clean head stores the running review `stale` and raises D14's question.
  - A `following` lane whose PR review meets no reviewer plugin gets the question and stays `following`. After `review again` with a fixed pin it starts one review. After `skip review for this head` it starts no review and gives no recommendation on that head, and the next head starts a review as usual.
  - D14's question offers only `acknowledge`, refuses any other answer, and leaves the lane `done` with nothing started.
  - A question with no handler on a lane that isn't parked is refused, as today.
  - `unfollow` on the no-reviewer question ends the loop with no D14 question.
  - With a dead-end or no-reviewer question open, a steer round, a CI round, a park, `ak follow -off`, a merge, a close, cleanup and discard each withdraw it as `stale`. After a merge or close, `review again` is refused. It's asked again when the lane is back to `following` in the same situation.
  - `ak follow -off` with a dead-end question open leaves only D14's question open.
  - `ak follow` on a done lane withdraws D14's question.
  - After a foreign-push park, `answer_question` is refused with "has no open question", and resume or `ak follow` brings the lane back to `following`.
  - Under Q8(a), a Copilot repo's PR review launches on Claude Code.

**K10. Findings rounds** ([§5.2](#52-deferred-forge-items), [§5.3](#53-findings-rounds)).
- `findings` in `Kinds()`, `Empty()` and the `MaxFollowRounds` check (`forge.go:1053-1060`). Routing exactly once: `prReviewed()` sets `FollowSeen.Owed` to the verdict id in the transaction that stores it. The next read starts the round through the existing follow path (`forge.go:1061`). At round end `Verdict` is set to the owed id and `Owed` cleared. A verdict id at or below `Verdict`, or equal to `Owed` while its round runs, is never routed again. Findings quoted in the brief, and the reply rule.
- Deferral with `FollowSeen.Deferred`.
- The dead-end question and handler on D12's route, and the [P15](#p15-pr-loop-dead-ends) options the user picks.
- Under [P14](#p14-additions-to-d9)(a), rotation's second clean run. Under [P8](#p8-pr-loop-budget)(b) or (c), the `review_rounds` budget.
- Tests:
  - One `changes` verdict starts exactly one round, even after a restart and a second read.
  - A findings-only read starts a round, and one past the budget parks the lane.
  - A human comment read during a PR review starts no round until the verdict, then one round carries both. After an `approve`, it still starts exactly one round, and is found again if the lane restarts before that.
  - A red CI run deferred and fixed by a rerun before the verdict isn't in the round.
  - Replies: findings-only creates no `reply` effect, `review,findings` with no threads creates it at `approval`, `review` with no threads still posts, and `pr_replies: off` posts nothing.
  - A clean verdict starts no round.
  - Each dead end raises the question until P15 is decided, each answer does what P15's interim options say, and after that it follows the picked option.
  - `unfollow` on that question raises no D14 question. `review again` or `wait for a new head` leaves the lane `following`, never `parked`, and the next read still runs.
  - An open dead-end question is withdrawn when a CI round starts, and asked again when the round ends `no_change` with the same head and verdict.
  - Under P14(a), a two-model rotation starts a second review on a clean head and skips a failed run when counting.
  - Under P8(b) the `review_rounds` cap parks the lane, and under P8(c) whichever cap is lower.

**K11. The merge recommendation** ([§9](#9-merge-recommendation)). The rule, `merge_recs` spans, and the card's missing-condition lines. SchemaGen bump.
- Condition 4 always ships (D10). The added parts ship only as [P14](#p14-additions-to-d9) decides.
- Under [P7](#p7-merge_ready-on-followed-lanes)(a), a kernel-owned `merge_ready` item from this rule for followed lanes. Today `raiseForge` raises nothing for a lane that isn't done, closed or failed (`forge.go:476-479`), and the green item comes from the `ci_green` verdict (`forge.go:715-724`). The dashboard changes too: `internal/dash/owes.go:38` drops its `following` exception for that item, and the `following` case at `owes.go:68-69`, which shows the lane as owed by the forge, yields to an open `merge_ready` item.
- Under [P2](#p2-recommend_merge-without-pr-review)(b), an unfollowed green card shows no recommendation and says "no pack review on this head". [P12](#p12-copilot-reviewed-repos-before-k5) as picked.
- Tests:
  - A table test with one case per condition.
  - A `CHANGES_REQUESTED` review with green CI and a clean verdict gives none under every P14 answer.
  - Under P14(a), a comment deferred during an `approve` review gives none while deferred or its round runs.
  - A failed run after a clean one gives none. A pending CI round gives none. A stale read gives none and keeps the span open. Review prose saying "merge it" has no effect.
  - P12(a): `unsupported` evidence names its line and gives none. P12(b): it names its line and gives one.
  - Under P7(a), a followed lane with a clean loop gets `merge_ready`, owed by the user.
  - Under P2(b), an unfollowed green PR gets the card with that line and no recommendation.

**K12. Outcomes** ([§10](#10-data-model)). `pr_outcomes` for read lanes only, the merge commit added to the PR read, the base fetch into `refs/ak/base/`, span outcomes by cause, merge matching, `after` detection flipping a `merged` span to `reverted` or `fixed_after`, and settling. SchemaGen bump.
- Tests, store fixtures per outcome:
  - A rate-limit hold then a merge matches the open span.
  - A merge matching a `withdrawn` span relabels it `merged`.
  - A failing read that starts a `ci` round ends the span `superseded`. One that starts no round ends it `withdrawn`. A human thread ends it `sent_back`.
  - A merge at another head gets `rec_id = 0`. A lane the kernel doesn't read gets no row.
  - A merge 5 days old is unsettled. A revert found on day 3, after the lane closed, flips the span to `reverted` and settles it at once.

**K13. Scorecard additions** ([§11](#11-quality-measurement)).
- Tests: store fixtures per measure, `null` ratios, accuracy computed as in §11 with unsettled spans shown apart, a no-rec merge outside accuracy, and a pre-delivery verdict outside the escape rate.

**K14. `ak mine` stage attribution.** PR findings enter `ScoreFailures` (`internal/store/scorecard.go:124-126`, read by `internal/captain/mine.go:86`) through a new `pr_findings` count added to its `WHERE`, and a new `LaneFailure.PRFindings` list, quoted. Until K14, mine misses a lane whose only failures are PR findings.
- Tests: fixture lanes hit each rule, and the regex path is gone. A lane with a passing first check, no pre-delivery blocking, no questions and one PR `changes` verdict appears in `ScoreFailures` with its finding under `PRFindings`, and `ak mine` reads it.

**K15. Docs.** Rewrite the review sections of `docs/skills.md` and `docs/checks-and-review.md`, and mark the superseded parts of toolchain-composition. Under P7(a), update `docs/known-gaps.md:48`.
- Tests: docs review.

**K16. Plan and `fixes_pr`.** `plan` on `submit_task` and `ak submit -plan FILE`, stored in `lanes.plan` and quoted in the dev and review briefs. Under [P6](#p6-windows-and-fixes_pr)(a), `fixes_pr` (`-fixes-pr N`, `lanes.fixes_pr`). SchemaGen bump.
- Tests: a plan reaches both briefs quoted, and an oversized one is refused. Under P6(a), `fixes_pr` on a PR the kernel never delivered is refused.

**K17. Draft PRs,** only under [P1](#p1-no-pre-delivery-review-on-pr-lanes)(c). Open `pr_review: auto` PRs as drafts and mark them ready once the first head is clean by [§5.5](#55-rotation)'s rule, recorded as effects like delivery. Ready from day one instead is pending (P1).
- Tests: fake gh sees `--draft` at create and `pr ready` exactly once, when the first head is clean, and no draft change after a later finding.

**K18. Remove the kernel rubric** (`brief.go:349-369`) and the `kernel` brief path, only after the drain: a store query confirms no lane has a running `kernel` or `''` cycle. (K18 was first the `review: shadow` value, which D11 dropped.)
- Tests: no brief contains rubric text, and a store with no such cycle runs a review cycle as `pack`.

### 14.3 Config

| # | Work | Test |
|---|---|---|
| C1 | `ak skills pin v0.3.0` after F4. Update the captain's factory-captain to the same commit | `ak skills show`, `ak show` on the next lane |
| C2 | agent-kernel: `review` off per D15, `pr_review: auto` per D5 and D13 (the pack's `review-pr`, live), `require_stages` in shadow. Its lane checks already match `.github/workflows/ci.yml:21-30` (gofmt -l, vet, and go test through testskips) | the next lane's `ak show` lists them |
| C3 | agent-kernel: `stage_mode: enforce` when [P9](#p9-q6-q7-q8-and-mine-attribution)'s bar is met | scorecard evidence rate |

### 14.4 Order and dependencies

MCP inputs are strict (the go-sdk validates each call against its schema), so a pack that sends a new field must wait for the kernel that accepts it.

- F1 before K2. F2 and F3 before F4. F4 before C1. F5 after F1 and before F4.
- The pack's evals run a real `ak` (software-factory-skills `tools/eval/run.go:389`, :506-509), so K3 and K6 come before F2, and K8 before F3.
- K6 and K8 before C1, since v0.3.0 sends `validation`, `reviewed_head` and nits on `approve`.
- K1 before K2 and K8. K2 before K9a. K3 before K5, K6 and K11. K4 before K5. K6 before K11.
- K7 before K8. K8 and F3 before K9a. K8 before C1, since v0.3.0 carries the contract the PR review lanes use. K8 and C1 before K18. K9a before K9b. K9b before K10. K10 before K11 and K17. K11 before K12. K12 before K13 and K14.
- K3 and K6 before K14. K6 before K13. K9a before K6's `review.pr` part. K16 before K12's `fixed_after` and before K14.
- K15 after K11.
- SchemaGen bumps land in this order, one number each: K1 (5), K3, K6, K7, K8, K9a, K9b, K10 (none unless it adds a column), K16, K11, K12. A lane that lands out of order takes the next free number and updates `schemaHashes`.
- C1, K6, K9b, K10 and K11 before C2, and K17 too under P1(c). K6 and K13 before C3.
