# The skill pipeline

**Status:** Proposed
**Version:** 0.1 (2026-12-24)
**Supersedes:** the parts of [toolchain-composition.md](toolchain-composition.md) and [skills.md](../skills.md) listed in [§11](#11-what-this-supersedes).

## 1. Goal

agent-kernel and software-factory-skills work as one system. Every lane on any repo goes through the pack's skills in a fixed order, the kernel records that each stage ran, and the kernel gates on that record. The aim is principal-engineer quality without giving up velocity. agent-kernel is the first repo to dogfood it.

The split of jobs follows from VISION.md:

- The pack owns **how** each stage is done and **which** skill does it.
- The kernel owns **when** a stage runs, the **evidence** that it ran, the **gates**, and the **measurements**. All of it is rule code with no model call (VISION.md:35, :82).
- Worker and reviewer text is data. The kernel reads only typed fields from it, never prose (VISION.md:45-47).

## 2. Why: what the audit found

The gap audit (report lane l5dcfdb, 2026-12-23) found:

- **No stage's skill is guaranteed.** The dev brief names only write-like-me (`internal/devlane/brief.go:109`). The follow brief (`internal/devlane/follow.go:381-417`) and the review brief (`brief.go:288-338`) name no skill. Skills load by lane kind (`internal/skills/skills.go:48-56`) and are picked up only from their descriptions. The pack's implement ends with "no next skill was invoked" (software-factory-skills `plugins/factory-worker/skills/implement/SKILL.md:96` at cf08285), so validate and simplify never run.
- **The kernel's review is the weakest gate.** It carries its own rubric (`brief.go:348-360`). Severities are set only by rotation or the judge config (`internal/supervisor/review.go:58`), and were off on all 194 agent-kernel review lanes. Across PRs #257 to #303 the audit classified 66 defects: about 14 caught by kernel review, about 42 by the owner's PR review, 3 by Greptile and 7 after merge. Kernel review approved heads in which the owner then found High or must-fix bugs (#294, #295, #274, #263, #291, #292).
- **Nothing records that a stage ran.** The PostToolUse hook fires on every tool (`internal/adapter/claude/claude.go:149-151`), but `ak hook` keeps only the event kind and drops the payload (`cmd/ak/main.go:2028-2061`). `ak mine` attributes evidence by matching skill names in text (`internal/captain/mine.go:255-262`) and filed 42 of 43 lanes as `unattributed`.
- **Rules are written twice.** Fix-round triage is in `follow.go:400-406` and in pr-fix. The review rubric is in `brief.go:348-360` and in review-core. The pack's review defaults to light depth (`plugins/factory-reviewer/skills/review/SKILL.md:23-25`).
- **Defects by earliest stage that should have caught them:** implement about 32, validate about 17, clarify/plan about 12, simplify about 5.

## 3. Decisions

These are decided. Later lanes build to them.

- **D1. The kernel's own review is removed.** There is no kernel-written rubric. `reviewLook`, `reviewRequest` and their severity variants (`brief.go:348-360`) go, and so do the PR-text criteria in `reviewDescription` (`brief.go:340-346`). Review is done only by factory-reviewer skills.
  - PR delivery: the review loop runs on the PR. On every new head the kernel starts a report lane that runs `review-pr`. Its findings go back to the dev lane as a follow round, and this repeats until a round has 0 blocking and 0 should_fix.
  - `local` and `push` delivery: the pre-delivery review lane runs the pack's `review`, with the same structured verdict ([§5](#5-review-verdict-contract)) and the same clean rule.
  - Settings migration is in [§4.3](#43-review-settings-migration).
- **D2. The pack owns which skill each stage runs**, through `registry.json` `roles.*.entry` (software-factory-skills PR 22). The kernel owns when, validates the map at pin time, and keeps PR 308's built-in map as the fallback.
- **D3. implement chains validate, then simplify, inside the pack.** The kernel does not run each stage as its own run. It gates on recorded evidence that each required stage ran.
- **D4. Missing evidence is recorded in shadow first,** then refused per repo through `require_stages`.
- **D5. The automatic PR review is on for agent-kernel** and off by default elsewhere.
- **D6. One global skills pin** for now (meta `skills_pin`, `internal/skills/skills.go:33`).
- **D7.** The relay duplicates in the user's `~/.copilot/skills` (`implement`, `review`, `review-pr`, `validate`, `simplify`, `pr-fix`, `open-pr`, `deliver-pr`, plus the enabled `ship-it` and `prepare-pr`) are the user's to remove. This doc only notes them. Worker homes are already isolated from them (`docs/skills.md:70`, :93).
- **D8. Merge recommendation** is a kernel rule, never a model call ([§7](#7-merge-recommendation)).

## 4. Stage map

### 4.1 Stages

| Stage | Skill (role entry) | Triggered by | Evidence recorded | Gate |
|---|---|---|---|---|
| Clarify, plan | factory-captain `clarify`, `plan` | the captain, in the user's chat, before `submit_task` | the `plan` field on `submit_task` (new, optional), stored on the lane as a hash and text | none in v1. Recorded as `plan: absent` for the scorecard ([Q3](#q3-plan-artifact)) |
| Implement | `implement` (entry `dev`) | the kernel, at each dev run, through PR 308's `## Skill` section | `run_skills` row for `implement` | `require_stages.dev` |
| Validate | `validate` | the pack: implement invokes it before returning | `run_skills` row for `validate`, plus the `validation` field on `complete` | `require_stages.dev` |
| Simplify | `simplify` | the pack: implement invokes it after validate | `run_skills` row for `simplify` | `require_stages.dev` |
| Kernel checks | none | the kernel, after `complete` (unchanged) | the check run (unchanged) | failing check returns the lane (unchanged) |
| Pre-delivery review (`local`, `push`) | `review` (entry `review`) | the kernel, after checks pass, when review is on | `run_skills` row in the review lane, and a `review_verdicts` row | clean verdict on the checked head |
| PR review (`pr`) | `review-pr` (entry `report.pr`) | the kernel, on delivery and on each new head of a followed PR, when review is on | `run_skills` row in the review lane, and a `review_verdicts` row | findings start a follow round. Clean verdict feeds the merge recommendation |
| Follow-round fix | `pr-fix` (entry `dev.follow`) | the kernel, on each follow round (unchanged trigger) | `run_skills` rows for `pr-fix` and `validate` | `require_stages.dev.follow` |

Simplify runs after validate, so validate's verdict doesn't cover simplify's edits. Simplify must not change behavior, and the kernel checks run after `complete` on the final tree, which covers it.

The default `require_stages` when a repo turns it on:

```json
"require_stages": {"dev": ["implement", "validate", "simplify"], "dev.follow": ["pr-fix", "validate"],
                   "review": ["review"], "report.pr": ["review-pr"]},
"stage_mode": "shadow"
```

### 4.2 Harnesses

| | Claude Code | Copilot CLI |
|---|---|---|
| Entry call in the brief | `call the Skill tool with skill "factory-worker:implement"` (PR 308) | `call the skill tool with skill "implement"` (PR 308) |
| Skills loaded | `--plugin-dir <pack>/plugins/<plugin>` in an isolated `CLAUDE_CONFIG_DIR` (`docs/skills.md:93-103`) | `--plugin-dir` in an isolated `COPILOT_HOME` (`docs/skills.md:70-77`) |
| Evidence source | `PostToolUse` with `tool_name: "Skill"` and the skill in `tool_input` | `postToolUse` (`internal/adapter/copilot/copilot.go:132`, :142). Payload shape is a **spike** ([§6.2](#62-copilot-spike)) |
| Gate before spike lands | shadow or enforce, per repo | shadow only. A Copilot run is never refused for missing evidence |
| Captain stage | factory-captain plugin in `~/.claude/settings.json` | factory-captain plugin, plus the user's relay duplicates (D7) |

Bare names are ambiguous on Copilot when two loaded plugins ship the same skill (software-factory-skills PR 22, tested on Copilot CLI 1.0.130-3). A worker loads one plugin dir, so worker lanes don't hit this. A captain session that loads factory-captain and factory-reviewer does.

### 4.3 Review settings migration

| Setting | Today | After |
|---|---|---|
| `review` (`ak checks -review`, `ak lane-checks -review`, `ak submit -review`, `cmd/ak/main.go:651`, :836, :894) | a fresh worker reviews with the kernel rubric | Same knob, same precedence. On a `pr` lane it turns on the PR review loop. On `local` and `push` lanes it runs the pack's `review` before delivery |
| Review with no reviewer plugin (unpinned, or a pin without `factory-reviewer`) | kernel rubric, user's own setup | Refused at `submit_task`, `repo_checks` and launch with "review needs a skills pin with factory-reviewer: run ak skills pin TAG or turn review off" ([Q5](#q5-review-without-a-pin)) |
| `Severities` (`internal/store/records.go:88-90`, set at `review.go:58`) | off unless rotation or judge config | Always on for new review lanes. The column stays for old lanes. `judgeConfig(l).Severities()` stops mattering |
| Clean rule | no blocking finding. `should_fix` and `nit` go to the worker as optional (`brief.go:135-142`, `docs/checks-and-review.md:50`) | 0 blocking and 0 should_fix. Both go back as required fixes. Nits stay optional data |
| `review_models` rotation (`docs/checks-and-review.md:37-56`) | picks the reviewer per round. A clean head needs the last two distinct models clean | Unchanged. It picks who runs the pack's skill, and applies to PR review lanes too. The clean rule above replaces "nothing blocking" |
| `review_rounds` | round budget per delivery, then a captain question | Also budgets PR review rounds per PR. At the cap the lane parks with the same question |
| `review_harness`, `review_model`, `review_reasoning_effort` | reviewer selection | Unchanged, and they apply to PR review lanes |
| In-flight lanes | | A lane keeps the brief kind it first launched with, recorded like PR 308's `lanes.skills_start`. No running lane changes behavior mid-cycle |

Migration steps for a user: `ak skills pin v0.3.0` (the first tag with roles and the verdict contract), then `ak checks -repo DIR -review on` where wanted. `ak doctor` gets a `review` line for each repo with review on and no reviewer plugin in the pin, naming both fixes.

## 5. Review verdict contract

One contract for `review` lanes and `review-pr` report lanes.

**Emitted** through the brief's terminal tools, not prose. The kernel already has them: `approve` and `request_changes` with `[]store.Finding` (`internal/worker/mcp.go:50-60`, :170). The contract extends them:

| Field | Type | Rule |
|---|---|---|
| `verdict` | `approve` or `request_changes` (the tool chosen) | `request_changes` if and only if at least one finding is `blocking` or `should_fix` |
| `reviewed_head` | 40-hex sha | required. Must equal the lane's `StartAt`, the head the kernel checked out |
| `findings[]` | `{severity, where, text}` (`internal/store/records.go:132-136`) | `severity` in `blocking`, `should_fix`, `nit`. `approve` may carry nits only |
| `summary` | string | quoted to the user. Never parsed |

`review-pr`'s `report.md` and `drafts.md` content goes in `summary` or in files the brief allows. The kernel stores them as worker text. It posts nothing on the PR: VISION.md:29 allows only the lane's own delivery and replies on its review threads.

**Parsed** strictly, extending `worker.ParseReview` (`internal/worker/review.go:13-46`): one JSON object, duplicate keys refused, unknown fields refused, enums checked, the verdict checked against the severities. Text fields are redacted and length-capped like other worker text.

**Untrusted.** The kernel derives the counts itself from `findings[].severity`. It reads only `verdict`, the three counts and `reviewed_head` to decide anything. `where`, `text` and `summary` reach the user and the dev lane quoted, as `follow.go:390` already does for PR text.

**Tied to a head.** The row is keyed by (dev lane, head). A verdict whose `reviewed_head` differs from `StartAt` is stored `stale` and changes nothing. A malformed verdict is `invalid` and gets the existing one retry (`internal/supervisor/review.go:162-167`). A new head on the PR makes every older verdict irrelevant to the merge recommendation.

## 6. Skill-run evidence

### 6.1 Claude Code

`ak hook claude PostToolUse` already gets the payload on stdin (`cmd/ak/main.go:2031`). The change:

1. Parse it. When `tool_name` is `Skill`, take the skill from `tool_input`, split `plugin:name`, and drop anything that isn't a known skill of the lane's pinned plugin.
2. Append one JSON line to `$AK_RUN_DIR/skills.jsonl` before relaying. Busy hooks try the relay only once (`cmd/ak/main.go:2054-2059`), so the spool keeps evidence through a supervisor restart.
3. The supervisor reads the spool into `run_skills` when it consumes the run's `complete`, and again when the run ends, keyed by (run, seq) so a reread is idempotent.

The exact payload fields are pinned by a fixture captured from the Claude Code version the kernel pins.

**Trust.** The worker can write its run dir and could run `ak hook` itself. Evidence is a process signal for gates and measurement, not a security boundary, the same as the other hooks. [Q4](#q4-evidence-forgery) asks whether to cross-check it against the session transcript.

### 6.2 Copilot spike

Not known: whether Copilot's `postToolUse` payload names the skill a skill-tool call loaded, and under which field. A report lane runs Copilot CLI with a one-skill pack, dumps the hook payloads, and records the fields and version in `docs/skills.md`. Until then Copilot runs record `evidence: unsupported`, count as "unknown" in the scorecard, and are never refused.

## 7. Merge recommendation

The kernel shows a rule-based recommendation on the `merge_ready` card. It never calls a model and never merges on it (VISION.md:15-18). It is given only when all of these hold:

1. The latest `review-pr` verdict on the PR's current head is `accepted`, has `run_skills` evidence for `review-pr` in that lane, and has 0 blocking and 0 should_fix. Nits don't block.
2. Every required check is green on that head.
3. The lane has no open question, unread steer, failed check or refused stage gate.
4. The forge read is at most 15 minutes old, saw that head, and says the PR merges cleanly.

Otherwise the card names what is missing, one line per failed condition, in the kernel's own words. The kernel reads only verdict fields, never review prose, so worker words never shape its advice (VISION.md:47, :82).

This replaces the forge rule's `recommend_merge` reason (`internal/supervisor/forge.go:556-559`), which needs only green CI, a clean merge and no changes request. It also lifts the rule that a followed lane never gets `merge_ready` (`internal/dash/owes.go:37-38`, `docs/known-gaps.md:48`): a followed lane gets the card once its review loop is clean. docs/design/dashboard.md (PR 305) renders the card. This doc owns the data.

Each recommendation is recorded when it turns on and closed when it turns off, with the outcome ([§8](#8-data-model)). Accuracy and its misses show in the scorecard ([§9](#9-quality-measurement)).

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
  run_id   INTEGER NOT NULL,
  context  TEXT NOT NULL,             -- dev | dev.follow | review | report.pr
  head     TEXT NOT NULL,
  missing  TEXT NOT NULL,             -- JSON array of stages, [] when complete
  mode     TEXT NOT NULL,             -- shadow | enforce | unsupported
  refused  INTEGER NOT NULL,          -- 1 when enforce returned the lane
  at       INTEGER NOT NULL,
  PRIMARY KEY (lane_id, run_id));

CREATE TABLE IF NOT EXISTS review_verdicts (
  id           INTEGER PRIMARY KEY,
  lane_id      TEXT NOT NULL,         -- the dev lane reviewed
  review_lane  TEXT NOT NULL UNIQUE,
  kind         TEXT NOT NULL,         -- pre_delivery | pr
  pr           INTEGER NOT NULL,      -- 0 for pre_delivery
  head         TEXT NOT NULL,
  verdict      TEXT NOT NULL,         -- approve | request_changes
  blocking     INTEGER NOT NULL,
  should_fix   INTEGER NOT NULL,
  nit          INTEGER NOT NULL,
  findings     TEXT NOT NULL,         -- JSON, quoted worker text
  status       TEXT NOT NULL,         -- accepted | stale | invalid
  skills       TEXT NOT NULL,         -- reviewer tag@sha or none
  harness      TEXT NOT NULL,
  model        TEXT NOT NULL,
  at           INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS review_verdicts_head ON review_verdicts (lane_id, head);

CREATE TABLE IF NOT EXISTS merge_recs (
  id          INTEGER PRIMARY KEY,
  lane_id     TEXT NOT NULL,
  pr          INTEGER NOT NULL,
  head        TEXT NOT NULL,
  verdict_id  INTEGER NOT NULL,       -- review_verdicts.id it rests on
  forge_read  INTEGER NOT NULL,       -- the read's time
  given_at    INTEGER NOT NULL,
  ended_at    INTEGER NOT NULL DEFAULT 0,
  outcome     TEXT NOT NULL DEFAULT 'pending',
  outcome_ref TEXT NOT NULL DEFAULT '',
  outcome_at  INTEGER NOT NULL DEFAULT 0,
  UNIQUE (lane_id, head));
```

`merge_recs.outcome` values, set by the forge poller and by git:

| Outcome | Rule |
|---|---|
| `merged` | PR merged at the recommended head |
| `merged_other_head` | merged at another head |
| `sent_back` | a new head, steer or follow round arrived after the recommendation |
| `closed` | closed unmerged |
| `reverted` | within 14 days, a commit on the base says `This reverts commit <merge sha>` |
| `fixed_after` | within 14 days, a lane submitted with `fixes_pr: N` (new optional `submit_task` field, set by the captain) merged |

`reverted` and `fixed_after` overwrite `merged`. The kernel also records merges that had no recommendation as a `merge_recs` row with `given_at = 0`, so misses run both ways.

Lane and pin changes:

- `lanes.plan` and `lanes.fixes_pr`, both optional.
- `skills_pin` meta gains `schema` and `roles` (`{"dev": "implement", "dev.follow": "pr-fix", "review": "review", "report.pr": "review-pr"}`), validated at pin time ([§10](#10-implementation-order), K2).
- Repo config gains `require_stages` and `stage_mode` (`shadow` by default, `enforce` per repo).

**SchemaGen.** It is 3 today (`internal/store/store.go:77`) and PR 308 takes it to 4. Each lane below that changes `schema.sql` or adds a column bumps it by one and adds the new hash to `schemaHashes` in `internal/store/readonly_test.go`, which fails until it does (`store.go:72-76`). Two such lanes must land in order, since they'd both claim the same number. New data goes in new tables where it can, since a table needs no column migration and an older read-only opener ignores it.

## 9. Quality measurement

`ak scorecard` today groups dev lanes by skills version only (`internal/store/scorecard.go:43-50`). Additions:

| Measure | Definition | Source |
|---|---|---|
| `-repo`, `-harness` | group by repo and by harness as well as version | `lanes` |
| Stage evidence rate | per stage and harness: runs with evidence / runs where the stage was required | `stage_checks`, `run_skills` |
| Review escape rate | clean verdicts on a head that later got a blocking or should_fix finding from a human review, a later pack round on the same head, or a post-merge outcome, over all clean verdicts | `review_verdicts`, forge reads, `merge_recs` |
| Defects after merge | merged PRs with `reverted` or `fixed_after` within 14 days, per merged PR | `merge_recs` |
| Recommendation accuracy | `merged` / all ended recommendations, with every miss listed: `sent_back`, `closed`, `reverted`, `fixed_after`, and merges with no recommendation | `merge_recs` |
| Rounds to clean | PR review rounds until the first clean verdict, per PR | `review_verdicts` |

The JSON output carries raw counts, and ratios with nothing to divide by are `null`, as today (`docs/skills.md:48`).

**Stage attribution for `ak mine`.** It replaces the text regex (`internal/captain/mine.go:255-262`) with a rule table over `stage_checks` and `run_skills`. The first match wins:

1. A required stage had no evidence on the run: that stage.
2. A failed first kernel check: `validate`.
3. A finding from a PR review round on a lane whose dev runs had full evidence: `implement`.
4. A human finding, or a post-merge defect, on a head the pack review judged clean: `review-pr`.
5. A question or an undone ruling: `plan` when the lane has no plan, else `implement`.

Fix lanes then go to the skill the stage names, instead of `unattributed`.

## 10. Implementation order

Each item is one lane, under about 1,000 changed lines, with the test that must fail without it. P is pack work, K is kernel work, C is agent-kernel config.

| # | Owner | Work | Test |
|---|---|---|---|
| P1 | pack | Merge PR 22 (roles with `entry`, `schema: 1`), rebased on pack #23 | skillcheck tests in PR 22 |
| P2 | pack | implement ends by invoking validate, then simplify. validate's report also goes in `complete`'s `validation` field. pr-fix ends by invoking validate. Drop "no next skill was invoked" | eval task asserting the chain and the report on both harnesses |
| P3 | pack | review and review-pr in kernel lanes: thorough depth, finish through `approve` or `request_changes` with `reviewed_head` and severities. review-core gains the PR-text-vs-code role that leaves the kernel with D1 | reviewer eval with a golden diff and expected severities |
| P4 | pack | Cut v0.3.0 after a fresh eval run | release tool's checks |
| K1 | kernel | Land PR 308 (entry skill per role, `lanes.skills_start`, SchemaGen 4) | tests listed in PR 308 |
| K2 | kernel | Read `roles.*.entry` at pin time. Refuse an unknown `schema`, an entry naming a missing or non-invocable skill, or an unknown context. Record roles in the pin. PR 308's map is the fallback for a legacy pack | fake packs: valid roles, missing skill, schema 2, legacy pack |
| K3 | kernel | Claude evidence: parse `PostToolUse`, spool, `run_skills`, show in `ak show` and `show_lane`. SchemaGen bump | captured payload fixture, spool reread after restart, non-Skill tools ignored |
| K4 | kernel (report lane) | Copilot payload spike ([§6.2](#62-copilot-spike)) | none, it's a report |
| K5 | kernel | Copilot evidence parser, from K4's fixture | fixture test |
| K6 | kernel | `require_stages` and `stage_mode`. Shadow writes `stage_checks`. Enforce returns the lane like a failed check, inside the same retry budget | supervisor fixture with and without spooled evidence, in both modes, plus a Copilot run never refused before K5 |
| K7 | kernel | D1: drop the kernel rubric from `reviewBrief`, severities always on, should_fix becomes required, approve may carry nits, refuse review without a reviewer plugin, doctor line, docs | review lane brief has no rubric text, a should_fix-only verdict returns the lane, unpinned review is refused |
| K8 | kernel | `review_verdicts` with `reviewed_head` in the review tools and the stale, invalid and accepted paths. Backfill from `ReviewCycle.History` (`review.go:169-180`) | strict-parse table, head mismatch stored stale, quoted on show |
| K9 | kernel | PR review lanes: a `review-pr` report lane on delivery and on each new head of a followed PR when review is on | fake forge with two pushes starts two lanes, one per head, none for an unchanged head |
| K10 | kernel | Route PR review findings into a follow round (`RoundPRReview`) under `review_rounds`, captain question at the cap | findings reach the dev brief quoted, a clean round starts no follow round, the cap parks |
| K11 | kernel | Merge recommendation rule and `merge_recs`, `merge_ready` on followed lanes, replace `forge.go:556-559` | table test over each of the 4 conditions, a stale read, review prose that says "merge it" changes nothing |
| K12 | kernel | Outcomes: `merged`, `merged_other_head`, `sent_back`, `closed`, `reverted`, `fixed_after`, `fixes_pr` on `submit_task` | store fixtures for each outcome |
| K13 | kernel | Scorecard additions from [§9](#9-quality-measurement) | store fixtures per measure, `null` ratios |
| K14 | kernel | `ak mine` stage attribution | fixture lanes hit each rule, regex path removed |
| K15 | kernel | Docs: rewrite `docs/skills.md` and `docs/checks-and-review.md` review sections, mark toolchain-composition superseded parts | docs review |
| C1 | config | `ak skills pin v0.3.0` after P4. Update the captain's factory-captain to the same commit | `ak skills show`, `ak show` on the next lane |
| C2 | config | agent-kernel: `ak checks -review on`, add `gofmt -l` and the testskips run so checks match `.github/workflows/ci.yml:21-30`, `require_stages` in shadow | the next lane's `ak show` lists them |
| C3 | config | agent-kernel: `stage_mode: enforce` once Claude evidence is at 100% for 20 consecutive dev lanes ([Q6](#q6-when-to-enforce)) | scorecard evidence rate |

Order: P1, K1, K2 and K3 first, since every later item reads roles or evidence. K6 needs K3. K9 to K11 need K7 and K8. C1 needs P2 to P4.

## 11. What this supersedes

- `docs/design/toolchain-composition.md`:
  - R7 (:51) "A lane gets at most one automatic AI review" becomes one pack review per head.
  - The job table: AI review (:32) is the pack's review or review-pr, never a kernel rubric. Other people's PRs (:34) and requirements and plan (:35) move to factory-reviewer `review-pr` and factory-captain `clarify` and `plan`, not `oss-pr-review` or relay. TDD, cleanup and evidence (:38) are factory-worker, chained per D3.
  - :71 and :75 (relay `clarify`, `plan`, `oss-pr-review`, write-like-me disabled) are replaced by the pack's captain and reviewer plugins.
  - §5 review precedence (:121) keeps its order, but the review it picks is the pack's.
- `docs/skills.md`:
  - :3, the kind-to-plugin rule, gives way to role entries (D2).
  - :43, "a review that asks for changes with no severities counts as one", no longer applies to new lanes.
  - :60, mine's text matching, gives way to stage attribution.
- `docs/checks-and-review.md`:
  - :23 and :50, the kernel reviewer's own criteria and "only blocking findings require a worker fix".
  - The `ci_green` → `recommend_merge` bullet (:123) gives way to [§7](#7-merge-recommendation).
- `plugins/agent-kernel/skills/agent-kernel/SKILL.md:15` tells the captain to submit reviews instead of using `code-review`. That still holds, and the PR review lane now starts on its own where review is on.

## 12. Open questions

### Q1. One review knob or two

- (a) `review` alone, its effect set by delivery mode (this doc).
- (b) A separate `pr_review: auto|off` next to `review`.

**Recommend (a).** One knob, one mental model, and D5 is just `review: on` for agent-kernel.

### Q2. Simplify always or above a size

- (a) Always, and simplify returns at once on a tiny diff.
- (b) Only above a changed-line threshold set by the pack.

**Recommend (a).** The gate stays a plain presence check, and a no-op simplify costs one skill load.

### Q3. Plan artifact

- (a) `plan` is optional on `submit_task` and only measured.
- (b) Add `plan` to `require_stages` for repos that want it.

**Recommend (a)** now, then (b) if the scorecard ties spec drift to lanes without a plan.

### Q4. Evidence forgery

- (a) Accept hook evidence as a process signal.
- (b) Cross-check it against the session transcript at run end.

**Recommend (a).** A worker gains nothing by faking a stage it could run, and the sandbox work is the real boundary. Revisit if the evidence rate and escape rate disagree.

### Q5. Review without a pin

- (a) Refuse with advice.
- (b) Run a reviewer with only the reporting contract and no rubric.

**Recommend (a).** (b) is a review with no bar, which hides a missing safeguard (VISION.md:82).

### Q6. When to enforce

- (a) After 20 consecutive Claude dev lanes with full evidence.
- (b) After a fixed two weeks of shadow.
- (c) Only by hand.

**Recommend (a),** applied by hand through C3, so the user flips it.

### Q7. AI marker on follow replies

The kernel marks follow-round replies as an automated agent's (`follow.go:410`). The pack's VISION says there is no marker, worker replies included.

- (a) Keep the kernel's marker and drop the pack rule for kernel lanes.
- (b) Drop the marker.

**Recommend (a).** The kernel posts the reply under the user's account, and reviewers should know an agent wrote it.

### Q8. PR review harness before the Copilot spike

- (a) PR review lanes default to Claude Code until K5 lands.
- (b) Use the repo's reviewer harness and accept shadow-only evidence on Copilot.

**Recommend (a)** for agent-kernel, since 20 of 22 report lanes already ran on Claude. Elsewhere, (b).
