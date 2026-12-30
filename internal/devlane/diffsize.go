package devlane

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// DefaultDiffLimit is the added lines a lane may deliver before the kernel
// asks the captain, for a repo that sets none. Deleted lines don't count: a
// change that cuts code or docs is easy to review.
const DefaultDiffLimit = 1000

// MaxDiffLimit is the largest diff limit a repo can set.
const MaxDiffLimit = 1_000_000

// DiffLimit is the repo's diff-size limit in added lines.
func (c RepoConfig) DiffLimit() int {
	if c.DiffLines > 0 {
		return c.DiffLines
	}
	return DefaultDiffLimit
}

// DefaultDiffExclude is what the diff limit leaves out for a repo that sets
// no diff_exclude: lockfiles, which package managers write, not people.
var DefaultDiffExclude = []string{"go.sum", "go.work.sum", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock",
	"pnpm-lock.yaml", "bun.lock", "deno.lock", "Cargo.lock", "poetry.lock", "uv.lock", "Pipfile.lock", "pdm.lock",
	"Gemfile.lock", "composer.lock", "mix.lock", "pubspec.lock", "Podfile.lock", "Package.resolved",
	"packages.lock.json", "gradle.lockfile", "flake.lock"}

// DiffExcludeDefault in a repo's diff_exclude stands for DefaultDiffExclude,
// so a repo can add globs to the defaults or get them back.
const DiffExcludeDefault = "default"

// DiffExcludes is the globs the repo's diff limit doesn't count: its own
// diff_exclude when it set one, an empty one included, with
// DiffExcludeDefault expanded, or else DefaultDiffExclude.
func (c RepoConfig) DiffExcludes() []string {
	if c.DiffExclude == nil {
		return DefaultDiffExclude
	}
	globs := []string{}
	for _, g := range c.DiffExclude {
		if g == DiffExcludeDefault {
			globs = append(globs, DefaultDiffExclude...)
		} else {
			globs = append(globs, g)
		}
	}
	return globs
}

// DiffStat is how big a lane's change is against its base.
type DiffStat struct {
	Lines  int // added lines; deleted ones don't count
	Files  int // binary ones included
	Binary int // files with changed lines holding a NUL byte, which don't count
	// Unmatched is how many files git showed as binary that the recount
	// couldn't find in the patch, even measured over every path. Then Lines
	// counts every NUL-free patch line outside the excludes.
	Unmatched int
}

// DiffSize counts the lines head adds and the files it changes since its
// merge base with the base's tip, leaving out paths that match a glob in
// exclude (see ExcludedPath). A .gitattributes or info/attributes can make git show any
// file as binary, so those files have their lines counted as text, except
// the changed lines that hold a NUL byte, which are binary content.
func DiffSize(ctx context.Context, l *store.Lane, head string, exclude []string) (DiffStat, error) {
	w, rng := LaneWorktree(l), ResolveBase(l.Repo, l.BaseBranch).Ref+"..."+head
	out, err := w.gitCtx(ctx, "diff", "--no-ext-diff", "--no-textconv", "--numstat", "-z", "-M", rng, "--")
	if err != nil {
		return DiffStat{}, err
	}
	st, binary, err := parseNumstat(out, exclude)
	if err != nil || len(binary) == 0 {
		return st, err
	}
	// One text patch of the range, not one of the binary paths: tens of
	// thousands of paths don't fit on a command line. Excluded paths are left
	// out of it. The prefixes are pinned because patchFiles reads paths from
	// the headers, and diff.noprefix or diff.mnemonicPrefix in any git config
	// would change them. core.quotePath escapes every byte that isn't
	// printable ASCII, so unquotePath gets each path back exactly.
	patch := func(specs []string) ([]patchFile, error) {
		args := []string{"-c", "core.quotePath=true", "diff", "--no-ext-diff", "--no-textconv",
			"--no-color", "--src-prefix=a/", "--dst-prefix=b/", "--text", "-U0", "-M", rng, "--"}
		out, err := w.gitCtx(ctx, append(args, specs...)...)
		return patchFiles(out), err
	}
	specs := excludePathspecs(exclude)
	files, err := patch(specs)
	if err != nil {
		return DiffStat{}, err
	}
	res := recount(st, binary, files, exclude)
	if res.Unmatched > 0 && len(specs) > 0 {
		// Exclude pathspecs apply before rename detection, so they can pair
		// renames differently, and git reads a few globs unlike ExcludedPath
		// does. Measure again over every path.
		if files, err = patch(nil); err != nil {
			return DiffStat{}, err
		}
		res = recount(st, binary, files, exclude)
	}
	return res, nil
}

// recount adds to st the added lines of the files numstat showed as binary, from
// files, the patch of the range. Changed lines holding a NUL byte are binary
// content and don't count, and a file with any is counted binary. If a
// binary path isn't found in the patch, renamed from the same path numstat
// showed, the gate can't tell which lines are whose, so it fails closed:
// every NUL-free added line of the patch outside exclude counts, and st.Unmatched
// says how many paths were missing.
func recount(st DiffStat, binary map[string]string, files []patchFile, exclude []string) DiffStat {
	found, nul, lines, all := map[string]bool{}, map[string]bool{}, 0, 0
	for _, f := range files {
		if !ExcludedPath(f.path, exclude) {
			all += f.lines
		}
		if from, ok := binary[f.path]; !ok || f.from != from {
			continue
		}
		found[f.path] = true
		lines += f.lines
		if f.nul {
			nul[f.path] = true
		}
	}
	if len(found) < len(binary) {
		st.Lines = max(st.Lines+lines, all)
		st.Unmatched = len(binary) - len(found)
		return st
	}
	st.Lines += lines
	st.Binary = len(nul)
	return st
}

// parseNumstat reads git diff --numstat -z: "added\tdeleted\tpath\0", or for
// a rename "added\tdeleted\t\0from\0to\0". It returns the paths (the new
// path of a rename) of files git shows as binary, with "-" for both counts,
// for counting as text, each with its old path if it was renamed.
func parseNumstat(out string, exclude []string) (DiffStat, map[string]string, error) {
	var st DiffStat
	binary := map[string]string{}
	f := strings.Split(out, "\x00")
	for i := 0; i < len(f); i++ {
		if strings.TrimSpace(f[i]) == "" {
			continue
		}
		cols := strings.SplitN(f[i], "\t", 3)
		if len(cols) != 3 {
			return DiffStat{}, nil, fmt.Errorf("unexpected git diff --numstat output %q", f[i])
		}
		p, src := cols[2], ""
		if p == "" && i+2 < len(f) {
			src, p = f[i+1], f[i+2]
			i += 2
		}
		if ExcludedPath(p, exclude) {
			continue
		}
		st.Files++
		if cols[0] == "-" && cols[1] == "-" {
			binary[p] = src
			continue
		}
		for i, c := range cols[:2] {
			n, err := strconv.Atoi(c)
			if err != nil {
				return DiffStat{}, nil, fmt.Errorf("unexpected git diff --numstat count %q", c)
			}
			if i == 0 {
				st.Lines += n // added; deleted lines don't count
			}
		}
	}
	return st, binary, nil
}

// patchFile is one file's part of a git diff patch: its path (the new one
// of a rename), its added lines without a NUL byte, and whether any changed
// line, added or deleted, holds one.
type patchFile struct {
	path  string
	lines int
	nul   bool
	from  string // a rename's old path
}

// patchFiles splits a git diff -U0 patch, made with core.quotePath=true and
// the a/ and b/ prefixes, by file. A file whose type changes appears twice.
func patchFiles(patch string) []patchFile {
	var fs []patchFile
	inHunk := false
	for _, line := range strings.Split(patch, "\n") {
		n := len(fs) - 1
		added := strings.HasPrefix(line, "+")
		switch {
		case strings.HasPrefix(line, "diff --git "):
			fs, inHunk = append(fs, patchFile{path: headerPath(strings.TrimPrefix(line, "diff --git "))}), false
		case n < 0:
		case !inHunk && strings.HasPrefix(line, "rename from "):
			fs[n].from = unquotePath(strings.TrimPrefix(line, "rename from "))
		case !inHunk && strings.HasPrefix(line, "rename to "):
			fs[n].path = unquotePath(strings.TrimPrefix(line, "rename to "))
		case strings.HasPrefix(line, "@@"):
			inHunk = true
		case inHunk && (strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-")):
			if strings.Contains(line, "\x00") {
				fs[n].nul = true
			} else if added {
				fs[n].lines++
			}
		}
	}
	return fs
}

// headerPath is the path in a diff --git header's "a/<path> b/<path>", which
// git quotes when it holds a quote, backslash, control character or, with
// core.quotePath=true, any byte that isn't ASCII. A
// rename's two paths differ, and its "rename to" line names the new one.
func headerPath(h string) string {
	if strings.HasPrefix(h, `"`) {
		for i := 1; i < len(h); i++ {
			if h[i] == '\\' {
				i++
			} else if h[i] == '"' {
				return strings.TrimPrefix(unquotePath(h[:i+1]), "a/")
			}
		}
		return h
	}
	// "a/" + p + " b/" + p
	if n := (len(h) - 5) / 2; n > 0 && len(h) >= 2+n {
		return h[2 : 2+n]
	}
	return h
}

// unquotePath undoes git's C-style quoting of a path.
func unquotePath(p string) string {
	if strings.HasPrefix(p, `"`) {
		if u, err := strconv.Unquote(p); err == nil {
			return u
		}
	}
	return p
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

// excludePathspecs are git pathspecs that leave out what ExcludedPath does
// for globs. A glob without a slash matches a file name in any directory.
// Where git's glob reading differs at the edges, a binary path it drops shows
// as unmatched and DiffSize measures again without them, and anything else
// it keeps isn't counted.
// top keeps git from refusing a glob saved before ValidDiffExclude checked
// for a leading slash or a .. segment.
func excludePathspecs(globs []string) []string {
	var specs []string
	for _, g := range globs {
		if !strings.Contains(g, "/") {
			g = "**/" + g
		}
		specs = append(specs, ":(top,exclude,glob)"+g)
	}
	return specs
}

// ValidDiffExclude checks diff-size exclusion globs.
func ValidDiffExclude(globs []string) error {
	for _, g := range globs {
		if err := validGlob("diff_exclude", g); err != nil {
			return err
		}
	}
	return nil
}

// validGlob checks one glob of the setting field. Paths are relative to the
// repo root, so a glob can't start with a slash or hold an empty, . or ..
// segment, which git also refuses as a pathspec.
func validGlob(field, g string) error {
	if strings.TrimSpace(g) == "" {
		return fmt.Errorf("%s globs must not be empty", field)
	}
	if _, err := path.Match(g, ""); err != nil {
		return fmt.Errorf("%s glob %q: %v", field, g, err)
	}
	for _, seg := range strings.Split(g, "/") {
		switch {
		case seg == "" || seg == "." || seg == "..":
			return fmt.Errorf("%s glob %q: paths are relative to the repo root, with no leading slash and no empty, . or .. segment", field, g)
		case strings.Contains(seg, "[!") || strings.Contains(seg, "[[:"):
			return fmt.Errorf("%s glob %q: write a negated class as [^...], and no [:class:] names", field, g)
		case seg != "**" && strings.Contains(seg, "**"):
			return fmt.Errorf("%s glob %q: ** must be a whole path segment, as in vendor/** or **/*.pb.go", field, g)
		}
	}
	return nil
}
