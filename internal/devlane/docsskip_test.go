package devlane

import (
	"slices"
	"strings"
	"testing"
)

// agent-kernel's own setting: Go tests read plugins/**/*.md, and anything
// under internal/ may be test data.
var akDocs = []string{"docs/**", "*.md", "!plugins/**", "!internal/**"}

func TestDocsPath(t *testing.T) {
	for p, want := range map[string]bool{
		"docs/internals.md":                 true,
		"docs/img/flow.png":                 true,
		"README.md":                         true,
		".github/pull_request_template.md":  true,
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
	for _, g := range []string{"", "!/abs", "!../up", "docs**"} {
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
	if s := checksBrief(&Plan{Off: true}); !strings.Contains(s, "runs no checks") {
		t.Fatalf("off: %q", s)
	}
	s := checksBrief(&Plan{Checks: []string{"go vet ./...", "echo `x`"}})
	if !strings.Contains(s, "- `go vet ./...`\n- `` echo `x` ``\n") || strings.Contains(s, "skips") {
		t.Fatalf("checks: %q", s)
	}
	s = checksBrief(&Plan{Checks: []string{"go vet ./...", "go test ./..."}, TestChecks: []string{"go test ./..."}, DocsPaths: []string{"docs/**"}})
	if !strings.Contains(s, "matches the repo's docs paths (docs/**), the kernel skips `go test ./...`.") {
		t.Fatalf("docs skip: %q", s)
	}
}
