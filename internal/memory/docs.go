package memory

import (
	"path"
	"regexp"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
)

// autoLoaded are the docs a worker's harness loads on its own in a repo.
var autoLoaded = []string{"AGENTS.md", "CLAUDE.md"}

// importRef is an @path import, as CLAUDE.md writes one: an @ that starts a
// word.
var importRef = regexp.MustCompile(`(?:^|\s)@([^\s` + "`" + `]+)`)

// maxImportDepth is how deep imports are followed, as Claude Code does.
const maxImportDepth = 5

// InDocs returns the auto-loaded doc on dir's default branch that already
// holds text, following @ imports, or "" when none does. A note repeating
// one would only take brief space every worker already has. It reads files
// with git and runs nothing a doc or note names. A doc it can't read counts
// as not holding the text.
func InDocs(dir, text string) string {
	norm := Normalize(text)
	if norm == "" {
		return ""
	}
	ref := "origin/" + devlane.DefaultBranch(dir)
	seen := map[string]bool{}
	var walk func(p string, depth int) string
	walk = func(p string, depth int) string {
		if depth > maxImportDepth || seen[p] {
			return ""
		}
		seen[p] = true
		body, err := devlane.FileAt(dir, ref, p)
		if err != nil {
			return ""
		}
		if strings.Contains(Normalize(body), norm) {
			return p
		}
		for _, imp := range imports(p, body) {
			if found := walk(imp, depth+1); found != "" {
				return found
			}
		}
		return ""
	}
	for _, doc := range autoLoaded {
		if found := walk(doc, 0); found != "" {
			return found
		}
	}
	return ""
}

// imports lists the repo paths doc p imports, outside code fences. Paths
// outside the repo (absolute, ~ or above its root) aren't on its default
// branch, so they are skipped.
func imports(p, body string) []string {
	var out []string
	fenced := false
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		for _, m := range importRef.FindAllStringSubmatch(line, -1) {
			ref := strings.TrimRight(m[1], ".,;:)")
			if strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "~") {
				continue
			}
			ref = path.Join(path.Dir(p), ref)
			if ref == ".." || strings.HasPrefix(ref, "../") {
				continue
			}
			out = append(out, ref)
		}
	}
	return out
}
