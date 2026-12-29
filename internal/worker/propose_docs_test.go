package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A repo note whose text the repo's AGENTS.md already says on its default
// branch is refused before it is queued.
func TestProposeRefusesDocText(t *testing.T) {
	dir := t.TempDir()
	src, bare, clone := filepath.Join(dir, "src"), filepath.Join(dir, "o.git"), filepath.Join(dir, "c")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t",
			"-c", "init.defaultBranch=main", "-c", "commit.gpgsign=false"}, args...)...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "GIT_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", src)
	if err := os.WriteFile(filepath.Join(src, "AGENTS.md"), []byte("Run `make gen` before you test.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("-C", src, "add", "-A")
	git("-C", src, "commit", "-q", "-m", "docs")
	git("clone", "-q", "--bare", src, bare)
	git("clone", "-q", bare, clone)

	s, _, _ := setup(t)
	l := &store.Lane{ID: "l2", Pack: "dev", State: "running", Repo: clone, OriginURL: "https://github.com/o/r.git"}
	if err := store.InsertLane(s.DB, l); err != nil {
		t.Fatal(err)
	}
	r := newRun(t, s, l, 2)
	if _, err := Propose(s, 1, r.Token, Learning{Note: "run make gen before you test"}); err == nil ||
		!strings.Contains(err.Error(), "AGENTS.md on the repo's default branch already says this") {
		t.Fatalf("doc text: %v", err)
	}
	if _, err := Propose(s, 1, r.Token, Learning{Note: "Run make gen before you lint."}); err != nil {
		t.Fatalf("other text: %v", err)
	}
}
