package memory

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitRun runs git in dir with the test's GIT_ variables cleared.
func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t",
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

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A note whose text is in AGENTS.md, CLAUDE.md or a doc they import on the
// default branch is found; text only on another branch or in the checkout
// isn't, and neither is an import in a code fence or outside the repo.
func TestInDocs(t *testing.T) {
	dir := t.TempDir()
	src, bare, clone := filepath.Join(dir, "src"), filepath.Join(dir, "o.git"), filepath.Join(dir, "c")
	gitRun(t, dir, "init", "-q", src)
	write(t, filepath.Join(src, "AGENTS.md"), "# Rules\n\n- Run `go vet ./...`\n  before you push.\n- Use rgb colors. Use rg only in tests.\n\nPrefer rg. Never grep.\n\nUse go.mod's version.\n")
	write(t, filepath.Join(src, "CLAUDE.md"), "@AGENTS.md\nSee @docs/dev.md.\n```\n@docs/fenced.md\n```\n@../up.md @/etc/x.md\n")
	write(t, filepath.Join(src, "docs/dev.md"), "Tests: @more.md\n")
	write(t, filepath.Join(src, "docs/more.md"), "The store's schema gen must be bumped on every schema change.\n")
	write(t, filepath.Join(src, "docs/fenced.md"), "Fenced imports don't load.\n")
	gitRun(t, src, "add", "-A")
	gitRun(t, src, "commit", "-q", "-m", "docs")
	gitRun(t, dir, "clone", "-q", "--bare", src, bare)
	gitRun(t, dir, "clone", "-q", bare, clone)
	gitRun(t, clone, "checkout", "-q", "-b", "side")
	write(t, filepath.Join(clone, "AGENTS.md"), "Only on a side branch.\n")
	gitRun(t, clone, "commit", "-q", "-am", "side")
	gitRun(t, clone, "push", "-q", "origin", "side")
	write(t, filepath.Join(clone, "AGENTS.md"), "Only in the checkout.\n")

	for text, want := range map[string]string{
		"run go vet ./... before you push.":                            "AGENTS.md",
		"The store's schema gen must be bumped on every schema change": "docs/more.md",
		"Fenced imports don't load.":                                   "",
		"Only on a side branch.":                                       "",
		"Only in the checkout.":                                        "",
		"Run go vet ./... before merge.":                               "",
		// Whole sentences only: not a prefix of a word, a claim broader
		// than the doc's sentence, or text across two list items.
		"Use rg":                          "",
		"Use rg.":                         "",
		"Prefer rg.":                      "AGENTS.md",
		"Never grep":                      "AGENTS.md",
		"Prefer rg. Never grep.":          "AGENTS.md",
		"rg. Never grep":                  "",
		"Use go":                          "",
		"Use go.mod's version":            "AGENTS.md",
		"before you push. Use rgb colors": "",
		"":                                "",
	} {
		if got := InDocs(clone, text); got != want {
			t.Errorf("InDocs(%q) = %q, want %q", text, got, want)
		}
	}
	if got := InDocs(dir, "anything"); got != "" {
		t.Errorf("outside git: %q", got)
	}
}
