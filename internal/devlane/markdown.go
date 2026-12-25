package devlane

import (
	"fmt"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

const codeRangeAttribute = "ak-code-range"

// Stock parsers own the Markdown grammar. These wrappers retain delimiter
// offsets too, so removing code does not expose fence info or join prose.
type fencedRangeParser struct{ parser.BlockParser }

func (p fencedRangeParser) Open(parent ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	_, line := reader.PeekLine()
	node, state := p.BlockParser.Open(parent, reader, pc)
	if node != nil {
		node.SetAttributeString(codeRangeAttribute, text.NewSegment(line.Start, line.Stop))
	}
	return node, state
}

func (p fencedRangeParser) Continue(node ast.Node, reader text.Reader, pc parser.Context) parser.State {
	_, line := reader.PeekLine()
	state := p.BlockParser.Continue(node, reader, pc)
	value, _ := node.AttributeString(codeRangeAttribute)
	span := value.(text.Segment)
	span.Stop = line.Stop
	node.SetAttributeString(codeRangeAttribute, span)
	return state
}

type inlineRangeParser struct{ parser.InlineParser }

func (p inlineRangeParser) Parse(parent ast.Node, reader text.Reader, pc parser.Context) ast.Node {
	_, start := reader.Position()
	node := p.InlineParser.Parse(parent, reader, pc)
	if _, ok := node.(*ast.CodeSpan); ok {
		_, end := reader.Position()
		node.SetAttributeString(codeRangeAttribute, text.NewSegment(start.Start, end.Start))
	}
	return node
}

// newMarkdownParser makes the parser for descriptions. Tests swap it to make
// parsing fail.
var newMarkdownParser = markdownParser

func markdownParser() parser.Parser {
	blocks := parser.DefaultBlockParsers()
	for i, block := range blocks {
		if block.Priority == 700 {
			blocks[i] = util.Prioritized(fencedRangeParser{parser.NewFencedCodeBlockParser()}, block.Priority)
		}
	}
	inlines := parser.DefaultInlineParsers()
	for i, inline := range inlines {
		if inline.Priority == 100 {
			inlines[i] = util.Prioritized(inlineRangeParser{parser.NewCodeSpanParser()}, inline.Priority)
		}
	}
	return parser.NewParser(parser.WithBlockParsers(blocks...), parser.WithInlineParsers(inlines...))
}

func parseMarkdown(source []byte, p parser.Parser) (doc ast.Node, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			doc = nil
			err = fmt.Errorf("Markdown parser panicked: %v", recovered)
		}
	}()
	return p.Parse(text.NewReader(source)), nil
}

func markdownProse(input string) (string, error) {
	prose, _, err := markdownDescription(input)
	return prose, err
}

func markdownDescription(input string) (string, []string, error) {
	source := []byte(strings.Join(markdownLines(input), "\n"))
	doc, err := parseMarkdown(source, newMarkdownParser())
	if err != nil {
		return "", nil, err
	}
	prose := append([]byte(nil), source...)
	var headings []ast.Node
	err = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if _, ok := node.(*ast.Heading); ok {
			headings = append(headings, node)
		}
		if value, ok := node.AttributeString(codeRangeAttribute); ok {
			span := value.(text.Segment)
			for i := span.Start; i < span.Stop; i++ {
				if prose[i] != '\n' {
					prose[i] = ' '
				}
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	var names []string
	for _, heading := range headings {
		names = append(names, strings.TrimSpace(string(heading.Text(prose))))
	}
	return string(prose), names, err
}
