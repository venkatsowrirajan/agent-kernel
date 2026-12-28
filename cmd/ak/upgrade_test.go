package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// upgradeKit is a kernel home whose plugin build came from src, a clone
// whose upstream has moved on to a source of schema generation upstreamGen.
type upgradeKit struct {
	home, src, head, upstream string
}

func newUpgradeKit(t *testing.T, upstreamGen int) *upgradeKit {
	t.Helper()
	dir := t.TempDir()
	git := func(d string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", d, "-c", "user.name=t", "-c", "user.email=t@example.invalid",
			"-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	writeGen := func(d string, gen int) {
		t.Helper()
		p := filepath.Join(d, "internal", "store", "store.go")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, fmt.Appendf(nil, "package store\n\nconst SchemaGen = %d\n", gen), 0o644); err != nil {
			t.Fatal(err)
		}
		git(d, "add", "-A")
		git(d, "commit", "-q", "--allow-empty", "-m", fmt.Sprint("gen ", gen))
	}
	origin := filepath.Join(dir, "origin")
	git(dir, "init", "-q", "-b", "main", origin)
	writeGen(origin, store.SchemaGen)
	k := &upgradeKit{home: filepath.Join(dir, "home"), src: filepath.Join(dir, "src")}
	git(dir, "clone", "-q", origin, k.src)
	k.head = git(k.src, "rev-parse", "HEAD")
	writeGen(origin, upstreamGen)
	k.upstream = git(origin, "rev-parse", "HEAD")

	stamp := filepath.Join(k.home, "bin", "ak.stamp")
	if err := os.MkdirAll(filepath.Dir(stamp), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(supervisor.DBPath(k.home))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := os.WriteFile(stamp, []byte(k.src+" "+k.head+" 4294967295 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return k
}

func (k *upgradeKit) run(dryRun bool) (string, error) {
	var out bytes.Buffer
	u := &upgrader{home: k.home, script: filepath.Join(k.src, "plugins", "agent-kernel", "scripts", "ak-mcp"),
		dryRun: dryRun, out: &out}
	err := u.run()
	return out.String(), err
}

// addLane puts a lane in state into the kit's database.
func (k *upgradeKit) addLane(t *testing.T, id, state string) {
	t.Helper()
	s, err := store.Open(supervisor.DBPath(k.home))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := store.InsertLane(s.DB, &store.Lane{ID: id, State: state, WorktreeState: "none"}); err != nil {
		t.Fatal(err)
	}
}

// unchanged fails unless the upgrade left the checkout and the home as they
// were: the checkout's HEAD where it was and no backup beside ak.db.
func (k *upgradeKit) unchanged(t *testing.T) {
	t.Helper()
	out, err := exec.Command("git", "-C", k.src, "rev-parse", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(out)) != k.head {
		t.Fatalf("the checkout moved to %s (%v), want %s", out, err, k.head)
	}
	if m, _ := filepath.Glob(supervisor.DBPath(k.home) + ".backup-*"); len(m) > 0 {
		t.Fatalf("backups written: %v", m)
	}
}

func TestUpgradeDryRun(t *testing.T) {
	k := newUpgradeKit(t, store.SchemaGen+1)
	k.addLane(t, "l1", "running")
	out, err := k.run(true)
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	for _, want := range []string{
		fmt.Sprintf("build %s -> %s", short(k.head), short(k.upstream)),
		fmt.Sprintf("migration needed (%d -> %d)", store.SchemaGen, store.SchemaGen+1),
		"busy:     l1 (running)",
		"dry run: nothing changed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run output lacks %q:\n%s", want, out)
		}
	}
	k.unchanged(t)
}

func TestUpgradeRefusesBusyLanes(t *testing.T) {
	k := newUpgradeKit(t, store.SchemaGen)
	k.addLane(t, "l1", "running")
	k.addLane(t, "l2", "verifying")
	k.addLane(t, "l3", "parked")
	out, err := k.run(false)
	if err == nil || !strings.Contains(err.Error(), "l1 (running), l2 (verifying); wait") ||
		!strings.Contains(err.Error(), "-force") {
		t.Fatalf("err = %v, want a refusal naming l1 and l2 and -force\n%s", err, out)
	}
	if !strings.Contains(out, fmt.Sprintf("up to date (schema generation %d)", store.SchemaGen)) {
		t.Errorf("output lacks the schema check:\n%s", out)
	}
	k.unchanged(t)
}

func TestUpgradeRefusesNewerDatabase(t *testing.T) {
	k := newUpgradeKit(t, store.SchemaGen-1)
	out, err := k.run(false)
	if err == nil || !strings.Contains(err.Error(), "database is newer than this build") {
		t.Fatalf("err = %v, want a refusal for a newer database\n%s", err, out)
	}
	k.unchanged(t)
}

// The upgrade reads a candidate's SchemaGen from its store.go, so the
// pattern must match the real declaration.
func TestSourceSchemaGenMatchesStore(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "store", "store.go"))
	if err != nil {
		t.Fatal(err)
	}
	m := schemaGenConst.FindSubmatch(b)
	if m == nil || string(m[1]) != fmt.Sprint(store.SchemaGen) {
		t.Fatalf("schemaGenConst found %q in store.go, want %d", m, store.SchemaGen)
	}
}

func TestDoctorSchemaCheck(t *testing.T) {
	db := filepath.Join(t.TempDir(), "ak.db")
	if _, ok := schemaCheck(db); ok {
		t.Fatal("a check for a missing ak.db")
	}
	s, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tc := range []struct {
		stamp        int
		status, want string
	}{
		{store.SchemaGen, captain.Pass, "up to date"},
		{store.SchemaGen - 1, captain.Warn, "migration needed"},
		{store.SchemaGen + 1, captain.Fail, "database is newer than this build"},
	} {
		if _, err := s.DB.Exec(`UPDATE meta SET value = ? WHERE key = ?`, tc.stamp, store.SchemaGenMeta); err != nil {
			t.Fatal(err)
		}
		c, ok := schemaCheck(db)
		if !ok || c.Status != tc.status || !strings.HasPrefix(c.Detail, tc.want) {
			t.Errorf("stamp %d: check = %+v, want %s %q", tc.stamp, c, tc.status, tc.want)
		}
	}
}
