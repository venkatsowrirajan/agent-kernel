package captain

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func TestAwayPresetDecide(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ak.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := int64(100)
	svc := &Service{S: s, Home: t.TempDir(), Clock: func() int64 { return now }}
	c := connect(t, svc)
	if _, bad := c.call("set_mode", map[string]any{"mode": "away", "preset": "merge-all"}); !bad {
		t.Fatal("unknown preset accepted")
	}
	if _, bad := c.call("set_mode", map[string]any{"mode": "quiet", "preset": "decide"}); !bad {
		t.Fatal("preset accepted outside away mode")
	}
	c.ok("set_mode", map[string]any{"mode": "away", "preset": "decide"}, "away mode is on", "preset decide",
		"never discard lanes")
	// The preset is stored with the mode, so a new store and service (a
	// restart) still report it.
	s2, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	svc2 := &Service{S: s2, Home: svc.Home, Clock: svc.Clock}
	c2 := connect(t, svc2)
	c2.ok("set_mode", nil, "mode: away (preset decide) since", "delegated these calls explicitly")

	for _, l := range []*store.Lane{{ID: "lask", Pack: "dev", State: "parked", ParkedReason: "decision"},
		{ID: "lold", Pack: "dev", State: "failed"}} {
		if err := store.InsertLane(s.DB, l); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.InsertDecision(s.DB, &store.Decision{LaneID: "lask", Question: "Which license?", CreatedAt: 100}); err != nil {
		t.Fatal(err)
	}
	judge := "Answer worker questions and ask_user findings with your best judgement"
	now = 110
	if _, bad := c2.call("answer_question", map[string]any{"lane": "lask", "answer": "MIT", "mandate": judge}); !bad {
		t.Fatal("judgement call without a reason accepted")
	}
	c2.ok("answer_question", map[string]any{"lane": "lask", "answer": "MIT", "mandate": judge,
		"reason": "The repo's other packages use MIT."}, "queued")
	c2.ok("record_away_action", map[string]any{"action": "Kept the flag name; review approved.", "mandate": judge,
		"question": "ask_user: rename -note?", "reason": "The flag is documented."}, "recorded")
	c2.ok("record_away_action", map[string]any{"action": "Merged #12 at abc123.",
		"mandate": "every merge gate holds."}, "recorded")
	// No preset lifts the hard limits.
	if out, bad := c2.call("discard_lane", map[string]any{"lane": "lold"}); !bad || !strings.Contains(out, "stays with the user") {
		t.Fatalf("discard under decide: %s", out)
	}

	out := c2.ok("set_mode", map[string]any{"mode": "present"})
	actions := strings.Index(out, "actions under the mandate")
	calls := strings.Index(out, "judgement calls the user delegated")
	waiting := strings.Index(out, "waiting on the user and why")
	if actions < 0 || calls < actions || waiting < calls {
		t.Fatalf("return brief sections:\n%s", out)
	}
	if a := out[actions:calls]; !strings.Contains(a, "Merged #12") || strings.Contains(a, "MIT") {
		t.Fatalf("actions section:\n%s", a)
	}
	for _, want := range []string{"Which license?", "answer: MIT", "The repo's other packages use MIT.",
		"ask_user: rename -note?", "The flag is documented."} {
		if !strings.Contains(out[calls:waiting], want) {
			t.Fatalf("judgement calls miss %q:\n%s", want, out[calls:waiting])
		}
	}
	if !strings.Contains(out, "preset decide: ") {
		t.Fatalf("mandate words miss the preset:\n%s", out)
	}
	if _, bad := c2.call("answer_question", map[string]any{"lane": "lask", "answer": "MIT", "reason": "R."}); !bad {
		t.Fatal("reason accepted while present")
	}
}

func TestAwayPresetMergeApproved(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := connect(t, &Service{S: s, Home: t.TempDir(), Clock: func() int64 { return 100 }})
	c.ok("set_mode", map[string]any{"mode": "away", "preset": "merge-approved"}, "preset merge-approved")
	if _, bad := c.call("record_away_action", map[string]any{"action": "Answered.", "mandate": "every merge gate holds.",
		"question": "Q?", "reason": "R."}); !bad {
		t.Fatal("judgement call accepted under merge-approved")
	}
	// New words go on top and keep the preset; none drops it.
	c.ok("set_mode", map[string]any{"mode": "away", "instructions": "Retry flaky lanes once."},
		"preset merge-approved", "Retry flaky lanes once.")
	c.ok("set_mode", nil, "mode: away (preset merge-approved)")
	c.ok("record_away_action", map[string]any{"action": "Merged #3.", "mandate": "every merge gate holds."}, "recorded")
	c.ok("set_mode", map[string]any{"mode": "away", "preset": "none"})
	out := c.ok("set_mode", nil, "Retry flaky lanes once.")
	if strings.Contains(out, "preset") {
		t.Fatalf("preset not dropped:\n%s", out)
	}
}

// A preset's words cover only what the preset grants: merges, and under
// decide, answers. Every other command needs the user's own words.
func TestAwayPresetQuoteScope(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := store.InsertLane(s.DB, &store.Lane{ID: "lask", Pack: "dev", State: "parked", ParkedReason: "decision"}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertDecision(s.DB, &store.Decision{LaneID: "lask", Question: "Which license?", CreatedAt: 100}); err != nil {
		t.Fatal(err)
	}
	c := connect(t, &Service{S: s, Home: t.TempDir(), Clock: func() int64 { return 100 }})
	merge := "every merge gate holds."
	c.ok("set_mode", map[string]any{"mode": "away", "preset": "merge-approved"})
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"answer_question", map[string]any{"lane": "lask", "answer": "MIT", "mandate": merge}},
		{"steer_lane", map[string]any{"lane": "lask", "text": "Use MIT.", "mandate": merge}},
		{"retry_lane", map[string]any{"lane": "lask", "mandate": merge}},
	} {
		if out, bad := c.call(tc.tool, tc.args); !bad || !strings.Contains(out, "merge sentence covers only") {
			t.Fatalf("%s quoting merge-approved accepted: %s", tc.tool, out)
		}
	}
	if _, bad := c.call("record_away_action", map[string]any{"action": "Kept the flag name.",
		"mandate": "Hold every worker question, ask_user finding and ambiguous case for the user."}); !bad {
		t.Fatal("recorded action quoting the hold sentence accepted")
	}
	judge := "Answer worker questions and ask_user findings with your best judgement"
	c.ok("set_mode", map[string]any{"mode": "away", "preset": "decide"})
	if _, bad := c.call("record_away_action", map[string]any{"action": "Kept the flag name.", "mandate": judge}); !bad {
		t.Fatal("recorded call quoting the decide sentence without a question and reason accepted")
	}
	if out, bad := c.call("steer_lane", map[string]any{"lane": "lask", "text": "Use MIT.", "mandate": judge}); !bad {
		t.Fatalf("steer quoting decide accepted: %s", out)
	}
	c.ok("answer_question", map[string]any{"lane": "lask", "answer": "MIT", "mandate": judge, "reason": "Matches the repo."}, "queued")
	// The user's own words still cover what they say.
	c.ok("set_mode", map[string]any{"mode": "away", "instructions": "Steer lask to MIT if it asks."})
	c.ok("steer_lane", map[string]any{"lane": "lask", "text": "Use MIT.", "mandate": "Steer lask to MIT if it asks."}, "queued")
	actions, err := store.AwayActions(s.DB, -1, 0, 200)
	if err != nil || len(actions) != 2 {
		t.Fatalf("actions: %+v, %v", actions, err)
	}
}

// decide may answer the kernel's gate questions, but no answer authorizes a
// merge: the mode line says so, and only the merge sentence covers a merge.
func TestAwayPresetDecideNoMergeWithoutVerdict(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := connect(t, &Service{S: s, Home: t.TempDir(), Clock: func() int64 { return 100 }})
	c.ok("set_mode", map[string]any{"mode": "away", "preset": "decide"})
	c.ok("set_mode", nil, "gate questions (diff size", "No answer, including ship anyway at a review limit",
		"merge a PR only when its review verdict on the exact head is merge")
	if _, bad := c.call("record_away_action", map[string]any{"action": "Merged #9 after ship anyway.",
		"mandate": "This includes the kernel's own gate questions (diff size, no checks, review limit)"}); !bad {
		t.Fatal("a merge quoting the gate-question sentence was recorded")
	}
	c.ok("record_away_action", map[string]any{"action": "Merged #9 at abc123 on a merge verdict.",
		"mandate": "is a clean merge (0 blocking, 0 should_fix)"}, "recorded")
}
