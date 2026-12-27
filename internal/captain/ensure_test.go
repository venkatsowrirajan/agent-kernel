package captain

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func stepOf(steps []Step, name string) Step {
	for _, s := range steps {
		if s.Name == name {
			return s
		}
	}
	return Step{}
}

func TestEnsureSteps(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	var builds, starts int
	built := false
	e := &Ensurer{
		Setup: &Setup{Home: home, Bin: os.Args[0], Harness: &harness{ver: "2.1.332", login: loggedIn},
			Tools: []Tool{{Name: "git", Bin: "git"}}},
		Build: func() Step {
			builds++
			if built {
				return Step{Name: "build", Status: StepOK, Detail: "up to date"}
			}
			built = true
			return Step{Name: "build", Status: StepFixed, Detail: "built"}
		},
		Start:   func() (int, error) { starts++; return 4242, nil },
		LogPath: filepath.Join(home, "supervise.log"),
	}
	steps := e.Run(false)
	if !Ready(steps) || stepOf(steps, "build").Status != StepFixed || stepOf(steps, "supervisor").Status != StepFixed ||
		stepOf(steps, "git").Status != StepOK || stepOf(steps, "ak").Name != "" || starts != 1 {
		t.Fatalf("first run (%d starts):\n%s", starts, FormatSteps(steps))
	}
	if out := FormatSteps(steps); !strings.Contains(out, "started (pid 4242") || !strings.HasSuffix(out, "agent-kernel is ready.\n") {
		t.Fatal(out)
	}

	// A missing tool needs the user, and nothing starts.
	e.Setup.Tools = append(e.Setup.Tools, Tool{Name: "tmux", Bin: "ak-test-no-such-tmux", Fix: "install tmux"})
	starts = 0
	steps = e.Run(false)
	if tm := stepOf(steps, "tmux"); Ready(steps) || tm.Status != StepYou || tm.Fix != "install tmux" ||
		stepOf(steps, "supervisor").Status != StepYou || starts != 0 {
		t.Fatalf("missing tool (%d starts):\n%s", starts, FormatSteps(steps))
	}
	if out := FormatSteps(steps); !strings.Contains(out, "2 item(s) need you: tmux, supervisor.") {
		t.Fatal(out)
	}

	// A pr-only problem needs the user but leaves lanes working.
	e.Setup.Tools = []Tool{{Name: "gh", Bin: "ak-test-no-such-gh", Fix: "install gh", Scope: ScopePR}}
	steps = e.Run(false)
	if Ready(steps) || stepOf(steps, "gh").Status != StepYou || starts != 1 {
		t.Fatalf("missing gh (%d starts):\n%s", starts, FormatSteps(steps))
	}

	// A build that needs the user keeps the supervisor down too.
	e.Setup.Tools, starts = nil, 0
	e.Build = func() Step { return Step{Name: "build", Status: StepYou, Detail: "no go", Fix: "install Go"} }
	steps = e.Run(false)
	if Ready(steps) || stepOf(steps, "supervisor").Status != StepYou || starts != 0 {
		t.Fatalf("build needs you (%d starts):\n%s", starts, FormatSteps(steps))
	}
}

func TestEnsureSetupTool(t *testing.T) {
	if _, err := (&Service{}).EnsureSetup(false); err == nil {
		t.Fatal("no Ensurer, no error")
	}
	home := t.TempDir()
	c := &Service{Ensurer: &Ensurer{Setup: &Setup{Home: home, Bin: os.Args[0], Harness: &harness{}},
		Start: func() (int, error) { t.Fatal("started a supervisor without a harness"); return 0, nil }}}
	out, err := c.EnsureSetup(false)
	if err != nil || !strings.Contains(out, "needs you  claude-code") || !strings.Contains(out, `relay each "needs you" line`) {
		t.Fatalf("%v\n%s", err, out)
	}
}

// The dashboard step runs even when the supervisor can't start, and
// noDash skips it out loud.
func TestEnsureDashIndependent(t *testing.T) {
	home := t.TempDir()
	dashes := 0
	e := &Ensurer{Setup: &Setup{Home: home, Bin: os.Args[0], Harness: &harness{}},
		Start: func() (int, error) { t.Fatal("started a supervisor without a harness"); return 0, nil },
		Dash:  func() Step { dashes++; return Step{Name: "dash", Status: StepFixed, Detail: "started"} }}
	steps := e.Run(false)
	if stepOf(steps, "supervisor").Status != StepYou || stepOf(steps, "dash").Status != StepFixed || dashes != 1 {
		t.Fatalf("%d dash starts:\n%s", dashes, FormatSteps(steps))
	}
	steps = e.Run(true)
	if d := stepOf(steps, "dash"); d.Status != StepOK || !strings.Contains(d.Detail, "skipped") || dashes != 1 {
		t.Fatalf("noDash: %d dash starts:\n%s", dashes, FormatSteps(steps))
	}
}

// fakeAK writes an ak whose dash runs the shell code dash. serveDash prints
// a login address the way ak dash does and serves until killed.
func fakeAK(t *testing.T, dash string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ak")
	script := "#!/bin/sh\ncase $1 in\ndash) " + dash + " ;;\nesac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

const serveDash = `echo "ak dash: open http://127.0.0.1:1/login?t=x (good once, for 10m0s)"; exec sleep 300`

func TestDashStarter(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	d := DashStarter{Home: home, Bin: fakeAK(t, serveDash), Wait: 5 * time.Second}
	t.Cleanup(func() {
		if pid := d.Serving(); pid != 0 {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	s := d.Ensure()
	pid := d.Serving()
	if s.Status != StepFixed || pid == 0 || !strings.Contains(s.Detail, d.LogPath()) {
		t.Fatalf("first: %+v (pid %d)", s, pid)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(d.LogPath()); strings.Contains(string(b), "ak dash: open http://127.0.0.1:1/login") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no login address in the log")
		}
	}
	if s := d.Ensure(); s.Status != StepOK || d.Serving() != pid || !strings.Contains(s.Detail, "serving (pid") {
		t.Fatalf("second: %+v, pid %d, was %d", s, d.Serving(), pid)
	}

}

// A dash that dies, never prints its address or can't be recorded isn't
// reported as started, and none is left running.
func TestDashStarterFailures(t *testing.T) {
	for _, c := range []struct {
		name, dash string
		pidDir     bool
		want       string
	}{
		{"exits", `echo boom; exit 1`, false, "exited at start"},
		{"silent", `echo $$ > "$AK_HOME/fake.pid"; exec sleep 300`, false, "printed no login address"},
		{"no pid file", `echo $$ > "$AK_HOME/fake.pid"; ` + serveDash, true, "can't be recorded"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			if c.pidDir {
				os.MkdirAll(filepath.Join(home, "dash.pid", "x"), 0o700)
			}
			d := DashStarter{Home: home, Bin: fakeAK(t, c.dash), Wait: 500 * time.Millisecond}
			s := d.Ensure()
			if s.Status != StepYou || !strings.Contains(s.Detail, c.want) {
				t.Fatalf("%+v", s)
			}
			if d.Serving() != 0 {
				t.Fatal("a failed start left a dash recorded")
			}
			b, err := os.ReadFile(filepath.Join(home, "fake.pid"))
			if err != nil {
				return
			}
			pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					syscall.Kill(pid, syscall.SIGKILL)
					t.Fatal("a failed start left its dash running")
				}
			}
		})
	}
}

// -no-autostart holds: ensure never starts a supervisor then.
func TestEnsureNoStart(t *testing.T) {
	e := &Ensurer{Setup: &Setup{Home: t.TempDir(), Bin: os.Args[0], Harness: &harness{ver: "2.1.332", login: loggedIn}},
		NoStart: true, Start: func() (int, error) { t.Fatal("started a supervisor with -no-autostart"); return 0, nil }}
	steps := e.Run(true)
	if s := stepOf(steps, "supervisor"); Ready(steps) || s.Status != StepYou || !strings.Contains(s.Detail, "-no-autostart") ||
		s.Fix != "start it yourself: `ak supervise`" {
		t.Fatal(FormatSteps(steps))
	}
}

func TestStaleBin(t *testing.T) {
	if runningBin(os.Getpid()) == "" {
		t.Skip("no /proc here")
	}
	if staleBin(os.Getpid(), os.Args[0]) || !staleBin(os.Getpid(), "/bin/sh") || staleBin(os.Getpid(), "") {
		t.Fatal("staleBin")
	}
}

// The build step fails closed: anything but a result it knows needs the
// user, with the launcher's stderr, and a slow build isn't waited out.
func TestLauncherBuild(t *testing.T) {
	dir := t.TempDir()
	script := func(body string) string {
		p := filepath.Join(dir, "ak-mcp")
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	env := []string{"AK_HOME=" + dir, "PATH=" + os.Getenv("PATH")}
	for _, c := range []struct{ body, status, want string }{
		{"printf 'ok\\tbuilt from src\\t\\n'", StepOK, "built from src"},
		{"printf 'fixed\\tbuilt it\\t\\n'", StepFixed, "built it"},
		{"printf 'needs\\tno go\\tinstall Go\\n'", StepYou, "no go"},
		{"printf 'maybe\\tsomething\\t\\n'", StepYou, "no build result it knows"},
		{"echo broken >&2; exit 3", StepYou, `stderr "broken"`},
	} {
		s := LauncherBuild(script(c.body), env, 10*time.Second)
		if s.Status != c.status || !strings.Contains(s.Detail, c.want) {
			t.Errorf("%s: %+v", c.body, s)
		}
	}
	start := time.Now()
	s := LauncherBuild(script("sleep 5"), env, 200*time.Millisecond)
	if s.Status != StepYou || !strings.Contains(s.Detail, "still running") || time.Since(start) > 3*time.Second {
		t.Fatalf("slow build: %+v after %s", s, time.Since(start))
	}
}

// The plugin check's warning doesn't block ensure, and its fix still shows.
func TestEnsurePluginWarn(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	cfg := filepath.Join(t.TempDir(), "claude")
	if err := os.MkdirAll(filepath.Join(cfg, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"installed_plugins.json":  `{"plugins":{"agent-kernel@agent-kernel":[{"scope":"user","installPath":"/nowhere"}]}}`,
		"known_marketplaces.json": `{}`,
	} {
		if err := os.WriteFile(filepath.Join(cfg, "plugins", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e := &Ensurer{
		Setup: &Setup{Home: home, Bin: os.Args[0], Harness: &harness{ver: "2.1.332", login: loggedIn}, ClaudeConfig: cfg},
		Build: func() Step { return Step{Name: "build", Status: StepOK, Detail: "up to date"} },
		Start: func() (int, error) { return 4242, nil }, LogPath: filepath.Join(home, "supervise.log"),
	}
	steps := e.Run(false)
	if p := stepOf(steps, "plugin"); !Ready(steps) || p.Status != StepOK || !strings.Contains(p.Fix, "claude plugin install") {
		t.Fatalf("plugin warning:\n%s", FormatSteps(steps))
	}
}

// A host that can't contain lane processes still runs lanes, so ensure
// reports it ready and keeps the containment fix in its step.
func TestEnsureContainmentWarn(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	e := &Ensurer{
		Setup: &Setup{Home: home, Bin: os.Args[0], Harness: &harness{ver: "2.1.332", login: loggedIn},
			ProcCap: 4096, Contain: func() error { return errors.New("user namespaces are off") }},
		Build: func() Step { return Step{Name: "build", Status: StepOK, Detail: "up to date"} },
		Start: func() (int, error) { return 4242, nil }, LogPath: filepath.Join(home, "supervise.log"),
	}
	steps := e.Run(false)
	if c := stepOf(steps, "containment"); !Ready(steps) || c.Status != StepOK || !strings.Contains(c.Fix, "user namespaces") {
		t.Fatalf("containment warning:\n%s", FormatSteps(steps))
	}
}
