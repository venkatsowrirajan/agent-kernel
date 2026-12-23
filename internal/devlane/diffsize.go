package devlane

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// DefaultDiffLimit is the changed lines (added plus deleted) a lane may
// deliver before the kernel asks the captain, for a repo that sets none.
const DefaultDiffLimit = 1000

// MaxDiffLimit is the largest diff limit a repo can set.
const MaxDiffLimit = 1_000_000

// DiffLimit is the repo's diff-size limit in changed lines.
func (c RepoConfig) DiffLimit() int {
	if c.DiffLines > 0 {
		return c.DiffLines
	}
	return DefaultDiffLimit
}

// DiffStat is how big a lane's change is against its base.
type DiffStat struct {
	Lines int // added plus deleted
	Files int
}

// DiffSize counts the lines and files that head changes since its merge base
// with origin/<base>, leaving out paths that match a glob in exclude (see
// ExcludedPath). Files git shows as binary, which a .gitattributes or
// info/attributes can make of any file, have their lines counted as text.
func DiffSize(ctx context.Context, l *store.Lane, head string, exclude []string) (DiffStat, error) {
	w, rng := LaneWorktree(l), "origin/"+l.BaseBranch+"..."+head
	out, err := w.gitCtx(ctx, "diff", "--no-ext-diff", "--no-textconv", "--numstat", "-z", "-M", rng, "--")
	if err != nil {
		return DiffStat{}, err
	}
	st, binary, err := parseNumstat(out, exclude)
	if err != nil || len(binary) == 0 {
		return st, err
	}
	out, err = w.gitCtx(ctx, append([]string{"--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv",
		"--no-color", "--text", "-U0", "-M", rng, "--"}, binary...)...)
	if err != nil {
		return DiffStat{}, err
	}
	st.Lines += countPatchLines(out)
	return st, nil
}

// parseNumstat reads git diff --numstat -z: "added\tdeleted\tpath\0", or for
// a rename "added\tdeleted\t\0from\0to\0". It returns the paths of files
// git shows as binary, with "-" for both counts, for counting as text.
func parseNumstat(out string, exclude []string) (DiffStat, []string, error) {
	var st DiffStat
	var binary []string
	f := strings.Split(out, "\x00")
	for i := 0; i < len(f); i++ {
		if strings.TrimSpace(f[i]) == "" {
			continue
		}
		cols := strings.SplitN(f[i], "\t", 3)
		if len(cols) != 3 {
			return DiffStat{}, nil, fmt.Errorf("unexpected git diff --numstat output %q", f[i])
		}
		paths := cols[2:]
		if cols[2] == "" && i+2 < len(f) {
			paths = f[i+1 : i+3]
			i += 2
		}
		if ExcludedPath(paths[len(paths)-1], exclude) {
			continue
		}
		st.Files++
		if cols[0] == "-" && cols[1] == "-" {
			binary = append(binary, paths...)
			continue
		}
		for _, c := range cols[:2] {
			n, err := strconv.Atoi(c)
			if err != nil {
				return DiffStat{}, nil, fmt.Errorf("unexpected git diff --numstat count %q", c)
			}
			st.Lines += n
		}
	}
	return st, binary, nil
}

// countPatchLines counts the added and deleted lines in the hunks of a git
// diff -U0 patch.
func countPatchLines(patch string) int {
	n, inHunk := 0, false
	for _, line := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHunk = false
		case strings.HasPrefix(line, "@@"):
			inHunk = true
		case inHunk && (strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-")):
			n++
		}
	}
	return n
}

// ExcludedPath reports whether the repo-relative path p matches one of
// globs. A glob without a slash matches the file's name in any directory
// (go.sum, *.lock). One with a slash matches the whole path, where a ** path
// segment matches any number of directories (vendor/**, **/*.pb.go).
func ExcludedPath(p string, globs []string) bool {
	for _, g := range globs {
		if !strings.Contains(g, "/") {
			if m, _ := path.Match(g, path.Base(p)); m {
				return true
			}
		} else if matchSegments(strings.Split(g, "/"), strings.Split(p, "/")) {
			return true
		}
	}
	return false
}

func matchSegments(glob, p []string) bool {
	if len(glob) == 0 {
		return len(p) == 0
	}
	if glob[0] == "**" {
		for i := 0; i <= len(p); i++ {
			if matchSegments(glob[1:], p[i:]) {
				return true
			}
		}
		return false
	}
	if len(p) == 0 {
		return false
	}
	m, _ := path.Match(glob[0], p[0])
	return m && matchSegments(glob[1:], p[1:])
}

// ValidDiffExclude checks diff-size exclusion globs.
func ValidDiffExclude(globs []string) error {
	for _, g := range globs {
		if strings.TrimSpace(g) == "" {
			return fmt.Errorf("diff_exclude globs must not be empty")
		}
		if _, err := path.Match(g, ""); err != nil {
			return fmt.Errorf("diff_exclude glob %q: %v", g, err)
		}
		for _, seg := range strings.Split(g, "/") {
			if seg != "**" && strings.Contains(seg, "**") {
				return fmt.Errorf("diff_exclude glob %q: ** must be a whole path segment, as in vendor/** or **/*.pb.go", g)
			}
		}
	}
	return nil
}
