package supervisor

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Enrolling a PR in review-only mode is explicit only: the one place that
// gives a lane the review delivery is adopt, which runs only for an
// adopt_pr or ak adopt that asks for it. This test fails when any other
// non-test file in the repo assigns devlane.DeliverReview.
func TestFenceReviewDelivery(t *testing.T) {
	root := filepath.Join("..", "..")
	var assigns []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (strings.HasPrefix(name, ".") || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		ast.Inspect(f, func(n ast.Node) bool {
			var values []ast.Expr
			switch n := n.(type) {
			case *ast.AssignStmt:
				values = n.Rhs
			case *ast.KeyValueExpr:
				values = []ast.Expr{n.Value}
			case *ast.ValueSpec:
				values = n.Values
			}
			for _, v := range values {
				if isDeliverReview(v) {
					assigns = append(assigns, filepath.ToSlash(rel))
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"internal/supervisor/adopt.go"}
	slices.Sort(assigns)
	if !slices.Equal(slices.Compact(assigns), want) {
		t.Fatalf("DeliverReview is assigned in %v, want only %v", assigns, want)
	}
}

func isDeliverReview(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name == "DeliverReview"
	case *ast.SelectorExpr:
		return e.Sel.Name == "DeliverReview"
	}
	return false
}
