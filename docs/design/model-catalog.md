# Models as a kernel resource

**Status:** Proposed
**Author:** vsowrirajan

The kernel owns the model catalog, resolution, and capacity. Apps and skills ask for capabilities,
never concrete models. Only the user can pin one. We should be able to add a release with one catalog
row, without changing apps or skill prompts.

Selection stays deterministic. It grants no authority to merge, delete data, or take an outward-facing
action.

## Ownership and interfaces

We extend `docs/design/kernel-app-split.md` so the app's `LaunchPlan` carries a tier request.
The kernel resolves it into an adapter launch spec, while adapters own CLI flags and capability
checks. This replaces `LaunchPlan.Model` and its `Fresh` choice
(`internal/app/app.go:104-121`).

Skills own role requirements. The app binds their constraints and records declared subagent tiers
with the lane's role-table provenance. Those tiers are pre-approved, even above the parent's tier.
The kernel doesn't read `roles.json`, interpret skill jobs, or authorize extra subagents.
Role mappings and table revisions belong in the companion:
https://github.com/venkatsowrirajan/software-factory-skills/blob/main/docs/model-routing.md

Code references point to main.

Each run carries the app's role as a bounded single-line string. We store it unchanged and quote it
when displayed. There's no role enum, and the string doesn't select tiers, rotate models, set
priority, authorize tools, or change limits. The execution model stays fixed for the run.

## Catalog

We embed `internal/modelcatalog/defaults.json` and layer user-owned `$AK_HOME/models.json` over it.
Routing policy never comes from a worker checkout. The tiers are ordered `fast < strong < frontier`,
with model rows in preference order within each tier. That order isn't an eval ranking.

The JSON has `schema_version: 1`, `long_context_min_tokens: 200000`, and `tiers` containing these rows
in order. CLI columns are entries in each row's `ids` object. All `ids.agy` values are `null`.

| Tier | `key` | `family` | `ids.copilot` | `ids.claude-code` | `default_effort` | `long_context` | `concurrency` |
|---|---|---|---|---|---|---|---|
| frontier | opus-5.5 | anthropic | claude-opus-5.5 | null | high | true | 2 |
| frontier | gemini-4-carbon | google | gemini-4-carbon | null | high | true | 2 |
| frontier | gpt-6.3-astra | openai | gpt-6.3-astra | null | high | false | 1 |
| strong | gpt-6.1-sol | openai | gpt-6.1-sol | null | high | false | 3 |
| strong | opus-4.6 | anthropic | claude-opus-4.6 | claude-opus-4-6 | high | true | 1 |
| fast | mai-code-2 | mai | mai-code-2 | null | medium | false | 4 |

These are real IDs. Placement, effort, context flags, and limits are examples, not eval results or
provider quotas. We'll verify every enabled mapping before shipping. `null` disables a mapping,
which is why the new Opus native ID stays unset rather than guessed. `agy` can't select models or
effort (`internal/supervisor/defaults.go:154-175`), so we can't infer its hidden default's
identity, family, context, or capacity.

A model key identifies one release in exactly one tier, and its limit covers all mapped IDs.
We keep retired identities until allocations drain. While a key is live, we can't reuse it for
another model or move its CLI ID to another key.

`long_context: true` promises the catalog's input-token threshold on every enabled mapping,
including required adapter modes. A mapping that can't meet it has to go. Row `effort` overrides,
such as `{"claude-code": "high"}`, replace `default_effort` for that CLI. Adapters validate the
effective effort and reject unsupported settings.

Overrides inherit omitted settings and tiers. A supplied tier array replaces the whole tier,
including order. Rows are complete, not merged by index, and an empty array disables a tier.
That makes even a limit change require a copy of its tier.

Loading is strict. We reject unknown fields, duplicate JSON keys, unsupported schemas, and tiers
outside the three names. The merged catalog needs all three tiers, positive integer limits and
context threshold, unique nonempty keys, and at least one selectable mapping per row.
Families are `anthropic`, `openai`, `google`, or `mai`. Non-null IDs must be nonempty and unique per
CLI, with no mutable aliases such as `latest`. Adapter capabilities govern model selection,
effort, and context modes. Loading makes no model calls, so it can't prove account access or
provider availability.

The catalog version is a SHA-256 digest of canonical merged content, separate from `schema_version`.
We keep the immutable snapshot and both source digests in SQLite. Every resolution, run, lease
request, and grant records that catalog version.

An invalid startup catalog stops new managed launches, not recovery or cleanup. The error names its
file and field. Reload validates before an atomic swap. If it fails, we keep the last valid snapshot
and raise attention. Running work and committed launch intents retain their choices and reservations,
while unresolved new requests use the active snapshot.

Pending leases keep their candidate snapshot but check current limits. A retired candidate returns
`catalog_changed` for resubmission. Limits apply across catalog versions, and reducing a limit doesn't
preempt existing allocations or stop counting them.

## Requests, resolution, and history

```json
{"role": "reviewer", "model_request": {
  "tier": "frontier", "not_family": "anthropic",
  "long_context": true, "harness": "copilot"
}}
```

Only `tier` is required. Omitted `not_family` excludes nothing, and `long_context` defaults to false.
`not_family` accepts one family or a list. The app binds `implementer` to all contributing runs'
recorded families, which we exclude during resolution. Missing provenance needs metadata or an
explicit waiver. We don't guess.

The CLI defaults to the lane's resolved choice: lane, repo, then supervisor or environment
(`internal/supervisor/defaults.go:98`). We don't switch CLIs implicitly or guess model IDs
across them. The executing adapter must support the requested tools and settings.

The resolver filters by family exclusion, context, and adapter support, then picks the first row
with a free slot. Availability also needs an enabled mapping, usable CLI access, and no known
failure in this attempt. Before spawning, one SQLite transaction rechecks capacity, reserves a
slot, and saves the concrete launch intent. Racing requests retry resolution.

A top-level run reserves one capacity slot at launch. It doesn't take a lease. Only subagents do,
and both share one ledger across every lane in the database. The top-level reservation lasts until
confirmed exit. Provider acceptance is still uncertain. On a model-specific availability error,
we record it and confirm the failed attempt stopped before trying the next row.
Each row gets one try per attempt. A CLI-wide authentication failure parks instead of retrying
every model. Fallback stays inside the requested tier, never above or below it or on an unnamed
CLI default.

An explicit user pin wins over tier order, even outside the tier. Explicit effort wins if supported.
A pin needs a catalog mapping for managed accounting, so a new ID needs a row. Unavailable pins
don't fall back, and they can't bypass capacity or adapter checks. Conflicting family or context
requirements go to the user.

We record provenance as `user_pin`, `catalog`, or `legacy_default`. A filled model field alone
doesn't prove a pin. Submissions without tiers keep the repo, per-CLI environment, and global
defaults (`internal/supervisor/defaults.go:81-105`). Inherited concrete defaults don't override
tier requests. Existing rows without provenance keep legacy behavior until explicit opt-in.
Unmanaged CLI-default runs are labeled as such. They have no catalog family, context, or capacity
guarantees.

Run records keep the request, role, provenance, catalog version, selected key, family, concrete CLI,
model, effort, and rejected candidates with reasons. We extend `internal/store/records.go:251-292`,
keeping its incarnation and process identity. `show_lane` and history show requests,
resolved choices per incarnation, and pending questions. Configured settings aren't observed usage,
and history doesn't come from today's catalog. A restart adopts the recorded allocation or confirms
the failed launch is gone before releasing it.

Review rotation becomes a cursor walk over the tier, applying every constraint and capacity check
at each selection and wrapping within the tier. We save the selected key, opaque cursor, and catalog
version together. Skipped or unavailable rows don't consume a completed review round.
A malformed-result retry keeps its model or asks at the floor. After catalog changes, rotation
continues after the last key. If that key disappeared, we restart at the beginning and record the
reset.

The factory owns new rounds, verdict handling, review-until-clean, and round limits. The kernel
doesn't interpret roles or verdicts. Tier selection replaces `internal/supervisor/review.go:25-83`
and feeds `internal/store/review.go:13-37`. Started cycles keep explicit lists pinned.
For new cycles, we'll offer migration to a catalog override without reclassifying arbitrary IDs.

## Floor and escalation

When no model can serve, we park with one durable question: wait, pick a model, or skip.
Other lanes continue. The question includes the request, catalog version, and kernel-written
rejection reasons, with provider text quoted. We deduplicate it by request.

Wait authorizes the same request and registers capacity or bounded-retry wakeups, never a downgrade.
Pick creates a user pin and records approved constraint changes. Skip returns a typed result for
the app to handle, but skipping required review doesn't satisfy a merge gate.
Invalid requests get field errors before resolution. Valid unsatisfiable requests, including tiers
on `agy`, use this floor. We don't start a worker just to ask.

The app owns escalation triggers. After a deterministic rule fires, such as two failed checks or a
blocking review finding, it can request one adjacent tier step with a stable escalation ID and an
evidence reference. The kernel checks that evidence and the budget, not worker prose.
The app decides when to request or ask. Upgrades start fresh runs or subagent attempts, with
constraints preserved and partial work reconciled first.

A tier the skill declares in `roles.json` is pre-approved for that lane's subagents. Leasing it
doesn't spend escalation budget, even when the parent runs on a lower tier. The app supplies the
applicable declaration and its provenance. Workers can't enlarge it. The budget counts only upward
steps beyond the applicable skill-declared tier, not steps needed to reach an already approved tier.
Top-level runs use their own declared tier as the starting point.

`escalation_budget` defaults to zero. Precedence is lane, repo, `AK_MODEL_ESCALATION_BUDGET`, then
that default. It must be a nonnegative integer, with unset distinct from zero. The app passes repo
policy through the generic API. We persist the resolved budget and provenance.

Accepting an escalation atomically records its ID, changes the authorized tier, and charges its
step. Duplicate IDs return the original result. Retries, bounces, fallback, and restarts neither
recharge nor reset the budget, and moving down refunds nothing. An unavailable accepted upgrade
stays charged and uses the new tier's floor.

Past budget, the kernel returns `approval_required` without changing tier. The app parks and asks
if it can't continue. The user can authorize one extra step, raise the budget, keep the tier, or
skip, with the answer persisted before proceeding. There's no automatic step above frontier.
User pins don't reset budgets, raise review limits, or relax delivery gates.

## Subagent leases

Skills lease only subagents they're about to spawn. We use the same resolver and capacity ledger
as top-level reservations.

```json
{"request_id": "review-batch-3", "tier": "strong",
 "count": 3, "min_count": 1, "harness": "copilot",
 "not_family": "anthropic", "long_context": false, "wait_timeout_seconds": 30}
```

`lease_models` defaults to the parent's execution CLI. A subagent can't switch CLIs through a task call.
Each slot goes to the first eligible model with room, so grants can mix models. Repeated slots and
the parent count separately. The response has the request ID and catalog version, plus each slot's
lease ID, key, family, concrete CLI, model, and effort.

Grants belong to a run ID and incarnation. Its token authenticates them but is never printed.
We check the current run at acceptance and grant time (`internal/worker/worker.go:83-102`),
so stale tokens can't affect newer resources. Retrying a request ID returns the same grants and
current states. Changed arguments are errors. Released grants aren't reusable.

Counts are bounded positive integers with `1 <= min_count <= count`. Unknown constraints and
out-of-range timeouts get explicit errors. `min_count` defaults to `count`, while an explicit smaller
minimum allows an immediate partial grant with the shortfall reported.
Otherwise we persist the request and wait for up to 30 seconds by default, capped at 120 seconds.
An all-or-nothing batch holds no partial capacity while waiting, blocks no supervisor work, and
keeps no transaction open.

Releases wake requests in persisted order. Impossible requirements return `unsatisfiable`.
Timeout returns `timed_out` with no grants, never empty success. The skill can reduce the batch,
continue without it, or ask its app. It can't spawn ungranted work or downgrade.
Timeout alone doesn't park the parent. Required work uses the lane floor.

Declared subagent tiers and accepted upgrades authorize leases without another budget charge.
A request above those approvals returns `requires_escalation`. Only the app can request the
budgeted upgrade, though explicit captain approval can authorize that lease tier too.
A top-level pin doesn't extend subagent approvals.

We persist requests, grants, and releases, rechecking counts and reserving each batch atomically.
Before spawning, `start_model_use` binds a stable spawn ID and intended settings. Each grant accepts
one spawn ID only. On failure or completion, the wrapper calls idempotent `release_model_use` with
the outcome and actual settings when available. It releases unused reservations explicitly and
retries lost responses by request ID. Waiting timeouts don't expire granted reservations.

Adapter hooks or process handles can confirm subagent exit. Otherwise completion reports are
cooperative. Missing reports hold capacity until the parent ends, since neither inactivity nor
elapsed TTL proves completion. Parent completion, replacement, cancellation, or crash cancels pending
requests and revokes grants. Token-owned processes stop before capacity returns, and failed kills
leave releasing grants visible and counted.

Recovery rebuilds counts from SQLite, adopts current live runs, and drains dead or orphaned ones
before reclaiming allocations. We use token-based cleanup (`internal/supervisor/runs.go:490-560`)
and recovery (`internal/supervisor/reconcile.go:14-84`).

Skills can ignore leases, misreport completion, or use another model. Provider routing may be opaque
too. Limits cover managed reservations, not all account traffic or a sandbox.
Run history reports spawn IDs, granted and actual settings, timestamps, outcomes, missing reports,
and mismatches. Entries are marked reserved, skill-reported, or adapter-observed. A reservation
doesn't prove execution. Unknown usage stays unknown.

## Fresh workers

Workers are fresh processes per run. We don't reuse sessions across tasks or between new runs of
the same lane. Briefs and durable evidence carry work forward. Adopting the same live run after a
supervisor restart is recovery, not reuse.

Fresh workers avoid leftover process state and keep untrusted worker text behind the run's trust
boundary. The token remains the unit for crash recovery and kills, which reused processes could
break by retaining old tokens or mixing incarnations. We replace conditional resume at
`internal/supervisor/runs.go:732-736`. A used worker never joins a pool for another task.

## Follow-ups

- Cost and tokens per run. We need separate parent and subagent usage, with measurements distinguished
  from estimates.
- A failing-model health cache. For now, failures stay within one resolution attempt.
- Routing across accounts or machines. Capacity here covers one kernel database and its configured
  access.
- Priority between kinds of work. Opaque role labels don't imply priority.
- Tier ranking by evals. Membership and order need evidence, not quality claims from tier names.
- Pre-started single-use workers. We'll measure launch latency first. Any pool contains only unused
  workers.

## Phased plan

1. Catalog and resolution. We add strict overrides, snapshots, request provenance, run evidence,
   explicit pins, and atomic worker reservations. Tier candidates feed review rotation. We verify
   filtering, order, same-tier fallback, pin precedence, and snapshot replay.
2. Floor and escalation. We add durable questions and the tier-step ledger, connecting app rules,
   captain answers, declared subagent tiers, and fresh sessions. We verify deduplication, budget
   enforcement, no silent downgrade, and restart adoption.
3. Leases. We add worker tools, shared capacity, bounded waits, partial grants, completion reporting,
   and recovery. We verify contention, stale tokens, lost responses, failed spawns and kills, and
   parent crashes.

## Open questions and trade-offs

- Which initial rows, context flags, limits, and native IDs have been verified? The example isn't
  a ranking.
- Whole-tier overrides are clear but require copying and can hide new shipped fallbacks. Patches
  would need a later schema.
- Strict order favors predictability over balancing. Shared CLI limits are conservative when
  provider quotas are separate.
- With a zero budget, moving beyond skill declarations needs opt-in.
  Accepted unavailable upgrades still spend a step.
- Ordered waiting can delay smaller batches. A parent holding the only slot can wait for itself
  until timeout.
- Cooperative reports can undercount if false and overcount if lost. Stronger enforcement needs
  adapter lifecycle support.
- Fresh sessions lose conversation continuity and may cost more context. Durable briefs and history
  remain the boundary.
- When should legacy defaults and explicit reviewer lists migrate? The first phase preserves them
  until explicit opt-in.
- Which evidence kinds authorize escalation? App-owned rules stay separate from the kernel's
  evidence checks.
