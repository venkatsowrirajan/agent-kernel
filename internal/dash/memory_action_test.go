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
)

// big is a repo note of about 1 KB, so five of them take about 5,100 of
// the repo's 6,000 bytes.
func big(i int) string { return fmt.Sprintf("fact %d: ", i) + strings.Repeat("x", 980) }

// fill adds five big repo notes, oldest first, and returns them.
func (m *memRig) fill() []store.Memory {
	m.t.Helper()
	var out []store.Memory
	for i := range 5 {
		out = append(out, m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: big(i)}))
		m.clock = m.clock.Add(time.Second)
	}
	return out
}

func overBudget(t *testing.T, verb, body string, oldest int64) {
	t.Helper()
	want := fmt.Sprintf("Archived note %d (over budget: least recently reinforced).", oldest)
	if !strings.Contains(body, want) {
		t.Errorf("%s says %q, want it to name %q", verb, body, want)
	}
}

// Confirm, revise and restore say which notes they archived to keep the
// repo in budget, so none leaves the briefs unseen.
func TestMemoryActionsSayWhatTheyArchived(t *testing.T) {
	t.Run("confirm", func(t *testing.T) {
		m := newMemRig(t)
		notes := m.fill()
		w := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: big(9), Source: memory.FromWorker})
		page := m.memPage()
		code, body := m.act(VerbConfirm, w.ID, hashOf(t, page, w.ID), "")
		if code != http.StatusOK || m.note(notes[0].ID).Status != memory.Archived {
			t.Fatalf("confirm: %d %s", code, body)
		}
		overBudget(t, "confirm", body, notes[0].ID)
	})
	t.Run("revise", func(t *testing.T) {
		m := newMemRig(t)
		notes := m.fill()
		short := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "short"})
		page := m.memPage()
		code, body := m.act(VerbRevise, short.ID, hashOf(t, page, short.ID), big(9))
		if code != http.StatusOK {
			t.Fatalf("revise: %d %s", code, body)
		}
		overBudget(t, "revise", body, notes[0].ID)
		if !strings.Contains(body, fmt.Sprintf("Archived note %d (replaced by #", short.ID)) {
			t.Errorf("revise doesn't name the note it replaced: %q", body)
		}
	})
	t.Run("restore", func(t *testing.T) {
		m := newMemRig(t)
		notes := m.fill()
		if _, err := memory.Forget(m.w.DB, m.now(), []int64{notes[4].ID}, ""); err != nil {
			t.Fatal(err)
		}
		m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: big(9)})
		page := m.memPage()
		code, body := m.act(VerbRestore, notes[4].ID, hashOf(t, page, notes[4].ID), "")
		if code != http.StatusOK {
			t.Fatalf("restore: %d %s", code, body)
		}
		overBudget(t, "restore", body, notes[0].ID)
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
	if d := noteCard(*m.note(w.ID)); d.Options[1].Risk.Level != Medium {
		t.Errorf("the Decisions card rates revising a worker's note %s", d.Options[1].Risk.Level)
	}
	for _, k := range []string{ActConfirmNote, ActRestoreNote, ActRestoreWorkerNote, ActReviseWorkerNote} {
		if RiskOf(k).Level == Unknown {
			t.Errorf("%s has no risk row", k)
		}
	}
}

// An action curates before its guard, as the page's view does: a worker's
// note whose 14 days ran out shows as archived, and restoring it works.
func TestMemoryActionCuratesFirst(t *testing.T) {
	m := newMemRig(t)
	n := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "an old guess", Source: memory.FromWorker})
	m.clock = m.clock.Add((memory.UnreviewedDays + 1) * 24 * time.Hour)
	page := m.memPage()
	notes := m.srv.snapshot().Notes
	if len(notes.Groups) != 0 || len(notes.Archived.Notes) != 1 || notes.Archived.Notes[0].ID != n.ID {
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
