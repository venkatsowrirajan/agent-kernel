package main

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unicode"
)

// These tests keep docs/ in line with the code. They read the repo's source
// and Markdown, running only git ls-files, so they are cheap enough for every
// go test.

const repoRoot = "../.."

// designDocs describe planned work, so the commands, flags and settings they
// name may not exist yet. Only their paths and sections are checked.
var designDocs = []string{"docs/design/", "docs/sandbox.md"}

// notOurDocs are docs/ paths the code names in other repos: the agy adapter
// cites the firstmate repo's docs, and the PR template lookup tries the
// places GitHub reads a template from in the repo a lane works on.
var notOurDocs = []string{"docs/verification/agy.md", "docs/pull_request_template.md"}

// TestDocsPathsResolve checks that every docs/ path named in Go comments,
// non-test Go strings, the docs, the plugins and the CI config exists, with
// the section it names, by #anchor or by a quoted heading after the path.
func TestDocsPathsResolve(t *testing.T) {
	for _, c := range repoCites(t) {
		if err := checkCite(repoRoot, c); err != "" {
			t.Errorf("%s: %s", c.from, err)
		}
	}
}

// TestDocsCommandsExist checks that every ak command named in a code span or
// block in docs/ is in ak's usage, and every flag after it is one that
// command reads.
func TestDocsCommandsExist(t *testing.T) {
	cmds := akCommands()
	flags := akFlags(t)
	for _, d := range userDocs(t) {
		for _, u := range akUses(d.text) {
			if err := checkUse(u, cmds, flags); err != "" {
				t.Errorf("%s: %s", d.path, err)
			}
		}
	}
}

// TestDocsSettingsRead checks that every AK_* setting named in docs/ is read
// by the code, tests included, since docs/development.md names test knobs.
// AK_FOO_* names a family: some name the code reads must start with AK_FOO_.
func TestDocsSettingsRead(t *testing.T) {
	read := codeSettings(t)
	for _, d := range userDocs(t) {
		for _, s := range docSettings(d.text) {
			if !settingRead(s, read) {
				t.Errorf("%s: %s isn't read by the code", d.path, s)
			}
		}
	}
}

// TestDocsSiteLinksShipped checks that no page built for the site links a
// page mkdocs.yml's exclude_docs leaves out of it, like the design docs, the
// sandbox design and the known-gaps list. MkDocs logs such a link only at
// INFO, so a strict build doesn't catch it.
func TestDocsSiteLinksShipped(t *testing.T) {
	excluded := siteExcluded(t)
	for _, d := range userDocs(t) {
		if offSite(strings.TrimPrefix(d.path, "docs/"), excluded) {
			continue
		}
		for _, l := range offSiteLinks(d.path, d.text, excluded) {
			t.Errorf("%s links %s, which isn't built for the site", d.path, l)
		}
	}
}

// siteExcluded reads the docs/-relative paths mkdocs.yml's exclude_docs
// lists. A path ending in / stands for everything under it.
func siteExcluded(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, "mkdocs.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(b), "\nexclude_docs: |\n")
	if !ok {
		t.Fatal("mkdocs.yml has no exclude_docs block")
	}
	var paths []string
	for _, line := range strings.Split(block, "\n") {
		if !strings.HasPrefix(line, "  ") {
			break
		}
		paths = append(paths, strings.TrimPrefix(strings.TrimSpace(line), "/"))
	}
	if !slices.Contains(paths, "design/") {
		t.Fatalf("exclude_docs read as %v, want design/ among them", paths)
	}
	return paths
}

// offSite says whether the docs/-relative path rel is left out of the site.
func offSite(rel string, excluded []string) bool {
	return slices.ContainsFunc(excluded, func(e string) bool {
		return rel == e || strings.HasSuffix(e, "/") && strings.HasPrefix(rel, e)
	})
}

// linkTarget matches the target of an inline Markdown link (bare or in angle
// brackets), a reference-style link definition, or an HTML attribute.
var linkTarget = regexp.MustCompile(`(?m)\]\(<?([^)\s>]+)|^ {0,3}\[[^\]]+\]:\s*<?([^\s>]+)|(?:href|src|srcset)="([^"]+)"`)

// offSiteLinks lists the links in the prose of the page at path (a
// repo-relative docs/ path) that point at a page left out of the site.
func offSiteLinks(page, md string, excluded []string) []string {
	prose, _ := splitFences(md)
	var off []string
	for _, m := range linkTarget.FindAllStringSubmatch(strings.Join(prose, "\n"), -1) {
		target := m[1] + m[2] + m[3]
		if strings.Contains(target, "://") {
			continue
		}
		file, _, _ := strings.Cut(target, "#")
		if offSite(filepath.ToSlash(filepath.Join(filepath.Dir(strings.TrimPrefix(page, "docs/")), file)), excluded) {
			off = append(off, target)
		}
	}
	return off
}

// TestDocsChecksCatch plants a bad path, section, command, flag and setting
// and checks each test's core finds it.
func TestDocsChecksCatch(t *testing.T) {
	for _, c := range citesIn("x.go", "see docs/nope.md, docs/internals.md#no-such-part and (docs/internals.md, \"No such heading\")") {
		if checkCite(repoRoot, c) == "" {
			t.Errorf("planted cite %+v passed", c)
		}
	}
	if c := citesIn("x.go", `docs/internals.md, "Following a PR"`); len(c) != 1 || checkCite(repoRoot, c[0]) != "" {
		t.Errorf("a real section cite failed: %+v", c)
	}
	planted := "[a](design/judge-lane.md#hard-rules), [b](<./sandbox.md>), <a href=\"known-gaps.md\">c</a>, [d](safety.md)\n[e]: design/mocks/x.html\n[f]: memory.md"
	if off := offSiteLinks("docs/safety.md", planted, siteExcluded(t)); len(off) != 4 {
		t.Errorf("planted off-site links found as %v, want a, b, c and e", off)
	}
	cmds, flags := akCommands(), akFlags(t)
	for _, md := range []string{"Run `ak frobnicate`.", "Run `ak submit -no-such-flag -repo .`.", "```sh\nbin/ak status -bogus\n```"} {
		uses := akUses(md)
		if len(uses) != 1 || checkUse(uses[0], cmds, flags) == "" {
			t.Errorf("planted use in %q passed: %+v", md, uses)
		}
	}
	for _, md := range []string{"Run `ak submit -repo . -no-review \"fix -x\"`.", "`ak -h`", "`ak pause|resume LANE`", "`ak board on -target herdr`"} {
		for _, u := range akUses(md) {
			if err := checkUse(u, cmds, flags); err != "" {
				t.Errorf("real use in %q failed: %s", md, err)
			}
		}
	}
	every := []string{".gitignore", "ignored.md", "tracked.md", "untracked.md"}
	if got := walkedIn(t, "checkout"); !slices.Equal(got, []string{".gitignore", "tracked.md"}) {
		t.Errorf("walk in a checkout read %v, want only the tracked files", got)
	}
	if got := walkedIn(t, "plain"); !slices.Equal(got, every) {
		t.Errorf("walk outside a checkout read %v, want every file", got)
	}
	if got := walkedIn(t, "untracked"); !slices.Equal(got, every) {
		t.Errorf("walk in an untracked dir inside a checkout read %v, want every file", got)
	}
	read := codeSettings(t)
	if s := docSettings("Set `AK_NO_SUCH_SETTING=1` or AK_NOPE_*."); len(s) != 2 || settingRead(s[0], read) || settingRead(s[1], read) {
		t.Errorf("planted settings passed: %v", s)
	}
	if !settingRead("AK_HOME", read) || !settingRead("AK_LAUNCH_*", read) {
		t.Error("AK_HOME or AK_LAUNCH_* reads as unread")
	}
}

// walkedIn lists what walk reads in a new dir holding a tracked, an
// untracked and an ignored file. The dir is a git checkout with the first
// staged ("checkout"), a plain dir ("plain"), or an untracked dir inside a
// checkout ("untracked"), like a git archive tree unpacked in one.
func walkedIn(t *testing.T, where string) []string {
	t.Helper()
	git := func(dir string, args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	dir := t.TempDir()
	if where == "untracked" {
		git(dir, "init", "-q")
		dir = filepath.Join(dir, "tree")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{".gitignore": "ignored.md\n", "tracked.md": "docs/nope.md", "untracked.md": "docs/nope.md", "ignored.md": "docs/nope.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if where == "checkout" {
		git(dir, "init", "-q")
		git(dir, "add", ".gitignore", "tracked.md")
	}
	var got []string
	walk(t, dir, func(rel string, _ []byte) { got = append(got, rel) })
	slices.Sort(got)
	return got
}

// A cite is a docs/ path named somewhere, with the anchor or quoted section
// that follows it, if any.
type cite struct {
	from, path, anchor, section string
}

var citeRe = regexp.MustCompile(`docs/[\w./-]*\w\.md(#[\w-]+)?(,?\s+"([^"]+)")?`)

func citesIn(from, text string) []cite {
	var cs []cite
	for _, ix := range citeRe.FindAllStringSubmatchIndex(text, -1) {
		if ix[0] > 0 && (text[ix[0]-1] == '/' || text[ix[0]-1] == '_' || unicode.IsLetter(rune(text[ix[0]-1]))) {
			continue // a path in a URL or another tree, not this repo's docs/
		}
		m := make([]string, len(ix)/2)
		for i := range m {
			if ix[2*i] >= 0 {
				m[i] = text[ix[2*i]:ix[2*i+1]]
			}
		}
		path, _, _ := strings.Cut(m[0], "#")
		path, _, _ = strings.Cut(path, ",")
		path = strings.Fields(path)[0]
		if slices.Contains(notOurDocs, path) {
			continue
		}
		cs = append(cs, cite{from: from, path: path, anchor: strings.TrimPrefix(m[1], "#"), section: strings.Join(strings.Fields(m[3]), " ")})
	}
	return cs
}

func checkCite(root string, c cite) string {
	b, err := os.ReadFile(filepath.Join(root, c.path))
	if err != nil {
		return c.path + " doesn't exist"
	}
	slugs := headingSlugs(string(b))
	if c.anchor != "" && !slices.Contains(slugs, c.anchor) {
		return c.path + " has no #" + c.anchor
	}
	if c.section != "" && !slices.Contains(slugs, slugify(c.section)) {
		return c.path + " has no section " + strconv.Quote(c.section)
	}
	return ""
}

// headingSlugs lists the anchors of a page's headings, as the site makes
// them, skipping lines in code blocks.
func headingSlugs(md string) []string {
	var slugs []string
	prose, _ := splitFences(md)
	for _, line := range prose {
		if h, ok := strings.CutPrefix(line, "#"); ok {
			slugs = append(slugs, slugify(strings.TrimLeft(h, "#")))
		}
	}
	return slugs
}

// slugify follows mkdocs.yml's pymdownx.slugs.slugify(case=lower): lower
// case, punctuation dropped, spaces turned into hyphens.
func slugify(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// repoCites collects the docs/ cites in Go comments, in non-test Go strings
// (test strings are fixtures), and in the repo's Markdown and CI files.
func repoCites(t *testing.T) []cite {
	t.Helper()
	var cs []cite
	walk(t, repoRoot, func(rel string, b []byte) {
		switch {
		case strings.HasSuffix(rel, ".go"):
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, rel, b, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			for _, g := range f.Comments {
				cs = append(cs, citesIn(fset.Position(g.Pos()).String(), g.Text())...)
			}
			if strings.HasSuffix(rel, "_test.go") {
				return
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
					cs = append(cs, citesIn(fset.Position(l.Pos()).String(), l.Value)...)
				}
				return true
			})
		case strings.HasSuffix(rel, ".md"), strings.HasPrefix(rel, ".github/"):
			for i, line := range strings.Split(string(b), "\n") {
				cs = append(cs, citesIn(rel+":"+strconv.Itoa(i+1), line)...)
			}
		}
	})
	if len(cs) < 20 {
		t.Fatalf("found only %d docs/ cites, the scan is broken", len(cs))
	}
	return cs
}

// walk calls fn on each file git tracks under root, skipping testdata and
// node_modules. Untracked and ignored files, such as a worktree nested in the
// checkout, aren't the repo's. When git tracks nothing under root, as for a
// tree from git archive, whether or not it sits inside another checkout,
// every file counts.
func walk(t *testing.T, root string, fn func(rel string, b []byte)) {
	t.Helper()
	cmd := exec.Command("git", "-C", root, "ls-files", "-z")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var rels []string
	switch {
	case err == nil && len(out) > 0:
		rels = strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	case err == nil, strings.Contains(stderr.String(), "not a git repository"):
		err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				rel, _ := filepath.Rel(root, p)
				rels = append(rels, filepath.ToSlash(rel))
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("git ls-files in %s: %v: %s", root, err, stderr.String())
	}
	for _, rel := range rels {
		if rel == "" || slices.ContainsFunc(strings.Split(rel, "/"), func(d string) bool { return d == "testdata" || d == "node_modules" }) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, rel))
		if errors.Is(err, fs.ErrNotExist) || err != nil && errors.Is(err, syscall.EISDIR) {
			continue // deleted but not yet staged, or a submodule
		}
		if err != nil {
			t.Fatal(err)
		}
		fn(rel, b)
	}
}

type doc struct{ path, text string }

// userDocs reads the pages under docs/ that aren't design docs.
func userDocs(t *testing.T) []doc {
	t.Helper()
	var ds []doc
	walk(t, filepath.Join(repoRoot, "docs"), func(rel string, b []byte) {
		path := "docs/" + rel
		if !strings.HasSuffix(path, ".md") || slices.ContainsFunc(designDocs, func(d string) bool { return strings.HasPrefix(path, d) }) {
			return
		}
		ds = append(ds, doc{path, string(b)})
	})
	if len(ds) < 10 {
		t.Fatalf("found only %d doc pages", len(ds))
	}
	return ds
}

// splitFences splits a page's lines into those outside fenced code blocks
// and those inside them.
func splitFences(md string) (prose, fenced []string) {
	fence := ""
	for _, line := range strings.Split(md, "\n") {
		trim := strings.TrimSpace(line)
		switch {
		case fence != "":
			if strings.HasPrefix(trim, fence) {
				fence = ""
			} else {
				fenced = append(fenced, line)
			}
		case strings.HasPrefix(trim, "```"), strings.HasPrefix(trim, "~~~"):
			fence = trim[:3]
		default:
			prose = append(prose, line)
		}
	}
	return prose, fenced
}

var spanRe = regexp.MustCompile("`+[^`]+`+")

// codeIn returns a page's code: each line of each fenced block, and each
// code span.
func codeIn(md string) []string {
	prose, code := splitFences(md)
	for _, line := range prose {
		for _, s := range spanRe.FindAllString(line, -1) {
			code = append(code, strings.Trim(s, "`"))
		}
	}
	return code
}

// A use is ak run with a command and flags, as a page shows it.
type use struct {
	text, cmd string
	flags     []string
}

var (
	akRe     = regexp.MustCompile(`(?:^|[\s(]|bin/)ak((?:[ \t]+[^\s;&<>)]+)*)`)
	quotedRe = regexp.MustCompile(`"[^"]*"|'[^']*'`)
	flagRe   = regexp.MustCompile(`^--?([a-z][a-z0-9-]*)`)
)

// akUses finds each ak command line in a page's code. Quoted arguments are
// dropped, and the flags end at "--", after which ak contain's command runs.
func akUses(md string) []use {
	var us []use
	for _, code := range codeIn(md) {
		for _, m := range akRe.FindAllStringSubmatch(quotedRe.ReplaceAllString(code, `""`), -1) {
			words := strings.Fields(strings.NewReplacer("[", " ", "]", " ", "|", " ").Replace(m[1]))
			if len(words) == 0 || !unicode.IsLetter(rune(words[0][0])) && words[0][0] != '-' {
				continue // ak as an argument, like go build -o bin/ak ./cmd/ak
			}
			u := use{text: strings.TrimSpace(m[0]), cmd: words[0]}
			for _, w := range words[1:] {
				if w == "--" {
					break
				}
				if f := flagRe.FindStringSubmatch(w); f != nil {
					u.flags = append(u.flags, f[1])
				}
			}
			us = append(us, u)
		}
	}
	return us
}

func checkUse(u use, cmds []string, flags map[string][]string) string {
	if strings.HasPrefix(u.cmd, "-") {
		if u.cmd != "-h" && u.cmd != "--help" {
			return strconv.Quote(u.text) + ": ak has no flag " + u.cmd
		}
		return ""
	}
	if !slices.Contains(cmds, u.cmd) {
		return strconv.Quote(u.text) + ": ak has no command " + u.cmd
	}
	for _, f := range u.flags {
		if f != "h" && f != "help" && !slices.Contains(flags[u.cmd], f) {
			return strconv.Quote(u.text) + ": ak " + u.cmd + " has no flag -" + f
		}
	}
	return ""
}

var usageCmdRe = regexp.MustCompile(`^  ([a-z][a-z|-]*)`)

// akCommands lists the commands in ak's usage, plus help.
func akCommands() []string {
	cmds := []string{"help"}
	for _, line := range strings.Split(usage, "\n") {
		if m := usageCmdRe.FindStringSubmatch(line); m != nil {
			cmds = append(cmds, strings.Split(m[1], "|")...)
		}
	}
	return cmds
}

var dashFlagRe = regexp.MustCompile(`(?:^|[\s\[|(])-([a-z][a-z0-9-]*)`)

// akFlags maps each command to the flags it reads. It walks main's switch:
// a case's flags are those its code, and the functions and package-level
// names it reaches in this package or internal/contain, declare on a flag
// set, plus each -word in their strings and in the command's usage entry,
// which covers flags parsed by hand or declared in a loop.
func akFlags(t *testing.T) map[string][]string {
	t.Helper()
	decls := map[string]ast.Node{} // "main.f" or "contain.Main" -> its declaration
	var mainFn *ast.FuncDecl
	for _, dir := range []string{".", filepath.Join(repoRoot, "internal/contain")} {
		for _, f := range parseDir(t, dir) {
			name := f.Name.Name
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					if d.Recv == nil {
						decls[name+"."+d.Name.Name] = d
					}
					if name == "main" && d.Name.Name == "main" {
						mainFn = d
					}
				case *ast.GenDecl:
					for _, s := range d.Specs {
						if v, ok := s.(*ast.ValueSpec); ok {
							for _, n := range v.Names {
								decls[name+"."+n.Name] = v
							}
						}
					}
				}
			}
		}
	}
	consts := supervisorCmds(t)
	flags := map[string][]string{}
	ast.Inspect(mainFn, func(n ast.Node) bool {
		cc, ok := n.(*ast.CaseClause)
		if !ok {
			return true
		}
		var names []string
		for _, e := range cc.List {
			switch e := e.(type) {
			case *ast.BasicLit:
				s, _ := strconv.Unquote(e.Value)
				names = append(names, s)
			case *ast.SelectorExpr:
				names = append(names, consts[e.Sel.Name])
			}
		}
		var found []string
		seen := map[string]bool{}
		for _, s := range cc.Body {
			found = append(found, reachFlags(s, decls, seen)...)
		}
		for _, name := range names {
			flags[name] = append(flags[name], found...)
		}
		return false
	})
	if len(flags["submit"]) == 0 || len(flags["workspace"]) == 0 {
		t.Fatalf("found no flags for submit or workspace: the scan is broken")
	}
	entry := ""
	for _, line := range strings.Split(usage, "\n") {
		if m := usageCmdRe.FindStringSubmatch(line); m != nil {
			entry = m[1]
		}
		for _, cmd := range strings.Split(entry, "|") {
			for _, f := range dashFlagRe.FindAllStringSubmatch(line, -1) {
				flags[cmd] = append(flags[cmd], f[1])
			}
		}
	}
	return flags
}

var flagFuncs = map[string]int{ // flag.FlagSet method -> the index of its name argument
	"String": 0, "Bool": 0, "Int": 0, "Int64": 0, "Uint": 0, "Uint64": 0, "Float64": 0, "Duration": 0, "Func": 0, "BoolFunc": 0,
	"StringVar": 1, "BoolVar": 1, "IntVar": 1, "Int64Var": 1, "UintVar": 1, "Uint64Var": 1, "Float64Var": 1, "DurationVar": 1, "Var": 1, "TextVar": 1,
}

// reachFlags collects the flags n declares and the -words in its strings,
// following the package-level names it uses.
func reachFlags(n ast.Node, decls map[string]ast.Node, seen map[string]bool) []string {
	var flags []string
	follow := func(key string) {
		if d, ok := decls[key]; ok && !seen[key] {
			seen[key] = true
			flags = append(flags, reachFlags(d, decls, seen)...)
		}
	}
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
				if i, ok := flagFuncs[sel.Sel.Name]; ok && len(n.Args) > i+1 {
					if l, ok := n.Args[i].(*ast.BasicLit); ok && l.Kind == token.STRING {
						s, _ := strconv.Unquote(l.Value)
						flags = append(flags, s)
					}
				}
			}
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok && x.Name == "contain" {
				follow("contain." + n.Sel.Name)
			}
		case *ast.Ident:
			follow("main." + n.Name)
		case *ast.BasicLit:
			if n.Kind == token.STRING {
				for _, f := range dashFlagRe.FindAllStringSubmatch(n.Value, -1) {
					flags = append(flags, f[1])
				}
			}
		}
		return true
	})
	return flags
}

// supervisorCmds maps the names of internal/supervisor's Cmd* constants to
// their values, for main's cases that switch on them.
func supervisorCmds(t *testing.T) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, f := range parseDir(t, filepath.Join(repoRoot, "internal/supervisor")) {
		ast.Inspect(f, func(n ast.Node) bool {
			if v, ok := n.(*ast.ValueSpec); ok {
				for i, name := range v.Names {
					if strings.HasPrefix(name.Name, "Cmd") && i < len(v.Values) {
						if l, ok := v.Values[i].(*ast.BasicLit); ok && l.Kind == token.STRING {
							m[name.Name], _ = strconv.Unquote(l.Value)
						}
					}
				}
			}
			return true
		})
	}
	return m
}

// parseDir parses the non-test Go files in dir.
func parseDir(t *testing.T, dir string) []*ast.File {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return files
}

var settingRe = regexp.MustCompile(`\bAK_[A-Z0-9_]*[A-Z0-9](_\*|\*)?`)

// docSettings lists the AK_* names a page names, once each.
func docSettings(md string) []string {
	var out []string
	for _, s := range settingRe.FindAllString(md, -1) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// readRe matches a Go string that reads a setting: the whole string is its
// name or a NAME= assignment, or a shell script in it expands $NAME. Prose
// that names a setting, like ak's usage, doesn't count.
var readRe = regexp.MustCompile(`^.(AK_[A-Z0-9_]+)(?:=.*)?.$|\$\{?(AK_[A-Z0-9_]+)`)

// codeSettings lists the AK_* names the repo's Go code reads, tests included.
func codeSettings(t *testing.T) []string {
	t.Helper()
	var names []string
	walk(t, repoRoot, func(rel string, b []byte) {
		if !strings.HasSuffix(rel, ".go") {
			return
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, rel, b, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
				for _, m := range readRe.FindAllStringSubmatch(l.Value, -1) {
					names = append(names, m[1]+m[2])
				}
			}
			return true
		})
	})
	return names
}

func settingRead(s string, read []string) bool {
	if prefix, ok := strings.CutSuffix(s, "*"); ok {
		return slices.ContainsFunc(read, func(r string) bool { return strings.HasPrefix(r, prefix) && r != prefix })
	}
	return slices.Contains(read, s)
}
