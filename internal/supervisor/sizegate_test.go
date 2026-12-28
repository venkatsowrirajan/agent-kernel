package supervisor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// commitLines commits file with n lines in r's worktree and reports complete.
func (e *env) commitLines(r *stub.Run, file string, n int) {
	e.t.Helper()
	e.commitSeam(r, file, n, "")
}

// commitSeam is commitLines with seam named in the completion.
func (e *env) commitSeam(r *stub.Run, file string, n int, seam string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(r.Spec.Worktree, file), []byte(strings.Repeat("x\n", n)), 0o644); err != nil {
		e.t.Fatal(err)
	}
	git(e.t, r.Spec.Worktree, "add", ".")
	git(e.t, r.Spec.Worktree, "commit", "-qm", "add "+file)
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "added " + file, Seam: seam})
	e.tick()
}

// noQuestion checks that lane id has no open question.
func (e *env) noQuestion(id string) {
	e.t.Helper()
	if qs, err := store.Decisions(e.sv.S.DB, id, true); err != nil || len(qs) != 0 {
		e.t.Fatalf("open questions %+v, err %v", qs, err)
	}
}

// sizeQuestion checks that lane id parked with the diff size question,
// offering deliver anyway and other.
func (e *env) sizeQuestion(id, lines, other string) store.Decision {
	e.t.Helper()
	l := e.want(id, "parked/decision")
	qs, err := store.Decisions(e.sv.S.DB, id, true)
	if err != nil || len(qs) != 1 || qs[0].Asker != store.AskerKernel || !strings.Contains(qs[0].Question, lines+" lines") ||
		strings.Join(qs[0].Options, "|") != SizeDeliver+"|"+other || qs[0].Recommendation != SizeDeliver || !l.SizeGate.Pending {
		e.t.Fatalf("questions %+v, err %v, gate %+v", qs, err, l.SizeGate)
	}
	if !e.audited(id, "diff_size", lines+" added lines") || !e.audited(id, "diff_size", "parked") {
		e.t.Fatal("parked diff size not audited")
	}
	return qs[0]
}

// steerLines steers following lane id and has its nth run commit file with
// lines lines.
func (e *env) steerLines(id string, n int, file string, lines int) {
	e.t.Helper()
	if res := e.send(CmdSteer, id, Command{Text: "more"}); strings.Contains(res, "answer the") {
		e.t.Fatalf("steer refused: %s", res)
	}
	r := e.launches(n)
	e.hook(r, adapter.HookBusy)
	e.commitLines(r, file, lines)
}

// A first delivery over the limit with no seam named is one coherent piece:
// the gate delivers it without asking, and allows its size.
func TestSizeGateDeliversWithoutSeam(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10})
	id := e.submit("x")
	e.tick()
	e.commitLines(e.launches(1), "big.txt", 11)
	l := e.want(id, "done")
	e.noQuestion(id)
	if l.SizeGate.Pending || l.SizeGate.Allowed != 11 {
		t.Fatalf("gate %+v", l.SizeGate)
	}
	if !e.audited(id, "diff_size", "11 added lines in 1 files, limit 10: over the limit, delivered anyway: no seam named") {
		t.Fatal("delivery over the limit not audited")
	}
}

// A first delivery over the limit whose worker named a seam goes back to be
// split there, with no question. Naming the same seam again doesn't send it
// back twice.
func TestSizeGateSplitsAtNamedSeam(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10})
	id := e.submit("x")
	e.tick()
	seam := "the docs page can be a follow-up PR"
	e.commitSeam(e.launches(1), "big.txt", 11, seam)
	e.want(id, "running")
	e.noQuestion(id)
	if p := e.launches(2).Spec.Prompt; !strings.Contains(p, `named a seam: "`+seam+`". Split it there`) {
		t.Fatalf("worker not told to split at its seam:\n%s", p)
	}
	if remote := git(t, e.repo, "ls-remote", "origin", e.lane(id).Branch); remote != "" {
		t.Fatalf("pushed past the gate: %s", remote)
	}
	if !e.audited(id, "diff_size", "sent back to split at the seam") {
		t.Fatal("split not audited")
	}
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	e.commitSeam(r, "big.txt", 12, seam)
	e.want(id, "done")
	e.noQuestion(id)
}

func TestSizeGateExcludedPathsDontCount(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10, DiffExclude: []string{"*.lock"}})
	id := e.submit("x")
	e.tick()
	r := e.launches(1)
	if err := os.WriteFile(filepath.Join(r.Spec.Worktree, "deps.lock"), []byte(strings.Repeat("x\n", 50)), 0o644); err != nil {
		t.Fatal(err)
	}
	e.commitLines(r, "small.txt", 3)
	e.want(id, "done")
	if !e.audited(id, "diff_size", "3 added lines in 1 files, limit 10: pass") {
		t.Fatal("pass not audited")
	}
}

// On a follow-up round the question offers revise, not split. Deliver anyway
// allows up to 1.5 times the head's lines before asking again, and each
// passing delivery leaves that allowance as it is.
func TestSizeGateFollowRoundGrowsPastAllowance(t *testing.T) {
	t.Parallel()
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 5})
	e.send(CmdSteer, l.ID, Command{Text: "add more"})
	e.commitLines(e.launches(2), "more.txt", 6)
	// hello.txt's one line counts too: the whole PR is measured.
	if q := e.sizeQuestion(l.ID, "7", SizeRevise); !strings.Contains(q.Question, sizeRule) ||
		!strings.Contains(q.Question, "named no seam") {
		t.Fatalf("question %q", q.Question)
	}
	for _, kind := range []string{CmdResume, CmdSteer} {
		if res := e.send(kind, l.ID, Command{Text: "go on"}); !strings.Contains(res, "answer the diff size question") {
			t.Fatalf("%s bypassed the diff size question: %s", kind, res)
		}
	}
	for _, a := range []string{"ship anyway", SizeSplit + "x"} {
		if res := e.send(CmdAnswer, l.ID, Command{Answer: a}); !strings.Contains(res, "deliver anyway or revise") {
			t.Fatalf("wrong answer %q accepted on a follow-up round: %s", a, res)
		}
	}
	e.send(CmdAnswer, l.ID, Command{Answer: SizeDeliver})
	e.tick()
	if v := e.want(l.ID, "following"); v.SizeGate.Allowed != 7 {
		t.Fatalf("gate %+v", v.SizeGate)
	}

	// 10 lines is within 1.5 times 7.
	e.steerLines(l.ID, 3, "more.txt", 9)
	e.want(l.ID, "following")
	if !e.audited(l.ID, "diff_size", "10 added lines in 2 files, limit 5: pass, within the lane's allowance of 7 lines") {
		t.Fatal("pass within the allowance not audited")
	}

	// 11 is past 1.5 times 7: the passing delivery of 10 didn't raise it.
	e.steerLines(l.ID, 4, "more.txt", 10)
	if q := e.sizeQuestion(l.ID, "11", SizeRevise); !strings.Contains(q.Question, "was allowed 7 added lines") ||
		!strings.Contains(q.Question, "follow-up round") || !strings.Contains(q.Question, sizeRule) {
		t.Fatalf("question %q", q.Question)
	}
	e.send(CmdAnswer, l.ID, Command{Answer: SizeRevise})
	e.tick()
	e.want(l.ID, "running")
	if p := e.launches(5).Spec.Prompt; !strings.Contains(p, "trim what this round added") ||
		!strings.Contains(p, "past 1.5 times the 7 the lane was allowed") {
		t.Fatalf("worker not told to revise:\n%s", p)
	}
}

// A question parked on a follow-up round before it offered revise stored
// split, which the dashboard still shows. Split there means revise.
func TestSizeGateOldSplitOptionMeansRevise(t *testing.T) {
	t.Parallel()
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 5})
	e.send(CmdSteer, l.ID, Command{Text: "add more"})
	e.commitLines(e.launches(2), "more.txt", 6)
	q := e.sizeQuestion(l.ID, "7", SizeRevise)
	if _, err := e.sv.S.DB.Exec(`UPDATE decisions SET options = ?, recommendation = ? WHERE id = ?`,
		`["`+SizeDeliver+`","`+SizeSplit+`"]`, SizeSplit, q.ID); err != nil {
		t.Fatal(err)
	}
	if res := e.send(CmdAnswer, l.ID, Command{Answer: SizeSplit}); strings.Contains(res, "answer the diff size question") {
		t.Fatalf("old split option refused: %s", res)
	}
	e.tick()
	e.want(l.ID, "running")
	if p := e.launches(3).Spec.Prompt; !strings.Contains(p, "trim what this round added") {
		t.Fatalf("worker not told to revise:\n%s", p)
	}
	if !e.audited(l.ID, "diff_size", "captain answered revise") {
		t.Fatal("answer not audited as revise")
	}
}

// Lockfiles don't count by default, and a repo's own empty list counts them.
func TestSizeGateDefaultExcludes(t *testing.T) {
	parallelForgeTest(t)
	for _, own := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "own"}[own], func(t *testing.T) {
			e := newEnv(t, hooked, nil)
			rc := devlane.RepoConfig{NoChecks: true, DiffLines: 10}
			if own {
				rc.DiffExclude = []string{}
			}
			e.repoChecks(rc)
			id := e.submit("x")
			e.tick()
			r := e.launches(1)
			for _, f := range []string{"go.sum", "package-lock.json", "Cargo.lock"} {
				if err := os.WriteFile(filepath.Join(r.Spec.Worktree, f), []byte(strings.Repeat("x\n", 50)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			e.commitLines(r, "small.txt", 3)
			e.want(id, "done")
			want := "3 added lines in 1 files, limit 10: pass"
			if own {
				want = "153 added lines in 4 files, limit 10: over the limit"
			}
			if !e.audited(id, "diff_size", want) {
				t.Fatal("pass not audited")
			}
		})
	}
}

// Binary files count no lines, but the question says how many there are
// among the changed files.
func TestSizeGateQuestionCountsBinaryFiles(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10})
	id := e.submit("x")
	e.tick()
	r := e.launches(1)
	for _, f := range []string{"a.png", "b.png"} {
		if err := os.WriteFile(filepath.Join(r.Spec.Worktree, f), []byte(strings.Repeat("\x89PNG\x00\n", 100)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.commitLines(r, "big.txt", 11)
	e.want(id, "done")
	if !e.audited(id, "diff_size", "11 added lines in 3 files (2 binary, whose lines with NUL bytes don't count)") {
		t.Fatal("binary files not counted in the audit")
	}
}

// An adopted PR already over the limit has its size allowed, so its first
// follow-up round doesn't ask, and a round that grows it past 1.5 times that
// does. One within the limit gets no allowance and is gated like any lane.
func TestSizeGateAdoptedPR(t *testing.T) {
	parallelForgeTest(t)
	for _, c := range []struct {
		name            string
		prLines         int
		allowed         int
		audit           string
		rounds          []int // more.txt's lines each follow-up round, the last one parking
		parkedAt, other string
	}{
		{"over", 20, 20, "20 added lines in 1 files, limit 10: allowed as adopted", []int{10, 11}, "31", "was allowed 20 added lines"},
		{"within", 8, 0, "8 added lines in 1 files, limit 10: within limit", []int{4}, "12", ""},
		{"at limit", 10, 0, "10 added lines in 1 files, limit 10: within limit", []int{1}, "11", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ff := newFollowEnv(t)
			e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10})
			// The base moved on origin since this checkout last fetched it, and the
			// PR starts from the new base: adoption must measure against that.
			stale := git(t, e.repo, "rev-parse", "origin/main")
			if err := os.WriteFile(filepath.Join(e.repo, "base.txt"), []byte(strings.Repeat("x\n", 50)), 0o644); err != nil {
				t.Fatal(err)
			}
			git(t, e.repo, "add", ".")
			git(t, e.repo, "commit", "-qm", "base moves")
			git(t, e.repo, "push", "-q", "origin", "main")
			git(t, e.repo, "update-ref", "refs/remotes/origin/main", stale)
			git(t, e.repo, "checkout", "-q", "-b", "hand-opened")
			if err := os.WriteFile(filepath.Join(e.repo, "big.txt"), []byte(strings.Repeat("x\n", c.prLines)), 0o644); err != nil {
				t.Fatal(err)
			}
			git(t, e.repo, "add", ".")
			git(t, e.repo, "commit", "-qm", "big")
			git(t, e.repo, "push", "-q", "origin", "hand-opened")
			head := git(t, e.repo, "rev-parse", "HEAD")
			git(t, e.repo, "checkout", "-q", "main")
			f := &adoptForge{threadForge: &threadForge{followForge: ff}, pr: devlane.ExistingPR{
				PR:    devlane.PR{Number: 81, URL: "https://github.com/o/r/pull/81", State: "OPEN", HeadRefOid: head},
				Title: "Hand opened", Body: "Keep the accepted behavior.", Branch: "hand-opened", Base: "main",
			}}
			ff.forge.prs["hand-opened"] = &f.pr.PR
			e.sv.cfg.Forge, e.cfg.Forge = f, f
			id, _, err := Adopt(e.sv.S, e.clk.Now(), Command{Repo: e.repo, PR: 81})
			if err != nil {
				t.Fatal(err)
			}
			e.tick()
			l := e.want(id, "following")
			if l.SizeGate.Allowed != c.allowed || !e.audited(id, "diff_size", c.audit) {
				t.Fatalf("adoption recorded %+v", l.SizeGate)
			}
			e.waitForge()
			e.tickOnce()
			ff.set(l.PRURL, green(l, head))
			for i, n := range c.rounds {
				e.steerLines(id, i+1, "more.txt", n)
				if i < len(c.rounds)-1 {
					e.want(id, "following")
				}
			}
			q := e.sizeQuestion(id, c.parkedAt, SizeRevise)
			if c.other != "" && !strings.Contains(q.Question, c.other) || c.other == "" && strings.Contains(q.Question, "was allowed") {
				t.Fatalf("question %q", q.Question)
			}
		})
	}
}

// An over-limit follow round whose PR ended meanwhile ends following, as any
// round does, instead of asking about its size.
func TestSizeGatePREndedWins(t *testing.T) {
	parallelForgeTest(t)
	for _, state := range []string{"CLOSED", "MERGED"} {
		t.Run(state, func(t *testing.T) {
			e, ff := newFollowEnv(t)
			l, head, _ := e.following(ff)
			e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 5})
			e.send(CmdSteer, l.ID, Command{Text: "add more"})
			st := green(l, head)
			st.State = state
			ff.set(l.PRURL, st)
			e.commitLines(e.launches(2), "more.txt", 6)
			e.tick()
			v := e.want(l.ID, "done")
			if v.FollowEnd != strings.ToLower(state) || v.SizeGate.Pending {
				t.Fatalf("lane %+v", v)
			}
			if qs, _ := store.Decisions(e.sv.S.DB, l.ID, true); len(qs) != 0 {
				t.Fatalf("open questions %+v", qs)
			}
		})
	}
}

// A PR that ends while the lane waits on the kernel's diff-size or
// review-limit question withdraws the question. Followed again after the PR
// reopens, the lane takes steers instead of waiting on the old answer.
func TestSizeGatePREndsWhileParked(t *testing.T) {
	parallelForgeTest(t)
	for _, question := range []string{"size", "review"} {
		t.Run(question, func(t *testing.T) {
			e, ff := newFollowEnv(t)
			l, head, _ := e.following(ff)
			if question == "size" {
				e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 5})
				e.send(CmdSteer, l.ID, Command{Text: "add more"})
				e.commitLines(e.launches(2), "more.txt", 6)
				e.sizeQuestion(l.ID, "7", SizeRevise)
			} else {
				e.repoChecks(devlane.RepoConfig{NoChecks: true, Review: true, ReviewRounds: 1})
				e.send(CmdSteer, l.ID, Command{Text: "add more"})
				_, rr := e.finish(l.ID, e.launches(2), "more.txt")
				e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges,
					Findings: []store.Finding{{Text: "blocking change", Severity: worker.SevBlocking}}})
				e.tick()
				e.tick()
				if v := e.want(l.ID, "parked/decision"); !v.ReviewCycle.Pending {
					t.Fatalf("not parked on the review limit: %+v", v.ReviewCycle)
				}
			}
			st := green(l, head)
			st.State = "CLOSED"
			ff.set(l.PRURL, st)
			e.clk.Add(e.sv.cfg.FollowEvery)
			e.forgeTick()
			v := e.want(l.ID, "done")
			if v.SizeGate.Pending || v.SizeGate.Head != "" || v.ReviewCycle.Pending || v.ReviewCycle.QuestionHead != "" ||
				v.FollowEnd != "closed" {
				t.Fatalf("lane %+v", v)
			}
			if qs, _ := store.Decisions(e.sv.S.DB, l.ID, true); len(qs) != 0 {
				t.Fatalf("open questions %+v", qs)
			}
			ff.set(l.PRURL, green(l, head))
			e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOn})
			e.want(l.ID, "following")
			n := len(e.ad.Launches())
			if res := e.send(CmdSteer, l.ID, Command{Text: "one more thing"}); strings.Contains(res, "answer the") {
				t.Fatalf("re-followed lane refuses steer over a withdrawn question: %s", res)
			}
			e.tick()
			e.launches(n + 1)
		})
	}
}

// A review-limit flag left set on a lane that isn't parked, by a kernel from
// before questions were cleared when a PR ends, doesn't refuse steers.
func TestStaleReviewQuestionDoesntBlockSteer(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	l = e.lane(l.ID)
	l.ReviewCycle.Pending, l.ReviewCycle.QuestionHead = true, "abc"
	if err := store.SaveLane(e.sv.S.DB, l, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	if res := e.send(CmdSteer, l.ID, Command{Text: "one more thing"}); strings.Contains(res, "answer the") {
		t.Fatalf("stale review question refused a steer: %s", res)
	}
	e.launches(2)
}

// The question and the audit say when the count failed closed.
func TestFilesTextFlagsFailClosed(t *testing.T) {
	got := filesText(devlane.DiffStat{Lines: 9, Files: 3, Binary: 1, Unmatched: 2})
	if !strings.Contains(got, "3 files (1 binary") || !strings.Contains(got, "couldn't place the lines of 2 file(s)") {
		t.Fatalf("got %q", got)
	}
	if got := filesText(devlane.DiffStat{Lines: 9, Files: 3}); got != "3 files" {
		t.Fatalf("got %q", got)
	}
}

// An adoption whose measurement fails removes the worktree it made, so the
// PR's branch isn't left checked out and a later adoption goes through.
func TestAdoptRemovesWorktreeWhenMeasureFails(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.sv.cfg.MaxAttempts = 1
	// A branch with no history in common with main has no merge base to
	// measure from. Only origin has it, as with a PR opened elsewhere.
	f, head := orphanPR(t, e, ff, [][2]string{{"x.txt", "x\n"}}, false)
	adoptFails(t, e)
	if out, err := exec.Command("git", "-C", e.repo, "branch", "--list", "hand-opened").Output(); err != nil || len(out) != 0 {
		t.Fatalf("failed adoption left the branch it made: %q %v", out, err)
	}

	// The PR gets a new push. Adopting again starts from that head, not from
	// a branch the failed try left behind.
	git(t, e.repo, "checkout", "-q", "--detach", head)
	git(t, e.repo, "merge", "-q", "--allow-unrelated-histories", "-m", "join main", "main")
	git(t, e.repo, "push", "-q", "origin", "HEAD:refs/heads/hand-opened")
	f.pr.HeadRefOid = git(t, e.repo, "rev-parse", "HEAD")
	git(t, e.repo, "checkout", "-q", "main")
	again, _, err := Adopt(e.sv.S, e.clk.Now(), Command{Repo: e.repo, PR: 81})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.want(again, "following")
}

// orphanPR pushes a PR branch with no merge base with main to origin, from a
// commit of files, and returns the forge that shows it and its head. With
// keepLocal the local branch stays too, at the PR's head.
func orphanPR(t *testing.T, e *env, ff *followForge, files [][2]string, keepLocal bool) (*adoptForge, string) {
	t.Helper()
	git(t, e.repo, "checkout", "-q", "--orphan", "hand-opened")
	git(t, e.repo, "rm", "-rqf", "--cached", ".")
	// One add per file, in order, so a .gitattributes added after a file
	// doesn't normalize it.
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(e.repo, f[0]), []byte(f[1]), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, e.repo, "add", f[0])
	}
	git(t, e.repo, "commit", "-qm", "unrelated")
	git(t, e.repo, "push", "-q", "origin", "HEAD:refs/heads/hand-opened")
	head := git(t, e.repo, "rev-parse", "HEAD")
	git(t, e.repo, "checkout", "-q", "-f", "main")
	git(t, e.repo, "clean", "-qfdx")
	if !keepLocal {
		git(t, e.repo, "branch", "-q", "-D", "hand-opened")
	}
	f := &adoptForge{threadForge: &threadForge{followForge: ff}, pr: devlane.ExistingPR{
		PR:    devlane.PR{Number: 81, URL: "https://github.com/o/r/pull/81", State: "OPEN", HeadRefOid: head},
		Title: "Hand opened", Body: "Keep the accepted behavior.", Branch: "hand-opened", Base: "main",
	}}
	ff.forge.prs["hand-opened"] = &f.pr.PR
	e.sv.cfg.Forge, e.cfg.Forge = f, f
	return f, head
}

// adoptFails adopts PR 81, whose size can't be measured, and checks that the
// adoption left no lane and no worktree.
func adoptFails(t *testing.T, e *env) {
	t.Helper()
	id, evID, err := Adopt(e.sv.S, e.clk.Now(), Command{Repo: e.repo, PR: 81})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	if ev, err := store.GetEvent(e.sv.S.DB, evID); err != nil || ev.Status != "dead" {
		t.Fatalf("adoption with no merge base: %+v %v", ev, err)
	}
	if _, err := store.GetLane(e.sv.S.DB, id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failed adoption made a lane: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.cfg.Home, "worktrees", id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed adoption left its worktree: %v", err)
	}
	if occupied, _, err := devlane.BranchWorktree(context.Background(), e.repo, "hand-opened"); err != nil || occupied != "" {
		t.Fatalf("branch still checked out at %q: %v", occupied, err)
	}
}

// A fresh checkout of a CRLF blob under a text attribute looks modified to
// git, which refuses to remove it unforced. A failed adoption removes its
// worktree and branch anyway.
func TestAdoptRemovesModifiedLookingWorktree(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.sv.cfg.MaxAttempts = 1
	orphanPR(t, e, ff, [][2]string{{"a.txt", "one\r\ntwo\r\n"}, {".gitattributes", "*.txt text\n"}}, false)
	adoptFails(t, e)
	if out, err := exec.Command("git", "-C", e.repo, "branch", "--list", "hand-opened").Output(); err != nil || len(out) != 0 {
		t.Fatalf("failed adoption left the branch it made: %q %v", out, err)
	}
}

// A local branch that sat at the PR's head before adoption isn't the
// adoption's to delete, so it stays after a failure.
func TestAdoptFailureKeepsExistingBranch(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.sv.cfg.MaxAttempts = 1
	_, head := orphanPR(t, e, ff, [][2]string{{"x.txt", "x\n"}}, true)
	adoptFails(t, e)
	if got := git(t, e.repo, "rev-parse", "refs/heads/hand-opened"); got != head {
		t.Fatalf("local branch at %q, want %s", got, head)
	}
}

// A stacked lane whose parent squash-merged is measured against the base its
// PR now merges into. The captain retargets the PR to main and steers a
// rebase before any follow read sees it, so the lane's base is still the
// parent's old branch, against which the rebased head would count all that
// main gained since.
func TestSizeGateRetargetedStackMeasuresPRBase(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	l, head, _ := e.stacked(ff)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10})

	git(t, e.repo, "checkout", "-q", "main")
	git(t, e.repo, "merge", "-q", "--squash", "ak/lparent")
	git(t, e.repo, "commit", "-qm", "parent (#1)")
	if err := os.WriteFile(filepath.Join(e.repo, "other.txt"), []byte(strings.Repeat("x\n", 50)), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, e.repo, "add", ".")
	git(t, e.repo, "commit", "-qm", "other work")
	git(t, e.repo, "push", "-q", "origin", "main")
	st := green(l, head)
	st.Base = "main"
	ff.set(l.PRURL, st)

	e.send(CmdSteer, l.ID, Command{Text: "rebase onto main"})
	e.tick()
	r := e.launches(2)
	git(t, l.Worktree, "fetch", "-q", "origin")
	git(t, l.Worktree, "rebase", "-q", "--onto", "origin/main", "origin/ak/lparent")
	pr := *e.lane(l.ID)
	if pr.BaseBranch != "ak/lparent" {
		t.Fatalf("lane base %q before the gate; the test needs the stale one", pr.BaseBranch)
	}
	pr.BaseBranch = "main"
	e.round(ff, &pr, r, "fix.txt", "Rebased onto main.")
	if !e.audited(l.ID, "diff_size", "2 added lines in 2 files, limit 10, against main, the PR's base: pass") {
		t.Fatal("pass against the PR's base not audited")
	}
	if v := e.lane(l.ID); v.BaseBranch != "main" {
		t.Fatalf("lane base %q after delivering to the retargeted PR", v.BaseBranch)
	}
}

// Deleted lines don't count: a change that cuts a long file passes.
func TestSizeGateDeletionsDontCount(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10})
	if err := os.WriteFile(filepath.Join(e.repo, "long.md"), []byte(strings.Repeat("old\n", 200)), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, e.repo, "add", ".")
	git(t, e.repo, "commit", "-qm", "long doc")
	git(t, e.repo, "push", "-q", "origin", "main")
	git(t, e.repo, "fetch", "-q", "origin")
	id := e.submit("x")
	e.tick()
	e.commitLines(e.launches(1), "long.md", 3)
	e.want(id, "done")
	if !e.audited(id, "diff_size", "3 added lines in 1 files, limit 10: pass") {
		t.Fatal("pass not audited")
	}
}

// A followed PR that creeps past the limit over several rounds, with no
// deliver anyway from the captain, is asked about: a passing delivery isn't
// an approval, so the repo's limit still applies.
func TestSizeGateFollowRoundsGrowPastLimit(t *testing.T) {
	t.Parallel()
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10})
	for i, n := range []int{5, 9} {
		e.steerLines(l.ID, i+2, "more.txt", n)
		if v := e.want(l.ID, "following"); v.SizeGate.Allowed != 0 {
			t.Fatalf("round %d: gate %+v; a passing delivery allows nothing", i+2, v.SizeGate)
		}
	}
	e.steerLines(l.ID, 4, "more.txt", 10)
	if q := e.sizeQuestion(l.ID, "11", SizeRevise); strings.Contains(q.Question, "was allowed") {
		t.Fatalf("question %q", q.Question)
	}
}

// A follow-up round past its allowance whose worker named a seam goes back
// to be split there, with no question.
func TestSizeGateFollowRoundSplitsAtNamedSeam(t *testing.T) {
	t.Parallel()
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 5})
	e.send(CmdSteer, l.ID, Command{Text: "add more"})
	r := e.launches(2)
	e.hook(r, adapter.HookBusy)
	e.commitSeam(r, "more.txt", 6, "the second helper")
	e.want(l.ID, "running")
	e.noQuestion(l.ID)
	if p := e.launches(3).Spec.Prompt; !strings.Contains(p, `named a seam: "the second helper". Split it there`) ||
		!strings.Contains(p, "follow-up PR") {
		t.Fatalf("worker not told to split at its seam:\n%s", p)
	}
}

// A PR the gate delivered over the limit on its own allows its size, so a
// small follow-up round passes instead of asking.
func TestSizeGateAutoDeliveryAllowsFollowRound(t *testing.T) {
	t.Parallel()
	e, ff := newFollowEnv(t)
	e.repoChecks(devlane.RepoConfig{NoChecks: true, DiffLines: 10})
	id := e.submit("x")
	e.tick()
	r := e.launches(1)
	e.hook(r, adapter.HookBusy)
	e.commitLines(r, "big.txt", 11)
	l := e.want(id, "following")
	if l.SizeGate.Allowed != 11 {
		t.Fatalf("gate %+v after delivering 11 lines over the limit", l.SizeGate)
	}
	e.waitForge()
	e.tickOnce()
	ff.set(l.PRURL, green(l, git(t, l.Worktree, "rev-parse", "HEAD")))
	e.steerLines(id, 2, "fix.txt", 1)
	e.want(id, "following")
	e.noQuestion(id)
	if !e.audited(id, "diff_size", "12 added lines in 2 files, limit 10: pass, within the lane's allowance of 11 lines") {
		t.Fatal("small round within the allowance not audited")
	}
}
