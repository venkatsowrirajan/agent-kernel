package supervisor

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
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
