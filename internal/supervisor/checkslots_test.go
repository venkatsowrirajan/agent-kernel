package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

func held(t *slotTicket) bool {
	select {
	case <-t.ready:
		return true
	default:
		return false
	}
}

// The (n+1)th in line waits, and slots go first come, first served.
func TestCheckSlotsFirstComeFirstServed(t *testing.T) {
	s := newCheckSlots(2)
	a, b, c, d, e := s.join(), s.join(), s.join(), s.join(), s.join()
	if !held(a) || !held(b) || held(c) || held(d) || held(e) {
		t.Fatal("the first two should hold slots and the rest wait")
	}
	s.leave(d) // gives up its place in line
	s.leave(a)
	if !held(c) || held(e) {
		t.Fatal("the slot a freed should go to c, first in line")
	}
	f := s.join()
	s.leave(b)
	if !held(e) || held(f) {
		t.Fatal("the slot b freed should go to e, ahead of f")
	}
	s.leave(c)
	s.leave(e)
	s.leave(f)
	if g, h := s.join(), s.join(); !held(g) || !held(h) || held(s.join()) {
		t.Fatal("slots were lost or made")
	}
}

// Leaving from the middle of the line gives up only that place: it frees no
// slot for whoever is first.
func TestCheckSlotsLeaveFromLine(t *testing.T) {
	s := newCheckSlots(1)
	a, c, d := s.join(), s.join(), s.join()
	s.leave(d)
	if !held(a) || held(c) {
		t.Fatal("leaving from the line handed out a slot")
	}
	s.leave(a)
	if !held(c) {
		t.Fatal("c should hold the slot a freed")
	}
}

// gatedChecks makes the repo's one check record its worktree in started,
// then wait until release lists it.
func gatedChecks(t *testing.T, e *env) (started func() []string, release func(wt string)) {
	gate := t.TempDir()
	log, ok := filepath.Join(gate, "started"), filepath.Join(gate, "go")
	e.repoChecks(devlane.RepoConfig{Checks: []string{
		`echo "$PWD" >> ` + log + `; until grep -qx "$PWD" ` + ok + ` 2>/dev/null; do sleep 0.05; done`}})
	started = func() []string {
		b, _ := os.ReadFile(log)
		return strings.Fields(string(b))
	}
	release = func(wt string) {
		f, err := os.OpenFile(ok, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(wt + "\n")
		f.Close()
	}
	return started, release
}

// verifyLanes submits n lanes, one per second, and has each complete a
// commit, so their checks start on the next tick in that order.
func verifyLanes(e *env, n int) (ids, wts []string) {
	for i := range n {
		e.clk.Add(1) // lanes asking in the same tick go in submit order
		ids = append(ids, e.submit("task"))
		e.tick()
		r := e.launches(i + 1)
		wts = append(wts, r.Spec.Worktree)
		e.commit(r, "a.txt")
	}
	for _, r := range e.ad.Launches() {
		e.declare(r, worker.Declaration{Kind: worker.Complete})
	}
	return ids, wts
}

// Cancelling a lane whose checks wait for a slot returns at once, and gives
// up its place and its mark.
func TestChecksCancelWhileWaiting(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, func(c *Config) { c.MaxChecks = 1 })
	started, release := gatedChecks(t, e)
	ids, wts := verifyLanes(e, 2)
	e.tick()
	waitWithin(t, 30*time.Second, "the first checks to start", func() bool { return len(started()) == 1 })
	waitWithin(t, 30*time.Second, "the second to wait", func() bool { return activity(t, e, ids[1]) == "waiting for a check slot" })
	start := time.Now()
	if res := e.send(CmdCancel, ids[1], Command{}); !strings.HasPrefix(res, "cancelled") {
		t.Fatalf("cancel: %q", res)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("cancel took %v", d)
	}
	e.sv.checkSlots.mu.Lock()
	queued := len(e.sv.checkSlots.queue)
	e.sv.checkSlots.mu.Unlock()
	if l := e.want(ids[1], "cancelled"); l.CheckWait != 0 || queued != 0 {
		t.Fatalf("check_wait %d, %d still in line", l.CheckWait, queued)
	}
	release(wts[0])
	e.waitChecks()
	e.tick()
	e.want(ids[0], "done")
}

// A wait mark left by a supervisor that died is cleared when the checks
// start, so the lane doesn't read as waiting while they run.
func TestChecksStaleWaitCleared(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, func(c *Config) { c.MaxChecks = 1 })
	started, release := gatedChecks(t, e)
	ids, wts := verifyLanes(e, 1)
	e.tick()
	waitWithin(t, 30*time.Second, "the checks to start", func() bool { return len(started()) == 1 })
	e.sv.Close()
	s, err := store.Open(DBPath(e.cfg.Home))
	if err != nil {
		t.Fatal(err)
	}
	l, _ := store.GetLane(s.DB, ids[0])
	if err := store.SetCheckWait(s.DB, ids[0], l.VerifyRound); err != nil {
		t.Fatal(err)
	}
	s.Close()
	e.open()
	e.tick()
	waitWithin(t, 30*time.Second, "the checks to start again", func() bool { return len(started()) == 2 })
	if a := activity(t, e, ids[0]); a != "running checks" {
		t.Fatalf("activity %q", a)
	}
	release(wts[0])
	e.waitChecks()
	e.tick()
	e.want(ids[0], "done")
}

// commitPath commits file, which may be in a directory, in worktree wt.
func (e *env) commitPath(wt, file string) {
	e.t.Helper()
	p := filepath.Join(wt, file)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	os.WriteFile(p, []byte(file+"\n"), 0o644)
	git(e.t, wt, "add", ".")
	git(e.t, wt, "commit", "-qm", "add "+file)
}

func activity(t *testing.T, e *env, id string) string {
	t.Helper()
	views, err := Status(e.sv.S, e.clk.Now(), DefaultBusyStale)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range views {
		if v.ID == id {
			return v.Activity
		}
	}
	t.Fatalf("no lane %s", id)
	return ""
}

// With one check slot, the second and third lanes' checks wait their turn,
// say so, and start in the order the lanes asked as the slot frees.
func TestChecksWaitForASlot(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, func(c *Config) { c.MaxChecks = 1 })
	started, release := gatedChecks(t, e)
	ids, wts := verifyLanes(e, 3)
	e.tick()
	for i, id := range ids {
		waitWithin(t, 30*time.Second, "lane "+id+"'s checks to start", func() bool { return len(started()) == i+1 })
		if got := started()[i]; got != wts[i] {
			t.Fatalf("check %d ran in %s, want lane %s's worktree %s", i+1, got, id, wts[i])
		}
		if a := activity(t, e, id); a != "running checks" {
			t.Fatalf("lane %s: activity %q", id, a)
		}
		for _, later := range ids[i+1:] {
			waitWithin(t, 30*time.Second, "lane "+later+" to wait for a slot", func() bool { return activity(t, e, later) == "waiting for a check slot" })
		}
		time.Sleep(100 * time.Millisecond)
		if n := len(started()); n != i+1 {
			t.Fatalf("%d checks running, want at most 1", n-i)
		}
		release(wts[i])
	}
	e.waitChecks()
	e.tick()
	for _, id := range ids {
		if l := e.want(id, "done"); l.CheckWait != 0 {
			t.Fatalf("lane %s still marked waiting: %+v", id, l)
		}
	}
}

// A lane that changes only docs paths skips the repo's test checks and
// still runs the rest, and its pass says so and counts only under the same
// docs settings. A mixed change, a docs-like path left out with !, or code
// renamed into docs runs them all.
func TestChecksSkipTestsOnDocsOnly(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	plan := devlane.Plan{Checks: []string{"echo vet", "echo unit tests"}, TestChecks: []string{"echo unit tests"},
		DocsPaths: []string{"docs/**", "*.md", "!internal/**"}}
	e.repoChecks(devlane.RepoConfig{Checks: plan.Checks, TestChecks: plan.TestChecks, DocsPaths: plan.DocsPaths})
	narrowed := plan
	narrowed.DocsPaths = []string{"docs/**"}
	cases := []struct {
		name   string
		files  []string
		rename string // README, moved here
		skip   bool
	}{
		{"docs only", []string{"docs/guide.md", "README.md"}, "", true},
		{"mixed", []string{"docs/guide.md", "main.go"}, "", false},
		{"excluded path", []string{"internal/notes.md"}, "", false},
		{"code renamed into docs", nil, "docs/README.md", false},
	}
	for i, c := range cases {
		id := e.submit(c.name)
		e.tick()
		r := e.launches(i + 1)
		if !strings.Contains(r.Spec.Prompt, "## Kernel checks") || !strings.Contains(r.Spec.Prompt, "- `echo unit tests`") ||
			!strings.Contains(r.Spec.Prompt, "the kernel skips `echo unit tests`") {
			t.Fatalf("%s: the brief doesn't list the checks:\n%s", c.name, r.Spec.Prompt)
		}
		for _, f := range c.files {
			e.commitPath(r.Spec.Worktree, f)
		}
		if c.rename != "" {
			os.MkdirAll(filepath.Join(r.Spec.Worktree, filepath.Dir(c.rename)), 0o755)
			git(t, r.Spec.Worktree, "mv", "README", c.rename)
			git(t, r.Spec.Worktree, "commit", "-qm", "move README")
		}
		e.declare(r, worker.Declaration{Kind: worker.Complete})
		e.tick()
		e.waitChecks()
		e.tick()
		l := e.want(id, "done")
		head := git(t, l.Worktree, "rev-parse", "HEAD")
		if !ChecksPassed(l, plan, head) || ChecksPassed(l, narrowed, head) || l.CheckedHead == CheckKey(head, plan.Checks) {
			t.Fatalf("%s: checked %q", c.name, l.CheckedHead)
		}
		if got := e.audited(id, "checks_passed", "test checks skipped on a docs-only change (echo unit tests)"); got != c.skip {
			t.Fatalf("%s: the checks_passed audit says skipped: %v", c.name, got)
		}
		b, err := os.ReadFile(filepath.Join(RunDir(e.cfg.Home, id, 1), devlane.CheckLog))
		if err != nil {
			t.Fatal(err)
		}
		log := string(b)
		ranTests := strings.Contains(log, "$ echo unit tests")
		if !strings.Contains(log, "$ echo vet") || ranTests == c.skip ||
			strings.Contains(log, "docs_paths") != c.skip {
			t.Fatalf("%s: checks.log:\n%s", c.name, log)
		}
	}
}
