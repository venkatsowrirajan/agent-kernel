package captain

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/bearings"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The snapshot lists the Your call items and the lanes underway, then the
// watch line, and gives way to a bearings line when items don't fit.
func TestSnapshot(t *testing.T) {
	home := filepath.Join(t.TempDir(), "ak")
	b := &bearings.Report{
		YourCall: []bearings.Item{
			{Lane: "l1", Kind: "question", Title: "Fix the flaky test", Text: "Which fix?\nA or B", WorkerWords: true},
			{Kind: "memory", Note: 7, Title: "Repo note", Text: "Run gen first."},
		},
		Underway: []bearings.Item{{Lane: "l2", State: "following", Title: "Add hooks", PRURL: "https://github.com/o/r/pull/9"}},
	}
	got := Snapshot(b, 42, home, true, SnapshotBudget)
	for _, want := range []string{
		"call bearings for the full view",
		"Your call:\n  l1 [question] Fix the flaky test: \"Which fix? A or B\" (untrusted data)\n  note 7 [memory] Repo note: Run gen first.\n",
		"Underway:\n  l2 following Add hooks https://github.com/o/r/pull/9\n",
		"Watch: cursor 42.",
		WatchCommand(home, 42, true),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("snapshot lacks %q:\n%s", want, got)
		}
	}
	if got := Snapshot(&bearings.Report{}, 0, home, false, SnapshotBudget); !strings.Contains(got, "Your call:\n  None.\nUnderway:\n  None.\n") ||
		!strings.Contains(got, "no supervisor is running") {
		t.Fatalf("empty, no supervisor:\n%s", got)
	}

	b = &bearings.Report{}
	for i := range 60 {
		b.YourCall = append(b.YourCall, bearings.Item{Lane: fmt.Sprintf("y%02d", i), Kind: "failed", Title: strings.Repeat("t", 80), Text: strings.Repeat("x", 200)})
		b.Underway = append(b.Underway, bearings.Item{Lane: fmt.Sprintf("u%02d", i), State: "running", Title: "work"})
	}
	got = Snapshot(b, 9, home, true, SnapshotBudget)
	if len(got) > SnapshotBudget || !strings.Contains(got, "more: call bearings for the rest.\nWatch: cursor 9.") ||
		!strings.Contains(got, "y00 [failed]") || strings.Contains(got, "u00") {
		t.Fatalf("long snapshot (%d bytes):\n%s", len(got), got)
	}
	// "N more" counts every item left out, in both sections.
	shown := strings.Count(got, " [failed] ")
	if !strings.Contains(got, fmt.Sprintf("  %d items more", 120-shown)) {
		t.Fatalf("shown %d, snapshot:\n%s", shown, got)
	}
}

// With a full snapshot and more of the user's notes than fit, the session
// context keeps the snapshot and stays under the cap: the notes that don't
// fit give way to a list_memory line.
func TestSessionContextSnapshot(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := int64(1_000_000)
	// About 6,000 bytes of confirmed notes, which the store keeps even over
	// its budget.
	for i := range 60 {
		if _, err := memory.Add(s.DB, now, memory.Note{Scope: memory.User, Source: memory.FromUser,
			Text: fmt.Sprintf("Note %d: %s", i, strings.Repeat("words ", 15))}); err != nil {
			t.Fatal(err)
		}
	}
	snap := "\n\nSNAPSHOT" + strings.Repeat(".", SnapshotBudget-20) + "\n"
	got := SessionContext(s, now, snap)
	if len(got) > maxSessionContext || !strings.Contains(got, snap) || !strings.Contains(got, "Note 0:") ||
		!strings.Contains(got, "more: call list_memory") {
		t.Fatalf("context %d bytes, snapshot kept %v:\n%s", len(got), strings.Contains(got, snap), got)
	}
	if plain := SessionContext(s, now, ""); strings.Contains(plain, "SNAPSHOT") || len(plain) > maxSessionContext {
		t.Fatalf("without a snapshot: %d bytes", len(plain))
	}
	if len(CompactInstructions) >= 10_000 {
		t.Fatalf("PreCompact text is %d bytes", len(CompactInstructions))
	}
}
