# Worker skills pack

Workers load no skills pack until you pin one. With no pin, a worker starts with your own Claude Code or Copilot CLI setup, and `ak show` prints `skills none`. Once you pin a tag, each launch builds a plugin for its lane's role from the pin and loads it in a worker home of its own. Dev lanes get the `dev` role. Report and review lanes get the `review` role when the pin has it, and older pins without it, including v0.1.0, still work: their report lanes use your own setup. Judge lanes load no pack.

## Pinning

```
ak skills pin v0.3.0
ak skills pin -repo https://github.com/you/your-fork v0.3.0
ak skills show
ak skills next plan
ak skills unpin
```

From chat, the captain tool `pin_skills` does the same. The default repo is https://github.com/venkatsowrirajan/software-factory-skills.

A pin resolves the tag to a commit, clones it to `$AK_HOME/skills/<tag>-<sha12>`, and checks that the `dev` role has skills, each with a `SKILL.md` that has a `name` and a `description`. A `review` role, if the pack has one, must pass the same checks. The pin is saved only if they pass. The kernel won't use a clone that has modified, untracked or ignored files in it, since workers load whatever is there. It refuses the launch and names the files, so move the dir aside and the next launch clones it again. A pin is also refused while a supervisor from an older ak is running, since that one would launch workers without the pack.

Each lane keeps the version it first launched with, as `tag@sha`. A later pin or an unpin changes only lanes that launch after it. A relaunch, retry or follow round of an older lane keeps its version, and if that clone is gone the kernel fetches the commit by its sha, so it works even after the tag is deleted. If the commit can't be fetched, the launch is refused with `skills <tag@sha7> unavailable`. `ak show` prints `skills <tag>@<sha7>` or `skills none`.

Claude Code and Copilot CLI load the pack as a plugin. `agy` loads no plugin, so the kernel serves an `agy` run its built plugin instead, through the worker `skill` tool and its command form, `ak worker skill NAME`. With no name it lists the role's skills, and `-path FILE` (`path` in the tool) reads a file the skill names. It serves only the run's own `<run>/pack`, so a dev run sees the dev role and a review run the review role, and it refuses a path that climbs out of the skill's dir, a symlink and anything but a regular file of up to 256 KiB. Claude Code and Copilot CLI runs don't get the tool.

What a pack must look like, and every kernel tool, file and format it may rely on, is in the [skills pack contract](pack-contract.md). `ak skills contract -json` prints it as data.

## The built plugin

A pack lists its roles in `registry.json`, and each role names its skills:

```
"roles": {"dev": {"skills": ["implement", "pr-fix", ...]}, "review": {...}, "captain": {...}}
```

Each launch copies the role's skill dirs into `<run>/pack/skills/<name>/` and writes a plugin manifest named `factory`, whatever the role. So a Claude Code worker invokes a skill as `factory:implement`, and a Copilot or `agy` worker as `implement`. Nothing else in the pack comes along: no hooks, agents, commands or `.mcp.json`. A symlink, or anything but a dir or a regular file, refuses the build. A pack with no roles in `registry.json` maps them to its plugins instead: `dev` to `factory-worker`, `review` to `factory-reviewer` and `captain` to `factory-captain`.

## The captain's skills

The captain doesn't get a built plugin. Its MCP server has a `skill` tool instead, which serves the pin's `captain` and `review` skills from the verified clone. With no name it lists them with their descriptions. A name loads the skill's `SKILL.md`, and `path` loads a file under the skill's dir, such as `references/questions.md`. Each result names the pack version it came from. With no pin, the tool says so and points at `pin_skills`. Skills served this way don't trigger from their descriptions, so the captain's own skill says when to call it.

The tool reads only the clone under `$AK_HOME/skills/`, never a worktree, so a worker can't plant a skill the captain then loads. It refuses an absolute path, a path that climbs out of the skill, a symlink, anything but a regular file, and a file over 256 KiB.

## What the worker is told to run

Workers rarely pick a skill nobody named, so the prompt names one. A lane with a pack gets a `## Skill` section after its task that says which skill to start with:

| Run | Skill |
|---|---|
| dev lane, outside a follow round | `implement` |
| dev lane, a follow or steer round, or a retry of one | `pr-fix` |
| the kernel's review of a lane's change | `review` |
| report lane on a PR | `review-pr` |
| report lane submitted with a skill | that skill |

A report lane can name its own start skill at submit: `submit_task` with `skill`, or `ak submit -kind report -skill clarify`. The kernel checks it against the pin before it queues the lane. The skill must be in the `review`, `dev` or `captain` role, and the model must be able to invoke it, since the worker is told to. With no pin, a skill is refused, and a lane whose pin is gone by launch refuses to launch rather than run without its skill. The lane loads the first of those roles that carries the skill, so a lane that names `clarify` loads the `captain` role and one that names `review-pr` keeps the `review` role. It keeps that role on a retry. A report lane with no skill loads the `review` role as before.

The section says the skill sets how to do the work, and the prompt still wins on the workspace, on what is data rather than instructions, and on how the worker reports. A review lane is told to run its skill at thorough depth and to report blocked rather than review without it. A review lane with no pack, or with a pack that lacks its review skill, doesn't launch at all. The review skill is the graph's, the dev start skill's default `done` move, or `review` for a pack with no graph ([checks and review](checks-and-review.md)).

The table is the kernel's built-in map, for a pack with no skill graph. A pack with a graph names the skills itself, by the `entry` triggers in its `registry.json` ([pack contract](pack-contract.md#start-contexts)). There a dev run after its review asked for changes starts with the review skill's default `changes` move, and a follow round starts with its kind's skill. A round of several kinds takes the review comments' skill, and the supervisor logs once per pack when another kind names a different one.

The kernel names a skill only when the built plugin has it and its `SKILL.md` doesn't set `disable-model-invocation`. Otherwise the lane gets no section. Each lane saves its map at its first launch, so a newer kernel or a new pin doesn't change a running lane.

A pack's `registry.json` can also carry a skill graph (`graph.version` 1): the moves out of each skill, keyed by the outcome it ends with, each skill's `entry` triggers, and a loop cap. The kernel takes its start skills and its default review round cap from that graph ([checks and review](checks-and-review.md#reviewer-rotation)). A graph version the kernel doesn't know is ignored. `ak skills pin` refuses a tag with a malformed version 1 graph, a start trigger that names no skill or more than one, a dev start skill with no default `done` move to a skill, a start skill missing from the role its lanes load, or a `contract` version the kernel doesn't support. A PR review's start skill (`report.pr`) is checked against both `review.pr` and `review`, since the kernel's PR reviews load `review.pr` when the pack has it and a PR report lane the captain submits loads `review`.

`ak skills next SKILL [OUTCOME]`, or `pin_skills` with `next` and `outcome` from chat, prints the moves the pinned graph takes after a skill ends with an outcome (`done` by default). Defaults come first. A move that needs the user's yes is marked `[needs user]`, and a loop shows its cap:

```
$ ak skills next diagnostic-reasoning
skills v0.4.0@1a2b3c4: after diagnostic-reasoning done
  user (default)
  implement [needs user]
```

It works in a worker run too, since it changes nothing. With no pin it prints `no skills pack pinned`.

After a review, `ak show` prints a `next` row and `show_lane` a `next skill:` line with the moves the graph in the lane's own pack takes from the last verdict, in the lane's delivery state. A clean review shows `end`. One that asked for changes shows the fix skill with the rounds used of the lane's cap, such as `implement (default) [review round 1 of 4], plan [needs user]`. A lane with no review yet, or a pack with no graph the kernel reads, shows none.

## Rulings

A dev worker that makes a call the task didn't settle records it with the `ruling` tool: what it chose, why, and what it costs if wrong. The pack's implement skill does this. A worker with no tool writes a `Ruling: what - why - cost` line in its report instead. A run can record 20. `ak show` and `show_lane` quote each ruling with its id.

`ak ruling undo ID`, or the captain tool `undo_ruling`, marks a ruling undone. It doesn't change the code. To change the call, steer the worker or retry the lane.

## Scorecard

```
ak scorecard
ak scorecard -since 7d -failures
ak scorecard -json
```

The scorecard groups dev lanes by the skills version they loaded (`none` with no pack) and shows, per version:

- first pass: lanes whose first check passed, out of lanes whose checks ran.
- blocking/PR: blocking findings from review, per lane that reached a PR.
- rounds/merge: follow rounds per merged PR.
- questions/PR: questions the worker asked, per lane that reached a PR.
- rulings and undone: rulings the workers made, and how many you undid.

`-failures` lists each lane that went wrong, with the failed check, findings, questions or undone rulings quoted. A second table counts report and review lanes by version. Each review lane takes the pin at its own first run, so its version can differ from its dev lane's. Compare reviewer versions before blaming the worker pack for a change in blocking/PR. From chat, the captain tool `scorecard` does the same.

An Attention section follows, for the same window. It counts how often your answer or a stand-in for you overrode a kernel safeguard, each as `n/d (p%)`:

- review-limit questions answered ship anyway, diff-size questions answered deliver anyway, and no-checks questions answered deliver without checks, each out of those asked.
- worker questions the judge answered, out of all answered.
- judge `proceed` verdicts applied at a model tier rather than by a rule, out of all applied.
- away actions that were `decide` judgement calls, out of all away actions.

It then shows the p50 and p90 time from an attention item being recorded to it clearing, per group (blocking, ready, housekeeping). Items recorded before this measure existed are left out. Human review minutes per PR print as "not measured", since the kernel can't see them. `-json` carries the same numbers under `attention`.

## Mining failures into skill fixes

```
ak mine -repo ~/git/software-factory-skills
ak mine -repo software-factory-skills -since 30d -n
```

`ak mine` turns the lanes `ak scorecard -failures` lists into fix lanes on the skills repo. It groups each lane's evidence under the worker skill it names, or `unattributed`, and submits one PR lane per skill, titled `mine: <skill>: <n> lanes`. The brief asks for the smallest skill change plus an eval task under `evals/tasks` that fails without it and passes with it. The lanes get the usual checks and review, and nothing merges on its own.

The store remembers each piece of evidence it sent, so a run sends only new evidence, and a new finding on an old lane still gets sent. Each run looks back 7 days before its last mark (`-lookback`), since an old lane can go wrong later. `-n` prints the briefs and submits nothing. `ak mine -import FILE` reads the `.mine-mark` file the pack's old `tools/mine` kept.

## Worker homes

A worker with a pack runs in a home shared by all workers and separate from yours: `$AK_HOME/worker-home/copilot` as `COPILOT_HOME`, or `$AK_HOME/worker-home/claude` as `CLAUDE_CONFIG_DIR`. Your plugins, MCP servers, hooks and personal skills stay out, and so do the worktree's own skills. If your own home is the worker home by another path, the launch is refused and your files aren't touched.

A Copilot worker gets its plugin with `--plugin-dir`. The kernel copies your stored login and a few settings such as `model` and `effortLevel` into the worker home on each launch. It turns off Copilot's built-in skills by name and ignores the `.github/skills`, `.agents/skills`, `.claude/skills` and `~/.agents/skills` dirs. A new built-in skill in a later Copilot shows up until it's added to that list. Copilot's memory belongs to the GitHub account, so a separate home doesn't keep it out.

A Claude Code worker runs with `--setting-sources user --plugin-dir <run>/pack`, with bundled skills turned off. That keeps out the worktree's `.claude/settings.json` and project skills, but not its `CLAUDE.md`. The kernel copies your onboarding answers into the worker home, and workspace trust for the worktree goes there, not into yours.

### Which logins reach a pinned Claude worker

A pinned Claude worker gets your login variables like any worker, but not your config dir. So a login held in variables works and a stored one doesn't.

| Login | Isolated config dir | How we know |
|---|---|---|
| `ANTHROPIC_AUTH_TOKEN` with `ANTHROPIC_BASE_URL` | works | tried |
| `ANTHROPIC_API_KEY` | works, with the "use this API key?" answer copied in | tried |
| `AK_CLAUDE=<your launcher>` | works, if it sets `ANTHROPIC_API_KEY` | tried |
| `CLAUDE_CODE_OAUTH_TOKEN` from `claude setup-token` | expected to work | not tried, it's a variable |
| Bedrock, Vertex, Foundry (`CLAUDE_CODE_USE_*`) | expected to work | not tried, they're variables |
| `claude /login` (`.credentials.json` or the keychain) | doesn't reach it | the refresh token rotates, so the kernel doesn't copy it |
| `apiKeyHelper` or `env` in your `settings.json` | doesn't reach it | the worker home doesn't copy those settings |

Before it launches a lane with a pack, the kernel runs `claude auth status --json` against a seeded scratch config dir with the worker's variables. If that finds no login, the launch is refused with `worker not logged in: a lane with the skills pack runs Claude Code in a config dir of its own...`, and `ak doctor` and `check_setup` show a `worker login (skills)` failure. There are two fixes: a login in variables (`CLAUDE_CODE_OAUTH_TOKEN` from `claude setup-token`, an API key, a proxy token or a cloud provider), or `ak skills unpin`, after which new lanes use your stored login with no pack.
