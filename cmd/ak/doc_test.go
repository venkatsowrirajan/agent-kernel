package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

func TestDocCLI(t *testing.T) {
	home := t.TempDir()
	env := []string{"AK_HOME=" + home, "AK_TOKEN="}
	doc := filepath.Join(t.TempDir(), "ask.md")
	if err := os.WriteFile(doc, []byte("# Ask\n\n## Problem\n\nOne line.\n\n## Recommendation\n\nDo it.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(want string, args ...string) {
		t.Helper()
		out, stderr, code := ak(t, env, "", append([]string{"doc"}, args...)...)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("doc %v: code %d, want %q\n%s%s", args, code, want, out, stderr)
		}
	}
	run("usage: ak doc", "-h")
	run("no open docs", "list")
	run("registered doc 1 (ask.md, revision 1)", "add", "-file", doc, "-lane", "l1")
	run("1  ask.md  revision 1  open  "+doc, "list")
	run("hasn't sent answers yet", "show", "1")
	// show peeks: the answers stay unread, so the doc_answer item stays open.
	s, err := store.Open(supervisor.DBPath(home))
	if err != nil {
		t.Fatal(err)
	}
	d, err := store.GetDoc(s.DB, 1)
	if err == nil {
		err = store.AnswerDoc(s.DB, 1, store.DocAnswers{Sha: d.Sha256, Note: "yes"}, 100)
	}
	if err != nil {
		t.Fatal(err)
	}
	run(`Note: "yes"`, "show", "1")
	if d, err = store.GetDoc(s.DB, 1); err != nil || !d.Unread() {
		t.Fatalf("ak doc show marked the answers read: %+v, %v", d, err)
	}
	s.Close()
	run("closed doc 1", "close", "1")
	run("no open docs", "list")
	for _, args := range [][]string{{}, {"add"}, {"add", "-file", doc, "extra"}, {"list", "x"}, {"show"}, {"show", "x"},
		{"show", "-file", doc, "1"}, {"close", "99"}, {"bad"}} {
		if out, stderr, code := ak(t, env, "", append([]string{"doc"}, args...)...); code == 0 {
			t.Fatalf("accepted %v: %s%s", args, out, stderr)
		}
	}
	env = append(env, "AK_TOKEN=worker-token")
	if _, stderr, code := ak(t, env, "", "doc", "add", "-file", doc); code == 0 || !strings.Contains(stderr, "worker cannot") {
		t.Fatalf("worker registered a doc: %d %s", code, stderr)
	}
}
