# The skill pipeline

**Status:** Proposed
**Version:** 0.2 (2026-12-24). 0.1 and its review are in this PR's commits.
**Supersedes:** the parts of [toolchain-composition.md](toolchain-composition.md), [skills.md](../skills.md) and [checks-and-review.md](../checks-and-review.md) listed in [§11](#11-what-this-supersedes).

## 1. Goal

agent-kernel and software-factory-skills work as one system. Every lane on any repo goes through the pack's skills in a fixed order, the kernel records that each stage ran, and the kernel gates on that record. The aim is principal-engineer quality without giving up velocity. agent-kernel is the first repo to dogfood it.

The split of jobs follows from VISION.md:

- The pack owns **how** each stage is done and **which** skill does it.
- The kernel owns **when** a stage runs, the **evidence** that it ran, the **gates**, and the **measurements**. All of it is rule code with no model call (VISION.md:35, :82).
- Worker and reviewer text is data. The kernel reads only typed fields from it, never prose (VISION.md:45-47).

Items marked **pending** are the doc's recommendation, not a decision. [§12](#12-pending-decisions-and-open-questions) lists them for the user.

## 2. Why: what the audit found

The gap audit (report lane l5dcfdb, 2026-12-23) found:

- **No stage's skill is guaranteed.** The dev brief names only write-like-me (`internal/devlane/brief.go:109`). The follow brief (`internal/devlane/follow.go:381-417`) and the review brief (`brief.go:288-338`) name no skill. Skills load by lane kind (`internal/skills/skills.go:48-56`) and are picked up only from their descriptions. The pack's implement ends with "no next skill was invoked" (software-factory-skills `plugins/factory-worker/skills/implement/SKILL.md:96` at cf08285), so validate and simplify never run.
- **The kernel's review is the weakest gate.** It carries its own rubric (`brief.go:348-360`). Severities are set only by rotation or the judge config (`internal/supervisor/review.go:58`), and were off on all 194 agent-kernel review lanes. Across PRs #257 to #303 the audit classified 66 defects: about 14 caught by kernel review, about 42 by the owner's PR review, 3 by Greptile and 7 after merge. Kernel review approved heads in which the owner then found High or must-fix bugs (#294, #295, #274, #263, #291, #292).
- **Nothing records that a stage ran.** The PostToolUse hook fires on every tool (`internal/adapter/claude/claude.go:149-151`). `ak hook` reads the payload only for Claude's stop and login checks (`cmd/ak/main.go:2043-2045`), so for PostToolUse and every Copilot event it keeps only the event kind. `ak mine` attributes evidence by matching skill names in text (`internal/captain/mine.go:255-262`) and filed 42 of 43 lanes as `unattributed`.
- **Rules are written twice.** Fix-round triage is in `follow.go:400-406` and in pr-fix. The review rubric is in `brief.go:348-360` and in review-core. The pack's review defaults to light depth (`plugins/factory-reviewer/skills/review/SKILL.md:23-25`).
- **Defects by earliest stage that should have caught them:** implement about 32, validate about 17, clarify/plan about 12, simplify about 5.

## 3. Decisions

These are decided. Later lanes build to them.

- **D1. The kernel's own review is removed.** There is no kernel-written rubric. `reviewLook`, `reviewRequest` and their severity variants (`brief.go:348-360`) go, and so do the PR-text criteria in `reviewDescription` (`brief.go:340-346`). Review is done only by factory-reviewer skills.
  - PR delivery: the review loop runs on the PR. On every new head the kernel starts a PR review lane that runs `review-pr`. Its findings go back to the dev lane, and this repeats until a round comes back with 0 blocking and 0 should_fix.
  - `local` and `push` delivery: the pre-delivery review runs the pack's `review`, with the same structured verdict ([§5](#5-review-verdict-contract)).
  - Settings migration is in [§4.4](#44-review-settings-migration).
- **D2. The pack owns which skill each stage runs**, through `registry.json` `roles.*.entry` (software-factory-skills PR 22). The kernel owns when, validates the map at pin time, and keeps PR 308's built-in map as the fallback.
- **D3. implement chains validate, then simplify, inside the pack.** The kernel does not run each stage as its own run. It gates on recorded evidence that each required stage ran.
- **D4. Missing evidence is recorded in shadow first,** then refused per repo through `require_stages`.
- **D5. `pr_review` is `auto` for agent-kernel and `off` elsewhere.** It is a repo knob of its own, separate from `review`.
- **D6. One global skills pin** for now (meta `skills_pin`, `internal/skills/skills.go:33`).
- **D7.** The relay duplicates in the user's `~/.copilot/skills` (`implement`, `review`, `review-pr`, `validate`, `simplify`, `pr-fix`, `open-pr`, `deliver-pr`, plus the enabled `ship-it` and `prepare-pr`) are the user's to remove. This doc only notes them. Worker homes are already isolated from them (`docs/skills.md:70`, :93).
- **D8. Merge recommendation** is a kernel rule, never a model call ([§7](#7-merge-recommendation)).

## 4. Stage map

### 4.1 Stages

| Stage | Skill (role context) | Triggered by | Evidence recorded | Gate |
|---|---|---|---|---|
| Clarify, plan | factory-captain `clarify`, `plan` | the captain, in the user's chat, before `submit_task` | the optional `plan` field on `submit_task` (K16), stored on the lane | none. Measured only ([Q3](#q3-plan-artifact)) |
| Implement | `implement` (`dev`) | the kernel, at each dev run, through PR 308's `## Skill` section | `run_skills` row | `require_stages.dev` |
| Validate | `validate` | the pack: implement invokes it before returning | `run_skills` row, plus the `validation` field on `complete` | `require_stages.dev` |
| Simplify | `simplify` | the pack: implement invokes it after validate | `run_skills` row | `require_stages.dev` |
| Kernel checks | none | the kernel, after `complete` (unchanged) | the check run (unchanged) | a failing check returns the lane (unchanged) |
| Pre-delivery review (`local`, `push`, `no-mistakes`) | `review` (`review`) | the kernel, after checks pass, when `review` is on | `run_skills` row in the review lane, and a `review_verdicts` row | clean verdict on the checked head |
| PR review (`pr` lanes) | `review-pr` (`review.pr`, new) | the kernel, on delivery and on each new head of a followed PR, when `pr_review` is `auto` | `run_skills` row in the PR review lane, and a `review_verdicts` row | findings start a fix round. A clean verdict feeds the merge recommendation |
| Captain-submitted PR review | `review-pr` (`report.pr`) | the captain, as today (`plugins/agent-kernel/skills/agent-kernel/SKILL.md:25`) | `run_skills` row | none. It stays a report lane with prose findings |
| Fix round | `pr-fix` (`dev.follow`) | the kernel, on each follow round (unchanged trigger) | `run_skills` rows | `require_stages.dev.follow` |

Simplify runs after validate, so validate's verdict doesn't cover simplify's edits. Simplify must not change behavior, and the kernel checks run after `complete` on the final tree.

The default `require_stages` when a repo turns it on is D3's chain and the fix round's entry skill:

```json
"require_stages": {"dev": ["implement", "validate", "simplify"], "dev.follow": ["pr-fix"]},
"stage_mode": "shadow"
```

Adding `validate` to `dev.follow`, and gating the `review` and `review.pr` contexts, goes beyond D3 and is **pending** ([P5](#p5-stage-gates-beyond-d3)).

**What evidence counts.** A gate is checked per delivery attempt, not per run. An attempt is every run of the lane in one context since its last delivered head (or since the lane started). A retry after a failed check, a relaunch or a resume is a new `store.Run` (`internal/supervisor/runs.go:743-745`) whose brief carries the kernel's feedback (`brief.go:133-134`). Evidence from earlier runs of the same attempt counts for it, so a lint-only retry that doesn't run validate again is not refused. Order within the attempt is recorded (`run_skills.seq`) for measurement but not gated in v1.

### 4.2 PR review lanes

The automatic PR review is a **review lane** (`lane.KindReview`), not a report lane. Only review lanes get the `approve` and `request_changes` tools (`internal/worker/relay.go:83-84`) that `ParseReview` checks (`internal/worker/review.go:26-44`). It differs from a pre-delivery review lane in its role context, `review.pr`, whose entry is `review-pr`, and in carrying the PR number and its saved PR context the way report lanes do (`brief.go:81-94`). The pack adds the `review.pr` context to PR 22's list (P1). Report lanes on a PR keep `report.pr` and stay as they are.

Loop rules:

- **One PR review at a time per lane, and never during a fix round.** A PR review starts only when the dev lane is `following` and no round is running. Forge events that arrive while it runs (human comments, red CI) wait and join the next round together with the review's findings.
- **A new head mid-review.** The running PR review lane is dropped when a forge read shows a head other than its `StartAt`. If it still reports, the verdict is stored `stale` and its findings are not routed. A PR review starts on the new head when the lane is idle again.
- **Findings round.** A verdict with blocking or should_fix findings starts a follow round with `FollowRound` set to `findings`. The value must not contain `review`, because a no-thread round whose kind contains `review` posts the worker's summary as a PR reply (`internal/supervisor/forge.go:1167-1180`). A findings round posts nothing on the PR. The pack's findings reach the worker quoted, and the worker's summary stays in the kernel. When human threads join the same round, only their thread replies are posted, as today.
- **Budget.** Findings rounds count against the follow-round budget, `MaxFollowRounds` (`internal/devlane/checks.go:84-89`, used at `forge.go:1053`). Using `review_rounds` instead is **pending** ([P8](#p8-pr-loop-budget)).
- **Rotation.** With `review_models` set, each PR review takes the next model. A head is clean when the latest run on it is clean and, for a rotation of two or more models, the run before it on the same head by a different model was clean too. So after a clean verdict on a head, the kernel starts one more PR review of that head with the next distinct model. A single-model rotation, or no rotation, needs one clean run.

### 4.3 Harnesses

| | Claude Code | Copilot CLI |
|---|---|---|
| Entry call in the brief | `call the Skill tool with skill "factory-worker:implement"` (PR 308) | `call the skill tool with skill "implement"` (PR 308) |
| Skills loaded | `--plugin-dir <pack>/plugins/<plugin>` in an isolated `CLAUDE_CONFIG_DIR` (`docs/skills.md:93-103`) | `--plugin-dir` in an isolated `COPILOT_HOME` (`docs/skills.md:70-77`) |
| Evidence source | `PostToolUse` with `tool_name: "Skill"` and the skill in `tool_input` | `postToolUse` (`internal/adapter/copilot/copilot.go:132`, :142). Payload shape is a **spike** ([§6.2](#62-copilot-spike)) |
| Gate before the spike lands | shadow or enforce, per repo | shadow only. A Copilot run is never refused for missing evidence |
| Captain stage | factory-captain plugin in `~/.claude/settings.json` | factory-captain plugin, plus the user's relay duplicates (D7) |

Bare names are ambiguous on Copilot when two loaded plugins ship the same skill (software-factory-skills PR 22, tested on Copilot CLI 1.0.130-3). A worker loads one plugin dir, so worker lanes don't hit this. A captain session that loads factory-captain and factory-reviewer does.

### 4.4 Review settings migration

| Setting | Today | After |
|---|---|---|
| `review` (`ak submit -review`, `ak checks -review`, `ak lane-checks -review`: `cmd/ak/main.go:651`, :836, :894) | a fresh worker reviews before every push with the kernel rubric | Same knob and precedence, now the pack's `review` before delivery. On `pr` lanes of a repo with `pr_review: auto` it is skipped and the PR loop replaces it (**pending**, [P1](#p1-no-pre-delivery-review-on-pr-lanes)) |
| `pr_review` (new repo knob) | none | `auto` or `off`, default `off`. `auto` starts the PR review loop on `pr` lanes. Needs following on |
| Review with no reviewer plugin (unpinned, or a pin without `factory-reviewer`) | kernel rubric, user's own setup | **pending** ([P3](#p3-review-without-a-reviewer-pin)). Recommended: refuse with advice |
| `Severities` (`internal/store/records.go:88-90`, set at `review.go:58`) | off unless rotation or judge config | Recommended always on for new review lanes, **pending** ([P4](#p4-clean-bar-and-severities)). The column stays for old lanes |
| Clean rule | no blocking finding. `should_fix` and `nit` go to the worker as optional (`brief.go:135-142`, `docs/checks-and-review.md:50`) | PR loop: 0 blocking and 0 should_fix (D1). Pre-delivery on `local` and `push`: recommended the same, **pending** ([P4](#p4-clean-bar-and-severities)) |
| `review_models` rotation (`docs/checks-and-review.md:37-56`) | picks the reviewer per round. A clean head needs the last two distinct models clean | Unchanged for pre-delivery. The PR loop applies it as in [§4.2](#42-pr-review-lanes) |
| `review_rounds` | round budget per delivery, then a captain question | Unchanged for pre-delivery. The PR loop uses the follow budget (**pending**, [P8](#p8-pr-loop-budget)) |
| `review_harness`, `review_model`, `review_reasoning_effort` | reviewer selection | Unchanged, and they apply to PR review lanes |
| In-flight lanes | | A lane records which review brief it first launched with in a new `lanes.review_brief` column (K7, SchemaGen bump), as PR 308 records `lanes.skills_start`. No running lane changes behavior mid-cycle |

**no-mistakes delivery** (`internal/devlane/deliver.go:22-24`). The kernel never sees a PR for these lanes, so it treats them like `push`: with `review` on, the pack's `review` runs before the hand-off. The pipeline's own review runs after it, as today (`docs/checks-and-review.md:135`). A user who wants only one AI pass turns `review` off for that repo.

Migration steps for a user: `ak skills pin v0.3.0` (the first tag with roles and the verdict contract), then `ak checks -repo DIR -review on`, and `pr_review: auto` where wanted. `ak doctor` gets a line for each repo with review on and no reviewer plugin in the pin.

## 5. Review verdict contract

One contract for pre-delivery review lanes and PR review lanes.

**Emitted** through the brief's terminal tools, not prose. The kernel already has them: `approve` and `request_changes` with `[]store.Finding` (`internal/worker/mcp.go:50-60`, :170). The contract extends them:

| Field | Type | Rule |
|---|---|---|
| `verdict` | `approve` or `request_changes` (the tool chosen) | `request_changes` if and only if at least one finding is `blocking` or `should_fix` |
| `reviewed_head` | 40-hex sha | required. Must equal the lane's `StartAt` |
| `findings[]` | `{severity, where, text}` (`internal/store/records.go:132-136`) | `severity` in `blocking`, `should_fix`, `nit`. `approve` may carry nits only |
| `summary` | string | quoted to the user. Never parsed |

`review-pr`'s `report.md` and `drafts.md` content goes in `summary` or in files the brief allows. The kernel stores them as worker text and posts nothing: VISION.md:29 allows only the lane's own delivery and replies on its review threads.

**Parsed** strictly, extending `worker.ParseReview` (`internal/worker/review.go:13-46`): one JSON object, duplicate keys refused, unknown fields refused, enums checked, the verdict checked against the severities. Text fields are redacted and length-capped like other worker text.

**Untrusted.** The kernel derives the counts itself from `findings[].severity`. It reads only `verdict`, the three counts and `reviewed_head`, and only to decide. `where`, `text` and `summary` reach the user and the dev lane quoted, as `follow.go:390` does for PR text.

**Tied to a head.** The head bound to a verdict is the lane's `StartAt`, which the kernel checked out. `reviewed_head` is a consistency echo, not proof: it catches a reviewer that looked at the wrong tree, and a mismatch stores the verdict `stale`, changing nothing. A malformed verdict is `invalid` and gets the existing one retry (`internal/supervisor/review.go:162-167`). Each review lane writes one `review_verdicts` row, unique by `review_lane` and indexed by (`lane_id`, `head`) for the per-head lookups.

## 6. Skill-run evidence

### 6.1 Claude Code

`ak hook claude PostToolUse` already gets the payload on stdin (`cmd/ak/main.go:2031`). The change:

1. Parse it. When `tool_name` is `Skill`, take the skill from `tool_input`, split `plugin:name`, and drop anything that isn't a skill of the lane's pinned plugin.
2. Append one JSON line to `$AK_RUN_DIR/skills.jsonl` before relaying. Busy hooks try the relay only once (`cmd/ak/main.go:2054-2059`), so the spool keeps evidence through a supervisor restart.
3. The supervisor reads the spool into `run_skills` when it consumes the run's `complete`, and again when the run ends, keyed by (run, seq) so a reread is idempotent.

The payload fields are pinned by a fixture captured from the Claude Code version the kernel pins.

**Trust.** The worker can write its run dir and could run `ak hook` itself. Evidence is a process signal for gates and measurement, not a security boundary, the same as the other hooks ([Q4](#q4-evidence-forgery)).

### 6.2 Copilot spike

Not known: whether Copilot's `postToolUse` payload names the skill a skill-tool call loaded, and under which field. A report lane runs Copilot CLI with a one-skill pack, dumps the hook payloads, and records the fields and version in `docs/skills.md`. Until then Copilot runs record `evidence: unsupported`, count as unknown in the scorecard, and are never refused.

## 7. Merge recommendation

The kernel shows a rule-based recommendation on the `merge_ready` card. It never calls a model and never merges on it (VISION.md:15-18). It is given only when all of these hold on the PR's current head:

1. **Review.** The latest PR review run on that head, by start time, ended with an `accepted` verdict with 0 blocking and 0 should_fix, and its lane has `run_skills` evidence for `review-pr`. Nits don't block. If the latest run failed, is still running or has no verdict, there is no recommendation, even if an earlier run on the head was clean. With rotation, the run before it on the head must also be clean ([§4.2](#42-pr-review-lanes)).
2. **CI.** Green by the existing rule: every required check known and passing, pinned to its app where the rule pins one, and nothing failing (`internal/supervisor/forge.go:428-436`, :450-451, VISION.md:17).
3. **No changes request outstanding.** No reviewer's latest review on the PR is `CHANGES_REQUESTED` (`forge.go:440-449`, `forge.go:557-560`, `docs/checks-and-review.md:123`, VISION.md:17).
4. **Nothing open on the lane.** No open question. No steer, read or unread, whose round hasn't finished. No failed check, refused stage gate, or round at its budget.
5. **Fresh, mergeable read.** The last forge read is fresh (15 minutes by default, **pending** [P6](#p6-windows-and-fixes_pr)), saw that head, and says the PR merges cleanly.

Otherwise the card names what is missing, one line per failed condition, in the kernel's own words. The kernel reads only verdict fields, never review prose, so worker words never shape its advice (VISION.md:47, :82).

On repos with `pr_review: auto` this replaces the forge rule's `recommend_merge` (`forge.go:557-560`), which needs only conditions 2, 3 and a clean merge. What repos with `pr_review: off` get is **pending** ([P2](#p2-recommend_merge-without-pr-review)). A recommendation on a followed lane needs the rule "a followed lane never gets `merge_ready`" (`internal/dash/owes.go:37-38`, `docs/known-gaps.md:48`) to be lifted, also **pending** ([P7](#p7-merge_ready-on-followed-lanes)). docs/design/dashboard.md (PR 305) renders the card. This doc owns the data.

## 8. Data model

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
  context  TEXT NOT NULL,             -- dev | dev.follow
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
  status       TEXT NOT NULL,         -- accepted | stale | invalid | failed | running
  verdict      TEXT NOT NULL,         -- approve | request_changes | ''
  blocking     INTEGER NOT NULL,
  should_fix   INTEGER NOT NULL,
  nit          INTEGER NOT NULL,
  findings     TEXT NOT NULL,         -- JSON, quoted worker text
  skills       TEXT NOT NULL,         -- reviewer tag@sha or none
  harness      TEXT NOT NULL,
  model        TEXT NOT NULL,
  at           INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS review_verdicts_head ON review_verdicts (lane_id, head, started_at);

-- One row per span during which a recommendation held. It can lapse and
-- come back on the same head (a stale read, backoff, a rate-limit hold).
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
  rec_id      INTEGER NOT NULL,       -- merge_recs.id open on that head at the end, 0 if none
  after       TEXT NOT NULL DEFAULT '', -- '' | reverted | fixed_after
  after_ref   TEXT NOT NULL DEFAULT '',
  at          INTEGER NOT NULL,
  PRIMARY KEY (lane_id, pr));
```

`merge_recs.outcome`:

| Outcome | Rule |
|---|---|
| `open` | still holds |
| `merged` | the PR merged at this row's head while the row was open |
| `sent_back` | while open, a new head was pushed, a steer arrived or a changes request came in |
| `closed` | the PR closed unmerged while open |
| `withdrawn` | a condition lapsed with no user action (a stale or failed read, CI rerun pending). A later span on the same head is a new row |
| `reverted`, `fixed_after` | set on a `merged` row when its `pr_outcomes.after` is set |

`pr_outcomes.after`, within a window (14 days by default, **pending** [P6](#p6-windows-and-fixes_pr)):

- `reverted`: a commit on the base says `This reverts commit <merge_sha>`.
- `fixed_after`: a lane submitted with `fixes_pr: N` (new optional `submit_task` field set by the captain, **pending** [P6](#p6-windows-and-fixes_pr)) merged.

A merge at a head that had no open recommendation, including a merge at another head than the one recommended, is a `pr_outcomes` row with `rec_id = 0`. It is not in the accuracy ratio ([§9](#9-quality-measurement)).

Lane, pin and repo changes:

- `lanes.plan`, `lanes.fixes_pr` and `lanes.review_brief`.
- `skills_pin` meta gains `schema` and `roles` (`{"dev": "implement", "dev.follow": "pr-fix", "review": "review", "review.pr": "review-pr", "report.pr": "review-pr"}`), validated at pin time (K2).
- Repo config gains `pr_review`, `require_stages` and `stage_mode` (`shadow` by default, `enforce` per repo).

**SchemaGen.** It is 3 today (`internal/store/store.go:77`) and PR 308 takes it to 4. Each lane below that changes `schema.sql` or adds a column bumps it by one and adds the new hash to `schemaHashes` in `internal/store/readonly_test.go`, which fails until it does (`store.go:72-76`). Two such lanes must land in order, since they'd both claim the same number. New data goes in new tables where it can, since a table needs no column migration and an older read-only opener ignores it.

## 9. Quality measurement

`ak scorecard` today groups dev lanes by skills version only (`internal/store/scorecard.go:43-50`). Additions:

| Measure | Definition | Source |
|---|---|---|
| `-repo`, `-harness` | group by repo and by harness as well as version | `lanes` |
| Stage evidence rate | per stage and harness: attempts with evidence / attempts where the stage was required | `stage_checks`, `run_skills` |
| Review escape rate | see below | `review_verdicts`, forge reads, `pr_outcomes` |
| Defects after merge | merged PRs with `after` set, per merged PR. Split by `rec_id != 0` and `rec_id = 0` | `pr_outcomes` |
| Recommendation accuracy | `merged` rows with no `after` / rows that ended `merged`, `sent_back`, `closed`, `reverted` or `fixed_after`. `withdrawn` and `open` rows are out of both. Every miss is listed with its PR | `merge_recs` |
| Merges without a recommendation | count of `pr_outcomes` with `ended = merged` and `rec_id = 0`, with their defect rate. Shown next to accuracy, not inside it | `pr_outcomes` |
| Rounds to clean | PR review runs until the first clean head, per PR | `review_verdicts` |

**Review escape rate**, by rule with no classifier. A clean verdict is an `accepted` `review_verdicts` row with 0 blocking and 0 should_fix on head H. It **escaped** if any of these happened after it:

1. A forge read shows a `CHANGES_REQUESTED` review on the PR from anyone but the PR's author, whose commit is H.
2. A follow round started on H with at least one review thread.
3. The PR merged at H and its `pr_outcomes.after` is set.

Escape rate = escaped clean verdicts / clean verdicts. The JSON output carries raw counts, and ratios with nothing to divide by are `null`, as today (`docs/skills.md:48`).

**Stage attribution for `ak mine`** replaces the text regex (`internal/captain/mine.go:255-262`) with a rule table over `stage_checks`, `run_skills` and `review_verdicts`. The rules are **pending** ([P9](#p9-q6-q7-q8-and-mine-attribution)). Recommended, first match wins:

1. A required stage had no evidence in the attempt: that stage.
2. A failed first kernel check: `validate`.
3. A PR review finding on a lane whose attempt had full evidence: `implement`.
4. An escaped clean verdict: `review-pr`.
5. A question or an undone ruling: `plan` when the lane has no plan, else `implement`.

## 10. Implementation order

Each item is one lane, under about 1,000 changed lines, with the test that must fail without it. P is pack work, K is kernel work, C is agent-kernel config.

| # | Owner | Work | Test |
|---|---|---|---|
| P1 | pack | Merge PR 22 (roles with `entry`, `schema: 1`), rebased on pack #23, with a `review.pr` context whose entry is `review-pr` | skillcheck tests in PR 22, plus one for `review.pr` |
| P2 | pack | implement ends by invoking validate, then simplify, and passes validate's report as `complete`'s `validation` field. Drop "no next skill was invoked". pr-fix invoking validate only if [P5](#p5-stage-gates-beyond-d3) says so | eval task asserting the chain and the report on both harnesses |
| P3 | pack | review and review-pr in kernel review lanes: thorough depth, finish through `approve` or `request_changes` with `reviewed_head` and severities. review-core gains the PR-text-vs-code role that leaves the kernel with D1 | reviewer eval with a golden diff and expected severities |
| P4 | pack | Cut v0.3.0 after a fresh eval run | release tool's checks |
| K1 | kernel | Land PR 308 (entry skill per role, `lanes.skills_start`, SchemaGen 4) | tests listed in PR 308 |
| K2 | kernel | Read `roles.*.entry` at pin time. Refuse an unknown `schema`, an entry naming a missing or non-invocable skill, or an unknown context. Record roles in the pin. PR 308's map is the fallback for a legacy pack | fake packs: valid roles, missing skill, schema 2, legacy pack |
| K3 | kernel | Claude evidence: parse `PostToolUse`, spool, `run_skills`, show in `ak show` and `show_lane`. SchemaGen bump | captured payload fixture, spool reread after restart, non-Skill tools ignored |
| K4 | kernel (report lane) | Copilot payload spike ([§6.2](#62-copilot-spike)) | none, it's a report |
| K5 | kernel | Copilot evidence parser, from K4's fixture | fixture test |
| K6 | kernel | `require_stages`, `stage_mode` and `stage_checks`, counted per attempt. Shadow records. Enforce returns the lane like a failed check, inside the same retry budget. SchemaGen bump | evidence in run 1 and a check-failed retry with none passes, an attempt with no validate is refused in enforce and only recorded in shadow, a Copilot run is never refused before K5 |
| K7 | kernel | `lanes.review_brief` column, recorded at a review lane's first launch, so in-flight lanes keep their brief. SchemaGen bump | a relaunch after the brief kind changes keeps the old brief |
| K8 | kernel | D1 for pre-delivery: drop the kernel rubric from `reviewBrief`, `reviewed_head` on the review tools, `review_verdicts` with the accepted, stale, invalid and failed paths, backfill from `ReviewCycle.History` (`review.go:169-180`), doctor line. SchemaGen bump | review brief has no rubric text, strict-parse table, head mismatch stored stale, findings quoted on show |
| K9 | kernel | PR review lanes: `KindReview` with context `review.pr`, PR number and PR context, started on delivery and on each new head when `pr_review` is `auto` and the lane is idle. Dropped on a new head. `pr_review` repo knob | fake forge with two pushes starts one review per head, none for an unchanged head, none during a round, a review whose head moved is dropped and its verdict stored stale |
| K10 | kernel | Findings rounds: `FollowRound = "findings"`, findings quoted in the brief, no PR reply, follow budget, rotation's second clean run on a head | a findings round with no threads creates no `reply` effect, a clean round starts no fix round, the budget parks the lane, a two-model rotation starts a second review on a clean head |
| K11 | kernel | Merge recommendation rule, `merge_recs`, the card's missing-condition lines, replace `forge.go:557-560` on `pr_review: auto` repos. SchemaGen bump | table test with one case per condition, including a `CHANGES_REQUESTED` review with green CI and a clean verdict (no recommendation), a later failed review run after a clean one (no recommendation), a stale read, and review prose that says "merge it" (no effect) |
| K12 | kernel | `pr_outcomes`, rec outcomes including `withdrawn`, `after` detection. SchemaGen bump | store fixtures for each outcome, a lapse and return on one head gives two rows |
| K13 | kernel | Scorecard additions from [§9](#9-quality-measurement) | store fixtures per measure, `null` ratios, a no-rec merge outside accuracy |
| K14 | kernel | `ak mine` stage attribution | fixture lanes hit each rule, regex path removed |
| K15 | kernel | Docs: rewrite the review sections of `docs/skills.md` and `docs/checks-and-review.md`, mark the superseded parts of toolchain-composition | docs review |
| K16 | kernel | `plan` on `submit_task` and `ak submit -plan FILE`, stored in `lanes.plan`, quoted in the dev and review briefs. SchemaGen bump | a submitted plan reaches both briefs quoted, an oversized plan is refused |
| C1 | config | `ak skills pin v0.3.0` after P4. Update the captain's factory-captain to the same commit | `ak skills show`, `ak show` on the next lane |
| C2 | config | agent-kernel: `review` on, `pr_review: auto`, add `gofmt -l` and the testskips run so the checks match `.github/workflows/ci.yml:21-30`, `require_stages` in shadow | the next lane's `ak show` lists them |
| C3 | config | agent-kernel: `stage_mode: enforce` when [P9](#p9-q6-q7-q8-and-mine-attribution)'s bar is met | scorecard evidence rate |

Order: P1, K1, K2 and K3 first, since later items read roles or evidence. K6 needs K3. K8 needs K7. K9 to K11 need K8 and P3. C1 needs P2 to P4.

## 11. What this supersedes

- `docs/design/toolchain-composition.md`:
  - R7 (:51) "A lane gets at most one automatic AI review" becomes one pack review per head, or one per distinct rotation model on a head where rotation needs two.
  - The job table: AI review (:32) is the pack's review or review-pr, never a kernel rubric. Other people's PRs (:34) and requirements and plan (:35) move to factory-reviewer `review-pr` and factory-captain `clarify` and `plan`, not `oss-pr-review` or relay. TDD, cleanup and evidence (:38) are factory-worker, chained per D3.
  - :71 and :75 (relay `clarify`, `plan`, `oss-pr-review`, write-like-me disabled) are replaced by the pack's captain and reviewer plugins.
  - §5 review precedence (:121) keeps its order, but the review it picks is the pack's.
- `docs/skills.md`:
  - :3, the kind-to-plugin rule, gives way to role entries (D2).
  - :43, "a review that asks for changes with no severities counts as one", no longer applies to new lanes.
  - :60, mine's text matching, gives way to stage attribution.
- `docs/checks-and-review.md`:
  - :23 and :50, the kernel reviewer's own criteria and "only blocking findings require a worker fix".
  - :58, "Every kernel push uses this gate, including steers and PR-comment fix rounds". On `pr_review: auto` repos (if [P1](#p1-no-pre-delivery-review-on-pr-lanes) goes as recommended), a `pr` lane's first push and every fix-round push go out after the kernel checks only. **The safeguard is relaxed:** unreviewed code is on the PR until the PR review comes back, and only the merge recommendation, which needs a clean review on that head, stands behind it.
  - The `ci_green` to `recommend_merge` bullet (:123) on `pr_review: auto` repos.
- `plugins/agent-kernel/skills/agent-kernel/SKILL.md:15` tells the captain to submit reviews instead of using `code-review`. That still holds. The automatic PR review is a separate review lane, not one of those report lanes.

## 12. Pending decisions and open questions

### Pending decisions

Each is the doc's recommendation. The user decides.

#### P1. No pre-delivery review on pr lanes

- (a) On `pr_review: auto` repos, `pr` lanes skip pre-delivery review, and the PR loop is their only review.
- (b) Keep both: the pack's `review` before each push and `review-pr` on the PR.
- (c) As (a), but the kernel opens the PR as a draft and marks it ready after the first clean head.

**Recommend (c).** It keeps D1's single review loop and the velocity, and the draft state tells human reviewers the code hasn't been reviewed yet. (b) runs two AI passes per head.

#### P2. recommend_merge without PR review

- (a) Repos with `pr_review: off` keep today's green-CI `recommend_merge` (`forge.go:557-560`).
- (b) They keep the `merge_ready` card but get no recommendation, and the card says "no pack review on this head".

**Recommend (b),** so "recommended" always means the full bar.

#### P3. Review without a reviewer pin

- (a) Refuse `review: on` and `pr_review: auto` with no reviewer plugin, with advice to pin or turn review off.
- (b) Run a reviewer with only the reporting contract and no rubric.

**Recommend (a).** (b) is a review with no bar, which hides a missing safeguard (VISION.md:82).

#### P4. Clean bar and severities

- (a) Pre-delivery review on `local` and `push` uses D1's 0/0 bar, and severities are always on.
- (b) Pre-delivery keeps "no blocking" and severities stay as today.

**Recommend (a).** One bar for every review, and the bar needs severities.

#### P5. Stage gates beyond D3

- (a) Gate only D3's chain and `pr-fix` on fix rounds.
- (b) Also require pr-fix to invoke validate, and gate `review` and `review.pr` lanes on their entry skill.

**Recommend (b) in shadow** first, enforced only after its evidence rate is known. The merge recommendation already needs `review-pr` evidence.

#### P6. Windows and fixes_pr

The 15-minute fresh-read bound (the dashboard's, PR 305), the 14-day post-merge window, and the `fixes_pr` field.

- (a) Take all three as written.
- (b) Drop `fixes_pr` and rely on revert detection alone.

**Recommend (a).** Without `fixes_pr`, a fix PR like #303 never counts against the PR it fixed.

#### P7. merge_ready on followed lanes

- (a) Lift the rule so a followed lane with a clean loop gets `merge_ready` and the recommendation.
- (b) Keep it, and show the recommendation only in `show_lane`.

**Recommend (a).** Under D1 every reviewed `pr` lane is followed, so (b) means agent-kernel never sees a card.

#### P8. PR loop budget

- (a) Findings rounds count against the follow budget (`MaxFollowRounds`).
- (b) They count against `review_rounds`.
- (c) Both, whichever runs out first.

**Recommend (a).** A findings round is a fix round, and one budget is easier to reason about.

#### P9. Q6, Q7, Q8 and mine attribution

The rule table in [§9](#9-quality-measurement) and the three questions below.

- **Q6. When to enforce.** (a) After 20 consecutive Claude dev attempts with full evidence. (b) After two weeks of shadow. (c) Only by hand. **Recommend (a)**, applied by hand through C3.
- **Q7. AI marker on follow replies.** The kernel marks them as an automated agent's (`follow.go:410`). The pack's VISION says no marker, worker replies included. (a) Keep the kernel's marker and drop the pack rule for kernel lanes. (b) Drop the marker. **Recommend (a).** The kernel posts under the user's account, and reviewers should know an agent wrote it.
- **Q8. PR review harness before the Copilot spike.** (a) PR review lanes default to Claude Code until K5 lands. (b) Use the repo's reviewer harness and accept shadow-only evidence on Copilot. **Recommend (a)** for agent-kernel, where 20 of 22 report lanes already ran on Claude. Elsewhere, (b).
- **Attribution rules.** **Recommend** the five rules as written, revisited after the first `ak mine` run with them.

### Open questions

#### Q2. Simplify always or above a size

- (a) Always, and simplify returns at once on a tiny diff.
- (b) Only above a changed-line threshold set by the pack.

**Recommend (a).** The gate stays a plain presence check, and a no-op simplify costs one skill load.

#### Q3. Plan artifact

- (a) `plan` is optional on `submit_task` and only measured.
- (b) Add `plan` to `require_stages` for repos that want it.

**Recommend (a)** now, then (b) if the scorecard ties spec drift to lanes without a plan.

#### Q4. Evidence forgery

- (a) Accept hook evidence as a process signal.
- (b) Cross-check it against the session transcript at run end.

**Recommend (a).** A worker gains nothing by faking a stage it could run, and the sandbox work is the real boundary. Revisit if the evidence rate and escape rate disagree.
