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

// The CSP allows scripts and styles from 'self' only, so no template may
// carry a style attribute, a style element or an inline script.
func TestNoInlineCode(t *testing.T) {
	files, err := fs.Glob(assets, "templates/*.html")
	if err != nil || len(files) < 4 {
		t.Fatalf("templates %v: %v", files, err)
	}
	for _, f := range files {
		b, _ := fs.ReadFile(assets, f)
		for _, tag := range regexp.MustCompile(`(?i)<script[^>]*>`).FindAll(b, -1) {
			if !strings.Contains(string(tag), ` src="/static/`) {
				t.Errorf("%s has an inline script: %s", f, tag)
			}
		}
		if m := regexp.MustCompile(`(?i)\sstyle\s*=|<style|\son[a-z]+\s*=`).Find(b); m != nil {
			t.Errorf("%s has inline style or a handler: %q", f, m)
		}
	}
}

// Small screens have no hover, so no :hover rule may show or hide a
// control.
func TestCSSHoverShowsNothing(t *testing.T) {
	css, err := fs.ReadFile(assets, "static/dash.css")
	if err != nil {
		t.Fatal(err)
	}
	if bad := hoverToggles(string(css)); bad != "" {
		t.Errorf("dash.css: %s changes display or visibility on hover", bad)
	}
	if hoverToggles(`nav a:hover{display:block}`) == "" || hoverToggles(`a:hover{color:red}`) != "" {
		t.Fatal("the lint misjudges a :hover rule")
	}
}

func hoverToggles(css string) string {
	rule := regexp.MustCompile(`([^{}]*):hover[^{}]*\{([^}]*)\}`)
	for _, m := range rule.FindAllStringSubmatch(css, -1) {
		if regexp.MustCompile(`(^|;)\s*(display|visibility)\s*:`).MatchString(m[2]) {
			return strings.TrimSpace(m[0])
		}
	}
	return ""
}
