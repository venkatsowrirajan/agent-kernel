# Judge lane

**Status:** steps 1 to 3 of the [rollout](#rollout) are built, without `override_verdict`, `audit_sample` or the outcome check that skips the cheap tier. Step 4 is half done: the forge poller reads PRs and raises items, but no verdict acts after delivery yet. Step 5 is deferred. Tracked in [#187](https://github.com/venkatsowrirajan/agent-kernel/issues/187). [Checks and review](../checks-and-review.md#the-judge) says what the kernel does today, and it wins where the two disagree.

Some events don't fit the kernel's rules, and someone has to read prose and decide what happens next. A review on the PR says "nothing blocking, 2 should-fix, 11 nits". A PR goes red on a test that's known to flake. A worker flagged as stuck is actually busy with the message it was just sent.

The judge lane takes those calls. It's a short-lived lane that returns a typed verdict, the same way review does, and the kernel checks the verdict against hard rules before it acts. If the decision doesn't resolve, the kernel does what it would have done without a judge. Each decision class picks its own model: a rule goes first, a cheap model takes routine cases and a stronger one sees only the odd ones. So the kernel is a hybrid now, plain Go plus a model for the corner cases, and the model always sits behind hard rules, tier floors, tripwires and fallbacks.

## Decision classes

Each decision is a `kernel.decide` event. Its payload has the class, the lane, the head and an occurrence, which comes from the event that raised it, so a retry carries the same one. The dedup key is `decide:<class>:<lane>:<occurrence>`, so a retried event never asks twice.

| Class | Raised by | Occurrence | The judge gets | Without a judge |
|---|---|---|---|---|
| `review_done` | a review lane ends with `request_changes`, or (step 4) new forge feedback on the lane's PR, from anyone, grouped per poll | the review lane, or `forge:<PR head>:<highest review id in the group>` | the task, the findings with their severities (quoted), the diff (quoted and size-capped), rounds used so far | changes returns the lane. A forge review isn't seen |
| `ci_red` | the poller sees a failed check on the lane's PR | the head, the failed `push` run's id and its `run_attempt` | each failed `push` run's job names and log tail (quoted), whether the same job failed on the base branch recently, the repo's known flakes | not seen |
| `ci_green` | the poller sees the lane's PR go green while it matches its delivery, with no changes request rule 2 counts | the head | the checks that count, the PR's forge reviews (quoted), whether the reviewer approved this head or a judge sent it on | not seen |
| `merge_conflict` | the poller finds the PR no longer merges cleanly into its base | the head | the lane's base branch and commit, the conflicting paths (quoted) | not seen |
| `worker_stuck` | an idle check is about to nudge or park, or the tick sees a run turn busy-stale | the idle check's timer key, or `<run>:<last activity>` for busy-stale | the screen capture (quoted), the hook timeline, the last progress note, unread messages | nudge, nudge, park. Busy-stale is only reported |
| `worker_question` | `needs_decision` | the decision's id | the question, options and recommendation (quoted), the task, memory notes, and the user's away instructions (quoted as the user's words) | parks for the captain |
| `side_finding` | a worker reports a problem outside its task (an optional field on `complete`) | the run and the finding's index | the finding (quoted), the task, open issue titles if the poller has them | no channel |

Rule 10's cases (see [Hard rules](#hard-rules)) use the occurrence `r10:<PR head>:<lane head>`, so they never share a key with a decision a tier made. An `approve` from the kernel's reviewer raises nothing. The lane delivers as before, and the merge question comes later from `ci_green`.

`review_done` needs a severity on each finding. A repo turns this on with a `review_done` entry in its judge `classes`: `request_changes` then takes a list of findings, each with its `file:line`, text and severity (`blocking`, `should_fix` or `nit`). Without the entry the tool and the brief stay as they were. Overruling a finding the reviewer marked `blocking` is the strong tier's call only. The fallback works from the severities: it returns the lane with only the `blocking` findings, and delivers when there are none, which is what the old reviewer would have done.

**Forge feedback** raises `review_done` whoever wrote it (decision 9): a submitted review with a body or inline comments, in any state, and an inline comment or reply. A PR conversation comment or an edit doesn't count. Everything new in one poll is one group, and a lane has at most one forge `review_done` in flight. The poller asks GitHub for each review author's permission, since `author_association` doesn't say it, because rule 2 counts only changes requests from authors with write access. One from anyone else is quoted to the judge but doesn't block a merge.

That accepts two risks. Anyone who can comment on the PR, which on a public repo is any signed-in user, can write text that reaches a worker holding the user's credentials through a `fix`. It's quoted and the judge reads it first, but a worker is meant to act on its feedback. So a forge review's `fix` needs the strong tier, and the later tightening is the sandbox plus a reviewer allowlist ([#199](https://github.com/venkatsowrirajan/agent-kernel/issues/199)). And with no run cap (decision 8), comments spread over many polls can start a judge run each.

**A PR that matches its delivery.** `ci_red`, `ci_green` and `merge_conflict` act only on what the kernel delivered. The lane's PR is the one recorded at delivery (`PRURL`), never one looked up again by branch, since anyone with write access can open a second PR from `ak/<lane>`. The PR matches while it's open, its head is the lane's head and a commit the kernel pushed, and its base is the lane's base branch and has never been changed. A failure or conflict on a PR that doesn't match may be about code the worker doesn't have, so rule 10 escalates it without a model, and such a PR never counts as green.

**What CI text is trusted.** Anyone with write access can post a commit status with any name and text, any app can create a check run, and a `pull_request` run's log can print the PR's title and body. So `ci_red` forwards text only from a GitHub Actions run started by a `push` to the lane's branch at the delivered head, whose workflow and payload come from the head itself. Everything else that fails gets rule 10. A repo whose CI runs only on `pull_request` gets every `ci_red` escalated.

**Green.** A head is green when every `push` run on it passed, every check required for the lane's base branch passed from the app it's pinned to, nothing else on the head is failing or pending, and `mergeable` is true. A `pull_request` run for the matching PR counts too. A status or check run from any other source can keep a head from being green but can't make it green. A head with nothing that can make it green is never green, and the user merges by hand.

### When a decision repeats

A key that's too coarse drops a repeat that needed a decision, which costs a missed item, never a wrong action. A key that's too fine decides the same evidence twice, bounded by rule 4. So each class keys on the evidence its judge reads:

- A retried event, the same thing seen on the next poll, or a restart: the same decision.
- A re-run of a failed `push` run keeps its id but bumps `run_attempt`, so a re-run that fails again is a new `ci_red`. Rule 3 stops a second kernel re-run.
- A second failed `push` run on the same head is a new `ci_red`, but once one `fix` applies the rest are stale (rule 9), so one round carries them all.
- A post-delivery `fix` round that delivers a new commit gets new decisions for the new head. One that comes back at the head it left, with a plain `complete` or `no_change`, raises a `judge` item instead.
- A force-push to another head is rule 10's case. A base that moves raises nothing new, since a lasting conflict is one `merge_conflict` per head.
- A head that turns green again gets no second `ci_green`, so a re-run can't raise a second `merge_ready`.

### When a forge read is unknown

A read can fail, or a field can be null or pending. An unknown value never counts as a pass and never ends anything: it doesn't turn a head green, raise a decision, end green, retire an item or make a verdict stale. The poller keeps what it last knew and reads again. A list counts only once every page has been read.

- A run or job with a null `conclusion` is pending. Only `failure` and `timed_out` are failures, and only `success` is a pass. Any other conclusion keeps the head from turning green and raises nothing.
- A failed job's log that answers 404 or 410 is marked missing for the judge. Other failures hold the `ci_red`, and after 3 polls it's raised with the log marked missing.
- A required check the poller can't name, or one not pinned to an app, can't make a head green.
- A null `mergeable` raises no `ci_green` or `merge_conflict`, and doesn't end a head that's already green.
- A review with no `commit_id` counts as written on an older commit. One with no `user`, or whose author's permission read fails, counts as from someone with write access for rule 2.
- When GitHub says the PR conflicts but the kernel's own merge finds no conflicting paths, the rule tier escalates instead of sending a `fix`.

## The judge lane

A judge lane is a lane kind, `judge`, that only the kernel makes, as with review lanes. It's named `<lane>-j<n>` and runs one decision. It gets an empty directory, not a worktree, one MCP tool per action its class allows, no built-in tools, and the model its class and tier name. An adapter that can't launch without built-in tools, or can't pick a model, refuses the role. Judge lanes stay out of `needs_attention`, launch ahead of queued lanes and count against `-max-live`, as review lanes do.

Every decision has a deadline (2 minutes is a placeholder). Past it the class's fallback applies, the judge lane is dropped or ended, and a verdict that arrives anyway is stored as `late` and never applied. So a stuck worker holding every slot turns into a short delay before the ladder runs, never a lane that stays stuck.

## Verdict schema and validation

The judge answers by calling exactly one tool. The tool's input is the verdict:

```json
{
  "action": "fix",
  "subject": {"lane": "l3fa9c1", "head": "9c1e2d4", "occurrence": "l3fa9c1-r2"},
  "items": [
    {"ref": 3, "disposition": "must_fix", "note": "the retry ignores ctx cancellation"},
    {"ref": 7, "disposition": "nit"}
  ],
  "reason": "Two findings change behaviour, the rest are naming.",
  "confidence": "high"
}
```

The kernel numbers every input item it shows the judge, and `ref` points at one of those numbers, so a judge can't add a finding. The tool handler validates, so the judge sees an error and can try again: the action must be one the class allows, `subject` must match the event (an older one is stale), an `answer` names one of the question's numbered options, `fix` needs at least one `must_fix` item, `ignore` and `recommend_merge` need a `reason`, and `reason` and `note` are capped at 300 and 200 characters (placeholders). `confidence` is `high` or `low` and only picks the next tier. A valid verdict is stored, checked against the hard rules, then applied in one transaction with the event's ack.

## Hard rules

The kernel applies these to every verdict, whatever the model said and whichever tier said it. A verdict that breaks one is stored as `refused` with the rule's name, the class's fallback applies, and a `judge` item shows the refusal. For a worker question, its `question` item names the refusal instead. Rule 9 works differently: a verdict it stops is stored as `stale` or `late`, raises no item and applies nothing more. Rule 10 runs before any tier.

1. The kernel never merges by default. `recommend_merge` is the furthest a verdict can go, and the captain decides and confirms each merge (decision 4).
2. Once merge is opt-in, merge only when all of these hold: the head is green and is the one local checks passed, the reviewer itself approved it (never a judge's `proceed` over a `blocking` finding), the PR is the recorded one, still matches its delivery and is from the repo itself, no author with write access or unknown permission has an outstanding changes request, GitHub's own merge checks pass, the merging token can't bypass any rule on the base, no worker question is open, and the captain confirmed the merge somewhere a worker can't write. A changes request stays outstanding until its author approves or someone dismisses it, on any base, protected or not.
3. Never merge red or pending CI. Never ignore a red check as a flake unless the rule tier matched it or the strong tier said so. A failed `push` run is re-run at most once per head, counted from applied `rerun_ci` verdicts.
4. Fix rounds are capped. Every `fix` counts against `MaxVerifyRejects`, before delivery or after. Before delivery a `fix` past the cap fails the lane. After delivery it's refused and the lane stays `done` with its PR.
5. A head gets at most one `rereview`.
6. Destructive actions aren't in the action set: cancel, discard, cleanup, closing a PR, deleting a branch, filing, closing or labelling issues, and any force-push apart from delivery's lease push to the lane's own `ak/<lane>` branch.
7. The judge answers a worker question only when the answer is unambiguous and safe: nothing destructive or irreversible, nothing security-sensitive, no merge, no scope change and no credential. The kernel can't verify safe, so it checks what it can. The answer must be one of the worker's options (a question with none always escalates), and the question, options, recommendation and `reason` are matched against a fixed word list. A match, low confidence or any other failed check escalates to the captain with the judge's draft. The judge answers in every mode, away included. The user's away instructions reach it quoted, and if one could cover the question, it may only pick the option that one names or escalate. That rests on the strong model.
8. Extra looks at a stuck worker are bounded. A run gets at most 2 verdicts (a placeholder) that hold the ladder back or add to it: a `wait`, or a `nudge` once the ladder's own nudges are used. After that the ladder runs as before.
9. A verdict for a stale subject, or one past its deadline, is never applied. For `worker_stuck`, the kernel reruns the idle check's guards, since the worker may have started working. For the forge classes it reads the recorded PR again, and the subject is stale if the head moved, the PR stopped matching, another `fix` sent the lane back, or for `ci_green` the head stopped being green. For `worker_question` it's stale once the decision isn't open. If the captain answers after the judge did, the kernel tells the captain what the judge said, quoted. From step 3 on, a question with model tiers shows to the captain only once the judge has passed on it.
10. Some decisions go straight to `escalate`, with the PR URL and the failed checks' names quoted: a `ci_red` or `merge_conflict` on an open PR that doesn't match its delivery, and a `ci_red` for a failed check that isn't a `push` run on the delivered head. Each raises at most one per PR head and lane head. No model reads the input.

## Action set

The set is fixed in code. A class allows a subset, and the judge's tools are generated from it. The rule tier may pick any action its class allows. A model tier below an action's lowest tier passes the decision up instead of applying it.

| Action | What the kernel does | Classes | Lowest model tier |
|---|---|---|---|
| `fix` | sends the lane back with the `must_fix` items as feedback | review_done, ci_red, merge_conflict | cheap, but strong for a forge review |
| `proceed` | treats the review as approved, delivers, and records the verdict on the lane | review_done from the kernel's reviewer | strong |
| `rereview` | a new review round on the same head | review_done from the kernel's reviewer | strong |
| `answer` | sends the chosen option to the worker and resumes the lane, through a kernel move from `parked` to `queued` | worker_question, under rule 7 | strong |
| `escalate` | applies the class's fallback and shows the verdict to the captain | all | cheap |
| `wait` | no move, a timer to look again | worker_stuck | cheap |
| `nudge` | the ladder's nudge | worker_stuck | cheap |
| `ignore` | no move, an audit row and a catch-up line | ci_red, side_finding, review_done from the forge | strong for ci_red or a group with a counted changes request, cheap otherwise |
| `record` | adds the finding to a list in the catch-up | side_finding | cheap |
| `rerun_ci` | re-runs the failed `push` run, as an effect | ci_red | cheap |
| `recommend_merge` | a `merge_ready` item with the PR URL | ci_green | strong |
| `merge` | a `merge` effect after the captain confirms (step 5, deferred) | ci_green | strong |

`proceed` sets `ReviewedHead` as an approve does, so the lane also keeps the id of the verdict that sent the head on. A head a judge sent on over a `blocking` finding doesn't count as reviewer-approved for rule 2 or the `ci_green` rule tier, so the strong tier can at most recommend a merge for it.

**`fix` after delivery** (step 4, not built) needs a kernel move from `done` back to `queued` and the lane's worktree, so a `closed` lane escalates instead. The round's redelivery goes to the recorded PR, read before the push, and fails without pushing if that PR has closed or merged at another commit. During the round the poller raises nothing for the lane. A `no_change` in that round means the delivered head stands: the kernel checks the worktree is clean at the subject head, puts the lane back to `done`, and raises a `judge` item with the worker's reason quoted. If the PR merges or closes mid-round, the kernel parks the round with a reason naming the PR's state.

**`recommend_merge`** raises a `merge_ready` item keyed by its verdict. It retires when the head changes or a `fix` sends the lane back. It hides while the PR is merged, closed, not matching, failing a counted check, conflicting or under a counted changes request, and shows again once that clears.

**`merge`** would be the first effect that changes something the user owns. It goes through the outbox with key `merge:<lane>:<head>`, reads the recorded PR again, and merges only if rule 2 still holds. It passes the delivered head as `sha`, so GitHub refuses it if the head moved. GitHub enforces branch protection only on a token it holds to the rules, and an admin's token bypasses them by default, so the effect merges only with a token whose rulesets read `current_user_can_bypass` `never` and which branch protection binds. Any other value, or a failed read, counts as a bypass. It also needs `mergeStateStatus` `CLEAN`, `isDraft` and `isMergeQueueEnabled` false, and `reviewDecision` not `REVIEW_REQUIRED` or `CHANGES_REQUESTED`. A pending answer retries, and a no ends it without a merge. It needs a new `Forge.Merge`. Before step 5 ships, test it on a base whose rules bind the token and one whose rules don't.

## Storage and audit

Every verdict is a row in the `verdicts` table, written before it's applied, with what was decided and by which judge lane, the class, tier, adapter and model, the subject head and occurrence, the verdict as given, the hard rule that refused it, and timing. Its `status` is `applied`, `shadow` (stored but not acted on, rollout steps 1 and 2), `passed_up` (sent to the next tier), `refused`, `stale`, `late` or `escalated`.

The lane's `audit` rows get `judge_verdict` and `judge_refused`, so `show_lane` and the catch-up list verdicts. Lanes keep the id of the verdict whose `proceed` sent the current head on. Not built: an `override_verdict` tool for the captain to mark a verdict wrong, stored as a second row with `status = overridden`. It wouldn't undo anything, but it would feed the outcome check and give a labelled set to tune against.

## Injection handling

Reviewers and workers read untrusted code, and CI logs, screens and forge reviews can echo it, so everything the judge reads from them is data.

- The judge's prompt quotes every such input with the same `| ` marking the captain gets.
- The judge has no tools but its verdict tools and no worktree, so text that asks it to run something has nothing to run.
- The action set is fixed per class. The worst a successful injection can do is pick another action from it: a capped fix round, one more review, an answer that picks one of the worker's own options past rule 7's tripwire, an escalation, or a recommendation the captain has to click.
- The judge's `reason` and `note` were written after reading untrusted input, so they reach the captain quoted as worker words and a worker only as feedback, never as a command, branch name or argument.
- `fix` forwards findings to a worker that's meant to act on them, so whoever wrote them directs a process with the user's credentials. For the kernel's reviewer and local checks that's about the worker's own commits and the base. `ci_red` and `merge_conflict` keep to about the same authors through the match check and rule 10. A forge review has no such tie, which decision 9 accepts for now.

Step 5 waits for a credential boundary. Workers run as the user and can write `ak.db`, repo settings included, so a worker reading injected text could set `"merge": true` itself with no judge fooled at all. The captain's confirmation has to live somewhere a worker can't write: the [sandbox](../internals.md#sandbox-design), which hides `$AK_HOME` from workers, or a store outside their reach.

## Failure handling

Every class has a fallback: what the kernel would do with no judge. The lane always ends up in a state the captain's tools already handle.

| Class | Lane state | Fallback |
|---|---|---|
| `review_done` from the kernel's reviewer | `verifying` | return the lane with only the `blocking` findings, or deliver when there are none. Without severities every finding is `blocking` |
| `review_done` from the forge, `ci_red`, `merge_conflict` | `done` or `closed`, or `failed` with its PR open for a forge review | nothing moves. A `judge` item carries the PR URL |
| `ci_green` | `done` or `closed` | nothing moves and nothing is raised. The user merges by hand |
| `worker_stuck` | `running` | the ladder's next step, if the worker is still stuck (rule 9). For busy-stale, the `silent` item |
| `worker_question` | `parked` | the question waits for the captain |
| `side_finding` | any | the finding stays in its verdict row and the catch-up |

An undecided rule tier, the common case, leaves only an audit row and a catch-up line, since the lane's own state raises what it would anyway. A `judge` item, keyed `judge:<verdict id>` and built from the `verdicts` table the way dead items come from `events`, covers the rest: an `escalate`, a refused verdict, a sampled second opinion that disagrees, the fallbacks above that name one, and a post-delivery `fix` round that came back at the same head.

The item retires for good when the lane's head changes, or a later decision about the same thing is made (the same run for `worker_stuck`, the same check for `ci_red`, a newer PR head for rule 10, the next review round). Forge feedback items retire once a later decision's judge saw that group, or the author reviews again or the review is dismissed, but never while they hold a changes request rule 2 still counts that no later item carries. A `worker_stuck` item also retires when what it's about no longer holds, as when the worker finishes and the lane is done.

The item hides while the PR is merged or closed, while the lane is `closed` or `failed` and its PR isn't open, while a closed lane's read isn't kept current (`closedReadLive`), and when what it's about has cleared on the latest read. It's worked out on each read, so a reopened PR shows its items again. With its PR still open, an ended lane's item stays, whether the lane failed, closed or was cancelled. An item for a lane already past that point is a one-time `AK_NOTIFY_CMD` notice and a catch-up line instead.

A decision falls back when the judge dies, can't launch or is lost too many times (a model the adapter reports unavailable skips that tier until `repo_judge` changes it), when its session ends with no valid verdict, when the verdict breaks a hard rule other than 9, when the deadline passes, or when every tier is undecided or passes up. There's no run budget (decision 8), but the kernel records every judge run per lane, class and day so a cap can come later. A restart mid-judgement isn't a failure, since reconcile finds the judge's run like any other, and the leader row's `judge_epoch` keeps an older supervisor from draining `kernel.decide` events it doesn't understand.

## Pluggable decision model

Each class has an ordered list of tiers. The rule tier decides unless it's undecided. A model tier's verdict decides unless it passes the decision up, and a passed-up verdict applies only if the next tier agrees.

### Tiers

1. **Rule.** Go code in the tick, with no model and no I/O beyond `ak.db`. For `review_done`, all findings `blocking` gives `fix` and all `nit` gives `proceed`. A forge review carries no severities, so the rule never sends a `fix` for it. A failed check that matches a known flake and hasn't been re-run on this head gives `rerun_ci`. A merge conflict gives `fix` (rebase onto or merge `origin/<BaseBranch>`) while the lane is under the cap, has its worktree and its own branch, and the kernel's merge finds conflicting paths, and `escalate` otherwise. For `ci_green`, a reviewer-approved head with no counted changes request gives `recommend_merge`. The rule tier never decides a worker question.
2. **Cheap.** A small model for routine classification: is this finding a nit, is this the flake we saw yesterday, is this screen a busy worker.
3. **Strong.** A stronger model for what the cheap tier couldn't settle or isn't allowed to decide.

A tier is an adapter and a model. A judge runs on Claude Code or Copilot CLI, whichever the block's `harness` names (decision 1), and the model ID passes through as written. On Copilot, `--available-tools` keeps only the judge's answer tools. A later backend could call a model through an SDK with no launch at all, without changing the verdict tools, hard rules or storage. The default models are Haiku for the cheap tier and Opus for the strong one (decision 5). Copilot lists them as `claude-haiku-5.5` and `claude-opus-5.5`.

### Configuration

Per repo, next to `checks` and `review` in the repo registry in `ak.db` (`RepoConfig`), so a worker's commits can't change it. A worker can still write the database itself (see [Injection handling](#injection-handling)).

```json
{
  "judge": {
    "forge": true,
    "harness": "claude-code",
    "models": {"cheap": "claude-haiku-5-5", "strong": "claude-opus-5-5"},
    "classes": {
      "review_done":     {"tiers": ["rule", "cheap", "strong"]},
      "worker_stuck":    {"tiers": ["rule", "cheap"]},
      "worker_question": {"tiers": ["rule", "cheap", "strong"]},
      "side_finding":    {"tiers": ["rule", "cheap"]}
    }
  }
}
```

`forge` turns on the forge poller. Its classes (`ci_red`, `ci_green`, `merge_conflict`) get the rule tier only, so they stay out of `classes`. `harness` picks the harness the model tiers run on, and a class can set its own `models`. A class missing from `classes` uses the rule tier only, and a repo with no `judge` block behaves as before. There's no `budget` key, since run caps aren't enforced, and no `audit_sample` or `merge` key until rollout steps 4 and 5 are built. A captain tool (`repo_judge`, `ak judge`) is meant to set the block, as `repo_checks` does for checks.

### Catching a wrong cheap verdict

The cheap tier will be wrong sometimes, and a confident wrong answer is the case that matters. Five things catch it, cheapest first:

1. **Hard rules** run on every verdict, so a wrong cheap verdict can't merge, skip a cap or touch anything destructive.
2. **Tier floors.** The cheap tier may decide only actions that are capped or end with a person reading them. Anything whose lowest tier is strong (see [Action set](#action-set)) is stored as `passed_up` and goes to the next tier.
3. **Tripwires.** A cheap `nit` on a finding the reviewer marked `blocking`, or a cheap "flake" on a check that failed twice on this head, disagrees with a known fact and goes up a tier. So does low confidence.
4. **Sampled second opinions** (not built). A share of applied cheap verdicts (`audit_sample`) runs again on the strong tier, without the cheap verdict in its prompt. A disagreement raises a `judge` item, and the rate per class says whether a class can stay cheap. Off by default.
5. **Outcomes and overrides** (not built). A cheap `rerun_ci` that fails again, a cheap `fix` whose round comes back at the same head, a cheap `wait` after which the ladder parks anyway, or a verdict the captain marks wrong: the second one on the same lane and class skips the cheap tier.

When the strong tier disagrees with a passed-up cheap verdict on a live decision, the kernel applies neither and falls back. That's deliberate. If two models can't agree, I'd rather the old path runs and a person sees why. A cheap tier that says "undecided" leaves the strong tier to decide alone.

## Rollout

1. Rule tier in shadow: `kernel.decide`, the `verdicts` table, deadlines, fallbacks and the rule tier, with verdicts stored as `shadow` and shown in `show_lane`. Built.
2. Model tiers in shadow: the judge lane kind, `judge_epoch`, the launch's `Model` field and no built-in tools, the per-class config, and findings with severities on `request_changes`. Built.
3. Low-risk actions: verdicts apply `fix`, `proceed`, `rereview`, `wait`, `nudge`, `answer` (under rule 7) and `escalate`, with the `judge` item, `side_finding` and its `record` and `ignore`. Built, without `override_verdict`, `audit_sample` or the outcome check that skips the cheap tier.
4. The forge poller. It brings in `ci_red`, `ci_green`, `merge_conflict` and forge reviews for `review_done` (`fix` from the strong tier), plus `rerun_ci`, `fix` after delivery and `recommend_merge` with its `merge_ready` item. The click stays with the user. The poller and its items are built. No verdict acts after delivery yet.
5. Merge, deferred. The captain confirms each merge by default (decision 4), so this step isn't scheduled. If it's built, it adds `Forge.Merge` and the `merge` effect behind `"merge": true`, the captain's confirmation and rule 2. It waits until that confirmation is stored where a worker can't write it. It changes the promise that the kernel never merges, so the same PR updates every place that makes it, among them `README.md`, `internal/devlane/forge.go`, `internal/devlane/deliver.go`, `internal/captain/mcp.go`, `internal/captain/service.go`, `cmd/ak/main.go`, `plugins/agent-kernel/skills/agent-kernel/SKILL.md`, `docs/architecture.md` and `docs/usage.md`.

Each step can ship and be turned off on its own. A repo with no `judge` config sees no change at any step.

## Decisions

These answered the questions that blocked building past step 1, and the page above follows them.

1. **Backend.** A judge runs as a lane on Claude Code or Copilot CLI. The tier config keeps a seam for a later SDK backend with any model. Judge lanes count against `-max-live`.
2. **Polling.** The kernel polls GitHub for CI, PR reviews and mergeability. The poller is rules only. A model reads review text only through the judge.
3. **Worker questions.** The judge may answer one itself, in every mode including away, when the answer is unambiguous and safe (rule 7). Anything else escalates with its draft. The user's away instructions win.
4. **Merge.** The kernel never merges by default. The captain decides and confirms each merge. `recommend_merge` stays, and step 5 is deferred, not removed.
5. **Models.** Haiku for the cheap tier and Opus for the strong tier. Non-Claude adapters are fine later.
6. **Side findings** go to a local list in the catch-up (`record`).
7. **Diff.** The judge sees the diff for `review_done`, size-capped (2,000 lines is a placeholder) and fenced as untrusted data.
8. **Budget.** No run budget for now. The kernel keeps counting runs so a cap can come later.
9. **Forge reviews.** All PR reviews and review comments may reach a worker through `fix`, as data. While workers hold the user's credentials, a comment from anyone who can comment becomes worker input. The sandbox and a reviewer allowlist ([#199](https://github.com/venkatsowrirajan/agent-kernel/issues/199)) are the later tightening.
10. **Hybrid.** The kernel calls a model for corner cases, always behind hard rules, tier floors, tripwires and fallbacks.
