package dash

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// foldAt is how long, in runes, a worker's text can run before Prose folds
// everything after its first paragraph behind "Read the rest".
const foldAt = 400

var (
	blankLine = regexp.MustCompile(`\n[ \t]*\n`)
	// bullet and number are list lines: "- x", "* x", "1. x", "1) x", "(1) x".
	bullet = regexp.MustCompile(`^[-*] +`)
	number = regexp.MustCompile(`^(\d{1,3}[.)]|\(\d{1,3}\)) +`)
	// decision is a "D1 ..." line, one of a worker's numbered decisions.
	decision = regexp.MustCompile(`^D\d{1,3}\b`)
	// A label is a short lead at a paragraph's start: "Summary:", "Build
	// order.", "Findings to know:". A colon label may run to four words, a
	// full-stop one to three, so a short opening sentence stays plain.
	colonLabel = regexp.MustCompile(`^[A-Z][\w'-]*(?: [\w'-]+){0,3}:(?:\s|$)`)
	stopLabel  = regexp.MustCompile(`^[A-Z][\w'-]*(?: [\w'-]+){0,2}\.(?:\s|$)`)
	// heading is a Markdown "## Title" line, shown as a bold label.
	heading = regexp.MustCompile(`^#{1,6} +`)
	// inline is a Markdown **bold** run or a [text](url) link. Only an
	// http or https link is one, so any other scheme stays as text.
	inline = regexp.MustCompile(`\*\*([^*\n]+)\*\*|\[([^\]\n]+)\]\((https?://[^\s()]+)\)`)
)

// Prose is a worker's text laid out for the "prose" template without
// changing its words: Open shows, Rest folds behind a <details> whose
// summary names Rest's Labels. The template escapes every Span's Text.
type Prose struct {
	Open, Rest []Block
	Labels     []string
}

// Block is a paragraph, with an optional bold lead Label, or a list.
type Block struct {
	Label string
	Spans []Span
	Items []Item // a list's items, nil for a paragraph
}

// Item is one list row. Bullet marks a "- " or "* " row, drawn with a bullet
// in place of its marker. Its class is "bul", not "dot", which is the status
// dot in dash.css.
type Item struct {
	Spans  []Span
	Bullet bool
}

// Span is a run of text: plain, a `code` span, **bold**, a [rec] mark, a
// link to Href, or a line break when BR.
type Span struct {
	Text                string
	Code, Bold, Rec, BR bool
	Href                string
}

// prose lays out a worker's s: blank lines split paragraphs, list lines
// become rows, a short lead label goes bold, `code` spans become code and
// [rec] marks are highlighted. Past foldAt runes, all but the first block
// fold. Any other markup a worker writes shows as text.
func prose(s string) Prose { return layout(s, false) }

// markdown is prose for the captain's own reply, which also lays out
// Markdown: a "## " heading goes bold, **bold** goes bold and an http link
// becomes a link. Worker text never gets these, so a worker can't plant a
// link or styled text on a card.
func markdown(s string) Prose { return layout(s, true) }

func layout(s string, md bool) Prose {
	s = visible(strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")))
	var blocks []Block
	for _, para := range blankLine.Split(s, -1) {
		blocks = append(blocks, parse(para, md)...)
	}
	if len(blocks) < 2 || utf8.RuneCountInString(s) <= foldAt {
		return Prose{Open: blocks}
	}
	p := Prose{Open: blocks[:1], Rest: blocks[1:]}
	for _, b := range p.Rest {
		if b.Label != "" {
			p.Labels = append(p.Labels, strings.TrimRight(b.Label, ":."))
		}
	}
	return p
}

// parse splits one paragraph into its text and list blocks, with md as in
// layout.
func parse(para string, md bool) []Block {
	var out []Block
	var lines []string // the current text block's lines
	flush := func() {
		if lines != nil {
			out[len(out)-1].Spans = spansOf(strings.Join(lines, "\n"), md)
			lines = nil
		}
	}
	for i, raw := range strings.Split(para, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if h := heading.FindString(line); md && h != "" {
			flush()
			out = append(out, Block{Label: line[len(h):]})
			continue
		}
		list := len(out) > 0 && out[len(out)-1].Items != nil
		if text, dot, ok := listLine(line); ok {
			flush()
			it := Item{Spans: spansOf(text, md), Bullet: dot}
			if list {
				out[len(out)-1].Items = append(out[len(out)-1].Items, it)
			} else {
				out = append(out, Block{Items: []Item{it}})
			}
			continue
		}
		if list && (raw[0] == ' ' || raw[0] == '\t') {
			// An indented line under a row continues it.
			last := &out[len(out)-1].Items[len(out[len(out)-1].Items)-1]
			last.Spans = append(last.Spans, Span{BR: true})
			last.Spans = append(last.Spans, spansOf(line, md)...)
			continue
		}
		if lines == nil {
			out = append(out, Block{})
			if i == 0 {
				if l := lead(line); l != "" {
					out[len(out)-1].Label, line = l, strings.TrimSpace(line[len(l):])
				}
			}
			lines = []string{}
		}
		if line != "" {
			lines = append(lines, line)
		}
	}
	flush()
	return out
}

// listLine reports whether line is a list row, and the row's text: a
// bullet row loses its marker, a numbered or decision row keeps its own.
func listLine(line string) (text string, dot, ok bool) {
	if m := bullet.FindString(line); m != "" {
		return line[len(m):], true, true
	}
	return line, false, number.MatchString(line) || decision.MatchString(line)
}

// lead is line's label, or "" when it opens with none. A full-stop label
// needs words after it on the line, so a one-sentence line stays plain.
func lead(line string) string {
	if m := colonLabel.FindString(line); m != "" {
		return strings.TrimSpace(m)
	}
	if m := stopLabel.FindString(line); m != "" && len(m) < len(line) {
		return strings.TrimSpace(m)
	}
	return ""
}

// spans splits a worker's text into its plain runs, `code` spans, [rec]
// marks and line breaks. An unpaired backtick stays as it is.
func spans(s string) []Span { return spansOf(s, false) }

// spansOf is spans, with **bold** runs and links too when md is set.
func spansOf(s string, md bool) []Span {
	var out []Span
	parts := strings.Split(s, "`")
	for i, p := range parts {
		if i%2 == 1 && i < len(parts)-1 {
			out = append(out, Span{Text: p, Code: true})
			continue
		}
		if i%2 == 1 {
			p = "`" + p
		}
		for j, line := range strings.Split(p, "\n") {
			if j > 0 {
				out = append(out, Span{BR: true})
			}
			for k, run := range strings.Split(line, "[rec]") {
				if k > 0 {
					out = append(out, Span{Text: "[rec]", Rec: true})
				}
				switch {
				case md:
					out = append(out, marked(run)...)
				case run != "":
					out = append(out, Span{Text: run})
				}
			}
		}
	}
	return out
}

// marked splits a run into its plain text, **bold** runs and links.
func marked(run string) []Span {
	var out []Span
	at := 0
	for _, m := range inline.FindAllStringSubmatchIndex(run, -1) {
		if m[0] > at {
			out = append(out, Span{Text: run[at:m[0]]})
		}
		if m[2] >= 0 {
			out = append(out, Span{Text: run[m[2]:m[3]], Bold: true})
		} else {
			out = append(out, Span{Text: run[m[4]:m[5]], Href: run[m[6]:m[7]]})
		}
		at = m[1]
	}
	if at < len(run) {
		out = append(out, Span{Text: run[at:]})
	}
	return out
}
