package devlane

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// DocsPath reports whether the repo-relative path p holds only docs, by a
// repo's docs_paths globs: p matches one of them and none written !glob,
// which leave paths out. Globs match as ExcludedPath's do, so *.md matches
// a file name in any directory and docs/** everything under docs, except
// that a leading / anchors a glob at the repo root: /*.md matches only the
// root's .md files.
func DocsPath(p string, globs []string) bool {
	in, out := false, false
	for _, g := range globs {
		neg, isOut := strings.CutPrefix(g, "!")
		if !docsMatch(p, neg) {
			continue
		}
		if isOut {
			out = true
		} else {
			in = true
		}
	}
	return in && !out
}

func docsMatch(p, g string) bool {
	if root, ok := strings.CutPrefix(g, "/"); ok {
		return matchSegments(strings.Split(root, "/"), strings.Split(p, "/"))
	}
	return ExcludedPath(p, []string{g})
}

// ValidDocsPaths checks docs_paths globs, each of which may start with ! to
// leave paths out, then / to anchor it at the repo root.
func ValidDocsPaths(globs []string) error {
	for _, g := range globs {
		if err := validGlob("docs_paths", strings.TrimPrefix(strings.TrimPrefix(g, "!"), "/")); err != nil {
			return err
		}
	}
	return nil
}

// ValidTestChecks checks test_checks commands.
func ValidTestChecks(cmds []string) error {
	for _, c := range cmds {
		if strings.TrimSpace(c) == "" {
			return fmt.Errorf("test_checks commands must not be empty")
		}
	}
	return nil
}

// DocsSkip is which of p's checks a lane whose change touches files skips:
// its test checks, when every file is a docs path. It is nil for an empty
// change, or when the repo sets no docs paths or test checks.
func (p Plan) DocsSkip(files []string) []string {
	if len(files) == 0 || len(p.DocsPaths) == 0 || len(p.TestChecks) == 0 {
		return nil
	}
	for _, f := range files {
		if !DocsPath(f, p.DocsPaths) {
			return nil
		}
	}
	var skip []string
	for _, c := range p.Checks {
		if slices.Contains(p.TestChecks, c) {
			skip = append(skip, c)
		}
	}
	return skip
}

// DocsSkipNote is what checks.log says about the checks skip leaves out of a
// change of files.
func DocsSkipNote(files, skip []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[skipped: every one of the %d changed paths is a docs path (the repo's docs_paths), so its test checks don't run:\n", len(files))
	for _, c := range skip {
		fmt.Fprintf(&b, "  %s\n", c)
	}
	b.WriteString("]\n\n")
	return b.String()
}

// ChangedPaths lists the paths head changes since its merge base with the
// base's tip, with both sides of a rename.
func ChangedPaths(ctx context.Context, l *store.Lane, head string) ([]string, error) {
	out, err := LaneWorktree(l).gitCtx(ctx, "diff", "--no-ext-diff", "--name-only", "--no-renames", "-z",
		ResolveBase(l.Repo, l.BaseBranch).Ref+"..."+head, "--")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}
