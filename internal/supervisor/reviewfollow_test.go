package supervisor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// forkPR is a PR from a fork into the test repo's main: its head is only at
// origin's refs/pull/N/head, as GitHub keeps a fork PR's head, never in the
// repo or on any origin branch.
type forkPR struct {
	e     *env
	clone string // the fork's checkout
	f     *adoptForge
}

const forkAuthor = "fork-author"

// newForkPR makes PR n from a fork with one commit, and a forge that reads it
// as a cross-repo PR by forkAuthor.
func (e *env) newForkPR(ff *followForge, n int) *forkPR {
	e.t.Helper()
	clone := e.t.TempDir()
	git(e.t, clone, "clone", "-q", e.origin, ".")
	git(e.t, clone, "config", "user.email", "fork@example.com")
	git(e.t, clone, "config", "user.name", "Fork")
	p := &forkPR{e: e, clone: clone, f: &adoptForge{threadForge: &threadForge{followForge: ff}, pr: devlane.ExistingPR{
		PR:    devlane.PR{Number: n, URL: "https://github.com/o/r/pull/" + strconv.Itoa(n), State: "OPEN", CrossRepo: true},
		Title: "From a fork", Body: "Please take this.", Branch: "main", Base: "main",
	}}}
	p.f.pr.Author.Login = forkAuthor
	p.push("fork1.txt")
	e.sv.cfg.Forge, e.cfg.Forge = p.f, p.f
	return p
}

// push commits file in the fork and moves the PR's head to it, on origin's
// refs/pull/N/head and in what the forge reads, and returns the head.
func (p *forkPR) push(file string) string {
	t := p.e.t
	t.Helper()
	writeFile(t, p.clone, file, file+"\n")
	git(t, p.clone, "add", file)
	git(t, p.clone, "commit", "-qm", "add "+file)
	head := git(t, p.clone, "rev-parse", "HEAD")
	git(t, p.clone, "push", "-q", "-f", "origin", "HEAD:refs/pull/"+strconv.Itoa(p.f.pr.Number)+"/head")
	p.f.pr.HeadRefOid = head
	return head
}

// status is the PR read at head, green, as the poller sees a fork PR: its
// branch is the fork's, not one the lane has.
func (p *forkPR) status(head string) devlane.PRStatus {
	return devlane.PRStatus{URL: p.f.pr.URL, State: "OPEN", Author: forkAuthor, Head: head, Branch: p.f.pr.Branch,
		Base: p.f.pr.Base, RequiredKnown: true}
}

// adopt enrolls the PR in review-only mode and returns the lane.
func (p *forkPR) adopt() *store.Lane {
	t := p.e.t
	t.Helper()
	id, evID, err := Adopt(p.e.sv.S, p.e.clk.Now(), Command{Repo: p.e.repo, PR: p.f.pr.Number, ReviewOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	p.e.tick()
	if ev, err := store.GetEvent(p.e.sv.S.DB, evID); err != nil || ev.Status != "done" || !strings.Contains(ev.Result, "review") {
		t.Fatalf("adoption: %+v %v", ev, err)
	}
	// The PR read the tick started ends before the test moves the PR.
	p.e.waitForge()
	p.e.tick()
	return p.e.want(id, "following")
}

// A fork PR enrolls in review-only mode: a following lane with no worktree
// or branch, the adopt effect at the PR's head, and a review of that head
// queued. A second enrollment of the PR is refused.
func TestAdoptReviewOnlyFork(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	p := e.newForkPR(ff, 81)
	head := p.f.pr.HeadRefOid
	if exec.Command("git", "-C", e.repo, "cat-file", "-e", head+"^{commit}").Run() == nil {
		t.Fatal("the fork's head is in the repo already")
	}
	e.pinReviewPack()
	l := p.adopt()
	if l.Delivery != devlane.DeliverReview || l.Worktree != "" || l.Branch != "" || l.WorktreeState != "none" ||
		l.StartAt != head || l.BaseBranch != "main" || l.PRURL != p.f.pr.URL || l.Pack != lane.KindDev {
		t.Fatalf("review-only lane %+v", l)
	}
	if seen := devlane.DecodeFollowSeen(l.FollowSeen); seen.Own || seen.Adopted {
		t.Fatalf("follow state %+v", seen)
	}
	if got, err := DeliveredHead(e.sv.S.DB, l.ID); err != nil || got != head {
		t.Fatalf("head %q: %v", got, err)
	}
	// Its repo has PR review off, as the test env sets it: enrolling the PR
	// asks for its reviews anyway.
	if r := e.prReports(l); len(r) != 1 || r[0].StartAt != head || r[0].PRReviewOf != l.ID || r[0].PR != 81 {
		t.Fatalf("reviews of the PR: %+v (skips %q)", r, e.prSkips(l.ID))
	}
	_, evID, err := Adopt(e.sv.S, e.clk.Now(), Command{Repo: e.repo, PR: 81, ReviewOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	if ev, err := store.GetEvent(e.sv.S.DB, evID); err != nil || !strings.Contains(ev.Result, "already belongs to lane "+l.ID) {
		t.Fatalf("second enrollment: %+v %v", ev, err)
	}

	// A fork PR without review-only is still refused.
	_, evID, err = Adopt(e.sv.S, e.clk.Now(), Command{Repo: e.repo, PR: 82})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	if ev, err := store.GetEvent(e.sv.S.DB, evID); err != nil || !strings.Contains(ev.Result, "fork PR") {
		t.Fatalf("fork adopt without review-only: %+v %v", ev, err)
	}
}

// A PR by the account the kernel posts as is marked as the user's own.
func TestAdoptReviewOnlyOwn(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	p := e.newForkPR(ff, 81)
	p.f.pr.Author.Login = "Kernel-Bot" // the forge's login, cased otherwise
	l := p.adopt()
	if seen := devlane.DecodeFollowSeen(l.FollowSeen); !seen.Own {
		t.Fatalf("own PR not marked: %+v", seen)
	}
}

// read sets the PR's read to st and lets the poller read it.
func (p *forkPR) read(st devlane.PRStatus) {
	e := p.e
	e.t.Helper()
	p.f.followForge.set(p.f.pr.URL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.tick()
}

// Each head the PR moves to, by a push the kernel didn't make, gets exactly
// one review, which closes the unfinished review of the head before it.
// Reading a head again adds none, a new base becomes the lane's, and the
// repo's pr_review off doesn't stop any of it. Each review starts at its
// head, which the kernel fetches from refs/pull/N/head.
func TestReviewFollowEachHead(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.pinReviewPack()
	p := e.newForkPR(ff, 81)
	heads := []string{p.f.pr.HeadRefOid}
	ff.set(p.f.pr.URL, p.status(heads[0]))
	l := p.adopt()
	p.read(p.status(heads[0]))
	p.read(p.status(heads[0]))
	heads = append(heads, p.push("fork2.txt"))
	p.read(p.status(heads[1]))
	p.read(p.status(heads[1]))
	heads = append(heads, p.push("fork3.txt"))
	st := p.status(heads[2])
	st.Base = "next"
	p.read(st)

	reports := e.prReports(l)
	if len(reports) != len(heads) {
		t.Fatalf("%d reviews for %d heads: %+v", len(reports), len(heads), reports)
	}
	for i, r := range reports {
		if r.StartAt != heads[i] || r.PRReviewOf != l.ID {
			t.Fatalf("review %d: %+v", i, r)
		}
		if i < len(heads)-1 && (r.State != string(lane.Closed) || r.Verdict != "") {
			t.Fatalf("review %s of an older head is %s (verdict %q), want closed", r.ID, r.State, r.Verdict)
		}
		// Launched, so its worktree was made at its head.
		if len(e.runsOf(r.ID)) == 0 {
			t.Fatalf("review %s never ran (%s: %s)", r.ID, r.State, r.OutcomeReason)
		}
	}
	last := e.lane(reports[2].ID)
	if last.State != string(lane.Running) || git(t, last.Worktree, "rev-parse", "HEAD") != heads[2] {
		t.Fatalf("newest review %s is %s at %s", last.ID, last.State, git(t, last.Worktree, "rev-parse", "HEAD"))
	}
	if got := e.want(l.ID, "following"); got.BaseBranch != "next" || got.Branch != "" || got.Worktree != "" {
		t.Fatalf("lane after the base moved: %+v", got)
	}
	if got, err := DeliveredHead(e.sv.S.DB, l.ID); err != nil || got != heads[2] {
		t.Fatalf("head %q: %v", got, err)
	}
}

// realGit is git as PATH had it when the package loaded, before any test put
// a shim on PATH.
var realGit, realGitErr = exec.LookPath("git")

// gitLog puts a git on PATH that logs each call's arguments, one call a
// line, to the file it returns, then runs the real git.
func gitLog(t *testing.T) string {
	t.Helper()
	if realGitErr != nil {
		t.Fatal(realGitErr)
	}
	// A shim that ran itself as the real git would fork without end.
	for _, tmp := range []string{os.TempDir(), os.Getenv("GOTMPDIR")} {
		if rel, err := filepath.Rel(tmp, realGit); tmp != "" && err == nil && !strings.HasPrefix(rel, "..") {
			t.Fatalf("the real git %s is under %s, so it may be a test's shim", realGit, tmp)
		}
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "git.log")
	script := "#!/bin/sh\nREAL_GIT='" + realGit + "'\n" +
		`[ "$REAL_GIT" -ef "$0" ] && { echo "git shim: REAL_GIT is this shim" >&2; exit 97; }` + "\n" +
		`printf '%s\n' "$*" >>'` + log + "'\n" +
		`exec "$REAL_GIT" "$@"` + "\n"
	if strings.Contains(realGit+log, "'") {
		t.Fatalf("a quote in %s or %s", realGit, log)
	}
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// pushes are the git calls in log that push.
func pushes(t *testing.T, log string) (calls int, push []string) {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		calls++
		if slices.Contains(strings.Fields(line), "push") {
			push = append(push, line)
		}
	}
	return calls, push
}

// reviewOnlyForge is a fork PR's forge that also takes reviews.
type reviewOnlyForge struct {
	*adoptForge
	rf *reviewForge
}

func (f *reviewOnlyForge) PRDescription(ctx context.Context, dir, url string) (*devlane.PR, error) {
	return f.rf.PRDescription(ctx, dir, url)
}

func (f *reviewOnlyForge) CompareDiff(ctx context.Context, dir, url, base, head string) (string, error) {
	return f.rf.CompareDiff(ctx, dir, url, base, head)
}

func (f *reviewOnlyForge) PRReviews(ctx context.Context, dir, url string) ([]devlane.PostedReview, error) {
	return f.rf.PRReviews(ctx, dir, url)
}

func (f *reviewOnlyForge) PostReview(ctx context.Context, dir, url string, r devlane.ReviewRequest) (*devlane.PostedReview, error) {
	return f.rf.PostReview(ctx, dir, url, r)
}

// A head the PR goes back to gets a review again: the review of it that
// the head between closed doesn't count, and the review of the head between
// closes in turn.
func TestReviewFollowHeadReturns(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.pinReviewPack()
	p := e.newForkPR(ff, 81)
	a := p.f.pr.HeadRefOid
	ff.set(p.f.pr.URL, p.status(a))
	l := p.adopt()
	p.read(p.status(a))
	b := p.push("fork2.txt")
	p.read(p.status(b))
	git(t, p.clone, "push", "-q", "-f", "origin", a+":refs/pull/81/head")
	p.f.pr.HeadRefOid = a
	p.read(p.status(a))
	p.read(p.status(a))
	if got, err := DeliveredHead(e.sv.S.DB, l.ID); err != nil || got != a {
		t.Fatalf("head %q: %v", got, err)
	}
	live := map[string]int{}
	for _, r := range e.prReports(l) {
		if !lane.Terminal(lane.State(r.State)) {
			live[r.StartAt]++
		}
	}
	if live[a] != 1 || live[b] != 0 {
		t.Fatalf("PR is back at %s: %d live reviews of it, %d of %s (skips %q)", short(a), live[a], live[b], short(b),
			e.prSkips(l.ID))
	}
}

// A full review cycle with findings on a review-only lane pushes nothing:
// no push effect and no git push. Its review goes out only as a comment at
// the head it reviewed, someone else's description stays as it is, every
// command that would send a worker is refused, and the merge ends the lane
// with nothing to clean up.
func TestReviewFollowNeverPushes(t *testing.T) {
	// Not parallel: the git shim goes on PATH.
	e, ff := newFollowEnv(t)
	e.pinReviewPack()
	p := e.newForkPR(ff, 81)
	head := p.f.pr.HeadRefOid
	rf := &reviewForge{forge: e.fg, state: "OPEN", head: strings.Repeat("2", 40)}
	f := &reviewOnlyForge{adoptForge: p.f, rf: rf}
	e.sv.cfg.Forge, e.cfg.Forge = f, f
	ff.set(p.f.pr.URL, p.status(head))
	log := gitLog(t)

	l := p.adopt()
	review := e.prReports(l)
	if len(review) != 1 {
		t.Fatalf("reviews %+v", review)
	}
	r := review[0]
	runs := e.runsOf(r.ID)
	if len(runs) == 0 {
		t.Fatalf("review %s never ran: %s", r.ID, e.lane(r.ID).OutcomeReason)
	}
	e.hook(runs[len(runs)-1], adapter.HookBusy)
	e.declare(runs[len(runs)-1], worker.Declaration{Kind: worker.Complete,
		Note: verdictReport(head, "blocking") + "\n" + reviewEntry(head, "One blocking finding.")})
	e.tick()
	e.want(r.ID, "done")
	if v, err := store.LanePRVerdict(e.sv.S.DB, r.ID); err != nil || v.Verdict.Count("blocking") != 1 {
		t.Fatalf("verdict %+v %v", v, err)
	}
	if row := e.reviewLogs(r.ID); !strings.Contains(row, "someone else's") || e.fg.bodyEdits != 0 {
		t.Fatalf("review log %q, %d description edits", row, e.fg.bodyEdits)
	}

	for kind, c := range map[string]Command{CmdSteer: {Text: "Fix it."}, CmdRetry: {}, CmdResume: {},
		CmdAnswer: {Answer: "yes", Decision: 1}} {
		if got := e.send(kind, l.ID, c); !strings.Contains(got, "runs no worker. Adopt the PR without -review") {
			t.Errorf("%s on a review-only lane: %q", kind, got)
		}
	}

	// A head that moved since the review posts nothing; at the head it
	// reviewed, it goes as a comment, though it has a blocking finding.
	if got, err := e.postReview(r.ID, Command{}); err != nil || !strings.Contains(got, "rejected: ") ||
		!strings.Contains(got, "head moved") || len(rf.posted) != 0 {
		t.Fatalf("post at a moved head: %q %v, %d posts", got, err, len(rf.posted))
	}
	rf.head = head
	if got, err := e.postReview(r.ID, Command{}); err != nil || !strings.HasPrefix(got, "done: review posted") ||
		len(rf.posted) != 1 || rf.posted[0].Event != devlane.EventComment {
		t.Fatalf("post: %q %v, %+v", got, err, rf.posted)
	}

	st := p.status(head)
	st.State = "MERGED"
	p.read(st)
	if got := e.lane(l.ID); got.State != string(lane.Done) || got.FollowEnd != "merged" {
		t.Fatalf("lane after the merge: %s (%s), end %q", got.State, got.OutcomeReason, got.FollowEnd)
	}
	var cleanups int
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE lane_id = ? AND type = 'kernel.cleanup'`,
		l.ID).Scan(&cleanups); err != nil || cleanups != 0 {
		t.Fatalf("%d cleanups queued: %v", cleanups, err)
	}

	for _, id := range []string{l.ID, r.ID} {
		effs, err := store.LaneEffects(e.sv.S.DB, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range effs {
			if x.Kind == "push" {
				t.Fatalf("lane %s has a push effect: %+v", id, x)
			}
		}
	}
	calls, push := pushes(t, log)
	if calls == 0 {
		t.Fatal("the git shim logged no calls, so it wasn't on PATH")
	}
	if len(push) > 0 {
		t.Fatalf("git pushed: %q", push)
	}
}

// Closing the PR ends the lane too, and closes a review still under way.
func TestReviewFollowClosed(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.pinReviewPack()
	p := e.newForkPR(ff, 81)
	head := p.f.pr.HeadRefOid
	ff.set(p.f.pr.URL, p.status(head))
	l := p.adopt()
	st := p.status(head)
	st.State = "CLOSED"
	p.read(st)
	e.tick()
	if got := e.lane(l.ID); got.State != string(lane.Done) || got.FollowEnd != "closed" ||
		!strings.Contains(got.OutcomeReason, "stopped reviewing") {
		t.Fatalf("lane after the close: %s (%s), end %q", got.State, got.OutcomeReason, got.FollowEnd)
	}
	if r := e.prReports(l); len(r) != 1 || r[0].State != string(lane.Closed) {
		t.Fatalf("reviews after the close: %+v", r)
	}
	// Discard has nothing to remove, and touches no branch of the repo.
	branches := git(t, e.repo, "branch", "--list")
	if got := e.send(CmdDiscard, l.ID, Command{}); !strings.Contains(got, "no worktree or branch") {
		t.Fatalf("discard: %q", got)
	}
	if got := git(t, e.repo, "branch", "--list"); got != branches {
		t.Fatalf("branches %q, then %q", branches, got)
	}
}

// On the user's own PR the review log goes in its description, as on a PR
// the kernel opened.
func TestReviewFollowOwnPRLog(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	e.pinReviewPack()
	p := e.newForkPR(ff, 81)
	p.f.pr.Author.Login = "kernel-bot"
	head := p.f.pr.HeadRefOid
	e.fg.mu.Lock()
	e.fg.prs["fork"] = &devlane.PR{URL: p.f.pr.URL, State: "OPEN", Body: "Mine."}
	e.fg.mu.Unlock()
	ff.set(p.f.pr.URL, p.status(head))
	l := p.adopt()
	r := e.prReports(l)
	if len(r) != 1 || len(e.runsOf(r[0].ID)) == 0 {
		t.Fatalf("reviews %+v", r)
	}
	runs := e.runsOf(r[0].ID)
	e.declare(runs[len(runs)-1], worker.Declaration{Kind: worker.Complete, Note: reviewEntry(head, "Looks right.")})
	e.tick()
	if row := e.reviewLogs(r[0].ID); e.fg.bodyEdits != 1 || !strings.Contains(row, "shows the review of") {
		t.Fatalf("review log %q, %d description edits", row, e.fg.bodyEdits)
	}
}
