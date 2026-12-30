package dash

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// big is a note of about 1 KB.
func big(i int) string { return fmt.Sprintf("fact %d: ", i) + strings.Repeat("x", 980) }

// fill adds n big repo notes, oldest first, and returns them.
func (m *memRig) fill(n int, source string) []store.Memory {
	m.t.Helper()
	var out []store.Memory
	for i := range n {
		out = append(out, m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: big(i), Source: source}))
		m.clock = m.clock.Add(time.Second)
	}
	return out
}

// Actions say what a budget did, so no note leaves the briefs unseen and
// an overfull scope doesn't pass quietly. Confirmed notes over their budget
// all stay. A repo's unreviewed notes over theirs drop the least recently
// reinforced. The notes the action's own curate archived are named too.
func TestMemoryActionsSayWhatTheyArchived(t *testing.T) {
	over := func(t *testing.T, m *memRig, verb, body string, kept int64) {
		t.Helper()
		want := "The memory for " + memRepo + " is now "
		if !strings.Contains(body, want) || !strings.Contains(body, "Every note is kept.") ||
			m.note(kept).Status != memory.Active {
			t.Errorf("%s says %q, want %q and note %d kept", verb, body, want, kept)
		}
	}
	t.Run("confirm", func(t *testing.T) {
		t.Setenv(memory.EnvRepoBudget, "4500")
		m := newMemRig(t)
		notes := m.fill(4, memory.FromUser)
		w := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: big(9), Source: memory.FromWorker})
		page := m.memPage()
		code, body := m.act(VerbConfirm, w.ID, hashOf(t, page, w.ID), "")
		if code != http.StatusOK {
			t.Fatalf("confirm: %d %s", code, body)
		}
		over(t, m, "confirm", body, notes[0].ID)
	})
	t.Run("revise", func(t *testing.T) {
		t.Setenv(memory.EnvRepoBudget, "4500")
		m := newMemRig(t)
		notes := m.fill(4, memory.FromUser)
		short := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "short"})
		page := m.memPage()
		code, body := m.act(VerbRevise, short.ID, hashOf(t, page, short.ID), big(9))
		if code != http.StatusOK {
			t.Fatalf("revise: %d %s", code, body)
		}
		over(t, m, "revise", body, notes[0].ID)
		if !strings.Contains(body, fmt.Sprintf("Archived note %d (replaced by #", short.ID)) {
			t.Errorf("revise doesn't name the note it replaced: %q", body)
		}
	})
	t.Run("restore", func(t *testing.T) {
		t.Setenv(memory.EnvUnreviewedBudget, "4000")
		m := newMemRig(t)
		notes := m.fill(3, memory.FromWorker)
		if _, err := memory.Forget(m.w.DB, m.now(), []int64{notes[2].ID}, "", memory.ByUser); err != nil {
			t.Fatal(err)
		}
		m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: big(9), Source: memory.FromWorker})
		page := m.memPage()
		code, body := m.act(VerbRestore, notes[2].ID, hashOf(t, page, notes[2].ID), "")
		want := fmt.Sprintf("Archived note %d (by the kernel: unreviewed notes over their budget: least recently reinforced).", notes[0].ID)
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("restore: %d %q, want it to name %q", code, body, want)
		}
	})
	t.Run("restore over budget", func(t *testing.T) {
		t.Setenv(memory.EnvRepoBudget, "2000")
		m := newMemRig(t)
		notes := m.fill(3, memory.FromUser)
		w := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: big(9), Source: memory.FromWorker})
		if _, err := memory.Forget(m.w.DB, m.now(), []int64{notes[2].ID, w.ID}, "", memory.ByUser); err != nil {
			t.Fatal(err)
		}
		page := m.memPage()
		code, body := m.act(VerbRestore, notes[2].ID, hashOf(t, page, notes[2].ID), "")
		if code != http.StatusOK {
			t.Fatalf("restore: %d %s", code, body)
		}
		over(t, m, "restore", body, notes[0].ID)
		// A worker's note comes back unreviewed, outside the confirmed
		// notes' budget, so its restore doesn't report them over.
		page = m.memPage()
		code, body = m.act(VerbRestore, w.ID, hashOf(t, page, w.ID), "")
		if code != http.StatusOK || strings.Contains(body, "Every note is kept.") {
			t.Errorf("restore of a worker's note: %d %q", code, body)
		}
	})
	// The page doesn't model the unreviewed budget's trim, so an action's
	// own curate can archive the note it targets. That curate is kept and
	// the reply says so, so the next render shows the note archived and
	// the user isn't stuck on "changed since you looked".
	t.Run("trimmed target", func(t *testing.T) {
		m := newMemRig(t)
		ws := m.fill(3, memory.FromWorker)
		t.Setenv(memory.EnvUnreviewedBudget, "1000")
		page := m.memPage()
		code, body := m.act(VerbConfirm, ws[0].ID, hashOf(t, page, ws[0].ID), "")
		want := fmt.Sprintf("note %d was archived just now (by the kernel: unreviewed notes over their budget", ws[0].ID)
		if code != http.StatusConflict || !strings.HasPrefix(body, want) || m.note(ws[0].ID).Status != memory.Archived {
			t.Fatalf("confirm of a trimmed note: %d %q", code, body)
		}
		// The curate it kept archived the others too, and the reply says so.
		for _, w := range ws[1:] {
			line := fmt.Sprintf("Archived note %d (%s).", w.ID, m.note(w.ID).ArchiveReason)
			if m.note(w.ID).Status != memory.Archived || !strings.Contains(body, line) {
				t.Errorf("the reply %q doesn't say %q", body, line)
			}
		}
		m.memPage()
		var shown bool
		for _, r := range m.srv.snapshot().Notes.Archived.Notes {
			shown = shown || r.ID == ws[0].ID
		}
		if !shown {
			t.Errorf("the next render doesn't show note %d archived", ws[0].ID)
		}
	})
	t.Run("curate", func(t *testing.T) {
		m := newMemRig(t)
		p := m.add(memory.Note{Scope: memory.User, Text: "the build is red today", Until: "the build is green"})
		u := m.add(memory.Note{Scope: memory.User, Text: "a lasting fact", Tier: memory.Pinned})
		m.clock = m.clock.Add((memory.PerishableDays + 1) * 24 * time.Hour)
		page := m.memPage()
		code, body := m.act(VerbForget, u.ID, hashOf(t, page, u.ID), "")
		want := fmt.Sprintf("Archived note %d (by the kernel: perishable, not reinforced in %d days).", p.ID, memory.PerishableDays)
		if code != http.StatusOK || !strings.HasPrefix(body, want) {
			t.Errorf("forget: %d %q, want it to start with %q", code, body, want)
		}
	})
}

// A worker's correction says on its row that confirming it archives the
// note it names, and confirming says so too.
func TestMemoryConfirmCorrection(t *testing.T) {
	m := newMemRig(t)
	wrong := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "tests need -p 1", Source: memory.FromWorker})
	if _, err := memory.Confirm(m.w.DB, m.now(), []int64{wrong.ID}, ""); err != nil {
		t.Fatal(err)
	}
	fix := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "tests run in parallel", Source: memory.FromWorker,
		Corrects: wrong.ID})
	page := m.memPage()
	if want := fmt.Sprintf("says note %d is wrong, and confirming archives note %d", wrong.ID, wrong.ID); !strings.Contains(page, want) {
		t.Errorf("the correction's row lacks %q", want)
	}
	code, body := m.act(VerbConfirm, fix.ID, hashOf(t, page, fix.ID), "")
	want := fmt.Sprintf("Confirmed note %d.\nArchived note %d (replaced by #%d).", fix.ID, wrong.ID, fix.ID)
	if code != http.StatusOK || body != want {
		t.Errorf("confirm: %d %q, want %q", code, body, want)
	}
}

// Revising an unreviewed worker note is medium, like confirming it, since
// it makes the worker's text an active note. Revising your own stays low.
func TestReviseWorkerNoteIsMedium(t *testing.T) {
	m := newMemRig(t)
	mine := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "mine"})
	w := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "theirs", Source: memory.FromWorker})
	m.memPage()
	for _, g := range m.srv.snapshot().Notes.Groups {
		for _, r := range g.Notes {
			want := map[int64]string{mine.ID: Low, w.ID: Medium}[r.ID]
			for _, a := range r.Actions {
				if a.Verb == VerbRevise && a.Risk.Level != want {
					t.Errorf("revising note %d is %s, want %s", r.ID, a.Risk.Level, want)
				}
			}
		}
	}
	for _, k := range []string{ActConfirmNote, ActRestoreNote, ActRestoreWorkerNote, ActReviseWorkerNote} {
		if RiskOf(k).Level == Unknown {
			t.Errorf("%s has no risk row", k)
		}
	}
}

// An action curates before its guard, as the page's view does: a worker's
// note whose 14 lane-days ran out shows as archived, and restoring it works.
func TestMemoryActionCuratesFirst(t *testing.T) {
	m := newMemRig(t)
	n := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "an old guess", Source: memory.FromWorker})
	// A lane on the repo runs throughout, so every day is a lane-day.
	l := store.Lane{ID: "l1", Pack: "p", Title: "t", Task: "t", Repo: "/src/r", BaseBranch: "main", Branch: "b",
		State: "running", OriginURL: "https://" + memRepo, CreatedAt: m.now(), UpdatedAt: m.now()}
	if err := store.InsertLane(m.w.DB, &l); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertRun(m.w.DB, &store.Run{LaneID: "l1", Incarnation: 1, Token: "t1", Adapter: "fake",
		Phase: "live", StartedAt: m.now()}); err != nil {
		t.Fatal(err)
	}
	m.clock = m.clock.Add((memory.UnreviewedLaneDays + 1) * 24 * time.Hour)
	page := m.memPage()
	notes := m.srv.snapshot().Notes
	if len(notes.Groups) != 0 || len(notes.Archived.Notes) != 1 || notes.Archived.Notes[0].ID != n.ID ||
		notes.ArchivedTotal != 1 {
		t.Fatalf("an expired note shows as %+v", notes)
	}
	if code, body := m.act(VerbRestore, n.ID, hashOf(t, page, n.ID), ""); code != http.StatusOK {
		t.Fatalf("restore of an expired note: %d %s", code, body)
	}
}

// An action checks the schema generation in its write transaction, and an
// unknown note is named as such.
func TestMemoryActionRefusals(t *testing.T) {
	m := newMemRig(t)
	n := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "a fact"})
	page := m.memPage()
	if code, body := m.act(VerbForget, 999, "x", ""); code != http.StatusConflict || body != "there is no note 999" {
		t.Errorf("unknown note: %d %q", code, body)
	}
	if err := store.SetMeta(m.w.DB, store.SchemaGenMeta, strconv.Itoa(store.SchemaGen+1)); err != nil {
		t.Fatal(err)
	}
	if code, _ := m.act(VerbForget, n.ID, hashOf(t, page, n.ID), ""); code != http.StatusInternalServerError {
		t.Errorf("forget on a newer schema: %d", code)
	}
	if m.note(n.ID).Status != memory.Active {
		t.Fatal("an action on a newer schema changed the note")
	}
}

// A correction whose target the user pinned, or that is gone, doesn't
// claim confirming archives it. Confirming it says the target still stands.
func TestMemoryCorrectionOfProtectedNote(t *testing.T) {
	m := newMemRig(t)
	wrong := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "tests need -p 1", Source: memory.FromWorker})
	gone := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "CI uses go 1.21", Source: memory.FromWorker})
	if _, err := memory.Confirm(m.w.DB, m.now(), []int64{wrong.ID, gone.ID}, ""); err != nil {
		t.Fatal(err)
	}
	fix := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "tests run in parallel", Source: memory.FromWorker,
		Corrects: wrong.ID})
	fix2 := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "CI uses go 1.23", Source: memory.FromWorker,
		Corrects: gone.ID})
	fix3 := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "tests are fine in parallel", Source: memory.FromWorker,
		Corrects: wrong.ID})
	if _, err := memory.Confirm(m.w.DB, m.now(), []int64{wrong.ID}, memory.Pinned); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Forget(m.w.DB, m.now(), []int64{gone.ID}, "", memory.ByUser); err != nil {
		t.Fatal(err)
	}
	page := m.memPage()
	for _, c := range []store.Memory{wrong, gone} {
		if !strings.Contains(page, fmt.Sprintf("says note %d is wrong, saved", c.ID)) {
			t.Errorf("the row correcting note %d claims more than that it says the note is wrong", c.ID)
		}
	}
	code, body := m.act(VerbConfirm, fix.ID, hashOf(t, page, fix.ID), "")
	want := fmt.Sprintf("Confirmed note %d.\nNote %d says note %d is wrong, and note %d still stands. Forget it if you agree.",
		fix.ID, fix.ID, wrong.ID, wrong.ID)
	if code != http.StatusOK || body != want || m.note(wrong.ID).Status != memory.Active {
		t.Errorf("confirm: %d %q, want %q", code, body, want)
	}
	if code, body := m.act(VerbConfirm, fix2.ID, hashOf(t, page, fix2.ID), ""); code != http.StatusOK ||
		body != fmt.Sprintf("Confirmed note %d.", fix2.ID) {
		t.Errorf("confirm with an archived target: %d %q", code, body)
	}
	// Revising a correction of a pinned note says the same.
	page = m.memPage()
	code, body = m.act(VerbRevise, fix3.ID, hashOf(t, page, fix3.ID), "tests are fine in parallel, mostly")
	want = fmt.Sprintf("Note %d says note %d is wrong, and note %d still stands. Forget it if you agree.", fix3.ID, wrong.ID, wrong.ID)
	if code != http.StatusOK || !strings.HasSuffix(body, want) || m.note(wrong.ID).Status != memory.Active {
		t.Errorf("revise: %d %q, want it to end %q", code, body, want)
	}
}

// The tab lists the newest ArchivedShown archived notes, newest first, and
// counts them all.
func TestMemoryArchivedNewestFirst(t *testing.T) {
	m := newMemRig(t)
	var ids []int64
	for i := range ArchivedShown + 2 {
		n := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: fmt.Sprintf("fact %d", i)})
		m.clock = m.clock.Add(time.Second)
		if _, err := memory.Forget(m.w.DB, m.now(), []int64{n.ID}, "", memory.ByUser); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, n.ID)
	}
	// A note whose time is up shows as archived now, before any curate.
	m.clock = m.clock.Add(time.Second)
	idle := m.now() - (memory.PerishableDays+1)*24*3600
	gone := store.Memory{Scope: memory.User, Text: "the build is red today", Norm: "the build is red today",
		Tier: memory.Perishable, Until: "it's green", Status: memory.Active, Source: memory.FromUser,
		CreatedAt: idle, ReinforcedAt: idle}
	if err := store.InsertMemory(m.w.DB, &gone); err != nil {
		t.Fatal(err)
	}
	ids = append(ids, gone.ID)
	page := m.memPage()
	notes := m.srv.snapshot().Notes
	for _, want := range []string{fmt.Sprintf(`<summary>Archived (%d)</summary>`, len(ids)),
		fmt.Sprintf("The newest %d of %d archived notes show here. <code>ak memory list -archived</code> lists them too.", ArchivedShown, len(ids))} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if notes.ArchivedTotal != len(ids) || len(notes.Archived.Notes) != ArchivedShown {
		t.Fatalf("%d archived listed of %d", len(notes.Archived.Notes), notes.ArchivedTotal)
	}
	for i, r := range notes.Archived.Notes {
		if want := ids[len(ids)-1-i]; r.ID != want {
			t.Fatalf("archived row %d is note %d, want %d", i, r.ID, want)
		}
	}
}

// Each memory action from the page leaves a handled dash event, which the
// captain's feed reads as news. A refused one leaves none.
func TestMemoryActionNews(t *testing.T) {
	m := newMemRig(t)
	n := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "tests run in parallel", Source: memory.FromWorker,
		LaneID: "lw1"})
	page := m.memPage()
	if code, _ := m.act(VerbForget, n.ID, "stale", ""); code != http.StatusPreconditionFailed {
		t.Fatalf("a stale forget: %d", code)
	}
	if code, body := m.act(VerbForget, n.ID, hashOf(t, page, n.ID), ""); code != http.StatusOK {
		t.Fatalf("forget: %d %s", code, body)
	}
	evs, err := store.SourceEvents(m.w.DB, supervisor.SourceDash, 0, m.clock.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Type != supervisor.DashMemoryType || evs[0].Status != "done" || evs[0].LaneID != "lw1" {
		t.Fatalf("events after the forget: %+v", evs)
	}
	want := fmt.Sprintf(`From the dashboard: you forgot memory note %d ("tests run in parallel").`, n.ID)
	if got := supervisor.NewsText(&evs[0]); got != want {
		t.Fatalf("news = %q, want %q", got, want)
	}
}
