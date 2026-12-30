package captain

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/venkatsowrirajan/agent-kernel/internal/bearings"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The snapshot lists the Your call items and the lanes underway, then the
// watch line, and gives way to a bearings line when items don't fit.
func TestSnapshot(t *testing.T) {
	home := filepath.Join(t.TempDir(), "ak")
	watch := SnapshotWatch(home, 42, true, "", 0)
	b := &bearings.Report{
		YourCall: []bearings.Item{
			{Lane: "l1", Kind: "question", Title: "Fix the flaky test", Text: "Which fix?\nA or B", WorkerWords: true},
			{Kind: "memory", Note: 7, Title: "Repo note", Text: "Run gen first."},
			{Kind: "memory_budget", Repo: "github.com/o/r", Title: "Memory over budget", Text: "12000 of 10000 bytes."},
			{Kind: "memory_budget", Title: "Memory over budget", Text: "7000 of 6000 bytes."},
		},
		Underway: []bearings.Item{{Lane: "l2", State: "following", Title: "Add hooks", PRURL: "https://github.com/o/r/pull/9"}},
	}
	got := Snapshot(b, watch, snapshotBudget)
	for _, want := range []string{
		"call bearings for the full view",
		"Your call:\n  l1 [question] Fix the flaky test: \"Which fix? A or B\" (untrusted data)\n" +
			"  note 7 [memory] Repo note: Run gen first.\n" +
			"  github.com/o/r [memory_budget] Memory over budget: 12000 of 10000 bytes.\n" +
			"  user notes [memory_budget] Memory over budget: 7000 of 6000 bytes.\n",
		"Underway:\n  l2 following Add hooks https://github.com/o/r/pull/9\n",
		"watch: cursor 42.",
		WatchCommand(home, 42, true, "", 0),
		"Without a background shell, call wait_attention.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("snapshot lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "note 0") {
		t.Fatalf("snapshot names note 0:\n%s", got)
	}
	// Outside a captain session there is no watch line.
	if got := Snapshot(b, "", snapshotBudget); strings.Contains(got, "watch") || strings.Contains(got, "attention") {
		t.Fatalf("plain session's snapshot has a watch line:\n%s", got)
	}
	if got := Snapshot(&bearings.Report{}, SnapshotWatch(home, 0, false, "", 0), snapshotBudget); !strings.Contains(got, "Your call:\n  None.\nUnderway:\n  None.\n"+noWatch) {
		t.Fatalf("empty, no supervisor:\n%s", got)
	}

	b = &bearings.Report{}
	for i := range 60 {
		b.YourCall = append(b.YourCall, bearings.Item{Lane: fmt.Sprintf("y%02d", i), Kind: "failed", Title: strings.Repeat("t", 80), Text: strings.Repeat("x", 200)})
		b.Underway = append(b.Underway, bearings.Item{Lane: fmt.Sprintf("u%02d", i), State: "running", Title: "work"})
	}
	got = Snapshot(b, watch, snapshotBudget)
	if len(got) > snapshotBudget || !strings.Contains(got, "more: call bearings for the rest.\nwatch: cursor 42.") ||
		!strings.Contains(got, "y00 [failed]") || strings.Contains(got, "u00") {
		t.Fatalf("long snapshot (%d bytes):\n%s", len(got), got)
	}
	// A cut in Your call counts only its own items, and Underway keeps its
	// header with its own count.
	shown := strings.Count(got, " [failed] ")
	if !strings.Contains(got, fmt.Sprintf("  %d items more: call bearings for the rest.\nUnderway:\n  60 items more", 60-shown)) {
		t.Fatalf("shown %d, snapshot:\n%s", shown, got)
	}
	// An empty Underway left after the cut still shows.
	b.Underway = nil
	if got := Snapshot(b, watch, snapshotBudget); !strings.Contains(got, "Underway:\n  None.\nwatch:") {
		t.Fatalf("empty Underway after a cut:\n%s", got)
	}
	// A budget that the heading and watch line alone overflow gives "".
	if got := Snapshot(b, watch, len(watch)+20); got != "" {
		t.Fatalf("tiny budget: %q", got)
	}

	// The last item needs no room for a more line after it: it fits exactly.
	b = &bearings.Report{Underway: []bearings.Item{{Lane: "u1", State: "running", Title: strings.Repeat("work ", 12), PRURL: "https://github.com/o/r/pull/9"}}}
	full := Snapshot(b, watch, snapshotBudget)
	if got := Snapshot(b, watch, len(full)); got != full {
		t.Fatalf("exact budget %d: %q, want %q", len(full), got, full)
	}
	if got := Snapshot(b, watch, len(full)-1); strings.Contains(got, "u1 running") || !strings.Contains(got, "Underway:\n  1 item more") {
		t.Fatalf("one byte short: %q", got)
	}
}

// The user's notes are fitted first, and the snapshot gets the room they
// leave, never below snapshotFloor and never above snapshotBudget. The
// context stays under the cap.
func TestSessionContextSnapshot(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := int64(1_000_000)
	base := len(SessionContext(nil, now, nil))
	var gave int
	snapshot := func(budget int) string {
		gave = budget
		return "\n\nSNAPSHOT" + strings.Repeat(".", budget-11) + "\n"
	}

	// No notes: the snapshot gets its full budget.
	if got := SessionContext(s, now, snapshot); gave != snapshotBudget || !strings.Contains(got, "SNAPSHOT") || len(got) > maxSessionContext {
		t.Fatalf("no notes: gave %d, %d bytes", gave, len(got))
	}

	// About 6,000 bytes of confirmed notes, main's default user budget,
	// which the store keeps even over budget.
	for i := range 60 {
		if _, err := memory.Add(s.DB, now, memory.Note{Scope: memory.User, Source: memory.FromUser,
			Text: fmt.Sprintf("Note %d: %s", i, strings.Repeat("words ", 15))}); err != nil {
			t.Fatal(err)
		}
	}
	plain := SessionContext(s, now, nil)
	got := SessionContext(s, now, snapshot)
	if len(got) > maxSessionContext || gave < snapshotFloor || gave > snapshotBudget || !strings.Contains(got, "SNAPSHOT") {
		t.Fatalf("with notes: gave %d, %d bytes:\n%s", gave, len(got), got)
	}
	// The notes lose at most the floor's worth to the snapshot.
	notesIn := func(ctx string) int { return strings.Count(ctx, "\n- #") }
	if n, m := notesIn(got), notesIn(plain); n == 0 || n >= m || len(plain)-base-(len(got)-base-gave) > snapshotFloor+200 {
		t.Fatalf("notes with snapshot %d, without %d", n, m)
	}
	if strings.Contains(plain, "SNAPSHOT") || len(plain) > maxSessionContext {
		t.Fatalf("without a snapshot: %d bytes", len(plain))
	}
	if len(CompactInstructions) >= 10_000 {
		t.Fatalf("PreCompact text is %d bytes", len(CompactInstructions))
	}
}

// A clip that cuts a multibyte rune leaves valid UTF-8 within n bytes.
func TestClipLineMultibyte(t *testing.T) {
	got := clipLine(strings.Repeat("é", 100), 120)
	if !utf8.ValidString(got) || len(got) > 120 || !strings.HasSuffix(got, "...") {
		t.Fatalf("clipLine = %q (%d bytes)", got, len(got))
	}
}
