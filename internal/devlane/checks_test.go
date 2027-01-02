package devlane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/goenv"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Only a regular file marks a stack. A FIFO or a directory under a marker's
// name picks nothing.
func TestDetectMarkerNotAFile(t *testing.T) {
	t.Cleanup(func() { lookPath = exec.LookPath })
	lookPath = func(f string) (string, error) { return f, nil }
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"go.mod", "pytest.ini", "conftest.py", "ruff.toml", ".ruff.toml", "pnpm-lock.yaml",
		"GNUmakefile", "makefile"} {
		for _, kind := range []string{"fifo", "dir"} {
			dir := t.TempDir()
			p := filepath.Join(dir, name)
			var err error
			if kind == "fifo" {
				err = syscall.Mkfifo(p, 0o644)
			} else {
				err = os.Mkdir(p, 0o755)
			}
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			switch name {
			case "pnpm-lock.yaml":
				write(filepath.Join(dir, "package.json"), `{"scripts":{"test":"jest"}}`)
				want = []string{"npm test"}
			case "GNUmakefile", "makefile":
				// make would read this one, not Makefile. On a case-insensitive
				// filesystem makefile and Makefile are the same entry, so writing
				// Makefile would block on the FIFO or fail on the dir.
				mk := filepath.Join(dir, "Makefile")
				if _, err := os.Lstat(mk); errors.Is(err, os.ErrNotExist) {
					write(mk, "test:\n\ttrue\n")
				}
			}
			if cmds, _, _ := Detect(dir); !slices.Equal(cmds, want) {
				t.Errorf("%s as a %s: %q, want %q", name, kind, cmds, want)
			}
		}
	}
	// A symlink to a regular file still counts.
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "go.mod")
	write(target, "module x\n")
	if err := os.Symlink(target, filepath.Join(dir, "go.mod")); err != nil {
		t.Fatal(err)
	}
	if cmds, _, _ := Detect(dir); len(cmds) != 2 {
		t.Errorf("symlinked go.mod: %q", cmds)
	}
}

func TestDetect(t *testing.T) {
	onPath := func(missing ...string) {
		t.Cleanup(func() { lookPath = exec.LookPath })
		lookPath = func(f string) (string, error) {
			if slices.Contains(missing, f) {
				return "", errors.New("not found")
			}
			return "/bin/" + f, nil
		}
	}
	cases := []struct {
		name    string
		files   map[string]string
		missing []string
		cmds    string
		found   string
		notes   string
	}{
		{name: "nothing", files: map[string]string{"README": "hi"}},
		{name: "go", files: map[string]string{"go.mod": "module x"}, cmds: "go vet ./...|go test ./...", found: "go.mod"},
		{name: "go missing", files: map[string]string{"go.mod": "module x"}, missing: []string{"go"},
			cmds: "go vet ./...|go test ./...", found: "go.mod", notes: "go.mod found but go is not on PATH, so its checks fail"},
		{name: "make wins", files: map[string]string{"go.mod": "module x",
			"Makefile": "X := 1\ntest: build\n\tgo test ./...\nlint:\n\tgolangci-lint run\ntest-int:\n"},
			cmds: "make test|make lint", found: "Makefile"},
		{name: "make multi-target", files: map[string]string{"Makefile": "test lint: build\n\tgo test ./...\n"},
			cmds: "make test|make lint", found: "Makefile"},
		{name: "make double colon", files: map[string]string{"Makefile": "lint::\n\ttrue\n"}, cmds: "make lint", found: "Makefile"},
		{name: "make without targets", files: map[string]string{"go.mod": "module x",
			"Makefile": "test := 1\nlint ::= 2\ntest::=3\nbuild:\n"},
			cmds: "go vet ./...|go test ./...", found: "go.mod"},
		{name: "npm", files: map[string]string{"package.json": `{"scripts":{"test":"jest","lint":"eslint ."}}`},
			cmds: "npm test|npm run lint", found: "package.json"},
		{name: "npm default test", files: map[string]string{"package.json": `{"scripts":{"test":"echo \"Error: no test specified\" && exit 1"}}`}},
		{name: "pnpm", files: map[string]string{"package.json": `{"scripts":{"test":"vitest"}}`, "pnpm-lock.yaml": ""},
			cmds: "pnpm test", found: "package.json"},
		{name: "yarn", files: map[string]string{"package.json": `{"scripts":{"test":"jest","lint":"eslint ."}}`, "yarn.lock": ""},
			cmds: "yarn test|yarn run lint", found: "package.json"},
		{name: "bun", files: map[string]string{"package.json": `{"scripts":{"test":"vitest"}}`, "bun.lock": ""},
			cmds: "bun run test", found: "package.json"},
		{name: "pytest", files: map[string]string{"pyproject.toml": "[tool.pytest.ini_options]\n[tool.ruff]\n"},
			cmds: "pytest -q|ruff check .", found: "pytest config|ruff config"},
		{name: "pytest missing", files: map[string]string{"pytest.ini": ""}, missing: []string{"pytest"},
			cmds: "pytest -q", found: "pytest config", notes: "pytest config found but pytest is not on PATH, so its checks fail"},
		{name: "uv", files: map[string]string{"pyproject.toml": "[tool.pytest.ini_options]\n", "uv.lock": ""},
			cmds: "uv run pytest -q", found: "pytest config and uv.lock"},
		{name: "poetry", files: map[string]string{"conftest.py": "", "poetry.lock": ""},
			cmds: "poetry run pytest -q", found: "pytest config and poetry.lock"},
		{name: "ruff missing", files: map[string]string{"conftest.py": "", "ruff.toml": ""}, missing: []string{"ruff"},
			cmds: "pytest -q|ruff check .", found: "pytest config|ruff config", notes: "ruff config found but ruff is not on PATH, so its checks fail"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			onPath(c.missing...)
			dir := t.TempDir()
			for name, body := range c.files {
				write(t, filepath.Join(dir, name), body)
			}
			cmds, found, missing := Detect(dir)
			var notes []string
			for _, m := range missing {
				notes = append(notes, m.Note())
			}
			if got := strings.Join(cmds, "|"); got != c.cmds {
				t.Errorf("cmds %q, want %q", got, c.cmds)
			}
			if got := strings.Join(found, "|"); got != c.found {
				t.Errorf("found %q, want %q", got, c.found)
			}
			if got := strings.Join(notes, "|"); got != c.notes {
				t.Errorf("notes %q, want %q", got, c.notes)
			}
		})
	}
}

func TestResolve(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "Makefile"), "test:\n")
	cases := []struct {
		name   string
		rc     RepoConfig
		lc     LaneChecks
		dir    string
		checks string
		source string
		review bool
		off    bool
	}{
		{name: "detected", checks: "make test", source: "detected from Makefile"},
		{name: "none detected", dir: t.TempDir(), source: "none detected"},
		{name: "repo", rc: RepoConfig{Checks: []string{"./ci.sh"}, Review: true}, checks: "./ci.sh", source: "set for this repo", review: true},
		// A saved review off wins over an older review on.
		{name: "repo review off", rc: RepoConfig{Checks: []string{"./ci.sh"}, Review: true, NoReview: true}, checks: "./ci.sh", source: "set for this repo"},
		{name: "repo off", rc: RepoConfig{NoChecks: true}, source: "turned off for this repo", off: true},
		{name: "lane wins", rc: RepoConfig{NoChecks: true, Review: true}, lc: LaneChecks{Checks: []string{"x"}, Review: "off"},
			checks: "x", source: "set for this lane"},
		{name: "lane review on", rc: RepoConfig{NoReview: true}, lc: LaneChecks{Review: "on"},
			checks: "make test", source: "detected from Makefile", review: true},
		{name: "lane off", rc: RepoConfig{Checks: []string{"y"}, NoReview: true}, lc: LaneChecks{NoChecks: true, Review: "on"},
			source: "turned off for this lane", review: true, off: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := dir
			if c.dir != "" {
				d = c.dir
			}
			p := Resolve(c.rc, c.lc, d)
			if got := strings.Join(p.Checks, "|"); got != c.checks || p.Source != c.source || p.Review != c.review || p.Off != c.off {
				t.Fatalf("plan %+v", p)
			}
			if p.Timeout != DefaultCheckTimeout {
				t.Fatalf("timeout %v", p.Timeout)
			}
		})
	}
	if p := Resolve(RepoConfig{TimeoutMinutes: 3}, LaneChecks{}, dir); p.Timeout != 3*time.Minute {
		t.Fatalf("timeout %v", p.Timeout)
	}
}

func regStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// Changing checks keeps a repo's judge block.
func TestRepoConfigJudge(t *testing.T) {
	s := regStore(t)
	store.InsertRepo(s.DB, &store.Repo{Name: "r", Path: "/r", Config: `{"judge": {}}`})
	if c, err := LoadRepoConfig(s.DB, "/r"); err != nil || c.Judge == nil || c.IsZero() {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := UpdateRepoConfig(s, 1, "/r", func(rc *RepoConfig) { rc.NoChecks = true }); err != nil {
		t.Fatal(err)
	}
	if c, _ := LoadRepoConfig(s.DB, "/r"); c.Judge == nil || !c.NoChecks {
		t.Fatalf("judge block lost: %+v", c)
	}
}

func TestUpdateRepoConfigCheckedRollsBack(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprint(registered), func(t *testing.T) {
			s := regStore(t)
			repo := "/src/repo"
			if registered {
				if err := SaveRepoConfig(s, 1, repo, RepoConfig{ReviewHarness: "copilot", ReviewModel: "before", Account: "owner"}); err != nil {
					t.Fatal(err)
				}
			}
			refused := errors.New("review settings refused")
			if _, err := UpdateRepoConfigChecked(s, 2, repo, func(rc *RepoConfig) error {
				rc.ReviewHarness, rc.ReviewModel, rc.Account = "agy", "after", "other"
				return refused
			}); !errors.Is(err, refused) {
				t.Fatalf("callback error lost: %v", err)
			}
			if !registered {
				if _, err := store.RepoAt(s.DB, repo); !errors.Is(err, store.ErrNotFound) {
					t.Fatalf("refusal registered a repo: %v", err)
				}
				return
			}
			rc, err := LoadRepoConfig(s.DB, repo)
			if err != nil || rc.ReviewHarness != "copilot" || rc.ReviewModel != "before" || rc.Account != "owner" {
				t.Fatalf("refusal changed settings: %+v %v", rc, err)
			}
		})
	}
}

func TestRepoConfigRoundTrip(t *testing.T) {
	s := regStore(t)
	if c, err := LoadRepoConfig(s.DB, "/src/r"); err != nil || !c.IsZero() {
		t.Fatalf("%+v %v", c, err)
	}
	want := RepoConfig{Checks: []string{"make test"}, Review: true, TimeoutMinutes: 5}
	if err := SaveRepoConfig(s, 7, "/src/r", want); err != nil {
		t.Fatal(err)
	}
	if err := SaveRepoConfig(s, 7, "/other/r", RepoConfig{NoChecks: true}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadRepoConfig(s.DB, "/src/r")
	if err != nil || !slices.Equal(got.Checks, want.Checks) || !got.Review || got.TimeoutMinutes != 5 {
		t.Fatalf("%+v %v", got, err)
	}
	// Saving settings registers the repo under its directory's name.
	if r, err := store.RepoAt(s.DB, "/other/r"); err != nil || r.Name != "r-2" || r.CreatedAt != 7 {
		t.Fatalf("%+v %v", r, err)
	}
	if err := SaveRepoConfig(s, 7, "/src/r", RepoConfig{}); err != nil {
		t.Fatal(err)
	}
	if c, err := LoadRepoConfig(s.DB, "/src/r"); err != nil || !c.IsZero() {
		t.Fatalf("%+v %v", c, err)
	}
	store.SetRepoConfig(s.DB, "/src/r", "{")
	if _, err := LoadRepoConfig(s.DB, "/src/r"); err == nil || !strings.Contains(err.Error(), "repo r: bad settings") {
		t.Fatalf("bad settings: %v", err)
	}
}

func TestRepoConfigEgressAllow(t *testing.T) {
	if err := ValidEgressAllow([]string{"registry.npmjs.org", "*.golang.org", "93.184.216.34"}); err != nil {
		t.Fatalf("ValidEgressAllow valid: %v", err)
	}
	for _, pat := range []string{"", "*", "*.", "*.com", "*.COM", "*.com.", "*.co.uk", "*.org.uk", "*.github.io", "bad host.com", "example.com:443", ".example.com", "https://example.com", "127.0.0.1", "10.0.0.5", "169.254.169.254", "10.0.0.1", "::1", "fe80::1%eth0"} {
		if err := ValidEgressAllow([]string{pat}); err == nil || !strings.Contains(err.Error(), "egress_allow") {
			t.Errorf("ValidEgressAllow(%q) = %v, want egress_allow error", pat, err)
		}
	}

	s := regStore(t)
	repo := "/src/egress"
	want := RepoConfig{EgressAllow: []string{"proxy.golang.org", "*.npmjs.org"}}
	if want.IsZero() {
		t.Fatalf("RepoConfig with EgressAllow reported IsZero")
	}
	if err := SaveRepoConfig(s, 1, repo, want); err != nil {
		t.Fatalf("SaveRepoConfig valid: %v", err)
	}
	got, err := LoadRepoConfig(s.DB, repo)
	if err != nil || !slices.Equal(got.EgressAllow, want.EgressAllow) {
		t.Fatalf("LoadRepoConfig = %+v, %v; want %+v", got, err, want)
	}
	r, err := store.RepoAt(s.DB, repo)
	if err != nil || !strings.Contains(r.Config, `"egress_allow":["proxy.golang.org","*.npmjs.org"]`) {
		t.Fatalf("stored JSON = %q, err = %v", r.Config, err)
	}

	// Saving an invalid pattern fails and leaves the stored config unchanged.
	if err := SaveRepoConfig(s, 2, repo, RepoConfig{EgressAllow: []string{"bad host.com"}}); err == nil || !strings.Contains(err.Error(), "egress_allow") {
		t.Fatalf("SaveRepoConfig invalid = %v, want egress_allow error", err)
	}
	if _, err := UpdateRepoConfigChecked(s, 3, repo, func(rc *RepoConfig) error {
		rc.EgressAllow = []string{"example.com:443"}
		return nil
	}); err == nil || !strings.Contains(err.Error(), "egress_allow") {
		t.Fatalf("UpdateRepoConfigChecked invalid = %v, want egress_allow error", err)
	}
	got, err = LoadRepoConfig(s.DB, repo)
	if err != nil || !slices.Equal(got.EgressAllow, want.EgressAllow) {
		t.Fatalf("after rejected save, got %+v, %v; want %+v", got, err, want)
	}

	// Empty list omits egress_allow from JSON for backwards compatibility.
	if err := SaveRepoConfig(s, 4, repo, RepoConfig{EgressAllow: []string{}}); err != nil {
		t.Fatalf("SaveRepoConfig empty: %v", err)
	}
	r, err = store.RepoAt(s.DB, repo)
	if err != nil || strings.Contains(r.Config, "egress_allow") {
		t.Fatalf("empty egress_allow not omitted from JSON: %q (err=%v)", r.Config, err)
	}

	// An unrelated update does not revalidate an existing stored egress_allow list.
	if err := store.SetRepoConfig(s.DB, repo, `{"egress_allow":["*.com"]}`); err != nil {
		t.Fatalf("seed legacy egress_allow: %v", err)
	}
	if _, err := UpdateRepoConfigChecked(s, 5, repo, func(rc *RepoConfig) error {
		rc.TimeoutMinutes = 10
		return nil
	}); err != nil {
		t.Fatalf("unrelated update failed on legacy egress_allow: %v", err)
	}
	if _, err := UpdateRepoConfigChecked(s, 6, repo, func(rc *RepoConfig) error {
		rc.EgressAllow = []string{"*.org"}
		return nil
	}); err == nil || !strings.Contains(err.Error(), "egress_allow") {
		t.Fatalf("updating egress_allow to invalid wildcard = %v, want egress_allow error", err)
	}
	if _, err := UpdateRepoConfigChecked(s, 7, repo, func(rc *RepoConfig) error {
		rc.EgressAllow = []string{}
		return nil
	}); err != nil {
		t.Fatalf("clearing legacy egress_allow failed: %v", err)
	}
	got, err = LoadRepoConfig(s.DB, repo)
	if err != nil || len(got.EgressAllow) != 0 || got.TimeoutMinutes != 10 {
		t.Fatalf("after clear, got %+v, %v; want empty EgressAllow and TimeoutMinutes=10", got, err)
	}
}

// The account lives in its own column: an ak from before accounts that
// rewrites the settings JSON keeps it, and settings it can't parse don't
// hide it.
func TestRepoAccountColumn(t *testing.T) {
	s := regStore(t)
	if _, err := UpdateRepoConfig(s, 7, "/src/r", func(rc *RepoConfig) { rc.Review, rc.Account = true, "bob" }); err != nil {
		t.Fatal(err)
	}
	r, err := store.RepoAt(s.DB, "/src/r")
	if err != nil || r.Account != "bob" || strings.Contains(r.Config, "account") {
		t.Fatalf("%+v %v", r, err)
	}
	// What an older ak's UpdateRepoConfig writes back.
	store.SetRepoConfig(s.DB, "/src/r", `{"review":true,"no_checks":true}`)
	if c, err := LoadRepoConfig(s.DB, "/src/r"); err != nil || c.Account != "bob" || !c.NoChecks {
		t.Fatalf("%+v %v", c, err)
	}
	if c, err := UpdateRepoConfig(s, 7, "/src/r", func(rc *RepoConfig) { rc.NoChecks = false }); err != nil || c.Account != "bob" {
		t.Fatalf("%+v %v", c, err)
	}
	store.SetRepoConfig(s.DB, "/src/r", "{")
	if r, err := store.RepoAt(s.DB, "/src/r"); err != nil || r.Account != "bob" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := UpdateRepoConfig(s, 7, "/src/r", func(rc *RepoConfig) { rc.Account = "" }); err == nil {
		t.Fatal("cleared through settings it can't parse")
	}
	if err := SetRepoAccount(s.DB, "/src/r", ""); err != nil {
		t.Fatal(err)
	}
	if r, err := store.RepoAt(s.DB, "/src/r"); err != nil || r.Account != "" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestRunChecks(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "run", CheckLog)
	t.Setenv("GIT_DIR", "/nonexistent") // must not reach the checks

	res, err := RunChecks(context.Background(), dir, []string{"echo one", `test -z "$GIT_DIR" && test "$CI" = true && pwd`},
		log, time.Minute)
	if err != nil || !res.Passed || res.Log != log {
		t.Fatalf("%+v %v", res, err)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "$ echo one\none\n") || !strings.Contains(string(b), dir) {
		t.Fatalf("log:\n%s", b)
	}

	res, err = RunChecks(context.Background(), dir, []string{"true", "seq 1 200; echo boom >&2; exit 3", "touch never"},
		log, time.Minute)
	if err != nil || res.Passed || res.Command != "seq 1 200; echo boom >&2; exit 3" || res.Exit != 3 {
		t.Fatalf("%+v %v", res, err)
	}
	if lines := strings.Split(res.Tail, "\n"); len(lines) != tailLines || lines[len(lines)-1] != "boom" || lines[0] != "142" {
		t.Fatalf("tail %q", res.Tail)
	}
	if exists(filepath.Join(dir, "never")) {
		t.Fatal("ran past the failure")
	}
	if !strings.Contains(res.Summary(), "failed with exit 3") || !strings.Contains(res.Feedback(), "boom") {
		t.Fatalf("%s\n%s", res.Summary(), res.Feedback())
	}

	// The timeout kills the whole group, including a child holding the output open.
	start := time.Now()
	res, err = RunChecks(context.Background(), dir, []string{"echo started; (sleep 30; touch late) & sleep 30"}, log, time.Second)
	if err != nil || res.Passed || !res.TimedOut || time.Since(start) > 15*time.Second {
		t.Fatalf("%+v %v after %v", res, err, time.Since(start))
	}
	if !strings.Contains(res.Summary(), "timed out") || !strings.Contains(res.Feedback(), "time limit") {
		t.Fatalf("%s\n%s", res.Summary(), res.Feedback())
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	if _, err := RunChecks(ctx, dir, []string{"sleep 30"}, log, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

// Checks get a short TMPDIR of their own, removed when they end, so tmux
// sockets fit in sun_path. A long inherited TMPDIR gives way to /tmp, and a
// short one is kept as the parent.
func TestRunChecksTMPDIR(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	long := filepath.Join(t.TempDir(), strings.Repeat("x", 60))
	short, err := os.MkdirTemp("/tmp", "akt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AK_TMP_PROBE", "kept")
	// The read-only dir stands in for the Go module cache.
	const leave = `mkdir -p "$TMPDIR/ro/d" && touch "$TMPDIR/ro/d/f" && chmod -R a-w "$TMPDIR/ro"; echo "tmp=$TMPDIR"`
	for _, c := range []struct {
		tmpdir, parent, cmd string
		timeout             time.Duration
	}{
		{long, "/tmp", `test "$AK_TMP_PROBE" = kept && ` + leave, time.Minute},
		{long, "/tmp", leave + "; exit 1", time.Minute},
		// Long enough for the setup and echo to run on a loaded host.
		{long, "/tmp", leave + "; sleep 30", 5 * time.Second},
		{short, short, leave, time.Minute},
	} {
		t.Setenv("TMPDIR", c.tmpdir)
		log := filepath.Join(t.TempDir(), "run", CheckLog)
		res, err := RunChecks(context.Background(), dir, []string{c.cmd}, log, c.timeout)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(log)
		_, rest, ok := strings.Cut(string(b), "\ntmp=")
		tmp, _, _ := strings.Cut(rest, "\n")
		if !ok || filepath.Dir(tmp) != c.parent || !strings.HasPrefix(filepath.Base(tmp), "ak-chk-") {
			t.Fatalf("%+v TMPDIR %q, want under %s, log:\n%s", res, tmp, c.parent, b)
		}
		if exists(tmp) || exists(filepath.Join(filepath.Dir(log), CheckTmp)) {
			t.Fatalf("%s left behind after %+v", tmp, res)
		}
		if os.Getenv("TMPDIR") != c.tmpdir {
			t.Fatal("supervisor's TMPDIR changed")
		}
	}
}

// A TMPDIR a crash left behind is removed with the leftover checks, but only
// one named and placed as the checks' own are.
func TestKillLeftoverChecksTmp(t *testing.T) {
	run := t.TempDir()
	pid := filepath.Join(run, CheckPID)
	for _, c := range []struct {
		dir  string
		gone bool
	}{
		{"/tmp/ak-chk-", true},
		{"/tmp/akt-", false},
	} {
		d, err := os.MkdirTemp("/tmp", filepath.Base(c.dir))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(d) })
		os.WriteFile(filepath.Join(d, "f"), nil, 0o400)
		os.WriteFile(filepath.Join(run, CheckTmp), []byte(d+"\n"), 0o600)
		KillLeftoverChecks(pid)
		if exists(d) == c.gone || exists(filepath.Join(run, CheckTmp)) {
			t.Fatalf("%s: exists %v, want gone %v", d, exists(d), c.gone)
		}
	}
}

// A command that passes but leaves a child running passes at once, and the
// child is killed. A program missing from PATH is marked so, and a script in
// the repo that cannot run is the worker's.
func TestRunChecksLeftovers(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "run", CheckLog)
	start := time.Now()
	res, err := RunChecks(context.Background(), dir, []string{"(sleep 2; touch late) & echo started"}, log, time.Minute)
	if err != nil || !res.Passed || time.Since(start) > 2*time.Second {
		t.Fatalf("%+v %v after %v", res, err, time.Since(start))
	}
	time.Sleep(3 * time.Second)
	if exists(filepath.Join(dir, "late")) {
		t.Fatal("background child outlived its check")
	}
	if exists(filepath.Join(filepath.Dir(log), CheckPID)) {
		t.Fatal("pid file left")
	}

	for _, c := range []string{"no-such-command-ak test", "CI=1 no-such-command-ak"} {
		res, err = RunChecks(context.Background(), dir, []string{c}, log, time.Minute)
		if err != nil || res.Passed || res.Missing != "no-such-command-ak" ||
			!strings.Contains(res.Summary(), "no-such-command-ak is not on the supervisor's PATH") ||
			!strings.Contains(res.Feedback(), "could not run") {
			t.Fatalf("%s: %+v %v", c, res, err)
		}
	}
	os.WriteFile(filepath.Join(dir, "not-executable"), []byte("echo hi"), 0o600)
	os.WriteFile(filepath.Join(dir, "calls-missing"), []byte("#!/bin/sh\nno-such-command-ak\n"), 0o700)
	for _, c := range []string{"exit 2", "exit 127", "./not-executable", "./calls-missing", "sh -c no-such-command-ak", "./gone"} {
		res, _ = RunChecks(context.Background(), dir, []string{c}, log, time.Minute)
		if res.Passed || res.Missing != "" {
			t.Fatalf("%s: %+v", c, res)
		}
	}
}

// A check group recorded by a supervisor that died is killed, and a pid
// reused by another process is left alone.
func TestKillLeftoverChecks(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), CheckPID)
	cmd := exec.Command("/bin/sh", "-c", "sleep 60 & sleep 60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pg := cmd.Process.Pid
	defer syscall.Kill(-pg, syscall.SIGKILL)
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()

	os.WriteFile(pidPath, []byte(fmt.Sprintf("%d %s\n", pg, "another-start")), 0o600)
	KillLeftoverChecks(pidPath)
	if !proc.Alive(pg, proc.StartTime(pg)) || exists(pidPath) {
		t.Fatal("killed a group whose leader has another start time, or kept the file")
	}
	os.WriteFile(pidPath, []byte(fmt.Sprintf("%d %s\n", pg, proc.StartTime(pg))), 0o600)
	KillLeftoverChecks(pidPath)
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("leftover check still running")
	}
	// A killed member lingers until its new parent reaps it.
	for i := 0; syscall.Kill(-pg, 0) == nil; i++ {
		if i == 50 {
			t.Fatal("a process of the group is still there")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestParseCheckPID(t *testing.T) {
	for _, c := range []struct {
		in    string
		pg    int
		start string
		tag   string
		ok    bool
	}{
		{"12345 987654\nabc123\n", 12345, "987654", "abc123", true},
		{"12345 \nabc123\n", 12345, "", "abc123", true},
		{"12345 Fri Jan  1 13:08:40 2027\nabc123\n", 12345, "Fri Jan  1 13:08:40 2027", "abc123", true},
		{"12345 987654\n", 12345, "987654", "", true},
		{"12345 Fri Jan  1 13:08:40 2027\n", 12345, "Fri Jan  1 13:08:40 2027", "", true},
		{"12345 987654 abc123\n", 12345, "987654", "abc123", true},
		{"", 0, "", "", false},
		{"1 abc", 0, "", "", false},
		{"notapid abc", 0, "", "", false},
	} {
		pg, start, tag, ok := parseCheckPID([]byte(c.in))
		if pg != c.pg || start != c.start || tag != c.tag || ok != c.ok {
			t.Errorf("parseCheckPID(%q) = (%d, %q, %q, %v), want (%d, %q, %q, %v)",
				c.in, pg, start, tag, ok, c.pg, c.start, c.tag, c.ok)
		}
	}
}

func TestTailBuffer(t *testing.T) {
	tb := &tailBuffer{max: 10}
	tb.Write([]byte("aaaa\nbbbb\ncccc\ndddd\n"))
	if got := tb.lines(5); got != "cccc\ndddd" {
		t.Fatalf("%q", got)
	}
	if got := tb.lines(1); got != "dddd" {
		t.Fatalf("%q", got)
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// What the checks change, even a commit, is undone; ignored files stay. The
// checks' go commands get the lane's Go settings.
func TestRunLaneChecksRestores(t *testing.T) {
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOMAXPROCS", "")
	f := newFixture(t)
	wt := f.worktree(t, "c")
	commit(t, wt, ".gitignore", "cache/\n")
	head := commit(t, wt, "a.txt", "a\n")
	log := filepath.Join(t.TempDir(), CheckLog)
	res, err := RunLaneChecks(context.Background(), f.wt(wt), head, []string{
		"mkdir -p cache && touch cache/x out.txt && echo changed > a.txt",
		"git -c user.name=x -c user.email=x@x add -A && git -c user.name=x -c user.email=x@x commit -qm sneaky",
		"git init -q nested",
		`echo "go: GOFLAGS=$GOFLAGS GOMAXPROCS=$GOMAXPROCS"`,
	}, "", log, time.Minute, goenv.Settings{P: 4, Procs: 7})
	if err != nil || !res.Passed {
		t.Fatalf("%+v %v", res, err)
	}
	if got, _ := Head(f.wt(wt)); got != head {
		t.Fatalf("HEAD %s, want %s", got, head)
	}
	if d, _ := Dirty(f.wt(wt)); d != "" {
		t.Fatalf("dirty: %s", d)
	}
	if exists(filepath.Join(wt, "nested")) {
		t.Fatal("kept a repo the checks made")
	}
	if !exists(filepath.Join(wt, "cache", "x")) {
		t.Fatal("removed an ignored file")
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "the kernel reset the worktree to "+head) ||
		!strings.Contains(string(b), "go: GOFLAGS=-p=4 -mod=mod GOMAXPROCS=7\n") {
		t.Fatalf("log:\n%s", b)
	}
}

// Updates at once all land.
func TestUpdateRepoConfigConcurrent(t *testing.T) {
	s := regStore(t)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := UpdateRepoConfig(s, 1, fmt.Sprintf("/r%d", i), func(c *RepoConfig) { c.TimeoutMinutes = i + 1 }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	list, err := store.ListRepos(s.DB)
	if c, _ := LoadRepoConfig(s.DB, "/r7"); err != nil || len(list) != 20 || c.TimeoutMinutes != 8 {
		t.Fatalf("%d repos: %v", len(list), err)
	}
}

// A FIFO a worker leaves where a check file goes must not block Detect,
// which runs in the supervisor's tick.
func TestDetectFIFO(t *testing.T) {
	t.Cleanup(func() { lookPath = exec.LookPath })
	lookPath = func(f string) (string, error) { return f, nil }
	detect := func(name, dir string) {
		t.Helper()
		done := make(chan []string, 1)
		go func() { cmds, _, _ := Detect(dir); done <- cmds }()
		select {
		case cmds := <-done:
			if len(cmds) != 0 {
				t.Errorf("%s: %q", name, cmds)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: Detect blocked", name)
		}
	}
	for _, name := range []string{"Makefile", "package.json", "pyproject.toml"} {
		for _, writer := range []bool{false, true} {
			dir := t.TempDir()
			p := filepath.Join(dir, name)
			if err := syscall.Mkfifo(p, 0o644); err != nil {
				t.Fatal(err)
			}
			// With a writer, a read gets EAGAIN instead of EOF and waits.
			if writer {
				w, err := os.OpenFile(p, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer w.Close()
			}
			detect(fmt.Sprintf("%s (writer %v)", name, writer), dir)
		}
	}
	// A sparse 1 TiB file must not be read whole.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, "Makefile"), 1<<40); err != nil {
		t.Fatal(err)
	}
	detect("sparse Makefile", dir)
}

// A plan with no checks says the lane asks first, unless checks are off. A
// detected stack whose tool is missing fails the checks by name.
func TestPlanNoChecksAndMissingTool(t *testing.T) {
	if got := (Plan{Source: "none detected"}).Describe(); got != "no checks (none detected), so the lane asks the captain before it delivers" {
		t.Errorf("describe %q", got)
	}
	if got := (Plan{Source: "turned off for this repo", Off: true}).Describe(); got != "no checks (turned off for this repo)" {
		t.Errorf("describe %q", got)
	}
	m := MissingTool{File: "go.mod", Tool: "go", Commands: []string{"go vet ./...", "go test ./..."}}
	p := Plan{Checks: m.Commands, Source: "detected from go.mod", Missing: []MissingTool{m}}
	if got := p.Describe(); got != "go vet ./...; go test ./... (detected from go.mod); go.mod found but go is not on PATH, so its checks fail" {
		t.Errorf("describe %q", got)
	}
	log := filepath.Join(t.TempDir(), "run", CheckLog)
	r := m.Result(log)
	if r.Passed || r.Command != "go vet ./..." || r.Missing != "go" || r.Exit != 127 || r.Log != log ||
		r.Summary() != "check `go vet ./...` could not run: go is not on the supervisor's PATH; log "+log {
		t.Fatalf("result %+v: %s", r, r.Summary())
	}
	if b, err := os.ReadFile(log); err != nil || !strings.Contains(string(b), "go.mod found but go is not on PATH") {
		t.Fatalf("log %q: %v", b, err)
	}
}

func TestReviewPosting(t *testing.T) {
	if got := (RepoConfig{}).ReviewPosting(); got != ReviewPostAsk {
		t.Fatalf("no setting reads %q, want ask", got)
	}
	c := RepoConfig{ReviewPost: ReviewPostAuto}
	if c.ReviewPosting() != ReviewPostAuto || c.IsZero() {
		t.Fatalf("auto reads %q, zero %v", c.ReviewPosting(), c.IsZero())
	}
}
