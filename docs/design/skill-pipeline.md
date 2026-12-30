# The skill pipeline

**Status:** Proposed, partly built.
**Version:** 1.6 (2026-12-28). Cut to the decisions, the stages, the verdict contract and what's left. The gap audit, the data model and the list of what it superseded are in the git history of this file.

**Built so far:**

- K1: the start skill per context and `lanes.skills_start` ([#308](https://github.com/venkatsowrirajan/agent-kernel/pull/308), [skills](../skills.md)). Each lane loads a `factory` plugin built from the pin's roles ([#325](https://github.com/venkatsowrirajan/agent-kernel/pull/325)), so the brief says `factory:implement`. With a pinned pack that has a skill graph, each run's start skill comes from the graph's `entry` triggers ([pack contract](../pack-contract.md#start-contexts)). The kernel's own map (`skills.Starts`) is the fallback for a pack with no graph.
- D1 for pre-delivery review, without the `review_brief` column. Every review lane runs factory-reviewer and refuses to launch without it, and the kernel rubric is gone ([#328](https://github.com/venkatsowrirajan/agent-kernel/pull/328), [checks and review](../checks-and-review.md#review-by-a-fresh-worker)).
- The typed verdict, read from PR report lanes ([#328](https://github.com/venkatsowrirajan/agent-kernel/pull/328), [#354](https://github.com/venkatsowrirajan/agent-kernel/pull/354)).
- The review half of the PR loop (D5, D13). On each new head of a PR it follows, the kernel starts a factory-reviewer report lane on the PR at that head ([internals](../internals.md#reviewing-each-new-head)). The repo knob is `pr_review`, on by default, with values `on` and `off` (not `auto` and `off` as D5 first said). The review stays a report lane, so its findings go to the captain and don't start a findings round yet.

Everything else below is still to build: review lanes of kind `review` on a PR, verdict routing, findings rounds, loop questions, skill evidence, stage gates and the merge recommendation.

## Goal

We want agent-kernel and software-factory-skills to work as one system. Every lane runs the pack's required skills for its kind. The kernel records that each one was invoked and, once a repo turns it on, gates on that evidence. The aim is principal-engineer quality without giving up velocity, and agent-kernel dogfoods it first.

The split comes from VISION.md. The pack owns how each stage is done and which skill does it. The kernel owns when a stage runs, the evidence that it ran, the gates and the measurements, all as rule code with no model call. Worker and reviewer text is data: the kernel reads only typed fields from it, never prose.

Anything marked pending is this doc's recommendation, not a decision. [Pending decisions](#pending-decisions) lists them for the user.

## Decisions

**D1. The kernel's own review is gone.** Only factory-reviewer skills review, and every review the kernel starts reports through the [verdict contract](#review-verdict-contract). On a PR, review repeats until a round comes back with 0 blocking and 0 should_fix. In the user's words: "It should always go through the review lanes and get reviewed thoroughly until no blockers or serious fixes that should be done before a merge recommendation from kernel". Report lanes the captain submits on a PR stay prose. Review with no reviewer plugin in the pin is refused, with advice to pin a pack or turn review off.

**D2. The pack owns which skill each stage runs,** through the `entry` triggers in its skill graph. The kernel keeps one table from its start contexts to trigger words (`clear_change`, `pr_review_comments`, `pr_ci_failure`, `pr_conflict`, `pr_review`). A review starts with the dev skill's default `done` move, and a dev run after review asked for changes takes the review skill's default `changes` move. The kernel owns when each context runs. At pin it refuses a trigger that starts no skill or more than one, a dev start skill with no default `done` move to a skill, and a `contract` version it doesn't support. A pack with no graph gets the built-in map. This replaced the `roles.*.entry` map (software-factory-skills PR 22), which the pack dropped.

**D3. implement chains simplify, then validate, inside the pack.** validate doesn't edit code, so it runs last and its verdict covers simplify's edits. The kernel doesn't run each stage as its own run. It gates on evidence that each required skill was invoked.

**D4. Missing evidence is recorded in shadow first,** then refused per repo through `require_stages`.

**D5. The PR loop is a repo knob of its own, `pr_review`,** separate from `review`. When it's on, each new head of a followed PR gets the pack's `review-pr`, and its blocking or should_fix findings go back to the dev worker as a fix round (a findings round) until a head comes back clean.

**D6. One global skills pin** for now (meta `skills_pin`).

**D7. The relay duplicates in `~/.copilot/skills` are the user's to remove.** Worker homes are already isolated from them.

**D8. The merge recommendation is a kernel rule,** never a model call.

**D9. The merge bar is the user's:** "agent-kernel should strictly rely on the review skills for merge recommendation". The latest `review-pr` run on the PR's current head needs skill evidence and a typed verdict with 0 blocking and 0 should_fix. Nits don't block. It also needs green required CI, no open question, steer or failed gate, and a fresh read of a mergeable PR. The kernel counts severities itself from `findings[].severity`. Each recommendation and its outcome are recorded and its accuracy measured, because "this can be used to incrementally improve the system to measure how many times the recommendations were wrong".

**D10. No outstanding changes request.** No reviewer's latest review on the PR may be `CHANGES_REQUESTED`, as today's green item already requires.

**D11. The pre-delivery reviewer switch shipped live,** with no shadow period. It's a user-approved exception to VISION.md's "shadow first", since one reviewer that gates every push replaced another.

**D12. The PR loop's questions don't park the lane.** Answering runs that question's own handler and leaves the lane where it is, unless the answer is `unfollow`. Today an answer reaches a kernel handler only on a parked lane, so this needs a route by the open question, not the lane's state.

**D13. The PR loop ships live on agent-kernel,** findings rounds and merge recommendation included. That's a second user-approved exception to "shadow first".

**D14. A PR unfollowed before any clean head gets an acknowledge-only question** saying no AI review has passed its code. The lane stays `done`.

**D15. agent-kernel turns the pre-delivery `review` off.** A pre-delivery review would be a third review of the same change, next to the PR loop and the captain's factory-reviewer report lane. So agent-kernel pushes after the kernel checks only.

**D16. simplify always runs,** and returns at once on a tiny diff. The gate stays a plain presence check.

## How a lane runs

| Stage | Skill (context) | Started by | Evidence | Gate |
|---|---|---|---|---|
| Clarify, plan | factory-captain `clarify`, `plan` | the captain, before `submit_task` | optional `plan` on `submit_task` (K16) | none, measured only |
| Implement | `implement` (`dev`) | the kernel, through the brief's `## Skill` section | `run_skills` row | `require_stages.dev` |
| Simplify | `simplify` | implement, on every diff (D16) | `run_skills` row | `require_stages.dev` |
| Validate | `validate` | implement, after simplify | `run_skills` row, plus `validation` on `complete` (K6) | `require_stages.dev` |
| Kernel checks | none | the kernel, after `complete` | the check run | a failing check sends the lane back |
| Pre-delivery review | `review` (`review`) | the kernel, after checks pass, when `review` is on | `run_skills` row, `review_verdicts` row | clean verdict on the checked head |
| PR review | `review-pr` (`review.pr`) | the kernel, on each new head of a followed PR | `run_skills` row, `review_verdicts` row | findings start a fix round, a clean verdict feeds the merge recommendation |
| Captain's PR review | `review-pr` (`report.pr`) | the captain | `run_skills` row | none, it stays a report lane |
| Fix round | `pr-fix` (`dev.follow`) | the kernel, on each follow round | `run_skills` rows | `require_stages.dev.follow` |

A repo that turns `require_stages` on gets D3's skills plus the fix round's entry skill:

```json
"require_stages": {"dev": ["implement", "simplify", "validate"], "dev.follow": ["pr-fix"]},
"stage_mode": "shadow"
```

**What evidence counts.** The gate asks whether each required skill ran in this attempt. Order isn't gated, only recorded. An attempt is the runs since the lane's start, its last delivered head, a review bounce, or the start of a follow, steer or findings round. The round boundary matters because a round that ends `no_change` delivers no head, and the next round on that head mustn't reuse its evidence. A retry after a failed check, a relaunch or a resume stays in the same attempt, so a lint-only retry that skips validate isn't refused.

**Where review runs.** With `pr_review` off, `review` on runs the pack's `review` before each push, for every delivery. With `pr_review` on, a `pr` lane gets the PR loop, and whether it also gets pre-delivery review is [P1](#pending-decisions) (moot on agent-kernel, D15).

**Harnesses.** Claude Code records evidence from `PostToolUse` with `tool_name: "Skill"`, which shows the skill was invoked, not that the stage finished. Copilot's `postToolUse` payload shape isn't known yet (K4), so Copilot runs record `unsupported`, are never refused and get no merge recommendation until K5.

## PR review lanes

The kernel's PR review becomes a review lane (`lane.KindReview`), since only review lanes get `approve` and `request_changes`. Its context is `review.pr` and its id is `<lane>-p<n>`, so it never collides with a pre-delivery `<lane>-r<round>`. It keeps its own state in `review_verdicts` rows and never touches the dev lane's pre-delivery fields.

- **When.** One at a time per lane, only while the dev lane is `following` and no round runs. A steer drops the running review and starts its round at once. Leaving `following` for any reason but a fix round stores the running review `stale`, and its findings aren't routed.
- **Deferred forge items.** While a PR review runs, a read that finds human comments, red CI or a conflict starts no round. It leaves them unseen and records only the kinds it deferred. When the review ends the kernel reads at once, and a `changes` verdict plus anything found becomes one round.
- **Findings rounds.** A verdict with blocking or should_fix findings adds the `findings` kind to the round, quoted to the worker. Each `changes` verdict is routed exactly once, so a restart or a second read can't start a second round from it. Findings alone post no PR reply.
- **Dead ends.** A findings round that ends `no_change` with `changes` still latest, a PR review that ends `failed`, or a second `invalid` in a row on one head leaves the loop with nothing to start. Each raises a question ([P15](#pending-decisions)), answered per D12. Open loop questions are withdrawn on every exit from `following`.
- **Rotation.** With `review_models` set, each PR review takes the next model. Under P14(a) a head is clean only when the last two distinct models' reviews of it are clean.
- **Budget.** Findings rounds count against `MaxFollowRounds` (P8).

## Review verdict contract

One contract covers pre-delivery and PR review lanes, sent through the terminal tools `approve` and `request_changes`, never prose.

| Field | Rule |
|---|---|
| verdict | the tool chosen, stored as `approve` or `changes`. `changes` if and only if a finding is `blocking` or `should_fix` |
| `reviewed_head` | 40-hex sha, required on both tools. It must equal the lane's `StartAt`, or the verdict is `invalid` |
| `findings[]` | `{severity, where, text}`, severity `blocking`, `should_fix` or `nit`. `approve` may carry nits only |
| `summary` | on both tools. Quoted to the user, never parsed |

Parsing is strict: one JSON object, duplicate and unknown keys refused, enums checked, the verdict checked against the severities, and text redacted and length-capped. The kernel counts severities itself and reads only the verdict, the counts and `reviewed_head`. `where`, `text` and `summary` reach the user and the dev lane quoted. `reviewed_head` is a consistency check that catches a reviewer looking at the wrong tree. A mismatch is `invalid` and gets one retry.

A `review_verdicts` row ends as `accepted`, `stale` (the kernel dropped it), `invalid` (malformed or wrong head) or `failed` (no verdict).

A cycle that starts with no reviewer plugin in the pin parks the dev lane with a question: `review again` (after pinning a pack with one), `deliver without review` (this head only) or `fail`. In the PR loop the same question is asked without leaving `following`, with `review again`, `skip review for this head` and `unfollow`.

## Skill-run evidence

`ak hook claude PostToolUse` already gets the payload. When `tool_name` is `Skill`, it takes the skill from `tool_input`, drops any skill that isn't from the lane's built plugin, and appends a line to `$AK_RUN_DIR/skills.jsonl` before relaying. The spool keeps evidence through a supervisor restart. The supervisor reads it into `run_skills` when it takes the run's `complete` and again when the run ends, keyed by (run, seq), so a reread changes nothing.

The usage harvest already writes `run_skills` rows from each ended run's transcript, with `source='transcript'`: each Skill call with `ok` from its result, and each review-core read, which no hook sees as a Skill call. The table keys rows by run, source and seq, so the spool's rows go in beside them.

The worker can write its run dir, so evidence is a process check, not a security boundary (Q4). `validate`'s outcome comes in the `validation` field on `complete`, measured and never gated.

## Merge recommendation

The kernel shows a rule-based recommendation on the `merge_ready` card. It never calls a model and never merges on it. It's given only when all of these hold on the PR's current head:

1. **Review.** The latest PR review run on that head is `accepted` with 0 blocking and 0 should_fix. A failed, running or verdict-less latest run gives none, even after a clean one.
2. **Skill evidence.** That run has `run_skills` evidence for `review-pr`. On a harness that can't record it, the card says so and gives none (P12).
3. **CI.** Green by today's rule: every required check known and passing, nothing failing.
4. **No outstanding changes request** (D10).
5. **Nothing open on the lane:** no open question, unfinished steer, failed check or refused stage gate. Added, pending P14: no follow round running or pending, deferred items included, and none at its budget.
6. **Fresh, mergeable read** within 15 minutes (P6) that saw that head.

Otherwise the card names each failed condition in the kernel's own words. This covers followed `pr` lanes with `pr_review` on. A followed lane never gets `merge_ready` today, and lifting that is P7. [dashboard.md](dashboard.md) draws the card, and which of the two docs owns the rule and its data is that doc's open question (g).

Every span in which a recommendation held on one head is recorded with an outcome: `sent_back`, `closed`, `superseded`, `withdrawn`, `merged`, or `reverted` and `fixed_after` when a revert or a fix PR follows within 14 days. Accuracy is right merges over right merges plus send-backs, closes, reverts and fixes after. Merges without a recommendation are counted apart. Two new tables hold it:

- `merge_recs`: one row per span, with the lane, PR, head, the `review_verdicts` row and forge read it rests on, when it started and ended, and its outcome. At most one span per lane is open.
- `pr_outcomes`: one row per PR the kernel delivered and reads, written when it merges or closes, recommended or not. It holds the head and merge commit, the matching `merge_recs` span (none if there wasn't one), and `reverted` or `fixed_after` when either shows up later.

## Measurement

`ak scorecard` gains grouping by repo and harness, the stage evidence rate, the review escape rate (a clean PR verdict later contradicted by a changes request, a review-thread round or a defect after merge), defects after merge, recommendation accuracy, merges without a recommendation, and rounds to a clean head. `ak mine` attributes failures from the stage records instead of matching skill names in text (P9).

## Pending decisions

Each has the recommended option first. The user decides.

- **P1. Pre-delivery review on `pr` lanes with the PR loop on.** (c) Skip it, open the PR as a draft and mark it ready on the first clean head (K17). (a) Skip it. (b) Keep both.
- **P2. `recommend_merge` without a PR review.** Decided (b) on 2026-12-26: unfollowed green PRs get the card with no recommendation and "PR green, no PR review on this head", on the dashboard and in chat, `show_lane` and bearings alike. (a) was to keep the green-CI recommendation, which conflicts with D9.
- **P4. Clean bar for pre-delivery.** (a) The same 0/0 bar with severities always on. (b) Keep "no blocking". Follows from P18.
- **P5. Gates beyond D3.** (b) Also require pr-fix to invoke validate and gate review lanes on their entry skill, in shadow first. (a) Only D3's skills and `pr-fix`.
- **P6. Windows and `fixes_pr`.** (a) Take the 15-minute fresh read, the 14-day window and `fixes_pr`. (b) Drop `fixes_pr`.
- **P7. `merge_ready` on followed lanes.** (a) A followed lane with a clean loop gets the card. (b) Show it only in `show_lane`.
- **P8. PR loop budget.** (a) `MaxFollowRounds`. (b) `review_rounds`. (c) Whichever runs out first.
- **P9. Enforcing and attribution.** Enforce after 20 straight Claude dev attempts with full evidence, applied by hand. Keep the kernel's AI marker on follow replies and drop the pack's no-marker rule for kernel lanes. PR reviews run on Claude Code until K5. Attribute failures by the first match: a missing stage, a failed first check (`validate`), a PR finding (`implement`), an escaped clean verdict (`review-pr`), a question or undone ruling (`plan` or `implement`).
- **P11. Pushing before any AI review on other repos.** (a) Accept it, with P1(c)'s draft. Already accepted for agent-kernel (D15).
- **P12. Copilot-reviewed PRs before K5.** (a) No recommendation, and the card says why. (b) Exempt `unsupported` evidence.
- **P14. The two added conditions** (two-model rotation, no round running or pending). (a) Confirm both.
- **P15. Dead ends.** A `no_change` findings round: re-review once on the next model, then ask. A `failed` PR review: retry once on the same model, then ask. A second `invalid`: retry once on the next model, then ask. Until decided, ask at once with `review again` (recommended), `wait for a new head` and `unfollow`.
- **P16. PR loop with following off.** (a) Refuse it with `no_follow` and on a lane with following off. (b) Fall back to pre-delivery review.
- **P18. Does D1 cover pre-delivery review?** (a) Yes, the user's words name no stage. Pre-delivery keeps `review`, since `review-pr` expects a PR.
- **Q3. Plan artifact.** (a) `plan` optional and measured now, (b) required per repo later if the scorecard shows it helps.
- **Q4. Evidence forgery.** (a) Accept hook evidence as a process check. A worker gains nothing by faking a stage it could run.

## What's left

Each item is one lane of about 1,000 changed lines or less, with the test that fails without it. F is pack work, K kernel work, C agent-kernel config.

- **F1** Merge pack PR 22 (roles with `entry`) with a `review.pr` context. **F2** implement ends with simplify then validate and passes validate's verdict as `validation`. **F3** review and review-pr finish through the contract, at thorough depth. **F4** cut v0.3.0. **F5** drop the pack's no-marker rule for replies the kernel posts.
- **K2** Read the graph's `entry` triggers at pin time and refuse a bad one (done). **K3** Claude evidence: the hook spool. It writes `source='hook'` rows into the existing `run_skills`, which the usage harvest already fills with `source='transcript'` rows, so it needs no SchemaGen bump. **K4** a report lane that dumps Copilot's `postToolUse` payloads. **K5** the Copilot evidence parser.
- **K6** Stage gates: `require_stages`, `stage_mode`, `stage_checks`, and `validation` on `complete`. **K7** `lanes.review_brief`. **K8** the full contract for pre-delivery: `reviewed_head`, nit-only approves, should_fix bounces, `review_verdicts`.
- **K9a** PR review lanes and their routing. **K9b** triggers, loop questions and D12's answer route. **K10** findings rounds and deferred items. **K11** the merge recommendation. **K12** outcomes and revert detection. **K13** scorecard measures. **K14** `ak mine` attribution. **K15** docs. **K16** `plan` and `fixes_pr` on submit. **K17** draft PRs under P1(c). **K18** drop the `kernel` brief path once no old cycle runs.
- **C1** pin v0.3.0. **C2** agent-kernel: `review` off, `pr_review` on, `require_stages` in shadow. **C3** enforce once P9's bar is met.
- Getting worktrees from treehouse's pool, the open phase of the old toolchain design, has no lane yet. `WorktreeProvider` (`internal/devlane/provider.go`) is the seam it would plug into.

Order: MCP inputs are strict, so the pack can't send a field until the kernel takes it. K3, K6 and K8 come before F2 and F3, since the pack's evals run a real `ak`. K6 and K8 come before C1. Then K9a, K9b, K10, K11, K12, with K13 and K14 last. Every lane that changes `schema.sql` bumps `store.SchemaGen` by one and adds its hash to `schemaHashes` in `internal/store/readonly_test.go`.
