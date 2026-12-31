// Command ak is the agent-kernel CLI: the supervisor, captain commands, and
// the worker-side entry points (worker, mcp, hook) that run inside sessions.
package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/agy"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/claude"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/copilot"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/muse"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/term"
	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/apps/factory"
	"github.com/venkatsowrirajan/agent-kernel/internal/bearings"
	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/contain"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/goenv"
	"github.com/venkatsowrirajan/agent-kernel/internal/housekeep"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lock"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/session"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

const version = "0.1.0-dev"

const usage = `usage: ak <command> [flags] [args]

Captain:
  adopt [-review] REPO PR   enroll an open PR on its own branch (no forks), or
                            with -review any PR, forks too, only to review it
  approve-replies LANE ID... approve selected queued PR replies
  supervise [-harness H]    run the supervisor (holds the leader lock); SIGUSR1
                            restarts it in place on $AK_HOME/bin/ak
  supervise -restart        ask the running supervisor to restart in place on
                            $AK_HOME/bin/ak, and wait until it has
  backup [-o PATH]          write a consistent copy of ak.db (default: beside it)
  upgrade [-n] [-force]     fast-forward the plugin's source, back up ak.db, rebuild,
                            restart the supervisor in place and the dash; -n only
                            reports what would change, schema migration included
  submit -repo DIR [-base B] [-deliver pr|push|local] [-check CMD]...
         [-harness H] [-model ID] [-effort LEVEL]
         [-review-harness H] [-review-model ID] [-review-effort LEVEL]
         [-no-checks] [-review|-no-review] [-follow on|off] [-workspace W] TASK...
                            queue a coding task (TASK "-" reads stdin); -check
                            sets the commands that must pass before delivery,
                            -review adds a review by a fresh worker, -follow
                            on|off overrides the repo's setting for following
                            the PR until it merges
  submit -repo DIR -kind report TASK...
                            queue a question; the worker reports findings
                            and commits nothing
  submit -every WHEN|-at TIME [-name N] [-key K] [submit flags] TASK...
                            schedule the task instead of queueing it now: WHEN
                            is daily HH:MM, weekdays HH:MM, mon HH:MM or a
                            duration of 30m or more; -at runs it once; a
                            -key already used returns that schedule
  status [-json]            list lanes
  bearings [-json] [-repo R] [-since D]
                            whole current state: Your call, Recently landed,
                            Underway, Next; cached forge reads only, no writes
  show [-detail] LANE       lane detail: runs, questions, audit trail; a
                            typed PR review shows only the findings to act
                            on unless -detail
  attention [-detail] [-json]
                            what needs you now, and a cursor for -wait;
                            -detail gives each full next step
  attention -wait [-since CURSOR] [-timeout D] [-captain] [-session N] [-detail] [-json]
                            block until something new needs you; exits 124
                            when the timeout passes with nothing new;
                            -captain keeps the MCP tool names in next steps;
                            -session records the watch for the dashboard
  catchup [-since T] [-keep-mark] [-json]
                            what landed, stopped and runs since your last
                            catch-up, and every open question; moves your mark
                            to now (-since: 3h, 2d, 09:00, 2026-11-28 09:00)
  mode [present|away|quiet] [-note TEXT] [-preset merge-approved|decide|none] [-expected-return RFC3339] [-workspace W]
                            show or set your presence: away keeps questions
                            parked for you; away and quiet both keep silent
                            workers out of the notify command and attention
                            -wait; leaving away prints the catch-up
  board [on [-target tmux|herdr] | off]
                            show or set the board, a view of each live
                            worker: target tmux is a read-only tmux session
                            named ak on your own tmux server (tmux backend);
                            target herdr is a terminal per worker in the
                            Herdr space agent-kernel on your own hc core,
                            writable for workers on hc (off by default)
  skills pin [-repo URL] [-path DIR] TAG
                            pin a tag of the skills pack workers load (default
                            repo: github.com/venkatsowrirajan/software-factory-skills,
                            path: the repo's root);
                            off until pinned, and a lane keeps the version it
                            first launched with
  skills show               the pinned skills version, or none
  skills next SKILL [OUTCOME]
                            the moves the pinned pack's skill graph takes
                            after SKILL ends with OUTCOME (default done):
                            defaults first, [needs user] on a move that
                            needs the user's yes, and a loop's cap
  skills unpin              clear the pin: lanes that launch from now on load
                            no skills pack, and launched lanes keep theirs
  skills contract [-json]   the skills pack contract this kernel publishes:
                            layout, roles, start skills, the skill graph and
                            verdict JSON Schemas, worker and captain tools
                            (docs/pack-contract.md)
  scorecard [-since T] [-failures] [-json]
                            score the dev lanes by the skills version they
                            loaded: first passes, blocking findings, follow
                            rounds and questions per PR (lanes that reached
                            a PR only), rulings and undos. -failures lists
                            the lanes that went wrong, with a PR or not
  metrics [-since T] [-by F | -skills] [-json]
                            velocity, time in state, staleness, failures,
                            flaky checks and concurrent runs since T
                            (default 7d), read-only; -by groups by pack,
                            harness, model or effort
  mine -repo R [-since T] [-lookback D] [-n]
                            turn the dev lanes that went wrong into fix lanes
                            on the skills repo R (a registered name or a
                            checkout): one PR lane per worker skill the
                            evidence names, each asking for a skill change
                            and an eval task. The store keeps what was mined,
                            so a run sends only new evidence. -n prints the
                            briefs and submits nothing
  mine -import FILE         carry over a tools/mine .mine-mark file
  ruling undo ID            mark a worker's ruling (ak show lists them) undone;
                            the lane's change still holds it until you steer
                            or retry the lane
  answer LANE TEXT...       answer the lane's open question
  steer LANE TEXT...        send the lane's worker new instructions (TEXT "-"
                            reads stdin); a running worker is told at once
  pause|resume|cancel|retry LANE
  follow LANE [-off]        follow a done lane's PR until it merges: the worker
                            fixes review comments, failing checks and conflicts,
                            and the kernel cleans up after the merge; also
                            picks up a closed PR that was reopened; -off stops
  cleanup LANE              remove a finished lane's worktree and branch; refused
                            unless the work is safe: pushed to origin or in the
                            base branch (pr, push), merged into the base branch
                            (local); a followed PR is cleaned up once it merges
  discard LANE              delete the worktree and branch even if unlanded
                            (queued, parked or finished lanes; cancel a running one)
  redrive EVENT             requeue a dead event
  post-review [-at-move N] LANE
                            post a finished PR review lane's typed verdict on
                            its PR as one GitHub review (never an approval)
  notify resend NOTE        send again a note the notify command failed to
                            send, or whose outcome is unknown (the id in a
                            notify_failed item); sent on a later tick; one
                            with an unknown outcome is refused while away
                            answer, retry, steer, redrive, cleanup, post-review
                            and notify resend take -mandate TEXT before
                            LANE/EVENT/NOTE while away
  reply-dashboard -message ID -text TEXT
                            reply to a message the user sent from the
                            dashboard; the page shows it
  doc add|list|show|close [flags] [args]
                            decision docs the user answers on the dashboard;
                            ak doc -h
  away-action -mandate TEXT -action TEXT [-question TEXT -reason TEXT]
                            log an action taken outside the kernel while away
  checks [-repo DIR] [-set CMD]... [-auto] [-off] [-timeout MIN] [-review on|off]
         [-review-harness H] [-review-model ID] [-review-effort LEVEL] [-follow on|off] [-follow-rounds N]
         [-pr-review on|off]
                            show or change the checks a repo's lanes run before
                            delivery, whether a fresh worker reviews them,
                            whether the kernel follows their PRs and reviews
                            each new head (saved in AK_HOME; default: detected
                            checks, no review, follow on with 5 fix rounds,
                            PR review on)
  lane-checks LANE [-set CMD]... [-auto] [-off] [-review on|off|repo]
         [-review-harness H] [-review-model ID] [-review-effort LEVEL]
                            change one lane's checks or review
  repo list|add|remove|merge [flags] [NAME]
                            the repos submit -repo can name; ak repo -h says more
  merge list|show|pause|resume [flags] [ID]
                            each repo's merge grant and the kernel's merge
                            records; ak merge -h says more
  workspace list|show|add|set|adopt [flags] [NAME]
                            workspaces and the checkout dirs their repos live
                            in; ak workspace -h says more
  memory list|add|confirm|forget|revise [flags] [args]
                            notes kept between tasks, which every worker's
                            brief carries; ak memory -h says more
  todo add|ls|done [flags] [args]
                            captain work kept between sessions; ak todo -h
  schedule list [-all]|pause ID|resume ID|remove ID
                            schedules made by submit -every or -at; ak
                            schedule -h says more
  events [-status S] [-lane L] [-n N]
  mcp-captain [-no-autostart] [-session-backend B] [-workspace W]
                            captain MCP server on stdio, for Claude Code or
                            Copilot CLI; starts a supervisor if none is running
  dash [-addr 127.0.0.1:43781] [-open]
                            the dashboard on localhost, a headless service in
                            its own process: starts it if none serves this
                            home, then prints a fresh one-use login address
                            (-open opens it in your browser without putting
                            it in argv)
  dash login [-open]        a fresh login address from the running dashboard
  dash status|stop          show or stop the running dashboard
  dash restart [-addr A] [-open]
                            stop it and start a new one, on the same address
                            unless -addr says otherwise
  dash -foreground [-addr A] [-open]
                            serve in this process until interrupted, for
                            debugging; never from a captain's session
  doctor [-live] [-json]    check this machine can run lanes, including whether
                            a worker would be logged in (-live sends a test prompt),
                            and list registered repos below the quality floor
  ensure [-json] [-no-dash] [-session-backend B]
                            take this machine to a working agent-kernel in one
                            step: run check_setup's checks (not the quality
                            floor), build the plugin's ak if it is missing or
                            older than its source, start a supervisor if none
                            is running (one that is stuck or out of date needs
                            you), and start ak dash in its own process if none
                            serves. Each step is ok, fixed or needs you; exits
                            non-zero while something needs you. Installs
                            nothing and changes no logins
  version

Worker side (run by the kernel inside a session):
  worker progress|needs_decision|blocked|complete|fail|remember|ruling [flags]
  worker read               print and acknowledge the captain's messages
  mcp                       worker MCP server on stdio
  contain [-cap N] [-reason FILE] -- CMD [ARG]...
                            run CMD in a user namespace of its own, killed
                            whole at N tasks (writing FILE) and swept when it
                            exits; the kernel wraps worker sessions in it
  hook claude|copilot EVENT Claude Code or Copilot CLI hook entry point
  session-context [pre-compact|prompt|compact]
                            the plugin's SessionStart hook: prints the routing
                            rule and the user's notes as hook output, and after
                            a compaction a short kernel snapshot; pre-compact is
                            its PreCompact hook, which prints what the summary
                            should keep; prompt and compact are its Copilot CLI
                            hooks, which give the context once per session and
                            again, with the snapshot, after a compaction
  statusline [copilot]      a status line command: reads the host's status line
                            JSON and prints the session's mode and how many
                            items need you, from a quick local read

Environment: AK_HOME (default ~/.agent-kernel),
AK_CLAUDE (claude, or a launcher that execs it, such as <your launcher>; a launcher
picks and may update the claude it runs), AK_AGY (agy, for lanes submitted with
-harness agy; with the default, a supervisor that finds no agy on PATH runs
without it), AK_COPILOT (copilot, for -harness copilot, skipped the same way),
AK_GH, AK_ALLOW_UNVERIFIED=1,
AK_HARNESS (default harness, else claude-code), AK_MODEL (default model),
AK_COPILOT_MODEL, AK_CLAUDE_MODEL (per-harness model defaults),
AK_REASONING_EFFORT, AK_COPILOT_REASONING_EFFORT, AK_CLAUDE_REASONING_EFFORT,
AK_REVIEW_REASONING_EFFORT (review effort override),
AK_REVIEW_HARNESS, AK_REVIEW_MODEL (review defaults),
AK_MAX_LIVE (-max-live's default, else 20, also for a supervisor the MCP
server starts), AK_MAX_CHECKS (-max-checks' default, else 3, set the same way),
AK_GO_P (-p for workers' and checks' go commands, else 6, 0 for none),
AK_PROC_CAP (tasks, threads included, one worker run or check may have at once,
else 4096, 0 for no cap; the kernel kills a run whole at its cap),
AK_LAUNCH_MAX_LOAD, AK_LAUNCH_MIN_MEM_GB, AK_LAUNCH_MIN_DISK_GB,
AK_LAUNCH_MAX_IOWAIT (below the cap, a queued lane waits while the 1-minute
load average is above 0.8 per CPU, available memory is below 4 GiB, the
worktrees' filesystem has under 5 GiB free, or I/O wait is above 50%; in a
cgroup v2 container with a CPU quota, its own CPU use over 0.8 of the quota
counts instead of the load; 0 turns a check off, the first lane always
starts, and past it one lane starts per 45s),
AK_SESSION_BACKEND (tmux or hc), AK_BOARD_SOCKET (the tmux -L socket the board
uses; default: your tmux server), AK_BOARD_TARGET (tmux or herdr, the target ak
board on takes without -target), AK_BOARD_HC_SOCKET (the hc core the herdr board
uses; default: hc session default), AK_BOARD_HISTORY (scrollback lines a herdr
board viewer of an hc run starts with; default 10000, 0 for none), AK_HC, AK_HC_SESSION, AK_HC_SOCKET,
AK_HC_ENV (NAME=VALUE,... added to hc calls only, e.g. a lab core's XDG dirs),
AK_PASS_ENV (extra variables workers get from the supervisor, e.g. "MY_PROXY_*"),
AK_NOTIFY_CMD (a shell command the supervisor runs for each new attention item,
with the item as JSON on stdin; a failed run is retried, and a note that can't
be sent shows in ak attention for ak notify resend),
AK_UNMERGED_CLEANUP_DAYS (days before the kernel cleans up a lane whose PR
closed without merging, default 7; see docs/configuration.md),
AK_EVENT_RETENTION_DAYS (days the kernel keeps done hook events of exited runs
and finished timers, default 3, 0 keeps them all; see docs/configuration.md).
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	flush := func() {}
	switch cmd {
	case "status", "show", "attention", "events", "catchup", "bearings", "mode", "board", "memory", "repo", "workspace", "skills", "ruling", "scorecard", "metrics", "mine", "todo", "schedule", "merge", "doc":
		flush = cleanStdout()
	}
	var err error
	switch cmd {
	case "supervise":
		err = supervise(args)
	case "submit":
		err = submit(args)
	case "adopt":
		err = adopt(args)
	case "status":
		err = status(args)
	case "show":
		err = show(args)
	case "attention":
		err = attention(args)
	case "catchup":
		err = catchup(args)
	case "bearings":
		err = bearingsCmd(args)
	case "mode":
		err = mode(args)
	case "away-action":
		err = awayAction(args)
	case "reply-dashboard":
		err = replyDashboard(args)
	case "board":
		err = board(args)
	case "skills":
		err = skillsCmd(args)
	case "ruling":
		err = rulingCmd(args)
	case "notify":
		if len(args) == 0 || args[0] != "resend" {
			err = errors.New(notifyUsage)
			break
		}
		err = command(supervisor.CmdResendNote, args[1:])
	case "scorecard":
		err = scorecard(args)
	case "metrics":
		err = metrics(args)
	case "mine":
		err = mine(args)
	case supervisor.CmdFollow:
		err = follow(args)
	case "approve-replies":
		err = command(supervisor.CmdApproveReplies, args)
	case "post-review":
		err = command(supervisor.CmdPostReview, args)
	case supervisor.CmdAnswer, supervisor.CmdPause, supervisor.CmdResume, supervisor.CmdCancel, supervisor.CmdRetry,
		supervisor.CmdCleanup, supervisor.CmdDiscard, supervisor.CmdRedrive, supervisor.CmdSteer:
		err = command(cmd, args)
	case "events":
		err = events(args)
	case "checks":
		err = repoChecks(args)
	case "lane-checks":
		err = laneChecks(args)
	case "memory":
		err = memoryCmd(args)
	case "todo":
		err = todoCmd(args)
	case "schedule":
		err = scheduleCmd(args)
	case "doc":
		err = docCmd(args)
	case "repo":
		err = repoCmd(args)
	case "merge":
		err = mergeCmd(args)
	case "workspace":
		err = workspaceCmd(args)
	case "worker":
		err = workerCmd(args)
	case "mcp":
		err = mcpCmd()
	case "contain":
		os.Exit(contain.Main(args, os.Stderr))
	case "mcp-captain":
		err = mcpCaptain(args)
	case "hook":
		hook(args) // never fails the harness
	case "session-context":
		sessionContext(args, os.Stdin, os.Stdout) // never fails the session
	case "statusline":
		statusLine(args, os.Stdin, os.Stdout) // never fails the status line
	case "doctor":
		err = doctor(args)
	case "dash":
		err = dashCmd(args)
	case "ensure":
		err = ensure(args)
	case "version":
		err = versionCmd()
	case "backup":
		err = backupCmd(args)
	case "upgrade":
		err = upgradeCmd(args)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "ak: unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	flush()
	if err != nil {
		fmt.Fprintln(os.Stderr, "ak:", clean(err.Error()))
		if errors.Is(err, worker.ErrStale) {
			os.Exit(3)
		}
		var ec *exitCodeError
		if errors.As(err, &ec) {
			os.Exit(ec.code)
		}
		os.Exit(1)
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// envMaxLive is -max-live's default. The supervisor the captain's MCP server
// starts inherits its environment, so this is how chat sets the cap.
func envMaxLive() (int, error) { return envCount("AK_MAX_LIVE", supervisor.DefaultMaxLive) }

// envMaxChecks is -max-checks' default, set the same way.
func envMaxChecks() (int, error) { return envCount("AK_MAX_CHECKS", supervisor.DefaultMaxChecks) }

// envCount reads the positive whole number in variable name, def if unset.
func envCount(name string, def int) (int, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return def, fmt.Errorf("%s: want a positive whole number, got %q", name, v)
	}
	return n, nil
}

func home() string {
	h := os.Getenv("AK_HOME")
	if h == "" {
		u, _ := os.UserHomeDir()
		h = filepath.Join(u, ".agent-kernel")
	}
	abs, err := filepath.Abs(h)
	if err != nil {
		return h
	}
	return abs
}

func openStore() (*store.Store, error) {
	h := home()
	if err := os.MkdirAll(h, 0o700); err != nil {
		return nil, err
	}
	return store.Open(supervisor.DBPath(h))
}

func now() int64 { return time.Now().Unix() }

// homeTag names the tmux socket and hc session private to one kernel home,
// since reconcile kills sessions on it that no run owns.
func homeTag(h string) string {
	sum := sha256.Sum256([]byte(h))
	return "ak-" + hex.EncodeToString(sum[:4])
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// hcEnv parses AK_HC_ENV, NAME=VALUE entries separated by commas or newlines,
// into the environment added to hc calls only. HC_* names are refused: the
// kernel pins hc's routing itself.
func hcEnv() (env, bad []string) {
	for _, kv := range strings.FieldsFunc(os.Getenv("AK_HC_ENV"), func(r rune) bool { return r == ',' || r == '\n' }) {
		kv = strings.TrimSpace(kv)
		if kv == "" {
			continue
		}
		if k, _, ok := strings.Cut(kv, "="); !ok || !envName.MatchString(k) || strings.HasPrefix(k, "HC_") {
			bad = append(bad, kv)
			continue
		}
		env = append(env, kv)
	}
	return env, bad
}

// backends are the session backends of a kernel home, by name. AK_HC_SESSION
// and AK_HC_SOCKET move hc terminals onto another core session; ownership
// stays with the home. AK_HC_ENV reaches hc and so a core it starts, such as
// a lab core's XDG dirs, without being in the supervisor's own environment.
func backends(h string) map[string]session.Backend {
	tag := homeTag(h)
	env, _ := hcEnv()
	return map[string]session.Backend{
		"tmux": session.Tmux{Socket: tag},
		"hc": session.Hc{Bin: envOr("AK_HC", "hc"), Session: envOr("AK_HC_SESSION", tag),
			Socket: os.Getenv("AK_HC_SOCKET"), Owner: tag, Env: env},
	}
}

// herdrBoard is the Herdr board of a kernel home: viewers on the user's
// own hc core (AK_BOARD_HC_SOCKET, else hc session default) of the home's
// runs on its private tmux server or hc core.
func herdrBoard(h string, bs map[string]session.Backend) *session.Herdr {
	tag := homeTag(h)
	b := &session.Herdr{Bin: envOr("AK_HC", "hc"), Socket: os.Getenv("AK_BOARD_HC_SOCKET"), Home: tag, Private: tag,
		Folder: filepath.Join(h, "herdr", session.HerdrSpace), History: boardHistory()}
	if hc, ok := bs["hc"].(session.Hc); ok {
		b.Kernel = hc
	}
	return b
}

// boardHistory reads AK_BOARD_HISTORY, the scrollback lines a Herdr board
// viewer of a run on hc starts with, as session.Herdr.History takes it:
// unset is the default, 0 none. A value that isn't a whole number is
// reported and the default kept.
func boardHistory() int {
	v := strings.TrimSpace(os.Getenv("AK_BOARD_HISTORY"))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		fmt.Fprintf(os.Stderr, "ak: AK_BOARD_HISTORY=%q is not a whole number of lines; using %d\n", v,
			session.DefaultHistory)
		return 0
	}
	if n == 0 {
		return -1
	}
	return n
}

// attach returns the command that attaches to r's session on the backend r
// was started on, and the keys that detach from it.
func attach(h string, r *store.Run) (cmd, detach string) {
	b := backends(h)[r.Backend]
	if b == nil {
		return "", ""
	}
	if r.Backend == "hc" {
		return b.Attach(r.SessionName), `Ctrl-\`
	}
	return b.Attach(r.SessionName), "Ctrl-b d"
}

// fingerprintFlags are the supervise flags that override a fingerprinted
// setting, by the setting's variable.
var fingerprintFlags = map[string]string{"session-backend": "AK_SESSION_BACKEND", "harness": "AK_HARNESS",
	"allow-unverified": "AK_ALLOW_UNVERIFIED", "claude": "AK_CLAUDE", "copilot": "AK_COPILOT", "agy": "AK_AGY", "muse": "AK_MUSE",
	"gh": "AK_GH", "pass-env": "AK_PASS_ENV", "max-live": "AK_MAX_LIVE", "max-checks": "AK_MAX_CHECKS", "notify-cmd": "AK_NOTIFY_CMD"}

// superviseOpts are the values ak supervise's flags parse into.
type superviseOpts struct {
	interval, notifyTimeout, deliverTimeout, prepTimeout, followEvery, restartWait   *time.Duration
	maxLive, maxChecks                                                               *int
	allow, restart                                                                   *bool
	claudeBin, harness, agyBin, copilotBin, museBin, gh, backend, passEnv, notifyCmd *string
}

// superviseFlags defines ak supervise's flags, whose defaults come from the
// environment. envErr is a bad AK_MAX_LIVE or AK_MAX_CHECKS, which matters
// only when its flag isn't given.
func superviseFlags() (fs *flag.FlagSet, f superviseOpts, envErr map[string]error) {
	fs = flag.NewFlagSet("supervise", flag.ContinueOnError)
	defLive, liveErr := envMaxLive()
	defChecks, checksErr := envMaxChecks()
	envErr = map[string]error{"max-live": liveErr, "max-checks": checksErr}
	f.interval = fs.Duration("interval", 2*time.Second, "tick interval")
	f.maxLive = fs.Int("max-live", defLive, fmt.Sprintf("lanes running at once (default $AK_MAX_LIVE, else %d)", supervisor.DefaultMaxLive))
	f.maxChecks = fs.Int("max-checks", defChecks,
		fmt.Sprintf("lanes' checks running at once, the rest waiting their turn (default $AK_MAX_CHECKS, else %d)", supervisor.DefaultMaxChecks))
	f.allow = fs.Bool("allow-unverified", os.Getenv("AK_ALLOW_UNVERIFIED") == "1", "launch harness versions outside the verified range")
	f.claudeBin = fs.String("claude", envOr("AK_CLAUDE", "claude"), "claude binary")
	f.harness = fs.String("harness", supervisor.DefaultHarness(), "default worker harness: claude-code, copilot, agy or muse")
	f.agyBin = fs.String("agy", envOr("AK_AGY", "agy"), "agy binary, for lanes submitted with -harness agy; the default is skipped if not on PATH")
	f.copilotBin = fs.String("copilot", envOr("AK_COPILOT", "copilot"),
		"copilot binary, for lanes submitted with -harness copilot; the default is skipped if not on PATH")
	f.museBin = fs.String("muse", envOr("AK_MUSE", "muse-cli"),
		"muse-cli binary, for lanes submitted with -harness muse; the default is skipped if not on PATH")
	f.gh = fs.String("gh", envOr("AK_GH", "gh"), "gh binary")
	f.backend = fs.String("session-backend", envOr("AK_SESSION_BACKEND", "tmux"), "where new runs start: tmux or hc")
	f.passEnv = fs.String("pass-env", os.Getenv("AK_PASS_ENV"),
		"more variables (NAME or PREFIX*, comma separated) to pass to workers besides the Claude login set")
	f.notifyCmd = fs.String("notify-cmd", os.Getenv("AK_NOTIFY_CMD"),
		"shell command run at most once per new attention item, with the item as JSON on stdin")
	f.notifyTimeout = fs.Duration("notify-timeout", 10*time.Second, "how long -notify-cmd may run")
	f.deliverTimeout = fs.Duration("deliver-timeout", 5*time.Minute, "how long one delivery's git and gh calls may take, under the 10m event claim")
	f.prepTimeout = fs.Duration("prep-timeout", supervisor.DefaultPrepTimeout, "how long making one lane's worktree (fetches and checkout) may take")
	f.followEvery = fs.Duration("follow-every", 3*time.Minute, "how often the kernel reads each PR it follows")
	f.restart = fs.Bool("restart", false, "ask the running supervisor to restart itself in place on the build in $AK_HOME/bin, and wait until it has")
	f.restartWait = fs.Duration("restart-wait", 2*time.Minute, "with -restart, how long to wait")
	return fs, f, envErr
}

// flagFingerprint is the fingerprint of a supervisor in h running self,
// started with getenv's environment and fs's parsed flags. Flags given
// override their variables, so it records them as such.
func flagFingerprint(fs *flag.FlagSet, getenv func(string) string, h, self string) supervisor.Fingerprint {
	fp := supervisor.EnvFingerprint(getenv, h, self)
	fs.Visit(func(f *flag.Flag) {
		if name := fingerprintFlags[f.Name]; name != "" {
			fp.Set(name, f.Value.String(), true)
		}
	})
	return fp
}

func superviseMain(args []string, usr1 <-chan os.Signal, restartErr string, opened func()) error {
	fs, f, envErr := superviseFlags()
	interval, maxLive, allow, claudeBin, harness, agyBin, copilotBin, museBin := f.interval, f.maxLive, f.allow, f.claudeBin, f.harness, f.agyBin, f.copilotBin, f.museBin
	gh, backend, passEnv, notifyCmd, notifyTimeout, deliverTimeout := f.gh, f.backend, f.passEnv, f.notifyCmd, f.notifyTimeout, f.deliverTimeout
	prepTimeout, followEvery, restart, restartWait := f.prepTimeout, f.followEvery, f.restart, f.restartWait
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *restart {
		return restartCmd(home(), *restartWait)
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for _, c := range []struct {
		name string
		v    int
	}{{"max-live", *maxLive}, {"max-checks", *f.maxChecks}} {
		switch {
		case given[c.name] && c.v < 1:
			return fmt.Errorf("-%s: want a positive whole number, got %d", c.name, c.v)
		case !given[c.name] && envErr[c.name] != nil:
			return envErr[c.name]
		}
	}
	gate, err := supervisor.GateFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	pass, bad := claude.PassPatterns(*passEnv)
	if len(bad) > 0 {
		return fmt.Errorf("-pass-env: not a variable name or PREFIX*: %s", strings.Join(bad, ", "))
	}
	keep, err := housekeep.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	goSet, err := goenv.FromEnv(os.Getenv, "/")
	if err != nil {
		return err
	}
	if goSet.ProcCap, err = contain.CapFromEnv(os.Getenv); err != nil {
		return err
	}
	if goSet.ProcCap > 0 {
		// Asked once here, so no session or check pays for a wrapper that
		// can only say it can't contain anything. doctor warns about it too.
		if err := contain.Available(); err != nil {
			fmt.Fprintf(os.Stderr, "ak: process containment is unavailable, so lanes run with no process cap: %v\n", err)
			goSet.ProcCap = 0
		}
	}
	agyPass, _ := agy.PassPatterns(*passEnv)
	copilotPass, _ := copilot.PassPatterns(*passEnv)

	if _, bad := hcEnv(); len(bad) > 0 {
		return fmt.Errorf("AK_HC_ENV: not NAME=VALUE, or an HC_* name: %s", strings.Join(bad, ", "))
	}

	h := home()
	bs := backends(h)
	if bs[*backend] == nil {
		return fmt.Errorf("unknown session backend %q (want tmux or hc)", *backend)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return err
	}
	bin, err := claude.ResolveBin(*claudeBin)
	if err != nil && (*harness == "claude-code" || *claudeBin != "claude") {
		return fmt.Errorf("claude binary: %w", err)
	}
	claudeFound := err == nil
	ad := &claude.Adapter{Backend: bs[*backend], Bin: bin, Pass: pass}
	for name, b := range bs {
		if name != *backend {
			ad.Others = append(ad.Others, b)
		}
	}
	var harnesses []adapter.Adapter
	agyPath, err := term.ResolveBin(*agyBin)
	switch {
	case err == nil:
		harnesses = append(harnesses, &agy.Adapter{Backend: ad.Backend, Others: ad.Others, Bin: agyPath, Pass: agyPass})
	case *agyBin != "agy" || *harness == "agy":
		return fmt.Errorf("agy binary: %w", err)
	}
	copilotPath, err := term.ResolveBin(*copilotBin)
	switch {
	case err == nil:
		harnesses = append(harnesses, &copilot.Adapter{Backend: ad.Backend, Others: ad.Others, Bin: copilotPath,
			Pass: copilotPass, Home: h})
	case *copilotBin != "copilot" || *harness == "copilot":
		return fmt.Errorf("copilot binary: %w", err)
	}
	musePath, err := term.ResolveBin(*museBin)
	switch {
	case err == nil:
		harnesses = append(harnesses, muse.New(ad.Backend, ad.Others, musePath, pass))
	case *museBin != "muse-cli" || *harness == "muse":
		return fmt.Errorf("muse binary: %w", err)
	}
	var primary adapter.Adapter
	if claudeFound {
		harnesses = append(harnesses, ad)
	}
	var others []adapter.Adapter
	for _, a := range harnesses {
		if a.Name() == *harness {
			primary = a
		} else {
			others = append(others, a)
		}
	}
	if primary == nil {
		return fmt.Errorf("default harness %q is not available, choose claude-code, copilot, agy or muse and install its binary", *harness)
	}
	harnesses = others
	fp := flagFingerprint(fs, os.Getenv, h, self)
	cfg := supervisor.Config{Home: h, AKBin: self, Backend: *backend, Adapter: primary, Fingerprint: &fp,
		Harnesses: harnesses, Forge: devlane.GH{Bin: *gh}, MaxLive: *maxLive, MaxChecks: *f.maxChecks, Go: goSet, Gate: gate, AllowUnverified: *allow,
		NotifyCmd: *notifyCmd, NotifyTimeout: *notifyTimeout, DeliverTimeout: *deliverTimeout,
		PrepTimeout: *prepTimeout, Board: &session.Board{Socket: os.Getenv("AK_BOARD_SOCKET"), Private: homeTag(h)},
		Herdr:       herdrBoard(h, bs),
		FollowEvery: max(int64(followEvery.Seconds()), 1), Keep: keep}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	for {
		next, err := superviseOnce(ctx, cfg, ad, primary, harnesses, *interval, *maxLive, *claudeBin, bin, *gh, restartErr, usr1, opened)
		if next == "" || err != nil {
			return err
		}
		// The pid, environment, working directory and log descriptors stay;
		// only the binary changes. The new image opens the store (upgrading
		// it), takes the leader lock again and adopts the live workers.
		// The new image goes back to this build if it can't start.
		fmt.Fprintf(os.Stderr, "ak: restarting in place on %s\n", next)
		err = writeRestartNote(h, restartNote{From: self})
		if err == nil {
			// runUntilRestart removed this build's fingerprint. The new
			// build records its own as it opens, and an open that fails
			// removes it again before this build is back, which records
			// its own once more.
			err = syscall.Exec(next, os.Args, os.Environ())
			os.Remove(restartNotePath(h))
		}
		restartErr = fmt.Sprintf("restart failed: exec %s: %v", next, err)
		fmt.Fprintf(os.Stderr, "ak: %s; carrying on with %s\n", restartErr, self)
	}
}

// superviseOnce opens the supervisor, runs it and closes it. It returns the
// build to restart on when a SIGUSR1 asked for one. restartErr is why the
// last restart failed, recorded for ak supervise -restart.
func superviseOnce(ctx context.Context, cfg supervisor.Config, ad *claude.Adapter, primary adapter.Adapter,
	harnesses []adapter.Adapter, interval time.Duration, maxLive int, claudeBin, bin, gh, restartErr string,
	usr1 <-chan os.Signal, opened func()) (string, error) {
	h := cfg.Home
	cfg.Opened = func(q store.Q, epoch int64) error {
		if failOpen {
			return errors.New("failing a restarted supervisor as it opens, for a test")
		}
		if err := writeRestart(q, restartRecord{Epoch: epoch, PID: os.Getpid(), Build: cfg.AKBin, Error: restartErr}); err != nil {
			return fmt.Errorf("record restart: %w", err)
		}
		return nil
	}
	sv, err := supervisor.Open(cfg)
	var held *lock.HeldError
	if errors.As(err, &held) && held.Owner != nil {
		return "", fmt.Errorf("another supervisor holds %s (pid %d on %s)", supervisor.LockPath(h), held.Owner.PID,
			held.Owner.Host)
	}
	if err != nil {
		return "", err
	}
	defer sv.Close()
	opened()
	devlane.UseAccounts(sv.S.DB, gh)
	where := "tmux -L " + homeTag(h)
	if hc, ok := ad.Backend.(session.Hc); ok {
		where = "hc session " + hc.Session
	}
	lanes := "lanes"
	if maxLive == 1 {
		lanes = "lane"
	}
	fmt.Fprintf(os.Stderr, "ak: supervising %s (%s), up to %d live %s\n", h, where, maxLive, lanes)
	fmt.Fprintf(os.Stderr, "ak: default harness: %s\n", primary.Name())
	if primary.Name() == "claude-code" && claudeBin != "claude" {
		fmt.Fprintf(os.Stderr, "ak: workers start through %s\n", bin)
	}
	if primary.Name() == "claude-code" {
		switch names := ad.LoginEnvNames(); {
		case len(names) > 0:
			fmt.Fprintf(os.Stderr, "ak: workers get %s from this environment\n", strings.Join(names, " "))
		case claudeBin == "claude":
			fmt.Fprintln(os.Stderr, "ak: no login variables in this environment; workers rely on a stored claude login")
		default:
			fmt.Fprintln(os.Stderr, "ak: no login variables in this environment; workers rely on the launcher or a stored claude login")
		}
	}
	for _, a := range harnesses {
		switch a := a.(type) {
		case *agy.Adapter:
			fmt.Fprintf(os.Stderr, "ak: lanes submitted with -harness agy start through %s\n", a.Bin)
		case *copilot.Adapter:
			fmt.Fprintf(os.Stderr, "ak: lanes submitted with -harness copilot start through %s\n", a.Bin)
		case *claude.Adapter:
			if a.Name() == muse.Name {
				fmt.Fprintf(os.Stderr, "ak: lanes submitted with -harness muse start through %s\n", a.Bin)
			}
		}
	}
	return runUntilRestart(ctx, sv, interval, h, cfg.AKBin, usr1)
}

func submit(args []string) error {
	fs := flag.NewFlagSet("submit", flag.ExitOnError)
	repo := fs.String("repo", ".", "a registered repo's name (ak repo list), or a checkout's path")
	base := fs.String("base", "", "base branch (default: origin's default); pull/N/head or <remote>/<branch> start from a PR's head or another remote's branch")
	title := fs.String("title", "", "lane title (default: first line of the task)")
	kind := fs.String("kind", "dev", "dev: change the code and deliver it; report: investigate or answer, ending with findings and no commit")
	deliver := fs.String("deliver", "", "dev lanes: pr (default): push and open a PR; push: push, no PR; local: push nothing, leave the branch to merge")
	file := fs.String("f", "", "read the task from a file")
	var checks multi
	fs.Var(&checks, "check", "dev lanes: a command that must pass in the worktree before delivery (repeatable); default: the repo's saved checks, else detected ones")
	noChecks := fs.Bool("no-checks", false, "dev lanes: run no checks before delivery")
	review := fs.Bool("review", false, "dev lanes: a fresh worker reviews the change after its checks pass (default: the repo's setting)")
	noReview := fs.Bool("no-review", false, "dev lanes: no review, whatever the repo's setting")
	harness := fs.String("harness", "", "worker harness (default: repo, then AK_HARNESS, then claude-code)")
	model := fs.String("model", "", "worker model ID, passed unchanged (default: repo, then harness model environment)")
	effort := fs.String("effort", "", "worker reasoning effort, passed unchanged (default: repo, then harness effort environment)")
	reviewHarness := fs.String("review-harness", "", "reviewer harness (default: repo, then AK_REVIEW_HARNESS, then worker harness)")
	reviewModel := fs.String("review-model", "", "reviewer model ID (default: repo, then AK_REVIEW_MODEL, then harness model environment)")
	reviewEffort := fs.String("review-effort", "", "reviewer reasoning effort (default: repo, then AK_REVIEW_REASONING_EFFORT, then harness effort environment)")
	pr := fs.String("pr", "", "report lanes: a PR on the repo's origin to review, by number or URL; the kernel fetches its head and context for the worker")
	skill := fs.String("skill", "", "report lanes: the pinned pack's skill to start with, such as clarify; it picks the role the lane loads (default: the review role)")
	follow := fs.String("follow", "", "pr delivery: on or off, whether the kernel follows the PR until it merges (default: the repo's setting, else on)")
	workspace := fs.String("workspace", "", "the workspace the lane goes in (ak workspace list), or default (default: the one the repo is homed in, else default)")
	wait := fs.Duration("wait", 30*time.Second, "how long to wait for the supervisor to accept it")
	every := fs.String("every", "", "schedule it instead: daily HH:MM, weekdays HH:MM, a day and a time such as mon 09:00, or a duration of 30m or more")
	at := fs.String("at", "", "schedule it once instead: HH:MM, YYYY-MM-DD HH:MM, RFC 3339 or a duration from now such as 90m")
	name := fs.String("name", "", "with -every or -at: the schedule's name")
	key := fs.String("key", "", "with -every or -at: an idempotency key; a key already used returns that schedule and makes no other")
	fs.Parse(args)
	scheduled := *every != "" || *at != ""
	if !scheduled && (*name != "" || *key != "") {
		return errors.New("-name and -key go with -every or -at")
	}
	if scheduled && os.Getenv("AK_TOKEN") != "" {
		return errors.New("schedules are made at the user's word, and this is a worker run (AK_TOKEN is set)")
	}
	task := strings.Join(fs.Args(), " ")
	if *file != "" || task == "-" {
		src := os.Stdin
		if *file != "" {
			f, err := os.Open(*file)
			if err != nil {
				return err
			}
			defer f.Close()
			src = f
		}
		b, err := io.ReadAll(src)
		if err != nil {
			return err
		}
		task = string(b)
	}
	if _, _, err := supervisor.KindDelivery(*kind, *deliver); err != nil {
		return err
	}
	var rv string
	switch {
	case *review && *noReview:
		return errors.New("give -review or -no-review, not both")
	case *review:
		rv = supervisor.ReviewOn
	case *noReview:
		rv = supervisor.ReviewOff
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	n, err := supervisor.ParsePR(*pr, supervisor.RepoDir(s.DB, *repo))
	if err != nil {
		return err
	}
	cmd := supervisor.Command{Title: *title, Task: task, Repo: *repo, Base: *base, Kind: *kind, Delivery: *deliver,
		Checks: checks, NoChecks: *noChecks, Review: rv, Harness: *harness, PR: n, Skill: *skill, Follow: *follow,
		Model: *model, ReviewHarness: *reviewHarness, ReviewModel: *reviewModel,
		ReasoningEffort: *effort, ReviewReasoningEffort: *reviewEffort, Workspace: *workspace}
	gh := envOr("AK_GH", "gh")
	if scheduled {
		svc := &captain.Service{S: s, Home: home(), CLI: true, Setup: &captain.Setup{Home: home(), GH: gh}}
		out, err := svc.Schedule(cmd, *every, *at, *name, *key)
		if err != nil {
			return err
		}
		fmt.Println(out)
		return nil
	}
	if err := supervisor.CheckAccount(s.DB, gh, cmd); err != nil {
		return err
	}
	id, ev, err := supervisor.Submit(s, now(), gh, cmd)
	if err != nil {
		return err
	}
	fmt.Println(id)
	return waitEvent(s, ev, *wait)
}

func adopt(args []string) error {
	fs := flag.NewFlagSet("adopt", flag.ExitOnError)
	review := fs.Bool("review", false, "follow the PR, a fork's too, only to review each new head; never push to it")
	fs.Parse(args)
	args = fs.Args()
	if len(args) != 2 {
		return errors.New("usage: ak adopt [-review] REPO PR")
	}
	n, err := strconv.Atoi(args[1])
	if err != nil || n <= 0 {
		return errors.New("adopt needs a positive PR number")
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	if err := supervisor.CheckAccount(s.DB, envOr("AK_GH", "gh"), supervisor.Command{Repo: args[0], PR: n}); err != nil {
		return err
	}
	id, ev, err := supervisor.Adopt(s, now(), supervisor.Command{Repo: args[0], PR: n, ReviewOnly: *review})
	if err != nil {
		return err
	}
	fmt.Println(id)
	return waitEvent(s, ev, 60*time.Second)
}

const notifyUsage = "usage: ak notify resend [-mandate TEXT] NOTE (the note id in a notify_failed item)"

// command sends a captain command and waits for the supervisor's verdict.
func command(kind string, args []string) error {
	fs := flag.NewFlagSet(kind, flag.ExitOnError)
	wait := fs.Duration("wait", 60*time.Second, "how long to wait for the result")
	mandate := fs.String("mandate", "", "optional while away: attribute an assistant action to this mandate quote")
	workspace := fs.String("workspace", "", "with -mandate on an event with no lane: the workspace whose mandate covers it (default: default)")
	atMove := fs.Int64("at-move", 0, "the lane's move from ak show; refused if the lane moved since")
	fs.Parse(args)
	if fs.NArg() < 1 {
		if kind == supervisor.CmdResendNote {
			return errors.New(notifyUsage)
		}
		return fmt.Errorf("usage: ak %s %s", kind, map[bool]string{true: "EVENT", false: "LANE"}[kind == supervisor.CmdRedrive])
	}
	c := supervisor.Command{Mandate: *mandate, AtMove: *atMove}
	laneID := fs.Arg(0)
	switch kind {
	case supervisor.CmdApproveReplies:
		if fs.NArg() < 2 {
			return errors.New("usage: ak approve-replies LANE REPLY_ID... (IDs from ak show)")
		}
		for _, arg := range fs.Args()[1:] {
			id, err := strconv.ParseInt(arg, 10, 64)
			if err != nil || id <= 0 {
				return fmt.Errorf("bad reply id %q", arg)
			}
			c.ReplyIDs = append(c.ReplyIDs, id)
		}
	case supervisor.CmdAnswer:
		c.Answer = strings.Join(fs.Args()[1:], " ")
	case supervisor.CmdSteer:
		c.Text = strings.Join(fs.Args()[1:], " ")
		if c.Text == "-" {
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			c.Text = string(b)
		}
		if strings.TrimSpace(c.Text) == "" {
			return errors.New("usage: ak steer LANE TEXT... (TEXT \"-\" reads stdin)")
		}
	case supervisor.CmdRedrive:
		id, err := strconv.ParseInt(fs.Arg(0), 10, 64)
		if err != nil {
			return fmt.Errorf("bad event id %q", fs.Arg(0))
		}
		c.Event, laneID = id, ""
	case supervisor.CmdResendNote:
		id, err := strconv.ParseInt(fs.Arg(0), 10, 64)
		if err != nil || id <= 0 {
			return errors.New(notifyUsage)
		}
		c.Note, laneID = id, ""
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	if c.SessionWorkspace, err = (&captain.Service{S: s, Home: home()}).ActingWorkspace(*workspace); err != nil {
		return err
	}
	ev, err := supervisor.Send(s, now(), kind, laneID, c)
	if err != nil {
		return err
	}
	return waitEvent(s, ev, *wait)
}

// follow starts or stops following a lane's PR.
func follow(args []string) error {
	fs := flag.NewFlagSet("follow", flag.ExitOnError)
	off := fs.Bool("off", false, "stop following the lane's PR")
	wait := fs.Duration("wait", 60*time.Second, "how long to wait for the result")
	var laneID string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		laneID, args = args[0], args[1:]
	}
	fs.Parse(args)
	if laneID == "" && fs.NArg() == 1 {
		laneID = fs.Arg(0)
	} else if fs.NArg() > 0 || laneID == "" {
		return errors.New("usage: ak follow LANE [-off]")
	}
	c := supervisor.Command{Follow: devlane.FollowOn}
	if *off {
		c.Follow = devlane.FollowOff
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	ev, err := supervisor.Send(s, now(), supervisor.CmdFollow, laneID, c)
	if err != nil {
		return err
	}
	return waitEvent(s, ev, *wait)
}

func repoChecks(args []string) error {
	fs := flag.NewFlagSet("checks", flag.ExitOnError)
	repo := fs.String("repo", ".", "repository checkout")
	var set multi
	fs.Var(&set, "set", "a command every lane must pass before delivery (repeatable); replaces detection")
	auto := fs.Bool("auto", false, "drop the saved commands and the off switch: detect checks again")
	off := fs.Bool("off", false, "run no checks for this repo's lanes")
	timeout := fs.Int("timeout", 0, "time limit in minutes for all the checks of one verification (default 15)")
	review := fs.String("review", "", "on: a fresh worker reviews each lane's change after its checks pass; off: no review unless a lane asks")
	reviewHarness := fs.String("review-harness", "", "default reviewer harness (empty clears the default)")
	reviewModel := fs.String("review-model", "", "default reviewer model ID (empty clears the default)")
	reviewEffort := fs.String("review-effort", "", "default reviewer reasoning effort (empty clears the default)")
	follow := fs.String("follow", "", "on: follow each PR the kernel opens until it merges or closes; off: stop at the open PR unless a lane asks")
	rounds := fs.Int("follow-rounds", 0, "how many fix rounds the kernel sends the worker on for one followed PR (default 5)")
	prReview := fs.String("pr-review", "", "on: start a factory-reviewer review lane on each new head of a followed PR (the default); off: review only when asked")
	replies := fs.String("pr-replies", "", "auto, ask or off: post review-thread replies and resolve fix threads (default auto)")
	reviewPost := fs.String("review-post", "", "ask or auto: whether a review the kernel drafts on someone else's PR waits for you (default ask)")
	replyAge := fs.Int64("reply-age", -1, "seconds before re-raising an unanswered thread (0 disables)")
	diffLimit := fs.Int("diff-limit", 0, "added lines a lane may deliver before it waits for your decision (default 1000; 0 restores it)")
	memBudget := fs.Int("memory-budget", 0, "bytes of the repo's confirmed memory notes before you get an item proposing merges (default 12000 or AK_MEMORY_REPO_BUDGET; 0 restores it)")
	memUnreviewed := fs.Int("memory-unreviewed-budget", 0, "bytes of the repo's unreviewed worker notes; the oldest are archived over it, restorably (default 16000 or AK_MEMORY_UNREVIEWED_BUDGET; 0 restores it)")
	memCompact := fs.String("memory-compact", "", "on: let compact_memory merge and shorten the repo's notes, keeping every fact, with no approval step (the default); off: leave every merge for you")
	var diffExclude multi
	fs.Var(&diffExclude, "diff-exclude", "a path glob the diff limit doesn't count, like go.sum or vendor/** (repeatable; replaces the default lockfile globs, which 'default' stands for; '' alone counts every path)")
	var docsPaths, testChecks multi
	fs.Var(&docsPaths, "docs-path", "a glob of paths that hold only docs, like docs/**/*.md, /GLOB to match from the repo root only, like /*.md, or !GLOB to leave paths out (repeatable; replaces the saved ones; '' alone turns the docs-only skip off)")
	fs.Var(&testChecks, "test-check", "a saved check command a lane changing only docs paths skips (repeatable; replaces the saved ones; '' alone clears them)")
	fs.Parse(args)
	if fs.NArg() > 0 {
		return errors.New("usage: ak checks [-repo DIR] [-set CMD]... [-auto] [-off] [-timeout MIN] [-review on|off] " +
			"[-follow on|off] [-follow-rounds N] [-pr-review on|off] [-review-post ask|auto] [-diff-limit N] [-diff-exclude GLOB]... [-docs-path GLOB]... [-test-check CMD]... " +
			"[-memory-budget N] [-memory-unreviewed-budget N] [-memory-compact on|off]")
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	ch := captain.RepoChange{Checks: set, Auto: *auto, Off: *off, TimeoutMinutes: *timeout,
		Review: *review, Follow: *follow, FollowRounds: *rounds, PRReview: *prReview, PRReplies: *replies,
		ReviewPost: *reviewPost, MemoryCompact: *memCompact}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "reply-age":
			ch.ReplyAgeSeconds = replyAge
		case "review-harness":
			ch.ReviewHarness = reviewHarness
		case "review-model":
			ch.ReviewModel = reviewModel
		case "review-effort":
			ch.ReviewReasoningEffort = reviewEffort
		case "diff-limit":
			ch.DiffLimit = diffLimit
		case "memory-budget":
			ch.MemoryBudget = memBudget
		case "memory-unreviewed-budget":
			ch.MemoryUnreviewedBudget = memUnreviewed
		case "diff-exclude":
			ch.DiffExclude = nonEmpty(diffExclude)
		case "docs-path":
			ch.DocsPaths = nonEmpty(docsPaths)
		case "test-check":
			ch.TestChecks = nonEmpty(testChecks)
		}
	})
	out, err := captain.RepoChecks(s, home(), now(), *repo, ch)
	if err != nil {
		return err
	}
	fmt.Print(captain.ForCLI(out))
	return nil
}

// nonEmpty is a repeated flag's values without the empty ones, never nil,
// so a lone empty value clears the setting.
func nonEmpty(vs []string) []string {
	out := []string{}
	for _, v := range vs {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func laneChecks(args []string) error {
	fs := flag.NewFlagSet("lane-checks", flag.ExitOnError)
	var set multi
	fs.Var(&set, "set", "a command the lane must pass before delivery (repeatable)")
	auto := fs.Bool("auto", false, "drop the lane's own setting: the repo's saved checks, else detected ones")
	off := fs.Bool("off", false, "run no checks for this lane")
	review := fs.String("review", "", "on or off: review this lane's change by a fresh worker, or not; repo: the repo's setting")
	reviewHarness := fs.String("review-harness", "", "reviewer harness (empty clears the override)")
	reviewModel := fs.String("review-model", "", "reviewer model ID (empty clears the override)")
	reviewEffort := fs.String("review-effort", "", "reviewer reasoning effort (empty clears the override)")
	wait := fs.Duration("wait", 60*time.Second, "how long to wait for the result")
	// The lane may come before or after the flags.
	var laneID string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		laneID, args = args[0], args[1:]
	}
	fs.Parse(args)
	if laneID == "" && fs.NArg() == 1 {
		laneID = fs.Arg(0)
	} else if fs.NArg() > 0 || laneID == "" {
		return errors.New("usage: ak lane-checks LANE [-set CMD]... [-auto] [-off] [-review on|off|repo]")
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	if _, err := store.GetLane(s.DB, laneID); err != nil {
		return fmt.Errorf("lane %s: %w", laneID, err)
	}
	c := supervisor.Command{Checks: set, NoChecks: *off, Auto: *auto, Review: *review,
		ReviewHarness: *reviewHarness, ReviewModel: *reviewModel, ReviewReasoningEffort: *reviewEffort}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "review-harness":
			c.ReviewHarnessSet = true
		case "review-model":
			c.ReviewModelSet = true
		case "review-effort":
			c.ReviewReasoningEffortSet = true
		}
	})
	ev, err := supervisor.Send(s, now(), supervisor.CmdSetChecks, laneID, c)
	if err != nil {
		return err
	}
	return waitEvent(s, ev, *wait)
}

func waitEvent(s *store.Store, id int64, timeout time.Duration) error {
	if captain.Leader(home()) == nil {
		fmt.Fprintf(os.Stderr, "ak: no supervisor is running; event %d waits for `ak supervise`\n", id)
		return nil
	}
	v, err := captain.Await(s, id, timeout)
	if err != nil {
		return err
	}
	switch v.Status {
	case "done":
		fmt.Println(clean(v.Result))
		return nil
	case "rejected":
		return errors.New("rejected: " + v.Result)
	case "dead":
		return fmt.Errorf("event %d is dead: %s", id, v.LastError)
	}
	fmt.Fprintf(os.Stderr, "ak: event %d still %s (last error: %s)\n", id, v.Status, clean(v.LastError))
	return nil
}

func status(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	fs.Parse(args)
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	views, err := supervisor.Status(s, now(), supervisor.DefaultBusyStale)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(views)
	}
	fmt.Println(captain.SupervisorLine(home()))
	// Only a lane's own dead events can block it, so the budget needs no others.
	items, _, err := supervisor.AttentionFrom(s.DB, views, now(), 0)
	if err != nil {
		return err
	}
	budgets, err := supervisor.Budgets(s.DB, items, supervisor.AnyWorkspace, now())
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "LANE\tSTATE\tDELIVERY\tACTIVITY\tTITLE\tNOTE")
	for _, v := range views {
		st := v.State
		if v.ParkedReason != "" {
			st += "/" + v.ParkedReason
		}
		note, delivery := v.PRURL, v.Delivery
		if v.Pack == lane.KindReport {
			delivery = "report"
		}
		if v.Report != "" {
			note = supervisor.ReportHeading(&v.Lane) + ": " + v.Report
		} else if note == "" && v.State == string(lane.Done) && v.WorktreeState == "present" {
			note = "ready: " + devlane.Ready(&v.Lane)
		}
		if len(v.Questions) > 0 {
			note = "question: " + v.Questions[0].Question
		} else if len(v.Unread) > 0 && v.State != string(lane.Done) { // a done lane's deliverable wins; attention lists the message
			note = "unread message: " + v.Unread[0].Text
		} else if len(v.Dead) > 0 {
			e := v.Dead[0]
			note = fmt.Sprintf("event %d dead, ak redrive %d: %s", e.ID, e.ID, e.LastError)
		} else if note == "" {
			note = v.OutcomeReason
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", v.ID, st, delivery, v.Activity, clip(v.Title, 40), clip(note, 60))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, b := range budgets {
		fmt.Println(b.Line())
	}
	return nil
}

func clip(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return strings.ToValidUTF8(s[:n-3], "") + "..."
	}
	return s
}

func show(args []string) error {
	fs := flag.NewFlagSet("show", flag.ExitOnError)
	detail := fs.Bool("detail", false, "print a typed PR review's full report, nits and prose included")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("usage: ak show [-detail] LANE")
	}
	id := fs.Arg(0)
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	l, err := store.GetLane(s.DB, id)
	if err != nil {
		return fmt.Errorf("lane %s: %w", id, err)
	}
	st := l.State
	if l.ParkedReason != "" {
		st += "/" + l.ParkedReason
	}
	delivery := l.Delivery
	if l.Pack == lane.KindReport {
		delivery = "none (a report lane)"
	}
	fmt.Printf("lane      %s (%s)\ntitle     %s\nrepo      %s onto %s\nbranch    %s\nworktree  %s (%s)\ndelivery  %s\n",
		l.ID, st, l.Title, l.Repo, l.BaseBranch, l.Branch, l.Worktree, l.WorktreeState, delivery)
	if a, _, err := devlane.AccountAt(s.DB, l.Repo); err == nil && a.Workspace != "" {
		fmt.Printf("account   %s (github, from workspace %s)\n", a.Login, a.Workspace)
	} else if err == nil && a.Login != "" {
		fmt.Printf("account   %s (github)\n", a.Login)
	}
	fmt.Printf("skills    %s\n", skills.Short(l.Skills))
	if l.State == string(lane.Done) && l.WorktreeState == "present" && l.Report == "" && l.Delivery != devlane.DeliverPR {
		fmt.Printf("ready     %s\n", devlane.Ready(l))
		if l.Delivery == devlane.DeliverLocal {
			fmt.Printf("land      %s; then ak cleanup %s (the kernel never merges)\n", devlane.LandLocal(l), l.ID)
		}
	}
	if l.Pack == lane.KindDev {
		fmt.Printf("checks    %s\n", supervisor.ChecksText(s.DB, l))
	}
	if next, err := captain.NextMoves(s.DB, home(), l); err != nil {
		return err
	} else if next != "" {
		fmt.Printf("next      %s\n", next)
	}
	for _, kv := range [][2]string{{"pr", l.PRURL}, {"following", supervisor.FollowText(s.DB, l)},
		{"reason", l.OutcomeReason}, {"feedback", l.Feedback}} {
		if kv[1] != "" {
			fmt.Printf("%-9s %s\n", kv[0], kv[1])
		}
	}
	replies, err := supervisor.PendingReplies(s.DB, l)
	if err != nil {
		return err
	}
	fmt.Print(replies)
	dead, err := store.ListEvents(s.DB, "dead", l.ID, 5)
	if err != nil {
		return err
	}
	for _, e := range dead {
		fmt.Printf("dead      %s; fix the cause, then ak redrive %d\n", supervisor.DeadText(&e), e.ID)
	}
	if line, err := supervisor.PRVerdictLine(s.DB, l); err != nil {
		return err
	} else if line != "" {
		fmt.Printf("verdict   %s\n", line)
	}
	if line, err := supervisor.MergedCheckLine(s.DB, l); err != nil {
		return err
	} else if line != "" {
		fmt.Printf("merged    %s\n", line)
	}
	if err := showReport(os.Stdout, s.DB, l, *detail); err != nil {
		return err
	}
	runs, err := store.LaneRuns(s.DB, l.ID)
	if err != nil {
		return err
	}
	if p := supervisor.LastCheckLog(home(), runs); p != "" {
		fmt.Printf("checks log %s\n", p)
	}
	if len(runs) > 0 {
		fmt.Println("\nruns:")
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		for _, r := range runs {
			act := supervisor.Activity(&r, now(), supervisor.DefaultBusyStale)
			launch := "launch unrecorded" // a run from before the kernel recorded it
			if r.ModelSource != "" {
				launch = "model " + supervisor.LaunchValue(r.Model, r.ModelSource) + " effort " +
					supervisor.LaunchValue(r.Effort, r.EffortSource)
			}
			fmt.Fprintf(w, "  #%d\t%s\tpid %d\t%s\t%s %s\t%s\t%s\n", r.Incarnation, r.Phase, r.PID, r.SessionName, r.Adapter,
				r.AdapterVersion, launch, firstOf(r.EndCause, act))
		}
		w.Flush()
		if last := runs[len(runs)-1]; last.Phase != store.PhaseExited {
			if cmd, _ := attach(home(), &last); cmd != "" {
				fmt.Printf("  attach: %s\n", cmd)
			}
		}
		if r, path, screen := supervisor.LastScreen(home(), runs); r != nil {
			fmt.Printf("\nscreen when the kernel stopped run #%d (%s):\n", r.Incarnation, path)
			for _, line := range strings.Split(supervisor.ScreenTail(screen, 15), "\n") {
				fmt.Printf("  | %s\n", line)
			}
		}
	}
	qs, err := store.Decisions(s.DB, l.ID, false)
	if err != nil {
		return err
	}
	for _, d := range qs {
		fmt.Printf("\nquestion %d (%s): %s\n", d.ID, d.Status, d.Question)
		for _, o := range d.Options {
			fmt.Printf("  - %s\n", o)
		}
		if d.Recommendation != "" {
			fmt.Printf("  recommended: %s\n", d.Recommendation)
		}
		if d.Answer != "" {
			fmt.Printf("  answer: %s\n", d.Answer)
		}
	}
	ms, err := store.Messages(s.DB, l.ID, false)
	if err != nil {
		return err
	}
	for _, m := range ms {
		fmt.Printf("\nmessage %d (%s", m.Seq, m.State())
		if m.Via != "" {
			fmt.Printf(" via %s, run %d, %d doorbell(s)", m.Via, m.RunID, m.Rings)
		}
		fmt.Printf("):\n  %s\n", strings.ReplaceAll(m.Text, "\n", "\n  "))
	}
	cs := &captain.Service{S: s, Home: home(), CLI: true}
	notes, err := cs.LaneNotes(l.ID)
	if err != nil {
		return err
	}
	fmt.Print(notes)
	rulings, err := cs.LaneRulings(l.ID)
	if err != nil {
		return err
	}
	fmt.Print(rulings)
	audit, err := store.AuditLog(s.DB, l.ID, 30)
	if err != nil {
		return err
	}
	fmt.Println("\naudit:")
	for i := len(audit) - 1; i >= 0; i-- {
		a := audit[i]
		move := a.After
		if a.Before != a.After {
			move = a.Before + " -> " + a.After
		}
		fmt.Printf("  %s  %-8s %-20s %-22s %s\n", time.Unix(a.At, 0).Format("15:04:05"), a.Actor, a.Action, move,
			clip(a.Detail, 80))
	}
	return nil
}

// attention lists what needs the captain, or with -wait blocks until an item
// newer than -since appears. Each answer ends with the cursor for the next
// -wait.
func attention(args []string) error {
	fs := flag.NewFlagSet("attention", flag.ExitOnError)
	wait := fs.Bool("wait", false, "block until something new needs you")
	since := fs.Int64("since", 0, "with -wait: only items after this cursor (0: every open item the supervisor recorded; a paused lane is never one)")
	timeout := fs.Duration("timeout", 10*time.Minute, "with -wait: give up after this long")
	asJSON := fs.Bool("json", false, "print JSON")
	asCaptain := fs.Bool("captain", false, "name the captain's MCP tools in next steps, for a captain's background watch")
	detail := fs.Bool("detail", false, "give the full next step for each item rather than one line")
	workspace := fs.String("workspace", "", "only lanes in this workspace (default: every workspace)")
	session := fs.Int64("session", 0, "with -wait: the captain session this watch serves, recorded while it waits so the dashboard can tell a captain listens")
	fs.Parse(args)
	// A captain's watch reads tool names (answer_question); a person reads
	// the ak commands (ak answer).
	forCLI := captain.ForCLI
	if *asCaptain {
		forCLI = func(s string) string { return s }
	}
	var err error
	fs.Visit(func(f *flag.Flag) {
		if !*wait && (f.Name == "since" || f.Name == "timeout" || f.Name == "session") {
			err = fmt.Errorf("-%s needs -wait", f.Name)
		}
	})
	if err != nil {
		return err
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	svc := &captain.Service{S: s, Home: home()}
	ws, err := svc.ScopeID(*workspace)
	if err != nil {
		return err
	}
	var items []supervisor.AttentionItem
	var cursor int64
	if *wait {
		if captain.Leader(home()) == nil {
			return errors.New("no supervisor is running, so nothing new will be recorded; start one with `ak supervise`")
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		if *session > 0 {
			defer svc.RecordWatch(*session, *timeout)()
		}
		if items, cursor, err = svc.WaitNew(ctx, *since, *timeout, ws); err != nil {
			return err
		}
	} else {
		if cursor, err = store.MaxAttention(s.DB); err != nil {
			return err
		}
		if items, _, err = supervisor.FeedIn(s, now(), supervisor.DefaultBusyStale, ws); err != nil {
			return err
		}
	}
	if *asJSON {
		if err := supervisor.MarkShown(s, now(), items); err != nil {
			return err
		}
		out := struct {
			Cursor int64             `json:"cursor"`
			Items  []supervisor.Note `json:"items"`
		}{cursor, []supervisor.Note{}}
		for _, it := range items {
			n := svc.Note(it)
			n.Next = forCLI(n.Next)
			out.Items = append(out.Items, n)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return err
		}
		return waitTimedOut(*wait, items, *timeout)
	}
	var text string
	if *wait {
		text, err = svc.FormatNew(items, *timeout, *detail, ws)
		if len(items) > 0 {
			text = fmt.Sprintf("%d new item(s) need you.\n", len(items)) + text
		}
	} else {
		text, err = svc.Attention(*detail, *workspace)
	}
	if err != nil {
		return err
	}
	fmt.Print(forCLI(text))
	if !*wait && captain.Leader(home()) == nil {
		fmt.Println("\nno supervisor is running, so nothing new will be recorded; `ak supervise` starts one.")
		return nil
	}
	fmt.Printf("\ncursor %d: `%s` waits for anything newer.\n", cursor, captain.WatchCommand(home(), cursor, *asCaptain, *workspace, *session))
	return waitTimedOut(*wait, items, *timeout)
}

// showReport prints a lane's report. A PR review with a typed verdict lists
// only the findings to act on, unless detail.
func showReport(w io.Writer, q store.Q, l *store.Lane, detail bool) error {
	if l.Report == "" {
		return nil
	}
	if !detail && l.Pack == lane.KindReport && l.PR > 0 {
		v, err := store.LanePRVerdict(q, l.ID)
		if err == nil {
			if act := v.Verdict.ToAct(); len(act) > 0 {
				fmt.Fprintln(w, "\nfindings to act on:")
				for _, f := range act {
					fmt.Fprintf(w, "  %s\n", f.Line())
				}
			}
			fmt.Fprintf(w, "left out: %d nit(s) and the report's prose; ak show -detail %s prints them.\n",
				v.Verdict.Count("nit"), l.ID)
			return nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	fmt.Fprintf(w, "\n%s:\n%s\n", supervisor.ReportHeading(l), l.Report)
	return nil
}

// waitTimedOut is the error ak attention -wait exits with when its timeout
// passed with nothing new: a status of its own, so a captain's background
// watch can tell "start me again" from news and from failure.
func waitTimedOut(wait bool, items []supervisor.AttentionItem, timeout time.Duration) error {
	if !wait || len(items) > 0 {
		return nil
	}
	return &exitCodeError{captain.ExitWaitTimeout, fmt.Errorf("nothing new in %s", timeout)}
}

func bearingsCmd(args []string) error {
	fs := flag.NewFlagSet("bearings", flag.ExitOnError)
	since := fs.String("since", "", "recently landed since: duration, date, time or RFC 3339 (default 24h)")
	repo := fs.String("repo", "", "registered repo name, stored checkout path or repo key (default all)")
	asJSON := fs.Bool("json", false, "print JSON")
	workspace := fs.String("workspace", "", "only lanes in this workspace (default: every workspace)")
	fs.Parse(args)
	if fs.NArg() > 0 {
		return errors.New("usage: ak bearings [-json] [-repo R] [-since D] [-workspace W]")
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	svc := &captain.Service{S: s}
	b, err := svc.Bearings(*repo, *since, *workspace)
	if err != nil {
		return err
	}
	if !*asJSON {
		fmt.Print(captain.ForCLI(bearings.Format(b)))
		return nil
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(b)
}

func catchup(args []string) error {
	fs := flag.NewFlagSet("catchup", flag.ExitOnError)
	since := fs.String("since", "", "start here instead of your last catch-up: 3h, 2d, 09:00, 2026-11-28, 2026-11-28 09:00 or RFC 3339")
	keep := fs.Bool("keep-mark", false, "don't move your last-seen mark to now")
	asJSON := fs.Bool("json", false, "print JSON")
	workspace := fs.String("workspace", "", "only lanes in this workspace, with a last-seen mark of its own (default: every workspace)")
	fs.Parse(args)
	if fs.NArg() > 0 {
		return errors.New("usage: ak catchup [-since T] [-keep-mark] [-json] [-workspace W]")
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	svc := &captain.Service{S: s, Home: home()}
	if !*asJSON {
		text, err := svc.CatchUpText(*since, *keep, *workspace)
		if err != nil {
			return err
		}
		fmt.Print(captain.ForCLI(text))
		return nil
	}
	b, err := svc.CatchUp(*since, *keep, *workspace)
	if err != nil {
		return err
	}
	b.ForJSON()
	b.ForCLI()
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(b)
}

func awayAction(args []string) error {
	fs := flag.NewFlagSet("away-action", flag.ExitOnError)
	mandate := fs.String("mandate", "", "quote the current mandate sentence covering the action")
	action := fs.String("action", "", "what happened outside the kernel and its actual outcome")
	workspace := fs.String("workspace", "", "the workspace whose mandate covers the action (default: default)")
	question := fs.String("question", "", "decide preset only, with -reason: the question you decided yourself")
	reason := fs.String("reason", "", "decide preset only, with -question: one line on why")
	fs.Parse(args)
	if fs.NArg() != 0 {
		return errors.New("usage: ak away-action -mandate TEXT -action TEXT [-workspace W] [-question TEXT -reason TEXT]")
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	text, err := (&captain.Service{S: s, Home: home()}).RecordAwayAction(store.AwayAction{Action: *action, Mandate: *mandate,
		Question: *question, Reason: *reason}, *workspace)
	if err != nil {
		return err
	}
	fmt.Println(text)
	return nil
}

func replyDashboard(args []string) error {
	fs := flag.NewFlagSet("reply-dashboard", flag.ExitOnError)
	id := fs.Int64("message", 0, "the dashboard message's id")
	reply := fs.String("text", "", "your reply")
	fs.Parse(args)
	if fs.NArg() != 0 || *id == 0 {
		return errors.New("usage: ak reply-dashboard -message ID -text TEXT")
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	text, err := (&captain.Service{S: s, Home: home()}).ReplyDashboard(*id, *reply)
	if err != nil {
		return err
	}
	fmt.Println(text)
	return nil
}

func mode(args []string) error {
	fs := flag.NewFlagSet("mode", flag.ExitOnError)
	note := fs.String("note", "", "with away: your whole mandate, stored verbatim")
	expected := fs.String("expected-return", "", "with away: expected return in RFC 3339 (context only)")
	workspace := fs.String("workspace", "", "set or report only this workspace's mode (default: every workspace)")
	preset := fs.String("preset", "", "with away: merge-approved, decide, or none to drop it")
	// The mode may come before or after -note.
	var m string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		m, args = args[0], args[1:]
	}
	fs.Parse(args)
	if m == "" && fs.NArg() > 0 {
		m = fs.Arg(0)
		args = fs.Args()[1:]
	} else {
		args = fs.Args()
	}
	if len(args) > 0 || (m == "" && (*note != "" || *expected != "" || *preset != "")) {
		return errors.New("usage: ak mode [present|away|quiet] [-note TEXT] [-preset merge-approved|decide|none] " +
			"[-expected-return RFC3339] [-workspace W]")
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	text, err := (&captain.Service{S: s, Home: home()}).SetMode(m, *note,
		captain.AwayOptions{ExpectedReturn: *expected, Workspace: *workspace, Preset: *preset})
	if err != nil {
		return err
	}
	fmt.Print(captain.ForCLI(text))
	return nil
}

const boardUsage = "usage: ak board [on [-target tmux|herdr] | off]"

func board(args []string) error {
	setting, target := "", ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-target" || a == "--target":
			if i+1 >= len(args) {
				return errors.New(boardUsage)
			}
			target = args[i+1]
			i++
		case strings.HasPrefix(a, "-target=") || strings.HasPrefix(a, "--target="):
			_, target, _ = strings.Cut(a, "=")
		case strings.HasPrefix(a, "-") || setting != "":
			return errors.New(boardUsage)
		default:
			setting = a
		}
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	text, err := (&captain.Service{S: s, Home: home()}).SetBoard(setting, target)
	if err != nil {
		return err
	}
	fmt.Print(captain.ForCLI(text))
	return nil
}

func scorecard(args []string) error {
	fs := flag.NewFlagSet("scorecard", flag.ExitOnError)
	since := fs.String("since", "", "score only lanes created since: 3h, 2d, 09:00, 2026-11-28, 2026-11-28 09:00 or RFC 3339 (default: all time)")
	failures := fs.Bool("failures", false, "also list the lanes that went wrong, with their findings, questions and undone rulings")
	asJSON := fs.Bool("json", false, "print JSON")
	fs.Parse(args)
	if fs.NArg() > 0 {
		return errors.New("usage: ak scorecard [-since T] [-failures] [-json]")
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	svc := &captain.Service{S: s, Home: home(), CLI: true}
	if !*asJSON {
		text, err := svc.ScorecardText(*since, *failures)
		if err != nil {
			return err
		}
		fmt.Print(text)
		return nil
	}
	sc, err := svc.Scorecard(*since, *failures)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(sc)
}

// metrics reads ak.db through a read-only handle, so it never takes a
// write lock from the supervisor or moves any mark.
func metrics(args []string) error {
	fs := flag.NewFlagSet("metrics", flag.ExitOnError)
	since := fs.String("since", captain.DefaultMetricsSince, "the window's start: 3h, 2d, 09:00, 2026-11-28, 2026-11-28 09:00 or RFC 3339")
	by := fs.String("by", "", "group by "+strings.Join(store.MetricsBy, ", ")+"; empty fields group as "+store.Unset)
	skills := fs.Bool("skills", false, "count the skills runs used, per skill, lane kind and harness, instead")
	asJSON := fs.Bool("json", false, "print JSON")
	fs.Parse(args)
	if fs.NArg() > 0 || *skills && *by != "" {
		return errors.New("usage: ak metrics [-since T] [-by F | -skills] [-json]")
	}
	s, err := store.OpenReadOnly(supervisor.DBPath(home()))
	if errors.Is(err, store.ErrNoDatabase) {
		fmt.Println("metrics: there is no ak.db yet, so there is nothing to measure.")
		return nil
	}
	if err != nil {
		return err
	}
	defer s.Close()
	svc := &captain.Service{S: s, Home: home(), CLI: true}
	var out string
	switch {
	case *skills && *asJSON:
		out, err = svc.SkillMetricsJSON(*since)
	case *skills:
		out, err = svc.SkillMetricsText(*since)
	case *asJSON:
		out, err = svc.MetricsJSON(*since, *by)
	default:
		out, err = svc.MetricsText(*since, *by)
	}
	if err != nil {
		return err
	}
	fmt.Print(out)
	return nil
}

func mine(args []string) error {
	fs := flag.NewFlagSet("mine", flag.ExitOnError)
	repo := fs.String("repo", "", "the skills repo the fix lanes change: a registered repo name or a checkout")
	since := fs.String("since", "", "mine lanes created since this (any ak scorecard -since form), instead of the mark less -lookback")
	lookback := fs.Duration("lookback", captain.MineLookback, "how far before the mark to look again, for older lanes that went wrong since")
	dry := fs.Bool("n", false, "print the briefs, submit nothing and leave the mark")
	imp := fs.String("import", "", "carry over a tools/mine .mine-mark file and exit")
	fs.Parse(args)
	if fs.NArg() > 0 || (*repo == "") == (*imp == "") {
		return errors.New("usage: ak mine -repo R [-since T] [-lookback D] [-n], or ak mine -import FILE")
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	svc := &captain.Service{S: s, Home: home(), CLI: true}
	var text string
	if *imp != "" {
		text, err = svc.ImportMineMark(*imp)
	} else {
		text, err = svc.Mine(captain.MineOptions{Repo: *repo, Since: *since, Lookback: *lookback, Dry: *dry,
			GH: envOr("AK_GH", "gh")})
	}
	fmt.Print(text)
	return err
}

const rulingUsage = "usage: ak ruling undo ID"

func rulingCmd(args []string) error {
	if len(args) != 2 || args[0] != "undo" {
		return errors.New(rulingUsage)
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(args[1], "#"), 10, 64)
	if err != nil {
		return errors.New(rulingUsage)
	}
	if os.Getenv("AK_TOKEN") != "" {
		return errors.New("ak ruling undo records the user's word that a worker's call was wrong, " +
			"and this is a worker run (AK_TOKEN is set)")
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	text, err := (&captain.Service{S: s, Home: home(), CLI: true}).UndoRuling(id)
	if err != nil {
		return errors.New(captain.ForCLI(err.Error()))
	}
	fmt.Print(text)
	return nil
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func events(args []string) error {
	fs := flag.NewFlagSet("events", flag.ExitOnError)
	st := fs.String("status", "", "pending, claimed, done or dead")
	laneID := fs.String("lane", "", "only this lane")
	n := fs.Int("n", 30, "how many, newest first")
	fs.Parse(args)
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	evs, err := store.ListEvents(s.DB, *st, *laneID, *n)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATUS\tTYPE\tLANE\tRUN\tTRIES\tRESULT")
	for _, e := range evs {
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%d\t%d\t%s\n", e.ID, e.Status, e.Type, e.LaneID, e.RunID, e.Attempts,
			clip(firstOf(e.Result, e.LastError), 70))
	}
	return w.Flush()
}

const memoryUsage = `usage: ak memory COMMAND [flags] [args]

Notes agent-kernel keeps between tasks, outside any repo. Every worker's brief
carries the user's notes, its workspace's notes and its repo's notes; workers
save repo and workspace notes as unreviewed until the user confirms them.
  list [-repo DIR|KEY] [-workspace NAME] [-archived]
                            the user's notes and a line per workspace and repo,
                            or one workspace's or repo's notes in full,
                            unreviewed ones included
  add [-repo DIR|KEY | -workspace NAME] [-tier T] [-until TEXT] TEXT...
                            save a note about the user (every repo) or, with
                            -workspace, about every repo in one workspace, or,
                            with -repo, about one repo
  confirm [-tier T] ID...   keep a worker's note, or confirm a note still holds
  forget [-reason TEXT] ID...
                            archive notes; nothing is deleted
  revise [-tier T] [-until TEXT] ID[,ID...] TEXT...
                            replace notes with one: correct one, or merge several
  restore ID                save an archived note again under a new id; a
                            worker's comes back unreviewed
  compact ID[,ID...] TEXT...
                            merge or shorten notes, keeping every fact, with no
                            approval step: the kernel's guards decide

Tiers: pinned is never archived, and is due a review 90 days after it was last
confirmed or used (the default for user notes); aging is archived after 30
lane-days unconfirmed and unused, counting only days on which a lane ran in its
scope (the default for repo notes); perishable is for a fact that stops holding
at a known point, given with -until, and is archived 7 days after it was saved,
confirmed or used. The kernel doesn't check -until: it's a label. A worker's
note nobody confirms is archived after 14 lane-days.

Budgets: 6000 bytes of user notes, 12000 of each repo's and 16000 of each repo's
unreviewed notes, unless AK_MEMORY_*_BUDGET or ak checks -memory-budget says
otherwise, and 4000 of each workspace's and 2000 of its unreviewed notes. Over budget, a note the user wrote or confirmed is kept, the command
says so, and an attention item stays open until revise merges notes back
within it. Only unreviewed notes are dropped over their own budget.
`

// memoryFlags are the flags each memory command takes.
var memoryFlags = map[string][]string{
	"list": {"repo", "workspace", "archived"}, "add": {"repo", "workspace", "tier", "until"}, "confirm": {"tier"}, "forget": {"reason"},
	"revise": {"tier", "until"}, "restore": {}, "compact": {},
}

func memoryCmd(args []string) error {
	if len(args) < 1 {
		return errors.New(strings.TrimSuffix(memoryUsage, "\n"))
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "-h", "-help", "--help", "help":
		fmt.Print(memoryUsage)
		return nil
	}
	allowed, ok := memoryFlags[sub]
	if !ok {
		return fmt.Errorf("unknown memory command %q\n\n%s", sub, strings.TrimSuffix(memoryUsage, "\n"))
	}
	fs := flag.NewFlagSet("memory "+sub, flag.ExitOnError)
	repo := fs.String("repo", "", "a local checkout's path, or a repo key ak memory list shows")
	workspace := fs.String("workspace", "", "a workspace ak workspace list shows, not default")
	tier := fs.String("tier", "", "pinned, aging or perishable")
	until := fs.String("until", "", "for a perishable note: when it stops holding, such as \"PR 42 merges\"; a label the kernel doesn't check")
	reason := fs.String("reason", "", "why, kept with the archived notes")
	archived := fs.Bool("archived", false, "also list archived notes, newest first")
	fs.Parse(args)
	var err error
	fs.Visit(func(f *flag.Flag) {
		if !slices.Contains(allowed, f.Name) {
			err = fmt.Errorf("-%s does not apply to ak memory %s", f.Name, sub)
		}
	})
	if err != nil {
		return err
	}
	if sub != "list" && os.Getenv("AK_TOKEN") != "" {
		return fmt.Errorf("ak memory %s changes notes at the user's word, and this is a worker run (AK_TOKEN is set). "+
			"Save what you learned with remember instead", sub)
	}
	rest := fs.Args()
	// flag stops at the first argument that isn't one, so a flag after the
	// text would end up in the note. After --, the text is taken as is.
	for _, a := range rest {
		if len(args) > len(rest) && args[len(args)-len(rest)-1] == "--" {
			break
		}
		if name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "="); strings.HasPrefix(a, "-") && fs.Lookup(name) != nil {
			return fmt.Errorf("%s comes after the text; put flags first: ak memory %s [flags] ...", a, sub)
		}
	}
	text := strings.Join(rest, " ")
	var ids []int64
	switch sub {
	case "list":
		if len(rest) > 0 {
			return errors.New("usage: ak memory list [-repo DIR|KEY] [-workspace NAME] [-archived]")
		}
	case "add":
		if text == "" {
			return errors.New("usage: ak memory add [-repo DIR|KEY | -workspace NAME] [-tier T] [-until TEXT] TEXT...")
		}
	case "revise", "compact":
		usage := "usage: ak memory revise [-tier T] [-until TEXT] ID[,ID...] TEXT..."
		if sub == "compact" {
			usage = "usage: ak memory compact ID[,ID...] TEXT..."
		}
		if len(rest) < 2 {
			return errors.New(usage)
		}
		// "3, 5" and "3 ,5" are one list of ids.
		n := 1
		for n < len(rest) && (strings.HasSuffix(rest[n-1], ",") || strings.HasPrefix(rest[n], ",")) {
			n++
		}
		if ids, err = parseIDs(strings.Join(rest[:n], ",")); err != nil {
			return err
		}
		if n < len(rest) && looksLikeID.MatchString(rest[n]) {
			return fmt.Errorf("is %s another id? Join ids with commas, as in %s,%s. Quote text that starts with a number",
				rest[n], strings.TrimSuffix(rest[n-1], ","), strings.TrimPrefix(rest[n], "#"))
		}
		if text = strings.Join(rest[n:], " "); text == "" {
			return errors.New(usage)
		}
	default:
		if ids, err = parseIDs(text); err != nil {
			return err
		}
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	svc := &captain.Service{S: s, Home: home(), CLI: true}
	var out string
	switch sub {
	case "list":
		out, err = svc.ListMemory(*repo, *workspace, *archived)
	case "add":
		out, err = svc.AddMemory(*repo, *workspace, text, *tier, *until)
	case "confirm":
		out, err = svc.ConfirmMemory(ids, *tier)
	case "forget":
		out, err = svc.ForgetMemory(ids, *reason, "")
	case "revise":
		out, err = svc.ReviseMemory(ids, text, *tier, *until)
	case "compact":
		out, err = svc.CompactMemory([]memory.Proposal{{IDs: ids, Text: text}})
	case "restore":
		if len(ids) != 1 {
			return errors.New("usage: ak memory restore ID")
		}
		out, err = svc.RestoreMemory(ids[0])
	}
	if err != nil {
		return err
	}
	fmt.Print(strings.TrimSuffix(out, "\n") + "\n")
	return nil
}

const repoUsage = `usage: ak repo COMMAND [flags] [args]

  list                      the registered repos: path, origin, delivery, base,
                            account, checks and lanes not yet closed
  add -path DIR [-name N] [-delivery D] [-base B] [-account A] [-harness H] [-model ID] [-effort LEVEL]
                            register your own checkout; with a registered path,
                            change its name, delivery, base or account
  add -origin URL [-name N] [-delivery D] [-base B] [-account A] [-harness H] [-model ID] [-effort LEVEL]
                            clone URL into AK_HOME/repos/NAME and register it;
                            with -workspace W, into W's first dir instead
  remove NAME               unregister a repo and its checks; deletes the clone
                            if the kernel made it, never your checkout; refused
                            while a lane of it isn't closed
` + repoMergeUsage + `
-delivery (pr, push, local) is enforced for every dev lane of the
repo; any stops enforcing one. -account names a gh login (gh auth login) the
kernel pushes, opens and follows PRs as for the repo; none goes back to gh's
active account. submit -repo takes a name as well as a path.
-workspace homes the repo in a workspace (ak workspace list), or default. With
none, a repo keeps the named workspace it's in, else goes to the one whose dirs
hold its path.
-harness, -model and -effort set defaults for this repo, over the global environment.
An empty value clears that default. Omitted flags leave defaults unchanged.
`

func repoCmd(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, repoUsage)
		return errors.New("ak repo needs a command")
	}
	sub, args := args[0], args[1:]
	if sub == "-h" || sub == "-help" || sub == "--help" || sub == "help" {
		fmt.Print(repoUsage)
		return nil
	}
	if sub == "merge" {
		return repoMerge(args)
	}
	fs := flag.NewFlagSet("repo "+sub, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, repoUsage) }
	var in captain.RepoAdd
	var harness, model, effort *string
	if sub == "add" {
		fs.StringVar(&in.Path, "path", "", "your own checkout")
		fs.StringVar(&in.Origin, "origin", "", "a git URL the kernel clones and manages")
		fs.StringVar(&in.Name, "name", "", "the repo's name (default: the directory or URL's last part)")
		fs.StringVar(&in.Delivery, "delivery", "", "pr, push or local, enforced; any to stop enforcing")
		fs.StringVar(&in.Base, "base", "", "default base branch (default: origin's default branch)")
		fs.StringVar(&in.Account, "account", "", "gh login the kernel pushes and opens PRs as; none for gh's active account")
		fs.StringVar(&in.Workspace, "workspace", "", "the workspace to home the repo in, or default (default: by its path)")
		harness = fs.String("harness", "", "default worker harness for this repo (empty clears the default)")
		model = fs.String("model", "", "default worker model ID for this repo (empty clears the default)")
		effort = fs.String("effort", "", "default worker reasoning effort for this repo (empty clears the default)")
	}
	fs.Parse(args)
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "harness":
			in.Harness = harness
		case "model":
			in.Model = model
		case "effort":
			in.ReasoningEffort = effort
		}
	})
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	svc := &captain.Service{S: s, Home: home(), CLI: true, Setup: &captain.Setup{Home: home(), GH: envOr("AK_GH", "gh")}}
	var out string
	switch {
	case sub == "list" && fs.NArg() == 0:
		out, err = svc.ListRepos()
	case sub == "add" && fs.NArg() == 0:
		out, err = svc.AddRepo(context.Background(), in)
	case sub == "remove" && fs.NArg() == 1:
		out, err = svc.RemoveRepo(fs.Arg(0))
	default:
		fmt.Fprint(os.Stderr, repoUsage)
		return fmt.Errorf("bad ak repo command: %s", strings.Join(append([]string{sub}, args...), " "))
	}
	if err != nil {
		return err
	}
	fmt.Print(captain.ForCLI(strings.TrimSuffix(out, "\n") + "\n"))
	return nil
}

const workspaceUsage = `usage: ak workspace COMMAND [flags] [NAME]

  list                      default and every named workspace, with its dirs,
                            accounts, defaults and repos
  show NAME                 one workspace
  add NAME [-dirs D,D] [-account HOST=LOGIN]... [-scope TEXT] [-max-live N]
           [-max-open-prs N] [-max-wait D] [-harness H] [-model ID] [-effort LEVEL]
           [-review-harness H] [-review-model ID] [-review-effort LEVEL]
                            add a workspace, rooted at AK_HOME/workspaces/NAME
  set NAME [the add flags]  change a workspace's settings; -dirs replaces its
                            dirs, -account HOST=none drops a host
  adopt NAME                home every registered repo under the workspace's
                            dirs in it, with its open lanes and queued
                            submits; no files move

-dirs are absolute checkout dirs, such as ~/src. ak repo add homes a repo under
one in the workspace, and ak repo add -origin -workspace NAME clones under the
first. Dirs of two workspaces never overlap. -account names the gh login for the
workspace's GitHub work on HOST. ak submit puts a lane in the workspace its repo
is homed in, or the one -workspace names. The kernel's gh calls and git pushes
for a repo homed in the workspace run as its -account for the origin's host,
unless the repo has an account of its own. A lane takes the workspace's defaults
after its repo's, and -max-live caps the workspace's live lanes under
AK_MAX_LIVE. -max-open-prs and -max-wait (such as 24h) set the workspace's
attention budget caps, which ak status and needs_attention show. At or over
one, the workspace's new dev lanes and reports wait to start. 0 clears a cap.
`

func workspaceCmd(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, workspaceUsage)
		return errors.New("ak workspace needs a command")
	}
	sub, args := args[0], args[1:]
	if sub == "-h" || sub == "-help" || sub == "--help" || sub == "help" {
		fmt.Print(workspaceUsage)
		return nil
	}
	var name string
	if (sub == "add" || sub == "set" || sub == "show" || sub == "adopt") && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("workspace "+sub, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, workspaceUsage) }
	var accounts multi
	str := map[string]*string{}
	maxLive, maxOpenPRs := new(int), new(int)
	if sub == "add" || sub == "set" {
		for _, f := range [][2]string{{"dirs", "comma-separated absolute checkout dirs; empty clears them"},
			{"scope", "the user's sentence for what work belongs here"},
			{"harness", "default worker harness"}, {"model", "default worker model ID"},
			{"effort", "default worker reasoning effort"}, {"review-harness", "default reviewer harness"},
			{"review-model", "default reviewer model ID"}, {"review-effort", "default reviewer reasoning effort"}} {
			str[f[0]] = fs.String(f[0], "", f[1])
		}
		fs.Var(&accounts, "account", "HOST=LOGIN, the gh login for the workspace on HOST (repeatable); HOST=none drops it")
		fs.IntVar(maxLive, "max-live", 0, "cap on the workspace's live lanes under AK_MAX_LIVE; 0 for none")
		fs.IntVar(maxOpenPRs, "max-open-prs", 0, "attention budget cap on the workspace's open PRs; 0 for none")
		str["max-wait"] = fs.String("max-wait", "", "attention budget cap on the oldest wait, such as 24h; 0 for none")
	}
	fs.Parse(args)
	ch := captain.WorkspaceChange{Name: name, Accounts: accounts}
	fs.Visit(func(f *flag.Flag) {
		v := str[f.Name]
		switch f.Name {
		case "dirs":
			ch.Dirs = []string{}
			if *v != "" {
				ch.Dirs = strings.Split(*v, ",")
			}
		case "scope":
			ch.Scope = v
		case "harness":
			ch.Harness = v
		case "model":
			ch.Model = v
		case "effort":
			ch.ReasoningEffort = v
		case "review-harness":
			ch.ReviewHarness = v
		case "review-model":
			ch.ReviewModel = v
		case "review-effort":
			ch.ReviewReasoningEffort = v
		case "max-live":
			ch.MaxLive = maxLive
		case "max-open-prs":
			ch.MaxOpenPRs = maxOpenPRs
		case "max-wait":
			ch.MaxWait = v
		}
	})
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	svc := &captain.Service{S: s, Home: home(), CLI: true}
	var out string
	switch {
	case sub == "list" && fs.NArg() == 0 && name == "":
		out, err = svc.ListWorkspaces()
	case sub == "show" && fs.NArg() == 0 && name != "":
		out, err = svc.ShowWorkspace(name)
	case sub == "add" && fs.NArg() == 0 && name != "":
		out, err = svc.AddWorkspace(ch)
	case sub == "set" && fs.NArg() == 0 && name != "":
		out, err = svc.SetWorkspace(ch)
	case sub == "adopt" && fs.NArg() == 0 && name != "":
		out, err = svc.AdoptWorkspace(name)
	default:
		fmt.Fprint(os.Stderr, workspaceUsage)
		return fmt.Errorf("bad ak workspace command: %s", strings.Join(append([]string{sub, name}, args...), " "))
	}
	if err != nil {
		return err
	}
	fmt.Print(captain.ForCLI(strings.TrimSuffix(out, "\n") + "\n"))
	return nil
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// workerUsage maps the worker MCP tools to commands; a worker's brief sends
// it here when the tools are unavailable.
const workerUsage = `usage: ak worker COMMAND [flags]

The worker MCP tools as commands, for this run ($AK_TOKEN):
  progress -note TEXT [-wait MINUTES]
  needs_decision -question TEXT [-option TEXT]... [-recommend TEXT]
  blocked -reason TEXT
  complete -summary TEXT [-no-change] [-used ID,ID...] [-side-finding TEXT]...
           [-pr-title TEXT -pr-body TEXT]  required for an initial pr delivery
           [-seam TEXT]  where a change over the diff limit splits naturally
  fail -reason TEXT
  remember -note TEXT [-until TEXT] [-corrects ID] [-category test]
  ruling -what TEXT -why TEXT -cost TEXT
                            a call you made on your own when the task was unclear
  read                      read_messages: print and acknowledge the captain's messages
  skill [NAME] [-path FILE] print a skill from your skills pack, or with no NAME
                            list them; only on a harness that can't load the pack

A reviewer has only progress, blocked, skill (on such a harness) and these:
  approve [-summary TEXT]
  request_changes -findings TEXT
  request_changes -finding SEVERITY:TEXT...   when the brief asks for severities
                            (blocking, should_fix or nit), one per finding
`

func workerCmd(args []string) error {
	if len(args) < 1 {
		return errors.New(strings.TrimSuffix(workerUsage, "\n"))
	}
	kind := args[0]
	switch kind {
	case "-h", "-help", "--help", "help":
		fmt.Print(workerUsage)
		return nil
	}
	if kind == worker.Read {
		return readMessages()
	}
	if kind == worker.Skill {
		return skillCmd(args[1:])
	}
	fs := flag.NewFlagSet("worker "+kind, flag.ExitOnError)
	note := fs.String("note", "", "progress: what you are doing now")
	wait := fs.Int("wait", 0, "progress: minutes you expect to work without tool calls")
	question := fs.String("question", "", "needs_decision: the question")
	var options multi
	fs.Var(&options, "option", "needs_decision: a choice (repeatable)")
	rec := fs.String("recommend", "", "needs_decision: your recommendation")
	reason := fs.String("reason", "", "blocked, fail: why")
	summary := fs.String("summary", "", "complete: what you changed; for a report task, your findings")
	prTitle := fs.String("pr-title", "", "complete: PR title for reviewers (pr delivery only)")
	prBody := fs.String("pr-body", "", "complete: PR description with Testing Done and exact commands (pr delivery only)")
	noChange := fs.Bool("no-change", false, "complete: the task needs no change; -summary says why")
	seam := fs.String("seam", "", "complete: where a change over the repo's diff limit splits naturally; the kernel sends it back to split there")
	findings := fs.String("findings", "", "request_changes: what the worker must fix")
	var severe multi
	fs.Var(&severe, "finding", "request_changes: SEVERITY:TEXT, a finding with its severity (repeatable)")
	var side multi
	fs.Var(&side, "side-finding", "complete: a problem you saw outside your task and did not fix (repeatable)")
	used := fs.String("used", "", "complete: ids of memory notes you relied on and found true, comma-separated")
	until := fs.String("until", "", "remember: when the fact stops holding (a label; the note is archived after 7 days unconfirmed)")
	corrects := fs.Int64("corrects", 0, "remember: the id of a note about this repo, written by a worker and not pinned, that this one shows is wrong")
	scope := fs.String("scope", "", "remember: repo (the default) or workspace, a fact about every repo in the lane's workspace")
	category := fs.String("category", "", "remember: test for a test flake or test gotcha, which belongs in the repo's docs")
	what := fs.String("what", "", "ruling: the call you made")
	why := fs.String("why", "", "ruling: why you chose it")
	cost := fs.String("cost", "", "ruling: what it costs if the call is wrong")
	threadOutcomes := fs.String("thread-outcomes", "", "complete or needs_decision: JSON array of thread outcomes")
	fs.Parse(args[1:])
	if kind == worker.Remember {
		return remember(worker.Learning{Note: *note, Until: *until, Scope: *scope, Corrects: *corrects, Category: *category})
	}
	if kind == worker.RulingTool {
		k, err := relay(relayWait)
		if err != nil {
			return err
		}
		id, err := k.Rule(worker.Ruling{What: *what, Why: *why, Cost: *cost})
		if err != nil {
			return err
		}
		fmt.Printf("ruling noted as event %d\n", id)
		return nil
	}
	d := worker.Declaration{Kind: kind}
	if *threadOutcomes != "" {
		if err := json.Unmarshal([]byte(*threadOutcomes), &d.ThreadOutcomes); err != nil {
			return fmt.Errorf("thread-outcomes: %w", err)
		}
	}
	switch kind {
	case "approve":
		d = worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictApprove, Note: *summary}
	case "request_changes":
		d = worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges, Note: *findings}
		for _, f := range severe {
			sev, text, _ := strings.Cut(f, ":")
			d.Findings = append(d.Findings, store.Finding{Severity: strings.TrimSpace(sev), Text: text})
		}
	case worker.Progress:
		d.Note, d.WaitMinutes = *note, *wait
	case worker.NeedsDecision:
		d.Question, d.Options, d.Recommendation = *question, options, *rec
	case worker.Blocked, worker.Fail:
		d.Note = *reason
	case worker.Complete:
		d.Note, d.NoChange, d.SideFindings, d.Seam = *summary, *noChange, side, *seam
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "pr-title":
				d.PRTitle = prTitle
			case "pr-body":
				d.PRBody = prBody
			}
		})
		ids, err := parseIDs(*used)
		if err != nil {
			return err
		}
		d.MemoryUsed = ids
	}
	k, err := relay(relayWait)
	if err != nil {
		return err
	}
	id, err := k.Declare(d)
	if err != nil {
		return err
	}
	fmt.Printf("accepted as event %d\n", id)
	return nil
}

// relayWait is how long a worker's report waits for a supervisor that
// can't be reached, a restart say, before it fails and the worker retries.
// Idle and fatal hooks wait as long, and adapters time them from HookWait.
const relayWait = adapter.HookWait

// relay reaches the supervisor's broker for this run; a worker's ak never
// opens ak.db.
func relay(wait time.Duration) (worker.Relay, error) {
	dir := os.Getenv("AK_RUN_DIR")
	if dir == "" {
		return worker.Relay{}, errors.New("AK_RUN_DIR is not set: this runs in a worker session agent-kernel started")
	}
	return worker.Relay{RunDir: dir, Token: os.Getenv("AK_TOKEN"), Wait: wait}, nil
}

func remember(n worker.Learning) error {
	k, err := relay(relayWait)
	if err != nil {
		return err
	}
	id, err := k.Propose(n)
	if err != nil {
		return err
	}
	where := "this repo"
	if n.Scope == "workspace" {
		where = "this workspace"
	}
	fmt.Printf("noted for %s as event %d\n", where, id)
	return nil
}

var looksLikeID = regexp.MustCompile(`^#?[0-9]+,?$`)

// parseIDs reads note ids such as "3,5", "#3 #5" or "".
func parseIDs(s string) ([]int64, error) {
	var ids []int64
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		id, err := strconv.ParseInt(strings.TrimPrefix(f, "#"), 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%q is not a note id", f)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// skillCmd is the skill tool as a command: it prints a skill's file from the
// run's own built plugin, or lists its skills.
func skillCmd(args []string) error {
	fs := flag.NewFlagSet("worker skill", flag.ExitOnError)
	path := fs.String("path", "", "a file the skill names, relative to its dir; default its SKILL.md")
	var name string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	fs.Parse(args)
	// The flag parser stops at the first name, so a name after the flags is
	// what's left.
	if name == "" && fs.NArg() == 1 {
		name = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return fmt.Errorf("ak worker skill takes one skill name, and got %s too", strings.Join(fs.Args(), " "))
	}
	k, err := relay(relayWait)
	if err != nil {
		return err
	}
	role, err := k.Role()
	if err != nil {
		return err
	}
	if !role.Skills {
		return errors.New("the kernel serves no skills pack to this run: its harness loads the pack itself, or it has none")
	}
	out, err := worker.ServeSkill(runPack(k.RunDir), worker.SkillIn{Skill: name, Path: *path})
	if err != nil {
		return err
	}
	for _, s := range out.Skills {
		fmt.Printf("%s: %s\n", s.Name, s.Description)
	}
	if out.Text != "" {
		fmt.Printf("Base directory for this skill: %s\n\n%s", out.Dir, out.Text)
		if !strings.HasSuffix(out.Text, "\n") {
			fmt.Println()
		}
	}
	return nil
}

func readMessages() error {
	k, err := relay(relayWait)
	if err != nil {
		return err
	}
	ms, err := k.ReadMessages()
	if err != nil {
		return err
	}
	if len(ms) == 0 {
		fmt.Println("no new messages")
	}
	for _, m := range ms {
		fmt.Printf("message %d from the captain:\n%s\n\n", m.Seq, m.Text)
	}
	return nil
}

func mcpCmd() error {
	k, err := relay(relayWait)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return worker.Serve(ctx, k, version, runPack(k.RunDir))
}

// mcpCaptain serves the captain tools to a chat assistant. It needs no token:
// it acts for the user who started the assistant. A worker whose harness loads
// the user's MCP servers (Copilot CLI) would start it too, and through it could
// turn off its own checks, answer its own question or write the user's notes,
// so it refuses to serve one.
func mcpCaptain(args []string) error {
	fs := flag.NewFlagSet("mcp-captain", flag.ExitOnError)
	noStart := fs.Bool("no-autostart", false, "never start a supervisor; commands queue until one runs")
	wait := fs.Duration("wait", 60*time.Second, "how long a tool waits for the supervisor's verdict")
	backend := fs.String("session-backend", "", "session backend for a supervisor it starts: tmux or hc "+
		"(default $AK_SESSION_BACKEND, else tmux)")
	workspace := fs.String("workspace", "", "the workspace this session serves (default $AK_WORKSPACE, else the one "+
		"whose dirs hold the session's directory, else none); default unbinds")
	fs.Parse(args)
	if os.Getenv("AK_TOKEN") != "" {
		return errors.New("ak mcp-captain serves the user's own assistant, and this is a worker run (AK_TOKEN is set). " +
			"A worker reports through its own ak server (ak mcp)")
	}
	h := home()
	var svArgs []string
	if *backend != "" {
		if backends(h)[*backend] == nil {
			return fmt.Errorf("unknown session backend %q (want tmux or hc)", *backend)
		}
		svArgs = []string{"-session-backend", *backend}
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return err
	}
	st := captain.Starter{Home: h, Bin: self, Args: svArgs}
	b := *backend
	if b == "" {
		b = envOr("AK_SESSION_BACKEND", "tmux")
	}
	setup := newSetup(h, b, self)
	setup.NoAutostart = *noStart
	svc := &captain.Service{S: s, Home: h, LogPath: st.LogPath(), Wait: *wait,
		Attach:  func(r *store.Run) (string, string) { return attach(h, r) },
		Setup:   setup,
		Ensurer: newEnsurer(setup, self, svArgs, *noStart, 4*time.Minute),
		Want:    captain.WantFrom(*workspace, os.Getenv),
		Apps:    []app.CaptainExtension{factory.Captain(s.DB, h)}}
	if !*noStart {
		svc.Ensure = st.Ensure
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return captain.Serve(ctx, svc, version)
}

// hook records a harness hook. It always exits 0 so a kernel problem never
// blocks the harness; the broker logs errors other than a stale token in the
// run dir.
func hook(args []string) {
	// The harness writes the hook payload here; read all of it so it never
	// blocks on a full pipe.
	payload, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	io.Copy(io.Discard, os.Stdin)
	if len(args) != 2 || os.Getenv("AK_TOKEN") == "" || os.Getenv("AK_RUN_DIR") == "" {
		return
	}
	var kind, detail string
	var ok bool
	switch args[0] {
	case "claude":
		if kind, ok = claude.HookKind(args[1]); !ok {
			return
		}
		detail = claude.StopError(args[1], payload)
		if why, bad := claude.LoginFailure(args[1], payload); bad {
			kind, detail = adapter.HookFatal, why
		}
	case "copilot":
		if kind, ok = copilot.HookKind(args[1]); !ok {
			return
		}
	default:
		return
	}
	at := time.Now().Unix()
	// Busy and activity hooks try once, so a stopped supervisor doesn't slow
	// each tool call.
	var wait time.Duration
	if kind == adapter.HookIdle || kind == adapter.HookFatal {
		wait = hookWait
	}
	k, _ := relay(wait)
	// With no supervisor, keep the hook for the next one to replay. An
	// activity hook only bumps the run's last activity, so it isn't kept.
	if err := k.Hook(kind, args[1], detail); errors.Is(err, worker.ErrUnreachable) && kind != adapter.HookActivity {
		worker.Spool(k.RunDir, worker.SpoolEntry{Token: k.Token, Kind: kind, Event: args[1], Detail: detail, At: at})
	}
}

// hookWait is adapter.HookWait, shortened by tests.
var hookWait = adapter.HookWait

// sessionContext writes the plugin's SessionStart hook output. Inside a
// lane's worker or judge (AK_TOKEN set) it writes nothing: the routing rule
// is for the user's own sessions. SessionStart never creates the kernel home.
// Besides the model's context it gives the user a one-line banner, the
// systemMessage, that names the session's mode from the hook input's
// agent_type.
//
// Copilot CLI ignores SessionStart's additionalContext, so the plugin also
// runs "session-context prompt" on Copilot's userPromptSubmitted and
// "session-context compact" on its preCompact: see copilotSessionContext.
// The prompt path creates AK_HOME/session-context for its markers.
//
// After a compaction (SessionStart's source compact) the context also holds a
// short kernel snapshot, and "session-context pre-compact", Claude Code's
// PreCompact hook, prints what the summary should keep and drop. Claude Code
// adds that plain text to the summarizer's instructions. It prints it only
// in a captain session: a full session does its own work inline and needs
// the tool output and PR status the text says to drop. Copilot CLI runs
// PreCompact too, but only as a notification, so there it prints nothing.
func sessionContext(args []string, in io.Reader, out io.Writer) {
	b, _ := io.ReadAll(io.LimitReader(in, 1<<20))
	if os.Getenv("AK_TOKEN") != "" {
		return
	}
	if len(args) > 0 && args[0] == "pre-compact" {
		if os.Getenv("COPILOT_CLI") != "1" && captainAgent(b) {
			io.WriteString(out, captain.CompactInstructions)
		}
		return
	}
	if len(args) > 0 {
		copilotSessionContext(args[0], b, out)
		return
	}
	var start struct {
		Source string `json:"source"`
	}
	json.Unmarshal(b, &start)
	captainMode := captainAgent(b)
	cs := hookSession(b)
	banner := sessionBanner(captainMode) + bannerWorkspace(cs)
	var self *store.CaptainSession
	if captainMode {
		self = &cs
	}
	b, err := json.Marshal(map[string]any{"systemMessage": banner,
		"hookSpecificOutput": map[string]string{
			"hookEventName": "SessionStart", "additionalContext": sessionContextText(start.Source == "compact", self)}})
	if err == nil {
		out.Write(append(b, '\n'))
	}
}

// The banners the SessionStart hook shows the user, one per mode.
const (
	captainBanner = "agent-kernel: captain session. Work goes to lanes. This session can't merge, push or run commands."
	fullBanner    = "agent-kernel: full session. Routing is on, and this session can also merge and run commands."
)

func sessionBanner(captainMode bool) string {
	if captainMode {
		return captainBanner
	}
	return fullBanner
}

// hookSession is the Claude Code session a SessionStart payload is from.
func hookSession(payload []byte) store.CaptainSession {
	var in struct {
		SessionID string `json:"session_id"`
		Cwd       string `json:"cwd"`
	}
	json.Unmarshal(payload, &in)
	return store.CaptainSession{Harness: "claude-code", SessionID: in.SessionID,
		Cwd: cmp.Or(os.Getenv("CLAUDE_PROJECT_DIR"), in.Cwd)}
}

// bannerWorkspace is the banner's sentence on the workspace session cs's
// captain MCP server binds to, from ak.db opened read-only, or "" when it
// binds to none or ak.db can't be read.
func bannerWorkspace(cs store.CaptainSession) string {
	db := supervisor.DBPath(home())
	if !isFile(db) {
		return ""
	}
	s, err := store.OpenReadOnly(db)
	if err != nil {
		return ""
	}
	defer s.Close()
	return captain.BindingBanner(s.DB, cs, captain.WantFrom("", os.Getenv), now())
}

// captainAgent reports whether a Claude Code hook or status line input is
// from a session started with --agent agent-kernel:captain. Claude Code puts
// the agent in agent_type (hooks and status line) and agent.name (status
// line), and leaves both out of a plain session. A captain.md copied to
// ~/.claude/agents keeps the bare name captain.
func captainAgent(input []byte) bool {
	var in struct {
		AgentType string `json:"agent_type"`
		Agent     struct {
			Name string `json:"name"`
		} `json:"agent"`
	}
	json.Unmarshal(input, &in)
	switch cmp.Or(in.AgentType, in.Agent.Name) {
	case "agent-kernel:captain", "captain":
		return true
	}
	return false
}

// statusLineBudget bounds the lane count's read, so a busy database never
// holds up the host's status line.
const statusLineBudget = 500 * time.Millisecond

// statusLine is a status line command. It prints the session's mode, as the
// banner names it, and how many items need the user, as ak attention lists
// them. A session bound to a workspace, by its captain MCP server, by
// AK_WORKSPACE or by its directory, gets "@" and the workspace's name after
// the mode ("captain@work"), and the count covers only that workspace's
// lanes. Under Copilot CLI ("statusline copilot"), whose status line input
// doesn't name the agent, it leaves the mode out and prints the workspace
// alone. The count comes from opening ak.db with mode=ro, which
// never creates the kernel home, upgrades the database, calls the forge or
// starts a supervisor. SQLite can still add ak.db's -shm and -wal files. Any error, or a read that takes longer than
// statusLineBudget, leaves the count out. Inside a lane's worker or judge it
// prints nothing.
func statusLine(args []string, in io.Reader, out io.Writer) {
	b, _ := io.ReadAll(io.LimitReader(in, 1<<20))
	if os.Getenv("AK_TOKEN") != "" {
		return
	}
	mode := "full"
	switch {
	case len(args) > 0 && args[0] == "copilot":
		mode = ""
	case captainAgent(b):
		mode = "captain"
	}
	harness := "claude-code"
	if mode == "" {
		harness = "copilot"
	}
	read := make(chan needYou, 1)
	go func() { read <- needYouIn(statusSession(harness, b), captain.WantFrom("", os.Getenv)) }()
	need := ""
	select {
	case r := <-read:
		switch {
		case r.Workspace == "":
		case mode == "":
			mode = r.Workspace
		default:
			mode += "@" + r.Workspace
		}
		if r.N > 0 {
			need = fmt.Sprintf("%d need you", r.N)
		}
	case <-time.After(statusLineBudget):
	}
	line := "ak"
	if parts := slices.DeleteFunc([]string{mode, need}, func(p string) bool { return p == "" }); len(parts) > 0 {
		line += ": " + strings.Join(parts, ", ")
	}
	signal.Ignore(syscall.SIGPIPE)
	fmt.Fprintln(out, line)
}

// statusSession is the session a status line input is from. Its directory
// is the one the session started in, where its captain MCP server runs,
// else the one it is in now.
func statusSession(harness string, input []byte) store.CaptainSession {
	var in struct {
		SessionID string `json:"session_id"`
		Cwd       string `json:"cwd"`
		Workspace struct {
			ProjectDir string `json:"project_dir"`
		} `json:"workspace"`
	}
	json.Unmarshal(input, &in)
	return store.CaptainSession{Harness: harness, SessionID: in.SessionID, Cwd: cmp.Or(in.Workspace.ProjectDir, in.Cwd)}
}

// needYou is what the status line says of the kernel: the workspace the
// session serves, "" for none, and how many items need the user there, -1
// when it can't read the database.
type needYou struct {
	Workspace string
	N         int
}

// needYouIn reads the workspace session cs serves, from its binding or
// want, and counts what needs the user there, as ak attention -workspace
// lists it. An unbound session counts every workspace.
func needYouIn(cs store.CaptainSession, want captain.Want) needYou {
	db := supervisor.DBPath(home())
	if !isFile(db) {
		return needYou{N: -1}
	}
	s, err := store.OpenReadOnly(db)
	if err != nil {
		return needYou{N: -1}
	}
	defer s.Close()
	w, err := captain.ServedWorkspace(s.DB, cs, want)
	if err != nil {
		return needYou{N: -1}
	}
	r, ws := needYou{}, supervisor.AnyWorkspace
	if w != nil {
		r.Workspace, ws = w.Name, w.ID
	}
	items, _, err := supervisor.AttentionIn(s, now(), supervisor.DefaultBusyStale, ws)
	if err != nil {
		r.N = -1
		return r
	}
	r.N = len(items)
	return r
}

// sessionContextText is the session's context, with the kernel snapshot
// when the session was just compacted. Only a captain session's snapshot
// has the watch line, and a captain session's is scoped to the workspace
// its MCP server bound it to. self is that session, nil for any other.
func sessionContextText(compacted bool, self *store.CaptainSession) string {
	var snapshot func(int) string
	if compacted {
		snapshot = kernelSnapshot(self)
	}
	var s *store.Store
	if db := supervisor.DBPath(home()); isFile(db) {
		if st, err := store.Open(db); err == nil {
			defer st.Close()
			s = st
		}
	}
	return captain.SessionContext(s, now(), snapshot)
}

// kernelSnapshot reads the attention cursor and then the bearings snapshot
// from ak.db opened read-only, in that order so nothing recorded between the
// two reads is missed by the watch, and returns what formats them for a
// compacted session in a given budget. It never creates the kernel home,
// upgrades the database or calls the forge. With no ak.db it is nil, and a
// failed read gives captain.SnapshotUnavailable.
func kernelSnapshot(self *store.CaptainSession) func(int) string {
	db := supervisor.DBPath(home())
	if !isFile(db) {
		return nil
	}
	b, cursor, workspace, row, err := readSnapshot(db, self)
	if err != nil {
		return func(int) string { return captain.SnapshotUnavailable }
	}
	watch := ""
	if self != nil {
		watch = captain.SnapshotWatch(home(), cursor, captain.Leader(home()) != nil, workspace, row)
	}
	return func(budget int) string { return captain.Snapshot(b, watch, budget) }
}

// readSnapshot reads the attention cursor and the bearings snapshot, scoped
// to the workspace self is bound to, that workspace's name ("" for none),
// and self's captain session row (0 for none) for its watch to record
// itself against.
func readSnapshot(db string, self *store.CaptainSession) (*bearings.Report, int64, string, int64, error) {
	s, err := store.OpenReadOnly(db)
	if err != nil {
		return nil, 0, "", 0, err
	}
	defer s.Close()
	cursor, err := store.MaxAttention(s.DB)
	if err != nil {
		return nil, 0, "", 0, err
	}
	o := bearings.Options{Now: now()}
	w, err := captain.SessionWorkspace(s.DB, self)
	if err != nil {
		return nil, 0, "", 0, err
	}
	name := ""
	if w != nil {
		o.Workspace, name = &w.ID, w.Name
	}
	var row int64
	if self != nil {
		if row, err = store.CaptainSessionRow(s.DB, *self); err != nil {
			return nil, 0, "", 0, err
		}
	}
	b, err := bearings.Snapshot(s, o)
	return b, cursor, name, row, err
}

// sessionMarkerAge is how long a Copilot session's marker is kept. A session
// still going after that gets the context once more.
const sessionMarkerAge = 7 * 24 * time.Hour

// copilotSessionContext gives a Copilot CLI session the SessionStart text on
// its first prompt, and again on the first prompt after a compaction. A
// marker per session in AK_HOME/session-context, which it creates along with
// the kernel home, records that it was given. preCompact also leaves a
// ".compacted" flag next to it, so that the next prompt adds the kernel
// snapshot, as SessionStart does under Claude Code: Copilot has no hook after
// a compaction, and its preCompact output can't steer the summary. Its hook
// input doesn't name a captain agent, so the snapshot has no watch line. Only
// Copilot runs these hooks (Claude Code ignores the camelCase event names),
// and COPILOT_CLI guards against any other host. Errors print nothing.
func copilotSessionContext(event string, payload []byte, out io.Writer) {
	if os.Getenv("COPILOT_CLI") != "1" {
		return
	}
	var p struct {
		SessionID  string `json:"sessionId"`
		SessionID2 string `json:"session_id"`
	}
	json.Unmarshal(payload, &p)
	id := cmp.Or(p.SessionID, p.SessionID2)
	if id == "" {
		return
	}
	dir := filepath.Join(home(), "session-context")
	marker := filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(id))))
	compacted := marker + ".compacted"
	switch event {
	case "compact":
		os.Remove(marker)
		// Only a delivery makes the directory: without one there is no
		// marker to redo, and the next prompt is the first anyway.
		os.WriteFile(compacted, nil, 0o600)
		return
	case "prompt":
	default:
		return
	}
	if _, err := os.Lstat(marker); err == nil {
		return
	}
	_, flagErr := os.Lstat(compacted)
	// Build the text before claiming the marker, and drop the claim if the
	// write fails, so a slow store or a closed stdout doesn't use up the
	// session's one delivery. SIGPIPE would end the process before that.
	b, err := json.Marshal(map[string]string{"additionalContext": sessionContextText(flagErr == nil, nil)})
	if err != nil {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	pruneSessionMarkers(dir, time.Now().Add(-sessionMarkerAge))
	f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return
	}
	f.Close()
	signal.Ignore(syscall.SIGPIPE)
	if _, err := out.Write(append(b, '\n')); err != nil {
		os.Remove(marker)
		return
	}
	os.Remove(compacted)
}

func pruneSessionMarkers(dir string, before time.Time) {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && fi.ModTime().Before(before) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// newSetup builds the setup checks for home h and a supervisor on backend.
func newSetup(h, backend, self string) *captain.Setup {
	pass, _ := claude.PassPatterns(os.Getenv("AK_PASS_ENV"))
	ad := &claude.Adapter{Bin: envOr("AK_CLAUDE", "claude"), Pass: pass}
	sb := captain.Tool{Name: "tmux", Bin: "tmux", Fix: "install tmux"}
	if backend == "hc" {
		sb = captain.Tool{Name: "hc", Bin: envOr("AK_HC", "hc"), Fix: "install Herdr Core, or use the tmux backend"}
	}
	gh := envOr("AK_GH", "gh")
	_, cfg := envMaxLive()
	_, checksErr := envMaxChecks()
	_, err := housekeep.FromEnv(os.Getenv)
	_, goErr := goenv.FromEnv(os.Getenv, "/")
	procCap, capErr := contain.CapFromEnv(os.Getenv)
	cfg = errors.Join(cfg, checksErr, err, goErr, capErr)
	if _, err := supervisor.GateFromEnv(os.Getenv); err != nil {
		cfg = errors.Join(cfg, checksErr, err)
	}
	harnessName := supervisor.DefaultHarness()
	if captain.Leader(h) != nil {
		// Read-only, so a check never upgrades ak.db under the supervisor.
		// A supervisor that holds the lock may not have created ak.db yet,
		// which leaves the default harness, as an empty store does.
		s, err := store.OpenPeek(supervisor.DBPath(h))
		if err != nil && !errors.Is(err, store.ErrNoDatabase) {
			cfg = errors.Join(cfg, err)
		} else if err == nil {
			// An error here is most likely a supervisor that holds the lock
			// but hasn't created its tables yet. It has no leader row to
			// name a harness, so the default stands, as it would on an
			// empty store.
			if name, err := supervisor.LeaderHarness(s.DB); err == nil && name != "" {
				harnessName = name
			}
			s.Close()
		}
	}
	// A rebuild changes the current build mid-session, so it's read on each check.
	cur := func() supervisor.Fingerprint {
		bin, managed := newSupervisorBin(h, self)
		f := supervisor.EnvFingerprint(os.Getenv, h, bin)
		f.Set("AK_SESSION_BACKEND", backend, false)
		f.Managed = managed
		return f
	}
	setup := &captain.Setup{Config: cfg, Home: h, Bin: self, Current: cur, Harness: ad, HarnessBin: os.Getenv("AK_CLAUDE"),
		Launched: os.Getenv("AK_LAUNCHER"), LaunchWarn: os.Getenv("AK_LAUNCH_WARN"), LaunchBuild: os.Getenv("AK_LAUNCH_BUILD"), AllowUnverified: os.Getenv("AK_ALLOW_UNVERIFIED") == "1",
		VerifiedVersions: claude.VerifiedVersions,
		Probe:            func() adapter.Login { return ad.ProbeLogin(90 * time.Second) },
		GHAuth:           func() error { return ghAuth(gh) },
		GH:               gh,
		Pinned:           func() bool { return pinned(h) },
		ClaudeConfig:     claudeConfigDir(),
		ProcCap:          procCap,
		Contain:          contain.Available,
		Tools: []captain.Tool{{Name: "git", Bin: "git", Fix: "install git"},
			{Name: "gh", Bin: gh, Scope: captain.ScopePR,
				Fix: "install the GitHub CLI (https://cli.github.com) and run `gh auth login`; pr lanes open their PR with it, and reports on a PR read it with it. push and local lanes and other reports don't need it"},
			sb}}
	switch harnessName {
	case "claude-code":
	case "copilot":
		p, _ := copilot.PassPatterns(os.Getenv("AK_PASS_ENV"))
		a := &copilot.Adapter{Bin: envOr("AK_COPILOT", "copilot"), Pass: p, Home: h}
		setup.Harness, setup.HarnessBin = a, os.Getenv("AK_COPILOT")
		setup.Probe, setup.VerifiedVersions = a.CheckLogin, copilot.VerifiedVersions
	case "agy":
		a := &agy.Adapter{Bin: envOr("AK_AGY", "agy")}
		setup.Harness, setup.HarnessBin = setupHarness{a}, os.Getenv("AK_AGY")
		setup.Probe, setup.VerifiedVersions = nil, agy.VerifiedVersions
	case "muse":
		a := muse.New(nil, nil, envOr("AK_MUSE", "muse-cli"), pass)
		setup.Harness, setup.HarnessBin = a, os.Getenv("AK_MUSE")
		setup.Probe, setup.VerifiedVersions = nil, muse.VerifiedVersions
	default:
		setup.Config = fmt.Errorf("unknown default harness %q, want claude-code, copilot, agy or muse", harnessName)
	}
	return setup
}

type setupHarness struct{ adapter.Adapter }

func (s setupHarness) CheckLogin() adapter.Login {
	if a, ok := s.Adapter.(adapter.LoginChecker); ok {
		return a.CheckLogin()
	}
	return adapter.Login{State: adapter.LoginUnknown, Detail: "this harness cannot check its stored login"}
}

// pinned reports whether home's store has a skills pin. It never creates
// or upgrades the store.
func pinned(home string) bool {
	db := supervisor.DBPath(home)
	if !isFile(db) {
		return false
	}
	s, err := store.OpenPeek(db)
	if err != nil {
		return false
	}
	defer s.Close()
	_, ok, _ := skills.Current(s.DB)
	return ok
}

func ghAuth(gh string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, gh, "auth", "status").CombinedOutput()
	if err == nil {
		return nil
	}
	msg := strings.Join(strings.Fields(string(out)), " ")
	if msg == "" {
		msg = err.Error()
	} else {
		msg = clip(msg, 303)
	}
	return fmt.Errorf("`gh auth status` failed: %s", msg)
}

func doctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	live := fs.Bool("live", false, "also send Claude Code one tiny test prompt (one small model call)")
	asJSON := fs.Bool("json", false, "print JSON")
	backend := fs.String("session-backend", envOr("AK_SESSION_BACKEND", "tmux"), "the backend to check: tmux or hc")
	fs.Parse(args)
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// Before anything else reads ak.db. Every read in doctor is read-only,
	// so doctor never upgrades the database under a running supervisor.
	db := supervisor.DBPath(home())
	schema, haveDB := schemaCheck(db)
	cs := newSetup(home(), *backend, resolveBin(self)).Run(*live)
	if haveDB {
		cs = append(cs, schema)
	}
	healthy := captain.Healthy(cs)
	// The floor report doesn't change doctor's exit status. It needs the
	// schema of this build, so an ak.db of another one skips it.
	if haveDB {
		if s, err := store.OpenReadOnly(db); err == nil {
			cs = append(cs, captain.FloorChecks(s.DB)...)
			s.Close()
		}
	}
	if *asJSON {
		b, _ := json.MarshalIndent(cs, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Print(captain.FormatChecks(cs))
	}
	if !healthy {
		return errors.New("some checks failed")
	}
	return nil
}

func ensure(args []string) error {
	fs := flag.NewFlagSet("ensure", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	noDash := fs.Bool("no-dash", false, "don't start the dashboard (ak dash)")
	backend := fs.String("session-backend", envOr("AK_SESSION_BACKEND", "tmux"), "session backend for a supervisor it starts: tmux or hc")
	fs.Parse(args)
	if os.Getenv("AK_TOKEN") != "" {
		return errors.New("ak ensure sets up the user's own machine, and this is a worker run (AK_TOKEN is set)")
	}
	h := home()
	if backends(h)[*backend] == nil {
		return fmt.Errorf("unknown session backend %q (want tmux or hc)", *backend)
	}
	var svArgs []string
	if *backend != envOr("AK_SESSION_BACKEND", "tmux") {
		svArgs = []string{"-session-backend", *backend}
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	self = resolveBin(self)
	steps := newEnsurer(newSetup(h, *backend, self), self, svArgs, false, 15*time.Minute).Run(*noDash)
	ready := captain.Ready(steps)
	if *asJSON {
		b, _ := json.MarshalIndent(struct {
			Ready bool           `json:"ready"`
			Steps []captain.Step `json:"steps"`
		}{ready, steps}, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Print(captain.FormatSteps(steps))
	}
	if !ready {
		return errors.New("not ready: some items need you")
	}
	return nil
}

// newSupervisorBin is the ak a supervisor started now from here would run:
// the plugin's newest build in h/bin, unless AK_BIN pins one, else self.
// ensure starts that one, and check_setup judges staleness against it.
// managed reports the plugin's build, which is also the one `ak supervise
// -restart` moves onto.
func newSupervisorBin(h, self string) (bin string, managed bool) {
	if os.Getenv("AK_BIN") == "" {
		if b, err := filepath.EvalSymlinks(filepath.Join(h, "bin", "ak")); err == nil && isFile(b) {
			return b, true
		}
	}
	return self, false
}

// newEnsurer builds ensure's steps for setup. The supervisor and dashboard it
// starts run the plugin's newest build when there is one, else self.
func newEnsurer(setup *captain.Setup, self string, svArgs []string, noStart bool, buildWait time.Duration) *captain.Ensurer {
	h := setup.Home
	st := captain.Starter{Home: h, Bin: self, Args: svArgs}
	e := &captain.Ensurer{Setup: setup, LogPath: st.LogPath(), NoStart: noStart}
	if script := launcherScript(); script != "" {
		env := append(os.Environ(), "AK_HOME="+h)
		e.Build = func() captain.Step { return captain.LauncherBuild(script, env, buildWait) }
	} else {
		e.Build = func() captain.Step {
			return captain.Step{Name: "build", Status: captain.StepOK,
				Detail: "no agent-kernel plugin launcher found, so " + self + " runs as installed"}
		}
	}
	// Read after the build step, so a fresh build is the one that runs.
	newest := func() string { b, _ := newSupervisorBin(h, self); return b }
	e.Start = func() (int, error) {
		st.Bin = newest()
		return st.Ensure()
	}
	e.Current = newest
	e.Dash = func() captain.Step { return captain.DashStarter{Home: h, Bin: newest()}.Ensure() }
	return e
}

// launcherScript finds the plugin's launcher, ak-mcp: the one that started
// this server, the plugin's root, AK_SRC's copy, then the marketplace clones
// Claude Code and Copilot CLI keep. "" when there is none, as for an ak
// installed without the plugin, or only one too old to have the build step.
func launcherScript() string {
	const rel = "plugins/agent-kernel/scripts/ak-mcp"
	cands := []string{os.Getenv("AK_LAUNCH_SCRIPT")}
	for _, k := range []string{"CLAUDE_PLUGIN_ROOT", "PLUGIN_ROOT"} {
		if r := os.Getenv(k); r != "" {
			cands = append(cands, filepath.Join(r, "scripts", "ak-mcp"))
		}
	}
	if src := os.Getenv("AK_SRC"); src != "" {
		cands = append(cands, filepath.Join(src, rel))
	}
	u, _ := os.UserHomeDir()
	cfg := claudeConfigDir()
	cache := envOr("COPILOT_CACHE_HOME", filepath.Join(envOr("XDG_CACHE_HOME", filepath.Join(u, ".cache")), "copilot"))
	for _, dir := range []string{filepath.Join(cfg, "plugins", "marketplaces"), filepath.Join(cache, "marketplaces")} {
		m, _ := filepath.Glob(filepath.Join(dir, "*", rel))
		for _, c := range m {
			// Only a clone of agent-kernel itself, not any marketplace that
			// happens to have a script at that path.
			if b, err := os.ReadFile(filepath.Join(c, "..", "..", "..", "..", "go.mod")); err == nil &&
				regexp.MustCompile(`(?m)^module github\.com/(venkatsowrirajan|venkata91)/agent-kernel$`).Match(b) {
				cands = append(cands, c)
			}
		}
	}
	for _, c := range cands {
		// An older launcher has no ensure step, and would take the flag
		// for the server's.
		if b, err := os.ReadFile(c); c != "" && err == nil && strings.Contains(string(b), "--ensure-build") {
			return c
		}
	}
	return ""
}

// claudeConfigDir is Claude Code's config dir: CLAUDE_CONFIG_DIR, or
// ~/.claude.
func claudeConfigDir() string {
	u, _ := os.UserHomeDir()
	return envOr("CLAUDE_CONFIG_DIR", filepath.Join(u, ".claude"))
}

func resolveBin(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func versionCmd() error {
	fmt.Println("ak", version)
	a := &claude.Adapter{Bin: envOr("AK_CLAUDE", "claude")}
	v, err := a.Version()
	if err != nil {
		fmt.Println("claude-code: not found:", err)
		return nil
	}
	verified := "verified"
	if newest, ok := a.NewerPatch(v); ok {
		verified = fmt.Sprintf("NOT verified, but a newer patch of verified %s, so it runs with a warning", newest)
	} else if !a.Verified(v) {
		verified = fmt.Sprintf("NOT verified (verified: %s)", strings.Join(claude.VerifiedVersions, ", "))
	}
	fmt.Printf("claude-code %s, %s\n", v, verified)
	return nil
}
