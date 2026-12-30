package devlane

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
)

// A report lane's review-log entry is copied into a section of the PR's
// description the kernel manages (docs/checks-and-review.md). Markers count
// only on a line of their own.
const (
	ReviewLogStart = "<!-- review-log:entry v1 -->"
	ReviewLogEnd   = "<!-- review-log:end -->"
	ReviewsStart   = "<!-- ak:reviews:start -->"
	ReviewsEnd     = "<!-- ak:reviews:end -->"
	MaxReviewLines = 10
	MaxReviewBytes = 3000
	MaxPRBody      = 65536 // GitHub's limit on a PR description
)

// ReviewEntry is the sha an entry's first line names and its sanitized text.
type ReviewEntry struct{ Head, Text string }

var (
	reviewFirst = regexp.MustCompile(`^\*\*Review at ([0-9a-f]{7,40}):\*\* (?:clean|changes requested|incomplete)\. ` +
		`Blocking \d+, should-fix \d+, nits \d+\.$`)
	htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	tagOpen     = regexp.MustCompile(`<([A-Za-z/!?])`)           // a < that can open a tag
	entity      = regexp.MustCompile(`&(?:amp;|lt;|#|[A-Za-z])`) // an & that can start a reference
	mention     = regexp.MustCompile(`@([A-Za-z0-9])`)
	unescape    = regexp.MustCompile(`\\([!-/:-@\[-\x60{-~])`) // a markdown backslash escape
	closing     = regexp.MustCompile(`(?i)\b(close[sd]?|fix(?:e[sd])?|resolve[sd]?)(\s*:?\s+(?:[\w.-]+/[\w.-]+)?#\d|` +
		`\s*:?\s+https?://\S+/(?:issues|pull)/\d)`)
	sectionKey = regexp.MustCompile(`\A<!-- ak:review lane=([A-Za-z0-9_-]+) head=([0-9a-f]{7,40}) -->\n`)
	localPath  = regexp.MustCompile(`(?i:file://)|(?:^|[^A-Za-z0-9.-])(?:~[\w-]*/|\$HOME/|` +
		`/(?:home|Users|tmp|private|var|root|mnt|opt|srv|etc|workspace|workspaces)/|[A-Za-z]:\\)`)
)

// ParseReviewLog returns the entry between the last start marker in
// findings and the end marker after it, which must be the last non-blank
// line. An error says why in the kernel's words, never quoting findings.
func ParseReviewLog(findings string) (ReviewEntry, error) {
	findings = strings.ReplaceAll(findings, "\r\n", "\n")
	i := strings.LastIndex(findings, ReviewLogStart)
	if i < 0 {
		return ReviewEntry{}, errors.New("the findings have no review-log entry")
	}
	rest := findings[i+len(ReviewLogStart):]
	j := strings.Index(rest, ReviewLogEnd)
	if j < 0 {
		return ReviewEntry{}, errors.New("the review-log entry has no end marker")
	}
	if strings.TrimSpace(rest[j+len(ReviewLogEnd):]) != "" || strings.TrimSpace(rest[strings.LastIndex(rest[:j], "\n")+1:j]) != "" {
		return ReviewEntry{}, errors.New("the review-log end marker is not the findings' last non-blank line")
	}
	text := strings.Trim(SanitizeReview(rest[:j]), "\n")
	lines := strings.Split(text, "\n")
	lines[0] = strings.TrimSpace(lines[0])
	text = strings.Join(lines, "\n")
	m := reviewFirst.FindStringSubmatch(lines[0])
	switch {
	case strings.TrimSpace(text) == "":
		return ReviewEntry{}, errors.New("the review-log entry is empty")
	case len(lines) > MaxReviewLines:
		return ReviewEntry{}, fmt.Errorf("the review-log entry has %d lines, over the limit of %d", len(lines), MaxReviewLines)
	case m == nil:
		return ReviewEntry{}, errors.New("the review-log entry's first line is not " +
			"`**Review at <sha>:** <clean|changes requested|incomplete>. Blocking <b>, should-fix <s>, nits <n>.`")
	case len(text) > MaxReviewBytes:
		return ReviewEntry{}, fmt.Errorf("the review-log entry is %d bytes, over the limit of %d", len(text), MaxReviewBytes)
	case unclosedFence(text):
		return ReviewEntry{}, errors.New("the review-log entry has an unclosed code fence")
	}
	if why := leaks(text); why != "" {
		return ReviewEntry{}, fmt.Errorf("the review-log entry has %s", why)
	}
	return ReviewEntry{Head: m[1], Text: text}, nil
}

// leaks says what in text looks like a local path or a token, or "".
func leaks(text string) string {
	text, ok := renderedView(text)
	if !ok {
		return "text encoded too many times over"
	}
	if localPath.MatchString(text) {
		return "a local path"
	}
	for _, k := range []string{"HOME", "TMPDIR"} {
		if v := strings.TrimRight(os.Getenv(k), "/"); len(v) > 1 && strings.Contains(text, v+"/") {
			return "a local path"
		}
	}
	if Redact(text, os.Environ()) != text {
		return "a token-like string"
	}
	return ""
}

const zwsp = "\u200b" // breaks an @mention or closing keyword, reading the same

// SanitizeReview defuses untrusted review text: no tag, forged marker,
// encoded path, @mention or closing keyword gets through. Control
// characters go first, so none splits a pattern, and it skips the &amp;
// and &lt; it writes, so a second pass changes nothing.
func SanitizeReview(s string) string { return escapeReview(stripReview(s)) }

// stripReview is SanitizeReview's first half: it drops control characters
// and HTML comments, which could split a pattern.
func stripReview(s string) string { return htmlComment.ReplaceAllString(stripControl(s), "") }

// stripControl drops control characters but newline and tab.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// escapeReview is SanitizeReview's second half: it escapes entities and
// tags and breaks @mentions and closing keywords.
func escapeReview(s string) string {
	s = entity.ReplaceAllStringFunc(s, func(m string) string {
		if m == "&amp;" || m == "&lt;" {
			return m
		}
		return "&amp;" + m[1:]
	})
	s = tagOpen.ReplaceAllString(s, "&lt;$1")
	s = mention.ReplaceAllString(s, "@"+zwsp+"$1")
	return closing.ReplaceAllString(s, "$1"+zwsp+"$2")
}

// maxRenderLayers caps the layers of encoding renderedView peels. Each
// takes a pass, so text nested deeper would cost a pass per layer, and no
// honest text needs that many.
const maxRenderLayers = 8

// renderedView is untrusted text as GitHub could show it: control
// characters and comments out, character references decoded and markdown
// backslash escapes dropped, again until nothing changes, so a check on
// it sees a secret or path however many times it was encoded. It reports
// false when the text has more than maxRenderLayers, and the caller
// withholds that text. The last pass only confirms nothing changes.
func renderedView(s string) (string, bool) {
	for range maxRenderLayers + 1 {
		v := stripReview(unescape.ReplaceAllString(html.UnescapeString(stripReview(s)), "$1"))
		if v == s {
			return v, true
		}
		s = v
	}
	return s, false
}

// escapeAll escapes a rendered view for GitHub, every & included, so the
// review shows exactly the text that was checked.
func escapeAll(s string) string { return escapeReview(strings.ReplaceAll(s, "&", "&amp;")) }

// unclosedFence reports whether text leaves a top-level code fence open,
// one that would swallow the ReviewsEnd line after it in the description.
// CommonMark pairs fences per container, and a fence in a list item or
// quote ends with it, so the parser judges by where that line lands.
func unclosedFence(text string) bool {
	src := []byte(text + "\n" + ReviewsEnd + "\n")
	doc, err := parseMarkdown(src, goldmark.DefaultParser())
	if err != nil {
		return true
	}
	end, ok := doc.LastChild().(*ast.HTMLBlock)
	if !ok || end.Lines().Len() == 0 {
		return true
	}
	first := end.Lines().At(0)
	return strings.TrimSpace(string(first.Value(src))) != ReviewsEnd
}

// ShownReview is the review a description's managed section holds.
type ShownReview struct{ Lane, Head, Text string }

// splitLines splits s after each \n, \r\n or lone \r (GitHub makes it \r\n).
func splitLines(s string) []string {
	var out []string
	for i := strings.IndexAny(s, "\r\n"); i >= 0; i = strings.IndexAny(s, "\r\n") {
		if strings.HasPrefix(s[i:], "\r\n") {
			i++
		}
		out, s = append(out, s[:i+1]), s[i+1:]
	}
	return append(out, s)
}

// markerLines returns where marker sits on a line of its own (spaces
// aside): its offset in body and the offset just past it.
func markerLines(body, marker string) [][2]int {
	var out [][2]int
	off := 0
	for _, line := range splitLines(body) {
		if strings.TrimSpace(line) == marker {
			i := off + strings.Index(line, marker)
			out = append(out, [2]int{i, i + len(marker)})
		}
		off += len(line)
	}
	return out
}

// ReviewSection finds the managed section in body: its bounds and the
// review it shows. Stray markers or a hand-edited section are an error.
func ReviewSection(body string) (start, end int, shown ShownReview, ok bool, err error) {
	starts, ends := markerLines(body, ReviewsStart), markerLines(body, ReviewsEnd)
	if len(starts)+len(ends) == 0 {
		return 0, 0, shown, false, nil
	}
	if len(starts) != 1 || len(ends) != 1 || ends[0][0] < starts[0][0] {
		return 0, 0, shown, false, errors.New("the description's reviews markers are doubled, unpaired or out of order")
	}
	// GitHub's web editor saves CRLF, so the kernel's lines may come back so.
	inner := strings.TrimPrefix(strings.ReplaceAll(body[starts[0][1]:ends[0][0]], "\r\n", "\n"), "\n")
	m := sectionKey.FindStringSubmatch(inner)
	if m == nil {
		return 0, 0, shown, false, errors.New("the description's reviews section was edited by hand")
	}
	shown = ShownReview{Lane: m[1], Head: m[2], Text: strings.TrimSuffix(inner[len(m[0]):], "\n")}
	return starts[0][0], ends[0][1], shown, true, nil
}

// UpsertReview puts lane's entry about head into body's managed section,
// keeping the text outside byte for byte. changed is false when body
// already shows it.
func UpsertReview(body, lane, head string, e ReviewEntry) (string, bool, error) {
	key := fmt.Sprintf("<!-- ak:review lane=%s head=%s -->\n", lane, head)
	if !sectionKey.MatchString(key) {
		return "", false, fmt.Errorf("bad review key %s at %s", lane, head)
	}
	section := ReviewsStart + "\n" + key + e.Text + "\n" + ReviewsEnd
	start, end, shown, ok, err := ReviewSection(body)
	if err != nil {
		return "", false, err
	}
	out := appendSection(body, section)
	switch {
	case ok && shown.Lane == lane && shown.Head == head:
		return body, false, nil
	case ok:
		out = body[:start] + section + body[end:]
	}
	if len(out) > MaxPRBody {
		return "", false, fmt.Errorf("the description would be %d bytes with the review, over GitHub's %d", len(out), MaxPRBody)
	}
	return out, true, nil
}

// KeepReviews defuses every reviews marker line in next, a worker's
// description, by escaping its "<!--" (deleting could join a marker back
// up), and carries over old's section.
func KeepReviews(old, next string) string {
	lines := splitLines(next)
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "<!-- ak:review") {
			lines[i] = strings.Replace(line, "<!--", "&lt;!--", 1)
		}
	}
	next = strings.Join(lines, "")
	if start, end, _, ok, err := ReviewSection(old); ok && err == nil {
		return appendSection(next, old[start:end])
	}
	return next
}

// appendSection puts section after body, a blank line between them.
func appendSection(body, section string) string {
	switch {
	case body == "", strings.HasSuffix(body, "\n\n"):
		return body + section
	case strings.HasSuffix(body, "\n"):
		return body + "\n" + section
	}
	return body + "\n\n" + section
}

// OlderHead reports whether a is a strict ancestor of b in repo.
func OlderHead(ctx context.Context, repo, a, b string) bool {
	if a == b {
		return false
	}
	_, err := gitCtx(ctx, repo, "merge-base", "--is-ancestor", a, b)
	return err == nil
}
