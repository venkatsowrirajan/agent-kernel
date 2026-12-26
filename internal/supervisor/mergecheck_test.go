package supervisor

import (
	"encoding/json"
	"os"
	"path/filepath"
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
// counts its runs in count and holds until gate exists.
type mergeEnv struct {
	*env
	l           *store.Lane
	head        string
	count, gate string
}

func newMergeEnv(t *testing.T, checks string) *mergeEnv {
	t.Helper()
	e := &mergeEnv{env: newEnv(t, adapter.Caps{}, nil)}
	e.count, e.gate = filepath.Join(e.tmp, "count"), filepath.Join(e.tmp, "gate")
	e.repoChecks(devlane.RepoConfig{Checks: []string{"echo run >> " + e.count + "; " + checks +
		" && while [ ! -e " + e.gate + " ]; do sleep 0.02; done"}})
	reviewed := git(t, e.repo, "rev-parse", "origin/main")
	git(t, e.repo, "checkout", "-qb", "ak/ldev")
	writeFile(t, e.repo, "lane.txt", "lane\n")
	git(t, e.repo, "add", "lane.txt")
	git(t, e.repo, "commit", "-qm", "lane")
	e.head = git(t, e.repo, "rev-parse", "HEAD")
	git(t, e.repo, "checkout", "-q", "main")
	e.l = mergeLane(t, e.sv.S.DB, e.repo, e.head, reviewed, true)
	return e
}

// moveMain pushes a commit that writes file to origin's main, as another PR
// merging would, and returns it.
func (e *mergeEnv) moveMain(file string) string {
	e.t.Helper()
	git(e.t, e.repo, "checkout", "-q", "main")
	writeFile(e.t, e.repo, file, file+"\n")
	git(e.t, e.repo, "add", file)
	git(e.t, e.repo, "commit", "-qm", file)
	git(e.t, e.repo, "push", "-q", "origin", "main")
	return git(e.t, e.repo, "rev-parse", "HEAD")
}

// poll runs the merged-tree poll once, a look's worth of time later.
func (e *mergeEnv) poll() {
	e.t.Helper()
	e.clk.Add(e.sv.cfg.FollowEvery)
	if err := e.sv.pollMergeChecks(); err != nil {
		e.t.Fatal(err)
	}
}

// settle waits for the merged-tree check jobs to end.
func (e *mergeEnv) settle() {
	e.t.Helper()
	for _, j := range e.sv.mergeJobs {
		select {
		case <-j.done:
		case <-time.After(30 * time.Second):
			e.t.Fatal("merged-tree check never ended")
		}
	}
}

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

// TestMergedCheckOnBaseMove: a base move past a clean verdict's base runs
// one merged-tree check of the head on the new tip, none more while it runs
// or after it records, and a second move runs one more.
func TestMergedCheckOnBaseMove(t *testing.T) {
	e := newMergeEnv(t, "test -f lane.txt && test -f main1.txt && test ! -f main2.txt")
	e.poll()
	e.settle()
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
	writeFile(t, filepath.Dir(e.gate), filepath.Base(e.gate), "")
	e.settle()
	e.poll()
	e.settle()
	if n := e.runs(); n != 1 {
		t.Fatalf("checks ran %d times for one base move, want 1", n)
	}
	r := e.last()
	if r.Status != store.MergedPassed || r.Head != e.head || r.Base != base || r.EndedAt == 0 {
		t.Fatalf("result %+v, want passed on %s", r, base)
	}
	line, err := MergedCheckLine(e.sv.S.DB, e.l)
	if err != nil || !strings.HasPrefix(line, "merged-tree check passed: head "+sha7(e.head)+" merged onto main at "+
		sha7(base)) || !strings.Contains(line, r.Log) {
		t.Fatalf("line %q, %v", line, err)
	}
	if b, err := os.ReadFile(r.Log); err != nil || !strings.Contains(string(b), "merged onto main at "+base) {
		t.Fatalf("log %s: %q, %v", r.Log, b, err)
	}
	if _, err := os.Stat(filepath.Join(e.repo, "lane.txt")); !os.IsNotExist(err) {
		t.Fatalf("the check touched the repo checkout: %v", err)
	}
	next := e.moveMain("main2.txt")
	e.poll()
	e.settle()
	if n, r := e.runs(), e.last(); n != 2 || r.Base != next || r.Status != store.MergedFailed {
		t.Fatalf("after a second move: %d runs, %+v; want a second check, failed on main2.txt", n, r)
	}
}

// TestMergedCheckConflict reports a head that doesn't merge onto the new
// base as a conflict, with no check run.
func TestMergedCheckConflict(t *testing.T) {
	e := newMergeEnv(t, "true")
	writeFile(t, filepath.Dir(e.gate), filepath.Base(e.gate), "")
	base := e.moveMain("lane.txt")
	e.poll()
	e.settle()
	r := e.last()
	if r.Status != store.MergedConflict || r.Base != base || e.runs() != 0 {
		t.Fatalf("%+v after %d runs, want a conflict and no check", r, e.runs())
	}
	if b, err := os.ReadFile(r.Log); err != nil || !strings.Contains(string(b), "lane.txt") {
		t.Fatalf("log %q, %v; want the conflicting file", b, err)
	}
}

// TestMergedCheckResumes: a check a stopped supervisor left running runs
// again under the next one, at once.
func TestMergedCheckResumes(t *testing.T) {
	e := newMergeEnv(t, "true")
	e.moveMain("main1.txt")
	e.poll()
	e.waitRuns(1)
	e.reopen()
	if r := e.last(); r.Status != store.MergedRunning {
		t.Fatalf("a stopped check left %+v, want it running", r)
	}
	writeFile(t, filepath.Dir(e.gate), filepath.Base(e.gate), "")
	if err := e.sv.pollMergeChecks(); err != nil {
		t.Fatal(err)
	}
	e.settle()
	if r := e.last(); r.Status != store.MergedPassed || e.runs() != 2 {
		t.Fatalf("%+v after %d runs, want it run again and passed", r, e.runs())
	}
}
