# Skills pack contract

The contract is everything a skills pack may rely on from the kernel, and everything the kernel reads from a pack. A pack written against it works with any kernel that supports its version. [Worker skills pack](skills.md) says how to pin a pack and what lanes load. This page says what the pack itself has to look like.

The kernel prints the contract as data:

```
ak skills contract
ak skills contract -json
```

The JSON is built from the code that enforces each part: the tool lists come from the MCP servers' own registration, and the two JSON Schemas are the files the kernel's tests check its parsers against. So pack tooling should read the JSON, not copy this page. It needs no pin and no `ak.db`, so it runs in CI and in a worker run. `pin_skills` and `ak skills show` also name the contract version.

## Versioning

The contract has one version, the integer `contract`, and it is 1 today. A pack names the version it's written for in `registry.json` `contract`, and no `contract` reads as 1. `ak skills pin` refuses a version the kernel doesn't support and names both. Within a version the kernel only adds: a new tool, a new field, a new file in the run dir. Renaming or removing anything bumps the version. A kernel supports its own version and the one before it (`supports` in the JSON), so a pack has one kernel release to catch up.

The skill graph keeps its own `graph.version` inside contract 1, and the verdict block keeps its own `schema`. Those version the data formats. `contract` versions the whole agreement.

## Layout

A pack is a git repo pinned by tag. The kernel reads:

- `registry.json`, schema 1. Its `roles` map names the skills each role carries: `{"dev": {"skills": ["implement", ...]}}`.
- `skills/<name>/SKILL.md` for each skill a role names. Its YAML frontmatter needs a `name` that matches the dir and a `description`. A skill with `disable-model-invocation` is never named as a start skill.
- `plugins/<plugin>/skills/<name>/SKILL.md`, the legacy layout. A pack with no `roles` maps `dev` to `factory-worker`, `review` to `factory-reviewer` and `captain` to `factory-captain`.

Each launch copies the role's skill dirs into a plugin named `factory`, so a Claude Code worker invokes `factory:<skill>`. Nothing else comes along: no hooks, agents, commands or `.mcp.json`. A symlink anywhere in a skill dir refuses the build.

## Roles

A role is the set of skills one kind of agent loads.

| Role | Loaded by |
|---|---|
| `dev` | dev lanes |
| `review` | report and review lanes |
| `review.pr` | a report lane the kernel starts on a followed PR's new head, when the pack has it. Otherwise `review` |
| `captain` | the captain's own skills. The kernel builds no lane plugin from it |

Judge lanes load no pack.

## Start contexts

Each run has a start context, and its prompt names the skill to start with. The graph's `entry.on` triggers are how a pack says which skill starts which context:

| Context | Run | Triggers | Skill with no graph |
|---|---|---|---|
| `dev` | a dev lane outside a follow round | `clear_change` | `implement` |
| `dev.follow` | a dev lane's follow or steer round, or a retry of one | `pr_review_comments`, `pr_ci_failure`, `pr_conflict` (one per round kind) | `pr-fix` |
| `review` | the kernel's review of a lane's change | none: the default `done` move of the lane's `dev` start skill | `review` |
| `report.pr` | a report lane on a PR | `pr_review` | `review-pr` |

A skill's `entry` is `{"on": ["clear_change"]}`, the triggers that start it. Each trigger in the table must start exactly one skill, the `dev` start skill needs a default `done` move to a skill, and each start skill must be in the role its lane loads, or `ak skills pin` refuses the tag. A follow round takes its kind's trigger: `pr_review_comments` for review comments and steer rounds, `pr_ci_failure` for failed checks, `pr_conflict` for a conflict with the base. A round of several kinds takes the review comments' skill. A dev run after its review asked for changes takes the review skill's default `changes` move before delivery. A pack with no graph, or a graph version the kernel doesn't read, gets the last column. Each lane keeps the map it recorded at its first launch.

## Skill graph, version 1

`registry.json` can carry a skill graph: a top-level `graph` with its `version`, a loop cap `limit` and `on_limit`, and on each skill a `next` list of moves. The JSON Schema is in `graph.schema` of the JSON. Checked with the two JSON rules in [Review verdict](#review-verdict) (unique keys, integer literals), it accepts every registry the kernel reads and refuses every one that makes `ak skills pin` refuse a tag, except three pin rules a JSON Schema can't follow: a start trigger that names no skill or more than one, a `dev` start skill with no default `done` move to a skill, and a start skill missing from the role its lanes load. The rules are stricter than the kernel only on keys it doesn't read, such as a repeated `job` key.

- A registry with no graph, a `null` graph, or a graph whose `version` isn't 1 is fine. The kernel ignores it and keeps its own behavior.
- A move needs `to`: a skill, `end` or `user`. `on` is the outcome that takes it, `done` when absent. `when` is `delivered` or `undelivered`. `guard` is `user`, and a guarded move can't be a `default`. `loop` marks a move that counts against a cap, its own `limit` or else the graph's.
- `limit` is a whole number of rounds, at most 1000, and 0 for none. A graph `version` is at most 1000 too.
- A key that matches one the kernel reads, ignoring case, must match it exactly. `Guard` is refused, not read as `guard`, and so is a key the kernel reads written twice.
- `null` counts as absent, except for a move's `to` and the graph's `version`, which are required. `skills` items and `roles` values are objects or `null`.
- `on_limit` allows only `ask_user`. That list is the kernel's, never the pack's, so pack data can't pick an action that gets past a gate.

The outcome words the kernel maps its own events onto are `done` (a skill ends with no other outcome), `approve` (a review lane's `approve` tool) and `changes` (its `request_changes` tool). The kernel reads the moves out of the graph's review skill with those words. That's the dev start skill's default `done` move, or `review` for a pack with no graph.

## Worker tools

`worker_tools` in the JSON lists the tools each lane kind's worker gets, with each field's type and whether it's required. It's read from the worker MCP server's registration, so a new tool shows up there without a doc change.

- Dev and report lanes report with `progress`, `needs_decision`, `blocked`, `complete` and `fail`, keep notes with `remember`, and read the captain's messages with `read_messages`. Only dev lanes get `ruling`.
- Review lanes get `progress`, `approve`, `request_changes` and `blocked`. `review.severities` is a review lane whose reviewer gives each finding a severity: its `request_changes` takes a `findings` list instead of text.
- A run on `agy`, which loads no plugin, also gets `skill`, which serves the run its own role's skills ([skills](skills.md)). `worker_tools` leaves it out, since a Claude Code or Copilot CLI run invokes skills through its own harness.

A skill that feature-detects a field should check the JSON, not the version.

## Captain tools

`captain_tools` lists the captain MCP server's tools, read from its registration. A captain-role skill may name any of them, such as `submit_task`, `add_todo` or `pin_skills`.

## Review verdict

A PR review ends its report with one typed verdict block. The kernel stores it, and the merge gate reads it.

- The report holds exactly one block, anywhere in it: a line of exactly three backticks and `json review-verdict`, the JSON, and a line of exactly three backticks. Other fenced blocks are never verdicts.
- The block is one JSON object with unique keys, and every number in it is an integer literal (`90`, never `90.0`). A JSON Schema can't say either, so pack tooling checks them itself.
- The object matches schema 1, in `verdict.json_schema` of the JSON. An `approve` carries only `nit` findings, reviews at least one path and leaves none unreviewed. `coverage` always holds both lists, `reviewed` and `unreviewed`, even when one is empty (`[]`). The kernel reads a list left out as empty, but a block that leaves one out doesn't match the schema.
- A finding's `where` is a path, `.`, `path:line` or `path:start-end`. A number-like tail after the last colon, with no slash after it, must be a line from 1 to 999999999 or a range of them, so `a.go:0`, `a.go:12x` and a ten-digit line are refused and `dir/a:b.go` is a path. White space around the whole `where` is ignored, Unicode spaces included. The schema can't check that a range doesn't end before it starts, so the kernel does.
- `head_sha` is the PR head the kernel fetched for the review. Only the kernel can check that one.

The kernel's tests run every case of its verdict parser through the schema, and the two agree on each. A text made only of white space is blank, and that includes Unicode spaces such as U+00A0.

## Run dir

A skill may read its run's dir, `$AK_RUN_DIR` (`$AK_HOME/runs/<lane>/<run>`). It's read-only and best effort: a file may be missing, and a skill must work without it. `run_dir` in the JSON lists the files: `prompt.md` and `brief.md` (the brief), `pack/skills/` (the loaded skills), `checks.log` (the checks' output), and `pr/` for a report lane on a PR (`pr.json`, `pr.diff`, `review-comments.jsonl` and `errors.txt`).

## Stable CLI

`cli` in the JSON lists the `ak` commands and flags pack tooling, such as an eval harness, may call and expect to keep. A test checks that ak still has each of them.
