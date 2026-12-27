package captain

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Step statuses of an ensure run.
const (
	StepOK    = "ok"
	StepFixed = "fixed"
	StepYou   = "needs you"
)

// Step is one thing ensure checked, and what it did about it.
type Step struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	// Fix is the command or change only the user can make, for "needs you".
	Fix string `json:"fix,omitempty"`
}

// Ensurer takes a machine with the plugin installed to one that runs lanes.
// It fixes only what is the kernel's own: its build, its supervisor and its
// dashboard. It never installs packages, changes logins or edits shell
// profiles.
type Ensurer struct {
	Setup *Setup
	// Build brings the plugin's ak build up to date with its source; nil
	// skips the step.
	Build func() Step
	// Start starts a supervisor if none is running, as Starter.Ensure does.
	Start   func() (int, error)
	LogPath string
	// NoStart is the captain server's -no-autostart: the user starts the
	// supervisor, so ensure never does.
	NoStart bool
	// Current is the ak a supervisor started now would run; a running one
	// on another build is out of date. nil skips that comparison.
	Current func() string
	// Dash makes sure the dashboard serves, as DashStarter.Ensure does; nil
	// skips the step.
	Dash func() Step
}

// Run runs each step in order: the setup checks, the build, the supervisor
// and, unless noDash, the dashboard. The dashboard step runs whatever the
// supervisor step said, since the dashboard works with no supervisor.
// Running it again on a machine it fixed changes nothing.
func (e *Ensurer) Run(noDash bool) []Step {
	var steps []Step
	// block is a step that needs the user first, so no supervisor starts:
	// its workers would fail, or it would run another build than the
	// plugin's. A warning, or a pr-only failure (gh), leaves lanes working.
	block := false
	var sv Check
	for _, c := range e.Setup.Run(false) {
		switch c.Name {
		case "ak":
			continue // the build step below says more
		case "supervisor":
			sv = c // the supervisor step below reports it
			continue
		}
		s := Step{Name: c.Name, Status: StepOK, Detail: c.Detail, Fix: c.Fix}
		switch {
		case c.Status == Fail || c.Status == Warn && c.Scope != ScopeInfo && !c.Optional:
			s.Status = StepYou
			block = block || c.Status == Fail && c.Scope != ScopePR
		case c.Status == Warn && c.Optional:
			// Needs nothing now, but keep what would fix it when convenient.
		default:
			s.Fix = ""
		}
		if s.Status == StepYou && s.Fix == "" {
			s.Fix = "see docs/setup.md"
		}
		steps = append(steps, s)
	}
	if e.Build != nil {
		b := e.Build()
		block = block || b.Status == StepYou
		steps = append(steps, b)
	}
	steps = append(steps, e.supervisor(block, sv))
	switch {
	case noDash:
		steps = append(steps, Step{Name: "dash", Status: StepOK, Detail: "skipped, as asked"})
	case e.Dash != nil:
		steps = append(steps, e.Dash())
	}
	return steps
}

func (e *Ensurer) supervisor(block bool, sv Check) Step {
	s := Step{Name: "supervisor"}
	if o := Leader(e.Setup.Home); o != nil {
		// The user restarts it: ensure only says how.
		restart := fmt.Sprintf("ask before stopping it, then `%s` (its workers keep running and the next supervisor adopts them) "+
			"and run ensure again to start a new one", KillCmd(o.PID, o.PIDStart))
		if e.NoStart {
			restart = fmt.Sprintf("ask before stopping it, then `%s` and start `ak supervise` again", KillCmd(o.PID, o.PIDStart))
		}
		switch {
		case sv.Stuck:
			// First: a stuck loop needs a stop and start whatever else holds,
			// and that also brings the current build and settings.
			s.Status, s.Detail, s.Fix = StepYou, sv.Detail, sv.Fix
			if len(sv.Reasons) > 0 {
				s.Detail += ": " + strings.Join(sv.Reasons, "; ")
			}
			if s.Fix == "" {
				s.Fix = stuckFix(e.Setup.Home, o.PID, o.PIDStart, e.NoStart)
			}
		case (sv.Status == Warn || sv.Status == Fail) && !sv.Optional:
			// check_setup's own out-of-date check, where it has one.
			s.Status, s.Detail, s.Fix = StepYou, sv.Detail, sv.Fix
			if len(sv.Reasons) > 0 {
				s.Detail += ": " + strings.Join(sv.Reasons, "; ")
			}
			if s.Fix == "" {
				s.Fix = restart
			}
		case sv.OutOfDate == nil && e.Current != nil && staleBin(o.PID, e.Current()):
			// Only when the fingerprint gives no verdict: one that does
			// decides, settings and all.
			s.Status, s.Detail = StepYou, fmt.Sprintf("running (pid %d), but out of date: it runs %s, and a new one would run %s",
				o.PID, exeOf(o.PID), e.Current())
			s.Fix = restart
		case sv.Optional:
			// Unknown whether it is out of date, which a restart only records.
			s.Status, s.Detail, s.Fix = StepOK, sv.Detail, sv.Fix
		default:
			s.Status, s.Detail = StepOK, fmt.Sprintf("running (pid %d)", o.PID)
		}
		return s
	}
	if e.NoStart {
		s.Status, s.Detail = StepYou, "not running, and not started, since this server runs with -no-autostart"
		s.Fix = "start it yourself: `ak supervise`"
		return s
	}
	if block {
		s.Status, s.Detail = StepYou, "not running, and not started until the items above are fixed"
		s.Fix = "fix the items above, then run it again"
		return s
	}
	pid, err := e.Start()
	switch {
	case err != nil:
		s.Status, s.Detail, s.Fix = StepYou, "not running, and starting one failed: "+err.Error(), "read "+e.LogPath+", then run it again"
	case pid == 0:
		// Another starter won the race.
		s.Status, s.Detail = StepOK, SupervisorLine(e.Setup.Home)
	default:
		s.Status, s.Detail = StepFixed, fmt.Sprintf("started (pid %d, log %s)", pid, e.LogPath)
	}
	return s
}

// exeOf is runningBin, which tests replace.
var exeOf = runningBin

// runningBin is the executable pid runs, where the system says (Linux's
// /proc), else "".
func runningBin(pid int) string {
	p, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return ""
	}
	return p
}

// staleBin reports whether pid runs another build than want. A build pruned
// since it started shows as deleted, so it counts as another. Unknown is not
// stale.
func staleBin(pid int, want string) bool {
	have := exeOf(pid)
	if have == "" || want == "" {
		return false
	}
	return resolve(have) != resolve(want)
}

// Ready reports whether every step is ok or fixed.
func Ready(steps []Step) bool {
	for _, s := range steps {
		if s.Status == StepYou {
			return false
		}
	}
	return true
}

// FormatSteps lists the steps and ends with a one-line summary.
func FormatSteps(steps []Step) string {
	var b strings.Builder
	var you []string
	for _, s := range steps {
		fmt.Fprintf(&b, "%-9s  %-20s %s\n", s.Status, s.Name, s.Detail)
		if s.Fix != "" {
			fmt.Fprintf(&b, "           %-20s fix: %s\n", "", s.Fix)
		}
		if s.Status == StepYou {
			you = append(you, s.Name)
		}
	}
	if len(you) == 0 {
		b.WriteString("agent-kernel is ready.\n")
	} else {
		fmt.Fprintf(&b, "%d item(s) need you: %s. Each fix above says what to run.\n", len(you), strings.Join(you, ", "))
	}
	return b.String()
}

// LauncherBuild runs the plugin launcher's build step (ak-mcp --ensure-build),
// so ensure builds ak just as the launcher does: same source lookup, stamp,
// symlink and build retention. It waits up to timeout. A build still running
// then keeps running, and the launcher's lock keeps a second one out, so the
// next ensure picks up its result.
func LauncherBuild(script string, env []string, timeout time.Duration) Step {
	s := Step{Name: "build"}
	cmd := exec.Command("bash", script, "--ensure-build")
	cmd.Env = env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		s.Status, s.Detail, s.Fix = StepYou, "can't run the plugin's launcher "+script+": "+err.Error(), "reinstall the agent-kernel plugin"
		return s
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(timeout):
		home := ""
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, "AK_HOME="); ok {
				home = v
			}
		}
		s.Status = StepYou
		s.Detail = fmt.Sprintf("the build is still running after %s (log: %s)", timeout, filepath.Join(home, "bin", "build.log"))
		s.Fix = "the first build downloads Go modules and can take a few minutes; wait for it, then run it again"
		return s
	}
	line := strings.TrimSpace(out.String())
	status, rest, ok := strings.Cut(line, "\t")
	detail, fix, _ := strings.Cut(rest, "\t")
	switch {
	case err == nil && ok && status == "needs":
		s.Status, s.Detail, s.Fix = StepYou, detail, fix
	case err == nil && ok && status == StepFixed:
		s.Status, s.Detail = StepFixed, detail
	case err == nil && ok && status == StepOK:
		s.Status, s.Detail = StepOK, detail
	default:
		// Anything else is a launcher ensure doesn't understand: fail closed.
		msg := strings.TrimSpace(errb.String())
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}
		s.Status = StepYou
		s.Detail = fmt.Sprintf("the plugin's launcher %s gave no build result it knows (exit: %v, output %q, stderr %q)", script, err, line, msg)
		s.Fix = "update or reinstall the agent-kernel plugin, or put a built ak on PATH"
	}
	return s
}
