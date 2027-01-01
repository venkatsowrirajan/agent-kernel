// Package muse is the adapter for Meta's Muse Code CLI, muse. Muse has no
// hooks, so liveness comes from the run brackets in its session log
// (LogState). The worker reports through "$AK_BIN" worker, as agy's does.
//
// Operating facts (launch flags, resume, interrupt, the session log, the
// device-code sign-in screen, credentials and the foreign-context kill
// switch) are from firstmate's verification of Muse Code 0.1.0-R708.1 on
// macOS arm64, recorded in the firstmate repo's docs/verification/muse.md and
// .agents/skills/harness-adapters/references/harness/muse.md. This adapter
// has not yet run against a live muse.
package muse

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/term"
	"github.com/venkatsowrirajan/agent-kernel/internal/session"
)

// Name is how a lane picks this adapter.
const Name = "muse"

// VerifiedVersions are the muse versions the operating facts were verified
// on. Muse updates itself every hour, so a newer 0.1 patch runs with a
// warning (NewerPatch); anything else needs AK_ALLOW_UNVERIFIED=1.
var VerifiedVersions = []string{"0.1.0"}

// DefaultPassEnv names the variables workers get from the supervisor.
// META_API_KEY is muse's login when no auth.json is stored. Proxies and the
// writing-rules path pass too; AK_PASS_ENV adds more.
var DefaultPassEnv = []string{"META_API_KEY", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy",
	"no_proxy", "WRITE_LIKE_ME_RULES"}

var (
	_ adapter.Adapter      = (*Adapter)(nil)
	_ adapter.LogLiveness  = (*Adapter)(nil)
	_ adapter.LoginChecker = (*Adapter)(nil)
	_ adapter.LoginScreen  = (*Adapter)(nil)
	_ adapter.Patcher      = (*Adapter)(nil)
)

type Adapter struct {
	Backend session.Backend // new runs start here
	// Others host runs an earlier supervisor started on another backend.
	Others []session.Backend
	Bin    string // defaults to "muse"
	// Pass names the variables workers get from the supervisor's
	// environment; nil means DefaultPassEnv.
	Pass []string
	// EnvTimeout bounds how long a launch waits for the session to read its
	// environment; zero means 20 seconds.
	EnvTimeout time.Duration
	// ReadyWait bounds how long a resumed launch waits for muse's composer
	// before it types the brief; zero means 15 seconds.
	ReadyWait time.Duration

	logs logCache
}

func (a *Adapter) term() term.Host { return term.Host{Backend: a.Backend, Others: a.Others} }

func (a *Adapter) Name() string { return Name }

// Caps: no hooks, so liveness comes from the session log. muse resume
// continues a session, and --model and --reasoning-effort pick the model and
// effort. --yolo trusts the workspace, so there's no trust to record.
func (a *Adapter) Caps() adapter.Caps {
	return adapter.Caps{CanResume: true, CanInterrupt: true, PickModel: true, PickReasoningEffort: true}
}

// Binary is the muse the adapter launches.
func (a *Adapter) Binary() string { return a.bin() }

func (a *Adapter) bin() string {
	if a.Bin != "" {
		return a.Bin
	}
	return "muse"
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
		return "", fmt.Errorf("%s --version printed no version", a.bin())
	}
	return v, nil
}

var semver = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// ParseVersion reads "Muse Code 0.1.0 (0.1.0-R708.1)": the first word that
// is a plain major.minor.patch.
func ParseVersion(out []byte) string {
	for _, f := range strings.Fields(string(out)) {
		if semver.MatchString(f) {
			return f
		}
	}
	return ""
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

// Effort maps a kernel effort level onto muse's --reasoning-effort, which
// names its top level ultra rather than max.
func Effort(e string) string {
	if e == "max" {
		return "ultra"
	}
	return e
}

func (a *Adapter) launchScript(s adapter.LaunchSpec, b binding) string {
	run := func(name string) string { return term.Shq(filepath.Join(s.RunDir, name)) }
	cmd := term.Shq(a.bin())
	if b.Resume != "" {
		cmd += " resume " + term.Shq(b.Resume)
	}
	cmd += " --yolo"
	if s.Model != "" {
		cmd += " --model " + term.Shq(s.Model)
	}
	if s.ReasoningEffort != "" {
		cmd += " --reasoning-effort " + term.Shq(Effort(s.ReasoningEffort))
	}
	if b.Resume == "" {
		// A resumed session gets its brief typed once muse is up (Launch).
		cmd += ` "$(cat ` + run("prompt.md") + `)"`
	}
	return fmt.Sprintf(`#!/usr/bin/env bash
# Generated by agent-kernel for lane %s, run %d.
%s
# Login variables come only from the supervisor, which writes them into the
# pipe at launch; their values are never on disk.
%s
%s
# muse keeps its login under XDG_CONFIG_HOME and its session log, which the
# kernel reads for liveness, under XDG_DATA_HOME: both as the supervisor sees
# them. The kill switch keeps the user's ~/.claude rules out of Meta-hosted
# inference.
export XDG_CONFIG_HOME=%s XDG_DATA_HOME=%s MUSE_EXPERIMENTAL_FOREIGN_PERSONAL_CONTEXT_KILL=on
# The worker reports through "$AK_BIN" worker, which reads these.
export AK_HOME=%s AK_LANE=%s AK_TOKEN=%s AK_BIN=%s AK_RUN_DIR=%s
%scd %s || exit 1
exec %s
`, s.LaneID, s.Incarnation, term.DropLine(),
		term.UnsetScript(a.patterns()), term.EnvLine(s.RunDir), term.Shq(b.Config), term.Shq(b.Data),
		term.Shq(s.AKHome), term.Shq(s.LaneID), term.Shq(s.Token), term.Shq(s.AKBin), term.Shq(s.RunDir),
		term.ScratchLine(s.Scratch)+term.PathLine(s.GHShim)+s.Go.Script(), term.Shq(s.Worktree), cmd)
}

// Prepare writes the run's files and the session-log binding LogState reads.
// A resumed run continues the muse session an earlier run of this kernel
// session was bound to, or starts fresh if none was.
func (a *Adapter) Prepare(s adapter.LaunchSpec) error {
	if err := os.MkdirAll(s.RunDir, 0o700); err != nil {
		return err
	}
	b, err := newBinding(s, os.Environ())
	if err != nil {
		return err
	}
	if err := writeBinding(s.RunDir, b); err != nil {
		return err
	}
	files := term.PromptFiles(s.RunDir, s.Prompt)
	files["launch.sh"] = []byte(a.launchScript(s, b))
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(s.RunDir, name), data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// composer is the prompt glyph of muse's input box.
const composer = "⟩"

// Launch starts the session and hands it the login environment through a
// FIFO. A resumed session took no prompt on its command line, so Launch waits
// for the composer and types a pointer to the brief. If the composer never
// shows, the kernel's launch grace ends the run with its screen saved.
func (a *Adapter) Launch(s adapter.LaunchSpec) (adapter.Handle, error) {
	h, err := term.Start(a.Backend, s.SessionName, s.Worktree, s.RunDir, term.Contain(s), filepath.Join(s.RunDir, "launch.sh"),
		a.loginEnv(), a.EnvTimeout)
	if err != nil {
		return adapter.Handle{}, err
	}
	h.Token = s.Token
	if h.PIDStart == "" {
		a.Backend.Kill(s.SessionName)
		return adapter.Handle{}, fmt.Errorf("muse exited immediately (pid %d)", h.PID)
	}
	b, err := readBinding(s.RunDir)
	if err != nil || b.Resume == "" {
		return h, nil
	}
	wait := a.ReadyWait
	if wait == 0 {
		wait = 15 * time.Second
	}
	for deadline := time.Now().Add(wait); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if strings.Contains(a.Capture(h), composer) {
			a.Send(h, fmt.Sprintf("agent-kernel relaunched this session. Your brief for this run is in %s. "+
				"Read all of it, then carry on as it says.", filepath.Join(s.RunDir, "prompt.md")))
			break
		}
	}
	return h, nil
}

func (a *Adapter) Send(h adapter.Handle, text string) error { return a.term().Send(h, text) }

// Interrupt sends one Escape, which ends the turn with a cancelled terminal
// in the session log. muse puts the interrupted prompt back in the composer,
// so Ctrl+U clears it before anything else is typed.
func (a *Adapter) Interrupt(h adapter.Handle) error {
	if err := a.term().Keys(h, "Escape"); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	return a.term().Keys(h, "C-u")
}

// Exit ends the session; see term.Host.Exit. It kills rather than typing
// /exit, so a worker mid-turn still ends.
func (a *Adapter) Exit(h adapter.Handle, timeout time.Duration) error {
	return a.term().Exit(h, timeout, "muse")
}

func (a *Adapter) Capture(h adapter.Handle) string { return a.term().Capture(h, 80) }

func (a *Adapter) Sessions() ([]string, error) { return a.Backend.List() }

// Profile is muse's config and data dirs under XDG_CONFIG_HOME and
// XDG_DATA_HOME, or their defaults under HOME.
func (a *Adapter) Profile(env []string) (adapter.Profile, error) {
	p := adapter.Profile{LoginVars: a.patterns()}
	config, data, err := xdgDirs(env)
	if err != nil {
		return p, err
	}
	p.ConfigPaths = []string{filepath.Join(config, "muse"), filepath.Join(data, "muse")}
	return p, nil
}

// xdgDirs are XDG_CONFIG_HOME and XDG_DATA_HOME in env, made absolute, or
// their defaults under HOME.
func xdgDirs(env []string) (config, data string, err error) {
	dir := func(name, def string) (string, error) {
		if v := adapter.Getenv(env, name); filepath.IsAbs(v) {
			return filepath.Clean(v), nil
		}
		home := adapter.Getenv(env, "HOME")
		if home == "" {
			return "", errors.New("HOME is not set")
		}
		return filepath.Join(home, def), nil
	}
	if config, err = dir("XDG_CONFIG_HOME", ".config"); err != nil {
		return "", "", err
	}
	data, err = dir("XDG_DATA_HOME", filepath.Join(".local", "share"))
	return config, data, err
}

// CheckLogin reports whether a worker started now would have a credential:
// META_API_KEY among the variables workers get, or a stored auth.json. It
// can't tell whether Meta accepts it.
func (a *Adapter) CheckLogin() adapter.Login {
	env := os.Environ()
	if adapter.Getenv(a.loginEnv(), "META_API_KEY") != "" {
		return adapter.Login{State: adapter.LoginOK, Detail: "META_API_KEY is set"}
	}
	config, _, err := xdgDirs(env)
	if err != nil {
		return adapter.Login{State: adapter.LoginUnknown, Detail: err.Error()}
	}
	auth := filepath.Join(config, "muse", "auth.json")
	if _, err := os.Stat(auth); err == nil {
		return adapter.Login{State: adapter.LoginOK, Detail: "stored login in " + auth}
	}
	return adapter.Login{State: adapter.LoginMissing, Detail: "no META_API_KEY for workers and no " + auth +
		"; run muse login, or muse auth set --api-key-stdin, or give the supervisor META_API_KEY"}
}

// LoginScreen recognizes muse waiting for a device-code sign-in, which it
// does forever when it has no credential.
func (a *Adapter) LoginScreen(screen string) (string, bool) {
	if strings.Contains(screen, "Sign in at this page") || strings.Contains(screen, "auth.meta.com/oauth/device") {
		return "worker not logged in: muse is waiting for a device-code sign-in; run muse login, or muse auth set " +
			"--api-key-stdin, or give the supervisor META_API_KEY", true
	}
	return "", false
}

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
