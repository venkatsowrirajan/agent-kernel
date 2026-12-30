package memory

import (
	"fmt"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// workspace adds a named workspace and returns its id.
func workspace(t *testing.T, s *store.Store, name string) int64 {
	t.Helper()
	w := &store.Workspace{Name: name, CreatedAt: 1}
	if err := store.AddWorkspace(s.DB, t.TempDir(), w); err != nil {
		t.Fatal(err)
	}
	return w.ID
}

func load(t *testing.T, s *store.Store, repo string, ws int64) Set {
	t.Helper()
	set, err := Load(s.DB, repo, ws)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// A brief in default reads as it did before workspaces, byte for byte, even
// with notes in another workspace. A brief in a workspace lists its notes
// between the user's and the repo's.
func TestWorkspaceSection(t *testing.T) {
	s := open(t)
	work := workspace(t, s, "work")
	oss := workspace(t, s, "oss")
	add(t, s, 100, Note{Scope: User, Text: "Use rg."})
	add(t, s, 100, Note{Scope: Repo, Repo: repo, Text: "Run make test."})
	const want = "## Memory\n\nNotes agent-kernel keeps between tasks, outside the repo. Do not copy them into repo files. " +
		"The #ids are what memory_used takes. corrects takes only a repo note a worker wrote, and not a pinned one: if a " +
		"note the user wrote or pinned doesn't hold here, say so in your own note.\n\n" +
		"### From the user\n\nThese apply to every repo. Follow the ones that bear on your work.\n\n- #1 Use rg.\n\n" +
		"### About this repo (github.com/o/r)\n\n- #2 Run make test.\n\n"
	if got := section(load(t, s, repo, 0), 100); got != want {
		t.Fatalf("default section changed:\n%q\nwant\n%q", got, want)
	}
	m := add(t, s, 100, Note{Scope: Workspace, WorkspaceID: work, Text: "Use the work gh account."}).Note
	add(t, s, 100, Note{Scope: Workspace, WorkspaceID: oss, Text: "Sign off commits."})
	add(t, s, 100, Note{Scope: Workspace, WorkspaceID: work, Text: "A worker's idea.", Source: FromWorker, LaneID: "l1"})
	if got := section(load(t, s, repo, 0), 100); got != want {
		t.Fatalf("default section changed by workspace notes:\n%q", got)
	}
	set := load(t, s, repo, work)
	if set.Workspace != "work" || len(set.Shared) != 1 || len(set.Proposed) != 1 || set.Count() != 4 {
		t.Fatalf("work set %+v", set)
	}
	got, shown, _ := set.Section(100 + 40*day)
	wantMai := fmt.Sprintf("### About this workspace (work)\n\n- #%d", m.ID) +
		" Use the work gh account.\n\n### About this repo"
	if !strings.Contains(got, wantMai) || strings.Contains(got, "Sign off") || strings.Contains(got, "worker's idea") {
		t.Fatalf("work section:\n%s", got)
	}
	if strings.Index(got, "From the user") > strings.Index(got, "About this workspace") || len(shown) != 3 {
		t.Fatalf("order or shown %v:\n%s", shown, got)
	}
	// Workspace notes alone make a section.
	if got := section(load(t, s, "", oss), 100); !strings.Contains(got, "About this workspace (oss)") {
		t.Fatalf("oss section without a repo:\n%s", got)
	}
}

// default and inactive workspaces take no notes, and one text may be a note
// in two workspaces.
func TestWorkspaceAdd(t *testing.T) {
	s := open(t)
	work := workspace(t, s, "work")
	oss := workspace(t, s, "oss")
	_, err := Add(s.DB, 100, Note{Scope: Workspace, Text: "x"})
	refused(t, err, "default workspace has no workspace notes")
	_, err = Add(s.DB, 100, Note{Scope: Workspace, WorkspaceID: 99, Text: "x"})
	refused(t, err, "no workspace #99")
	a := add(t, s, 100, Note{Scope: Workspace, WorkspaceID: work, Text: "Same text."})
	b := add(t, s, 100, Note{Scope: Workspace, WorkspaceID: oss, Text: "Same text."})
	if b.Existing || a.Note.ID == b.Note.ID || a.Note.Tier != Aging || a.Note.Repo != "" {
		t.Fatalf("notes %+v %+v", a, b)
	}
	if r := add(t, s, 110, Note{Scope: Workspace, WorkspaceID: work, Text: "same text"}); !r.Existing || r.Note.ID != a.Note.ID {
		t.Fatalf("restated %+v", r)
	}
	// A repo or user note never keeps a workspace id.
	if r := add(t, s, 100, Note{Scope: Repo, Repo: repo, WorkspaceID: work, Text: "r"}); r.Note.WorkspaceID != 0 {
		t.Fatalf("repo note in workspace %d", r.Note.WorkspaceID)
	}
	// Revising keeps the workspace; merging across workspaces is refused.
	rev, err := Revise(s.DB, 120, []int64{a.Note.ID}, "Revised.", "", "")
	if err != nil || rev.Note.Scope != Workspace || rev.Note.WorkspaceID != work {
		t.Fatalf("revised %+v %v", rev.Note, err)
	}
	_, err = Revise(s.DB, 120, []int64{rev.Note.ID, b.Note.ID}, "Merged.", "", "")
	refused(t, err, "different scopes")
	if _, err := s.DB.Exec(`UPDATE workspaces SET status = 'archived' WHERE id = ?`, oss); err != nil {
		t.Fatal(err)
	}
	_, err = Add(s.DB, 130, Note{Scope: Workspace, WorkspaceID: oss, Text: "late"})
	refused(t, err, "oss is archived")
}

// memory_used is worker input, so a worker in one workspace can't reinforce
// another's notes.
func TestWorkspaceReinforce(t *testing.T) {
	s := open(t)
	work := workspace(t, s, "work")
	oss := workspace(t, s, "oss")
	m := add(t, s, 100, Note{Scope: Workspace, WorkspaceID: work, Text: "work fact"}).Note
	o := add(t, s, 100, Note{Scope: Workspace, WorkspaceID: oss, Text: "oss fact"}).Note
	u := add(t, s, 100, Note{Scope: User, Text: "user fact"}).Note
	for _, ws := range []int64{0, oss} {
		done, err := Reinforce(s.DB, 200, []int64{m.ID}, repo, ws)
		if err != nil || len(done) != 0 {
			t.Fatalf("workspace %d reinforced %v %v", ws, done, err)
		}
	}
	done, err := Reinforce(s.DB, 200, []int64{m.ID, o.ID, u.ID}, repo, work)
	if err != nil || len(done) != 2 || done[0] != m.ID || done[1] != u.ID {
		t.Fatalf("work reinforced %v %v", done, err)
	}
	if got := get(t, s, o.ID); got.ReinforcedAt != 100 {
		t.Fatalf("oss note reinforced at %d", got.ReinforcedAt)
	}
}

// A workspace's unreviewed notes keep to their own budget, its confirmed
// notes are measured against theirs, and notes in an archived workspace
// don't age.
func TestWorkspaceBudgetsAndCurate(t *testing.T) {
	s := open(t)
	work := workspace(t, s, "work")
	oss := workspace(t, s, "oss")
	var first int64
	for i := range 3 {
		r := add(t, s, int64(100+i), Note{Scope: Workspace, WorkspaceID: work, Text: strings.Repeat(string(rune('a'+i)), 900),
			Source: FromWorker, LaneID: "l1"})
		if i == 0 {
			first = r.Note.ID
		}
		if i == 2 && (len(r.Dropped) != 1 || r.Dropped[0].ID != first) {
			t.Fatalf("dropped %+v, want #%d for the 2000-byte budget", r.Dropped, first)
		}
	}
	var over *Overage
	for i := range 5 {
		over = add(t, s, 100, Note{Scope: Workspace, WorkspaceID: work, Text: strings.Repeat(string(rune('k'+i)), 900)}).Over
	}
	if over == nil || over.Name() != "memory for workspace work" || over.Budget != 4000 {
		t.Fatalf("over %+v", over)
	}
	overs, err := Overages(s.DB, 100)
	if err != nil || len(overs) != 1 || overs[0].WorkspaceID != work {
		t.Fatalf("overages %+v %v", overs, err)
	}
	asleep := add(t, s, 100, Note{Scope: Workspace, WorkspaceID: oss, Text: "old"}).Note
	awake := add(t, s, 100, Note{Scope: Workspace, WorkspaceID: work, Text: "old"}).Note
	if _, err := s.DB.Exec(`UPDATE workspaces SET status = 'archived' WHERE id = ?`, oss); err != nil {
		t.Fatal(err)
	}
	ran(t, s, work, "", 1, 100+AgingLaneDays*day)
	ran(t, s, oss, "", 1, 100+AgingLaneDays*day)
	if _, err := Curate(s.DB, 100+AgingLaneDays*day); err != nil {
		t.Fatal(err)
	}
	if get(t, s, asleep.ID).Status != Active || get(t, s, awake.ID).Status != Archived {
		t.Fatal("an archived workspace's note aged, or an active one's didn't")
	}
}

// A forgotten workspace note restores into its own workspace, and not into
// one that's no longer active.
func TestWorkspaceRestore(t *testing.T) {
	s := open(t)
	work := workspace(t, s, "work")
	m := add(t, s, 100, Note{Scope: Workspace, WorkspaceID: work, Text: "Use the work account."}).Note
	if _, err := Forget(s.DB, 110, []int64{m.ID}, "", ByUser); err != nil {
		t.Fatal(err)
	}
	r, err := Restore(s.DB, 120, m.ID)
	if err != nil || r.Note.Scope != Workspace || r.Note.WorkspaceID != work {
		t.Fatalf("restored %+v %v", r.Note, err)
	}
	if set := load(t, s, "", work); len(set.Shared) != 1 || set.Shared[0].ID != r.Note.ID {
		t.Fatalf("work notes %+v", set.Shared)
	}
	if _, err := Forget(s.DB, 130, []int64{r.Note.ID}, "", ByUser); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE workspaces SET status = 'archived' WHERE id = ?`, work); err != nil {
		t.Fatal(err)
	}
	_, err = Restore(s.DB, 140, r.Note.ID)
	refused(t, err, "work is archived")
}

// A worker's correction names only a note in its own workspace: one naming
// another workspace's note, or a repo note, is kept without corrects.
func TestWorkspaceCorrects(t *testing.T) {
	s := open(t)
	work := workspace(t, s, "work")
	oss := workspace(t, s, "oss")
	worker := func(ws int64, text string) store.Memory {
		t.Helper()
		m := add(t, s, 100, Note{Scope: Workspace, WorkspaceID: ws, Text: text, Source: FromWorker, LaneID: "l1"}).Note
		if _, err := Confirm(s.DB, 100, []int64{m.ID}, ""); err != nil {
			t.Fatal(err)
		}
		return m
	}
	ossNote := worker(oss, "Builds use make.")
	workNote := worker(work, "Builds use bazel.")
	repoNote := learned(t, s, 100, "Builds use go.")
	for _, wrong := range []int64{ossNote.ID, repoNote.ID} {
		r := add(t, s, 110, Note{Scope: Workspace, WorkspaceID: work, Text: fmt.Sprintf("Not that, #%d.", wrong),
			Source: FromWorker, LaneID: "l2", Corrects: wrong})
		if r.Note.Corrects != 0 {
			t.Fatalf("a work note corrects #%d", wrong)
		}
	}
	if r := add(t, s, 110, Note{Scope: Workspace, WorkspaceID: work, Text: "Builds use bazel 7.", Source: FromWorker,
		LaneID: "l2", Corrects: workNote.ID}); r.Note.Corrects != workNote.ID {
		t.Fatalf("work correction %+v", r.Note)
	}
}
