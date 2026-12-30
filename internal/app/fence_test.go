package app

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// skillsPkg is the skills pack code. Only the factory app may know about the
// pack (decision D1, agent-kernel#429), so only the files below import it.
const skillsPkg = "github.com/venkatsowrirajan/agent-kernel/internal/skills"

// fenceAllowed are the factory app's files, paths from the repo root. An
// entry ending in "/" allows every file under that directory.
var fenceAllowed = []string{
	"internal/apps/factory/",               // the factory app
	"internal/supervisor/factoryskills.go", // the factory app's pack glue
	"cmd/ak/skills.go",                     // the ak skills command
	"cmd/ak/contract.go",                   // ak skills contract
}

// fenceExceptions are kernel files that still import the pack, each with the
// ticket that removes the import. Delete an entry when its ticket lands; the
// test fails on an entry whose file no longer imports the pack.
var fenceExceptions = map[string]string{
	"cmd/ak/main.go":                    "#426 (ak show's skills line) and #427 (setup's pin check)",
	"internal/captain/skillpin.go":      "#423 (pin, show and next move to the factory's captain tools)",
	"internal/captain/mine.go":          "#428 (the miner's dev role lookup moves into the factory app)",
	"internal/captain/scorecard.go":     "#426 (names the pack version from the lane's record)",
	"internal/captain/service.go":       "#426 (show_lane's skills line)",
	"internal/supervisor/autoreview.go": "#428 (the review pack check moves into the factory app)",
	"internal/supervisor/graph.go":      "#428 (the skill graph reader moves into the factory app)",
	"internal/supervisor/supervisor.go": "#428 (skills clone jobs move into the factory app)",
}

// The kernel core reaches the skills pack only through the factory app. Test
// files are not fenced: they build pack fixtures to drive the code they test.
func TestImportFence(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	importers, err := packImporters(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range importers {
		if !fenceAllows(f) && fenceExceptions[f] == "" {
			t.Errorf("%s imports %s: only the factory app's files may (decision D1)", f, skillsPkg)
		}
	}
	for _, f := range fenceAllowed {
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("allowed file %s: %v", f, err)
		}
	}
	for f, ticket := range fenceExceptions {
		if !slices.Contains(importers, f) {
			t.Errorf("%s no longer imports %s: drop its exception (%s)", f, skillsPkg, ticket)
		}
	}
}

// fenceAllows says whether f is one of the factory app's files.
func fenceAllows(f string) bool {
	return slices.ContainsFunc(fenceAllowed, func(a string) bool {
		return a == f || strings.HasSuffix(a, "/") && strings.HasPrefix(f, a)
	})
}

// packImporters lists the non-test Go files outside the skills package that
// import it or one of its subpackages, as slash paths from root.
func packImporters(root string) ([]string, error) {
	var out []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			name := d.Name()
			if rel != "." && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor" || rel == "internal/skills") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p == skillsPkg || strings.HasPrefix(p, skillsPkg+"/") {
				out = append(out, rel)
				break
			}
		}
		return nil
	})
	return out, err
}
