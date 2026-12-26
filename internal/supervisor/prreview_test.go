package supervisor

import (
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// TestPRReviews checks what the report lanes on a PR say: the newest finished
// review, whether a later one was submitted, and whether one at the head is
// still on its way.
func TestPRReviews(t *testing.T) {
	pr := &store.Lane{ID: "ldev", Repo: "/r", OriginURL: "git@x:o/r"}
	rep := func(id, state, at, report string) store.Lane {
		return store.Lane{ID: id, Pack: "report", Repo: "/r", PR: 7, State: state, StartAt: at, Report: report}
	}
	other := rep("lother", "done", "h9", "x")
	other.PR = 8
	elsewhere := rep("lelse", "done", "h9", "x")
	elsewhere.Repo, elsewhere.OriginURL = "/s", "git@x:o/s"
	clone := rep("lclone", "closed", "h1", "x")
	clone.Repo, clone.OriginURL = "/clone", "git@x:o/r"
	for _, c := range []struct {
		name    string
		reports []store.Lane
		last    string
		newer   bool
		inHand  bool
	}{
		{"none", nil, "", false, false},
		{"other PRs and repos", []store.Lane{other, elsewhere}, "", false, false},
		{"same origin, other checkout", []store.Lane{clone}, "lclone", false, false},
		{"newest finished wins", []store.Lane{rep("l1", "closed", "h1", "x"), rep("l2", "done", "h2", "y")}, "l2", false, false},
		{"no findings is no review", []store.Lane{rep("l1", "done", "h1", "x"), rep("l2", "closed", "h2", "")}, "l1", true, false},
		{"newer one queued", []store.Lane{rep("l1", "done", "h1", "x"), rep("l2", "queued", "", "")}, "l1", true, true},
		{"newer one failed", []store.Lane{rep("l1", "done", "h1", "x"), rep("l2", "failed", "h2", "")}, "l1", false, false},
		{"running at an old head", []store.Lane{rep("l1", "running", "h1", "")}, "", false, false},
		{"running at the head", []store.Lane{rep("l1", "running", "h2", "")}, "", false, true},
	} {
		r := prReviews(c.reports, pr, 7, "h2")
		last := ""
		if r.last != nil {
			last = r.last.ID
		}
		if last != c.last || r.newer != c.newer || r.inHand != c.inHand {
			t.Errorf("%s: last %q newer %v inHand %v, want %q %v %v", c.name, last, r.newer, r.inHand, c.last, c.newer,
				c.inHand)
		}
	}
}
