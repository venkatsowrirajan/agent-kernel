# Skills pack contract

The contract is everything a skills pack may rely on from the kernel, and everything the kernel reads from a pack. A pack written against it works with any kernel that supports its version. [Worker skills pack](skills.md) says how to pin a pack and what lanes load.

The kernel prints the contract as data:

```
ak skills contract
ak skills contract -json
```

The JSON comes from the code that enforces each part. Tool lists come from the MCP servers' own registration. The two JSON Schemas, for the skill graph and the review verdict, are the files the kernel's tests check its parsers against. Pack tooling should read the JSON instead of copying values by hand.

The command needs no pin and no `ak.db`, so it runs in CI and in a worker run. `ak skills pin`, `pin_skills` and `ak skills show` also print the contract version this kernel publishes. `ak skills show` prints it only when a pack is pinned.

## Versioning

The contract version is the integer `contract` in the JSON. It is 1 today.

A pack names its version in `registry.json` `contract`. No `contract`, or a `null` one, reads as 1. `ak skills pin` refuses a version the kernel does not support. The error names the pack's version and the supported versions.

Within a version, the kernel only adds. It may add a tool, a field, or a file in the run dir. Renaming or removing anything bumps the version.

`supports` in the JSON lists the versions the kernel reads. Today it is `[1]`, since there is no earlier version. After a bump, the kernel also reads the version before its own.

The skill graph keeps its own `graph.version` inside contract 1. The verdict block keeps its own `schema`. Those version the data formats. `contract` versions the whole agreement.

## Layout

A pack is a git repo pinned by tag. The kernel reads:

- `registry.json`, in registry format 1 (`layout.registry_schema` in the JSON). Its `roles` map names the skills each role carries: `{"dev": {"skills": ["implement", ...]}}`.
- `skills/<name>/SKILL.md` for each skill a role names. If that dir is absent, the kernel uses `plugins/<plugin>/skills/<name>/SKILL.md`, with `<plugin>` from the skill's entry in the registry's `skills` list.

A legacy pack has no registry, or no `roles` in it. Each role then loads every skill under one plugin's `plugins/<plugin>/skills/`: `dev` from `factory-worker`, `review` from `factory-reviewer`, and `captain` from `factory-captain`.

Skill names use lowercase letters, digits, and hyphens. A name starts with a letter or a digit. Each `SKILL.md` needs YAML frontmatter with a `name` and a `description`.

A lane that loads a role gets a copy of that role's skill dirs in a plugin named `factory`. A Claude Code worker invokes `factory:<skill>`. Copilot CLI and `agy` workers use the bare skill name. Nothing else comes along: no hooks, agents, commands, or `.mcp.json`. The kernel refuses to build a role if a skill dir has a symlink on its path or inside it. It also refuses one that holds anything but dirs and regular files.

## Roles

A role is the set of skills one kind of agent loads.

| Role | Loaded by |
|---|---|
| `dev` | dev lanes |
| `review` | report and review lanes, by default |
| `review.pr` | a report lane the kernel starts on a followed PR's new head, when the pack has it. Otherwise `review` |
| `captain` | the captain. A report lane submitted with a captain skill also loads it |

A report lane submitted with a named skill loads the first role that carries it, in this order: `review`, `dev`, `captain`. Judge lanes load no pack.

Pinning requires the `dev` role. The `review` role is optional, but pinning checks it when the pack has one.

## Start contexts

A start context is what a run is doing. Dev and review lanes always have one. A report lane has one when it is on a PR or was submitted with a skill. The context picks the skill the run's prompt tells the worker to start with, when the lane's role carries it. A pack with a skill graph picks these skills with `entry.on` triggers:

| Context | Run | Triggers | Skill with no graph |
|---|---|---|---|
| `dev` | a dev lane outside a follow round | `clear_change` | `implement` |
| `dev.follow` | a dev lane's follow or steer round, or a retry of one | `pr_review_comments`, `pr_ci_failure`, `pr_conflict` (one per round kind) | `pr-fix` |
| `review` | the kernel's review of a lane's change | none: the default `done` move of the lane's `dev` start skill | `review` |
| `report.pr` | a report lane on a PR | `pr_review` | `review-pr` |
| `report` | a report lane submitted with a named skill | none: the captain names the skill | the named skill |

The kernel treats a start skill as absent if its frontmatter `name` differs from its dir, or if it sets `disable-model-invocation`. The run's prompt then names no start skill, and a report lane submitted with that skill is refused.

`ak skills pin` refuses a graph pack when:

- a trigger in the table starts no skill, or more than one
- the `dev` start skill has no default `done` move to a skill
- a start skill is missing from a role whose lanes load it

Pinning checks the `report.pr` start skill against each of `review.pr` and `review` that the pack has, since kernel-started PR reviews load `review.pr` and captain-submitted ones load `review`.

A follow round takes its kind's trigger. Review comments and steer rounds take `pr_review_comments`. Failed checks take `pr_ci_failure`. A conflict with the base takes `pr_conflict`. A round with several kinds takes the first kind in that order.

After a review asks for changes, a dev run before delivery takes the review skill's default `changes` move when the graph names one. Otherwise it takes the `dev` start skill.

A pack with no graph, or a graph version the kernel does not read, gets the "Skill with no graph" column. Each lane keeps the start skills it recorded at its first launch with a pack.

## Skill graph, version 1

`registry.json` can carry a skill graph. The top-level `graph` holds `version`, a loop cap `limit`, and `on_limit`. Each skill in the `skills` list can hold `entry` and a `next` list of moves:

```json
{"graph": {"version": 1, "limit": 4, "on_limit": "ask_user"},
 "skills": [{"name": "implement", "entry": {"on": ["clear_change"]},
             "next": [{"to": "review", "default": true}]}]}
```

The JSON Schema is in `graph.schema` of the JSON. Check a registry against it and against the two JSON rules in [Review verdict](#review-verdict): unique keys and integer literals.

With those rules, the schema accepts every registry the kernel reads and refuses every one `ak skills pin` refuses, except for the three pin rules in [Start contexts](#start-contexts). It is stricter than the kernel only on keys the kernel ignores, such as a repeated `job` key.

- No graph, a `null` graph, or a graph version from 2 to 1000 is fine. The kernel ignores it and keeps its own behavior.
- A move needs `to`: a skill, `end`, or `user`. `on` is the outcome that takes it. Absent, empty, or `null` means `done`. `when` is `delivered` or `undelivered`. Absent, empty, or `null` matches either state.
- `default: true` marks the move the kernel follows for that outcome and state. `guard: "user"` marks a move that needs the user's yes. A guarded move cannot be a `default`.
- `loop: true` marks a move that counts against a cap. The cap is the move's own `limit`, or else the graph's.
- A `limit` is a whole number of rounds from 0 to 1000. On the graph, absent, `null`, or 0 sets no cap. On a move, they fall back to the graph's cap. A graph `version` is a positive whole number, at most 1000.
- A key that matches one the kernel reads, ignoring case, must match it exactly. `Guard` is refused, not read as `guard`. So is a key the kernel reads written twice.
- `null` counts as absent, except for a move's `to` and the graph's `version`, which are required. `skills` items and `roles` values are objects or `null`.
- `on_limit`, on the graph or a move, allows only `ask_user`. That list is the kernel's, never the pack's. Pack data cannot pick an action that gets past a gate.

The kernel maps its own events onto three outcome words. `done` means a skill ends with no other outcome. `approve` and `changes` come from a review lane's `approve` and `request_changes` tools. The kernel reads `approve` and `changes` moves out of the graph's review skill. That skill is the `dev` start skill's default `done` move, or `review` for a pack with no graph.

## Worker tools

`worker_tools` in the JSON lists the tools each lane kind's worker gets. Each entry gives a tool's fields, each field's type, and whether it is required. The list comes from the worker MCP server's registration, so a new tool shows up there without a doc change.

- Dev and report lanes report with `progress`, `needs_decision`, `blocked`, `complete`, and `fail`. They keep notes with `remember` and read the captain's messages with `read_messages`. Only dev lanes get `ruling`.
- Review lanes get `progress`, `approve`, `request_changes`, and `blocked`. The `review.severities` entry lists the tools of a review lane whose reviewer gives each finding a severity. Its `request_changes` takes a `findings` list instead of text.
- A run on `agy`, which loads no plugin, also gets `skill`. It serves the run its own role's skills ([skills](skills.md)). `worker_tools` leaves it out, since a Claude Code or Copilot CLI run invokes skills through its own harness.

A skill that feature-detects a field should check the JSON, not the version.

## Captain tools

`captain_tools` lists the captain MCP server's tools, read from its registration. A captain-role skill may name any of them, such as `submit_task`, `add_todo`, or `pin_skills`.

## Review verdict

A PR review report holds exactly one typed verdict block, anywhere in the report. The kernel stores it, and the merge gate reads it.

- The block opens with a line of exactly three backticks and `json review-verdict`. It closes with a line of exactly three backticks. Other fenced blocks are never verdicts.
- The block is one JSON object with unique keys. Every number in it is an integer literal (`90`, never `90.0`). A JSON Schema cannot say either, so pack tooling checks them itself.
- The object matches schema 1, in `verdict.json_schema` of the JSON. An `approve` carries only `nit` findings, reviews at least one path, and leaves none unreviewed.
- `coverage` always holds both lists, `reviewed` and `unreviewed`, even when one is empty (`[]`). The kernel reads a list left out as empty, but a block that leaves one out does not match the schema.
- A finding's `where` is a path, `.`, `path:line`, or `path:start-end`. A number-like tail after the last colon, with no slash after it, must be a line from 1 to 999999999, or a range of them. So `a.go:0`, `a.go:12x`, and a ten-digit line are refused. `dir/a:b.go` is a path.
- White space around the whole `where` is ignored, Unicode spaces included. The schema cannot check that a range does not end before it starts, so the kernel does.
- `head_sha` is the PR head the kernel fetched for the review. Only the kernel can check that one.

The kernel's tests run every case of its verdict parser through the schema, and the two agree on each. A text value made only of white space, Unicode spaces such as U+00A0 included, counts as blank and is refused where text is required.

## Run dir

A skill may read its run's dir, `$AK_RUN_DIR` (`$AK_HOME/runs/<lane>/<run>`). It is read-only and best effort. A file may be missing, and a skill must work without it.

`run_dir` in the JSON lists the files:

- `prompt.md`: the run's brief, or a pointer to `brief.md`
- `brief.md`: a brief too long for the command line
- `pack/skills/<name>/SKILL.md`: the skills of the role the run loaded
- `checks.log`: output of the checks run on the run's work
- `pr/pr.json`, `pr/pr.diff`, `pr/review-comments.jsonl`, and `pr/errors.txt`: a report lane's PR, its diff, its review comments, and what the kernel could not read

## Stable CLI

`cli` in the JSON lists the `ak` commands and flags pack tooling, such as an eval harness, may call and expect to keep. A test checks that ak still has each of them.
