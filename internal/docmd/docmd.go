// Package docmd parses a decision doc: markdown in the fixed shape the
// captain writes when it asks the user something (a title, Problem,
// Recommendation, an optional PR table, numbered Decisions with options, and
// an optional Appendix line). Doc text is untrusted, so nothing here runs a
// model or turns doc text into markup.
//
// Parse never loses text. A doc that breaks the shape still comes back with
// its whole source in Doc.Raw and a hard Problem naming the line, so a reader
// can show it as written.
package docmd

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// MaxSize is the largest doc Parse reads as a shape. A bigger one is kept
// whole but shows raw.
const MaxSize = 64 << 10

// The known sections, in the order a doc must give them.
const (
	SecProblem        = "Problem"
	SecRecommendation = "Recommendation"
	SecPRs            = "PRs"
	SecDecisions      = "Decisions"
)

var known = []string{SecProblem, SecRecommendation, SecPRs, SecDecisions}

// prHeader is the PR table's header, column for column.
var prHeader = []string{"#", "What it lands", "Size (estimate)", "Depends on"}

// Doc is a parsed decision doc.
type Doc struct {
	Raw       string // the whole source, always
	Title     Spans
	TitleLine int
	// Preamble holds blocks between the title and the first section.
	Preamble []Block
	// Sections holds every level-2 section in source order, known or not.
	Sections     []Section
	PRs          *Table // the PRs section's table, if any
	Decisions    []Decision
	Appendix     string // the path on the Appendix line, if any
	AppendixLine int
	Problems     []Problem // sorted by line
}

// Broken reports whether the doc breaks a hard rule and must show raw.
func (d *Doc) Broken() bool {
	for _, p := range d.Problems {
		if p.Hard {
			return true
		}
	}
	return false
}

// Section returns the first section with this name, or nil.
func (d *Doc) Section(name string) *Section {
	for i := range d.Sections {
		if d.Sections[i].Name == name {
			return &d.Sections[i]
		}
	}
	return nil
}

// Problem is a place where the doc leaves the shape. A hard one makes the
// doc show raw. A soft one shows as a note under the title.
type Problem struct {
	Line int
	Rule string
	Hard bool
}

func (p Problem) String() string { return fmt.Sprintf("line %d, %s", p.Line, p.Rule) }

// Section is a level-2 section. Known is false for a name outside the shape.
type Section struct {
	Name   string
	Line   int
	Known  bool
	Blocks []Block
}

// Decision is one numbered question and its options.
type Decision struct {
	Num      int
	Line     int
	Question Spans
	Options  []Option
}

// Rec returns the index of the recommended option, or -1.
func (d Decision) Rec() int {
	for i, o := range d.Options {
		if o.Rec {
			return i
		}
	}
	return -1
}

// Option is one answer to a decision. Label is the text before [rec] and Why
// the text after it.
type Option struct {
	Line  int
	Label Spans
	Rec   bool
	Why   Spans
}

// Table is a GFM table.
type Table struct {
	Line   int
	Header []Spans
	Rows   [][]Spans
}

// BlockKind names what a Block holds.
type BlockKind int

const (
	Para    BlockKind = iota // Spans
	Heading                  // Spans, Level
	List                     // Ordered, Start, Items
	Code                     // Text, Lang
	Quote                    // Blocks
	TableB                   // Table
	Rule
	HTML // Text: raw HTML kept as text
)

// Block is one markdown block inside a section.
type Block struct {
	Kind    BlockKind
	Line    int
	Spans   Spans
	Level   int
	Ordered bool
	Start   int
	Items   [][]Block
	Blocks  []Block
	Text    string
	Lang    string
	Table   *Table
}

// Span is a run of inline text. Links, images and raw HTML come out as plain
// text, so a span never carries a URL as markup.
type Span struct {
	Text   string
	Code   bool
	Em     bool
	Strong bool
}

// Spans is inline text.
type Spans []Span

// String returns the text without its marks.
func (s Spans) String() string {
	var b strings.Builder
	for _, sp := range s {
		b.WriteString(sp.Text)
	}
	return b.String()
}

// mdParser is CommonMark plus GFM tables, without link reference
// definitions: goldmark takes a definition out of the tree, which would drop
// its line.
var mdParser = parser.NewParser(
	parser.WithBlockParsers(parser.DefaultBlockParsers()...),
	parser.WithInlineParsers(parser.DefaultInlineParsers()...),
	parser.WithParagraphTransformers(util.Prioritized(extension.NewTableParagraphTransformer(), 200)),
	parser.WithASTTransformers(util.Prioritized(extension.NewTableASTTransformer(), 0)),
)

type parse struct {
	src    []byte
	starts []int // byte offset of each line's start
	doc    Doc
	seen   map[string]bool
	last   int // index in known of the last known section
	prose  bool
}

// Parse reads src as a decision doc.
func Parse(src []byte) Doc { return parseDoc(src, false) }

// ParseProse reads src as plain markdown, such as a doc's appendix: the
// same tree Parse makes, held to none of the shape's rules. Its only hard
// problems are those that keep it from showing as parsed: not UTF-8, over
// MaxSize, or text missing from the tree. A reader renders every section,
// Decisions too, from its Blocks.
func ParseProse(src []byte) Doc { return parseDoc(src, true) }

func parseDoc(src []byte, prose bool) Doc {
	p := &parse{src: src, doc: Doc{Raw: string(src)}, seen: map[string]bool{}, last: -1, prose: prose}
	p.starts = []int{0}
	for i, c := range src {
		if c == '\n' {
			p.starts = append(p.starts, i+1)
		}
	}
	switch {
	case !utf8.Valid(src):
		bad := 0
		for bad < len(src) {
			r, n := utf8.DecodeRune(src[bad:])
			if r == utf8.RuneError && n == 1 {
				break
			}
			bad += n
		}
		p.hard(p.lineAt(bad), "the doc is not UTF-8")
	case len(src) > MaxSize:
		p.hard(p.lineAt(MaxSize), fmt.Sprintf("the doc is over %d KiB", MaxSize>>10))
	default:
		p.walk(mdParser.Parse(text.NewReader(p.cutAppendix())))
		if p.prose {
			p.doc.Problems = nil
		}
		if !p.doc.Broken() {
			p.checkShown()
		}
	}
	sort.SliceStable(p.doc.Problems, func(i, j int) bool { return p.doc.Problems[i].Line < p.doc.Problems[j].Line })
	return p.doc
}

func (p *parse) hard(line int, rule string) {
	p.doc.Problems = append(p.doc.Problems, Problem{Line: line, Rule: rule, Hard: true})
}

func (p *parse) soft(line int, rule string) {
	p.doc.Problems = append(p.doc.Problems, Problem{Line: line, Rule: rule})
}

// lineAt returns the 1-based line holding byte offset off.
func (p *parse) lineAt(off int) int {
	return sort.Search(len(p.starts), func(i int) bool { return p.starts[i] > off })
}

// srcLine returns line n (1-based) without its newline.
func (p *parse) srcLine(n int) string {
	if n < 1 || n > len(p.starts) {
		return ""
	}
	end := len(p.src)
	if n < len(p.starts) {
		end = p.starts[n] - 1
	}
	return strings.TrimSuffix(string(p.src[p.starts[n-1]:end]), "\r")
}

// firstLine is the first non-blank line, or 1.
func (p *parse) firstLine() int {
	for n := 1; n <= len(p.starts); n++ {
		if strings.TrimSpace(p.srcLine(n)) != "" {
			return n
		}
	}
	return 1
}

// cutAppendix takes the Appendix line off the end and returns the rest.
func (p *parse) cutAppendix() []byte {
	for n := len(p.starts); n >= 1; n-- {
		l := p.srcLine(n)
		if strings.TrimSpace(l) == "" {
			continue
		}
		if path, ok := strings.CutPrefix(l, "Appendix: "); ok && strings.TrimSpace(path) != "" {
			p.doc.Appendix, p.doc.AppendixLine = strings.TrimSpace(path), n
			return p.src[:p.starts[n-1]]
		}
		break
	}
	return p.src
}

// line returns the source line where n starts, or 0 when n holds no text.
func (p *parse) line(n ast.Node) int {
	if off := p.offset(n); off >= 0 {
		return p.lineAt(off)
	}
	return 0
}

func (p *parse) offset(n ast.Node) int {
	switch n := n.(type) {
	case *ast.Text:
		return n.Segment.Start
	case *ast.FencedCodeBlock:
		if n.Info != nil {
			return n.Info.Segment.Start
		}
	}
	if n.Type() == ast.TypeBlock && n.Lines().Len() > 0 {
		return n.Lines().At(0).Start
	}
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if off := p.offset(c); off >= 0 {
			return off
		}
	}
	return -1
}

func (p *parse) walk(root ast.Node) {
	n := root.FirstChild()
	if h, ok := n.(*ast.Heading); ok && h.Level == 1 && p.line(h) == p.firstLine() &&
		strings.HasPrefix(p.srcLine(p.firstLine()), "# ") {
		p.doc.Title, p.doc.TitleLine = p.inline(h), p.line(h)
		n = n.NextSibling()
	} else {
		p.hard(p.firstLine(), "the first line must be the # title")
	}
	var head *ast.Heading
	var nodes []ast.Node
	for ; n != nil; n = n.NextSibling() {
		if h, ok := n.(*ast.Heading); ok && h.Level == 2 {
			p.section(head, nodes)
			head, nodes = h, nil
			continue
		}
		nodes = append(nodes, n)
	}
	p.section(head, nodes)
	if p.doc.Section(SecProblem) == nil {
		p.soft(p.doc.TitleLine, "no ## Problem section")
	}
	if p.doc.Section(SecRecommendation) == nil {
		p.soft(p.doc.TitleLine, "no ## Recommendation section")
	}
}

// section takes one section's heading and blocks. A nil head means the
// blocks between the title and the first section.
func (p *parse) section(head *ast.Heading, nodes []ast.Node) {
	if head == nil {
		for _, n := range nodes {
			p.doc.Preamble = append(p.doc.Preamble, p.block(n))
		}
		if len(nodes) > 0 {
			p.soft(p.line(nodes[0]), "text before the first ## section")
		}
		return
	}
	s := Section{Name: strings.TrimSpace(p.inline(head).String()), Line: p.line(head)}
	for i, k := range known {
		if s.Name != k {
			continue
		}
		s.Known = true
		switch {
		case p.seen[k]:
			p.hard(s.Line, "a second ## "+k+" section")
		case i < p.last:
			p.hard(s.Line, fmt.Sprintf("## %s must come before ## %s", k, known[p.last]))
		default:
			p.last = i
		}
		p.seen[k] = true
	}
	if !s.Known {
		p.soft(s.Line, "section not in the shape")
	}
	for _, n := range nodes {
		s.Blocks = append(s.Blocks, p.block(n))
	}
	switch s.Name {
	case SecProblem:
		p.checkProblem(s, nodes)
	case SecPRs:
		p.checkPRs(s)
	case SecDecisions:
		for _, n := range nodes {
			if l, ok := n.(*ast.List); ok && l.IsOrdered() {
				p.decisions(l)
			} else {
				p.hard(p.line(n), "a block that is not the numbered list inside Decisions")
			}
		}
	}
	p.doc.Sections = append(p.doc.Sections, s)
}

var sentenceEnd = regexp.MustCompile(`[.!?](\s|$)`)

func (p *parse) checkProblem(s Section, nodes []ast.Node) {
	long := len(nodes) != 1 || s.Blocks[0].Kind != Para || nodes[0].Lines().Len() > 2
	if !long {
		var prose strings.Builder
		for _, sp := range s.Blocks[0].Spans {
			if !sp.Code {
				prose.WriteString(sp.Text)
			}
		}
		long = len(sentenceEnd.FindAllString(prose.String(), -1)) > 2
	}
	if long {
		p.soft(s.Line, "Problem is longer than one paragraph of 2 sentences on 2 lines")
	}
}

func (p *parse) checkPRs(s Section) {
	for _, b := range s.Blocks {
		if b.Kind != TableB {
			continue
		}
		p.doc.PRs = b.Table
		var got []string
		for _, h := range b.Table.Header {
			got = append(got, strings.TrimSpace(h.String()))
		}
		if strings.Join(got, "|") != strings.Join(prHeader, "|") {
			p.soft(b.Line, "the PR table's columns must be "+strings.Join(prHeader, ", "))
		}
		return
	}
	p.soft(s.Line, "PRs has no table")
}

var itemNum = regexp.MustCompile(`^\s*(\d{1,9})[.)]`)

func (p *parse) decisions(list *ast.List) {
	for item := list.FirstChild(); item != nil; item = item.NextSibling() {
		d := Decision{Num: len(p.doc.Decisions) + 1, Line: p.line(item)}
		if d.Line == 0 {
			d.Line = p.line(list)
		}
		p.doc.Decisions = append(p.doc.Decisions, d)
		dp := &p.doc.Decisions[len(p.doc.Decisions)-1]
		if m := itemNum.FindStringSubmatch(p.srcLine(d.Line)); m == nil || m[1] != strconv.Itoa(d.Num) {
			p.hard(d.Line, fmt.Sprintf("decision %d is not numbered %d", d.Num, d.Num))
		}
		q := item.FirstChild()
		if !oneLine(q) {
			p.hard(d.Line, "a decision's question must be one line")
			continue
		}
		dp.Question = p.inline(q)
		opts, ok := q.NextSibling().(*ast.List)
		if !ok || opts.IsOrdered() || opts.NextSibling() != nil {
			p.hard(d.Line, "a decision needs one bullet list of options under its question")
			continue
		}
		recs := 0
		for o := opts.FirstChild(); o != nil; o = o.NextSibling() {
			opt := Option{Line: p.line(o)}
			if c := o.FirstChild(); !oneLine(c) || c.NextSibling() != nil {
				p.hard(opt.Line, "an option must be one line")
			} else {
				var n int
				opt.Label, opt.Why, n = splitRec(p.inline(c))
				opt.Rec = n > 0
				recs += n
			}
			dp.Options = append(dp.Options, opt)
		}
		if n := len(dp.Options); n < 2 || n > 6 {
			p.hard(d.Line, fmt.Sprintf("decision %d has %d options, not 2 to 6", d.Num, n))
		}
		if recs > 1 {
			p.hard(d.Line, fmt.Sprintf("decision %d has more than one [rec]", d.Num))
		}
	}
}

// oneLine reports whether n is a paragraph of one line.
func oneLine(n ast.Node) bool {
	switch n.(type) {
	case *ast.Paragraph, *ast.TextBlock:
		return n.Lines().Len() == 1
	}
	return false
}

const recMark = "[rec]"

// splitRec splits an option at its first [rec] and counts the marks outside
// code.
func splitRec(s Spans) (label, why Spans, recs int) {
	for _, sp := range s {
		if !sp.Code {
			recs += strings.Count(sp.Text, recMark)
		}
	}
	if recs == 0 {
		return trim(s), nil, 0
	}
	for i, sp := range s {
		before, after, ok := strings.Cut(sp.Text, recMark)
		if sp.Code || !ok {
			continue
		}
		label = append(append(label, s[:i]...), Span{Text: before, Em: sp.Em, Strong: sp.Strong})
		why = append(Spans{{Text: after, Em: sp.Em, Strong: sp.Strong}}, s[i+1:]...)
		return trim(label), trim(why), recs
	}
	return trim(s), nil, recs
}

// trim drops space at both ends and any span left empty.
func trim(s Spans) Spans {
	var out Spans
	for i, sp := range s {
		if i == 0 {
			sp.Text = strings.TrimLeft(sp.Text, " \t")
		}
		if i == len(s)-1 {
			sp.Text = strings.TrimRight(sp.Text, " \t")
		}
		if sp.Text != "" {
			out = append(out, sp)
		}
	}
	return out
}

func (p *parse) block(n ast.Node) Block {
	b := Block{Line: p.line(n)}
	switch n := n.(type) {
	case *ast.Heading:
		b.Kind, b.Level, b.Spans = Heading, n.Level, p.inline(n)
	case *ast.List:
		b.Kind, b.Ordered, b.Start = List, n.IsOrdered(), n.Start
		for item := n.FirstChild(); item != nil; item = item.NextSibling() {
			b.Items = append(b.Items, p.blocks(item))
		}
	case *ast.FencedCodeBlock:
		b.Kind, b.Text = Code, p.lines(n)
		if n.Info != nil {
			b.Lang = string(n.Info.Segment.Value(p.src))
		}
	case *ast.CodeBlock:
		b.Kind, b.Text = Code, p.lines(n)
	case *ast.Blockquote:
		b.Kind, b.Blocks = Quote, p.blocks(n)
	case *ast.ThematicBreak:
		b.Kind = Rule
	case *ast.HTMLBlock:
		b.Kind, b.Text = HTML, p.lines(n)
		if n.HasClosure() {
			b.Text += string(n.ClosureLine.Value(p.src))
		}
	case *east.Table:
		b.Kind, b.Table = TableB, &Table{Line: b.Line}
		for r := n.FirstChild(); r != nil; r = r.NextSibling() {
			var cells []Spans
			for c := r.FirstChild(); c != nil; c = c.NextSibling() {
				cells = append(cells, p.inline(c))
			}
			if _, ok := r.(*east.TableHeader); ok {
				b.Table.Header = cells
			} else {
				b.Table.Rows = append(b.Table.Rows, cells)
			}
		}
	default: // a paragraph, or anything else, as prose
		b.Kind, b.Spans = Para, p.inline(n)
	}
	return b
}

func (p *parse) blocks(n ast.Node) []Block {
	var out []Block
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		out = append(out, p.block(c))
	}
	return out
}

func (p *parse) lines(n ast.Node) string {
	var b bytes.Buffer
	for i := 0; i < n.Lines().Len(); i++ {
		seg := n.Lines().At(i)
		b.Write(seg.Value(p.src))
	}
	return b.String()
}

// inline flattens n's inline children into spans. A link becomes its text
// with the URL after it in brackets, and raw HTML becomes its source text.
func (p *parse) inline(n ast.Node) Spans {
	var out Spans
	add := func(s string, mark Span) {
		mark.Text = s
		if k := len(out) - 1; k >= 0 && out[k].Code == mark.Code && out[k].Em == mark.Em && out[k].Strong == mark.Strong {
			out[k].Text += s
			return
		}
		out = append(out, mark)
	}
	var walk func(n ast.Node, mark Span)
	walk = func(n ast.Node, mark Span) {
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			switch c := c.(type) {
			case *ast.Text:
				v := c.Segment.Value(p.src)
				v = util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(v)))
				add(string(v), mark)
				if c.HardLineBreak() {
					add("\n", mark)
				} else if c.SoftLineBreak() {
					add(" ", mark)
				}
			case *ast.String:
				add(string(c.Value), mark)
			case *ast.CodeSpan:
				var code strings.Builder
				for t := c.FirstChild(); t != nil; t = t.NextSibling() {
					switch t := t.(type) {
					case *ast.Text:
						code.Write(t.Segment.Value(p.src))
					case *ast.String:
						code.Write(t.Value)
					}
				}
				add(strings.ReplaceAll(code.String(), "\n", " "), Span{Code: true})
			case *ast.Emphasis:
				m := mark
				if c.Level >= 2 {
					m.Strong = true
				} else {
					m.Em = true
				}
				walk(c, m)
			case *ast.Link:
				walk(c, mark)
				add(linkTail(c.Destination, c.Title), mark)
			case *ast.Image:
				walk(c, mark)
				add(linkTail(c.Destination, c.Title), mark)
			case *ast.AutoLink:
				add(string(c.Label(p.src)), mark)
			case *ast.RawHTML:
				for i := 0; i < c.Segments.Len(); i++ {
					seg := c.Segments.At(i)
					add(string(seg.Value(p.src)), mark)
				}
			default:
				walk(c, mark)
			}
		}
	}
	walk(n, Span{})
	return out
}

func linkTail(dest, title []byte) string {
	if len(title) > 0 {
		return fmt.Sprintf(" (%s %q)", dest, title)
	}
	return " (" + string(dest) + ")"
}
