package captain

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The plan fixture registers with its appendix, answers show by the
// options' full text, doc_answers closes the item, and a broken doc or a
// missing appendix still registers with the offending line named.
func TestDocTools(t *testing.T) {
	home, _, s := kernel(t)
	svc := &Service{S: s, Home: home}
	c := connect(t, svc)
	dir := t.TempDir()
	plan, err := os.ReadFile("../docmd/testdata/plan.md")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "plan.md")
	write := func(p, text string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(path, string(plan))
	write(filepath.Join(dir, "decision-docs-plan-appendix.md"), "# Appendix\n\nEvidence.\n")

	out := c.ok("register_doc", map[string]any{"path": path}, "registered doc 1 (plan.md, revision 1)", "doc_answers 1")
	if strings.Contains(out, "error:") {
		t.Fatalf("the plan has errors:\n%s", out)
	}
	d, err := store.GetDoc(s.DB, 1)
	if err != nil || d.Body != string(plan) || d.Appendix != "# Appendix\n\nEvidence.\n" || d.Path != path {
		t.Fatalf("stored doc = %+v, %v", d, err)
	}
	c.ok("doc_answers", map[string]any{"doc": 1}, "hasn't sent answers yet")

	// Decision 1 takes the recommended option, 2 another, 3 out of range.
	err = store.AnswerDoc(s.DB, 1, store.DocAnswers{Sha: d.Sha256, Picks: map[int]int{1: 1, 2: 2, 3: 9},
		Note: "ship \"it\""}, svc.now())
	if err != nil {
		t.Fatal(err)
	}
	c.ok("needs_attention", nil, "the user answered doc 1 (plan.md, revision 1)", "read it with doc_answers 1")
	if out, err := svc.CatchUpText("", true, ""); err != nil || !strings.Contains(out, "decision doc\n") {
		t.Fatalf("catch-up: %v\n%s", err, out)
	}
	c.ok("doc_answers", map[string]any{"doc": 1},
		`1. "Does lavish-axi stay?"`,
		`picked "Only for visual one-offs you ask for, like a diagram or a mock", the recommended option`,
		`picked "Reuse `+"`captain_messages`"+`, posting the picks as message text", not the recommended option`,
		"option 9, which the doc doesn't have", "4. \"How does the appendix open?\"\n   left blank",
		`Note: "ship \"it\""`, "close_doc 1")
	if out := c.ok("needs_attention", nil); strings.Contains(out, "doc 1") {
		t.Fatalf("still listed after doc_answers:\n%s", out)
	}

	// Registering again makes revision 2. A missing appendix registers too.
	if err := os.Remove(filepath.Join(dir, "decision-docs-plan-appendix.md")); err != nil {
		t.Fatal(err)
	}
	c.ok("register_doc", map[string]any{"path": path, "lane": "l1"}, "registered doc 2 (plan.md, revision 2)",
		"replaces the earlier revision", "shows it as written", "error: line 53, can't read")
	if d, _ := store.GetDoc(s.DB, 1); d.Status != store.DocClosed {
		t.Fatalf("revision 1 is %s", d.Status)
	}
	// A broken doc registers with its line named.
	broken := filepath.Join(dir, "broken.md")
	write(broken, "no title\n")
	c.ok("register_doc", map[string]any{"path": broken}, "registered doc 3", "error: line 1,")
	c.fails("register_doc", map[string]any{"path": filepath.Join(dir, "none.md")}, "can't read")
	big := filepath.Join(dir, "big.md")
	write(big, strings.Repeat("x", MaxDocFile+1))
	c.fails("register_doc", map[string]any{"path": big}, "over the 1024 KiB cap")

	c.ok("close_doc", map[string]any{"doc": 3}, "closed doc 3")
	c.fails("close_doc", map[string]any{"doc": 99}, "there is no doc 99")
	c.fails("doc_answers", map[string]any{"doc": 99}, "there is no doc 99")
	if out, err := svc.ListDocs(); err != nil || out != fmt.Sprintf("2  plan.md  revision 2  open  %s", path) {
		t.Fatalf("list = %q, %v", out, err)
	}

	// A new revision closes a row whose answers the captain hasn't read, so
	// the result says so and doc_answers still reads them.
	d2, err := store.GetDoc(s.DB, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AnswerDoc(s.DB, 2, store.DocAnswers{Sha: d2.Sha256, Note: "later"}, svc.now()); err != nil {
		t.Fatal(err)
	}
	c.ok("register_doc", map[string]any{"path": path}, "registered doc 4 (plan.md, revision 3)",
		"doc 2 (revision 2) has answers you haven't read; read them with doc_answers 2")
	c.ok("doc_answers", map[string]any{"doc": 2}, `Note: "later"`)
	if out := c.ok("register_doc", map[string]any{"path": path}); strings.Contains(out, "haven't read") {
		t.Fatalf("a read revision is reported unread:\n%s", out)
	}
}
