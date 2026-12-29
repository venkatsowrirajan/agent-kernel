package store

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestDocs(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, err := AddDoc(s.DB, Doc{WorkspaceID: NoWorkspace, Name: "plan.md", Path: "/x/plan.md", Body: "# A\n"}, 10)
	if err != nil || a.ID == 0 || a.Revision != 1 || a.Sha256 != DocSha("# A\n", "") {
		t.Fatalf("add = %+v, %v", a, err)
	}
	// The same name in another workspace is another doc.
	other, err := AddDoc(s.DB, Doc{WorkspaceID: 3, Name: "plan.md", Path: "/y/plan.md", Body: "# O\n"}, 11)
	if err != nil || other.Revision != 1 {
		t.Fatalf("other workspace = %+v, %v", other, err)
	}

	// A send for this revision lands, and a stale one is refused.
	if err := AnswerDoc(s.DB, a.ID, DocAnswers{Sha: "old", Picks: map[int]int{1: 2}}, 20); !errors.Is(err, ErrDocChanged) {
		t.Fatalf("stale send: %v, want ErrDocChanged", err)
	}
	if err := AnswerDoc(s.DB, a.ID, DocAnswers{Sha: a.Sha256, Picks: map[int]int{1: 2}, Note: "go"}, 20); err != nil {
		t.Fatal(err)
	}
	got, err := GetDoc(s.DB, a.ID)
	if err != nil || got.Status != DocAnswered || got.AnsweredAt != 20 || !got.Unread() {
		t.Fatalf("after send = %+v, %v", got, err)
	}
	ans, err := got.ParseAnswers()
	if err != nil || ans.Picks[1] != 2 || ans.Note != "go" {
		t.Fatalf("answers = %+v, %v", ans, err)
	}
	// Reading closes the item. A send in the same second is news again.
	if err := MarkDocRead(s.DB, a.ID, got.AnsweredAt); err != nil {
		t.Fatal(err)
	}
	if got, _ = GetDoc(s.DB, a.ID); got.Unread() {
		t.Fatalf("read doc still unread: %+v", got)
	}
	if err := AnswerDoc(s.DB, a.ID, DocAnswers{Sha: a.Sha256}, 20); err != nil {
		t.Fatal(err)
	}
	if got, _ = GetDoc(s.DB, a.ID); !got.Unread() || got.AnsweredAt != 21 {
		t.Fatalf("second send = %+v", got)
	}

	// A new revision of the name closes the old row, which keeps its answers.
	b, err := AddDoc(s.DB, Doc{WorkspaceID: NoWorkspace, Name: "plan.md", Path: "/x/plan.md", Body: "# B\n"}, 30)
	if err != nil || b.Revision != 2 {
		t.Fatalf("revision = %+v, %v", b, err)
	}
	if got, _ = GetDoc(s.DB, a.ID); got.Status != DocClosed || got.Answers == "" || got.Unread() {
		t.Fatalf("old revision = %+v", got)
	}
	if err := AnswerDoc(s.DB, a.ID, DocAnswers{Sha: a.Sha256}, 31); !errors.Is(err, ErrDocClosed) {
		t.Fatalf("send to closed: %v, want ErrDocClosed", err)
	}
	open, err := OpenDocs(s.DB)
	if err != nil || len(open) != 2 || open[0].ID != other.ID || open[1].ID != b.ID {
		t.Fatalf("open = %+v, %v", open, err)
	}

	if err := CloseDoc(s.DB, b.ID, 40); err != nil {
		t.Fatal(err)
	}
	if err := CloseDoc(s.DB, 999, 40); !errors.Is(err, ErrNotFound) {
		t.Fatalf("close missing: %v, want ErrNotFound", err)
	}
	// An id is never reused: the doc_answer item's key names it.
	if _, err := s.DB.Exec(`DELETE FROM docs WHERE id = ?`, b.ID); err != nil {
		t.Fatal(err)
	}
	if c, err := AddDoc(s.DB, Doc{WorkspaceID: NoWorkspace, Name: "c.md", Path: "/c.md", Body: "x"}, 50); err != nil || c.ID <= b.ID {
		t.Fatalf("id after delete = %d, %v; want above %d", c.ID, err, b.ID)
	}
}
