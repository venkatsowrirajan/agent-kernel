PRAGMA user_version = 1;

CREATE TABLE IF NOT EXISTS captain_todos (
  id         INTEGER PRIMARY KEY,
  text       TEXT NOT NULL,
  repo       TEXT NOT NULL DEFAULT '',
  blocker    TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  done_at    INTEGER NOT NULL DEFAULT 0
);

-- The inbox. Short-lived CLI calls (captain, worker, hook) only insert here.
CREATE TABLE IF NOT EXISTS events (
  id               INTEGER PRIMARY KEY,
  source           TEXT    NOT NULL,             -- captain | worker | hook | timer | kernel
  type             TEXT    NOT NULL,
  lane_id          TEXT    NOT NULL DEFAULT '',
  run_id           INTEGER NOT NULL DEFAULT 0,
  token            TEXT    NOT NULL DEFAULT '',  -- incarnation token for worker and hook events
  dedup_key        TEXT    NOT NULL UNIQUE,
  payload          TEXT    NOT NULL DEFAULT '{}',
  status           TEXT    NOT NULL DEFAULT 'pending', -- pending | claimed | done | dead
  attempts         INTEGER NOT NULL DEFAULT 0,
  available_at     INTEGER NOT NULL,
  claimed_by       TEXT    NOT NULL DEFAULT '',
  claim_expires_at INTEGER NOT NULL DEFAULT 0,
  result           TEXT    NOT NULL DEFAULT '',  -- applied | rejected:<reason> | ignored:<reason>
  last_error       TEXT    NOT NULL DEFAULT '',
  created_at       INTEGER NOT NULL,
  done_at          INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS events_ready ON events(status, available_at, id);

-- Durable deadlines, kept apart from the inbox. Firing one inserts an event.
CREATE TABLE IF NOT EXISTS timers (
  id           INTEGER PRIMARY KEY,
  fire_at      INTEGER NOT NULL,
  type         TEXT    NOT NULL,
  lane_id      TEXT    NOT NULL DEFAULT '',
  run_id       INTEGER NOT NULL DEFAULT 0,
  payload      TEXT    NOT NULL DEFAULT '{}',
  dedup_key    TEXT    NOT NULL UNIQUE,
  fired_at     INTEGER NOT NULL DEFAULT 0,
  cancelled_at INTEGER NOT NULL DEFAULT 0,
  created_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS timers_due ON timers(fired_at, cancelled_at, fire_at);

-- Scheduled lanes. A schedule's next slot is a schedule_due timer keyed
-- schedule:<id>:<slot>, with no run or lane. Rows are never deleted: ids are
-- in timer and event keys, and remove is a state.
CREATE TABLE IF NOT EXISTS schedules (
  id           INTEGER PRIMARY KEY,
  key          TEXT    NOT NULL UNIQUE,   -- the caller's idempotency key, or sched:<random>
  name         TEXT    NOT NULL DEFAULT '',
  spec         TEXT    NOT NULL,          -- the When, as schedule.When.Spec writes it
  tz           TEXT    NOT NULL,          -- the IANA zone spec is read in
  anchor       INTEGER NOT NULL,          -- when it was made; every's slots count from it
  command      TEXT    NOT NULL,          -- the submit it fires, as JSON, defaults unresolved
  repo         TEXT    NOT NULL,
  workspace_id INTEGER NOT NULL DEFAULT 0,
  state        TEXT    NOT NULL DEFAULT 'active', -- active | paused | done | removed
  next_at      INTEGER NOT NULL DEFAULT 0,
  last_at      INTEGER NOT NULL DEFAULT 0,
  last_lane    TEXT    NOT NULL DEFAULT '',
  refusals     INTEGER NOT NULL DEFAULT 0, -- slots refused in a row; resume resets it
  created_by   TEXT    NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS lanes (
  id              TEXT    PRIMARY KEY,
  pack            TEXT    NOT NULL,
  title           TEXT    NOT NULL,
  task            TEXT    NOT NULL,
  repo            TEXT    NOT NULL,
  base_branch     TEXT    NOT NULL,
  branch          TEXT    NOT NULL,
  worktree        TEXT    NOT NULL DEFAULT '',
  worktree_state  TEXT    NOT NULL DEFAULT 'none', -- none | present | removed
  state           TEXT    NOT NULL,
  parked_reason   TEXT    NOT NULL DEFAULT '',
  current_run_id  INTEGER NOT NULL DEFAULT 0,
  relaunches      INTEGER NOT NULL DEFAULT 0,
  verify_attempts INTEGER NOT NULL DEFAULT 0,
  not_before      INTEGER NOT NULL DEFAULT 0,      -- relaunch backoff
  feedback        TEXT    NOT NULL DEFAULT '',     -- carried into the next run's prompt
  pr_url          TEXT    NOT NULL DEFAULT '',
  delivery        TEXT    NOT NULL DEFAULT 'pr',   -- pr | push | local | none (a report lane)
  report          TEXT    NOT NULL DEFAULT '',     -- findings or no-change reason a lane ended with
  outcome_reason  TEXT    NOT NULL DEFAULT '',
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  checks          TEXT    NOT NULL DEFAULT '',     -- the lane's own checks as a JSON array; '' uses the repo's
  no_checks       INTEGER NOT NULL DEFAULT 0,
  review          TEXT    NOT NULL DEFAULT '',     -- on | off | '' (the repo's setting)
  summary         TEXT    NOT NULL DEFAULT '',     -- the worker's complete summary
  verify_step     TEXT    NOT NULL DEFAULT '',     -- '' | checks | review: what verification waits on
  verify_round    INTEGER NOT NULL DEFAULT 0,
  checked_head    TEXT    NOT NULL DEFAULT '',
  reviewed_head   TEXT    NOT NULL DEFAULT '',
  review_lane     TEXT    NOT NULL DEFAULT '',     -- the current round's review lane
  review_of       TEXT    NOT NULL DEFAULT '',     -- a review lane's: the lane it reviews
  start_at        TEXT    NOT NULL DEFAULT '',     -- a review lane's: the commit its worktree starts at
  verdict         TEXT    NOT NULL DEFAULT ''      -- a review lane's: approve | changes
);

CREATE TABLE IF NOT EXISTS runs (
  id                 INTEGER PRIMARY KEY,
  lane_id            TEXT    NOT NULL REFERENCES lanes(id),
  incarnation        INTEGER NOT NULL,
  token              TEXT    NOT NULL UNIQUE,
  adapter            TEXT    NOT NULL,
  adapter_version    TEXT    NOT NULL DEFAULT '',
  backend            TEXT    NOT NULL DEFAULT '',
  session_name       TEXT    NOT NULL DEFAULT '',
  harness_session_id TEXT    NOT NULL DEFAULT '',
  pid                INTEGER NOT NULL DEFAULT 0,
  pid_start          TEXT    NOT NULL DEFAULT '',
  phase              TEXT    NOT NULL DEFAULT 'launching', -- launching | live | exited
  busy               TEXT    NOT NULL DEFAULT '',          -- '' (unknown) | busy | idle | exiting
  last_hook          TEXT    NOT NULL DEFAULT '',
  last_hook_at       INTEGER NOT NULL DEFAULT 0,
  last_hook_event    INTEGER NOT NULL DEFAULT 0,
  last_activity_at   INTEGER NOT NULL DEFAULT 0,
  wait_until         INTEGER NOT NULL DEFAULT 0,
  wait_reason        TEXT    NOT NULL DEFAULT '',
  nudges             INTEGER NOT NULL DEFAULT 0,
  lease_owner        INTEGER NOT NULL DEFAULT 0,   -- unused
  lease_expires_at   INTEGER NOT NULL DEFAULT 0,   -- unused
  started_at         INTEGER NOT NULL,
  ended_at           INTEGER NOT NULL DEFAULT 0,
  end_cause          TEXT    NOT NULL DEFAULT '',
  exit_confirmed     INTEGER NOT NULL DEFAULT 0,
  memory_ids         TEXT    NOT NULL DEFAULT '',  -- the memory notes its brief showed, space-separated
  UNIQUE (lane_id, incarnation)
);

-- External side effects. Write intent, look up externally, create only if absent.
CREATE TABLE IF NOT EXISTS effects (
  id          INTEGER PRIMARY KEY,
  lane_id     TEXT    NOT NULL,
  kind        TEXT    NOT NULL,             -- worktree | push | pr
  idem_key    TEXT    NOT NULL UNIQUE,
  status      TEXT    NOT NULL DEFAULT 'intent', -- intent | done | failed
  external_id TEXT    NOT NULL DEFAULT '',
  detail      TEXT    NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS decisions (
  id             INTEGER PRIMARY KEY,
  lane_id        TEXT    NOT NULL,
  run_id         INTEGER NOT NULL,
  question       TEXT    NOT NULL,
  options        TEXT    NOT NULL DEFAULT '[]',
  recommendation TEXT    NOT NULL DEFAULT '',
  status         TEXT    NOT NULL DEFAULT 'open', -- open | answered | withdrawn
  answer         TEXT    NOT NULL DEFAULT '',
  created_at     INTEGER NOT NULL,
  answered_at    INTEGER NOT NULL DEFAULT 0,
  held_until     INTEGER NOT NULL DEFAULT 0, -- the question waits for the judge until then
  verdict_id     INTEGER NOT NULL DEFAULT 0, -- the judge's verdict that answered it
  draft          TEXT    NOT NULL DEFAULT '', -- the judge's draft when it left the question to the captain
  refusal        TEXT    NOT NULL DEFAULT '', -- the hard rule that refused the judge's answer, and why
  after_message  INTEGER NOT NULL DEFAULT -1, -- the lane's last message seq when it was answered; -1 unknown
  asker          TEXT    NOT NULL DEFAULT 'worker' -- worker | kernel
);

CREATE TABLE IF NOT EXISTS leader (
  id          INTEGER PRIMARY KEY CHECK (id = 1),
  epoch       INTEGER NOT NULL,
  pid         INTEGER NOT NULL,
  pid_start   TEXT    NOT NULL,
  boot_id     TEXT    NOT NULL,
  host        TEXT    NOT NULL,
  acquired_at INTEGER NOT NULL,
  kinds_epoch INTEGER NOT NULL DEFAULT 0,  -- = epoch: the leader runs lane kinds and delivery modes
  verify_epoch INTEGER NOT NULL DEFAULT 0, -- = epoch: the leader runs checks, reviews and no-mistakes delivery
  judge_epoch INTEGER NOT NULL DEFAULT 0,  -- = epoch: the leader runs judge lanes
  act_epoch   INTEGER NOT NULL DEFAULT 0   -- = epoch: the leader applies judge verdicts
);

CREATE TABLE IF NOT EXISTS audit (
  id       INTEGER PRIMARY KEY,
  at       INTEGER NOT NULL,
  actor    TEXT    NOT NULL,
  lane_id  TEXT    NOT NULL DEFAULT '',
  run_id   INTEGER NOT NULL DEFAULT 0,
  event_id INTEGER NOT NULL DEFAULT 0,
  action   TEXT    NOT NULL,
  before   TEXT    NOT NULL DEFAULT '',
  after    TEXT    NOT NULL DEFAULT '',
  detail   TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS audit_lane ON audit(lane_id, id);

-- Answers to kernel.decide events (docs/design/judge-lane.md), written before
-- anything applies them. judge_lane is empty for the rule tier.
CREATE TABLE IF NOT EXISTS verdicts (
  id                 INTEGER PRIMARY KEY,
  lane_id            TEXT    NOT NULL,
  event_id           INTEGER NOT NULL,             -- the kernel.decide event
  judge_lane         TEXT    NOT NULL DEFAULT '',
  class              TEXT    NOT NULL,
  tier               TEXT    NOT NULL,             -- rule | cheap | strong
  adapter            TEXT    NOT NULL DEFAULT '',
  model              TEXT    NOT NULL DEFAULT '',
  subject_head       TEXT    NOT NULL DEFAULT '',
  subject_occurrence TEXT    NOT NULL,
  action             TEXT    NOT NULL,
  items              TEXT    NOT NULL DEFAULT '[]', -- [{ref, disposition, note}]
  reason             TEXT    NOT NULL DEFAULT '',
  confidence         TEXT    NOT NULL DEFAULT '',  -- high | low
  status             TEXT    NOT NULL CHECK (status IN
                       ('applied', 'shadow', 'passed_up', 'refused', 'stale', 'late', 'escalated', 'overridden')),
  rule               TEXT    NOT NULL DEFAULT '',  -- the hard rule that refused it
  created_at         INTEGER NOT NULL,             -- when the decision was raised
  decided_at         INTEGER NOT NULL,
  run_id             INTEGER NOT NULL DEFAULT 0,   -- the run the decision was raised for
  answer             INTEGER NOT NULL DEFAULT 0    -- an answer's option, from 1
);
CREATE INDEX IF NOT EXISTS verdicts_lane ON verdicts(lane_id, id);

-- Problems a worker saw outside its task (complete's side_findings), in repos
-- with a judge block. status is open until a verdict records, ignores or
-- escalates it; one the fallback leaves stays open.
CREATE TABLE IF NOT EXISTS side_findings (
  id         INTEGER PRIMARY KEY,
  lane_id    TEXT    NOT NULL,
  run_id     INTEGER NOT NULL,
  idx        INTEGER NOT NULL,
  text       TEXT    NOT NULL,
  status     TEXT    NOT NULL DEFAULT 'open', -- open | recorded | ignored | escalated
  verdict_id INTEGER NOT NULL DEFAULT 0,
  reason     TEXT    NOT NULL DEFAULT '',     -- the verdict's reason
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  UNIQUE (run_id, idx)
);

CREATE TABLE IF NOT EXISTS pr_url_aliases (
  old_url TEXT PRIMARY KEY,
  pr_url  TEXT NOT NULL,
  github_id TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS pr_lane_aliases (
  lane_id TEXT NOT NULL REFERENCES lanes(id) ON DELETE CASCADE,
  old_url TEXT NOT NULL,
  pr_url TEXT NOT NULL,
  github_id TEXT NOT NULL,
  PRIMARY KEY (lane_id, old_url)
);

-- The forge poller's latest read of each delivered lane's PR, when the lane's
-- repo turns the poller on. status is the last good read as JSON; a failed
-- read keeps it and counts a failure.
CREATE TABLE IF NOT EXISTS forge_prs (
  lane_id    TEXT    PRIMARY KEY,
  pr_url     TEXT    NOT NULL,
  status     TEXT    NOT NULL DEFAULT '',
  read_at    INTEGER NOT NULL DEFAULT 0, -- when status was read
  polled_at  INTEGER NOT NULL DEFAULT 0, -- the last try, good or not
  next_at    INTEGER NOT NULL DEFAULT 0,
  failures   INTEGER NOT NULL DEFAULT 0, -- failed reads in a row
  last_error TEXT    NOT NULL DEFAULT '',
  finished   INTEGER NOT NULL DEFAULT 0, -- the PR merged or closed, or stayed not found: no more polls
  stable_head TEXT   NOT NULL DEFAULT '', -- the head two reads in a row showed
  stable_at  INTEGER NOT NULL DEFAULT 0,  -- when stable_head settled
  not_found  INTEGER NOT NULL DEFAULT 0, -- failed reads in a row that found no PR (HTTP 404)
  not_found_since INTEGER NOT NULL DEFAULT 0 -- the first of them
);

-- Calls a worker made on its own when its task was unclear (the ruling
-- tool), so the user can see and undo them. The text is the worker's,
-- redacted, and reaches the user quoted.
CREATE TABLE IF NOT EXISTS rulings (
  id         INTEGER PRIMARY KEY,
  lane_id    TEXT    NOT NULL,
  run_id     INTEGER NOT NULL,
  what       TEXT    NOT NULL,
  why        TEXT    NOT NULL,
  cost       TEXT    NOT NULL,
  undone_at  INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS rulings_lane ON rulings (lane_id);

-- Captain messages to a lane's worker. A running worker is told to read them;
-- otherwise they go in the next run's prompt.
CREATE TABLE IF NOT EXISTS messages (
  id           INTEGER PRIMARY KEY,
  lane_id      TEXT    NOT NULL,
  seq          INTEGER NOT NULL,
  text         TEXT    NOT NULL,
  created_at   INTEGER NOT NULL,
  run_id       INTEGER NOT NULL DEFAULT 0,  -- the run it was last delivered to
  via          TEXT    NOT NULL DEFAULT '', -- doorbell | prompt
  delivered_at INTEGER NOT NULL DEFAULT 0,
  rings        INTEGER NOT NULL DEFAULT 0,  -- doorbells rung for run_id
  rung_at      INTEGER NOT NULL DEFAULT 0,
  gave_up_at   INTEGER NOT NULL DEFAULT 0,  -- rings ran out; the captain is told
  acked_at     INTEGER NOT NULL DEFAULT 0,
  UNIQUE (lane_id, seq)
);

-- Attention items the supervisor has recorded: a worker question, a blocked,
-- stale or failed lane, a PR to review, a silent worker, a dead event. One
-- row per occurrence, so ids order them and a caller's cursor is the last id
-- it was shown.
CREATE TABLE IF NOT EXISTS attention (
  id         INTEGER PRIMARY KEY,
  key        TEXT    NOT NULL UNIQUE,
  lane_id    TEXT    NOT NULL DEFAULT '',
  kind       TEXT    NOT NULL,
  created_at INTEGER NOT NULL
);

-- Notes the kernel sends to the user through AK_NOTIFY_CMD, one row per
-- send, so a send survives a restart and a failed one is retried or shown to
-- the captain. The supervisor writes every row. A held row waits for its
-- workspace to be present again and then goes out in a digest row.
CREATE TABLE IF NOT EXISTS outbox (
  id           INTEGER PRIMARY KEY,
  key          TEXT    NOT NULL UNIQUE,   -- attention key, or digest:<ws>:<max held id>
  sink         TEXT    NOT NULL DEFAULT 'notify' CHECK (sink = 'notify'),
  attention_id INTEGER NOT NULL DEFAULT 0,
  workspace_id INTEGER NOT NULL DEFAULT 0,
  lane_id      TEXT    NOT NULL DEFAULT '',
  kind         TEXT    NOT NULL,          -- attention kind, or digest
  body         TEXT    NOT NULL,          -- the Note JSON as sent
  state        TEXT    NOT NULL,          -- pending | sending | sent | failed | unknown | expired | held | digested
  attempts     INTEGER NOT NULL DEFAULT 0,
  next_at      INTEGER NOT NULL DEFAULT 0,
  last_error   TEXT    NOT NULL DEFAULT '',
  digest_id    INTEGER NOT NULL DEFAULT 0, -- for a digested row, its digest's id
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS outbox_due ON outbox (state, next_at, id);

-- Facts about the database itself, such as work an upgrade left to do.
CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

-- The captain's presence in the default workspace: present (the default, no
-- row), away or quiet. The captain writes it directly; the supervisor only
-- reads it, to hold routine notifications. One row, so it survives supervisor
-- restarts. workspace_presence holds the other workspaces'.
CREATE TABLE IF NOT EXISTS presence (
  id           INTEGER PRIMARY KEY CHECK (id = 1),
  mode         TEXT    NOT NULL,
  since        INTEGER NOT NULL,
  audit_mark   INTEGER NOT NULL DEFAULT 0,  -- the newest audit id when the mode was set
  instructions TEXT    NOT NULL DEFAULT '', -- away mode: the user's own words, verbatim
  away_id      INTEGER NOT NULL DEFAULT 0,
  expected_return TEXT NOT NULL DEFAULT '',
  session      TEXT NOT NULL DEFAULT '',
  preset       TEXT NOT NULL DEFAULT ''   -- away mode: a named mandate (store.Presets)
);

-- A named workspace's presence, with presence's columns. presence (id = 1)
-- is default's, so a home with no workspaces reads as before.
CREATE TABLE IF NOT EXISTS workspace_presence (
  workspace_id INTEGER PRIMARY KEY,
  mode         TEXT    NOT NULL,
  since        INTEGER NOT NULL,
  audit_mark   INTEGER NOT NULL DEFAULT 0,
  instructions TEXT    NOT NULL DEFAULT '',
  away_id      INTEGER NOT NULL DEFAULT 0,
  expected_return TEXT NOT NULL DEFAULT '',
  session      TEXT NOT NULL DEFAULT '',
  preset       TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS away_windows (
  id INTEGER PRIMARY KEY,
  entered_at INTEGER NOT NULL,
  ended_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS away_mandates (
  id INTEGER PRIMARY KEY,
  away_id INTEGER NOT NULL REFERENCES away_windows(id),
  at INTEGER NOT NULL,
  words TEXT NOT NULL,
  expected_return TEXT NOT NULL DEFAULT '',
  session TEXT NOT NULL DEFAULT '',
  preset TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS away_actions (
  id INTEGER PRIMARY KEY,
  away_id INTEGER NOT NULL REFERENCES away_windows(id),
  mandate_id INTEGER NOT NULL REFERENCES away_mandates(id),
  at INTEGER NOT NULL,
  action TEXT NOT NULL,
  mandate TEXT NOT NULL,
  lane_id TEXT NOT NULL DEFAULT '',
  event_id INTEGER NOT NULL DEFAULT 0,
  session TEXT NOT NULL DEFAULT '',
  question TEXT NOT NULL DEFAULT '', -- a judgement call under the decide preset: what was asked
  reason TEXT NOT NULL DEFAULT ''    -- and the one-line reason for the answer
);
CREATE INDEX IF NOT EXISTS away_actions_at ON away_actions(at, id);
CREATE INDEX IF NOT EXISTS away_mandates_window ON away_mandates(away_id, id);

-- The assistant sessions that ran the captain MCP server, read from the
-- server's own environment and never from tool input. pid and pid_start are
-- the captain MCP server process. harness_session_id is the harness's own
-- resumable id, or '' when the harness gives none: such a session gets a row
-- per server process. bound_at is when the session was first seen and seen_at
-- its latest tool call. workspace_id stays NULL until workspaces land
-- (docs/design/workspaces.md). Only the newest few rows are kept.
CREATE TABLE IF NOT EXISTS captain_sessions (
  id                 INTEGER PRIMARY KEY,
  workspace_id       INTEGER,
  pid                INTEGER NOT NULL,
  pid_start          TEXT    NOT NULL DEFAULT '',
  harness            TEXT    NOT NULL,
  harness_session_id TEXT    NOT NULL DEFAULT '',
  cwd                TEXT    NOT NULL,
  bound_at           INTEGER NOT NULL,
  seen_at            INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS captain_sessions_harness_id
  ON captain_sessions(harness, harness_session_id) WHERE harness_session_id != '';

-- The watches captain sessions run: an `ak attention -wait` process or a
-- wait_attention call, with the process that waits and when it gives up.
-- Each watch has its own row, so watches of one session can overlap and
-- each removes only its own when it ends. A watch killed before it ends
-- leaves its row until the deadline passes or a later watch starts.
CREATE TABLE IF NOT EXISTS captain_watches (
  session_id INTEGER NOT NULL,
  pid        INTEGER NOT NULL,
  pid_start  TEXT    NOT NULL,
  started_at INTEGER NOT NULL,
  deadline   INTEGER NOT NULL,
  PRIMARY KEY (session_id, pid, pid_start)
);

-- Messages the user sent the captain from the dashboard. Each one with
-- replied_at 0 is an open dash_message attention item that the terminal
-- captain's watch wakes on, until reply_dashboard records its reply. The ids
-- are never reused, since an attention item's key names one. workspace_id
-- stays NULL until workspaces land.
CREATE TABLE IF NOT EXISTS captain_messages (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  workspace_id INTEGER,
  text         TEXT    NOT NULL,
  created_at   INTEGER NOT NULL,
  replied_at   INTEGER NOT NULL DEFAULT 0,
  reply        TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS captain_messages_open ON captain_messages(replied_at, id);

-- When each user last caught up, so a catch-up can say what happened since.
CREATE TABLE IF NOT EXISTS seen (
  user       TEXT    PRIMARY KEY,
  at         INTEGER NOT NULL,
  audit_mark INTEGER NOT NULL DEFAULT 0
);

-- Memory: notes that later workers and the captain's assistant load, kept here
-- and never written into a repo. scope is user (every repo) or repo, with repo
-- the repo's key. status is active, unreviewed (a worker's note the user has
-- not confirmed) or archived. Only rename deduplication deletes rows; aliases
-- preserve their ids. Other removals archive them.
CREATE TABLE IF NOT EXISTS memory_repo_aliases (
  old_key TEXT PRIMARY KEY,
  repo    TEXT NOT NULL,
  github_id TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS memory_lane_repos (
  lane_id TEXT PRIMARY KEY REFERENCES lanes(id) ON DELETE CASCADE,
  repo TEXT NOT NULL,
  github_id TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS memory_note_aliases (
  old_id INTEGER PRIMARY KEY,
  note_id INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS memory (
  id             INTEGER PRIMARY KEY,
  scope          TEXT    NOT NULL,
  repo           TEXT    NOT NULL DEFAULT '',
  text           TEXT    NOT NULL,
  norm           TEXT    NOT NULL,             -- text normalized for duplicate checks
  tier           TEXT    NOT NULL,             -- pinned | aging | perishable
  until_cond     TEXT    NOT NULL DEFAULT '',  -- perishable: when it stops holding
  status         TEXT    NOT NULL,
  source         TEXT    NOT NULL,             -- user | worker
  lane_id        TEXT    NOT NULL DEFAULT '',  -- the lane whose worker wrote it
  corrects       INTEGER NOT NULL DEFAULT 0,   -- a note this one says is wrong
  created_at     INTEGER NOT NULL,
  reinforced_at  INTEGER NOT NULL,
  reinforced     INTEGER NOT NULL DEFAULT 0,   -- times confirmed or used since created
  archived_at    INTEGER NOT NULL DEFAULT 0,
  archive_reason TEXT    NOT NULL DEFAULT '',
  replaced_by    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS memory_scope ON memory(scope, repo, status);
CREATE INDEX IF NOT EXISTS memory_lane ON memory(lane_id);

-- What the kernel saw when a worker's remember matched a note in its scope,
-- kept for the digest and for measuring the matchers. kind is corroboration
-- (another lane saved a live note's text without it in its brief),
-- recall_miss (the text of an archived note) or shadow (what a matcher that
-- acts on nothing would have matched). note_id is the note matched, saved_id
-- the note the save left (the same, a restore, a new note, or 0 when
-- refused), outcome what the kernel did. undone_at marks a record set aside.
CREATE TABLE IF NOT EXISTS memory_matches (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  at        INTEGER NOT NULL,
  kind      TEXT    NOT NULL,
  matcher   TEXT    NOT NULL,
  score     REAL    NOT NULL,
  note_id   INTEGER NOT NULL,
  saved_id  INTEGER NOT NULL DEFAULT 0,
  outcome   TEXT    NOT NULL,
  lane_id   TEXT    NOT NULL,
  run_id    INTEGER NOT NULL,
  undone_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS memory_matches_note ON memory_matches(note_id);

-- The repo registry: the repos lanes run on, each under a short name a submit
-- can use instead of a path. path is the top level of the checkout lanes branch
-- from: the user's own, or a clone the kernel made (managed = 1) and removes with
-- the entry. delivery, when set, is the only delivery a dev lane of the repo may
-- use; base is the default base branch. config holds the check, review and judge
-- settings as JSON (devlane.RepoConfig), which used to live in repos.json.
CREATE TABLE IF NOT EXISTS repos (
  name       TEXT    PRIMARY KEY,
  path       TEXT    NOT NULL UNIQUE,
  origin     TEXT    NOT NULL DEFAULT '',
  managed    INTEGER NOT NULL DEFAULT 0,
  delivery   TEXT    NOT NULL DEFAULT '',
  base       TEXT    NOT NULL DEFAULT '',
  config     TEXT    NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL
);

-- Workspaces: the durable home of one body of work (docs/design/workspaces.md).
-- id 0 is default, whose root is $AK_HOME. root is '' for default, relative to
-- $AK_HOME when under it, else absolute and adopted. A removed row stays as a
-- tombstone, so a new workspace with its name gets a new id and no history.
CREATE TABLE IF NOT EXISTS workspaces (
  id          INTEGER PRIMARY KEY,
  name        TEXT    NOT NULL,
  root        TEXT    NOT NULL DEFAULT '',
  adopted     INTEGER NOT NULL DEFAULT 0,
  scope       TEXT    NOT NULL DEFAULT '',        -- the user's sentence for what belongs here
  status      TEXT    NOT NULL DEFAULT 'active',  -- active | archived | removed
  moving_to   TEXT    NOT NULL DEFAULT '',        -- set before a move's rename
  move_token  TEXT    NOT NULL DEFAULT '',        -- proves a -copy staging dir is ours
  repair      INTEGER NOT NULL DEFAULT 0,         -- a move committed, git repair still owed
  moved_from  TEXT    NOT NULL DEFAULT '',
  disk_bytes  INTEGER NOT NULL DEFAULT 0,
  disk_at     INTEGER NOT NULL DEFAULT 0,
  created_at  INTEGER NOT NULL,
  archived_at INTEGER NOT NULL DEFAULT 0,
  removed_at  INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS workspaces_name ON workspaces(name) WHERE status != 'removed';

-- A run's saved outputs, under <root>/artifacts/<lane>/<inc>.
CREATE TABLE IF NOT EXISTS artifacts (
  id           INTEGER PRIMARY KEY,
  workspace_id INTEGER NOT NULL,
  lane_id      TEXT    NOT NULL,
  run_id       INTEGER NOT NULL,
  name         TEXT    NOT NULL,                  -- in worker/ or kernel/
  source       TEXT    NOT NULL,                  -- the worker's original name if cleaning changed it
  kind         TEXT    NOT NULL,                  -- report | log | image | eval | file
  bytes        INTEGER NOT NULL,
  sha256       TEXT    NOT NULL,
  status       TEXT    NOT NULL DEFAULT 'saved',
  created_at   INTEGER NOT NULL,
  UNIQUE (run_id, name)
);

-- What ak mine took from the lanes that went wrong. A row with skill '' is
-- evidence a finished run mined. Any other row is evidence sent to that
-- skill's fix lane, written in the same transaction as the lane's submit.
CREATE TABLE IF NOT EXISTS mined (
  item    TEXT    NOT NULL,              -- <lane>:first_check, <lane>:blocking:<hash>, ...
  skill   TEXT    NOT NULL DEFAULT '',
  lane_id TEXT    NOT NULL DEFAULT '',   -- the fix lane, for a sent row
  at      INTEGER NOT NULL,              -- when a run last saw it, or sent it
  PRIMARY KEY (item, skill)
);

-- The typed verdict a report lane's review of a PR ended in, its latest one
-- per lane. head is the PR head the kernel fetched for the lane, never the
-- worker's word; verdict is the block as JSON (PRVerdict).
CREATE TABLE IF NOT EXISTS pr_verdicts (
  lane_id TEXT    PRIMARY KEY,
  repo    TEXT    NOT NULL,
  pr      INTEGER NOT NULL,
  head    TEXT    NOT NULL,
  verdict TEXT    NOT NULL,
  at      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS pr_verdicts_pr ON pr_verdicts(repo, pr, head);

-- A followed PR's latest merged-tree check, one per lane: its head merged
-- onto the tip of its base branch, then the repo's vet step and its tests on
-- the packages the PR touches. Both SHAs are the kernel's own git reads.
-- status is running until the check ends, then passed, failed, conflict or
-- error. A running row with no check behind it runs again.
CREATE TABLE IF NOT EXISTS merged_checks (
  lane_id    TEXT    PRIMARY KEY,
  head       TEXT    NOT NULL,
  branch     TEXT    NOT NULL,   -- the base branch
  base       TEXT    NOT NULL,   -- its tip the head was merged onto
  status     TEXT    NOT NULL,
  log        TEXT    NOT NULL DEFAULT '',
  detail     TEXT    NOT NULL DEFAULT '',  -- the kernel's one-line summary
  started_at INTEGER NOT NULL,
  ended_at   INTEGER NOT NULL DEFAULT 0
);

-- The kernel's merges of followed PRs (gated merging, issue 205), one row per
-- lane and head, never pruned. state is intent until the call's outcome is
-- known, then merged, held, shadow (would have merged, no call made) or
-- failed. gates is every gate the kernel checked, as JSON.
CREATE TABLE IF NOT EXISTS merges (
  id          INTEGER PRIMARY KEY,
  lane_id     TEXT    NOT NULL,
  repo        TEXT    NOT NULL,              -- PRRepoKey
  pr          INTEGER NOT NULL,
  pr_url      TEXT    NOT NULL,
  head        TEXT    NOT NULL,              -- the head merged, passed as sha
  base_branch TEXT    NOT NULL,
  base_sha    TEXT    NOT NULL DEFAULT '',   -- the base tip read before the call
  merge_sha   TEXT    NOT NULL DEFAULT '',
  method      TEXT    NOT NULL,
  grant_id    INTEGER NOT NULL,
  state       TEXT    NOT NULL,
  gate        TEXT    NOT NULL DEFAULT '',   -- the gate that held it
  gates       TEXT    NOT NULL DEFAULT '[]',
  detail      TEXT    NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL,
  ended_at    INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS merges_key ON merges(lane_id, head);

-- The user's standing approval for the kernel to merge a repo's PRs. Append
-- only: a change adds a row, and a repo's newest row is its grant. Only ak
-- repo merge writes one, with a merge_grant audit row in the same
-- transaction, and a grant without that audit row reads as off.
CREATE TABLE IF NOT EXISTS merge_grants (
  id          INTEGER PRIMARY KEY,
  repo        TEXT    NOT NULL,              -- the registry name
  origin      TEXT    NOT NULL DEFAULT '',   -- MemoryOriginKey
  mode        TEXT    NOT NULL CHECK (mode IN ('off', 'shadow', 'on')),
  method      TEXT    NOT NULL DEFAULT 'squash',
  hold_paths  TEXT    NOT NULL DEFAULT '[]',
  after_merge TEXT    NOT NULL DEFAULT '[]',
  set_by      TEXT    NOT NULL,              -- cli
  note        TEXT    NOT NULL DEFAULT '',
  at          INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS merge_grants_repo ON merge_grants(repo, id);

-- Decision docs: markdown the captain asks the user through, copied in at
-- register time so an edit to the file can't change what the user answered.
-- sha256 covers body and appendix and guards an answer against a newer
-- revision. Registering a name again closes its open row and adds the next
-- revision. answers is the latest send as JSON (store.DocAnswers), and the
-- doc_answer item is open while answered_at > read_at. AUTOINCREMENT, since
-- that item's key names the id.
CREATE TABLE IF NOT EXISTS docs (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  workspace_id     INTEGER,
  name             TEXT    NOT NULL,
  path             TEXT    NOT NULL,
  lane_id          TEXT    NOT NULL DEFAULT '',
  body             TEXT    NOT NULL,
  appendix         TEXT    NOT NULL DEFAULT '',
  appendix_problem TEXT    NOT NULL DEFAULT '',  -- why the appendix wasn't copied, if it wasn't
  sha256           TEXT    NOT NULL,
  revision         INTEGER NOT NULL DEFAULT 1,
  status           TEXT    NOT NULL DEFAULT 'open',  -- open | answered | closed
  answers          TEXT    NOT NULL DEFAULT '',
  answered_at      INTEGER NOT NULL DEFAULT 0,
  read_at          INTEGER NOT NULL DEFAULT 0,
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS docs_open ON docs(status, id);

-- What a run used, read from its transcript (runs.transcript) once it ended,
-- one row per run. Every number is the harness's own report, an estimate:
-- the worker can write the file. status is ok, partial (a line was cut or
-- wasn't JSON, or the file was too big; the numbers count what was read) or
-- missing (no file), and detail says what was left out. model and effort are
-- the last ones the transcript names, model_changes counts the changes it
-- records and model_change lists them. cost_est_usd is Claude Code's, and
-- nano_aiu and premium_requests are Copilot's.
CREATE TABLE IF NOT EXISTS run_usage (
  run_id             INTEGER PRIMARY KEY,
  source             TEXT    NOT NULL DEFAULT 'transcript',
  status             TEXT    NOT NULL,
  detail             TEXT    NOT NULL DEFAULT '',
  model              TEXT    NOT NULL DEFAULT '',
  effort             TEXT    NOT NULL DEFAULT '',
  model_changes      INTEGER NOT NULL DEFAULT 0,
  model_change       TEXT    NOT NULL DEFAULT '',
  input_tokens       INTEGER NOT NULL DEFAULT 0,
  output_tokens      INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  cost_est_usd       REAL    NOT NULL DEFAULT 0,
  nano_aiu           INTEGER NOT NULL DEFAULT 0,
  premium_requests   REAL    NOT NULL DEFAULT 0,
  compactions        INTEGER NOT NULL DEFAULT 0,
  read_at            INTEGER NOT NULL
);

-- The skills a run used, one row per use. source says what recorded it:
-- transcript (the usage harvest, from the run's transcript once it ended) or
-- hook (the PostToolUse spool, still to come). Both write here, so a new
-- source needs no new table. seq numbers a source's rows within a run, so
-- reading a run again adds nothing. how is invoked (a call of the harness's
-- skill tool) or read (review-core's SKILL.md in a tool result). ok is 1 or
-- 0 from the call's result, NULL when there was none. at is when it was
-- called. The worker can write every source, so a row is its own report.
CREATE TABLE IF NOT EXISTS run_skills (
  run_id  INTEGER NOT NULL,
  source  TEXT    NOT NULL,
  seq     INTEGER NOT NULL,
  skill   TEXT    NOT NULL,
  plugin  TEXT    NOT NULL DEFAULT '',
  how     TEXT    NOT NULL,
  ok      INTEGER,
  at      INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (run_id, source, seq)
);
