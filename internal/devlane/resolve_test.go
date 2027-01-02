package devlane

import (
	"path/filepath"
	"strings"
	"testing"
)

// ResolveCommit gives the full SHA of the one commit a SHA or a prefix
// names, and refuses a SHA that names no commit, or only a tree.
func TestResolveCommit(t *testing.T) {
	f := newFixture(t)
	head := must(t, f.repo, "rev-parse", "HEAD")
	tree := must(t, f.repo, "rev-parse", "HEAD^{tree}")
	for _, sha := range []string{head, head[:7], head[:12]} {
		if got, err := ResolveCommit(f.repo, sha); err != nil || got != head {
			t.Errorf("%s: %q %v, want %s", sha, got, err, head)
		}
	}
	for _, sha := range []string{strings.Repeat("0", 40), head[:8] + strings.Repeat("0", 32), tree} {
		if got, err := ResolveCommit(f.repo, sha); err == nil {
			t.Errorf("%s resolved to %s", sha, got)
		}
	}
	if got, err := ResolveCommit(filepath.Join(f.tmp, "none"), head); err == nil {
		t.Errorf("a missing repo resolved %s", got)
	}
}
