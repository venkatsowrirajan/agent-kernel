package supervisor

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

const mergePR = "https://github.com/o/r/pull/7"

// mergeLane stores a followed lane on PR 7 of repo at head, a settled read
// of the PR showing it open with green CI, and a typed review verdict at
// head that saw base reviewed.
func mergeLane(t *testing.T, q store.Q, repo, head, reviewed string, clean bool) *store.Lane {
	t.Helper()
	l := &store.Lane{ID: "ldev", Pack: lane.KindDev, Title: "dev", Repo: repo, Branch: "ak/ldev", BaseBranch: "main",
		PRURL: mergePR, Delivery: devlane.DeliverPR, State: string(lane.Following), CreatedAt: 1, UpdatedAt: 1}
	if err := store.InsertLane(q, l); err != nil {
		t.Fatal(err)
	}
	mergeRead(t, q, head, "OPEN")
	v := store.PRVerdict{Schema: 1, HeadSHA: head, BaseSHA: reviewed, Verdict: "approve", Intent: "stated",
		Risk: &store.PRRisk{Level: "low", Reason: "r"}, Findings: []store.PRFinding{},
		Coverage: &store.PRCoverage{Reviewed: []string{"x"}, Unreviewed: []string{}}}
	if !clean {
		v.Verdict = "request_changes"
	}
	if err := store.SavePRVerdict(q, "ldev-p1", repo, 7, head, v, 10); err != nil {
		t.Fatal(err)
	}
	return l
}

// mergeRead stores a settled read of PR 7 at head in state, with a push run
// on the lane's branch that passed.
func mergeRead(t *testing.T, q store.Q, head, state string) {
	t.Helper()
	st := devlane.PRStatus{State: state, Head: head, Branch: "ak/ldev", Base: "main", RequiredKnown: true,
		Runs: []devlane.CIRun{{ID: 1, Name: "ci", Event: "push", Branch: "ak/ldev", Result: devlane.CIPass}}}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveForgePR(q, &store.ForgePR{LaneID: "ldev", PRURL: mergePR, Status: string(b), ReadAt: 500,
		NextAt: 900, StableHead: head, StableAt: 400}); err != nil {
		t.Fatal(err)
	}
}

// TestMergeCandidates checks which followed PRs a base move would re-check:
// only an open PR whose settled head has green CI and a clean verdict.
func TestMergeCandidates(t *testing.T) {
	for _, c := range []struct {
		name  string
		clean bool
		edit  func(t *testing.T, q store.Q)
		want  bool
	}{
		{name: "clean verdict, green CI", clean: true, want: true},
		{name: "verdict not clean"},
		{name: "new head with no verdict", clean: true, edit: func(t *testing.T, q store.Q) { mergeRead(t, q, "h2", "OPEN") }},
		{name: "merged", clean: true, edit: func(t *testing.T, q store.Q) { mergeRead(t, q, "h1", "MERGED") }},
		{name: "closed", clean: true, edit: func(t *testing.T, q store.Q) { mergeRead(t, q, "h1", "CLOSED") }},
		{name: "head not settled", clean: true, edit: func(t *testing.T, q store.Q) {
			if _, err := q.Exec(`UPDATE forge_prs SET stable_head = 'h0'`); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "CI not green", clean: true, edit: func(t *testing.T, q store.Q) {
			if _, err := q.Exec(`UPDATE forge_prs SET status = replace(status, '"pass"', '"fail"')`); err != nil {
				t.Fatal(err)
			}
		}},
		// A review-only lane's PR is often a fork's: its code never runs
		// in a merged-tree check.
		{name: "review-only lane", clean: true, edit: func(t *testing.T, q store.Q) {
			if _, err := q.Exec(`UPDATE lanes SET delivery = ?`, devlane.DeliverReview); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "lane done", clean: true, edit: func(t *testing.T, q store.Q) {
			if _, err := q.Exec(`UPDATE lanes SET state = 'done'`); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			mergeLane(t, s.DB, "/r", "h1", "b1", c.clean)
			if c.edit != nil {
				c.edit(t, s.DB)
			}
			got, err := mergeCandidates(s.DB)
			if err != nil {
				t.Fatal(err)
			}
			if (len(got) == 1) != c.want || c.want && (got[0].head != "h1" || got[0].reviewed != "b1") {
				t.Fatalf("candidates %+v, want one at h1: %v", got, c.want)
			}
		})
	}
}

// mergeEnv is a supervisor with a followed lane whose clean, CI-green head
// adds lane.txt, reviewed on origin's main as it was; the repo's one check
// counts its runs in count and holds until gate exists. Its log goes to
// log.
type mergeEnv struct {
	*env
	l           *store.Lane
	head        string
	reviewed    string
	count, gate string
	log         *syncBuf
}

func newMergeEnv(t *testing.T, checks string, tweak func(*Config)) *mergeEnv {
	t.Helper()
	buf := &syncBuf{}
	e := &mergeEnv{env: newEnv(t, adapter.Caps{}, func(c *Config) {
		c.Log = log.New(buf, "", 0)
		if tweak != nil {
			tweak(c)
		}
	}), log: buf}
	e.count, e.gate = filepath.Join(e.tmp, "count"), filepath.Join(e.tmp, "gate")
	e.repoChecks(devlane.RepoConfig{Checks: []string{"echo run >> " + e.count + "; " + checks +
		" && while [ ! -e " + e.gate + " ]; do sleep 0.02; done"}})
	e.reviewed = git(t, e.repo, "rev-parse", "origin/main")
	e.head = e.laneCommit("lane.txt")
	e.l = mergeLane(t, e.sv.S.DB, e.repo, e.head, e.reviewed, true)
	return e
}

// laneCommit commits file on the lane's branch and returns the new head.
func (e *mergeEnv) laneCommit(file string) string {
	e.t.Helper()
	if git(e.t, e.repo, "branch", "--list", "ak/ldev") == "" {
		git(e.t, e.repo, "checkout", "-qb", "ak/ldev")
	} else {
		git(e.t, e.repo, "checkout", "-q", "ak/ldev")
	}
	writeFile(e.t, e.repo, file, file+"\n")
	git(e.t, e.repo, "add", file)
	git(e.t, e.repo, "commit", "-qm", file)
	head := git(e.t, e.repo, "rev-parse", "HEAD")
	git(e.t, e.repo, "checkout", "-q", "main")
	return head
}

// moveMain pushes a commit that writes file to origin's main, as another PR
// merging would, and returns it.
func (e *mergeEnv) moveMain(file string) string {
	e.t.Helper()
	git(e.t, e.repo, "checkout", "-q", "main")
	writeFile(e.t, e.repo, file, file+" on main\n")
	git(e.t, e.repo, "add", file)
	git(e.t, e.repo, "commit", "-qm", file)
	git(e.t, e.repo, "push", "-q", "origin", "main")
	return git(e.t, e.repo, "rev-parse", "HEAD")
}

func (e *mergeEnv) pollOnce() {
	e.t.Helper()
	if err := e.sv.pollMergeChecks(); err != nil {
		e.t.Fatal(err)
	}
}

// step polls, waits for the looks at the base that started, and polls
// again, which starts the checks they found due.
func (e *mergeEnv) step() {
	e.t.Helper()
	e.pollOnce()
	for _, j := range e.sv.mergeJobs {
		if !j.run {
			e.waitJob(j)
		}
	}
	e.pollOnce()
}

// poll steps a look's worth of time later.
func (e *mergeEnv) poll() {
	e.t.Helper()
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.step()
}

// waitJobs waits for the merged-tree jobs to end, then polls to take them.
func (e *mergeEnv) waitJobs() {
	e.t.Helper()
	for _, j := range e.sv.mergeJobs {
		e.waitJob(j)
	}
	e.pollOnce()
}

func (e *mergeEnv) waitJob(j *mergeJob) {
	e.t.Helper()
	select {
	case <-j.done:
	case <-time.After(30 * time.Second):
		e.t.Fatal("merged-tree job never ended")
	}
}

func (e *mergeEnv) release() { writeFile(e.t, filepath.Dir(e.gate), filepath.Base(e.gate), "") }

func (e *mergeEnv) runs() int {
	b, _ := os.ReadFile(e.count)
	return strings.Count(string(b), "run")
}

func (e *mergeEnv) last() *store.MergedCheck {
	e.t.Helper()
	r, err := store.LaneMergedCheck(e.sv.S.DB, e.l.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

// waitRuns waits until the check has started n times in all.
func (e *mergeEnv) waitRuns(n int) {
	e.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); e.runs() < n; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			e.t.Fatalf("check ran %d times, want %d", e.runs(), n)
		}
	}
}

func (e *mergeEnv) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.sv.S.DB.Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
}

// TestMergedCheckOnBaseMove: a base move past a clean verdict's base runs
// one merged-tree check of the head on the new tip, none more while it runs
// or after it records, and a second move runs one more.
func TestMergedCheckOnBaseMove(t *testing.T) {
	e := newMergeEnv(t, "test -f lane.txt && test -f main1.txt && test ! -f main2.txt", nil)
	e.poll()
	e.waitJobs()
	if n := e.runs(); n != 0 {
		t.Fatalf("checks ran %d times with the base where the review saw it", n)
	}
	base := e.moveMain("main1.txt")
	e.poll()
	e.waitRuns(1)
	if r := e.last(); r.Status != store.MergedRunning || r.Head != e.head || r.Base != base {
		t.Fatalf("while it runs: %+v", r)
	}
	for range 3 {
		e.poll()
	}
	e.release()
	e.waitJobs()
	e.poll()
	e.waitJobs()
	if n := e.runs(); n != 1 {
		t.Fatalf("checks ran %d times for one base move, want 1", n)
	}
	r := e.last()
	if r.Status != store.MergedPassed || r.Head != e.head || r.Base != base || r.EndedAt == 0 {
		t.Fatalf("result %+v, want passed on %s", r, base)
	}
	line, err := MergedCheckLine(e.sv.S.DB, e.l)
	if err != nil || !strings.HasPrefix(line, "merged-tree check passed: head "+sha7(e.head)+" merged onto main at "+
		sha7(base)+"; the repo's checks: checks passed") || !strings.Contains(line, r.Log) {
		t.Fatalf("line %q, %v", line, err)
	}
	if b, err := os.ReadFile(r.Log); err != nil || !strings.Contains(string(b), "merged onto main at "+base) {
		t.Fatalf("log %s: %q, %v", r.Log, b, err)
	}
	if _, err := os.Stat(filepath.Join(e.repo, "lane.txt")); !os.IsNotExist(err) {
		t.Fatalf("the check touched the repo checkout: %v", err)
	}
	tree := filepath.Join(e.cfg.Home, "runs", e.l.ID, "merged", "tree")
	if _, err := os.Stat(tree); !os.IsNotExist(err) {
		t.Fatalf("the merged tree %s is left behind: %v", tree, err)
	}
	next := e.moveMain("main2.txt")
	e.poll()
	e.waitJobs()
	if n, r := e.runs(), e.last(); n != 2 || r.Base != next || r.Status != store.MergedFailed {
		t.Fatalf("after a second move: %d runs, %+v; want a second check, failed on main2.txt", n, r)
	}
}

// TestMergedCheckTreeUnderHome: the merged tree, which runs the PR's code,
// is built under the kernel's home, never in a shared /tmp dir.
func TestMergedCheckTreeUnderHome(t *testing.T) {
	e := newMergeEnv(t, "pwd > ../where", nil)
	e.release()
	e.moveMain("main1.txt")
	e.poll()
	e.waitJobs()
	if r := e.last(); r.Status != store.MergedPassed {
		t.Fatalf("%+v", r)
	}
	where := filepath.Join(e.cfg.Home, "runs", e.l.ID, "merged", "where")
	b, err := os.ReadFile(where)
	if err != nil || strings.TrimSpace(string(b)) != filepath.Join(filepath.Dir(where), "tree") {
		t.Fatalf("the check ran in %q (%v), want %s/tree", b, err, filepath.Dir(where))
	}
}

// TestMergedCheckConflict reports a head that doesn't merge onto the new
// base as a conflict, with no check run.
func TestMergedCheckConflict(t *testing.T) {
	e := newMergeEnv(t, "true", nil)
	e.release()
	base := e.moveMain("lane.txt")
	e.poll()
	e.waitJobs()
	r := e.last()
	if r.Status != store.MergedConflict || r.Base != base || e.runs() != 0 {
		t.Fatalf("%+v after %d runs, want a conflict and no check", r, e.runs())
	}
	if b, err := os.ReadFile(r.Log); err != nil || !strings.Contains(string(b), "lane.txt") {
		t.Fatalf("log %q, %v; want the conflicting file", b, err)
	}
}

// TestMergedCheckResumes: a check a stopped supervisor left running runs
// again under the next one, on its first poll.
func TestMergedCheckResumes(t *testing.T) {
	e := newMergeEnv(t, "true", nil)
	e.moveMain("main1.txt")
	e.poll()
	e.waitRuns(1)
	e.reopen()
	if r := e.last(); r.Status != store.MergedRunning {
		t.Fatalf("a stopped check left %+v, want it running", r)
	}
	e.release()
	e.step()
	e.waitJobs()
	if r := e.last(); r.Status != store.MergedPassed || e.runs() != 2 {
		t.Fatalf("%+v after %d runs, want it run again and passed", r, e.runs())
	}
}

// TestMergedCheckNewHead: a new head stops the check of the old one, which
// is stored as stopped, and the new head gets a check of its own.
func TestMergedCheckNewHead(t *testing.T) {
	e := newMergeEnv(t, "true", nil)
	base := e.moveMain("main1.txt")
	e.poll()
	e.waitRuns(1)
	h2 := e.laneCommit("lane2.txt")
	mergeRead(t, e.sv.S.DB, h2, "OPEN")
	v := store.PRVerdict{Schema: 1, HeadSHA: h2, BaseSHA: e.reviewed, Verdict: "approve", Intent: "stated",
		Risk: &store.PRRisk{Level: "low", Reason: "r"}, Findings: []store.PRFinding{},
		Coverage: &store.PRCoverage{Reviewed: []string{"x"}, Unreviewed: []string{}}}
	if err := store.SavePRVerdict(e.sv.S.DB, "ldev-p2", e.repo, 7, h2, v, 20); err != nil {
		t.Fatal(err)
	}
	e.pollOnce()
	e.waitJobs()
	r := e.last()
	if r.Head != e.head || r.Status != store.MergedError || r.Detail != "stopped: the PR moved to head "+sha7(h2) ||
		r.EndedAt == 0 {
		t.Fatalf("the old head's check: %+v", r)
	}
	if line, _ := MergedCheckLine(e.sv.S.DB, e.l); strings.Contains(line, "running") {
		t.Fatalf("a stopped check still reads as running: %q", line)
	}
	e.release()
	e.poll()
	e.waitJobs()
	if r := e.last(); r.Head != h2 || r.Base != base || r.Status != store.MergedPassed || e.runs() != 2 {
		t.Fatalf("the new head's check: %+v after %d runs", r, e.runs())
	}
}

// TestMergedCheckLapse: a failed PR read stops no check, and a lane that
// drops out of the candidates and comes back is looked at again at once.
func TestMergedCheckLapse(t *testing.T) {
	e := newMergeEnv(t, "true", nil)
	e.moveMain("main1.txt")
	e.poll()
	e.waitRuns(1)
	e.exec(`UPDATE forge_prs SET last_error = 'gh: HTTP 502'`)
	e.step()
	e.release()
	e.waitJobs()
	if r := e.last(); r.Status != store.MergedPassed {
		t.Fatalf("a failed read stopped the check: %+v", r)
	}
	next := e.moveMain("main2.txt")
	e.step() // still out: the clock hasn't moved since the last look
	e.exec(`UPDATE forge_prs SET last_error = ''`)
	e.step()
	e.waitJobs()
	if r := e.last(); r.Base != next || r.Status != store.MergedPassed || e.runs() != 2 {
		t.Fatalf("back from a lapse: %+v after %d runs, want a check on %s at once", r, e.runs(), sha7(next))
	}
}

// TestMergedCheckGate: a check waits for the resource gate like a lane's
// checks, and once it runs it counts as a running check.
func TestMergedCheckGate(t *testing.T) {
	res := &fakeRes{}
	res.set(100)
	e := newMergeEnv(t, "true", func(c *Config) { c.Gate, c.Resources = Gate{MaxLoad: 0.5}, res })
	// Something already runs, so the gate's first free start is taken.
	other := &checkJob{cancel: func() {}, done: make(chan struct{})}
	e.sv.checks["lother"] = other
	t.Cleanup(func() { close(other.done) })
	e.moveMain("main1.txt")
	e.poll()
	e.step()
	if j := e.sv.mergeJobs[e.l.ID]; j == nil || j.run || !j.due {
		t.Fatalf("want a look that found a check due, held by the gate: %+v", j)
	}
	res.set(1)
	e.sv.gate = tickGate{} // as each tick starts
	e.step()
	e.waitRuns(1)
	if e.sv.lastStart != e.clk.Now() {
		t.Fatalf("a merged-tree check's start isn't noted for GateSettle: lastStart %d, now %d", e.sv.lastStart, e.clk.Now())
	}
	if n := e.sv.runningChecks(); n != 2 {
		t.Fatalf("runningChecks = %d with a lane check and a merged-tree check running, want 2", n)
	}
	// With only the merged-tree check running, a lane's checks on a short
	// host wait their turn: the check counts as busy.
	e.sv.checksMu.Lock()
	delete(e.sv.checks, "lother")
	e.sv.checksMu.Unlock()
	if err := store.InsertLane(e.sv.S.DB, &store.Lane{ID: "lver", Pack: lane.KindDev, Repo: e.repo,
		State: string(lane.Verifying), VerifyStep: StepChecks, CreatedAt: 2, UpdatedAt: 2}); err != nil {
		t.Fatal(err)
	}
	res.set(100)
	e.sv.gate = tickGate{}
	if err := e.sv.startChecks(); err != nil || !slices.Equal(e.sv.gate.checks, []string{"lver"}) {
		t.Fatalf("startChecks: %v, held %v; want lver's checks held behind the merged-tree check", err, e.sv.gate.checks)
	}
	e.exec(`UPDATE lanes SET state = 'done', verify_step = '' WHERE id = 'lver'`)
	e.release()
	e.waitJobs()
}

// TestMergedCheckHeldLookRechecked: a look the gate holds doesn't start its
// check once its PR stops being a candidate, here because CI went red.
func TestMergedCheckHeldLookRechecked(t *testing.T) {
	res := &fakeRes{}
	res.set(100)
	e := newMergeEnv(t, "true", func(c *Config) { c.Gate, c.Resources = Gate{MaxLoad: 0.5}, res })
	other := &checkJob{cancel: func() {}, done: make(chan struct{})}
	e.sv.checks["lother"] = other
	t.Cleanup(func() { close(other.done) })
	e.release()
	e.moveMain("main1.txt")
	e.poll()
	if j := e.sv.mergeJobs[e.l.ID]; j == nil || j.run || !j.due {
		t.Fatalf("want a look held by the gate: %+v", j)
	}
	e.exec(`UPDATE forge_prs SET status = replace(status, '"pass"', '"fail"')`)
	res.set(1)
	e.sv.gate = tickGate{}
	e.step()
	if j := e.sv.mergeJobs[e.l.ID]; j != nil {
		t.Fatalf("a held look started or stayed after CI went red: %+v", j)
	}
	e.sv.checksMu.Lock()
	delete(e.sv.checks, "lother")
	e.sv.checksMu.Unlock()
}

// TestMergedCheckErrors: a head the repo can't get is stored as an error,
// and a base that can't be read is tried once a look, not every tick.
func TestMergedCheckErrors(t *testing.T) {
	e := newMergeEnv(t, "true", nil)
	gone := strings.Repeat("d", 40)
	e.exec(`DELETE FROM pr_verdicts`)
	mergeRead(t, e.sv.S.DB, gone, "OPEN")
	v := store.PRVerdict{Schema: 1, HeadSHA: gone, BaseSHA: e.reviewed, Verdict: "approve", Intent: "stated",
		Risk: &store.PRRisk{Level: "low", Reason: "r"}, Findings: []store.PRFinding{},
		Coverage: &store.PRCoverage{Reviewed: []string{"x"}, Unreviewed: []string{}}}
	if err := store.SavePRVerdict(e.sv.S.DB, "ldev-p1", e.repo, 7, gone, v, 10); err != nil {
		t.Fatal(err)
	}
	e.moveMain("main1.txt")
	e.poll()
	e.waitJobs()
	if r := e.last(); r.Status != store.MergedError || !strings.Contains(r.Detail, "fetching the PR head") {
		t.Fatalf("%+v, want an error fetching the head", r)
	}
	// A check left running, and a base that can't be fetched.
	r := e.last()
	r.Status = store.MergedRunning
	if err := store.SaveMergedCheck(e.sv.S.DB, r); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE lanes SET origin_url = ?`, filepath.Join(e.tmp, "nowhere.git"))
	e.reopen()
	for range 5 {
		e.step()
	}
	e.waitJobs()
	if n := strings.Count(e.log.String(), "reading the tip of main"); n != 1 {
		t.Fatalf("the base was read %d times in 5 polls with no time passing, want 1:\n%s", n, e.log.String())
	}
}
