package captain

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

// openFingerprinted opens a supervisor in a fresh AK_HOME under the test's
// temp dir, recording fp (none when nil), and stops it on cleanup.
// It returns a func that stops it sooner.
func openFingerprinted(t *testing.T, home string, fp *supervisor.Fingerprint) (stop func()) {
	t.Helper()
	sv, err := supervisor.Open(supervisor.Config{Home: home, AKBin: "/bin/false", Adapter: &stub.Adapter{},
		Forge: &forge{prs: map[string]*devlane.PR{}}, Log: log.New(io.Discard, "", 0), Backend: "stub",
		ExitTimeout: 3 * time.Second, Fingerprint: fp})
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	stop = func() { once.Do(sv.Close) }
	t.Cleanup(stop)
	if fp != nil {
		// The supervisor runs the ak its fingerprint names, not this test.
		was := exeOf
		exeOf = func(int) string { return fp.Bin }
		t.Cleanup(func() { exeOf = was })
	}
	return stop
}

// newHome is an isolated kernel home from testenv.NewHome, made and
// resolved, so paths built in it compare with resolved ones.
func newHome(t *testing.T) string {
	t.Helper()
	h := testenv.NewHome(t)
	os.MkdirAll(h.Dir, 0o755)
	home, err := filepath.EvalSymlinks(h.Dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.CheckDB(t, supervisor.DBPath(home)) })
	return home
}

// pluginBin is the plugin's newest build in home, as a supervisor started
// with no AK_BIN would run it.
func pluginBin(home string) string {
	b, _ := filepath.EvalSymlinks(filepath.Join(home, "bin", "ak"))
	return b
}

// pluginFingerprint is what a supervisor started now with getenv's
// environment would get, running the plugin's newest build.
func pluginFingerprint(getenv func(string) string, home string) supervisor.Fingerprint {
	f := supervisor.EnvFingerprint(getenv, home, pluginBin(home))
	f.Managed = true
	return f
}

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// staleCheck runs the setup checks with cur as what a new supervisor
// would get, and returns the supervisor check.
func staleCheck(t *testing.T, home string, cur supervisor.Fingerprint) Check {
	t.Helper()
	s := &Setup{Home: home, Bin: os.Args[0], Harness: &harness{ver: "2.1.332", login: loggedIn}, Current: func() supervisor.Fingerprint { return cur }}
	c := status(s.Run(false), "supervisor")
	if c.Name == "" {
		t.Fatal("no supervisor check")
	}
	return c
}

func TestSupervisorStale(t *testing.T) {
	home := newHome(t)
	bindir := filepath.Join(home, "bin")
	os.MkdirAll(bindir, 0o755)
	for _, b := range []string{"ak.1", "ak.2"} {
		os.WriteFile(filepath.Join(bindir, b), []byte("#!/bin/sh\n"), 0o755)
	}
	point := func(target, stamp string) {
		os.Remove(filepath.Join(bindir, "ak"))
		if err := os.Symlink(target, filepath.Join(bindir, "ak")); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(bindir, "ak.stamp"), []byte(stamp+"\n"), 0o644)
	}
	point("ak.1", "/src abc 1 2")
	self := filepath.Join(bindir, "ak.1")
	env := map[string]string{"AK_CLAUDE": "/opt/claude-a", "AK_PASS_ENV": "MY_TOKEN", "MY_TOKEN": "s3cret-token",
		"GH_CONFIG_DIR": "/private/gh-account-x", "ANTHROPIC_API_KEY": "sk-s3cret",
		"AK_NOTIFY_CMD": "curl -d @- https://hooks.example/s3cret-hook", "AK_MODEL": "opus"}
	started := pluginFingerprint(envOf(env), home)
	if started.Bin != self || !strings.HasPrefix(started.Build, "ak-mcp stamp ") {
		t.Fatalf("fingerprint at start: %+v", started)
	}
	openFingerprinted(t, home, &started)

	b, err := os.ReadFile(supervisor.FingerprintPath(home))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"s3cret", "gh-account-x", "hooks.example"} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("fingerprint holds %q: %s", secret, b)
		}
	}

	// Fresh: what a new supervisor would get is what this one started with.
	now := func(mod func(m map[string]string)) supervisor.Fingerprint {
		m := map[string]string{}
		for k, v := range env {
			m[k] = v
		}
		if mod != nil {
			mod(m)
		}
		return pluginFingerprint(envOf(m), home)
	}
	c := staleCheck(t, home, now(nil))
	if c.Status != Pass || c.OutOfDate == nil || *c.OutOfDate || len(c.Reasons) != 0 || c.Fix != "" {
		t.Fatalf("fresh: %+v", c)
	}

	cases := []struct {
		name string
		mod  func(m map[string]string)
		want string
	}{
		{"allow unverified", func(m map[string]string) { m["AK_ALLOW_UNVERIFIED"] = "1" },
			"supervisor started with AK_ALLOW_UNVERIFIED unset, a new supervisor would get AK_ALLOW_UNVERIFIED=1"},
		{"harness path", func(m map[string]string) { m["AK_CLAUDE"] = "/opt/claude-b" },
			"supervisor started with AK_CLAUDE=/opt/claude-a, a new supervisor would get AK_CLAUDE=/opt/claude-b"},
		{"harness unset", func(m map[string]string) { delete(m, "AK_CLAUDE") },
			"supervisor started with AK_CLAUDE=/opt/claude-a, a new supervisor would get it unset"},
		{"gh config", func(m map[string]string) { m["GH_CONFIG_DIR"] = "/private/gh-account-y" },
			"supervisor started with another GH_CONFIG_DIR than a new supervisor would get, so it may push as another GitHub account"},
		{"pass env", func(m map[string]string) { m["AK_PASS_ENV"] = "MY_TOKEN,OTHER" },
			"supervisor started with AK_PASS_ENV=MY_TOKEN, a new supervisor would get AK_PASS_ENV=MY_TOKEN,OTHER"},
		{"harness", func(m map[string]string) { m["AK_HARNESS"] = "copilot" },
			"supervisor started with AK_HARNESS unset, a new supervisor would get AK_HARNESS=copilot"},
		{"model", func(m map[string]string) { m["AK_MODEL"] = "sonnet" },
			"supervisor started with AK_MODEL=opus, a new supervisor would get AK_MODEL=sonnet"},
		{"max live", func(m map[string]string) { m["AK_MAX_LIVE"] = "4" },
			"supervisor started with AK_MAX_LIVE unset, a new supervisor would get AK_MAX_LIVE=4"},
		{"max live at its default", func(m map[string]string) { m["AK_MAX_LIVE"] = strconv.Itoa(supervisor.DefaultMaxLive) }, ""},
		{"notify cmd", func(m map[string]string) { m["AK_NOTIFY_CMD"] = "curl -d @- https://hooks.example/s3cret-other" },
			"supervisor started with another AK_NOTIFY_CMD than a new supervisor would get"},
		{"backend", func(m map[string]string) { m["AK_SESSION_BACKEND"] = "hc" },
			"supervisor started with AK_SESSION_BACKEND unset, a new supervisor would get AK_SESSION_BACKEND=hc"},
		{"secret value only", func(m map[string]string) { m["MY_TOKEN"] = "s3cret-other"; m["ANTHROPIC_API_KEY"] = "sk-s3cret2" }, ""},
	}
	for _, tc := range cases {
		c := staleCheck(t, home, now(tc.mod))
		if tc.want == "" {
			if c.OutOfDate == nil || *c.OutOfDate {
				t.Fatalf("%s: %+v", tc.name, c)
			}
			continue
		}
		// A changed setting needs a full stop and start: the in-place
		// restart keeps the old environment and flags.
		if c.Status != Warn || c.OutOfDate == nil || !*c.OutOfDate || len(c.Reasons) != 1 || c.Reasons[0] != tc.want ||
			!strings.HasPrefix(c.Fix, "changed settings need a full stop and start, since `ak supervise -restart` keeps the old environment") ||
			!strings.Contains(c.Fix, "kill ") || strings.Contains(c.Fix, "newer build") {
			t.Fatalf("%s: %+v", tc.name, c)
		}
	}

	// The plugin built a new ak: the next session, and a supervisor it
	// starts, would run that.
	point("ak.2", "/src def 3 4")
	// Only the build changed: the in-place restart fixes that.
	c = staleCheck(t, home, now(nil))
	if len(c.Reasons) != 1 || !strings.HasPrefix(c.Fix, "run `ak supervise -restart`: it moves the supervisor onto the newest ak build") ||
		strings.Contains(c.Fix, "full stop") {
		t.Fatalf("new build only: %+v", c)
	}
	// The build and a setting: a full stop and start fixes both.
	cur := now(func(m map[string]string) { m["AK_ALLOW_UNVERIFIED"] = "1" })
	c = staleCheck(t, home, cur)
	if !strings.HasPrefix(c.Fix, "changed settings need a full stop and start") || !strings.HasSuffix(c.Fix, "also picks up the newer build") {
		t.Fatalf("new build and setting fix: %+v", c)
	}
	if len(c.Reasons) != 2 || !strings.HasPrefix(c.Reasons[0], "supervisor runs build "+started.Build+" ("+self+"), current build is ak-mcp stamp ") ||
		!strings.HasSuffix(c.Reasons[0], filepath.Join(bindir, "ak.2")+")") {
		t.Fatalf("new build: %+v", c)
	}
	out := FormatChecks([]Check{c})
	js, _ := json.Marshal(c)
	if !strings.Contains(out, "- "+c.Reasons[1]) || !strings.Contains(string(js), `"out_of_date":true`) ||
		!strings.Contains(string(js), `"reasons":[`) {
		t.Fatalf("output:\n%s\n%s", out, js)
	}
	for _, secret := range []string{"s3cret", "gh-account", "hooks.example"} {
		if strings.Contains(out+string(js), secret) {
			t.Fatalf("output holds %q:\n%s\n%s", secret, out, js)
		}
	}
}

// A supervisor from an ak older than the fingerprint recorded none: that is
// unknown, not stale, and the fix is a restart to record one.
func TestSupervisorNoFingerprint(t *testing.T) {
	home := newHome(t)
	os.MkdirAll(home, 0o755)
	// A fingerprint some earlier supervisor left behind doesn't count.
	os.WriteFile(supervisor.FingerprintPath(home), []byte(`{"bin":"/old","pid":1,"pid_start":"x"}`), 0o600)
	openFingerprinted(t, home, nil)
	if _, err := os.Stat(supervisor.FingerprintPath(home)); !os.IsNotExist(err) {
		t.Fatalf("left an old fingerprint: %v", err)
	}
	os.WriteFile(supervisor.FingerprintPath(home), []byte(`{"bin":"/old","pid":1,"pid_start":"x"}`), 0o600)
	cur := supervisor.EnvFingerprint(envOf(nil), home, "/new")
	c := staleCheck(t, home, cur)
	js, _ := json.Marshal(c)
	if c.Status != Warn || c.OutOfDate != nil || len(c.Reasons) != 0 || !strings.Contains(c.Detail, "can't be told") ||
		!strings.HasPrefix(c.Fix, "nothing needed now. To record one, stop and start it") || !c.Optional ||
		strings.Contains(c.Fix, "ak supervise -restart") || !strings.Contains(c.Fix, "kill ") ||
		strings.Contains(string(js), "out_of_date\"") {
		t.Fatalf("legacy, another ak: %+v %s", c, js)
	}
	// On the plugin's build, the in-place restart records one, named once.
	cur.Managed = true
	c = staleCheck(t, home, cur)
	if !strings.HasPrefix(c.Fix, "nothing needed now. To record one, run `ak supervise -restart`") ||
		strings.Count(c.Fix, "ak supervise -restart") != 1 {
		t.Fatalf("legacy, plugin build: %+v", c)
	}
}

// A supervisor started with flags, such as `ak supervise -session-backend
// hc`, keeps them across a restart by the same command, so the caller's
// environment doesn't make it stale. Its other settings still count.
func TestSupervisorStaleFlags(t *testing.T) {
	home := newHome(t)
	started := supervisor.EnvFingerprint(envOf(nil), home, "/ak")
	started.Set("AK_SESSION_BACKEND", "hc", true)
	started.Set("AK_ALLOW_UNVERIFIED", "true", true)
	if started.Env["AK_SESSION_BACKEND"] != "hc" || started.Env["AK_ALLOW_UNVERIFIED"] != "1" || len(started.Flags) != 2 {
		t.Fatalf("flags: %+v", started)
	}
	openFingerprinted(t, home, &started)
	cur := supervisor.EnvFingerprint(envOf(nil), home, "/ak")
	if c := staleCheck(t, home, cur); c.OutOfDate == nil || *c.OutOfDate || c.Status != Pass {
		t.Fatalf("flag-started supervisor: %+v", c)
	}
	cur = supervisor.EnvFingerprint(envOf(map[string]string{"AK_CLAUDE": "/opt/claude"}), home, "/ak")
	if c := staleCheck(t, home, cur); len(c.Reasons) != 1 || !strings.Contains(c.Reasons[0], "AK_CLAUDE") {
		t.Fatalf("flag-started supervisor, other setting changed: %+v", c)
	}
}

// The stop command in the fix signals the supervisor's pid only while its
// start time still matches.
func TestKillCmd(t *testing.T) {
	for _, match := range []bool{false, true} {
		cmd := exec.Command("sleep", "30")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		pid := cmd.Process.Pid
		start := proc.StartTime(pid)
		if !match {
			start += "1"
		}
		exec.Command("sh", "-c", KillCmd(pid, start)).Run()
		select {
		case <-done:
			if !match {
				t.Fatal("killed a process whose start time differs")
			}
		case <-time.After(2 * time.Second):
			cmd.Process.Kill()
			<-done
			if match {
				t.Fatalf("didn't stop it: %s", KillCmd(pid, start))
			}
		}
	}
}

// A rebuild mid-session makes the running supervisor stale, and an
// in-place restart onto that build clears it, with the same Setup: the
// current build is read on each check, not once at server start.
func TestSupervisorStaleClearsAfterRestart(t *testing.T) {
	home := newHome(t)
	bindir := filepath.Join(home, "bin")
	os.MkdirAll(bindir, 0o755)
	for _, b := range []string{"ak.1", "ak.2"} {
		os.WriteFile(filepath.Join(bindir, b), []byte("#!/bin/sh\n"), 0o755)
	}
	point := func(target, stamp string) {
		os.Remove(filepath.Join(bindir, "ak"))
		os.Symlink(target, filepath.Join(bindir, "ak"))
		os.WriteFile(filepath.Join(bindir, "ak.stamp"), []byte(stamp+"\n"), 0o644)
	}
	point("ak.1", "one")
	// The captain's server runs the first build for the whole session.
	self := filepath.Join(bindir, "ak.1")
	cur := func() supervisor.Fingerprint {
		return pluginFingerprint(envOf(nil), home)
	}
	started := cur()
	stop := openFingerprinted(t, home, &started)
	s := &Setup{Home: home, Bin: self, Harness: &harness{ver: "2.1.332", login: loggedIn}, Current: cur}
	if c := status(s.Run(false), "supervisor"); c.OutOfDate == nil || *c.OutOfDate {
		t.Fatalf("fresh: %+v", c)
	}
	point("ak.2", "two")
	c := status(s.Run(false), "supervisor")
	if c.OutOfDate == nil || !*c.OutOfDate || !strings.HasPrefix(c.Fix, "run `ak supervise -restart`") {
		t.Fatalf("after a rebuild: %+v", c)
	}
	steps := (&Ensurer{Setup: s}).Run(true)
	if sv := stepNamed(steps, "supervisor"); sv.Status != StepYou || !strings.Contains(sv.Detail, c.Reasons[0]) {
		t.Fatalf("ensure after a rebuild: %+v", sv)
	}
	// `ak supervise -restart` execs the new build, which records its own
	// fingerprint as it opens.
	stop()
	restarted := cur()
	if restarted.Bin != filepath.Join(bindir, "ak.2") {
		t.Fatalf("restarted on %s", restarted.Bin)
	}
	openFingerprinted(t, home, &restarted)
	if c := status(s.Run(false), "supervisor"); c.OutOfDate == nil || *c.OutOfDate || c.Status != Pass {
		t.Fatalf("after the restart: %+v", c)
	}
	if sv := stepNamed((&Ensurer{Setup: s}).Run(true), "supervisor"); sv.Status != StepOK {
		t.Fatalf("ensure after the restart: %+v", sv)
	}
}

// `ak supervise -restart` always moves onto the plugin's build in
// $AK_HOME/bin, so for any other ak (AK_BIN, PATH, go install) the fix for a
// new build is a stop and start.
func TestSupervisorStaleUnmanagedBuild(t *testing.T) {
	home := newHome(t)
	started := supervisor.EnvFingerprint(envOf(nil), home, "/usr/local/bin/ak")
	started.Build = "aaaaaaaaaaaa"
	openFingerprinted(t, home, &started)
	cur := started
	cur.Build = "bbbbbbbbbbbb"
	c := staleCheck(t, home, cur)
	if len(c.Reasons) != 1 || !strings.HasPrefix(c.Fix, "stop and start it, since `ak supervise -restart` would move it onto the plugin's build") ||
		!strings.Contains(c.Fix, "kill ") {
		t.Fatalf("unmanaged build: %+v", c)
	}
}

// A supervisor with no fingerprint doesn't block ensure: a restart only
// records one.
func TestEnsureNoFingerprint(t *testing.T) {
	home := newHome(t)
	openFingerprinted(t, home, nil)
	cur := supervisor.EnvFingerprint(envOf(nil), home, "/new")
	s := &Setup{Home: home, Bin: os.Args[0], Harness: &harness{ver: "2.1.332", login: loggedIn},
		Current: func() supervisor.Fingerprint { return cur }}
	sv := stepNamed((&Ensurer{Setup: s}).Run(true), "supervisor")
	if sv.Status != StepOK || !strings.Contains(sv.Detail, "can't be told") || !strings.HasPrefix(sv.Fix, "nothing needed now") {
		t.Fatalf("no fingerprint: %+v", sv)
	}
}

func stepNamed(steps []Step, name string) Step {
	for _, s := range steps {
		if s.Name == name {
			return s
		}
	}
	return Step{}
}

// When the fingerprint gives a verdict, it decides ensure's supervisor
// step: a running binary that differs from ensure's own idea of the build
// doesn't then make it out of date. Only with no fingerprint does that
// comparison count, and its fix checks the start time before it kills.
func TestEnsureFingerprintDecides(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads the running binary from /proc")
	}
	home := newHome(t)
	started := supervisor.EnvFingerprint(envOf(nil), home, "/ak")
	stop := openFingerprinted(t, home, &started)
	s := &Setup{Home: home, Bin: os.Args[0], Harness: &harness{ver: "2.1.332", login: loggedIn},
		Current: func() supervisor.Fingerprint { return started }}
	e := &Ensurer{Setup: s, Current: func() string { return "/other/ak" }}
	if sv := stepNamed(e.Run(true), "supervisor"); sv.Status != StepOK {
		t.Fatalf("fingerprint says up to date: %+v", sv)
	}
	stop()
	openFingerprinted(t, home, nil)
	sv := stepNamed(e.Run(true), "supervisor")
	if sv.Status != StepYou || !strings.Contains(sv.Fix, "/proc/") || !strings.Contains(sv.Fix, "&& kill ") {
		t.Fatalf("no fingerprint, another binary: %+v", sv)
	}
}

// An unstamped build (go install @version, -buildvcs=false, a tarball) at
// the same path is judged by whether the running binary was replaced, and
// is unknown where the system doesn't say.
func TestSupervisorUnstampedBuild(t *testing.T) {
	home := newHome(t)
	started := supervisor.EnvFingerprint(envOf(nil), home, "/opt/ak")
	if started.Build != "" {
		t.Fatalf("stamp for a missing binary: %q", started.Build)
	}
	openFingerprinted(t, home, &started)
	defer func(f func(int) string) { exeOf = f }(exeOf)
	for _, tc := range []struct {
		exe   string
		stale *bool
		want  string
	}{
		{"/opt/ak (deleted)", ptr(true), "supervisor runs a build of /opt/ak that has since been replaced there"},
		{"/opt/ak.old", ptr(true), "supervisor runs a build of /opt/ak that has since been moved to /opt/ak.old and replaced there"},
		{"/opt/ak", ptr(false), "on the build a new supervisor would run"},
		{"", nil, "can't be told"},
	} {
		exeOf = func(int) string { return tc.exe }
		c := staleCheck(t, home, started)
		switch {
		case (c.OutOfDate == nil) != (tc.stale == nil) || c.OutOfDate != nil && *c.OutOfDate != *tc.stale:
			t.Fatalf("exe %q: stale %v: %+v", tc.exe, c.OutOfDate, c)
		case tc.stale != nil && *tc.stale && (len(c.Reasons) != 1 || c.Reasons[0] != tc.want):
			t.Fatalf("exe %q: %+v", tc.exe, c)
		case (tc.stale == nil || !*tc.stale) && (!strings.Contains(c.Detail, tc.want) || c.Status != Pass):
			t.Fatalf("exe %q: %+v", tc.exe, c)
		}
	}
}

// The same commit built at two paths is the same build. The same launcher
// stamp at two paths isn't proof of that, so it counts as another build.
func TestBuildDriftPaths(t *testing.T) {
	a := supervisor.Fingerprint{Bin: "/a/ak", Build: "0123456789ab"}
	b := supervisor.Fingerprint{Bin: "/b/ak", Build: "0123456789ab"}
	if r, known := buildDrift(a, b, "/a/ak"); r != "" || !known {
		t.Fatalf("same revision, two paths: %q %v", r, known)
	}
	a.Build, b.Build = "ak-mcp stamp 0123456789ab", "ak-mcp stamp 0123456789ab"
	if r, known := buildDrift(a, b, "/a/ak"); r == "" || !known {
		t.Fatalf("same launcher stamp, two paths: %q %v", r, known)
	}
	// One side stamped and the other not, at one path: the stamps can't be
	// compared, so the running binary decides.
	stamped := supervisor.Fingerprint{Bin: "/a/ak", Build: "0123456789ab"}
	bare := supervisor.Fingerprint{Bin: "/a/ak"}
	for _, tc := range []struct {
		rec, cur supervisor.Fingerprint
		exe      string
		stale    bool
		known    bool
	}{
		{bare, stamped, "/a/ak", false, true},
		{stamped, bare, "/a/ak", false, true},
		{bare, stamped, "/a/ak (deleted)", true, true},
		{stamped, bare, "/a/ak.old", true, true},
		{bare, stamped, "", false, false},
	} {
		if r, known := buildDrift(tc.rec, tc.cur, tc.exe); (r != "") != tc.stale || known != tc.known {
			t.Fatalf("%+v then %+v, exe %q: %q %v", tc.rec, tc.cur, tc.exe, r, known)
		}
	}
}

// A fingerprint left by an earlier process with this pid (a reused pid)
// doesn't speak for the running supervisor.
func TestSupervisorFingerprintPidReused(t *testing.T) {
	home := newHome(t)
	started := supervisor.EnvFingerprint(envOf(nil), home, "/ak")
	openFingerprinted(t, home, &started)
	rec, err := supervisor.ReadFingerprint(home)
	if err != nil || rec.PID != os.Getpid() {
		t.Fatalf("fingerprint: %+v %v", rec, err)
	}
	rec.PIDStart += "0"
	b, _ := json.Marshal(rec)
	os.WriteFile(supervisor.FingerprintPath(home), b, 0o600)
	if c := staleCheck(t, home, started); c.OutOfDate != nil || !c.Optional || !strings.Contains(c.Detail, "can't be told") {
		t.Fatalf("reused pid: %+v", c)
	}
}

// The fingerprint is on disk by the time Open reports the supervisor up,
// so a restart's caller never sees it missing.
func TestFingerprintBeforeOpened(t *testing.T) {
	home := newHome(t)
	fp := supervisor.EnvFingerprint(envOf(nil), home, "/ak")
	var seen supervisor.Fingerprint
	sv, err := supervisor.Open(supervisor.Config{Home: home, AKBin: "/bin/false", Adapter: &stub.Adapter{},
		Forge: &forge{prs: map[string]*devlane.PR{}}, Log: log.New(io.Discard, "", 0), Backend: "stub",
		ExitTimeout: 3 * time.Second, Fingerprint: &fp,
		Opened: func(store.Q, int64) error { seen, _ = supervisor.ReadFingerprint(home); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sv.Close)
	if seen.PID != os.Getpid() || seen.Bin != "/ak" {
		t.Fatalf("fingerprint when opened: %+v", seen)
	}
}

// An open that fails after recording the fingerprint removes it: after a
// failed in-place restart the same process goes back to the old build, and
// the new build's fingerprint must not speak for that one.
func TestFingerprintDroppedOnFailedOpen(t *testing.T) {
	home := newHome(t)
	fp := supervisor.EnvFingerprint(envOf(nil), home, "/ak")
	_, err := supervisor.Open(supervisor.Config{Home: home, AKBin: "/bin/false", Adapter: &stub.Adapter{},
		Forge: &forge{prs: map[string]*devlane.PR{}}, Log: log.New(io.Discard, "", 0), Backend: "stub",
		ExitTimeout: 3 * time.Second, Fingerprint: &fp,
		Opened: func(store.Q, int64) error { return errors.New("failing the open") }})
	if err == nil {
		t.Fatal("open succeeded")
	}
	if _, err := os.Stat(supervisor.FingerprintPath(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fingerprint left by a failed open: %v", err)
	}
}

// Under -no-autostart nothing starts the next supervisor, so the fix says
// to start one. Otherwise it points at ensure_setup, which starts the build
// a new supervisor would run.
func TestStopFixAutostart(t *testing.T) {
	home := newHome(t)
	started := supervisor.EnvFingerprint(envOf(nil), home, "/ak")
	openFingerprinted(t, home, &started)
	cur := supervisor.EnvFingerprint(envOf(map[string]string{"AK_MAX_LIVE": "3"}), home, "/ak")
	c := staleCheck(t, home, cur)
	if !strings.Contains(c.Fix, "run ensure_setup (`ak ensure` from a shell)") || strings.Contains(c.Fix, "-no-autostart") {
		t.Fatalf("autostart: %+v", c)
	}
	s := &Setup{Home: home, Bin: os.Args[0], Harness: &harness{ver: "2.1.332", login: loggedIn},
		Current: func() supervisor.Fingerprint { return cur }, NoAutostart: true}
	c = status(s.Run(false), "supervisor")
	if !strings.Contains(c.Fix, "starts no supervisor (-no-autostart), so start `ak supervise` again yourself") ||
		strings.Contains(c.Fix, "ensure_setup") {
		t.Fatalf("-no-autostart: %+v", c)
	}
}

// A supervisor both stuck and out of date gets one check that says both,
// and the stuck fix: read the log, then stop and start, never the in-place
// restart a stuck loop may not act on. A stuck one with no fingerprint
// still needs the user.
func TestSupervisorStuckAndOutOfDate(t *testing.T) {
	home := newHome(t)
	started := supervisor.EnvFingerprint(envOf(nil), home, "/ak")
	stop := openFingerprinted(t, home, &started)
	cur := supervisor.EnvFingerprint(envOf(map[string]string{"AK_ALLOW_UNVERIFIED": "1"}), home, "/ak")
	cur.Managed = true
	s := &Setup{Home: home, Bin: os.Args[0], Harness: &harness{ver: "2.1.332", login: loggedIn},
		Current: func() supervisor.Fingerprint { return cur }}
	pid, start := os.Getpid(), proc.StartTime(os.Getpid())
	later := time.Now().Unix() + supervisor.HeartbeatStuck + 30
	log := filepath.Join(home, "supervise.log")

	if c := s.supervisorCheck(pid, start, time.Now().Unix()); c.Stuck || c.OutOfDate == nil || !*c.OutOfDate ||
		!strings.HasPrefix(c.Fix, "changed settings need a full stop and start") {
		t.Fatalf("out of date only: %+v", c)
	}
	c := s.supervisorCheck(pid, start, later)
	if !c.Stuck || c.OutOfDate == nil || !*c.OutOfDate || c.Status != Warn || c.Optional || len(c.Reasons) != 1 ||
		!strings.Contains(c.Detail, "over the 60s limit: its loop may be stuck or failing") ||
		!strings.Contains(c.Detail, "but it is out of date") ||
		!strings.HasPrefix(c.Fix, "read "+log+" first for what it is doing, then ask the user, then stop it with `"+KillCmd(pid, start)+"`") ||
		strings.Contains(c.Fix, "ak supervise -restart") {
		t.Fatalf("stuck and out of date: %+v", c)
	}
	js, _ := json.Marshal(c)
	if !strings.Contains(string(js), `"stuck":true`) || !strings.Contains(string(js), `"out_of_date":true`) {
		t.Fatalf("json: %s", js)
	}
	st := (&Ensurer{Setup: s}).supervisor(false, c)
	if st.Status != StepYou || st.Fix != c.Fix || !strings.Contains(st.Detail, c.Reasons[0]) {
		t.Fatalf("ensure, stuck and out of date: %+v", st)
	}

	// No fingerprint: whether it's out of date is optional, but stuck isn't.
	stop()
	openFingerprinted(t, home, nil)
	c = s.supervisorCheck(pid, start, later)
	if !c.Stuck || c.Optional || c.OutOfDate != nil || !strings.Contains(c.Detail, "can't be told") ||
		!strings.HasPrefix(c.Fix, "read "+log+" first") {
		t.Fatalf("stuck, no fingerprint: %+v", c)
	}
	if st := (&Ensurer{Setup: s}).supervisor(false, c); st.Status != StepYou {
		t.Fatalf("ensure, stuck with no fingerprint: %+v", st)
	}
}
