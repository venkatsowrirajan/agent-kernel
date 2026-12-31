package store

import (
	"fmt"
	"reflect"
	"testing"
)

func ratio(f float64) *float64 { return &f }

// scoreDB seeds two skills versions and lanes with none: v1 with PRs,
// reviews, merges, questions and rulings, v2 with no PRs at all.
func scoreDB(t *testing.T) *Store {
	t.Helper()
	s := open(t)
	lane := func(l Lane) {
		t.Helper()
		if l.Pack == "" {
			l.Pack = "dev"
		}
		l.Title, l.State = "t "+l.ID, "done"
		if err := InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
	}
	v1, v2 := "v1@aaaaaaaaaa", "v2@bbbbbbbbbb"
	lane(Lane{ID: "old", Skills: v1, FirstCheck: "fail", PRURL: "u0", CreatedAt: 50})
	lane(Lane{ID: "a1", Skills: v1, FirstCheck: "pass", PRURL: "u1", FollowTotal: 2, CreatedAt: 100})
	lane(Lane{ID: "a1-r1", Pack: "review", ReviewOf: "a1", Skills: v1, Verdict: "changes", Severities: true, CreatedAt: 101,
		Findings: []Finding{{Where: "a.go:1", Text: "drops the error", Severity: "blocking"},
			{Text: "a nit", Severity: "nit"}, {Where: "b.go:2", Text: "races", Severity: "blocking"}}})
	lane(Lane{ID: "a1-r2", Pack: "review", ReviewOf: "a1", Verdict: "approve", CreatedAt: 102})
	lane(Lane{ID: "a2", Skills: v1, FirstCheck: "fail", PRURL: "u2", FollowTotal: 1, FollowEnd: "merged", CreatedAt: 110})
	lane(Lane{ID: "a2-r1", Pack: "review", ReviewOf: "a2", Verdict: "changes", Report: "main.go:3 leaks", CreatedAt: 111})
	lane(Lane{ID: "a3", Skills: v1, FollowTotal: 3, CreatedAt: 120})
	// a3 never reached a PR, so its finding and question count only in the failures.
	lane(Lane{ID: "a3-r1", Pack: "review", ReviewOf: "a3", Verdict: "changes", Report: "no tests", CreatedAt: 121})
	lane(Lane{ID: "b1", Skills: v2, FirstCheck: "pass", CreatedAt: 200})
	lane(Lane{ID: "b2", Skills: v2, FirstCheck: "pass", CreatedAt: 210})
	lane(Lane{ID: "b3", Pack: "report", Skills: v2, CreatedAt: 220})
	lane(Lane{ID: "n1", FirstCheck: "fail", PRURL: "u3", FollowTotal: 4, CreatedAt: 300})
	for _, f := range []ForgePR{
		{LaneID: "a1", PRURL: "u1", Status: `{"state":"MERGED"}`, Finished: true},
		{LaneID: "n1", PRURL: "u3", Status: `{"state":"CLOSED"}`, Finished: true},
		{LaneID: "a3", PRURL: "u", Status: ""},
	} {
		if err := SaveForgePR(s.DB, &f); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []Decision{{LaneID: "a1", Question: "v1 or v2?"}, {LaneID: "a2", Question: "which db?"},
		{LaneID: "a2", Question: "which port?"}, {LaneID: "old", Question: "x"}, {LaneID: "a3", Question: "why?"}} {
		if err := InsertDecision(s.DB, &d); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []Ruling{{LaneID: "a1", What: "kept v1", Why: "v2 is unreleased", Cost: "a port"},
		{LaneID: "a2", What: "w", Why: "y", Cost: "c"}, {LaneID: "a2", What: "w2", Why: "y", Cost: "c"}} {
		if err := InsertRuling(s.DB, &r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := UndoRuling(s.DB, 400, 1); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestScorecard(t *testing.T) {
	s := scoreDB(t)
	got, err := Scorecard(s.DB, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := []ScoreRow{
		{Skills: "v1@aaaaaaaaaa", Lanes: 3, Checked: 2, FirstPass: 1, PRs: 2, Blocking: 3, Merged: 2, FollowRounds: 3,
			Questions: 3, Rulings: 3, Undone: 1,
			FirstPassRate: ratio(0.5), BlockingPerPR: ratio(1.5), FollowPerMerge: ratio(1.5), QuestionsPerPR: ratio(1.5)},
		{Skills: "v2@bbbbbbbbbb", Lanes: 2, Checked: 2, FirstPass: 2, FirstPassRate: ratio(1)},
		{Skills: "none", Lanes: 1, Checked: 1, PRs: 1, FirstPassRate: ratio(0), BlockingPerPR: ratio(0),
			QuestionsPerPR: ratio(0)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("scorecard\n%+v\nwant\n%+v", got, want)
	}
	// Since 0 is every lane, the old one too.
	if all, _ := Scorecard(s.DB, 0); all[0].Lanes != 4 || all[0].Questions != 4 || all[0].PRs != 3 {
		t.Fatalf("all time %+v", all[0])
	}
	if none, err := Scorecard(s.DB, 1000); err != nil || len(none) != 0 {
		t.Fatalf("none since: %+v %v", none, err)
	}
}

func TestScoreLaneSkillsExcludesUnlaunched(t *testing.T) {
	s := open(t)
	for _, l := range []Lane{
		{ID: "queued", Pack: "report", State: "queued", CreatedAt: 1},
		{ID: "refused", Pack: "report", State: "failed", CreatedAt: 2},
		{ID: "none", Pack: "report", State: "done", CreatedAt: 3},
		{ID: "review", Pack: "review", State: "running", Skills: "v1@abc", CreatedAt: 4},
	} {
		if err := InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
		if l.ID == "none" || l.ID == "review" {
			if err := InsertRun(s.DB, &Run{LaneID: l.ID, Incarnation: 1, Token: l.ID}); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err := ScoreLaneSkills(s.DB, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []LaneSkills{{Kind: "report", Skills: "none", Lanes: 1}, {Kind: "review", Skills: "v1@abc", Lanes: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("versions %+v, want %+v", got, want)
	}
}

func TestScoreLaneSkillsGroupsRecordedLanes(t *testing.T) {
	s := open(t)
	for _, l := range []Lane{
		{ID: "report", Pack: "report", CreatedAt: 1},
		{ID: "report-retry", Pack: "report", CreatedAt: 2},
		{ID: "review", Pack: "review", Skills: "v1@abc", CreatedAt: 3},
		{ID: "review-again", Pack: "review", Skills: "v1@abc", CreatedAt: 4},
		{ID: "review-v2", Pack: "review", Skills: "v2@def", CreatedAt: 5},
		{ID: "report-v1", Pack: "report", Skills: "v1@abc", CreatedAt: 6},
		{ID: "dev", Pack: "dev", Skills: "v1@abc", CreatedAt: 7},
	} {
		l.State = "done"
		if err := InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
		if err := InsertRun(s.DB, &Run{LaneID: l.ID, Incarnation: 1, Token: l.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if err := InsertRun(s.DB, &Run{LaneID: "report-retry", Incarnation: 2, Token: "retry"}); err != nil {
		t.Fatal(err)
	}
	got, err := ScoreLaneSkills(s.DB, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []LaneSkills{
		{Kind: "report", Skills: "none", Lanes: 2},
		{Kind: "review", Skills: "v1@abc", Lanes: 2},
		{Kind: "review", Skills: "v2@def", Lanes: 1},
		{Kind: "report", Skills: "v1@abc", Lanes: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("groups %+v, want %+v", got, want)
	}
	got, err = ScoreLaneSkills(s.DB, 4)
	if err != nil {
		t.Fatal(err)
	}
	want = []LaneSkills{
		{Kind: "review", Skills: "v1@abc", Lanes: 1},
		{Kind: "review", Skills: "v2@def", Lanes: 1},
		{Kind: "report", Skills: "v1@abc", Lanes: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("groups since 4: %+v, want %+v", got, want)
	}
}

func TestScoreFailures(t *testing.T) {
	s := scoreDB(t)
	got, err := ScoreFailures(s.DB, 100)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, f := range got {
		ids = append(ids, f.LaneID)
	}
	if !reflect.DeepEqual(ids, []string{"a1", "a2", "a3", "n1"}) {
		t.Fatalf("lanes %v", ids)
	}
	a1, a2 := got[0], got[1]
	if a1.Skills != "v1@aaaaaaaaaa" || a1.FirstCheck != "pass" || a1.Title != "t a1" ||
		!reflect.DeepEqual(a1.Blocking, []string{"a.go:1: drops the error", "b.go:2: races"}) ||
		!reflect.DeepEqual(a1.Questions, []string{"v1 or v2?"}) || len(a1.Undone) != 1 || a1.Undone[0].What != "kept v1" {
		t.Fatalf("a1 %+v", a1)
	}
	if a2.FirstCheck != "fail" || !reflect.DeepEqual(a2.Blocking, []string{"main.go:3 leaks"}) || len(a2.Questions) != 2 ||
		len(a2.Undone) != 0 {
		t.Fatalf("a2 %+v", a2)
	}
	if a3 := got[2]; !reflect.DeepEqual(a3.Blocking, []string{"no tests"}) || !reflect.DeepEqual(a3.Questions, []string{"why?"}) {
		t.Fatalf("a3 %+v", a3)
	}
	if n1 := got[3]; n1.Skills != "none" || n1.FirstCheck != "fail" || n1.Blocking != nil {
		t.Fatalf("n1 %+v", n1)
	}
}

// ScoreAttention counts each kind of kernel question and the answers that
// overrode it, judge answers, model-tier proceeds, decide calls and the
// waits per group, all inside the window.
func TestScoreAttention(t *testing.T) {
	s := open(t)
	const since = 1000
	review := []string{"ship anyway", "give it N more rounds", "fail"}
	n := 0
	ask := func(at int64, asker string, opts []string, answer string, verdict int64) {
		t.Helper()
		n++
		d := Decision{LaneID: fmt.Sprint("l", n), Question: "q", Options: opts, CreatedAt: at, Asker: asker}
		if err := InsertDecision(s.DB, &d); err != nil {
			t.Fatal(err)
		}
		var err error
		switch {
		case verdict != 0:
			err = JudgeAnswered(s.DB, at+1, d.ID, verdict, answer)
		case answer != "":
			err = CloseDecisions(s.DB, at+1, d.LaneID, answer)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	ask(since-1, AskerKernel, review, "ship anyway", 0) // before the window
	ask(since, AskerKernel, review, "ship anyway", 0)
	ask(since, AskerKernel, review, " ship anyway\n", 0)
	ask(since, AskerKernel, review, "give it 2 more rounds", 0)
	ask(since, AskerKernel, review, "", 0) // still open
	ask(since, AskerKernel, []string{"deliver anyway", "split"}, "deliver anyway", 0)
	ask(since, AskerKernel, []string{"deliver anyway", "revise"}, "revise", 0)
	ask(since, AskerKernel, []string{"deliver anyway", "retry checks"}, "deliver anyway", 0) // base red, not diff size
	ask(since, AskerKernel, []string{"verify again", "deliver without checks"}, "deliver without checks", 0)
	ask(since, AskerKernel, []string{"verify again", "deliver without checks"}, "verify again", 0)
	ask(since, AskerKernel, []string{"verify again", "deliver without checks"}, "", 0)
	ask(since, AskerWorker, nil, "yes", 0)
	ask(since, AskerWorker, nil, "v2", 7)
	ask(since, AskerWorker, nil, "", 0)     // open
	ask(since-5, AskerWorker, nil, "v1", 8) // before the window
	ask(since, AskerKernel, review, "", 0)  // withdrawn below
	if err := CloseDecisions(s.DB, since+1, fmt.Sprint("l", n), ""); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		tier, action, status string
		at                   int64
	}{
		{"strong", "proceed", "applied", since},
		{"cheap", "proceed", "applied", since + 5},
		{"rule", "proceed", "applied", since},
		{"strong", "proceed", "shadow", since},
		{"strong", "fix", "applied", since},
		{"strong", "proceed", "applied", since - 1},
	} {
		if _, err := s.DB.Exec(`INSERT INTO verdicts (lane_id, event_id, class, tier, subject_occurrence, action, status,
			created_at, decided_at) VALUES ('l1', 1, 'review_done', ?, 'o', ?, ?, ?, ?)`, v.tier, v.action, v.status, v.at, v.at); err != nil {
			t.Fatal(err)
		}
	}
	p := Presence{Mode: Away, Since: since - 10, Preset: PresetDecide}
	if err := StartAway(s.DB, &p); err != nil {
		t.Fatal(err)
	}
	if err := SetPresence(s.DB, p); err != nil {
		t.Fatal(err)
	}
	quote := "Answer worker questions and ask_user findings with your best judgement"
	for _, a := range []struct {
		at               int64
		question, reason string
	}{{since - 1, "Q?", "R."}, {since, "Q?", "R."}, {since + 1, "", ""}, {since + 2, "Rename it?", "Matches -note."}} {
		mandate := quote
		if a.question == "" {
			mandate = "every merge gate holds."
		}
		if err := RecordAwayAction(s.DB, a.at, AwayAction{Action: "answer: yes", Mandate: mandate, Question: a.question,
			Reason: a.reason}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []struct {
		grp              string
		created, cleared int64
	}{
		{"blocking", since, since + 10}, {"blocking", since, since + 20}, {"blocking", since, since + 30},
		{"blocking", since, since + 40}, {"blocking", since, since + 50}, {"blocking", since, 0},
		{"blocking", since - 1, since + 500}, {"ready", since, since + 600}, {"", since, -1},
	} {
		if _, err := s.DB.Exec(`INSERT INTO attention (key, kind, created_at, cleared_at, grp) VALUES (?, 'k', ?, ?, ?)`,
			fmt.Sprint(r), r.created, r.cleared, r.grp); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ScoreAttention(s.DB, since)
	if err != nil {
		t.Fatal(err)
	}
	want := AttentionScore{
		ReviewLimit:   Ratio{2, 5},
		DiffSize:      Ratio{1, 2},
		NoChecks:      Ratio{1, 3},
		JudgeAnswers:  Ratio{1, 2},
		ModelProceed:  Ratio{2, 3},
		DecideCalls:   Ratio{2, 3},
		Waits:         []GroupWait{{"blocking", 5, 30, 50}, {"ready", 1, 600, 600}},
		ReviewMinutes: "not measured",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}
