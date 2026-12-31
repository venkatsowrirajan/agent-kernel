package store

import (
	"path/filepath"
	"reflect"
	"testing"
)

// NextHarvest takes ended runs with a transcript and no usage row, oldest
// first, with the end of the run before on the same file, and a run's usage
// is saved once.
func TestNextHarvest(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := InsertLane(s.DB, &Lane{ID: "l1", Repo: "/r", Title: "t", State: "running"}); err != nil {
		t.Fatal(err)
	}
	run := func(inc int, transcript string, started, ended int64) int64 {
		r := &Run{LaneID: "l1", Incarnation: inc, Token: string(rune('a' + inc)), Adapter: "claude-code",
			Phase: PhaseExited, StartedAt: started, Transcript: transcript}
		if err := InsertRun(s.DB, r); err != nil {
			t.Fatal(err)
		}
		r.EndedAt = ended
		if err := SaveRun(s.DB, r); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	run(1, "", 100, 200) // a harness with no transcript
	first := run(2, "/t/s.jsonl", 300, 400)
	run(3, "/t/s.jsonl", 0, 450) // a launch that never started
	second := run(4, "/t/s.jsonl", 500, 600)
	run(5, "/t/s.jsonl", 700, 0) // still live

	h, err := NextHarvest(s.DB)
	if err != nil || h == nil || h.Run.ID != first || h.From != 0 || h.Run.Transcript != "/t/s.jsonl" {
		t.Fatalf("first: %+v %v", h, err)
	}
	u := &RunUsage{RunID: first, Status: UsageOK, Model: "m", ModelChanges: []string{"a -> b (x)", "b -> c (y)"},
		OutputTokens: 7, CostEstUSD: 0.5, ReadAt: 401}
	if saved, err := SaveRunUsage(s.DB, u); err != nil || !saved {
		t.Fatalf("save: %v %v", saved, err)
	}
	if saved, err := SaveRunUsage(s.DB, &RunUsage{RunID: first, Status: UsageMissing}); err != nil || saved {
		t.Fatalf("second save: %v %v", saved, err)
	}
	if got, err := GetRunUsage(s.DB, first); err != nil || !reflect.DeepEqual(got, u) {
		t.Fatalf("got %+v %v, want %+v", got, err, u)
	}
	if h, err = NextHarvest(s.DB); err != nil || h == nil || h.Run.ID != second || h.From != 400 {
		t.Fatalf("second: %+v %v", h, err)
	}
	if _, err := SaveRunUsage(s.DB, &RunUsage{RunID: second, Status: UsageOK}); err != nil {
		t.Fatal(err)
	}
	if h, err = NextHarvest(s.DB); err != nil || h != nil {
		t.Fatalf("none left: %+v %v", h, err)
	}
}
