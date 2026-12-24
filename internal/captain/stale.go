package captain

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// supervisorCheck reports the running supervisor (pid, started at
// pidStart) at now in one check, with its two ways to need a restart: stuck,
// when its heartbeat is past its limit, and out of date, when its build or
// settings differ from what a new one would get. Stuck decides the fix: a
// stuck loop may not act on `ak supervise -restart`, and the stop and start
// it needs also brings the current build and settings.
func (s *Setup) supervisorCheck(pid int, pidStart string, now int64) Check {
	hb := heartbeatCheck(s.Home, pid, now)
	c := s.outOfDateCheck(pid, pidStart)
	c.Detail = hb.Detail + strings.TrimPrefix(c.Detail, fmt.Sprintf("running (pid %d)", pid))
	if hb.Stuck {
		c.Status, c.Stuck, c.Optional = Warn, true, false
		c.Fix = stuckFix(s.Home, pid, pidStart, s.NoAutostart)
	}
	return c
}

// stuckFix is the fix for a stuck supervisor: a stop and start, which also
// brings the current build and settings. -restart would ask the stuck loop.
func stuckFix(home string, pid int, pidStart string, noStart bool) string {
	return "read " + filepath.Join(home, "supervise.log") + " first for what it is doing, then " +
		stopFix(pid, pidStart, noStart) + ". The new supervisor also picks up the current build and settings"
}

// outOfDateCheck reports the running supervisor (pid, started at
// pidStart), and whether it is out of date: whether its build or the
// settings it fingerprints differ from what one started now from here
// would get. A supervisor keeps both for its whole life, so only a restart
// picks up a change.
func (s *Setup) outOfDateCheck(pid int, pidStart string) Check {
	c := Check{Name: "supervisor", Status: Pass, Detail: fmt.Sprintf("running (pid %d)", pid), Scope: ScopeInfo}
	if s.Current == nil {
		return c
	}
	cur := s.Current()
	// `ak supervise -restart` always moves onto the plugin's newest build,
	// so it is the fix only when that is the build a new one would run.
	managed := cur.Managed
	stop := stopFix(pid, pidStart, s.NoAutostart)
	rec, err := supervisor.ReadFingerprint(s.Home)
	if err != nil || rec.PID != pid || rec.PIDStart != pidStart {
		// From an ak older than the fingerprint: unknown, not stale, and
		// nothing to do now.
		c.Status, c.Optional = Warn, true
		c.Detail += ". It recorded no fingerprint of its build and settings, so whether it is out of date can't be told"
		if managed {
			c.Fix = "nothing needed now. To record one, run `ak supervise -restart` when convenient. " +
				"If it says this supervisor is too old to restart in place, " + stop
		} else {
			c.Fix = "nothing needed now. To record one, stop and start it when convenient: " + stop
		}
		return c
	}
	exe := exeOf(pid)
	reasons, known := Drift(rec, cur, exe)
	stale := len(reasons) > 0
	switch {
	case !stale && !known:
		// An unstamped build at the same path, on a system that doesn't
		// say whether the binary was replaced: Stale stays unknown, so
		// ensure compares the running binary itself where it can.
		c.Detail += ", with the same " + settingNames() + " as a new supervisor would get (or the flags it was " +
			"started with). Its build carries no version stamp, so whether it was replaced at " + rec.Bin + " can't be told"
		return c
	case !stale:
		c.OutOfDate = &stale
		c.Detail += ", on the build a new supervisor would run, with the same " + settingNames() +
			" (or the flags it was started with)"
		return c
	}
	c.OutOfDate = &stale
	c.Status, c.Reasons = Warn, reasons
	c.Detail += ", but it is out of date: it keeps the build and settings it started with, which differ from what a new one would get"
	br, _ := buildDrift(rec, cur, exe)
	build := br != ""
	c.Fix = restartFix(stop, build, len(reasons) > 1 || !build, managed)
	return c
}

// restartFix says how to restart the supervisor with pid, started at
// pidStart, for drift in its build, its settings or both. `ak supervise
// -restart` moves it onto the plugin's newest build in place but keeps its
// environment and flags, so it fixes build drift only, and only when that
// newest build is the one a new supervisor would run (managed). Anything
// else needs a full stop and a start. The stop command checks the start
// time first, so it never signals a later process that reused the pid.
func restartFix(stop string, build, settings, managed bool) string {
	switch {
	case !settings && managed:
		return "run `ak supervise -restart`: it moves the supervisor onto the newest ak build in place, keeping its pid, " +
			"workers, environment and flags. If it says this supervisor is too old to restart in place, " + stop
	case !settings:
		return "stop and start it, since `ak supervise -restart` would move it onto the plugin's build in $AK_HOME/bin, " +
			"not this one: " + stop
	}
	r := "changed settings need a full stop and start, since `ak supervise -restart` keeps the old environment and flags " +
		"and so fixes only the build: " + stop
	if build {
		r += ". The new supervisor also picks up the newer build"
	}
	return r
}

// stopFix says how to stop the supervisor with pid, started at pidStart,
// and have a new one start. With noStart (-no-autostart) nothing starts
// one for the user. Otherwise ensure does, on the build a new supervisor
// would run: the server's own autostart runs the server's build, which a
// rebuild during the session leaves behind.
func stopFix(pid int, pidStart string, noStart bool) string {
	r := "ask the user, then stop it with `" + KillCmd(pid, pidStart) + "`, which signals the pid only while it is " +
		"still this supervisor. Its workers keep running, and the next supervisor adopts them. "
	if noStart {
		return r + "This server starts no supervisor (-no-autostart), so start `ak supervise` again yourself, " +
			"from a shell with the new settings"
	}
	return r + "Then run ensure_setup (`ak ensure` from a shell), which starts a new one on the build a new supervisor " +
		"would run, with its caller's environment. If the change is in your shell's environment, restart the assistant " +
		"from that shell first. A supervisor you started yourself in a terminal: start `ak supervise` again there " +
		"with the new settings"
}

// settingNames lists the fingerprinted settings by their variables.
func settingNames() string {
	var ns []string
	for _, st := range supervisor.FingerprintSettings {
		ns = append(ns, st.Name)
	}
	return strings.Join(ns[:len(ns)-1], ", ") + " and " + ns[len(ns)-1]
}

// KillCmd is a shell command that sends pid SIGTERM only while its start
// time is still pidStart, read the way proc.StartTime reads it.
func KillCmd(pid int, pidStart string) string {
	if _, err := strconv.ParseUint(pidStart, 10, 64); err == nil {
		// Linux: field 22 of /proc/<pid>/stat, in clock ticks since boot.
		return fmt.Sprintf(`[ "$(awk '{print $22}' /proc/%[1]d/stat 2>/dev/null)" = %[2]s ] && kill %[1]d`, pid, pidStart)
	}
	return fmt.Sprintf(`[ "$(ps -o lstart= -p %[1]d | sed 's/^ *//;s/ *$//')" = %[2]q ] && kill %[1]d`, pid, pidStart)
}

// Drift lists how the running supervisor's fingerprint rec differs from
// cur, what one started now would record. exe is the binary the supervisor
// runs, where the system says. A setting the supervisor took from a flag is
// left out, since a restart by the same command passes it again. It names
// variables, paths and model names, never a hashed setting's value.
// buildKnown is false when whether the build differs can't be told.
func Drift(rec, cur supervisor.Fingerprint, exe string) (reasons []string, buildKnown bool) {
	r, buildKnown := buildDrift(rec, cur, exe)
	if r != "" {
		reasons = append(reasons, r)
	}
	for _, s := range supervisor.FingerprintSettings {
		was, now := rec.Env[s.Name], cur.Env[s.Name]
		if was == now || slices.Contains(rec.Flags, s.Name) {
			continue
		}
		if !s.Hashed {
			reasons = append(reasons, envDiff(s.Name, was, now))
			continue
		}
		var r string
		switch {
		case was == "":
			r = "supervisor started with " + s.Name + " unset, a new supervisor would get it set"
		case now == "":
			r = "supervisor started with " + s.Name + " set, a new supervisor would get it unset"
		default:
			r = "supervisor started with another " + s.Name + " than a new supervisor would get"
		}
		if s.Name == "GH_CONFIG_DIR" {
			r += ", so it may push as another GitHub account"
		}
		reasons = append(reasons, r)
	}
	return reasons, buildKnown
}

// buildDrift says how rec's build differs from cur's, "" when it doesn't.
// known is false when that can't be told: an unstamped build (go install
// @version, -buildvcs=false, a tarball) at the same path, where exe, the
// binary the supervisor runs, doesn't say whether the file was replaced.
// With exe known, the file was replaced when exe is deleted or elsewhere.
func buildDrift(rec, cur supervisor.Fingerprint, exe string) (reason string, known bool) {
	differ := fmt.Sprintf("supervisor runs build %s, current build is %s", buildName(rec), buildName(cur))
	// One commit built twice is the same build. A launcher stamp only says
	// which source the newest build came from, so on another path it
	// doesn't vouch for the binary.
	vcs := rec.Build != "" && !strings.HasPrefix(rec.Build, "ak-mcp stamp ")
	switch {
	case rec.Bin != cur.Bin:
		if vcs && rec.Build == cur.Build {
			return "", true
		}
		return differ, true
	case rec.Build != "" && cur.Build != "":
		if rec.Build != cur.Build {
			return differ, true
		}
		return "", true
	case exe == "":
		return "", false
	case strings.HasSuffix(exe, " (deleted)"):
		// Linux marks a running binary whose file was replaced or removed.
		return "supervisor runs a build of " + rec.Bin + " that has since been replaced there", true
	case exe != rec.Bin:
		// Both paths are resolved, so the binary it runs was moved aside
		// (mv), and the file now at rec.Bin is another one.
		return "supervisor runs a build of " + rec.Bin + " that has since been moved to " + exe +
			" and replaced there", true
	}
	return "", true
}

func buildName(f supervisor.Fingerprint) string {
	if f.Build == "" {
		return f.Bin
	}
	return f.Build + " (" + f.Bin + ")"
}

// envDiff says that the supervisor started with name set to was and this
// environment has it set to now, "" meaning unset.
func envDiff(name, was, now string) string {
	r := "supervisor started with " + name
	if was == "" {
		r += " unset"
	} else {
		r += "=" + was
	}
	if now == "" {
		return r + ", a new supervisor would get it unset"
	}
	return r + ", a new supervisor would get " + name + "=" + now
}
