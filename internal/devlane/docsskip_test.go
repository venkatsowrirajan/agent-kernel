package devlane

import (
	"slices"
	"strings"
	"testing"
)

// agent-kernel's own setting: Markdown under docs/ and at the root. Go tests
// read plugins/**/*.md, and anything under internal/ may be test data.
var akDocs = []string{"docs/**/*.md", "/*.md"}

func TestDocsPath(t *testing.T) {
	for p, want := range map[string]bool{
		"docs/internals.md":                 true,
		"docs/img/flow.png":                 false,
		"docs/gen.go":                       false,
		"cmd/ak/notes.md":                   false,
		"README.md":                         true,
		".github/pull_request_template.md":  false,
		"plugins/factory/skills/x/SKILL.md": false,
		"internal/captain/testdata/a.md":    false,
		"internal/docs/a.md":                false,
		"main.go":                           false,
		"docs.go":                           false,
		"go.mod":                            false,
	} {
		if got := DocsPath(p, akDocs); got != want {
			t.Errorf("DocsPath(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestDocsSkip(t *testing.T) {
	p := Plan{Checks: []string{"gofmt -l .", "go vet ./...", "go test ./..."}, DocsPaths: akDocs,
		TestChecks: []string{"go test ./...", "make e2e"}}
	for _, c := range []struct {
		name  string
		files []string
		skip  []string
	}{
		{"docs only", []string{"docs/a.md", "README.md"}, []string{"go test ./..."}},
		{"mixed", []string{"docs/a.md", "internal/x.go"}, nil},
		{"excluded path", []string{"plugins/factory/README.md"}, nil},
		{"docs outside docs/", []string{"cmd/ak/notes.md"}, nil},
		{"no change", nil, nil},
	} {
		if got := p.DocsSkip(c.files); !slices.Equal(got, c.skip) {
			t.Errorf("%s: skip %q, want %q", c.name, got, c.skip)
		}
	}
	off := p
	off.DocsPaths = nil
	if got := off.DocsSkip([]string{"docs/a.md"}); got != nil {
		t.Errorf("no docs paths: skip %q", got)
	}
}

func TestValidDocsPaths(t *testing.T) {
	if err := ValidDocsPaths(akDocs); err != nil {
		t.Fatal(err)
	}
	for _, g := range []string{"", "!//abs", "!../up", "docs**", "/"} {
		if err := ValidDocsPaths([]string{g}); err == nil || !strings.Contains(err.Error(), "docs_paths") {
			t.Errorf("%q: %v", g, err)
		}
	}
	if err := ValidTestChecks([]string{" "}); err == nil {
		t.Error("an empty test check passed")
	}
}

func TestChecksBrief(t *testing.T) {
	if checksBrief(nil) != "" || checksBrief(&Plan{}) != "" {
		t.Fatal("unknown or undecided checks get a section")
	}
	for _, c := range []string{"npm test", "cargo test", "cargo clippy -- -D warnings", "mongo --eval 1"} {
		if s := checksBrief(&Plan{Checks: []string{c}}); strings.Contains(s, "Go packages") {
			t.Fatalf("%s: %q", c, s)
		}
	}
	if s := checksBrief(&Plan{Checks: []string{"go\tvet ./..."}}); !strings.Contains(s, "one `go test ./a ./b`") {
		t.Fatalf("go<TAB>vet: %q", s)
	}
	if s := checksBrief(&Plan{Off: true}); !strings.Contains(s, "runs no checks") {
		t.Fatalf("off: %q", s)
	}
	s := checksBrief(&Plan{Checks: []string{"go vet ./...", "echo `x`"}})
	if !strings.Contains(s, "- `go vet ./...`\n- `` echo `x` ``\n") || strings.Contains(s, "skips") || !strings.Contains(s, "one `go test ./a ./b`") {
		t.Fatalf("checks: %q", s)
	}
	s = checksBrief(&Plan{Checks: []string{"go vet ./...", "go test ./..."}, TestChecks: []string{"go test ./..."}, DocsPaths: []string{"docs/**"}})
	if !strings.Contains(s, "matches the repo's docs paths (docs/**), the kernel skips `go test ./...`.") {
		t.Fatalf("docs skip: %q", s)
	}
}

// ! leaves paths out of a broader glob.
func TestDocsPathExclude(t *testing.T) {
	globs := []string{"docs/**", "*.md", "!plugins/**", "!internal/**"}
	for p, want := range map[string]bool{"docs/a.png": true, "cmd/x.md": true, "plugins/a/SKILL.md": false, "internal/x/a.md": false} {
		if got := DocsPath(p, globs); got != want {
			t.Errorf("DocsPath(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestCheckResultSummarySkipped(t *testing.T) {
	r := CheckResult{Passed: true, Seconds: 3, Log: "l", Skipped: []string{"go test ./..."}}
	if s := r.Summary(); s != "checks passed in 3s, test checks skipped on a docs-only change (go test ./...); log l" {
		t.Fatal(s)
	}
}
