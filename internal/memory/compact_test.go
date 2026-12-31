package memory

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// smallRepo registers the repo with a 1000-byte budget for its notes, and
// config's other settings.
func smallRepo(t *testing.T, s *store.Store, config string) {
	t.Helper()
	r := store.Repo{Name: "r", Path: "/src/r", Origin: "https://" + repo, Config: `{"memory_budget":1000` + config + `}`}
	if err := store.InsertRepo(s.DB, &r); err != nil {
		t.Fatal(err)
	}
}

func repoNote(t *testing.T, s *store.Store, text string) store.Memory {
	t.Helper()
	return add(t, s, 1, Note{Scope: Repo, Repo: repo, Text: text}).Note
}

func liveTexts(t *testing.T, s *store.Store) []string {
	t.Helper()
	ms, err := store.ListMemory(s.DB, key{Repo, repo, 0}.filter(Active, Unreviewed))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range ms {
		out = append(out, m.Text)
	}
	slices.Sort(out)
	return out
}

func compact(t *testing.T, s *store.Store, ps ...Proposal) Pass {
	t.Helper()
	p, err := Compact(s.DB, 2, ps)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// One pass brings a repo over its budget back within it, records what
// each new note replaced, and undoing it brings back the notes as they were,
// a confirmed worker note still confirmed.
func TestCompactBringsScopeWithinBudget(t *testing.T) {
	s := open(t)
	smallRepo(t, s, "")
	const slow = "Run go test ./internal/supervisor with -timeout 35m, since a full run of that package takes about " +
		"eleven minutes on the kernel host and the default timeout of ten minutes kills it before it ends. The same " +
		"holds for ./internal/devlane, so give both packages the longer timeout whenever you test them in full. " +
		"cmd/ak needs about five and a half minutes, which fits the default, but a loaded host can stretch it."
	a := repoNote(t, s, slow)
	b := repoNote(t, s, slow+" Run them in the background.")
	c := learned(t, s, 1, "In the background: "+slow)
	before := liveTexts(t, s)
	if o, err := overage(s.DB, 1, key{Repo, repo, 0}); err != nil || o == nil || !o.Compact {
		t.Fatalf("overage before %+v %v, want over with compaction on", o, err)
	}
	pass := compact(t, s, Proposal{IDs: []int64{a.ID, b.ID, c.ID}, Text: slow + " Run them in the background."})
	if len(pass.Applied) != 1 || len(pass.Rejected) != 0 || pass.Over != nil {
		t.Fatalf("pass %+v", pass)
	}
	ch := pass.Applied[0]
	if ch.New.Source != FromUser {
		t.Fatalf("the merged note's source is %q, want the user's", ch.New.Source)
	}
	if want := fmt.Sprintf("forget #%d, restore #%d #%d #%d", ch.New.ID, a.ID, b.ID, c.ID); ch.Undo() != want {
		t.Fatalf("undo %q, want %q", ch.Undo(), want)
	}
	if old := get(t, s, a.ID); old.Status != Archived || old.ReplacedBy != ch.New.ID {
		t.Fatalf("#%d after the pass: %+v", a.ID, old)
	}
	// Undo: forget each new note, restore the originals.
	for _, ch := range pass.Applied {
		if _, err := Forget(s.DB, 3, []int64{ch.New.ID}, "undo compaction", ByUser); err != nil {
			t.Fatal(err)
		}
		for _, old := range ch.From {
			if _, err := Restore(s.DB, 3, old.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if after := liveTexts(t, s); !slices.Equal(after, before) {
		t.Fatalf("after undo %q, want %q", after, before)
	}
	// The worker's note the user confirmed comes back confirmed, not unreviewed.
	ms, err := store.ListMemory(s.DB, key{Repo, repo, 0}.filter(Unreviewed))
	if err != nil || len(ms) != 0 {
		t.Fatalf("unreviewed after undo: %+v %v", ms, err)
	}
}

// Notes only the user changes stay as they are, whatever the proposal.
func TestCompactLeavesLockedNotes(t *testing.T) {
	s := open(t)
	smallRepo(t, s, "")
	plain := repoNote(t, s, "Use rg to search the repo.")
	pinned := add(t, s, 1, Note{Scope: Repo, Repo: repo, Text: "Use rg, never grep, to search.", Tier: Pinned}).Note
	policy := repoNote(t, s, "Captain decision: the kernel's own review stays off by default.")
	worker := add(t, s, 1, Note{Scope: Repo, Repo: repo, Text: "Use rg --files instead of find.", Source: FromWorker, LaneID: "l1"}).Note
	for _, tc := range []struct {
		name string
		note store.Memory
		why  string
	}{
		{"pinned", pinned, "pinned"},
		{"policy", policy, "decision or policy"},
		{"unreviewed", worker, "unreviewed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pass := compact(t, s, Proposal{IDs: []int64{plain.ID, tc.note.ID}, Text: "Use rg."})
			if len(pass.Applied) != 0 || len(pass.Rejected) != 1 || !strings.Contains(pass.Rejected[0].Why, tc.why) {
				t.Fatalf("pass %+v", pass)
			}
			if m := get(t, s, tc.note.ID); m.Status == Archived || m.Text != tc.note.Text {
				t.Fatalf("#%d changed: %+v", m.ID, m)
			}
		})
	}
	if m := get(t, s, plain.ID); m.Status != Active {
		t.Fatalf("#%d changed: %+v", m.ID, m)
	}
}

// A proposal that would forget a note, drop a fact or grow the scope is
// rejected, and the notes stay.
func TestCompactRejects(t *testing.T) {
	s := open(t)
	smallRepo(t, s, "")
	a := repoNote(t, s, "Full runs of ./internal/supervisor take about 11 min.")
	b := repoNote(t, s, "Give long test runs -timeout 35m.")
	for _, tc := range []struct {
		name string
		p    Proposal
		why  string
	}{
		{"forget", Proposal{IDs: []int64{a.ID}}, "forget"},
		{"drops a fact", Proposal{IDs: []int64{a.ID, b.ID}, Text: "Full runs of ./internal/supervisor are slow."}, `"11"`},
		{"changes a number", Proposal{IDs: []int64{a.ID}, Text: "Full runs of ./internal/supervisor take 110 min."}, `"11"`},
		{"drops a flag", Proposal{IDs: []int64{b.ID}, Text: "Give runs 35m."}, `"-timeout"`},
		{"a stub", Proposal{IDs: []int64{a.ID}, Text: "ok ./internal/supervisor 11"}, "content words"},
		{"grows", Proposal{IDs: []int64{b.ID}, Text: "Give long test runs -timeout 35m, since some of them really do take a very long time to finish."}, "not smaller"},
		{"twice", Proposal{IDs: []int64{b.ID, b.ID}, Text: "-timeout 35m"}, "twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pass := compact(t, s, tc.p)
			if len(pass.Applied) != 0 || len(pass.Rejected) != 1 || !strings.Contains(pass.Rejected[0].Why, tc.why) {
				t.Fatalf("pass %+v, want a rejection with %q", pass, tc.why)
			}
		})
	}
	if got := liveTexts(t, s); len(got) != 2 {
		t.Fatalf("notes %q", got)
	}
}

// A worker note confirmed before confirmed_at existed (ConfirmedAt 0) still
// comes back confirmed when a compaction is undone.
func TestCompactUndoOldConfirmation(t *testing.T) {
	s := open(t)
	smallRepo(t, s, "")
	w := learned(t, s, 1, "Run go test ./internal/supervisor with -timeout 35m on the kernel host, in the background.")
	w.ConfirmedAt = 0
	if err := store.SaveMemory(s.DB, &w); err != nil {
		t.Fatal(err)
	}
	pass := compact(t, s, Proposal{IDs: []int64{w.ID}, Text: "Run go test ./internal/supervisor with -timeout 35m, in the background."})
	if len(pass.Applied) != 1 {
		t.Fatalf("pass %+v", pass)
	}
	if _, err := Forget(s.DB, 3, []int64{pass.Applied[0].New.ID}, "undo compaction", ByUser); err != nil {
		t.Fatal(err)
	}
	r, err := Restore(s.DB, 3, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Note.Status != Active || r.Note.Text != w.Text {
		t.Fatalf("restored %+v, want it active", r.Note)
	}
}

// Off for the repo, or everywhere, compaction refuses and changes nothing.
func TestCompactOff(t *testing.T) {
	s := open(t)
	smallRepo(t, s, `,"no_memory_compact":true`)
	a := repoNote(t, s, "Use rg to search the repo, it is fast.")
	if _, err := Compact(s.DB, 2, []Proposal{{IDs: []int64{a.ID}, Text: "Use rg to search."}}); !IsRefused(err) {
		t.Fatalf("compact with the repo off: %v", err)
	}
	if o, err := overage(s.DB, 1, key{Repo, repo, 0}); err != nil || o != nil {
		t.Fatalf("overage %+v %v", o, err)
	}
	u := add(t, s, 1, Note{Scope: User, Text: "Answer briefly, please, every time.", Tier: Aging}).Note
	t.Setenv(EnvCompact, "off")
	if _, err := Compact(s.DB, 2, []Proposal{{IDs: []int64{u.ID}, Text: "Answer briefly."}}); !IsRefused(err) {
		t.Fatalf("compact with AK_MEMORY_COMPACT off: %v", err)
	}
	if m := get(t, s, u.ID); m.Status != Active {
		t.Fatalf("#%d changed: %+v", m.ID, m)
	}
}

func TestFacts(t *testing.T) {
	got := facts("Run `go test ./x` with -timeout 35m; see #605, AK_HOME and ParseRepoConfig. Use rg --files in TMPDIR, not PR text - or A.")
	want := []string{"go test ./x", "-timeout", "35m", "#605", "AK_HOME", "ParseRepoConfig", "--files", "TMPDIR", "PR"}
	if !slices.Equal(got, want) {
		t.Fatalf("facts %q, want %q", got, want)
	}
}
