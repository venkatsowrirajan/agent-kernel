package devlane

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/contain"
	"github.com/venkatsowrirajan/agent-kernel/internal/egress"
	"github.com/venkatsowrirajan/agent-kernel/internal/goenv"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// DefaultCheckTimeout bounds one verification's checks, all commands together.
const DefaultCheckTimeout = 15 * time.Minute

// MaxTimeoutMinutes is the longest time limit a repo can set: a day.
const MaxTimeoutMinutes = 24 * 60

// RepoConfig is a repo's verification settings. They live in the kernel's
// repo registry, not in the repo, so a worker's commits never carry or change
// them.
type RepoConfig struct {
	Harness               string              `json:"harness,omitempty"`
	Model                 string              `json:"model,omitempty"`
	ReviewHarness         string              `json:"review_harness,omitempty"`
	ReviewModel           string              `json:"review_model,omitempty"`
	ReasoningEffort       string              `json:"reasoning_effort,omitempty"`
	ReviewReasoningEffort string              `json:"review_reasoning_effort,omitempty"`
	ReviewModels          []store.ReviewModel `json:"review_models,omitempty"`
	ReviewRounds          int                 `json:"review_rounds,omitempty"`
	Checks                []string            `json:"checks,omitempty"`    // nil: detect them
	NoChecks              bool                `json:"no_checks,omitempty"` // run none
	Review                bool                `json:"review,omitempty"`    // review every lane by default
	// NoReview records an explicit review off. Review stays off by default
	// either way; ak doctor reports a repo without review as below the floor.
	NoReview       bool         `json:"no_review,omitempty"`
	TimeoutMinutes int          `json:"timeout_minutes,omitempty"`
	Judge          *JudgeConfig `json:"judge,omitempty"`
	// NoFollow stops the kernel following PR lanes' PRs by default (see
	// Following); FollowRounds caps a PR's automatic fix rounds, 0 meaning
	// DefaultFollowRounds.
	NoFollow     bool `json:"no_follow,omitempty"`
	FollowRounds int  `json:"follow_rounds,omitempty"`
	// NoPRReview stops the kernel starting a factory-reviewer review lane on
	// each new head of a PR it follows (see PRReviewOn).
	NoPRReview      bool   `json:"no_pr_review,omitempty"`
	PRReplies       string `json:"pr_replies,omitempty"`
	ReplyAgeSeconds int64  `json:"reply_age_seconds,omitempty"`
	// ReviewPost says whether a review the kernel drafts on someone else's
	// PR waits for the user (ask, the default) or posts on its own (auto).
	ReviewPost string `json:"review_post,omitempty"`
	// DiffLines is the most added lines a lane delivers without asking the
	// captain, 0 meaning DefaultDiffLimit. DiffExclude names paths that
	// don't count (ExcludedPath): nil for DefaultDiffExclude, empty to count
	// every path. omitzero keeps the two apart in the JSON.
	DiffLines   int      `json:"diff_limit,omitempty"`
	DiffExclude []string `json:"diff_exclude,omitzero"`
	// DocsPaths are globs of the paths that hold only docs (see DocsPath),
	// and TestChecks the check commands that a lane whose diff touches only
	// those paths skips. Both empty: every check always runs.
	DocsPaths  []string `json:"docs_paths,omitempty"`
	TestChecks []string `json:"test_checks,omitempty"`
	// MemoryBudget and MemoryUnreviewedBudget are the byte budgets of the
	// repo's confirmed and unreviewed memory notes, 0 meaning the kernel-wide
	// default (memory.EnvBudgets).
	MemoryBudget           int `json:"memory_budget,omitempty"`
	MemoryUnreviewedBudget int `json:"memory_unreviewed_budget,omitempty"`
	// NoMemoryCompact keeps compaction (memory.Compact) off the repo's
	// notes, so merges there wait for the user.
	NoMemoryCompact bool `json:"no_memory_compact,omitempty"`
	// EgressAllow lists exact hostnames, "*.domain" wildcards, or IP literals
	// permitted by the egress proxy (not wired into live worker launches yet).
	EgressAllow []string `json:"egress_allow,omitempty"`
	// Account is the gh login the kernel's GitHub calls and git pushes and
	// fetches for this repo run as; "" for gh's active account. See
	// UseAccounts. It is the registry's account column, not in the JSON.
	Account string `json:"-"`
}

func (c RepoConfig) IsZero() bool {
	return c.Checks == nil && !c.NoChecks && !c.Review && !c.NoReview && c.TimeoutMinutes == 0 && c.Judge == nil && !c.NoFollow &&
		c.FollowRounds == 0 && c.Account == "" && c.Harness == "" && c.Model == "" &&
		c.ReviewHarness == "" && c.ReviewModel == "" && c.ReasoningEffort == "" && c.ReviewReasoningEffort == "" &&
		len(c.ReviewModels) == 0 && c.ReviewRounds == 0 && c.PRReplies == "" && c.ReplyAgeSeconds == 0 &&
		c.DiffLines == 0 && c.DiffExclude == nil && len(c.DocsPaths) == 0 && len(c.TestChecks) == 0 &&
		c.MemoryBudget == 0 && c.MemoryUnreviewedBudget == 0 && !c.NoPRReview && c.ReviewPost == "" && !c.NoMemoryCompact &&
		len(c.EgressAllow) == 0
}

// ReviewOn reports whether the repo's lanes are reviewed unless they say
// otherwise: only when the repo asks for it.
func (c RepoConfig) ReviewOn() bool { return c.Review && !c.NoReview }

// PRReviewOn reports whether the kernel reviews each new head of a PR it
// follows. It is on unless the repo turns it off.
func (c RepoConfig) PRReviewOn() bool { return !c.NoPRReview }

// SetReview records the repo's review setting, on or off.
func (c *RepoConfig) SetReview(on bool) { c.Review, c.NoReview = on, !on }

func (c RepoConfig) Replies() string {
	if c.PRReplies == "" {
		return "auto"
	}
	return c.PRReplies
}

// ReviewPost values.
const (
	ReviewPostAsk  = "ask"
	ReviewPostAuto = "auto"
)

// ReviewPosting is the repo's review_post: ReviewPostAsk unless it is set.
func (c RepoConfig) ReviewPosting() string {
	if c.ReviewPost == "" {
		return ReviewPostAsk
	}
	return c.ReviewPost
}

// MaxFollowRounds is the fix rounds the kernel starts on one PR before it
// stops for the captain.
func (c RepoConfig) MaxFollowRounds() int {
	if c.FollowRounds > 0 {
		return c.FollowRounds
	}
	return DefaultFollowRounds
}

// LoadRepoConfig returns the settings of the repo whose checkout is at repo,
// zero if it isn't registered.
func LoadRepoConfig(q store.Q, repo string) (RepoConfig, error) {
	r, err := store.RepoAt(q, repo)
	if errors.Is(err, store.ErrNotFound) {
		return RepoConfig{}, nil
	}
	if err != nil {
		return RepoConfig{}, err
	}
	return ParseRepoConfig(r)
}

// ParseRepoConfig reads r's settings.
func ParseRepoConfig(r *store.Repo) (RepoConfig, error) {
	var c RepoConfig
	if err := json.Unmarshal([]byte(r.Config), &c); err != nil {
		return RepoConfig{}, fmt.Errorf("repo %s: bad settings in the registry: %w", r.Name, err)
	}
	c.Account = r.Account
	return c, nil
}

// commonPublicSuffixes lists multi-label public suffixes that wildcards in
// egress_allow cannot cover (single-label TLDs are always rejected).
var commonPublicSuffixes = map[string]struct{}{
	"ac.jp": {}, "ac.uk": {}, "appspot.com": {}, "amazonaws.com": {},
	"cloudfront.net": {}, "co.id": {}, "co.il": {}, "co.in": {}, "co.jp": {},
	"co.kr": {}, "co.nz": {}, "co.th": {}, "co.uk": {}, "co.za": {},
	"com.ar": {}, "com.au": {}, "com.br": {}, "com.cn": {}, "com.hk": {},
	"com.mx": {}, "com.my": {}, "com.ph": {}, "com.pl": {}, "com.sg": {},
	"com.tr": {}, "com.tw": {}, "com.vn": {}, "github.io": {}, "gitlab.io": {},
	"go.jp": {}, "gov.uk": {}, "herokuapp.com": {}, "ne.jp": {},
	"net.au": {}, "net.br": {}, "net.cn": {}, "net.in": {}, "net.nz": {},
	"net.uk": {}, "netlify.app": {}, "or.jp": {}, "org.au": {}, "org.br": {},
	"org.cn": {}, "org.il": {}, "org.in": {}, "org.nz": {}, "org.uk": {},
	"org.za": {}, "pages.dev": {}, "vercel.app": {},
}

// ValidEgressAllow checks per-repo egress allowlist entries using egress.NewPolicy,
// rejects IP literals blocked by egress.CheckAddr (loopback, private,
// link-local, metadata, zoned, and other non-global ranges), and rejects
// single-label TLD and common multi-label public-suffix wildcards (such as
// "*.com" or "*.co.uk").
// Accepted entries are exact hostnames, "*.domain" wildcards, or allowed IP literals.
func ValidEgressAllow(patterns []string) error {
	if _, err := egress.NewPolicy(egress.PolicyConfig{Allow: patterns}); err != nil {
		return fmt.Errorf("egress_allow: %w (use hostnames, *.domain wildcards, or IP literals)", err)
	}
	for _, raw := range patterns {
		if strings.HasPrefix(raw, "*.") {
			domain := strings.TrimSuffix(strings.ToLower(strings.TrimPrefix(raw, "*.")), ".")
			if !strings.Contains(domain, ".") {
				return fmt.Errorf("egress_allow: %q: TLD wildcards are not allowed", raw)
			}
			if _, ok := commonPublicSuffixes[domain]; ok {
				return fmt.Errorf("egress_allow: %q: public-suffix wildcards are not allowed", raw)
			}
			continue
		}
		if addr, err := netip.ParseAddr(raw); err == nil {
			if err := egress.CheckAddr(addr); err != nil {
				return fmt.Errorf("egress_allow: %q: %w", raw, err)
			}
		}
	}
	return nil
}

// SaveRepoConfig sets the settings of the repo at repo.
func SaveRepoConfig(s *store.Store, now int64, repo string, c RepoConfig) error {
	_, err := UpdateRepoConfig(s, now, repo, func(rc *RepoConfig) { *rc = c })
	return err
}

// SetRepoAccount sets the account of the registered repo at path, in q,
// which may be the registering transaction.
func SetRepoAccount(q store.Q, path, account string) error {
	if _, err := store.RepoAt(q, path); err != nil {
		return err
	}
	return store.SetRepoAccount(q, path, account)
}

// NotLaneWorktree refuses to register dir, a lane's worktree, as a repo:
// its settings are its lane's repo's, account included.
func NotLaneWorktree(q store.Q, dir string) error {
	of, err := store.ResolveRepo(q, dir)
	if err != nil || of.LaneRepo == "" {
		return err
	}
	return fmt.Errorf("%s is a lane's worktree of %s: change the settings of %s instead", dir, of.LaneRepo, of.LaneRepo)
}

// UpdateRepoConfig applies change to the settings of the repo at repo and
// saves them in one transaction, so two updates at once both land. A repo
// not yet registered is, under a name made from its directory.
func UpdateRepoConfig(s *store.Store, now int64, repo string, change func(*RepoConfig)) (RepoConfig, error) {
	return UpdateRepoConfigChecked(s, now, repo, func(c *RepoConfig) error {
		change(c)
		return nil
	})
}

// UpdateRepoConfigChecked validates and changes settings in the same transaction.
// A callback error rolls back both the settings and any implicit registration.
func UpdateRepoConfigChecked(s *store.Store, now int64, repo string, change func(*RepoConfig) error) (RepoConfig, error) {
	var c RepoConfig
	err := s.Tx(func(tx *sql.Tx) error {
		r, err := store.RepoAt(tx, repo)
		if errors.Is(err, store.ErrNotFound) {
			if err := NotLaneWorktree(tx, repo); err != nil {
				return err
			}
			name, err := store.FreeRepoName(tx, filepath.Base(repo))
			if err != nil {
				return err
			}
			origin, _, _ := Remotes(repo)
			r = &store.Repo{Name: name, Path: repo, Origin: origin, CreatedAt: now}
			if err := store.InsertRepo(tx, r); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if c, err = ParseRepoConfig(r); err != nil {
			return err
		}
		oldEgress := slices.Clone(c.EgressAllow)
		if err := change(&c); err != nil {
			return err
		}
		if !slices.Equal(oldEgress, c.EgressAllow) {
			if err := ValidEgressAllow(c.EgressAllow); err != nil {
				return err
			}
		}
		if c.Account != r.Account {
			if err := store.SetRepoAccount(tx, repo, c.Account); err != nil {
				return err
			}
		}
		b, err := json.Marshal(c)
		if err != nil {
			return err
		}
		return store.SetRepoConfig(tx, repo, string(b))
	})
	return c, err
}

// LaneChecks are a lane's own check settings, which win over the repo's.
type LaneChecks struct {
	Checks   []string
	NoChecks bool
	Review   string // "on", "off", or "" for the repo's setting
}

// Plan is what verification runs for a lane, and why.
type Plan struct {
	Checks []string
	Source string // where Checks came from
	// Off: the lane or the repo turned checks off, so a plan with none
	// delivers. Without it, a lane with no checks asks the captain first.
	Off bool
	// Missing are detected stacks whose tool is not on PATH. Their commands
	// are in Checks, and the checks fail on them without running any.
	Missing []MissingTool
	Review  bool
	Timeout time.Duration
	// The repo's docs paths and test checks; see RepoConfig.DocsPaths.
	DocsPaths  []string
	TestChecks []string
}

// MissingTool is a stack Detect found whose tool is not on PATH.
type MissingTool struct {
	File     string   // what Detect found, such as go.mod
	Tool     string   // the program it needs
	Commands []string // the checks it gives
}

// Note says what is missing and what it does to the checks.
func (m MissingTool) Note() string {
	return fmt.Sprintf("%s found but %s is not on PATH, so its checks fail", m.File, m.Tool)
}

// Result is how checks fail on m, without running anything: the first of
// its commands could not run. The note goes to the log at logPath.
func (m MissingTool) Result(logPath string) CheckResult {
	note := m.Note() + "; put " + m.Tool + " on the supervisor's PATH, or save the repo's checks"
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err == nil {
		os.WriteFile(logPath, []byte("$ "+m.Commands[0]+"\n"+note+"\n"), 0o600)
	}
	return CheckResult{Command: m.Commands[0], Exit: 127, Missing: m.Tool, Tail: note, Log: logPath}
}

// Describe says in one line which checks run and why.
func (p Plan) Describe() string {
	s := "no checks (" + p.Source + ")"
	if !p.Off {
		s += ", so the lane asks the captain before it delivers"
	}
	if len(p.Checks) > 0 {
		s = strings.Join(p.Checks, "; ") + " (" + p.Source + ")"
	}
	for _, m := range p.Missing {
		s += "; " + m.Note()
	}
	return s
}

// Resolve picks a lane's checks: the lane's own, else the repo's settings,
// else what Detect finds in dir. Review is on only when the lane or the repo
// asks for it.
func Resolve(rc RepoConfig, lc LaneChecks, dir string) Plan {
	p := Plan{Timeout: DefaultCheckTimeout, Review: ReviewEnabled(rc, lc), DocsPaths: rc.DocsPaths, TestChecks: rc.TestChecks}
	if rc.TimeoutMinutes > 0 {
		p.Timeout = time.Duration(min(rc.TimeoutMinutes, MaxTimeoutMinutes)) * time.Minute
	}
	switch {
	case lc.NoChecks:
		p.Source, p.Off = "turned off for this lane", true
	case len(lc.Checks) > 0:
		p.Checks, p.Source = lc.Checks, "set for this lane"
	case rc.NoChecks:
		p.Source, p.Off = "turned off for this repo", true
	case len(rc.Checks) > 0:
		p.Checks, p.Source = rc.Checks, "set for this repo"
	default:
		var found []string
		p.Checks, found, p.Missing = Detect(dir)
		p.Source = "none detected"
		if len(found) > 0 {
			p.Source = "detected from " + strings.Join(found, ", ")
		}
	}
	return p
}

// ReviewEnabled resolves review without detecting checks or reading files.
func ReviewEnabled(rc RepoConfig, lc LaneChecks) bool {
	switch lc.Review {
	case "on":
		return true
	case "off":
		return false
	}
	return rc.ReviewOn()
}

var lookPath = exec.LookPath

// makeRule matches a rule's targets: one or two colons, not an assignment
// (:=, ::=).
var makeRule = regexp.MustCompile(`(?m)^([A-Za-z0-9_.-]+(?:[ \t]+[A-Za-z0-9_.-]+)*)[ \t]*::?(?:[^=:]|$)`)

// readSmall returns up to max bytes of the regular file at path, or "". A
// worker can leave a FIFO where a file is expected, and a plain open of one
// blocks until something writes to it.
func readSmall(path string, limit int64) string {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(f, limit))
	return string(b)
}

// Detect finds test and lint commands for common stacks at the top of dir. A
// Makefile with a test or lint target wins, since it is how the repo says to
// run them; otherwise Go, Node and Python are each checked. It returns the
// commands, the files they came from, and the stacks whose tool is not on
// PATH. Their commands are in cmds too: a missing tool fails the checks
// instead of skipping them.
func Detect(dir string) (cmds, found []string, missing []MissingTool) {
	// A FIFO under a marker's name would hang the command it picks.
	has := func(name string) bool {
		fi, err := os.Stat(filepath.Join(dir, name))
		return err == nil && fi.Mode().IsRegular()
	}
	read := func(name string) string { return readSmall(filepath.Join(dir, name), 1<<20) }
	use := func(file, tool string, c ...string) {
		if _, err := lookPath(tool); err != nil {
			missing = append(missing, MissingTool{File: file, Tool: tool, Commands: c})
		}
		cmds, found = append(cmds, c...), append(found, file)
	}

	// Match exact entry names so a case-insensitive filesystem (macOS APFS)
	// does not report Makefile as makefile.
	entries, _ := os.ReadDir(dir)
	names := make(map[string]bool, len(entries))
	for _, e := range entries {
		names[e.Name()] = true
	}
	for _, mk := range []string{"GNUmakefile", "makefile", "Makefile"} {
		if !names[mk] {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, mk)); err != nil {
			continue
		}
		// make reads the first of these that exists, whatever it is.
		if !has(mk) {
			break
		}
		var c []string
		for _, m := range makeRule.FindAllStringSubmatch(read(mk), -1) {
			for _, name := range strings.Fields(m[1]) {
				if t := "make " + name; (name == "test" || name == "lint") && !slices.Contains(c, t) {
					c = append(c, t)
				}
			}
		}
		if len(c) > 0 {
			use(mk, "make", c...)
			return cmds, found, missing
		}
		break
	}
	if has("go.mod") {
		use("go.mod", "go", "go vet ./...", "go test ./...")
	}
	if has("package.json") {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		json.Unmarshal([]byte(read("package.json")), &pkg)
		pm := "npm"
		switch {
		case has("pnpm-lock.yaml"):
			pm = "pnpm"
		case has("yarn.lock"):
			pm = "yarn"
		case has("bun.lock"), has("bun.lockb"):
			pm = "bun"
		}
		var c []string
		// npm init writes a test script that only fails.
		if t := pkg.Scripts["test"]; t != "" && !strings.Contains(t, "no test specified") {
			test := pm + " test"
			if pm == "bun" {
				test = "bun run test" // bun test is bun's own runner, not the script
			}
			c = append(c, test)
		}
		if pkg.Scripts["lint"] != "" {
			c = append(c, pm+" run lint")
		}
		if len(c) > 0 {
			use("package.json", pm, c...)
		}
	}
	pyproject := read("pyproject.toml")
	switch {
	case has("pytest.ini"), has("conftest.py"), strings.Contains(pyproject, "[tool.pytest"),
		strings.Contains(read("setup.cfg"), "[tool:pytest]"), strings.Contains(read("tox.ini"), "[pytest]"):
		// The project's own environment when it has a runner for one, since a
		// bare pytest sees only what is installed for the supervisor.
		switch {
		case has("uv.lock"):
			use("pytest config and uv.lock", "uv", "uv run pytest -q")
		case has("poetry.lock"):
			use("pytest config and poetry.lock", "poetry", "poetry run pytest -q")
		default:
			use("pytest config", "pytest", "pytest -q")
		}
	}
	if has("ruff.toml") || has(".ruff.toml") || strings.Contains(pyproject, "[tool.ruff") {
		use("ruff config", "ruff", "ruff check .")
	}
	return cmds, found, missing
}

// CheckLog is the file in a run dir that holds the output of the checks run
// on that run's work.
const CheckLog = "checks.log"

// CheckResult is how one verification's checks went.
type CheckResult struct {
	Passed   bool   `json:"passed"`
	Command  string `json:"command,omitempty"` // the command that failed
	Exit     int    `json:"exit,omitempty"`
	TimedOut bool   `json:"timed_out,omitempty"`
	// ProcCap is the process cap the failed command hit, 0 if none.
	ProcCap int `json:"proc_cap,omitempty"`
	// Missing is the program the command starts with when it exited 127 and
	// that program is not on PATH: not the worker's to fix.
	Missing string `json:"missing,omitempty"`
	Tail    string `json:"tail,omitempty"` // the end of the failed command's output
	Log     string `json:"log,omitempty"`
	Seconds int    `json:"seconds,omitempty"`
	// Skipped are the test checks a docs-only change didn't run.
	Skipped []string `json:"skipped,omitempty"`
	// Base is how the failed Go tests went when run again on the lane's
	// base, nil when they weren't (see BaseRerun).
	Base *BaseTests `json:"base,omitempty"`
}

// Summary says in one line how the checks went and where the log is.
func (r CheckResult) Summary() string {
	switch {
	case r.Passed && len(r.Skipped) > 0:
		return fmt.Sprintf("checks passed in %ds, test checks skipped on a docs-only change (%s); log %s",
			r.Seconds, strings.Join(r.Skipped, "; "), r.Log)
	case r.Passed:
		return fmt.Sprintf("checks passed in %ds; log %s", r.Seconds, r.Log)
	case r.ProcCap > 0:
		return fmt.Sprintf("check `%s` hit the process cap of %d and was killed; log %s", r.Command, r.ProcCap, r.Log)
	case r.TimedOut:
		return fmt.Sprintf("checks timed out after %ds in `%s`; log %s", r.Seconds, r.Command, r.Log)
	case r.Missing != "":
		return fmt.Sprintf("check `%s` could not run: %s is not on the supervisor's PATH; log %s", r.Command, r.Missing, r.Log)
	case r.Base.PreExisting():
		return fmt.Sprintf("check `%s` failed-pre-existing: %s fail on base %s too; log %s", r.Command,
			strings.Join(r.Base.Failed, ", "), short7(r.Base.SHA), r.Log)
	}
	return fmt.Sprintf("check `%s` failed with exit %d; log %s", r.Command, r.Exit, r.Log)
}

// Feedback is what the worker is told when its checks fail.
func (r CheckResult) Feedback() string {
	what := fmt.Sprintf("`%s` failed with exit %d", r.Command, r.Exit)
	switch {
	case r.ProcCap > 0:
		what = fmt.Sprintf("`%s` had %d processes and threads at once, its process cap (%s), so the kernel killed all of them. "+
			"Look for something that forks without end, such as a shim that calls itself", r.Command, r.ProcCap, contain.CapVar)
	case r.TimedOut:
		what = fmt.Sprintf("`%s` was still running when the checks' time limit ran out", r.Command)
	case r.Missing != "":
		what = fmt.Sprintf("`%s` could not run, since %s is not on the supervisor's PATH", r.Command, r.Missing)
	}
	if b := r.Base; b != nil && len(b.Passed) > 0 {
		what += fmt.Sprintf(". These failed tests pass on the lane's base at %s, so look in your change first: %s",
			short7(b.SHA), strings.Join(b.Passed, ", "))
	}
	return fmt.Sprintf("The kernel ran the repo's checks on your commits, and %s. The end of its output:\n\n%s\n\n"+
		"The full log is %s. Fix the cause, commit, and make sure the check passes before you report complete.",
		what, r.Tail, r.Log)
}

const (
	tailLines = 60
	tailBytes = 6 << 10
)

// CheckPID is the file in a run dir that names the process group of the
// check running there, its start time and its CheckTagEnv, so a supervisor
// that starts after a crash can stop it.
const CheckPID = "checks.pid"

// CheckTagEnv carries a check's tag, which finds its processes and the user
// namespace they run in.
const CheckTagEnv = "AK_CHECK_TAG"

// CheckTmp is the file in a run dir that names the TMPDIR of the checks
// running there, so a supervisor that starts after a crash can remove it.
const CheckTmp = "checks.tmp"

// maxTmpBase is the longest TMPDIR the checks build theirs under. Longer
// ones leave too little of sun_path's 108 bytes for the sockets tests make.
const maxTmpBase = 40

// checkTmpDir makes the checks' TMPDIR: under the inherited one when that is
// short, since it may have been chosen on purpose (/tmp can be noexec or
// small), else under /tmp, and under the inherited one if /tmp fails.
func checkTmpDir() (string, error) {
	base := os.TempDir()
	if len(base) > maxTmpBase {
		if d, err := os.MkdirTemp("/tmp", "ak-chk-"); err == nil {
			return d, nil
		}
	}
	return os.MkdirTemp(base, "ak-chk-")
}

// removeTree removes dir, making it writable first if a plain remove fails,
// as it does on the read-only Go module cache.
func removeTree(dir string) {
	if os.RemoveAll(dir) == nil {
		return
	}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			if fi, err := d.Info(); err == nil {
				os.Chmod(p, fi.Mode().Perm()|0o700)
			}
		}
		return nil
	})
	os.RemoveAll(dir)
}

// removeLeftoverTmp removes the checks' TMPDIR recorded in path. The run dir
// is the worker's to write, so it removes only a directory named as checks'
// are, directly under /tmp or the TMPDIR checks would use.
func removeLeftoverTmp(path string) {
	b, err := os.ReadFile(path)
	os.Remove(path)
	if err != nil {
		return
	}
	d := strings.TrimSpace(string(b))
	if d != filepath.Clean(d) || !strings.HasPrefix(filepath.Base(d), "ak-chk-") {
		return
	}
	if p := filepath.Dir(d); p != "/tmp" && p != filepath.Clean(os.TempDir()) {
		return
	}
	if fi, err := os.Lstat(d); err == nil && fi.IsDir() {
		removeTree(d)
	}
}

// parseCheckPID reads a checks.pid file written as "<pid> <start>\n<tag>\n"
// (or legacy single-line "<pid> <start>" / "<pid> <start> <tag>"). Putting
// the tag on its own line keeps start intact when proc.StartTime contains
// spaces, as macOS ps lstart does.
func parseCheckPID(b []byte) (pg int, start, tag string, ok bool) {
	s := strings.TrimSpace(string(b))
	line1, line2, hasNL := strings.Cut(s, "\n")
	pidStr, rest, found := strings.Cut(line1, " ")
	if !found {
		return 0, "", "", false
	}
	pg, err := strconv.Atoi(pidStr)
	if err != nil || pg <= 1 {
		return 0, "", "", false
	}
	rest = strings.TrimSpace(rest)
	if hasNL {
		return pg, rest, strings.TrimSpace(line2), true
	}
	if st, t, hasTag := strings.Cut(rest, " "); hasTag && !strings.Contains(t, " ") {
		return pg, st, t, true
	}
	return pg, rest, "", true
}

// KillLeftoverChecks stops the process group recorded in pidPath, if it is
// still there, and removes the file and the TMPDIR recorded next to it.
func KillLeftoverChecks(pidPath string) {
	defer removeLeftoverTmp(filepath.Join(filepath.Dir(pidPath), CheckTmp))
	b, err := os.ReadFile(pidPath)
	if err != nil {
		return
	}
	defer os.Remove(pidPath)
	// A crash between creating the file and writing it leaves it empty.
	pg, start, tag, ok := parseCheckPID(b)
	if !ok {
		return
	}
	// A live leader with another start time means the pid was reused. A
	// dead leader's id stays reserved while its group has members.
	if st := proc.StartTime(pg); st == "" || st == start {
		syscall.Kill(-pg, syscall.SIGKILL)
	}
	if tag != "" {
		proc.Kill(func() []proc.P { return proc.WithEnvNS(CheckTagEnv, tag) }, time.Second)
	}
}

// RunChecks runs cmds one by one with /bin/sh in dir, stopping at the first
// failure, with all their output in logPath. Each command runs in a process
// group of its own, killed when the command ends, so nothing it started in
// the background outlives it, and killed with the command when it outlives
// timeout or ctx. With a process cap in the go settings, each command also
// runs in a user namespace of its own, which is swept when it ends and
// killed whole when it reaches the cap. The commands share a fresh, short TMPDIR, removed when
// they end. It returns an error only when the checks could not be run
// at all, or ctx ended them.
func RunChecks(ctx context.Context, dir string, cmds []string, logPath string, timeout time.Duration) (CheckResult, error) {
	return runChecks(ctx, dir, cmds, "", logPath, timeout, goenv.Settings{})
}

// runChecks is RunChecks with note written at the top of the log.
func runChecks(ctx context.Context, dir string, cmds []string, note, logPath string, timeout time.Duration,
	gs goenv.Settings) (res CheckResult, err error) {
	res.Log = logPath
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return res, err
	}
	pidPath := filepath.Join(filepath.Dir(logPath), CheckPID)
	KillLeftoverChecks(pidPath)
	f, err := os.Create(logPath)
	if err != nil {
		return res, err
	}
	defer f.Close()
	f.WriteString(note)
	// A TMPDIR inherited from the supervisor's shell can be long enough
	// (Copilot CLI's /tmp/copilot-<uuid>) that Unix sockets made under it
	// overflow sun_path's 108 bytes, so checks get one of their own.
	tmp, err := checkTmpDir()
	if err != nil {
		return res, err
	}
	tmpPath := filepath.Join(filepath.Dir(logPath), CheckTmp)
	if err := os.WriteFile(tmpPath, []byte(tmp+"\n"), 0o600); err != nil {
		removeTree(tmp)
		return res, err
	}
	defer func() {
		removeTree(tmp)
		os.Remove(tmpPath)
	}()
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	defer func() { res.Seconds = int(time.Since(start).Seconds()) }()
	// CI makes test runners exit instead of watching, and keeps colour
	// codes out of the output the worker reads.
	tag := strconv.FormatInt(time.Now().UnixNano(), 36) + strconv.Itoa(os.Getpid())
	cmdEnv := env("CI=true", "NO_COLOR=1", "GIT_TERMINAL_PROMPT=0", "TMPDIR="+tmp, CheckTagEnv+"="+tag)
	cmdEnv = append(cmdEnv, gs.Env(tctx, cmdEnv, dir)...)
	limit := gs.ProcCap
	if limit > 0 {
		if err := contain.Available(); err != nil {
			fmt.Fprintf(f, "[process containment is unavailable, so these checks run with no process cap: %v]\n", err)
			limit = 0
		}
	}
	for _, c := range cmds {
		fmt.Fprintf(f, "$ %s\n", c)
		off, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return res, err
		}
		cmd := exec.CommandContext(tctx, "/bin/sh", "-c", c)
		cmd.Dir = dir
		cmd.Env = cmdEnv
		// The file, not a pipe: Wait would otherwise wait on anything the
		// command left running that holds its output.
		cmd.Stdout, cmd.Stderr = f, f
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		capHit, err := runContained(cmd, limit, func(pg int) {
			os.WriteFile(pidPath, []byte(fmt.Sprintf("%d %s\n%s\n", pg, proc.StartTime(pg), tag)), 0o600)
		})
		os.Remove(pidPath)
		if errors.Is(err, errNotStarted) {
			return res, err
		}
		if ctx.Err() != nil {
			fmt.Fprintf(f, "\n[stopped: the lane stopped verifying]\n")
			return res, ctx.Err()
		}
		if err == nil && capHit == 0 {
			fmt.Fprintf(f, "\n[exit 0]\n\n")
			continue
		}
		res.Command, res.Tail = c, fileTail(f, off)
		var ee *exec.ExitError
		switch {
		case capHit > 0:
			res.ProcCap, res.Exit = capHit, -1
			fmt.Fprintf(f, "\n[killed: %s]\n", contain.CapMessage(capHit))
		case tctx.Err() != nil:
			res.TimedOut, res.Exit = true, -1
			fmt.Fprintf(f, "\n[killed: the checks' time limit of %s ran out]\n", timeout)
		case errors.As(err, &ee):
			res.Exit = ee.ExitCode()
			if res.Exit == 127 {
				res.Missing = missingProgram(c)
			}
			fmt.Fprintf(f, "\n[exit %d]\n", res.Exit)
		default:
			res.Exit = -1
			res.Tail = strings.TrimSpace(res.Tail + "\n" + err.Error())
			fmt.Fprintf(f, "\n[%v]\n", err)
		}
		return res, nil
	}
	res.Passed = true
	return res, nil
}

// errNotStarted wraps an error that kept a check from starting.
var errNotStarted = errors.New("the check did not start")

// runContained starts cmd, in a user namespace capped at limit unless limit
// is 0, calls started with its process group, and waits for it. Then it
// kills the group and sweeps the namespace, so nothing the command started
// outlives it. It returns the cap the command reached, which ends it at
// once, or 0. That cap can be below limit when this process's own hard
// limit is too low for it.
func runContained(cmd *exec.Cmd, limit int, started func(pg int)) (capHit int, err error) {
	var box *contain.Box
	if limit > 0 {
		if box, err = contain.Wrap(cmd, limit); err != nil {
			return 0, fmt.Errorf("%w: %w", errNotStarted, err)
		}
	}
	if err := cmd.Start(); err != nil {
		if box != nil {
			box.Close()
		}
		return 0, fmt.Errorf("%w: %w", errNotStarted, err)
	}
	pg := cmd.Process.Pid
	started(pg)
	if box == nil {
		err = cmd.Wait()
		syscall.Kill(-pg, syscall.SIGKILL)
		return 0, err
	}
	if err := box.Release(); err != nil {
		cmd.Wait()
		return 0, fmt.Errorf("%w: %w", errNotStarted, err)
	}
	hit, err := box.Wait(func() { syscall.Kill(-pg, syscall.SIGKILL) })
	syscall.Kill(-pg, syscall.SIGKILL)
	if hit {
		capHit = box.Cap
	}
	return capHit, err
}

// missingProgram is the program c starts with if it is a bare name the shell
// cannot find, else "". A path is the repo's, so a missing one may be the worker's
// doing, and anything the shell must expand first is left alone.
func missingProgram(c string) string {
	for _, w := range strings.Fields(c) {
		if strings.ContainsAny(w, "$`'\"\\(){};|&<>*?[]~") {
			return ""
		}
		if strings.Contains(w, "=") { // FOO=1 before the program
			continue
		}
		if strings.Contains(w, "/") {
			return ""
		}
		// command -v knows the shell's builtins as well as PATH.
		probe := exec.Command("/bin/sh", "-c", `command -v "$1"`, "sh", w)
		probe.Env = env()
		if probe.Run() != nil {
			return w
		}
		return ""
	}
	return ""
}

// fileTail is the end of what f holds past off, as tailBuffer.lines gives it.
func fileTail(f *os.File, off int64) string {
	end, err := f.Seek(0, io.SeekCurrent)
	if err != nil || end <= off {
		return ""
	}
	from := max(off, end-2*tailBytes)
	b := make([]byte, end-from)
	n, _ := f.ReadAt(b, from)
	t := &tailBuffer{max: tailBytes}
	t.Write(b[:n])
	return t.lines(tailLines)
}

// RunLaneChecks runs cmds as RunChecks does in worktree w at commit head,
// with note at the top of the log,
// then puts w back at head with nothing uncommitted: what the checks wrote
// (build output, caches the repo does not ignore) must not block or reach the
// delivery. The worker has exited, so nothing else writes there.
func RunLaneChecks(ctx context.Context, w Worktree, head string, cmds []string, note, logPath string, timeout time.Duration,
	gs goenv.Settings) (CheckResult, error) {
	// Checks cut off by a supervisor that died may have left w off head.
	if _, err := ResetTo(w, head); err != nil {
		return CheckResult{Log: logPath}, err
	}
	res, err := runChecks(ctx, w.Dir, cmds, note, logPath, timeout, gs)
	left, rerr := ResetTo(w, head)
	if left != "" {
		if f, ferr := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0); ferr == nil {
			fmt.Fprintf(f, "\n[the checks left %s; the kernel reset the worktree to %s]\n", left, head)
			f.Close()
		}
	}
	return res, errors.Join(err, rerr)
}

// ResetTo puts w at head with nothing uncommitted, and says what it undid.
func ResetTo(w Worktree, head string) (string, error) {
	left, derr := Dirty(w)
	cur, herr := Head(w)
	if derr != nil || herr != nil || (left == "" && cur == head) {
		return "", errors.Join(derr, herr)
	}
	if err := fetchLFS(context.Background(), w.Repo, head); err != nil {
		return "", err
	}
	if _, err := w.git("reset", "--hard", head); err != nil {
		return "", err
	}
	if _, err := w.git("clean", "-ffd"); err != nil {
		return "", err
	}
	what := "these changes:\n" + left
	if cur != head {
		what = "HEAD at " + cur
		if left != "" {
			what += " and these changes:\n" + left
		}
	}
	return what, nil
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*t.max {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

// lines returns at most n trailing lines of at most max bytes in all.
func (t *tailBuffer) lines(n int) string {
	b := t.buf
	if cut := len(b) - t.max; cut > 0 {
		partial := b[cut-1] != '\n'
		b = b[cut:]
		if i := bytes.IndexByte(b, '\n'); partial && i >= 0 {
			b = b[i+1:]
		}
	}
	ls := strings.Split(strings.TrimRight(strings.ToValidUTF8(string(b), ""), " \t\r\n"), "\n")
	return strings.Join(ls[max(0, len(ls)-n):], "\n")
}
