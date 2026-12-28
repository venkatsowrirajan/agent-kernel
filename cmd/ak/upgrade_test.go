package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// upgradeKit is a kernel home whose plugin build came from src, a clone
// whose upstream has moved on to a source of schema generation upstreamGen.
type upgradeKit struct {
	home, src, head, upstream string
	script                    string // a stub of the plugin's launcher; see stubLauncher
	restarted, dashed         []string
}

// stubLauncher stands in for ak-mcp --ensure-build: it records the AK_SRC
// and AK_BIN it got, "builds" a new ak, and stamps it as built from AK_SRC
// (or STUB_BUILD_SRC) at that checkout's HEAD, as the real one does.
const stubLauncher = `#!/usr/bin/env bash
[ "$1" = --ensure-build ] || exit 2
bindir=$AK_HOME/bin
printf 'AK_SRC=%s AK_BIN=%s\n' "${AK_SRC:-}" "${AK_BIN:-}" > "$bindir/launcher.env"
src=${STUB_BUILD_SRC:-$AK_SRC}
out=$bindir/ak.$$
printf '#!/bin/sh\n' > "$out" && chmod +x "$out"
ln -sf "${out##*/}" "$bindir/ak"
printf '%s %s 4294967295 0\n' "$src" "$(git -C "$src" rev-parse HEAD)" > "$bindir/ak.stamp"
printf 'fixed\tbuilt %s\t\n' "$out"
`

func newUpgradeKit(t *testing.T, upstreamGen int) *upgradeKit {
	t.Helper()
	t.Setenv("AK_SRC", "")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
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
	k := &upgradeKit{home: filepath.Join(dir, "home"), src: filepath.Join(dir, "src"),
		script: filepath.Join(dir, "plugin", "scripts", "ak-mcp")}
	if err := os.MkdirAll(filepath.Dir(k.script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(k.script, []byte(stubLauncher), 0o700); err != nil {
		t.Fatal(err)
	}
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
	return k.upgrade(dryRun, false, true)
}

// upgrade runs ak upgrade with stubs for the supervisor restart, which
// stamps the upstream's schema generation as a new supervisor would unless
// stamp is false, and for the dash restart.
func (k *upgradeKit) upgrade(dryRun, force, stamp bool) (string, error) {
	var out bytes.Buffer
	u := &upgrader{home: k.home, script: k.script, dryRun: dryRun, force: force, out: &out,
		schemaWait: time.Second}
	u.restart = func(bin string) (int, error) {
		k.restarted = append(k.restarted, bin)
		if stamp {
			s, err := store.Open(supervisor.DBPath(k.home))
			if err != nil {
				return 0, err
			}
			defer s.Close()
			_, err = s.DB.Exec(`UPDATE meta SET value = ? WHERE key = ?`, store.SchemaGen+1, store.SchemaGenMeta)
			return 4242, err
		}
		return 4242, nil
	}
	u.dash = func(bin string) (string, int, error) {
		k.dashed = append(k.dashed, bin)
		return "127.0.0.1:9999", 77, nil
	}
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

// doctor reports an older ak.db as needing a migration and leaves it as it
// was: none of its reads may upgrade it under the supervisor that runs it.
func TestDoctorLeavesOlderSchema(t *testing.T) {
	fakes, _ := filepath.Abs("../../demo")
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	db := supervisor.DBPath(home)
	s, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE meta SET value = ? WHERE key = ?`, store.SchemaGen-1, store.SchemaGenMeta); err != nil {
		t.Fatal(err)
	}
	s.Close()
	env := []string{"AK_HOME=" + home, "AK_CLAUDE=" + fakes + "/fake-claude", "AK_GH=" + fakes + "/fake-gh",
		"ANTHROPIC_API_KEY=", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
	out, errOut, _ := ak(t, env, "", "doctor")
	if want := fmt.Sprintf("migration needed (%d -> %d)", store.SchemaGen-1, store.SchemaGen); !strings.Contains(out, want) {
		t.Errorf("doctor doesn't say %q:\n%s%s", want, out, errOut)
	}
	p, err := store.OpenPeek(db)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if have, err := store.StoredSchemaGen(p.DB); err != nil || have != store.SchemaGen-1 {
		t.Fatalf("after doctor ak.db is at %d (%v), want %d left alone", have, err, store.SchemaGen-1)
	}
}

// The whole upgrade: back up, fast-forward, build from that checkout,
// restart the supervisor, wait for its schema stamp, restart the dash, and
// say so in the summary.
func TestUpgrade(t *testing.T) {
	k := newUpgradeKit(t, store.SchemaGen+1)
	t.Setenv("AK_BIN", "/elsewhere/ak") // the build must not see it
	out, err := k.upgrade(false, false, true)
	if err != nil {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	if head, _ := exec.Command("git", "-C", k.src, "rev-parse", "HEAD").Output(); strings.TrimSpace(string(head)) != k.upstream {
		t.Errorf("the checkout is at %s, want the upstream %s", head, k.upstream)
	}
	if env, _ := os.ReadFile(filepath.Join(k.home, "bin", "launcher.env")); string(env) != "AK_SRC="+k.src+" AK_BIN=\n" {
		t.Errorf("the launcher got %q, want AK_SRC=%s and no AK_BIN", env, k.src)
	}
	if src, head := readStamp(k.home); src != k.src || head != k.upstream {
		t.Errorf("ak.stamp names %s at %s, want %s at %s", src, head, k.src, k.upstream)
	}
	backups, _ := filepath.Glob(supervisor.DBPath(k.home) + ".backup-*")
	if len(backups) != 1 {
		t.Fatalf("backups: %v, want one", backups)
	}
	if have, _, err := peekDB(backups[0]); err != nil || have != store.SchemaGen {
		t.Errorf("the backup is at schema generation %d (%v), want %d, from before the upgrade", have, err, store.SchemaGen)
	}
	newBin, err := managedBuild(k.home)
	if err != nil {
		t.Fatal(err)
	}
	if len(k.restarted) != 1 || k.restarted[0] != newBin || len(k.dashed) != 1 || k.dashed[0] != newBin {
		t.Errorf("restarted %v and dash %v, want each once on %s", k.restarted, k.dashed, newBin)
	}
	for _, want := range []string{
		fmt.Sprintf("schema:   migration needed (%d -> %d)", store.SchemaGen, store.SchemaGen+1),
		"backup:   " + backups[0],
		fmt.Sprintf("upgraded:   none (%s) -> %s (%s)", short(k.head), newBin, short(k.upstream)),
		fmt.Sprintf("schema:     %d -> %d", store.SchemaGen, store.SchemaGen+1),
		"backup:     " + backups[0],
		"supervisor: pid 4242",
		"dash:       127.0.0.1:9999 (pid 77)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestUpgradeForce(t *testing.T) {
	k := newUpgradeKit(t, store.SchemaGen+1)
	k.addLane(t, "l1", "running")
	out, err := k.upgrade(false, true, true)
	if err != nil {
		t.Fatalf("forced upgrade: %v\n%s", err, out)
	}
	if !strings.Contains(out, "busy:     l1 (running)") || !strings.Contains(out, "supervisor: pid 4242") || len(k.restarted) != 1 {
		t.Errorf("a forced upgrade with l1 running didn't go through:\n%s", out)
	}
}

// A supervisor that comes back without stamping the new schema fails the
// upgrade, naming the backup.
func TestUpgradeSchemaNotStamped(t *testing.T) {
	k := newUpgradeKit(t, store.SchemaGen+1)
	out, err := k.upgrade(false, false, false)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("did not stamp schema generation %d", store.SchemaGen+1)) ||
		!strings.Contains(err.Error(), "(backup: "+supervisor.DBPath(k.home)+".backup-") {
		t.Fatalf("err = %v, want a failure naming the schema generation and the backup\n%s", err, out)
	}
	if len(k.dashed) != 0 {
		t.Errorf("the dash restarted after the failure")
	}
}

// AK_SRC names the checkout the launcher builds from, so the upgrade
// fast-forwards that one, and a build from anywhere else fails it.
func TestUpgradeSource(t *testing.T) {
	k := newUpgradeKit(t, store.SchemaGen+1)
	t.Setenv("AK_SRC", filepath.Join(k.src, "..", "elsewhere"))
	if _, err := k.upgrade(true, false, true); err == nil || !strings.Contains(err.Error(), "elsewhere") {
		t.Errorf("err = %v, want the upgrade to look in AK_SRC", err)
	}
	t.Setenv("AK_SRC", "")
	other := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", k.src, other).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	t.Setenv("STUB_BUILD_SRC", other)
	out, err := k.upgrade(false, false, true)
	if err == nil || !strings.Contains(err.Error(), "the launcher built") || len(k.restarted) != 0 {
		t.Fatalf("err = %v, want a refusal of a build from %s\n%s", err, other, out)
	}
}
