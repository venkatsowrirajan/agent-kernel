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
// a file name in any directory and docs/** everything under docs.
func DocsPath(p string, globs []string) bool {
	var in, out []string
	for _, g := range globs {
		if neg, ok := strings.CutPrefix(g, "!"); ok {
			out = append(out, neg)
		} else {
			in = append(in, g)
		}
	}
	return ExcludedPath(p, in) && !ExcludedPath(p, out)
}

// ValidDocsPaths checks docs_paths globs, each of which may start with ! to
// leave paths out.
func ValidDocsPaths(globs []string) error {
	for _, g := range globs {
		if err := validGlob("docs_paths", strings.TrimPrefix(g, "!")); err != nil {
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

// ChangedPaths lists the paths head changes since its merge base with
// origin/<base>, with both sides of a rename.
func ChangedPaths(ctx context.Context, l *store.Lane, head string) ([]string, error) {
	out, err := LaneWorktree(l).gitCtx(ctx, "diff", "--no-ext-diff", "--name-only", "--no-renames", "-z",
		"origin/"+l.BaseBranch+"..."+head, "--")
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
