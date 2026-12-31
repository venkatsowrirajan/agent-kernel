# Skills pack contract

Everything a pack may rely on from the kernel, and everything
the kernel reads from a pack. A pack works with any kernel that
supports its version. [Worker skills pack](skills.md) covers pinning
and what lanes load.

### As data

```
ak skills contract
ak skills contract -json
```

- The JSON comes from the code that enforces each part.
- Tool lists come from the MCP servers' own registration.
- The skill-graph and review-verdict JSON Schemas are the files
  the kernel's tests check its parsers against.
- Pack tooling should read the JSON, not copy values by hand.
- No pin or `ak.db` is needed, so it runs in CI and in a worker run.
- `ak skills pin` and `pin_skills` also print the published version.
  `ak skills show` prints it only when a pack is pinned.

## Versioning

The version is the integer `contract` in the JSON. It is 1 today.
A pack names its version in `registry.json` `contract`:

| Pack `contract` | Result |
|---|---|
| Absent or `null` | Reads as 1 |
| Supported | Can be pinned |
| Unsupported | `ak skills pin` refuses it, naming the pack's version and the supported ones |

### Within a version

- The kernel only adds: a tool, a field, or a run-dir file.
- Renaming or removing anything bumps the version.
- `supports` lists versions the kernel reads. Today `[1]`, since there is no earlier version.
  After a bump it also reads the version before its own.

### Other versions

`graph.version` versions the skill graph inside contract 1.
The verdict `schema` versions that format.
`contract` versions the whole agreement.

## Layout

A pack is a git repo pinned by tag. The kernel reads:

- `registry.json`, registry format 1 (`layout.registry_schema`).
  Its `roles` map names each role's skills:
  `{"dev": {"skills": ["implement", ...]}}`.
- `skills/<name>/SKILL.md` per named skill. If absent,
  `plugins/<plugin>/skills/<name>/SKILL.md`, with `<plugin>`
  from the skill's registry `skills` entry.

### Legacy packs

No registry, or no `roles`: each role loads every skill under
one `plugins/<plugin>/skills/`:

- `dev`: `factory-worker`
- `review`: `factory-reviewer`
- `captain`: `factory-captain`

### Names

- Lowercase letters, digits, and hyphens. Starts with a letter or digit.
- Each `SKILL.md` needs YAML frontmatter: `name` and `description`.

### What a lane loads

A copy of the role's skill dirs, in a plugin named `factory`:

- Claude Code: `factory:<skill>`. Copilot CLI and `agy`: bare name.
- Nothing else: no hooks, agents, commands, or `.mcp.json`.
- Refused if a skill dir has a symlink on its path or inside it,
  or holds anything but dirs and regular files.

## Roles

A role is the set of skills one kind of agent loads.

| Role | Loaded by |
|---|---|
| `dev` | dev lanes |
| `review` | report and review lanes, by default |
| `review.pr` | kernel-started report lane on a followed PR's new head, if the pack has it, else `review` |
| `captain` | the captain, and a report lane submitted with a captain skill |

### Choosing and pinning

- A report lane with a named skill loads the first role carrying it:
  `review`, then `dev`, then `captain`.
- Judge lanes load no pack.
- Pinning requires `dev`. `review` is optional, checked if present.

## Start contexts

What a run is doing. Dev and review lanes always have one.
A report lane has one on a PR, or when submitted with a skill.

It picks the start skill the prompt names, if the role carries it.
Graph packs pick with `entry.on` triggers:

| Context | Run | Triggers | No graph |
|---|---|---|---|
| `dev` | dev lane outside a follow round | `clear_change` | `implement` |
| `dev.follow` | follow or steer round, or a retry | `pr_review_comments`, `pr_ci_failure`, `pr_conflict` (one per kind) | `pr-fix` |
| `review` | kernel review of a lane's change | none: default `done` move of the `dev` start skill | `review` |
| `report.pr` | report lane on a PR | `pr_review` | `review-pr` |
| `report` | report lane with a named skill | none: captain names it | the named skill |

### Absent start skills

Absent if frontmatter `name` differs from its dir, or it sets
`disable-model-invocation`. The prompt then names no start skill,
and a report lane submitted with that skill is refused.

### Pin checks

`ak skills pin` refuses a graph pack when:

- a table trigger starts no skill, or more than one
- the `dev` start skill has no default `done` move to a skill
- a start skill is missing from a role whose lanes load it

`report.pr` is checked against each of `review.pr` and `review`
the pack has: kernel-started PR reviews load `review.pr`,
captain-submitted ones load `review`.

### Follow rounds

- Review comments and steer: `pr_review_comments`
- Failed checks: `pr_ci_failure`
- Conflict with the base: `pr_conflict`
- Several kinds: first in that order

### After changes are requested

A dev run before delivery takes the review skill's default
`changes` move if the graph names one, else the `dev` start skill.

No graph, or an unread graph version: the "No graph" column.
Each lane keeps the start skills recorded at its first launch
with a pack.

## Skill graph, version 1

`registry.json` can carry a skill graph. Top-level `graph` holds
`version`, loop cap `limit`, and `on_limit`. Each `skills` item
can hold `entry` and a `next` list of moves:

```json
{"graph": {"version": 1, "limit": 4, "on_limit": "ask_user"},
 "skills": [{"name": "implement", "entry": {"on": ["clear_change"]},
             "next": [{"to": "review", "default": true}]}]}
```

### Checking

Schema: `graph.schema` in the JSON. Also check the two JSON rules
in [Review verdict](#review-verdict): unique keys, integer literals.

With those rules the schema accepts every registry the kernel reads
and refuses every one pin refuses, except the three pin rules in
[Start contexts](#start-contexts). It is stricter only on keys the
kernel ignores, such as a repeated `job` key.

### Null, absent, and version cases

| Case | Reading |
|---|---|
| No `graph`, or `null` graph | No graph, kernel behavior |
| `graph.version` 2 to 1000 | Graph ignored, kernel behavior |
| `graph.version` absent or `null` | Required, `null` is not absent |
| Move `to` absent or `null` | Required, `null` is not absent |
| Move `on` absent, empty, or `null` | `done` |
| Move `when` absent, empty, or `null` | Either state |
| Graph `limit` absent, `null`, or 0 | No cap |
| Move `limit` absent, `null`, or 0 | Graph's cap |
| Other `null` | Counts as absent |
| `skills` items, `roles` values | Object or `null` |

`graph.version` is a positive whole number, at most 1000.

### Moves

- `to` is required: a skill, `end`, or `user`.
- `on` is the outcome that takes the move.
- `when` is `delivered` or `undelivered`.
- `default: true`: the move followed for that outcome and state.
- `guard: "user"`: needs the user's yes. Never a `default`.
- `loop: true`: counts against a cap, the move's `limit` or the graph's.
- `limit` is a whole number of rounds, 0 to 1000.

### Keys and `on_limit`

- A key matching a kernel-read key ignoring case must match exactly.
  `Guard` is refused, not read as `guard`. So is a repeated such key.
- `on_limit`, on graph or move, allows only `ask_user`.
  The list is the kernel's, never the pack's.
  Pack data cannot pick an action that gets past a gate.

### Outcomes

- `done`: a skill ends with no other outcome.
- `approve` and `changes`: from a review lane's `approve`
  and `request_changes` tools.

The kernel reads `approve` and `changes` moves from the graph's
review skill: the `dev` start skill's default `done` move,
or `review` with no graph.

## Worker tools

`worker_tools` lists each lane kind's tools, with each field's
type and whether it is required. It comes from the worker MCP
server's registration, so a new tool appears without a doc change.

### By lane kind

- Dev and report: `progress`, `needs_decision`, `blocked`,
  `complete`, `fail`, plus `remember` and `read_messages`.
  Only dev lanes get `ruling`.
- Review: `progress`, `approve`, `request_changes`, `blocked`.
  `review.severities` covers a reviewer who gives each finding
  a severity. Its `request_changes` takes a `findings` list,
  not text.
- `agy` loads no plugin, so it also gets `skill`, serving its
  role's skills ([skills](skills.md)). `worker_tools` omits it:
  Claude Code and Copilot CLI invoke skills via their harness.

Feature-detect a field in the JSON, not by version.

## Captain tools

`captain_tools` lists the captain MCP server's tools, from its
registration. A captain-role skill may name any, such as
`submit_task`, `add_todo`, or `pin_skills`.

## Review verdict

Exactly one typed verdict block in a PR review report, anywhere
in it. The kernel stores it. The merge gate reads it.

### The block

- Opens with a line of exactly three backticks and
  `json review-verdict`. Closes with exactly three backticks.
- Other fenced blocks are never verdicts.
- One JSON object, unique keys, integer literals only
  (`90`, never `90.0`). A schema cannot say those two rules,
  so pack tooling checks them.
- Matches schema 1 in `verdict.json_schema`.
- `approve` carries only `nit` findings, reviews at least
  one path, and leaves none unreviewed.

### Coverage

`coverage` always holds `reviewed` and `unreviewed`, even if
one is empty (`[]`). The kernel reads a missing list as empty,
but such a block does not match the schema.

### Finding locations

`where` is a path, `.`, `path:line`, or `path:start-end`.

- A number-like tail after the last colon, with no slash after it,
  must be a line 1 to 999999999, or a range of them.
  `a.go:0`, `a.go:12x`, and a ten-digit line are refused.
  `dir/a:b.go` is a path.
- White space around the whole `where` is ignored, Unicode included.
- The schema cannot check a range ends before it starts.
  The kernel does.

### Checks only the kernel makes

- `head_sha` is the PR head the kernel fetched for the review.
- Blank text is refused where text is required. White-space-only
  values count as blank, Unicode spaces such as U+00A0 included.

The kernel's tests run every verdict-parser case through the
schema. The two agree on each.

## Run dir

`$AK_RUN_DIR` (`$AK_HOME/runs/<lane>/<run>`), read-only, best effort.
A file may be missing. A skill must work without it.
`run_dir` in the JSON lists:

- `prompt.md`: the brief, or a pointer to `brief.md`
- `brief.md`: a brief too long for the command line
- `pack/skills/<name>/SKILL.md`: the loaded role's skills
- `checks.log`: output of the checks on the run's work
- `pr/pr.json`, `pr/pr.diff`, `pr/review-comments.jsonl`,
  `pr/errors.txt`: a report lane's PR, diff, review comments,
  and what the kernel could not read

## Stable CLI

`cli` in the JSON lists `ak` commands and flags pack tooling,
such as an eval harness, may call and expect to keep.
A test checks ak still has each.
