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

// reviewItems stores a dev lane on PR 7 in state (parked with reason when
// given), a read of the PR at head that has settled at stable, and reports,
// and returns the PR review items prReviewItems raises.
func reviewItems(t *testing.T, state, reason, round, head, stable string, reports ...store.Lane) []AttentionItem {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dev := &store.Lane{ID: "ldev", Pack: lane.KindDev, Title: "dev", Repo: "/r", PRURL: reviewPR,
		Delivery: devlane.DeliverPR, State: state, ParkedReason: reason, FollowRound: round, CreatedAt: 1, UpdatedAt: 1}
	if err := store.InsertLane(s.DB, dev); err != nil {
		t.Fatal(err)
	}
	for i := range reports {
		if err := store.InsertLane(s.DB, &reports[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveForgePR(s.DB, &store.ForgePR{LaneID: "ldev", PRURL: reviewPR, ReadAt: 500,
		Status: `{"state":"OPEN","head":"` + head + `"}`, StableHead: stable, StableAt: 400}); err != nil {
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
	for _, c := range []struct {
		name          string
		state, reason string
		round         string // the follow round the lane is in
		head, stable  string
		reports       []store.Lane
		want          string // kind: text, or "" for no item
	}{
		{name: "never reviewed", state: "following", head: "h3", stable: "h3",
			want: "unreviewed_head: PR 7 head h3 has no review (never reviewed)"},
		{name: "parked on its PR", state: "parked", reason: lane.ReasonFollow, head: "h3", stable: "h3",
			want: "unreviewed_head: PR 7 head h3 has no review (never reviewed)"},
		{name: "parked for a decision", state: "parked", reason: lane.ReasonDecision, head: "h3", stable: "h3"},
		{name: "parked for a decision in a follow round", state: "parked", reason: lane.ReasonDecision, round: "review",
			head: "h3", stable: "h3", want: "unreviewed_head: PR 7 head h3 has no review (never reviewed)"},
		{name: "review done while parked in a follow round", state: "parked", reason: lane.ReasonDecision,
			round: "review", head: "h3", stable: "h3", reports: []store.Lane{rl("l1", "done", "h3", "x", 10)},
			want: "review_unacted: review of PR 7 at h3 finished (lane l1); act or re-review"},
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
		{name: "review with no findings", state: "following", head: "h3", stable: "h3",
			reports: []store.Lane{rl("l1", "done", "h3", "", 10)},
			want:    "unreviewed_head: PR 7 head h3 has no review (never reviewed)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			items := reviewItems(t, c.state, c.reason, c.round, c.head, c.stable, c.reports...)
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
