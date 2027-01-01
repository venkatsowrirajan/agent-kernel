# Worker skills pack

A skills pack is a set of skills, the instructions workers follow, grouped into roles. Pin a pack and each worker loads the skills for its lane's role. With no pin, workers load no pack and start with your own Claude Code or Copilot CLI setup, and `ak show` prints `skills none`.

## Which role a lane loads

- Dev lanes load the `dev` role.
- Report and review lanes load the `review` role.
- A PR review the kernel starts on a followed PR loads `review.pr` when the pack has it, and `review` when it doesn't.
- Judge and `muse` lanes load no pack. The `muse` harness cannot load one.

A pack may have no `review` role. Report lanes then use your own setup, and review lanes do not launch.

## Pinning

```
ak skills pin v0.3.0
ak skills pin -repo https://github.com/you/your-fork v0.3.0
ak skills pin -repo https://github.com/you/monorepo -path apps/factory pack-v0.6.0
ak skills show
ak skills next plan
ak skills unpin
```

From chat, use the captain tool `pin_skills`. The default repo is https://github.com/venkatsowrirajan/software-factory-skills.

With a pin, `ak skills show` prints the pin, clone dir, and a `contract:` line.
With no pin, it prints `skills: none pinned` and no contract line.

### A pack in a dir of its repo

A pack can live in a dir of its repo, not at its root. Name the dir with `-path` (`path` in `pin_skills`).
The kernel then reads `registry.json` and the skills from that dir, and `ak skills show` prints `from <repo>, dir apps/factory`.
With no path, the pack is the repo's root, as before.

The path is plain names joined by `/`, such as `apps/factory`.
A pin refuses `..`, a leading or trailing `/`, and a name that starts with a dot.
It also refuses a path that isn't in the tag, isn't a dir, or goes through a symlink.
Each launch checks the path again, so a worker never loads from outside the pinned dir.

### What pinning checks

The tag resolves to a commit, cloned to `$AK_HOME/skills/<tag>-<sha12>`.
The whole repo is cloned, but a worker gets only its role's skills.
The pin saves only if all checks pass:

- `dev` has skills, each `SKILL.md` with `name` and `description`.
- `review`, if present, passes the same check. `captain` is not checked.
- The contract version is supported. The skill graph, if any, is well formed.

### Refusals

- **Dirty clone:** a launch is refused when the clone has modified, untracked or ignored files, since workers load whatever is there. The error names up to three. Move the dir aside and the next launch clones it again.
- **Older supervisor:** pinning is refused while an older `ak` supervisor runs. Restart it with this `ak`, then pin again.
- **Supervisor without paths:** a pin with a path is refused while a supervisor from an `ak` that predates paths runs, since it would load the repo's root. Such an `ak` also can't start supervising while a pin or an open lane names a path.

### Which version a lane keeps

A lane keeps its first-launch version (`tag@sha`), with its repo and path, through retries and follow rounds. New pins affect only new lanes.
A missing clone is fetched by sha, even if the tag is deleted.
If unfetchable, launch is refused: `skills <tag@sha7> unavailable: <reason>`.
`ak show` prints `skills <tag>@<sha7>` or `skills none`.

### How each harness loads the pack

Claude Code and Copilot CLI load the pack as a plugin. `agy` cannot, so it gets the worker `skill` tool, or `ak worker skill NAME`:

- With no name, it lists the role's skills.
- With `-path FILE`, it reads a file the skill names.
- It serves only the run's own role.

Claude Code and Copilot CLI runs do not get this tool.

Pack layout and author rules: [skills pack contract](pack-contract.md).
`ak skills contract -json` prints the contract as data.

## The built plugin

Each launch builds a plugin named `factory` from the role's skills.
Claude Code invokes `factory:implement`. Copilot and `agy` invoke `implement`.
Build and role-mapping rules: [pack contract](pack-contract.md#roles).

A pack with no roles in `registry.json`, such as v0.1.0 or v0.2.0, can't be pinned. The error names the oldest contract this kernel supports, which is contract 1 with a `roles` map.

## The captain's skills

The captain gets no plugin. Its MCP `skill` tool serves the pin's `captain` and `review` skills from the verified clone:

- With no name, it lists them.
- A name loads the skill's `SKILL.md`.
- `path` loads a file under the skill.

Each result names the pack version. With no pin, the tool points at `pin_skills`. Skills served this way do not trigger from their descriptions. The tool reads only `$AK_HOME/skills/`, never a worktree, so a worker cannot plant a skill the captain loads.

This tool and the `agy` worker tool refuse a path that climbs out of the skill's dir, a symlink, and anything but a regular file of up to 256 KiB.

## What the worker is told to run

Workers rarely pick an unnamed skill, so the prompt names one in a `## Skill` section:

| Run | Skill |
|---|---|
| dev, outside a follow round | `implement` |
| dev, follow or steer round, or retry of one | `pr-fix` |
| kernel review of a lane's change | `review` |
| report on a PR | `review-pr` |
| report submitted with a skill | that skill |
| report, no PR, no skill | none |

The skill sets how to work. The prompt wins on workspace, data versus instructions, and reporting.

### Overrides and refusals

- A report lane can name its start skill at submit: `submit_task` with `skill`, or `ak submit -kind report -skill clarify`. That skill wins over the PR row.
- The kernel checks the skill before it queues the lane. It must be in the `review`, `dev` or `captain` role, and the model must be able to invoke it.
- With no pin, a named skill is refused. If the pin is gone by launch, the lane refuses to launch.
- The lane loads the first role that carries the skill, and keeps it on a retry. `clarify` loads `captain`, and `review-pr` loads `review`. A report lane with no skill loads `review`.
- A review lane always runs a review skill, at thorough depth, or reports blocked. With no pack, or no review skill in it, the lane does not launch.
- The kernel names a skill only when the built plugin has it, its `name` matches, and it does not set `disable-model-invocation`. Otherwise the prompt has no `## Skill` section.

### Packs with a skill graph

The table is the built-in map when a pack has no graph.
With a graph, `entry` triggers name start skills ([pack contract](pack-contract.md#start-contexts)):

- A review lane runs the dev start skill's default `done` move. With no graph, it runs `review` ([checks and review](checks-and-review.md)).
- A dev run after a review that asked for changes starts with the review skill's default `changes` move.
- A follow round starts with its kind's skill. A round of several kinds takes the first, in the order review comments, CI, conflict.
- The kernel takes start skills and its default review round cap from the graph. It ignores a graph version it does not know and uses the built-in map.

Pinning refuses a malformed graph or an unsupported contract. For the details, see the [pack contract](pack-contract.md#skill-graph-version-1).

### Seeing the next moves

`ak skills next SKILL [OUTCOME]` prints the moves after a skill, defaults first. The outcome defaults to `done`.
A move that needs your yes is marked `[needs user]`, and one that needs a lane state is marked `[when <state>]`. A loop shows its cap. From chat, use `pin_skills` with `next`.
With no pin, it prints `skills: no skills pack pinned, so there is no skill graph to read.`
After a review, `ak show` prints a `next` row and `show_lane` a `next skill:` line. A clean review shows `end`. One that asked for changes shows the fix skill and the rounds used, such as `implement (default) [review round 1 of 4], plan [needs user]`.

## Rulings

A dev worker records a call the task did not settle with the `ruling` tool: what it chose, why, and the cost if wrong. A run can record 20. `ak show` and `show_lane` quote each ruling with its id.

`ak ruling undo ID`, or the captain tool `undo_ruling`, marks a ruling undone. It changes no code. To change the call, steer the worker or retry the lane.

## Scorecard

```
ak scorecard
ak scorecard -since 7d -failures
ak scorecard -json
```

From chat, the captain tool `scorecard` does the same. It groups dev lanes by the skills version they loaded, with lanes that had no pack under `none`. It covers all time, or the lanes created in the `-since` window.

| Measure | Meaning |
|---|---|
| first pass | first check passed, of lanes checked |
| blocking/PR | blocking findings per lane reaching a PR |
| rounds/merge | follow rounds per merged PR |
| questions/PR | worker questions per lane reaching a PR |
| rulings, undone | rulings made, and undone |

A ratio shows `-` when there is nothing to divide by. `-failures` lists each lane that went wrong, with what went wrong quoted. A lane needs no PR to be listed.

A second table counts report and review lanes by version. Each review lane takes the pin at its own first run, so its version can differ from its dev lane's. Compare reviewer versions before you blame the worker pack.

### Attention

An Attention section follows, for the same window. It counts how often an answer from you or a stand-in overrode a kernel safeguard, each as `n/d (p%)`:

- review-limit questions answered ship anyway, diff-size questions answered deliver anyway, and no-checks questions answered deliver without checks, each out of those asked
- worker questions the judge answered, out of all answered
- judge `proceed` verdicts applied at a model tier rather than by a rule, out of all applied
- away actions that were `decide` calls, out of all away actions

It also shows the p50 and p90 wait for the blocking, ready and housekeeping groups, from an item being recorded to it clearing. Human review minutes print "not measured", since the kernel cannot see them. `-json` carries the same numbers under `attention`.

### Skills used

`ak metrics -skills` counts each skill call, and the calls that failed, per skill, lane kind and harness ([cli](cli.md#metrics)). From chat, the captain's `metrics` tool with `skills` does the same.

The kernel reads skill use from each run's transcript after the run ends. Workers never call review-core. The review skills tell them to read its `SKILL.md`, and a successful read counts as a use. The worker can write its own transcript, so treat the counts as its own report, not proof.

## Mining failures into skill fixes

```
ak mine -repo ~/git/software-factory-skills
ak mine -repo software-factory-skills -since 30d -n
```

`ak mine` turns failed lanes into fix lanes on the skills repo, one PR lane per skill. Evidence that names no skill goes to `unattributed`. Each brief asks for the smallest fix plus an eval that fails before it and passes after. Nothing merges on its own.

`ak mine` keeps a mark, the time its last run started. A run looks at lanes created from 7 days before the mark. `-lookback` changes that span, and `-since` sets the start directly. It sends only evidence it hasn't sent before, and forgets sent evidence after 90 days. `-n` prints the briefs, submits nothing and leaves the mark alone.

## Worker homes

Claude Code and Copilot workers with a pack share a worker home, separate from yours. Claude Code uses `$AK_HOME/worker-home/claude` as `CLAUDE_CONFIG_DIR`, and Copilot uses `$AK_HOME/worker-home/copilot` as `COPILOT_HOME`. Your plugins, MCP servers, hooks and personal skills stay out, and so do the worktree's own skills. If your own home is the worker home by another path, the launch is refused. `agy` gets no worker home.

- **Copilot:** your stored login and some settings are copied in. Built-in skills are disabled by name. Copilot's memory belongs to the GitHub account, so a separate home does not keep it out.
- **Claude Code:** worktree settings and project skills stay out. `CLAUDE.md` does not.

### Which logins reach a pinned Claude worker

A pinned Claude worker gets your login variables, not your config dir. So a login held in variables works, and a stored one does not.

| Login | Works |
|---|---|
| `ANTHROPIC_AUTH_TOKEN` + `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY`, `AK_CLAUDE` setting a key | yes |
| `CLAUDE_CODE_OAUTH_TOKEN`, Bedrock, Vertex, Foundry | expected, not tried |
| `claude /login`, `apiKeyHelper` or `env` in settings | no |

The logins in the first row were tried with a real worker.

Before it launches a lane with a pack, the kernel checks the worker's login. If it finds none, the launch is refused with `worker not logged in: …`, and `ak doctor` and `check_setup` show a `worker login (skills)` failure. There are two fixes: give workers a login in variables, such as `CLAUDE_CODE_OAUTH_TOKEN` from `claude setup-token`, or run `ak skills unpin` so new lanes use your stored login with no pack.
