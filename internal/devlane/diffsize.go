package devlane

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/venkata91/agent-kernel/internal/store"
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
	Lines int // added plus deleted, binary files counting none
	Files int
}

// DiffSize counts the lines and files that head changes since its merge base
// with origin/<base>, leaving out paths that match a glob in exclude (see
// ExcludedPath).
func DiffSize(ctx context.Context, l *store.Lane, head string, exclude []string) (DiffStat, error) {
	out, err := LaneWorktree(l).gitCtx(ctx, "diff", "--no-ext-diff", "--no-textconv", "--numstat", "-z", "-M",
		"origin/"+l.BaseBranch+"..."+head, "--")
	if err != nil {
		return DiffStat{}, err
	}
	return parseNumstat(out, exclude)
}

// parseNumstat reads git diff --numstat -z: "added\tdeleted\tpath\0", or for
// a rename "added\tdeleted\t\0from\0to\0". Binary files show "-" for both.
func parseNumstat(out string, exclude []string) (DiffStat, error) {
	var st DiffStat
	f := strings.Split(out, "\x00")
	for i := 0; i < len(f); i++ {
		if strings.TrimSpace(f[i]) == "" {
			continue
		}
		cols := strings.SplitN(f[i], "\t", 3)
		if len(cols) != 3 {
			return DiffStat{}, fmt.Errorf("unexpected git diff --numstat output %q", f[i])
		}
		p := cols[2]
		if p == "" && i+2 < len(f) {
			p = f[i+2]
			i += 2
		}
		if ExcludedPath(p, exclude) {
			continue
		}
		st.Files++
		for _, c := range cols[:2] {
			if c == "-" {
				continue
			}
			n, err := strconv.Atoi(c)
			if err != nil {
				return DiffStat{}, fmt.Errorf("unexpected git diff --numstat count %q", c)
			}
			st.Lines += n
		}
	}
	return st, nil
}

// ExcludedPath reports whether the repo-relative path p matches one of
// globs. A glob without a slash matches the file's name in any directory
// (go.sum, *.lock). One with a slash matches the whole path, and a trailing
// /** matches everything under a directory (vendor/**).
func ExcludedPath(p string, globs []string) bool {
	for _, g := range globs {
		if dir, ok := strings.CutSuffix(g, "/**"); ok {
			if strings.HasPrefix(p, dir+"/") {
				return true
			}
			continue
		}
		target := p
		if !strings.Contains(g, "/") {
			target = path.Base(p)
		}
		if m, _ := path.Match(g, target); m {
			return true
		}
	}
	return false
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
	}
	return nil
}
