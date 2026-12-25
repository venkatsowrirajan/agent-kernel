package bearings

import (
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func TestReviewConfigurationInSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name, laneReview, repoConfig, want string
		ready                              bool
	}{
		{"default off", "", "{}", "none", true},
		{"repo off", "", `{"review":true,"no_review":true}`, "none", true},
		{"repo on", "", `{"review":true}`, "pending", false},
		{"lane on", "on", "{}", "pending", false},
		{"lane off overrides repo", "off", `{"review":true}`, "none", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t)
			l, err := store.GetLane(s.DB, "l07")
			if err != nil {
				t.Fatal(err)
			}
			l.ReviewedHead, l.Review = "", tc.laneReview
			if err := store.SaveLane(s.DB, l, clock); err != nil {
				t.Fatal(err)
			}
			if err := store.SetRepoConfig(s.DB, l.Repo, tc.repoConfig); err != nil {
				t.Fatal(err)
			}
			b, err := Snapshot(s, Options{Now: clock})
			if err != nil {
				t.Fatal(err)
			}
			found, ready := false, false
			for _, it := range b.Underway {
				if it.Lane == l.ID {
					found = it.PR != nil && it.PR.Review == tc.want
				}
			}
			for _, it := range b.YourCall {
				ready = ready || it.Lane == l.ID && it.Kind == "merge_ready"
			}
			if !found || ready != tc.ready {
				t.Fatalf("want review %s, ready %v; matching review=%v, ready=%v", tc.want, tc.ready, found, ready)
			}
		})
	}
}

// The PR's cached read carries the newest typed review verdict on its head,
// and clean means approve with no blocking, should_fix or ask_user finding.
func TestPRReadVerdict(t *testing.T) {
	s := fixture(t)
	l, err := store.GetLane(s.DB, "l07")
	if err != nil {
		t.Fatal(err)
	}
	_, _, n, err := devlane.ParsePRURL(l.PRURL)
	if err != nil {
		t.Fatal(err)
	}
	read := func() *PRRead {
		b, err := Snapshot(s, Options{Now: clock})
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range b.Underway {
			if it.Lane == l.ID {
				return it.PR
			}
		}
		t.Fatal("l07 isn't underway")
		return nil
	}
	pr := read()
	if pr == nil || pr.Head == "" || pr.Verdict != nil {
		t.Fatalf("before a verdict: %+v", pr)
	}
	conf := 90
	for i, c := range []struct {
		lane, verdict, sev string
		clean              bool
	}{
		{"l90", "request_changes", "ask_user", false},
		{"l91", "approve", "nit", true},
	} {
		v := store.PRVerdict{Schema: 1, HeadSHA: pr.Head, Verdict: c.verdict, Risk: &store.PRRisk{Level: "low"},
			Findings: []store.PRFinding{{Severity: c.sev, Text: "t", Confidence: &conf}}}
		if err := store.SavePRVerdict(s.DB, c.lane, l.Repo, n, pr.Head, v, clock+int64(i)); err != nil {
			t.Fatal(err)
		}
		got := read().Verdict
		if got == nil || got.Lane != c.lane || got.Clean != c.clean || got.AskUser+got.Nit != 1 {
			t.Fatalf("%s: verdict %+v", c.lane, got)
		}
	}
	// A verdict on another head says nothing of this one.
	if err := store.SavePRVerdict(s.DB, "l91", l.Repo, n, "other", store.PRVerdict{Verdict: "approve"}, clock+9); err != nil {
		t.Fatal(err)
	}
	if got := read().Verdict; got == nil || got.Lane != "l90" {
		t.Fatalf("after another head: %+v", got)
	}
}
