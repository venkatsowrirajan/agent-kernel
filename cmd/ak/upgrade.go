package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// upgradeCmd is ak upgrade: move the plugin's build, the supervisor and the
// dashboard onto the newest agent-kernel source in one step.
func upgradeCmd(args []string) error {
	fs := flag.NewFlagSet("upgrade", flag.ExitOnError)
	dry := fs.Bool("n", false, "dry run: fetch the source and report what would change, including any schema migration, and change nothing else")
	force := fs.Bool("force", false, "upgrade while lanes are running or verifying (the restart keeps their workers, but a verify step may be cut short)")
	fs.Parse(args)
	if err := notInWorker("ak upgrade"); err != nil {
		return err
	}
	h := home()
	// AK_BIN naming one of the plugin's own builds, as the kernel sets it
	// for the processes it starts, pins nothing.
	if b := os.Getenv("AK_BIN"); b != "" && filepath.Dir(resolveBin(b)) != filepath.Join(h, "bin") {
		return fmt.Errorf("AK_BIN pins ak to %s, so there is no plugin build to upgrade; rebuild that ak yourself and run `ak supervise -restart` or stop and start the supervisor", b)
	}
	script := launcherScript()
	if script == "" {
		return errors.New("no agent-kernel plugin launcher found, so there is no plugin build to upgrade")
	}
	u := &upgrader{home: h, script: script, dryRun: *dry, force: *force, out: os.Stdout}
	return u.run()
}

type upgrader struct {
	home, script  string
	dryRun, force bool
	out           io.Writer
}

func (u *upgrader) printf(format string, a ...any) { fmt.Fprintf(u.out, format, a...) }

func (u *upgrader) run() error {
	db := supervisor.DBPath(u.home)
	have, busy, err := peekDB(db)
	if err != nil {
		return err
	}
	oldBin, _ := managedBuild(u.home)
	src, oldHead := readStamp(u.home)
	if src == "" {
		// No build yet: the launcher builds from the checkout it sits in.
		src = filepath.Clean(filepath.Join(filepath.Dir(u.script), "..", "..", ".."))
	}
	target, err := fetchSource(src)
	if err != nil {
		return err
	}
	want, err := sourceSchemaGen(src, target)
	if err != nil {
		return err
	}
	state := store.SchemaState{Have: have, Want: want}
	u.printf("source:   %s, build %s -> %s\n", src, short(oldHead), short(target))
	u.printf("schema:   %s\n", state)
	if len(busy) > 0 {
		u.printf("busy:     %s\n", strings.Join(busy, ", "))
	}
	if state.Newer() {
		return fmt.Errorf("ak.db is newer than the build from %s (%s); upgrading would run an older ak on it", src, state)
	}
	if u.dryRun {
		u.printf("dry run: nothing changed beyond fetching %s\n", src)
		return nil
	}
	if len(busy) > 0 && !u.force {
		return fmt.Errorf("lanes are running or verifying: %s; wait until they park or finish, or pass -force",
			strings.Join(busy, ", "))
	}

	backup := "none (no ak.db yet)"
	if isFile(db) {
		backup = db + fmt.Sprintf(".backup-%d", time.Now().Unix())
		if err := store.Backup(db, backup); err != nil {
			return fmt.Errorf("back up ak.db: %w", err)
		}
	}
	u.printf("backup:   %s\n", backup)
	if out, err := exec.Command("git", "-C", src, "merge", "--ff-only", "--quiet", target).CombinedOutput(); err != nil {
		return fmt.Errorf("fast-forward %s to %s: %v: %s", src, short(target), err, strings.TrimSpace(string(out)))
	}
	if s := captain.LauncherBuild(u.script, buildEnv(u.home), 15*time.Minute); s.Status == captain.StepYou {
		return fmt.Errorf("build: %s; %s", s.Detail, s.Fix)
	}
	newBin, err := managedBuild(u.home)
	if err != nil {
		return err
	}
	_, newHead := readStamp(u.home)

	pid, err := u.restartSupervisor(newBin)
	if err != nil {
		return fmt.Errorf("%w (backup: %s)", err, backup)
	}
	after, err := waitSchemaGen(db, want, time.Minute)
	if err != nil {
		return fmt.Errorf("the supervisor (pid %d) on %s did not stamp schema generation %d: %w (backup: %s)",
			pid, newBin, want, err, backup)
	}
	d := captain.DashStarter{Home: u.home, Bin: newBin}
	if err := dashControl("restart", nil, d, launch, u.out); err != nil {
		return fmt.Errorf("%w (backup: %s)", err, backup)
	}
	r, _ := d.Running()
	u.printf("\nupgraded:   %s (%s) -> %s (%s)\n", orNone(oldBin), short(oldHead), newBin, short(newHead))
	u.printf("schema:     %d -> %d\n", have, after)
	u.printf("backup:     %s\n", backup)
	u.printf("supervisor: pid %d\n", pid)
	u.printf("dash:       %s (pid %d)\n", orUnknown(r.Addr), r.PID)
	return nil
}

// restartSupervisor moves the running supervisor onto bin in place, which
// keeps its pid, environment and workers, or starts one when none runs. It
// returns the supervisor's pid.
func (u *upgrader) restartSupervisor(bin string) (int, error) {
	o := captain.Leader(u.home)
	if o == nil {
		pid, err := captain.Starter{Home: u.home, Bin: bin}.Ensure()
		if err != nil {
			return 0, fmt.Errorf("start a supervisor: %w", err)
		}
		u.printf("no supervisor was running; started pid %d with this shell's environment\n", pid)
		return pid, nil
	}
	if s, err := store.OpenPeek(supervisor.DBPath(u.home)); err == nil {
		r, _ := readyRecord(s.DB, o.PID)
		s.Close()
		if r != nil && r.Build == bin {
			u.printf("the supervisor (pid %d) already runs %s\n", o.PID, bin)
			return o.PID, nil
		}
	}
	if err := restartCmd(u.home, 2*time.Minute); err != nil {
		return 0, err
	}
	return o.PID, nil
}

// peekDB reads ak.db's schema generation and its busy lanes without
// upgrading it. A home with no ak.db yet has generation 0 and no lanes.
func peekDB(db string) (int, []string, error) {
	if !isFile(db) {
		return 0, nil, nil
	}
	s, err := store.OpenPeek(db)
	if err != nil {
		return 0, nil, err
	}
	defer s.Close()
	have, err := store.StoredSchemaGen(s.DB)
	if err != nil {
		return 0, nil, err
	}
	busy, err := store.BusyLanes(s.DB)
	return have, busy, err
}

// waitSchemaGen waits until ak.db's stamp reaches want and returns it.
func waitSchemaGen(db string, want int, wait time.Duration) (int, error) {
	deadline := time.Now().Add(wait)
	for {
		have, _, err := peekDB(db)
		if err == nil && have >= want {
			return have, nil
		}
		if time.Now().After(deadline) {
			if err == nil {
				err = fmt.Errorf("ak.db is at %d after %v", have, wait)
			}
			return have, err
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// stampLine is ak-mcp's ak.stamp for a build from a git checkout:
// "<source> <HEAD> <cksum of its status>".
var stampLine = regexp.MustCompile(`^(.+) ([0-9a-f]{40}) `)

// readStamp returns the source and commit the plugin's current build came
// from, "" for either it can't tell.
func readStamp(h string) (src, head string) {
	b, err := os.ReadFile(filepath.Join(h, "bin", "ak.stamp"))
	if err != nil {
		return "", ""
	}
	if m := stampLine.FindStringSubmatch(strings.TrimSpace(string(b))); m != nil {
		return m[1], m[2]
	}
	return "", ""
}

// fetchSource fetches src's upstream and returns the commit a fast-forward
// would reach: the upstream's head, or HEAD when there is no upstream. It
// fails when the checkout has commits of its own the upstream lacks.
func fetchSource(src string) (string, error) {
	git := func(args ...string) (string, error) {
		out, err := exec.Command("git", append([]string{"-C", src}, args...)...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s in %s: %v: %s", strings.Join(args, " "), src, err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if _, err := git("rev-parse", "--verify", "--quiet", "@{u}"); err != nil {
		return head, nil
	}
	if _, err := git("fetch", "--quiet"); err != nil {
		return "", err
	}
	up, err := git("rev-parse", "@{u}")
	if err != nil {
		return "", err
	}
	if _, err := git("merge-base", "--is-ancestor", "HEAD", up); err != nil {
		return "", fmt.Errorf("%s has commits its upstream lacks, so it can't fast-forward; reset it to its upstream or set AK_SRC", src)
	}
	return up, nil
}

var schemaGenConst = regexp.MustCompile(`(?m)^const SchemaGen = (\d+)$`)

// sourceSchemaGen is the store.SchemaGen of the source at commit.
func sourceSchemaGen(src, commit string) (int, error) {
	out, err := exec.Command("git", "-C", src, "show", commit+":internal/store/store.go").Output()
	if err != nil {
		return 0, fmt.Errorf("read internal/store/store.go at %s in %s: %w", short(commit), src, err)
	}
	m := schemaGenConst.FindSubmatch(out)
	if m == nil {
		return 0, fmt.Errorf("no SchemaGen in internal/store/store.go at %s in %s", short(commit), src)
	}
	return strconv.Atoi(string(m[1]))
}

func short(commit string) string {
	if commit == "" {
		return "unknown"
	}
	return commit[:min(12, len(commit))]
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// schemaCheck is doctor's schema check: ak.db's stored schema generation
// against this build's, read before anything opens it for writing. It fails
// only on a database a newer ak stamped. ok is false when there is no ak.db.
func schemaCheck(db string) (captain.Check, bool) {
	if !isFile(db) {
		return captain.Check{}, false
	}
	c := captain.Check{Name: "schema", Status: captain.Pass, Scope: captain.ScopeInfo}
	have, _, err := peekDB(db)
	if err != nil {
		c.Status, c.Detail = captain.Warn, "can't read ak.db's schema generation: "+err.Error()
		return c, true
	}
	st := store.SchemaState{Have: have, Want: store.SchemaGen}
	c.Detail = st.String()
	switch {
	case st.Newer():
		c.Status, c.Fix = captain.Fail, "use the newer ak: `ak upgrade` moves this one onto the newest source"
	case have < store.SchemaGen:
		c.Status, c.Fix = captain.Warn, "the next supervisor of this build migrates it; `ak upgrade` does that now"
	}
	return c, true
}

// buildEnv is the launcher's environment for a build into h/bin. Without
// AK_BIN, which would make the launcher skip the build.
func buildEnv(h string) []string {
	env := []string{"AK_HOME=" + h}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AK_BIN=") && !strings.HasPrefix(kv, "AK_HOME=") {
			env = append(env, kv)
		}
	}
	return env
}
