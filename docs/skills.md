# Worker skills pack

Pin a skills pack and each worker loads the skills for its role. With no pin, a worker loads no pack. It starts with your own Claude Code or Copilot CLI setup, and `ak show` prints `skills none`.

With a pin, each launch builds a plugin for the lane's role. Dev lanes get the `dev` role. Report and review lanes get the `review` role. A PR review the kernel starts on a followed PR gets the `review.pr` role when the pack has it, and the `review` role when it does not. Judge lanes load no pack. A `muse` worker loads no pack either, since that harness cannot load one.

An older pin may have no `review` role, as v0.1.0 has none. With such a pin, report lanes use your own setup, and review lanes do not launch, since a review needs its review skill.

## Pinning

```
ak skills pin v0.3.0
ak skills pin -repo https://github.com/you/your-fork v0.3.0
ak skills show
ak skills next plan
ak skills unpin
```

From chat, the captain tool `pin_skills` does the same. The default repo is https://github.com/venkatsowrirajan/software-factory-skills. `ak skills show` prints the pin, its clone dir and the contract version this kernel publishes:

```
skills: v0.3.0@1a2b3c4 from https://github.com/venkatsowrirajan/software-factory-skills
clone: /home/you/.agent-kernel/skills/v0.3.0-1a2b3c4d5e6f
contract: this kernel publishes skills pack contract 1 (ak skills contract)
```

A pin resolves the tag to a commit and clones that commit to `$AK_HOME/skills/<tag>-<sha12>`. It then checks the pack, and saves the pin only if every check passes:

- The `dev` role has skills, and each has a `SKILL.md` with a `name` and a `description`.
- A `review` role, when the pack has one, passes the same check.
- The pack's contract version is one this kernel supports.
- The skill graph, if the pack has one, is well formed (see below).

The pin does not check the `captain` role.

The kernel will not use a clone with modified, untracked or ignored files in it, since workers load whatever is there. It refuses the launch and names up to three of the files, then counts the rest. To fix it, move the dir aside, and the next launch clones it again.

A pin is also refused while a supervisor from an older `ak` is running, since that supervisor cannot load the pack. Restart the supervisor with this `ak`, then pin again.

Each lane keeps the version it first launched with, as `tag@sha`. A later pin or an unpin changes only lanes that launch after it. A relaunch, a retry or a follow round keeps the lane's version. If that clone is gone, the kernel fetches the commit by its sha. That works even after the tag is deleted. If the commit cannot be fetched, the launch is refused with `skills <tag@sha7> unavailable: <reason>`. `ak show` prints `skills <tag>@<sha7>` or `skills none`.

Claude Code and Copilot CLI load the pack as a plugin. `agy` cannot, so the kernel serves an `agy` run its built plugin through the worker `skill` tool, or its command form `ak worker skill NAME`:

- With no name, the tool lists the role's skills.
- With `-path FILE` (`path` in the tool), it reads a file the skill names.
- It serves only the run's own `<run>/pack`, so a dev run sees the `dev` role and a review run the `review` role.
- It refuses a path that climbs out of the skill's dir, a symlink, and anything but a regular file of up to 256 KiB.

Claude Code and Copilot CLI runs do not get this tool.

What a pack must look like is in the [skills pack contract](pack-contract.md). That page also lists every kernel tool, file and format a pack may rely on. `ak skills contract -json` prints the contract as data.

## The built plugin

A pack lists its roles in `registry.json`. Each role names its skills:

```
"roles": {"dev": {"skills": ["implement", "pr-fix", ...]}, "review": {...}, "review.pr": {...}, "captain": {...}}
```

Each launch copies the role's skill dirs into `<run>/pack/skills/<name>/`. It writes a plugin manifest named `factory`, whatever the role. So a Claude Code worker invokes a skill as `factory:implement`. A Copilot or `agy` worker invokes it as `implement`.

Nothing else in the pack comes along: no hooks, agents, commands or `.mcp.json`. A symlink, or anything that is not a dir or a regular file, stops the build.

A pack with no roles in `registry.json` maps roles to its plugins instead. `dev` maps to `factory-worker`. `review` maps to `factory-reviewer`. `captain` maps to `factory-captain`. Such a pack has no `review.pr` role.

## The captain's skills

The captain gets no built plugin. Its MCP server has a `skill` tool instead. The tool serves the pin's `captain` and `review` skills from the verified clone. With no name, it lists them with their descriptions. A name loads the skill's `SKILL.md`. A `path` loads a file under the skill's dir, such as `references/questions.md`. Each result names the pack version it came from.

With no pin, the tool says so. It points at `pin_skills`. Skills served this way do not trigger from their descriptions. The captain's own skill says when to call the tool.

The tool reads only the clone under `$AK_HOME/skills/`. It never reads a worktree. So a worker cannot plant a skill the captain then loads. It refuses an absolute path, a path that climbs out of the skill, a symlink, anything but a regular file, and a file over 256 KiB.

## What the worker is told to run

Workers rarely pick a skill nobody named, so the prompt names one. A lane with a pack and a start skill gets a `## Skill` section after its task. It says which skill to start with:

| Run | Skill |
|---|---|
| dev lane, outside a follow round | `implement` |
| dev lane, a follow or steer round, or a retry of one | `pr-fix` |
| the kernel's review of a lane's change | `review` |
| report lane on a PR | `review-pr` |
| report lane submitted with a skill | that skill |
| report lane with no PR and no skill | none |

A report lane can name its own start skill at submit. Use `submit_task` with `skill`, or `ak submit -kind report -skill clarify`. That skill wins over the PR row above. The kernel checks it against the pin before it queues the lane. The skill must be in the `review`, `dev` or `captain` role. The model must be able to invoke it, since the worker is told to. With no pin, a skill is refused. A lane whose pin is gone by launch refuses to launch. It does not run without its skill.

The lane loads the first of those roles that carries the skill. A lane that names `clarify` loads the `captain` role. A lane that names `review-pr` keeps the `review` role. It keeps that role on a retry. A report lane with no skill loads the `review` role.

The section says the skill sets how to do the work. The prompt still wins on the workspace, on what is data rather than instructions, and on how the worker reports.

Every review lane runs a review skill. With a skill graph, that is the dev start skill's default `done` move. With no graph, it is `review` ([checks and review](checks-and-review.md)). The lane is told to run the skill at thorough depth, and to report blocked rather than review without it. A review lane does not launch if it has no pack, or if its pack lacks the review skill.

The table above is the kernel's built-in map, for a pack with no skill graph. A pack with a graph names its own start skills through the `entry` triggers in its `registry.json` ([pack contract](pack-contract.md#start-contexts)). With a graph:

- A dev run after a review that asked for changes starts with the review skill's default `changes` move.
- A follow round starts with its kind's skill. A round of several kinds takes the first kind's skill, in the order review comments, CI, conflict. The supervisor logs once per pack when another kind in the round names a different skill.

The kernel names a skill only when the built plugin has it. Its `SKILL.md` must have a matching `name` and must not set `disable-model-invocation`. Otherwise the lane gets no section. Each lane saves its map at its first launch. A newer kernel or a new pin does not change a running lane.

A pack's `registry.json` can also carry a skill graph, at `graph.version` 1. The graph holds:

- the moves out of each skill, keyed by the outcome it ends with
- each skill's `entry` triggers
- a loop cap

The kernel takes its start skills and its default review round cap from the graph ([checks and review](checks-and-review.md#reviewer-rotation)). It ignores a graph version it does not know, and uses the built-in map instead.

`ak skills pin` refuses a pack with:

- a malformed version 1 graph
- a start trigger that names no skill, or more than one
- a dev start skill with no default `done` move to a skill
- a start skill missing from the role its lanes load
- a `contract` version the kernel does not support

A PR review's start skill (`report.pr`) must be in both `review.pr` and `review`, when the pack has them. The kernel's own PR reviews load `review.pr` when it exists, but a PR report lane the captain submits loads `review`.

`ak skills next SKILL [OUTCOME]` prints the moves after a skill. From chat, `pin_skills` with `next` and `outcome` does the same. The outcome defaults to `done`. Defaults come first. A move that needs the user's yes is marked `[needs user]`. A move that needs a lane state is marked `[when <state>]`. A loop shows its cap and what happens at the cap:

```
$ ak skills next diagnostic-reasoning
skills v0.4.0@1a2b3c4: after diagnostic-reasoning done
  user (default)
  implement [needs user]
```

It works in a worker run too, since it changes nothing. With no pin, it prints `skills: no skills pack pinned, so there is no skill graph to read.`

After a review, `ak show` prints a `next` row and `show_lane` a `next skill:` line. Each lists the moves the graph in the lane's own pack takes from the last verdict, for the lane's current delivery state. A clean review shows `end`. A review that asked for changes shows the fix skill and the review rounds used of the lane's cap, such as `implement (default) [review round 1 of 4], plan [needs user]`. Neither shows anything before the first review, or when the lane's pack has no graph the kernel reads.

## Rulings

A dev worker sometimes makes a call the task did not settle. It records that call with the `ruling` tool. It records what it chose, why, and what it costs if wrong. The pack's implement skill does this. A worker with no tool writes a line in its report instead: `Ruling: what - why - cost`. A run can record 20 rulings. `ak show` and `show_lane` quote each ruling with its id.

`ak ruling undo ID` marks a ruling undone. The captain tool `undo_ruling` does the same. Undo does not change the code. To change the call, steer the worker or retry the lane.

## Scorecard

```
ak scorecard
ak scorecard -since 7d -failures
ak scorecard -json
```

From chat, the captain tool `scorecard` does the same.

The scorecard groups dev lanes by the skills version they loaded. Lanes with no pack group under `none`. With no `-since`, it covers all time. With `-since`, it covers lanes created in that window. Per version, it shows:

- first pass: lanes whose first check passed, out of lanes whose checks ran.
- blocking/PR: blocking findings from review, per lane that reached a PR.
- rounds/merge: follow rounds per merged PR.
- questions/PR: questions the worker asked, per lane that reached a PR.
- rulings and undone: rulings the workers made, and how many you undid.

A ratio shows as `-` when there was nothing to divide by.

`-failures` lists each lane that went wrong, with its failed check, findings, questions or undone rulings quoted. A lane needs no PR to be listed.

A second table counts report and review lanes by version. Each review lane takes the pin at its own first run, so its version can differ from its dev lane's. Compare reviewer versions before you blame the worker pack for a change in blocking/PR.

An Attention section follows, for the same window. It counts how often your answer, or a stand-in for you, overrode a kernel safeguard. Each count shows as `n/d (p%)`:

- review-limit questions answered ship anyway, diff-size questions answered deliver anyway, and no-checks questions answered deliver without checks, each out of those asked.
- worker questions the judge answered, out of all answered.
- judge `proceed` verdicts applied at a model tier rather than by a rule, out of all applied.
- away actions that were `decide` judgement calls, out of all away actions.

It then shows the p50 and p90 wait per group. The groups are blocking, ready and housekeeping. The wait runs from an attention item being recorded to it clearing. Items recorded before this measure existed are left out. Human review minutes per PR print as "not measured". The kernel cannot see them. `-json` carries the same numbers under `attention`.

### Skills used

To see which skills runs actually used, run `ak metrics -skills`. It counts each skill call, and the calls that failed, per skill, lane kind and harness ([cli](cli.md#metrics)). From chat, the captain's `metrics` tool with `skills` does the same.

The kernel reads skill use from each run's transcript after the run ends. One skill, review-core, is never called: the review skills tell the worker to read its `SKILL.md` instead. A successful read of that file counts as a use. The worker can write its own transcript, so treat the counts as its own report, not proof.

## Mining failures into skill fixes

```
ak mine -repo ~/git/software-factory-skills
ak mine -repo software-factory-skills -since 30d -n
```

`ak mine` turns failed lanes into fix lanes on the skills repo. It reads the lanes `ak scorecard -failures` lists. It groups each lane's evidence under the worker skill it names. Evidence that names no skill groups under `unattributed`. It submits one PR lane per skill, titled `mine: <skill>: <n> lanes`. The brief asks for the smallest skill change. It also asks for an eval task under `evals/tasks`. The eval must fail without the change and pass with it. The lanes get the usual checks and review. Nothing merges on its own.

`ak mine` keeps a mark: the time its last run started. By default a run looks at lanes created from 7 days before the mark, since an old lane can go wrong later. `-lookback` changes that span, and `-since` sets the window's start directly instead. The store remembers each piece of evidence it sent, so a run sends only new evidence, while a new finding on an old lane still gets sent. It forgets sent evidence 90 days after a run last saw it. `-n` prints the briefs, submits nothing and leaves the mark where it was. `ak mine -import FILE` reads the `.mine-mark` file the pack's old `tools/mine` kept.

## Worker homes

A Claude Code or Copilot worker with a pack runs in a worker home. All such workers share it. It is separate from yours. Copilot uses `$AK_HOME/worker-home/copilot` as `COPILOT_HOME`. Claude Code uses `$AK_HOME/worker-home/claude` as `CLAUDE_CONFIG_DIR`. Your plugins, MCP servers, hooks and personal skills stay out. The worktree's own skills stay out too. If your own home is the worker home by another path, the launch is refused. Your files are not touched. An `agy` worker gets no worker home. The kernel serves its pack through the `skill` tool instead.

A Copilot worker gets its plugin with `--plugin-dir`. On each launch, the kernel copies your stored login into the worker home. It also copies a few settings, such as `model` and `effortLevel`. It turns off Copilot's built-in skills by name. It ignores the `.github/skills`, `.agents/skills`, `.claude/skills` and `~/.agents/skills` dirs. A new built-in skill in a later Copilot shows up until it is added to that list. Copilot's memory belongs to the GitHub account. A separate home does not keep it out.

A Claude Code worker runs with `--setting-sources user --plugin-dir <run>/pack`. Bundled skills are turned off. That keeps out the worktree's `.claude/settings.json` and project skills. It does not keep out the worktree's `CLAUDE.md`. The kernel copies your onboarding answers into the worker home. Workspace trust for the worktree goes there too, not into your home.

### Which logins reach a pinned Claude worker

A pinned Claude worker gets your login variables, like any worker. It does not get your config dir. So a login held in variables works. A stored one does not.

| Login | Isolated config dir | How we know |
|---|---|---|
| `ANTHROPIC_AUTH_TOKEN` with `ANTHROPIC_BASE_URL` | works | tried |
| `ANTHROPIC_API_KEY` | works, with the "use this API key?" answer copied in | tried |
| `AK_CLAUDE=<your launcher>` | works, if it sets `ANTHROPIC_API_KEY` | tried |
| `CLAUDE_CODE_OAUTH_TOKEN` from `claude setup-token` | expected to work | not tried, it's a variable |
| Bedrock, Vertex, Foundry (`CLAUDE_CODE_USE_*`) | expected to work | not tried, they're variables |
| `claude /login` (`.credentials.json` or the keychain) | doesn't reach it | the refresh token rotates, so the kernel doesn't copy it |
| `apiKeyHelper` or `env` in your `settings.json` | doesn't reach it | the worker home doesn't copy those settings |

Before it launches a lane with a pack, the kernel checks the login. It runs `claude auth status --json` against a seeded scratch config dir. It uses the worker's variables. If that finds no login, the launch is refused. The error starts `worker not logged in: a lane with the skills pack runs Claude Code in a config dir of its own...`. `ak doctor` and `check_setup` show a `worker login (skills)` failure.

There are two fixes. Give workers a login in variables. That can be `CLAUDE_CODE_OAUTH_TOKEN` from `claude setup-token`, an API key, a proxy token or a cloud provider. Or run `ak skills unpin`. New lanes then use your stored login, with no pack.
