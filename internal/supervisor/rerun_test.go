package supervisor

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

const lostNote = "The hosted runner: GitHub Actions 3 lost communication with the server."

// ciRun is a pull_request run for l's PR.
func ciRun(l *store.Lane, id int64, attempt int, result string) devlane.CIRun {
	_, _, n, _ := devlane.ParsePRURL(l.PRURL)
	return devlane.CIRun{ID: id, Attempt: attempt, Name: "CI", Event: "pull_request", Branch: l.Branch, Result: result,
		PRs: []devlane.RunPR{{Number: n, Base: l.BaseBranch}}}
}

// rerunRows is the lane's ci_rerun audit rows' details.
func (e *env) rerunRows(id string) []string {
	e.t.Helper()
	rows, err := store.AuditSince(e.sv.S.DB, 0, AuditCIRerun)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		if r.LaneID == id {
			out = append(out, r.Detail)
		}
	}
	return out
}

// rerunEffects is the lane's rerun effects' statuses.
func (e *env) rerunEffects(id string) []string {
	e.t.Helper()
	effs, err := store.LaneEffects(e.sv.S.DB, id)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, x := range effs {
		if x.Kind == "rerun" {
			out = append(out, x.Status)
		}
	}
	return out
}

// findLoss runs the read that finds a lost runner and records its rerun,
// and starts nothing more.
func (e *env) findLoss() {
	e.t.Helper()
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.tickOnce()
	e.waitForge()
	for id, job := range e.sv.forgeJobs {
		delete(e.sv.forgeJobs, id)
		if err := e.sv.forgeRead(id, job); err != nil {
			e.t.Fatal(err)
		}
	}
}

// attnKeys is the keys of the kernel's attention items.
func (e *env) attnKeys() []string {
	e.t.Helper()
	items, _, err := Attention(e.sv.S, e.clk.Now(), DefaultBusyStale)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, it := range items {
		out = append(out, it.Key)
	}
	return out
}

// A job cancelled before any step ran gets one rerun of that job alone,
// with no worker, no fix round and no attention item: one audit row says it.
func TestFollowRerunCancelledJob(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	st := green(l, head)
	st.Runs = append(st.Runs, ciRun(l, 20, 1, devlane.CIOther))
	ff.jobs = map[int64][]devlane.CIJob{20: {
		{ID: 201, Name: "test", Attempt: 1, Conclusion: "success", Steps: []string{"success"}},
		{ID: 202, Name: "macos", Attempt: 1, Conclusion: "cancelled", Steps: []string{}},
	}}
	ff.set(l.PRURL, st)
	attn := e.attnKeys()
	e.findLoss()
	if got := ff.rerunCalls(); len(got) != 0 {
		t.Fatalf("reran %q in the read that found the loss", got)
	}
	if got := e.rerunEffects(l.ID); !reflect.DeepEqual(got, []string{"intent"}) {
		t.Fatalf("rerun effects %q", got)
	}
	e.forgeTick() // the next read is due at once and makes it
	if got := ff.rerunCalls(); !reflect.DeepEqual(got, []string{"20/202"}) {
		t.Fatalf("reruns %q", got)
	}
	for range 3 {
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
	}
	e.launches(1)
	v := e.want(l.ID, "following")
	if v.FollowRounds != 0 || v.FollowTotal != 0 {
		t.Fatalf("rounds %d/%d", v.FollowRounds, v.FollowTotal)
	}
	if got := ff.rerunCalls(); len(got) != 1 {
		t.Fatalf("reruns %q", got)
	}
	if got := e.rerunEffects(l.ID); !reflect.DeepEqual(got, []string{"done"}) {
		t.Fatalf("rerun effects %q", got)
	}
	rows := e.rerunRows(l.ID)
	if len(rows) != 1 || !strings.Contains(rows[0], `reran job "macos" of workflow run 20`) ||
		!strings.Contains(rows[0], "cancelled before any step ran") {
		t.Fatalf("audit %q", rows)
	}
	if got := e.attnKeys(); !reflect.DeepEqual(got, attn) {
		t.Fatalf("attention %q, was %q", got, attn)
	}
}

// A job whose runner was lost is rerun once on a head. Lost again, the run
// is a failure like any other: a fix round, whose brief says the kernel
// already reran it.
func TestFollowRerunOncePerHead(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	st := green(l, head)
	st.Runs = append(st.Runs, ciRun(l, 20, 1, devlane.CIFail))
	lost := func(attempt int) []devlane.CIJob {
		return []devlane.CIJob{{ID: int64(300 + attempt), Name: "race", Attempt: attempt, Conclusion: "failure",
			Steps: []string{"success", ""}, Notes: []string{lostNote}}}
	}
	ff.jobs = map[int64][]devlane.CIJob{20: lost(1)}
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.forgeTick()
	if got := ff.rerunCalls(); !reflect.DeepEqual(got, []string{"20/301"}) {
		t.Fatalf("reruns %q", got)
	}
	e.launches(1)

	// The rerun's attempt loses its runner too.
	st.Runs[1] = ciRun(l, 20, 2, devlane.CIFail)
	ff.mu.Lock()
	ff.jobs[20] = lost(2)
	ff.mu.Unlock()
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	r2 := e.launches(2)
	if got := ff.rerunCalls(); len(got) != 1 {
		t.Fatalf("reran again: %q", got)
	}
	for _, w := range []string{"Workflow run 20, > CI", "already reran a job of this run once after its runner was lost"} {
		if !strings.Contains(r2.Spec.Prompt, w) {
			t.Errorf("prompt lacks %q:\n%s", w, r2.Spec.Prompt)
		}
	}
	if v := e.lane(l.ID); v.FollowRounds != 1 {
		t.Fatalf("rounds %d", v.FollowRounds)
	}
}

// A cancelled run that loses its runner again after the rerun isn't rerun a
// second time, and the audit says so once.
func TestFollowRerunCancelledAgain(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	st := green(l, head)
	st.Runs = append(st.Runs, ciRun(l, 20, 1, devlane.CIOther))
	ff.jobs = map[int64][]devlane.CIJob{20: {{ID: 202, Name: "macos", Attempt: 1, Conclusion: "cancelled"}}}
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.forgeTick()
	st.Runs[1] = ciRun(l, 20, 2, devlane.CIOther)
	ff.mu.Lock()
	ff.jobs[20] = []devlane.CIJob{{ID: 203, Name: "macos", Attempt: 2, Conclusion: "cancelled"}}
	ff.mu.Unlock()
	ff.set(l.PRURL, st)
	for range 3 {
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
	}
	if got := ff.rerunCalls(); !reflect.DeepEqual(got, []string{"20/202"}) {
		t.Fatalf("reruns %q", got)
	}
	rows := e.rerunRows(l.ID)
	if len(rows) != 2 || !strings.Contains(rows[1], "lost its runner again") {
		t.Fatalf("audit %q", rows)
	}
	e.launches(1)
	if it := rerunNeeded(e, l.ID); !strings.Contains(it.Judge.Lead, `job "macos" of workflow run 20`) ||
		!strings.Contains(it.Judge.Lead, "lost its runner again") {
		t.Fatalf("item %+v", it.Judge)
	}
}

// A supervisor killed in the middle of the rerun call never makes it again,
// whether or not the run shows the new attempt.
func TestFollowRerunCrashMidCall(t *testing.T) {
	for _, moved := range []bool{true, false} {
		name := map[bool]string{true: "moved", false: "not moved"}[moved]
		t.Run(name, func(t *testing.T) {
			e, ff := newFollowEnv(t)
			ff.rerunKeep = !moved
			l, head, _ := e.following(ff)
			st := green(l, head)
			st.Runs = append(st.Runs, ciRun(l, 20, 1, devlane.CIOther))
			ff.jobs = map[int64][]devlane.CIJob{20: {{ID: 202, Name: "macos", Attempt: 1, Conclusion: "cancelled"}}}
			ff.set(l.PRURL, st)
			e.findLoss()
			e.tickOnce() // starts the read that calls
			e.waitForge()
			if got := ff.rerunCalls(); len(got) != 1 {
				t.Fatalf("reruns %q", got)
			}
			e.reopen() // the call's outcome dies with the supervisor
			for range 3 {
				e.clk.Add(e.sv.cfg.FollowEvery)
				e.forgeTick()
			}
			if got := ff.rerunCalls(); len(got) != 1 {
				t.Fatalf("reran again after the restart: %q", got)
			}
			want := map[bool]string{true: "done", false: "unknown"}[moved]
			if got := e.rerunEffects(l.ID); !reflect.DeepEqual(got, []string{want}) {
				t.Fatalf("rerun effects %q", got)
			}
			e.launches(1)
		})
	}
}

// A read that fails before the call puts the rerun back, and the next read
// makes it.
func TestFollowRerunAfterFailedRead(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	st := green(l, head)
	st.Runs = append(st.Runs, ciRun(l, 20, 1, devlane.CIOther))
	ff.jobs = map[int64][]devlane.CIJob{20: {{ID: 202, Name: "macos", Attempt: 1, Conclusion: "cancelled"}}}
	ff.set(l.PRURL, st)
	e.findLoss()
	ff.mu.Lock()
	ff.err = errors.New("HTTP 502")
	ff.mu.Unlock()
	e.forgeTick()
	if got := e.rerunEffects(l.ID); !reflect.DeepEqual(got, []string{"intent"}) {
		t.Fatalf("rerun effects %q", got)
	}
	ff.mu.Lock()
	ff.err = nil
	ff.mu.Unlock()
	for range 2 {
		e.clk.Add(30 * 60)
		e.forgeTick()
	}
	if got := ff.rerunCalls(); !reflect.DeepEqual(got, []string{"20/202"}) {
		t.Fatalf("reruns %q", got)
	}
}

// A rerun gh refuses hands the failure back: the lane's usual fix round,
// noted as tried.
func TestFollowRerunRefused(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.rerunErr = errors.New("HTTP 403: Resource not accessible by integration")
	l, head, _ := e.following(ff)
	st := green(l, head)
	st.Runs = append(st.Runs, ciRun(l, 20, 1, devlane.CIFail))
	ff.jobs = map[int64][]devlane.CIJob{20: {{ID: 301, Name: "race", Attempt: 1, Conclusion: "failure",
		Notes: []string{lostNote}}}}
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.forgeTick()
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.launches(2)
	if got := ff.rerunCalls(); len(got) != 1 {
		t.Fatalf("reruns %q", got)
	}
	if rows := e.rerunRows(l.ID); len(rows) != 1 || !strings.Contains(rows[0], "HTTP 403") {
		t.Fatalf("audit %q", rows)
	}
}

// A real failure is never rerun: a step that failed, no runner-loss note,
// or a lost job next to a real failure in the same run. Nor is a check
// another app posts.
func TestFollowNoRerunForRealFailure(t *testing.T) {
	for name, jobs := range map[string][]devlane.CIJob{
		"step failed": {{ID: 301, Name: "race", Attempt: 1, Conclusion: "failure", Steps: []string{"success", "failure"},
			Notes: []string{lostNote}}},
		"no note": {{ID: 301, Name: "race", Attempt: 1, Conclusion: "failure", Steps: []string{"success", ""},
			Notes: []string{"Process completed with exit code 1."}}},
		"lost next to real": {{ID: 301, Name: "race", Attempt: 1, Conclusion: "cancelled"},
			{ID: 302, Name: "vet", Attempt: 1, Conclusion: "failure", Steps: []string{"failure"}}},
	} {
		t.Run(name, func(t *testing.T) {
			parallelForgeTest(t)
			e, ff := newFollowEnv(t)
			l, head, _ := e.following(ff)
			st := green(l, head)
			st.Runs = append(st.Runs, ciRun(l, 20, 1, devlane.CIFail))
			ff.jobs = map[int64][]devlane.CIJob{20: jobs}
			ff.set(l.PRURL, st)
			e.clk.Add(e.sv.cfg.FollowEvery)
			e.forgeTick()
			e.forgeTick()
			e.launches(2)
			if got := ff.rerunCalls(); len(got) != 0 {
				t.Fatalf("reruns %q", got)
			}
			if got := e.rerunEffects(l.ID); len(got) != 0 {
				t.Fatalf("rerun effects %q", got)
			}
		})
	}
	t.Run("other app", func(t *testing.T) {
		parallelForgeTest(t)
		e, ff := newFollowEnv(t)
		l, head, _ := e.following(ff)
		st := green(l, head)
		st.Checks = []devlane.CICheck{{Name: "buildkite", AppID: 99, App: "buildkite", Result: devlane.CIFail}}
		ff.set(l.PRURL, st)
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
		e.launches(2)
		ff.mu.Lock()
		defer ff.mu.Unlock()
		if len(ff.jobReads)+len(ff.reruns) != 0 {
			t.Fatalf("job reads %v, reruns %q", ff.jobReads, ff.reruns)
		}
	})
}

// Only the lane's own runs are read for a lost runner: not a push run of
// another branch, nor a pull_request run for another PR at the same head.
func TestFollowRerunOnlyOwnRuns(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	st := green(l, head)
	other := ciRun(l, 22, 1, devlane.CIOther)
	other.PRs = []devlane.RunPR{{Number: 9999, Base: l.BaseBranch}}
	st.Runs = append(st.Runs, ciRun(l, 20, 1, devlane.CIOther),
		devlane.CIRun{ID: 21, Attempt: 1, Name: "CI", Event: "push", Branch: "someone-else", Result: devlane.CIOther},
		other)
	cancelled := func(id int64) []devlane.CIJob {
		return []devlane.CIJob{{ID: id, Name: "macos", Attempt: 1, Conclusion: "cancelled"}}
	}
	ff.jobs = map[int64][]devlane.CIJob{20: cancelled(202), 21: cancelled(212), 22: cancelled(222)}
	ff.set(l.PRURL, st)
	e.findLoss()
	e.forgeTick()
	ff.mu.Lock()
	reads := slices.Clone(ff.jobReads)
	ff.mu.Unlock()
	if !reflect.DeepEqual(reads, []int64{20}) {
		t.Fatalf("job reads %v", reads)
	}
	if got := ff.rerunCalls(); !reflect.DeepEqual(got, []string{"20/202"}) {
		t.Fatalf("reruns %q", got)
	}
}

// A rerun recorded for a head is skipped, with no call, once the PR moved
// to another head or closed before the next read.
func TestFollowRerunSkippedAfterHeadMovesOrPRCloses(t *testing.T) {
	for _, mode := range []string{"moved", "closed"} {
		t.Run(mode, func(t *testing.T) {
			parallelForgeTest(t)
			e, ff := newFollowEnv(t)
			l, head, _ := e.following(ff)
			st := green(l, head)
			st.Runs = append(st.Runs, ciRun(l, 20, 1, devlane.CIOther))
			ff.jobs = map[int64][]devlane.CIJob{20: {{ID: 202, Name: "macos", Attempt: 1, Conclusion: "cancelled"}}}
			ff.set(l.PRURL, st)
			e.findLoss()
			if mode == "moved" {
				st.Head = "0123456789abcdef0123456789abcdef01234567"
			} else {
				st.State = "CLOSED"
			}
			ff.set(l.PRURL, st)
			e.forgeTick()
			if got := ff.rerunCalls(); len(got) != 0 {
				t.Fatalf("reran %q", got)
			}
			if got := e.rerunEffects(l.ID); !reflect.DeepEqual(got, []string{"skipped"}) {
				t.Fatalf("rerun effects %q", got)
			}
			if rows := e.rerunRows(l.ID); len(rows) != 0 {
				t.Fatalf("audit %q", rows)
			}
		})
	}
}

// Jobs read at another attempt than the run's say nothing of that attempt,
// so no rerun is recorded from them.
func TestFollowRerunIgnoresJobsOfAnotherAttempt(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	st := green(l, head)
	st.Runs = append(st.Runs, ciRun(l, 20, 1, devlane.CIOther))
	ff.jobs = map[int64][]devlane.CIJob{20: {{ID: 203, Name: "macos", Attempt: 2, Conclusion: "cancelled"}}}
	ff.set(l.PRURL, st)
	e.findLoss()
	e.forgeTick()
	if got := e.rerunEffects(l.ID); len(got) != 0 {
		t.Fatalf("rerun effects %q", got)
	}
	if got := ff.rerunCalls(); len(got) != 0 {
		t.Fatalf("reruns %q", got)
	}
}

// notifyFollowForge is the follow forge with a notifications feed, so a
// followed PR is read when notificationDue says so, not on every pass.
type notifyFollowForge struct{ *followForge }

func (f notifyFollowForge) Notifications(ctx context.Context, dir, host, etag, since string) (devlane.PRNotifications, error) {
	return devlane.PRNotifications{ETag: etag}, nil
}

// On a forge with notifications, a recorded rerun makes the PR due at once,
// though nothing else about it changed.
func TestFollowRerunIntentMakesPRDue(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	nf := notifyFollowForge{ff}
	e.sv.cfg.Forge, e.cfg.Forge = nf, nf
	v := e.lane(l.ID)
	due, err := e.sv.notificationDue(v, e.clk.Now())
	if err != nil || due {
		t.Fatalf("due %v %v before any rerun", due, err)
	}
	if _, err := store.EnsureEffect(e.sv.S.DB, e.clk.Now(), l.ID, "rerun", "rerun:"+l.ID+":h:CI:macos"); err != nil {
		t.Fatal(err)
	}
	if due, err = e.sv.notificationDue(v, e.clk.Now()); err != nil || !due {
		t.Fatalf("due %v %v with a rerun to make", due, err)
	}
}

// A run GitHub marks failed only because its macOS job got no runner (0
// steps) reads as not run: the kernel reruns that job once, and when the
// rerun gets no runner either, the audit says so and no fix round starts.
// The captain gets one item to rerun it by hand, which clears once the run
// passes.
func TestFollowNotRunStartsNoRound(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	notRun := func(attempt int) devlane.CIRun {
		r := ciRun(l, 20, attempt, devlane.CIFail)
		r.NotRun = true
		return r
	}
	unrun := func(attempt int) []devlane.CIJob {
		return []devlane.CIJob{
			{ID: 201, Name: "test", Attempt: attempt, Conclusion: "success", Steps: []string{"success"}},
			{ID: int64(210 + attempt), Name: "macos", Attempt: attempt, Conclusion: "cancelled", Steps: []string{}},
		}
	}
	st := green(l, head)
	st.Runs = append(st.Runs, notRun(1))
	ff.jobs = map[int64][]devlane.CIJob{20: unrun(1)}
	ff.set(l.PRURL, st)
	attn := e.attnKeys()
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.forgeTick()
	if got := ff.rerunCalls(); !reflect.DeepEqual(got, []string{"20/211"}) {
		t.Fatalf("reruns %q", got)
	}
	st.Runs[1] = notRun(2)
	ff.mu.Lock()
	ff.jobs[20] = unrun(2)
	ff.mu.Unlock()
	ff.set(l.PRURL, st)
	for range 3 {
		e.clk.Add(e.sv.cfg.FollowEvery)
		e.forgeTick()
	}
	e.launches(1)
	if v := e.want(l.ID, "following"); v.FollowRounds != 0 || v.FollowTotal != 0 {
		t.Fatalf("rounds %d/%d", v.FollowRounds, v.FollowTotal)
	}
	if got := ff.rerunCalls(); len(got) != 1 {
		t.Fatalf("reran again: %q", got)
	}
	if rows := e.rerunRows(l.ID); len(rows) != 2 || !strings.Contains(rows[1], "lost its runner again") {
		t.Fatalf("audit %q", rows)
	}
	want := append(slices.Clone(attn), AttnRerunNeeded+":"+l.ID+":20")
	slices.Sort(want)
	if got := e.attnKeys(); !reflect.DeepEqual(slices.Sorted(slices.Values(got)), want) {
		t.Fatalf("attention %q, want %q", got, want)
	}
	it := rerunNeeded(e, l.ID)
	if !strings.Contains(it.Judge.Lead, `job "macos" of workflow run 20 ("CI")`) ||
		!strings.Contains(it.Judge.Lead, "lost its runner again") ||
		it.Judge.Words != "https://example.invalid/actions/runs/20" {
		t.Fatalf("item %+v", it.Judge)
	}
	if ci, _, _ := CachedPRSummary(e.lane(l.ID), &st, head, false); ci != "pending" {
		t.Fatalf("summary ci %q", ci)
	}
	// Rerun by hand, the run passes and the item goes.
	st.Runs[1] = ciRun(l, 20, 3, devlane.CIPass)
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	if got := e.attnKeys(); !reflect.DeepEqual(got, attn) {
		t.Fatalf("attention %q, was %q", got, attn)
	}
}

// rerunNeeded is the lane's one AttnRerunNeeded item.
func rerunNeeded(e *env, laneID string) AttentionItem {
	e.t.Helper()
	var out []AttentionItem
	for _, it := range e.forgeItems() {
		if it.Kind == AttnRerunNeeded && it.Lane.ID == laneID {
			out = append(out, it)
		}
	}
	if len(out) != 1 {
		e.t.Fatalf("rerun items %q", itemText(out))
	}
	return out[0]
}

// A real failure beside a run that wasn't run still starts a fix round, for
// the failure alone.
func TestFollowNotRunBesideFailure(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.following(ff)
	st := green(l, head)
	unrun := ciRun(l, 20, 1, devlane.CIFail)
	unrun.NotRun = true
	failed := ciRun(l, 30, 1, devlane.CIFail)
	failed.Name = "lint"
	st.Runs = append(st.Runs, unrun, failed)
	ff.jobs = map[int64][]devlane.CIJob{
		20: {{ID: 202, Name: "macos", Attempt: 1, Conclusion: "cancelled", Steps: []string{}}},
		30: {{ID: 302, Name: "vet", Attempt: 1, Conclusion: "failure", Steps: []string{"failure"}}},
	}
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.forgeTick()
	r := e.launches(2)
	if !strings.Contains(r.Spec.Prompt, "Workflow run 30, > lint") || strings.Contains(r.Spec.Prompt, "Workflow run 20") {
		t.Fatalf("prompt:\n%s", r.Spec.Prompt)
	}
	if ci, _, _ := CachedPRSummary(e.lane(l.ID), &st, head, false); ci != "red" {
		t.Fatalf("summary ci %q", ci)
	}
}

// A rerun gh refuses for a run that reads as pending, a failed one whose
// job never ran or a cancelled one, hands nothing back: no fix round reports
// it, so the audit says the run stays pending and the captain gets an item to
// rerun it by hand.
func TestFollowRerunRefusedNotRun(t *testing.T) {
	for name, c := range map[string]struct {
		result string
		notRun bool
	}{"not run": {devlane.CIFail, true}, "cancelled": {devlane.CIOther, false}} {
		t.Run(name, func(t *testing.T) { refusedPending(t, c.result, c.notRun) })
	}
}

func refusedPending(t *testing.T, result string, notRun bool) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ff.rerunErr = errors.New("HTTP 403: Resource not accessible by integration")
	l, head, _ := e.following(ff)
	st := green(l, head)
	r := ciRun(l, 20, 1, result)
	r.NotRun = notRun
	st.Runs = append(st.Runs, r)
	ff.jobs = map[int64][]devlane.CIJob{20: {{ID: 202, Name: "macos", Attempt: 1, Conclusion: "cancelled",
		Steps: []string{}}}}
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.forgeTick()
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.launches(1)
	if got := ff.rerunCalls(); len(got) != 1 {
		t.Fatalf("reruns %q", got)
	}
	rows := e.rerunRows(l.ID)
	if len(rows) != 1 || !strings.Contains(rows[0], "HTTP 403") || !strings.Contains(rows[0], "stays pending") ||
		strings.Contains(rows[0], "handles the failure") {
		t.Fatalf("audit %q", rows)
	}
	if it := rerunNeeded(e, l.ID); !strings.Contains(it.Judge.Lead, "cancelled before any step ran") ||
		!strings.Contains(it.Judge.Lead, "HTTP 403") {
		t.Fatalf("item %+v", it.Judge)
	}
}

// A given-up run's note goes once the delivered head moves on, or once a
// read shows the run passed or gone, and stays while it's red or running.
func TestKeepGivenUp(t *testing.T) {
	st := &devlane.PRStatus{Runs: []devlane.CIRun{{ID: 1, Result: devlane.CIFail}, {ID: 2, Result: devlane.CIPass},
		{ID: 3, Result: devlane.CIPending}}}
	seen := devlane.FollowSeen{GivenUp: []devlane.GivenUp{{Head: "h1", Run: 1}, {Head: "h1", Run: 2},
		{Head: "h1", Run: 3}, {Head: "h1", Run: 4}, {Head: "h0", Run: 1}}}
	keepGivenUp(&seen, st, "h1")
	if want := []devlane.GivenUp{{Head: "h1", Run: 1}, {Head: "h1", Run: 3}}; !reflect.DeepEqual(seen.GivenUp, want) {
		t.Fatalf("kept %+v", seen.GivenUp)
	}
	keepGivenUp(&seen, st, "h2")
	if seen.GivenUp != nil {
		t.Fatalf("kept %+v after the head moved", seen.GivenUp)
	}
}

func TestRunURL(t *testing.T) {
	if got := runURL("https://github.com/o/r/pull/3", 20); got != "https://github.com/o/r/actions/runs/20" {
		t.Fatalf("got %q", got)
	}
	if got := runURL("https://github.com/o/r", 20); got != "" {
		t.Fatalf("got %q", got)
	}
}
