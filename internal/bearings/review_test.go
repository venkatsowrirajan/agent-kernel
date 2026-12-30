package bearings

import (
	"encoding/json"
	"strings"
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
	// A review lane at another checkout of the repo stores under the origin
	// key, and the PR lane finds it. Another repo's verdict on a PR with the
	// same number and head is not this PR's.
	for i, r := range []*store.Lane{
		{ID: "l92", Repo: "/wt/app", OriginURL: "https://github.com/org/app"},
		{ID: "l93", Repo: "/repo/other", OriginURL: "git@github.com:org/other.git"},
	} {
		r.Pack, r.State, r.PR, r.StartAt = "report", "closed", n, pr.Head
		if err := store.InsertLane(s.DB, r); err != nil {
			t.Fatal(err)
		}
		v := store.PRVerdict{Verdict: "approve", Risk: &store.PRRisk{Level: "low"}}
		if err := store.SavePRVerdict(s.DB, r.ID, store.PRRepoKey(r), n, pr.Head, v, clock+10+int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	if got := read().Verdict; got == nil || got.Lane != "l92" {
		t.Fatalf("after reviews from another checkout and another repo: %+v", got)
	}
}

// A review that ran on the PR's head and recorded no typed verdict takes the
// merge_ready item away and says why on the PR's read.
func TestPRReadNoVerdict(t *testing.T) {
	s := fixture(t)
	l, err := store.GetLane(s.DB, "l07")
	if err != nil {
		t.Fatal(err)
	}
	l.ReviewedHead, l.Review = "", ""
	if err := store.SaveLane(s.DB, l, clock); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRepoConfig(s.DB, l.Repo, "{}"); err != nil {
		t.Fatal(err)
	}
	_, _, n, err := devlane.ParsePRURL(l.PRURL)
	if err != nil {
		t.Fatal(err)
	}
	read := func() (*PRRead, bool) {
		b, err := Snapshot(s, Options{Now: clock})
		if err != nil {
			t.Fatal(err)
		}
		var pr *PRRead
		ready := false
		for _, it := range b.Underway {
			if it.Lane == l.ID {
				pr = it.PR
			}
		}
		for _, it := range b.YourCall {
			ready = ready || it.Lane == l.ID && it.Kind == "merge_ready"
		}
		return pr, ready
	}
	pr, ready := read()
	if pr == nil || pr.Head == "" || pr.NoVerdict != "" || !ready {
		t.Fatalf("before a review: %+v, ready %v", pr, ready)
	}
	r := &store.Lane{ID: "l94", Pack: "report", State: "done", Repo: l.Repo, OriginURL: l.OriginURL, PR: n,
		StartAt: pr.Head, Report: "findings"}
	if err := store.InsertLane(s.DB, r); err != nil {
		t.Fatal(err)
	}
	if err := store.Audit(s.DB, store.AuditRow{At: clock, Actor: "kernel", LaneID: r.ID, Action: "pr_verdict_rejected",
		Detail: "malformed verdict block: coverage is missing"}); err != nil {
		t.Fatal(err)
	}
	pr, ready = read()
	if ready || !strings.HasPrefix(pr.NoVerdict, "review ran, no verdict recorded for ") ||
		!strings.HasSuffix(pr.NoVerdict, `(lane l94: "malformed verdict block: coverage is missing")`) {
		t.Fatalf("after a review with no verdict: %+v, ready %v", pr, ready)
	}
}

// A PR report lane's item carries the verdict its report ended in, or none.
func TestReportItemVerdict(t *testing.T) {
	s := fixture(t)
	if _, err := s.DB.Exec(`UPDATE lanes SET pr = 5 WHERE id = 'l08'`); err != nil {
		t.Fatal(err)
	}
	item := func() Item {
		b, err := Snapshot(s, Options{Now: clock})
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range b.YourCall {
			if it.Lane == "l08" && it.Kind == "report" {
				return it
			}
		}
		t.Fatalf("no report item for l08: %+v", b.YourCall)
		return Item{}
	}
	if v := item().Verdict; v != nil {
		t.Fatalf("before a verdict: %+v", v)
	}
	conf := 90
	v := store.PRVerdict{Schema: 1, HeadSHA: "h", Verdict: "request_changes", Risk: &store.PRRisk{Level: "high"},
		Findings: []store.PRFinding{{Severity: "blocking", Where: "a.go", Text: "t", Confidence: &conf},
			{Severity: "ask_user", Where: "a.go", Text: "t", Confidence: &conf}}}
	if err := store.SavePRVerdict(s.DB, "l08", "/repo/app", 5, "h", v, clock); err != nil {
		t.Fatal(err)
	}
	got := item().Verdict
	if got == nil || got.Lane != "l08" || got.Head != "h" || got.Verdict != "request_changes" || got.Risk != "high" ||
		got.Clean || got.Blocking != 1 || got.AskUser != 1 || got.ShouldFix+got.Nit != 0 {
		t.Fatalf("verdict %+v", got)
	}
}

// The PR's cached read carries the latest merged-tree check of its head, and
// none of an older head.
func TestPRReadMergedCheck(t *testing.T) {
	s := fixture(t)
	read := func() *PRRead {
		b, err := Snapshot(s, Options{Now: clock})
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range b.Underway {
			if it.Lane == "l07" {
				if !strings.Contains(Format(b), "merged-tree check") == (it.PR.MergedCheck != nil) {
					t.Fatalf("Format and the read disagree on the merged-tree check:\n%s", Format(b))
				}
				return it.PR
			}
		}
		t.Fatal("l07 isn't underway")
		return nil
	}
	pr := read()
	if pr == nil || pr.Head == "" || pr.MergedCheck != nil {
		t.Fatalf("before a check: %+v", pr)
	}
	m := &store.MergedCheck{LaneID: "l07", Head: pr.Head, Branch: "main", Base: "0123456789abcdef", Status: store.MergedPassed,
		Log: "/l.log", Detail: "checks passed in 3s; log /l.log", StartedAt: clock - 5, EndedAt: clock}
	if err := store.SaveMergedCheck(s.DB, m); err != nil {
		t.Fatal(err)
	}
	got := read().MergedCheck
	if got == nil || got.Status != "passed" || got.Base != m.Base || got.Log != "/l.log" ||
		!strings.Contains(got.Text, "merged onto main at 0123456") {
		t.Fatalf("merged check %+v", got)
	}
	m.Head = "older"
	if err := store.SaveMergedCheck(s.DB, m); err != nil {
		t.Fatal(err)
	}
	if got := read().MergedCheck; got != nil {
		t.Fatalf("a check of an older head shows: %+v", got)
	}
}

// Your call says a green PR is ready to merge only with a clean typed review
// verdict on its exact head. Without one it says what the dashboard's merge
// card says.
func TestMergeReadyNeedsReview(t *testing.T) {
	for _, c := range []struct {
		name, head, want string
	}{
		{"no review", "", "PR green, no PR review on this head at the last forge read"},
		{"clean review of an older head", "old", "PR green, no PR review on this head at the last forge read"},
		{"clean review of this head", "this", "PR ready to merge at the last forge read"},
		{"unclean review of this head", "unclean", "PR green, review not clean at the last forge read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := fixture(t)
			l, err := store.GetLane(s.DB, "l07")
			if err != nil {
				t.Fatal(err)
			}
			_, _, n, err := devlane.ParsePRURL(l.PRURL)
			if err != nil {
				t.Fatal(err)
			}
			f, err := store.GetForgePR(s.DB, l.ID)
			if err != nil {
				t.Fatal(err)
			}
			var st devlane.PRStatus
			if err := json.Unmarshal([]byte(f.Status), &st); err != nil {
				t.Fatal(err)
			}
			head := map[string]string{"old": "an-older-head", "this": st.Head, "unclean": st.Head}[c.head]
			if head != "" {
				r := &store.Lane{ID: "l90", Pack: "report", State: "done", Repo: l.Repo, OriginURL: l.OriginURL,
					PR: n, StartAt: head}
				if err := store.InsertLane(s.DB, r); err != nil {
					t.Fatal(err)
				}
				v := store.PRVerdict{Schema: 1, HeadSHA: head, Verdict: "approve", Risk: &store.PRRisk{Level: "low"}}
				if c.head == "unclean" {
					conf := 90
					v.Verdict = "request_changes"
					v.Findings = []store.PRFinding{{Severity: "should_fix", Text: "t", Confidence: &conf}}
				}
				if err := store.SavePRVerdict(s.DB, r.ID, store.PRRepoKey(r), n, head, v, clock); err != nil {
					t.Fatal(err)
				}
			}
			b, err := Snapshot(s, Options{Now: clock})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, it := range b.YourCall {
				if it.Lane == l.ID && it.Kind == "merge_ready" {
					got = append(got, it.Text)
				}
			}
			if len(got) != 1 || got[0] != c.want {
				t.Fatalf("merge_ready texts %q, want %q", got, c.want)
			}
		})
	}
}
