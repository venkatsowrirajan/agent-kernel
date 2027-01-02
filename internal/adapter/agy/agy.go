// Package agy is the adapter for Google Antigravity's agy TUI. agy has no
// hooks wired up here, so liveness comes from its pinned status row
// (ScreenState).
//
// Operating facts (launch flags, status rows, trust dialog and store, exit,
// interrupt, resume limits) were originally verified on agy 1.2.0 and 1.2.1
// and re-verified on agy 1.6.7 (which adds session-only --settings trust,
// --no-server, --model and --effort).
package agy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/term"
	"github.com/venkatsowrirajan/agent-kernel/internal/session"
)

// Name is how a lane picks this adapter.
const Name = "agy"

// VerifiedVersions are the agy versions the operating facts were verified on.
// Others need AK_ALLOW_UNVERIFIED=1.
var VerifiedVersions = []string{"1.2.0", "1.2.1", "1.6.7"}

// DefaultPassEnv names the variables workers get from the supervisor. A
// signed-in agy needs no exported key, and no login variable was verified, so
// only proxy settings and the writing-rules path pass by default; AK_PASS_ENV adds more.
var DefaultPassEnv = []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	"WRITE_LIKE_ME_RULES"}

var (
	_ adapter.Adapter             = (*Adapter)(nil)
	_ adapter.ScreenLiveness      = (*Adapter)(nil)
	_ adapter.LoginChecker        = (*Adapter)(nil)
	_ adapter.ContextLoginChecker = (*Adapter)(nil)
	_ adapter.Patcher             = (*Adapter)(nil)
)

type Adapter struct {
	Backend session.Backend // new runs start here
	// Others host runs an earlier supervisor started on another backend.
	Others []session.Backend
	Bin    string // defaults to "agy"
	// Pass names the variables workers get from the supervisor's
	// environment; nil means DefaultPassEnv.
	Pass []string
	// EnvTimeout bounds how long a launch waits for the session to read its
	// environment; zero means 20 seconds.
	EnvTimeout time.Duration
	// TrustWait bounds how long a launch watches for the trust dialog before
	// handing the run to the kernel's liveness checks; zero means 15 seconds.
	TrustWait time.Duration
}

func (a *Adapter) term() term.Host { return term.Host{Backend: a.Backend, Others: a.Others} }

func (a *Adapter) Name() string { return Name }

// Caps: no hooks wired up here, and resume is not enabled yet, so every
// relaunch starts fresh from the brief. agy accepts --model and --effort. It
// loads no plugin, so the kernel serves the run's skills pack through its
// skill tool.
func (a *Adapter) Caps() adapter.Caps {
	return adapter.Caps{HookLiveness: false, CanResume: false, CanInterrupt: true, NeedsTrustPrep: true,
		PickModel: true, PickReasoningEffort: true,
		LoadSkills: true, SkillTool: "skill", ServeSkills: true}
}

func (a *Adapter) bin() string {
	if a.Bin != "" {
		return a.Bin
	}
	return "agy"
}

var checkTimeout = 15 * time.Second

func (a *Adapter) Version() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	out, err := term.Bounded(ctx, a.bin(), "--version").Output()
	if err != nil && !(errors.Is(err, exec.ErrWaitDelay) && ParseVersion(out) != "") {
		return "", fmt.Errorf("%s --version: %w", a.bin(), err)
	}
	v := ParseVersion(out)
	if v == "" {
		return "", fmt.Errorf("%s --version printed nothing", a.bin())
	}
	return v, nil
}

// ParseVersion reads "1.2.0", the first word of the last line printed.
func ParseVersion(out []byte) string {
	var last string
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			last = f[0]
		}
	}
	return last
}

func (a *Adapter) Verified(v string) bool {
	for _, ok := range VerifiedVersions {
		if v == ok {
			return true
		}
	}
	return false
}

// NewerPatch reports the newest verified version when v is a newer patch of
// it, which runs with a warning.
func (a *Adapter) NewerPatch(v string) (string, bool) { return adapter.NewerPatch(v, VerifiedVersions) }

// CheckLogin asks `agy login --status` whether a worker started from this
// supervisor's environment would be signed in.
func (a *Adapter) CheckLogin() adapter.Login { return a.CheckLoginContext(context.Background()) }

// CheckLoginContext is CheckLogin, stopped when ctx ends.
func (a *Adapter) CheckLoginContext(ctx context.Context) adapter.Login {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	cmd := term.Bounded(ctx, a.bin(), "login", "--status")
	cmd.Env = a.authEnv()
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return adapter.Login{State: adapter.LoginUnknown, Detail: fmt.Sprintf("agy login --status: no answer within %s", checkTimeout)}
		}
		return adapter.Login{State: adapter.LoginUnknown, Detail: "agy login --status stopped: " + ctx.Err().Error()}
	}
	return parseLoginStatus(out, err)
}

// parseLoginStatus maps `agy login --status` (exit 0 when signed in, 1
// otherwise) to a Login without copying raw output into Detail, since agy
// prints the account email address when signed in. Exit codes 1 and 2 are both
// checked for unsupported-flag output (Go's flag package exits 2).
func parseLoginStatus(out []byte, err error) adapter.Login {
	if err == nil {
		return adapter.Login{State: adapter.LoginOK, Detail: "agy reports a signed-in account"}
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && (exitErr.ExitCode() == 1 || exitErr.ExitCode() == 2) {
		s := string(out)
		if strings.Contains(s, "unknown flag") ||
			strings.Contains(s, "unknown command") ||
			strings.Contains(s, "flag provided but not defined") ||
			strings.Contains(s, "Usage:") {
			return adapter.Login{State: adapter.LoginUnknown, Detail: "agy login --status is not supported by this version"}
		}
		if exitErr.ExitCode() == 1 {
			return adapter.Login{State: adapter.LoginMissing, Detail: "agy reports no login; run `agy login`"}
		}
	}
	return adapter.Login{State: adapter.LoginUnknown, Detail: fmt.Sprintf("agy login --status: %v", err)}
}

// authEnv is what a worker would see: the supervisor's environment minus
// variables the launch script drops, plus the login set.
func (a *Adapter) authEnv() []string {
	pats := a.patterns()
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !term.Matches(k, pats) && !term.Dropped(k) {
			env = append(env, kv)
		}
	}
	return append(env, a.loginEnv()...)
}

// The status row agy pins to the foot of the pane. "Generating..." is not a
// signal: it is free-floating output a worker could print itself.
const (
	busyRow = "esc to cancel"
	idleRow = "? for shortcuts"
	// TrustPrompt is the dialog agy shows in a folder it has not trusted.
	TrustPrompt = "Do you trust the contents of this project?"
)

// ScreenState reads the last non-blank line of a captured screen, where agy
// pins its status row. Anything else is unknown: a long turn can scroll the
// row out of a short capture, and a dialog shows neither.
func (a *Adapter) ScreenState(screen string) string {
	lines := strings.Split(strings.TrimRight(screen, " \t\n"), "\n")
	last := lines[len(lines)-1]
	switch {
	case strings.Contains(last, busyRow):
		return adapter.HookBusy
	case strings.Contains(last, idleRow):
		return adapter.HookIdle
	}
	return ""
}

// ScreenContent drops the status row and spinner lines, which animate while
// a hung turn does nothing.
func (a *Adapter) ScreenContent(screen string) string {
	lines := strings.Split(strings.TrimRight(screen, " \t\n"), "\n")
	var keep []string
	for _, line := range lines[:len(lines)-1] {
		if r, _ := utf8.DecodeRuneInString(strings.TrimLeft(line, " ")); r >= 0x2800 && r <= 0x28ff {
			continue // a braille spinner frame, such as "⣯  Generating..."
		}
		keep = append(keep, line)
	}
	return strings.Join(keep, "\n")
}

// supportsNoServer reports whether agy version v supports --no-server, which
// was added in agy 1.6.0. Unknown or unparseable versions return false.
func supportsNoServer(v string) bool {
	parts := strings.FieldsFunc(v, func(r rune) bool { return r == '.' || r == '-' })
	if len(parts) < 3 || strings.Count(v, ".") != 2 {
		return false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || major < 0 || minor < 0 {
		return false
	}
	return major > 1 || (major == 1 && minor >= 6)
}

func (a *Adapter) launchScript(s adapter.LaunchSpec, noServer bool, settingsJSON string) string {
	run := func(name string) string { return term.Shq(filepath.Join(s.RunDir, name)) }
	var flags []string
	if noServer {
		flags = append(flags, "--no-server")
		if s.Model != "" {
			flags = append(flags, "--model", term.Shq(s.Model))
		}
		if s.ReasoningEffort != "" {
			flags = append(flags, "--effort", term.Shq(s.ReasoningEffort))
		}
	}
	if settingsJSON != "" {
		flags = append(flags, "--settings", term.Shq(settingsJSON))
	}
	extraFlags := ""
	if len(flags) > 0 {
		extraFlags = strings.Join(flags, " ") + " "
	}
	return fmt.Sprintf(`#!/usr/bin/env bash
# Generated by agent-kernel for lane %s, run %d.
%s
# Login variables come only from the supervisor, which writes them into the
# pipe at launch; their values are never on disk.
%s
%s
# The worker reports through "$AK_BIN" worker, which reads these.
export AK_HOME=%s AK_LANE=%s AK_TOKEN=%s AK_BIN=%s AK_RUN_DIR=%s
%scd %s || exit 1
exec %s %s--prompt-interactive "$(cat %s)" --dangerously-skip-permissions
`, s.LaneID, s.Incarnation, term.DropLine(),
		term.UnsetScript(a.patterns()), term.EnvLine(s.RunDir), term.Shq(s.AKHome), term.Shq(s.LaneID), term.Shq(s.Token),
		term.Shq(s.AKBin), term.Shq(s.RunDir), term.ScratchLine(s.Scratch)+term.PathLine(s.GHShim)+s.Go.Script(), term.Shq(s.Worktree), term.Shq(a.bin()), extraFlags, run("prompt.md"))
}

// Prepare writes the run's files and prepares trust for the worktree. On agy
// 1.6.0+, trust is passed via session-only --settings so settings.json is left
// untouched; older versions call Trust and refuse explicit model or effort
// settings (as does a failed version probe). A refusal here fails the launch
// before any process starts.
func (a *Adapter) Prepare(s adapter.LaunchSpec) error {
	if err := os.MkdirAll(s.RunDir, 0o700); err != nil {
		return err
	}
	v, verr := a.Version()
	v16 := supportsNoServer(v)
	if !v16 && (s.Model != "" || s.ReasoningEffort != "") {
		if verr != nil {
			return fmt.Errorf("agy: --model and --effort require agy 1.6.0+, but version probe failed: %w; clear model/effort or fix %s --version", verr, a.bin())
		}
		return fmt.Errorf("agy: --model and --effort require agy 1.6.0+ (detected %q); clear model/effort or upgrade agy", v)
	}
	var settingsJSON string
	if v16 {
		var err error
		settingsJSON, err = sessionTrustSettings(s.Worktree)
		if err != nil {
			return err
		}
	}
	files := term.PromptFiles(s.RunDir, s.Prompt)
	files["launch.sh"] = []byte(a.launchScript(s, v16, settingsJSON))
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(s.RunDir, name), data, 0o600); err != nil {
			return err
		}
	}
	if v16 {
		return nil
	}
	p, err := a.Profile(os.Environ())
	if err != nil {
		return err
	}
	return Trust(p.TrustStore, s.Worktree)
}

// Launch starts the session, hands it the login environment through a FIFO,
// then watches the screen until agy shows its status row, answering the
// trust dialog with one Enter if it renders despite Trust. A run that shows
// neither in TrustWait is still returned: the kernel's launch grace ends it
// with its screen saved.
func (a *Adapter) Launch(s adapter.LaunchSpec) (adapter.Handle, error) {
	h, err := term.Start(a.Backend, s.SessionName, s.Worktree, s.RunDir, term.Contain(s), filepath.Join(s.RunDir, "launch.sh"),
		a.loginEnv(), a.EnvTimeout)
	if err != nil {
		return adapter.Handle{}, err
	}
	h.Token = s.Token
	if h.PIDStart == "" {
		a.Backend.Kill(s.SessionName)
		return adapter.Handle{}, fmt.Errorf("agy exited immediately (pid %d)", h.PID)
	}
	wait := a.TrustWait
	if wait == 0 {
		wait = 15 * time.Second
	}
	answered := false
	for deadline := time.Now().Add(wait); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		screen := a.Capture(h)
		if a.ScreenState(screen) != "" {
			break
		}
		if !answered && strings.Contains(screen, TrustPrompt) {
			// "Yes, I trust this folder" is preselected. A failed send is
			// left to launch grace, like a dialog that never clears.
			a.term().Keys(h, "Enter")
			answered = true
		}
	}
	return h, nil
}

func (a *Adapter) Send(h adapter.Handle, text string) error { return a.term().Send(h, text) }

// Interrupt sends one Escape, which cancels the turn and leaves an idle
// composer with nothing to clear.
func (a *Adapter) Interrupt(h adapter.Handle) error { return a.term().Keys(h, "Escape") }

// Exit ends the session; see term.Host.Exit. It kills rather than typing
// /quit, so a worker mid-turn or at a dialog still ends.
func (a *Adapter) Exit(h adapter.Handle, timeout time.Duration) error {
	return a.term().Exit(h, timeout, "agy")
}

func (a *Adapter) Capture(h adapter.Handle) string { return a.term().Capture(h, 80) }

func (a *Adapter) Sessions() ([]string, error) { return a.Backend.List() }

// PassPatterns is DefaultPassEnv plus the names in extra (comma or space
// separated, as in AK_PASS_ENV). It returns the entries it ignored.
func PassPatterns(extra string) (patterns, bad []string) { return term.Patterns(DefaultPassEnv, extra) }

func (a *Adapter) patterns() []string {
	if a.Pass != nil {
		return a.Pass
	}
	return DefaultPassEnv
}

func (a *Adapter) loginEnv() []string { return term.PassEnv(os.Environ(), a.patterns()) }

// LoginEnvNames lists the variables workers get, without values.
func (a *Adapter) LoginEnvNames() []string { return term.Names(a.loginEnv()) }
