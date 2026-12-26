package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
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
	gate := t.TempDir()
	started, release := filepath.Join(gate, "started"), filepath.Join(gate, "go")
	e.repoChecks(devlane.RepoConfig{Checks: []string{
		`echo "$PWD" >> ` + started + `; until grep -qx "$PWD" ` + release + ` 2>/dev/null; do sleep 0.05; done`}})
	var ids []string
	wts := map[string]string{}
	for i := range 3 {
		e.clk.Add(1) // lanes asking in the same tick go in submit order
		ids = append(ids, e.submit("task"))
		e.tick()
		r := e.launches(i + 1)
		wts[ids[i]] = r.Spec.Worktree
		e.commit(r, "a.txt")
	}
	for i, r := range e.ad.Launches() {
		e.declare(r, worker.Declaration{Kind: worker.Complete, Note: ids[i]})
	}
	e.tick()
	startedOrder := func() []string {
		b, _ := os.ReadFile(started)
		return strings.Fields(string(b))
	}
	for i, id := range ids {
		waitWithin(t, 30*time.Second, "lane "+id+"'s checks to start", func() bool { return len(startedOrder()) == i+1 })
		if got := startedOrder()[i]; got != wts[id] {
			t.Fatalf("check %d ran in %s, want lane %s's worktree %s", i+1, got, id, wts[id])
		}
		if a := activity(t, e, id); a != "running checks" {
			t.Fatalf("lane %s: activity %q", id, a)
		}
		for _, later := range ids[i+1:] {
			waitWithin(t, 30*time.Second, "lane "+later+" to wait for a slot", func() bool { return activity(t, e, later) == "waiting for a check slot" })
		}
		time.Sleep(100 * time.Millisecond)
		if n := len(startedOrder()); n != i+1 {
			t.Fatalf("%d checks running, want at most 1", n-i)
		}
		f, err := os.OpenFile(release, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(wts[id] + "\n")
		f.Close()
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
// still runs the rest. A mixed change, or a docs-like path left out with !,
// runs them all.
func TestChecksSkipTestsOnDocsOnly(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	checks := []string{"echo vet", "echo unit tests"}
	e.repoChecks(devlane.RepoConfig{Checks: checks, TestChecks: []string{"echo unit tests"},
		DocsPaths: []string{"docs/**", "*.md", "!internal/**"}})
	cases := []struct {
		name  string
		files []string
		skip  bool
	}{
		{"docs only", []string{"docs/guide.md", "README.md"}, true},
		{"mixed", []string{"docs/guide.md", "main.go"}, false},
		{"excluded path", []string{"internal/notes.md"}, false},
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
		e.declare(r, worker.Declaration{Kind: worker.Complete})
		e.tick()
		e.waitChecks()
		e.tick()
		l := e.want(id, "done")
		head := git(t, l.Worktree, "rev-parse", "HEAD")
		if l.CheckedHead != CheckKey(head, checks) {
			t.Fatalf("%s: checked %q", c.name, l.CheckedHead)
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
