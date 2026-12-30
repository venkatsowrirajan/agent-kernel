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
// each new note replaced, and undoing it brings back the notes as they were.
func TestCompactBringsScopeWithinBudget(t *testing.T) {
	s := open(t)
	smallRepo(t, s, "")
	pad := strings.Repeat("Tests here are slow and need patience, so plan for it. ", 6)
	a := repoNote(t, s, "Run go test ./internal/x with -timeout 35m. "+pad)
	b := repoNote(t, s, "Set AK_TEST_CHROME for dash browser tests. "+pad)
	c := repoNote(t, s, "TestLoadLanes flakes under load; replay with AK_LOAD_SEED. "+pad)
	before := liveTexts(t, s)
	if o, err := overage(s.DB, 1, key{Repo, repo, 0}); err != nil || o == nil || !o.Compact {
		t.Fatalf("overage before %+v %v, want over with compaction on", o, err)
	}
	pass := compact(t, s,
		Proposal{IDs: []int64{a.ID, b.ID}, Text: "Run go test ./internal/x with -timeout 35m, and set AK_TEST_CHROME for dash browser tests."},
		Proposal{IDs: []int64{c.ID}, Text: "TestLoadLanes flakes under load; replay with AK_LOAD_SEED."})
	if len(pass.Applied) != 2 || len(pass.Rejected) != 0 || pass.Over != nil {
		t.Fatalf("pass %+v", pass)
	}
	ch := pass.Applied[0]
	if want := fmt.Sprintf("forget #%d, restore #%d #%d", ch.New.ID, a.ID, b.ID); ch.Undo() != want {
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
	got := facts("Run `go test ./x` with -timeout 35m; see #605, AK_HOME and ParseRepoConfig. Use rg, not PR text.")
	want := []string{"go test ./x", "35m", "#605", "AK_HOME", "ParseRepoConfig"}
	if !slices.Equal(got, want) {
		t.Fatalf("facts %q, want %q", got, want)
	}
}
