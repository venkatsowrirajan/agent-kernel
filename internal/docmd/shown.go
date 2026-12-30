package docmd

import (
	"html"
	"regexp"
	"strings"
	"unicode"
)

// The never-drop check. Each non-blank source line, less its list and quote
// markers and any [rec], is cut into words, and those words must be in the
// parse tree in source order. Markdown punctuation falls between words, so it
// needs no stripping. A line whose words are missing is a hard problem, and
// the doc then shows raw.

var markerRe = regexp.MustCompile(`^(?:[ \t]*(?:>|(?:[-*+]|\d{1,9}[.)])(?:[ \t]|$)))*`)

func words(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// treeWords returns the words the doc's tree holds, in the order a reader
// sees them. A span is cut on its own, so text next to code or emphasis
// stays a separate word. With prose, Decisions counts its blocks, as
// ParseProse's reader shows them.
func (d *Doc) treeWords(prose bool) []string {
	var out []string
	add := func(s string) { out = append(out, words(s)...) }
	addSpans := func(s Spans) {
		for _, sp := range s {
			add(sp.Text)
		}
	}
	var blocks func([]Block)
	blocks = func(bs []Block) {
		for _, b := range bs {
			addSpans(b.Spans)
			add(b.Lang)
			add(b.Text)
			for _, item := range b.Items {
				blocks(item)
			}
			blocks(b.Blocks)
			if b.Table != nil {
				for _, row := range append([][]Spans{b.Table.Header}, b.Table.Rows...) {
					for _, cell := range row {
						addSpans(cell)
					}
				}
			}
		}
	}
	addSpans(d.Title)
	blocks(d.Preamble)
	for _, s := range d.Sections {
		add(s.Name)
		if prose || s.Name != SecDecisions {
			blocks(s.Blocks)
			continue
		}
		for _, dec := range d.Decisions {
			addSpans(dec.Question)
			for _, o := range dec.Options {
				addSpans(o.Label)
				addSpans(o.Why)
			}
		}
	}
	if d.Appendix != "" {
		add("Appendix " + d.Appendix)
	}
	return out
}

func (p *parse) checkShown() {
	out := p.doc.treeWords(p.prose)
	at := 0
	// match finds want in out from at, in order, and moves at past it.
	match := func(want []string) bool {
		i := at
		for _, w := range want {
			for i < len(out) && out[i] != w {
				i++
			}
			if i == len(out) {
				return false
			}
			i++
		}
		at = i
		return true
	}
	for n := 1; n <= len(p.starts); n++ {
		l := strings.ReplaceAll(markerRe.ReplaceAllString(p.srcLine(n), ""), recMark, " ")
		// An entity stands for its character, so try the line decoded too.
		if !match(words(l)) && !match(words(html.UnescapeString(l))) {
			p.hard(n, "text on this line is missing from the parse")
			return
		}
	}
}
