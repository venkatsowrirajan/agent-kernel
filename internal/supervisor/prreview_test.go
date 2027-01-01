package supervisor

import (
	"path/filepath"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

const reviewPR = "https://github.com/o/r/pull/7"

// rl is a report lane on PR 7 of /r, created at t.
func rl(id, state, at, report string, t int64) store.Lane {
	return store.Lane{ID: id, Pack: lane.KindReport, Title: id, Repo: "/r", PR: 7, State: state, StartAt: at,
		Report: report, Delivery: devlane.DeliverNone, CreatedAt: t, UpdatedAt: t}
}

// with returns l changed by f, for a report lane on another PR or repo, say.
func with(l store.Lane, f func(*store.Lane)) store.Lane {
	f(&l)
	return l
}

// reviewCase is a followed PR's state, and the item it should raise.
type reviewCase struct {
	name          string
	state, reason string
	round         string // the follow round the lane is in
	head, stable  string
	due           bool // a read of the PR is due
	failed        bool // the last read of the PR failed
	reports       []store.Lane
	noVerdict     bool   // the reports stored no typed verdict
	want          string // kind: text, or "" for no item
}

// reviewItems stores c's dev lane on PR 7 of /r, a read of the PR at its
// head that has settled at its stable head, and its reports, and returns
// the PR review items prReviewItems raises.
func reviewItems(t *testing.T, c reviewCase) []AttentionItem {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dev := &store.Lane{ID: "ldev", Pack: lane.KindDev, Title: "dev", Repo: "/r", OriginURL: "git@x:o/r",
		PRURL: reviewPR, Delivery: devlane.DeliverPR, State: c.state, ParkedReason: c.reason, FollowRound: c.round,
		CreatedAt: 1, UpdatedAt: 1}
	if err := store.InsertLane(s.DB, dev); err != nil {
		t.Fatal(err)
	}
	for i := range c.reports {
		r := &c.reports[i]
		if err := store.InsertLane(s.DB, r); err != nil {
			t.Fatal(err)
		}
		if r.Report == "" || c.noVerdict {
			continue
		}
		v := store.PRVerdict{Schema: 1, HeadSHA: r.StartAt, Verdict: "request_changes"}
		if err := store.SavePRVerdict(s.DB, r.ID, store.PRRepoKey(r), r.PR, r.StartAt, v, r.CreatedAt); err != nil {
			t.Fatal(err)
		}
	}
	next := int64(600)
	if c.due {
		next = 0
	}
	lastError := ""
	if c.failed {
		lastError = "gh: HTTP 502"
	}
	if err := store.SaveForgePR(s.DB, &store.ForgePR{LaneID: "ldev", PRURL: reviewPR, ReadAt: 500, NextAt: next,
		Status: `{"state":"OPEN","head":"` + c.head + `"}`, StableHead: c.stable, StableAt: 400,
		LastError: lastError}); err != nil {
		t.Fatal(err)
	}
	views, err := ReadStatus(s.DB, 1000, DefaultBusyStale)
	if err != nil {
		t.Fatal(err)
	}
	items, err := prReviewItems(s.DB, views)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

// TestPRReviewItems checks which items a followed PR's review state raises,
// and the gates that keep them from showing too soon or twice.
func TestPRReviewItems(t *testing.T) {
	for _, c := range []reviewCase{
		{name: "never reviewed", state: "following", head: "h3", stable: "h3",
			want: "unreviewed_head: PR 7 head h3 has no review (never reviewed)"},
		{name: "parked on its PR", state: "parked", reason: lane.ReasonFollow, head: "h3", stable: "h3",
			want: "unreviewed_head: PR 7 head h3 has no review (never reviewed)"},
		{name: "parked for a decision", state: "parked", reason: lane.ReasonDecision, head: "h3", stable: "h3"},
		{name: "parked for a decision in a follow round", state: "parked", reason: lane.ReasonDecision, round: "review",
			head: "h3", stable: "h3", want: "unreviewed_head: PR 7 head h3 has no review (never reviewed)"},
		{name: "review done while parked in a follow round", state: "parked", reason: lane.ReasonDecision,
			round: "review", head: "h3", stable: "h3", reports: []store.Lane{rl("l1", "done", "h3", "x", 10)},
			want: "review_unacted: review of PR 7 at h3 finished (lane l1); act or re-review; " +
				"a review fix round is under way on the lane, so the PR is not ready to merge until the kernel " +
				"pushes its commits"},
		{name: "review done while verifying a follow round", state: "verifying", round: "review", head: "h3",
			stable: "h3", reports: []store.Lane{rl("l1", "done", "h3", "x", 10)},
			want: "review_unacted: review of PR 7 at h3 finished (lane l1); act or re-review; " +
				"the lane is verifying new commits for its PR, so the PR is not ready to merge until the kernel " +
				"pushes them"},
		{name: "review done while running a follow round", state: "running", round: "review", head: "h3",
			stable: "h3", reports: []store.Lane{rl("l1", "done", "h3", "x", 10)},
			want: "review_unacted: review of PR 7 at h3 finished (lane l1); act or re-review; " +
				"a review fix round is under way on the lane, so the PR is not ready to merge until the kernel " +
				"pushes its commits"},
		{name: "no review while running a follow round", state: "running", round: "review", head: "h3", stable: "h3"},
		{name: "review done with no verdict", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "done", "h3", "x", 10)}, noVerdict: true,
			want: "review_unacted: PR 7: review ran, no verdict recorded for h3 (lane l1); act or re-review"},
		{name: "head not settled", state: "following", head: "h3", stable: "h2"},
		{name: "older review", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "closed", "h2", "x", 10)},
			want:    "unreviewed_head: PR 7 head h3 has no review (last review at h2)"},
		{name: "review running at the head", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "closed", "h2", "x", 10), rl("l2", "running", "h3", "", 11)}},
		{name: "review queued to fetch a head", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "queued", "", "", 11)}},
		{name: "parked review with no head holds nothing", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "parked", "", "", 11)},
			want:    "unreviewed_head: PR 7 head h3 has no review (never reviewed)"},
		{name: "done review at the head", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "done", "h3", "x", 10)},
			want:    "review_unacted: review of PR 7 at h3 finished (lane l1); act or re-review"},
		{name: "done review, head not settled", state: "following", head: "h3", stable: "h2",
			reports: []store.Lane{rl("l1", "done", "h3", "x", 10)},
			want:    "review_unacted: review of PR 7 at h3 finished (lane l1); act or re-review"},
		{name: "cleaned-up review at the head", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "closed", "h3", "x", 10)}},
		{name: "earlier-submitted lane reviewed the head", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("lA", "closed", "h3", "x", 10), rl("lB", "closed", "h2", "y", 11)}},
		{name: "newer review submitted", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "done", "h3", "x", 10), rl("l2", "queued", "", "", 11)}},
		{name: "earlier-submitted review running at the head", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l0", "running", "h3", "", 9), rl("l1", "done", "h3", "x", 10)}},
		{name: "newer review failed", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "done", "h3", "x", 10), rl("l2", "failed", "h3", "", 11)},
			want:    "review_unacted: review of PR 7 at h3 finished (lane l1); act or re-review"},
		{name: "read due", state: "following", head: "h3", stable: "h3", due: true},
		{name: "read due after a review", state: "following", head: "h3", stable: "h3", due: true,
			reports: []store.Lane{rl("l1", "done", "h3", "x", 10)}},
		{name: "failed read after a review", state: "following", head: "h3", stable: "h3", failed: true,
			reports: []store.Lane{rl("l1", "done", "h3", "x", 10)}},
		{name: "latest review by submit, not update", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{with(rl("lA", "closed", "h1", "x", 10), func(l *store.Lane) { l.UpdatedAt = 20 }),
				rl("lB", "closed", "h2", "y", 11)},
			want: "unreviewed_head: PR 7 head h3 has no review (last review at h2)"},
		{name: "latest review stored first", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("lB", "closed", "h2", "y", 11), rl("lA", "closed", "h1", "x", 10)},
			want:    "unreviewed_head: PR 7 head h3 has no review (last review at h2)"},
		{name: "older review of the head cleaned up", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{with(rl("lA", "closed", "h3", "x", 10), func(l *store.Lane) { l.UpdatedAt = 20 }),
				rl("lB", "done", "h3", "y", 11)},
			want: "review_unacted: review of PR 7 at h3 finished (lane lB); act or re-review"},
		{name: "two done reviews of the head, stored newest first", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("lB", "done", "h3", "y", 11), rl("lA", "done", "h3", "x", 10)},
			want:    "review_unacted: review of PR 7 at h3 finished (lane lB); act or re-review"},
		{name: "queued review at an older head", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "done", "h3", "x", 10), rl("l2", "queued", "h2", "", 11)},
			want:    "review_unacted: review of PR 7 at h3 finished (lane l1); act or re-review"},
		{name: "parked review at the head", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "done", "h3", "x", 10), rl("l2", "parked", "h3", "", 11)},
			want:    "review_unacted: review of PR 7 at h3 finished (lane l1); act or re-review"},
		{name: "review of another PR", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{with(rl("l1", "closed", "h3", "x", 10), func(l *store.Lane) { l.PR = 8 })},
			want:    "unreviewed_head: PR 7 head h3 has no review (never reviewed)"},
		{name: "review in another repo", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{with(rl("l1", "closed", "h3", "x", 10), func(l *store.Lane) {
				l.Repo, l.OriginURL = "/s", "git@x:o/s"
			})},
			want: "unreviewed_head: PR 7 head h3 has no review (never reviewed)"},
		{name: "review from another checkout of the repo", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{with(rl("l1", "closed", "h3", "x", 10), func(l *store.Lane) {
				l.Repo, l.OriginURL = "/clone", "git@x:o/r"
			})}},
		{name: "review with no findings", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "done", "h3", "", 10)},
			want:    "unreviewed_head: PR 7 head h3 has no review (never reviewed)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			items := reviewItems(t, c)
			var got []string
			for _, it := range items {
				got = append(got, it.Kind+": "+it.Note().Text)
			}
			switch {
			case c.want == "" && len(got) != 0:
				t.Fatalf("items %q, want none", got)
			case c.want != "" && (len(got) != 1 || got[0] != c.want):
				t.Fatalf("items %q, want %q", got, c.want)
			}
			if len(items) == 1 && items[0].Kind == AttnUnreviewedHead && items[0].Judge.Verdict.CreatedAt != 400 {
				t.Errorf("item time %d, want 400, when the head settled", items[0].Judge.Verdict.CreatedAt)
			}
		})
	}
}

// TestForgeReadSettlesHead checks that a head counts as settled only once a
// second read shows it, and that its time is when it settled.
func TestForgeReadSettlesHead(t *testing.T) {
	e := newEnv(t, hooked, nil)
	l := &store.Lane{ID: "ldone", Pack: lane.KindDev, Title: "t", Repo: e.repo, PRURL: reviewPR,
		Delivery: devlane.DeliverPR, State: string(lane.Done), CreatedAt: 1, UpdatedAt: 1}
	if err := store.InsertLane(e.sv.S.DB, l); err != nil {
		t.Fatal(err)
	}
	read := func(head string) *store.ForgePR {
		t.Helper()
		st := devlane.PRStatus{URL: reviewPR, State: "OPEN", Head: head, Branch: "b", Base: "main"}
		if err := e.sv.forgeRead(l.ID, &forgeJob{prURL: reviewPR, st: &st}); err != nil {
			t.Fatal(err)
		}
		f, err := store.GetForgePR(e.sv.S.DB, l.ID)
		if err != nil {
			t.Fatal(err)
		}
		e.clk.Add(10)
		return f
	}
	start := e.clk.Now()
	for i, c := range []struct{ head, stable string }{{"h1", ""}, {"h1", "h1"}, {"h2", "h1"}, {"h2", "h2"}, {"h2", "h2"}} {
		f := read(c.head)
		if f.StableHead != c.stable {
			t.Fatalf("read %d of %s: stable head %q, want %q", i+1, c.head, f.StableHead, c.stable)
		}
		if want := map[string]int64{"": 0, "h1": start + 10, "h2": start + 30}[c.stable]; f.StableAt != want {
			t.Fatalf("read %d of %s: settled at %d, want %d", i+1, c.head, f.StableAt, want)
		}
	}
}

// Lanes share a repo by checkout or by origin, whether cloned over ssh or
// https.
func TestSameRepo(t *testing.T) {
	ssh := &store.Lane{Repo: "/a", OriginURL: "git@github.com:o/r.git"}
	for _, c := range []struct {
		name string
		b    store.Lane
		want bool
	}{
		{"https clone", store.Lane{Repo: "/b", OriginURL: "https://github.com/o/r"}, true},
		{"ssh clone", store.Lane{Repo: "/b", OriginURL: "ssh://git@github.com/o/r.git"}, true},
		{"same checkout", store.Lane{Repo: "/a"}, true},
		{"another repo", store.Lane{Repo: "/b", OriginURL: "https://github.com/o/s"}, false},
		{"no origin", store.Lane{Repo: "/b"}, false},
	} {
		if got := sameRepo(ssh, &c.b); got != c.want {
			t.Errorf("%s: sameRepo %v, want %v", c.name, got, c.want)
		}
		if got := sameRepo(&c.b, ssh); got != c.want {
			t.Errorf("%s, swapped: sameRepo %v, want %v", c.name, got, c.want)
		}
	}
	if sameRepo(&store.Lane{Repo: "/a"}, &store.Lane{Repo: "/b"}) {
		t.Error("two checkouts with no origin match")
	}
}
