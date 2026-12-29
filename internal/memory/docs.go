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
// holds text, following @ imports, or "" when none does. The text must be
// whole sentences of one paragraph or list item (see saysWhole), so a note
// that is broader than a doc sentence, or a word that only starts another,
// doesn't count. A note repeating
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
		if saysWhole(body, norm) {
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

// listMarker is what starts a list item, heading or quote line.
var listMarker = regexp.MustCompile(`^(?:[-*+>]|#+|[0-9]+[.)])\s+`)

// sentencePunct is what may follow a match: a sentence's end, or the block's.
const sentencePunct = ".!?"

// saysWhole reports whether a paragraph or list item of body holds norm,
// the Normalize form of a note, as whole sentences: it starts the block or
// follows a sentence's end, and it ends the block or a sentence.
func saysWhole(body, norm string) bool {
	for _, b := range blocks(body) {
		b = Normalize(b)
		for i := 0; ; {
			j := strings.Index(b[i:], norm)
			if j < 0 {
				break
			}
			start, end := i+j, i+j+len(norm)
			before := strings.TrimRight(b[:start], " ")
			after := b[end:]
			if (before == "" || strings.ContainsRune(sentencePunct, rune(before[len(before)-1]))) &&
				(after == "" || strings.ContainsRune(sentencePunct, rune(after[0])) && (len(after) == 1 || after[1] == ' ')) {
				return true
			}
			i = start + 1
		}
	}
	return false
}

// blocks splits a markdown doc into paragraphs and list items, each with its
// marker dropped, so wrapped lines of one item join and two items never do.
func blocks(body string) []string {
	var out []string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.Join(cur, " "))
			cur = nil
		}
	}
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case t == "" || strings.HasPrefix(t, "```"):
			flush()
			continue
		case listMarker.MatchString(t):
			flush()
			t = listMarker.ReplaceAllString(t, "")
		}
		cur = append(cur, t)
	}
	flush()
	return out
}
