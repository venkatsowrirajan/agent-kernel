package dash

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// trustedTypes are html/template's types that skip escaping.
var trustedTypes = regexp.MustCompile(`\btemplate\.(HTML|HTMLAttr|JS|JSStr|CSS|URL|Srcset)\b`)

// No dashboard code may mark text as safe HTML: html/template escapes by
// context only while nothing is.
func TestNoTrustedTemplateTypes(t *testing.T) {
	var files []string
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && (strings.HasSuffix(p, ".html") || strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go")) {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 5 {
		t.Fatalf("lint found only %v", files)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := trustedTypes.Find(b); m != nil {
			t.Errorf("%s uses %s, which skips escaping; render through the template's own escaping", f, m)
		}
	}
	if trustedTypes.FindString(`x := template.HTML(s)`) == "" {
		t.Fatal("the lint misses template.HTML")
	}
}
