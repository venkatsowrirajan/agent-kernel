package dash

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/docmd"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// KindDoc is a decision doc's card kind. It isn't an attention kind: a doc
// asks for the user's picks whether or not anything raised an item.
const KindDoc = "doc"

// DocCard is a registered decision doc as its card and page show it. The
// doc's text is the captain's words, so every template renders it escaped
// and labelled.
type DocCard struct {
	ID          int64
	WorkspaceID int64
	Revision    int
	Sha         string // the revision guard POST /docs/answer sends back
	Name        string
	LaneID      string
	Status      string
	Doc         docmd.Doc
	// Broken is the first hard problem, nil when the doc keeps the shape.
	// A broken doc shows raw.
	Broken *docmd.Problem
	Soft   []docmd.Problem
	// Picks are the last send's picks, decision number to option place,
	// both from 1, and Note its note.
	Picks      map[int]int
	Note       string
	AnsweredAt int64
}

// docCard parses d for its card and page. Bad answers JSON reads as no
// answers: the card then shows nothing picked rather than failing the page.
func docCard(d store.Doc) *DocCard {
	c := &DocCard{ID: d.ID, WorkspaceID: d.WorkspaceID, Revision: d.Revision, Sha: d.Sha256, Name: d.Name,
		LaneID: d.LaneID, Status: d.Status, Doc: docmd.Parse([]byte(d.Body)), AnsweredAt: d.AnsweredAt}
	if a, err := d.ParseAnswers(); err == nil {
		c.Picks, c.Note = a.Picks, a.Note
	}
	for _, p := range c.Doc.Problems {
		switch {
		case p.Hard && c.Broken == nil:
			c.Broken = &p
		case !p.Hard:
			c.Soft = append(c.Soft, p)
		}
	}
	if c.Broken == nil && d.AppendixProblem != "" {
		c.Broken = &docmd.Problem{Line: c.Doc.AppendixLine, Rule: d.AppendixProblem, Hard: true}
	}
	return c
}

// Title is the doc's title, or its file name when it has none.
func (c *DocCard) Title() string {
	if t := strings.TrimSpace(c.Doc.Title.String()); t != "" {
		return visible(t)
	}
	return visible(c.Name)
}

// Decisions are the decisions the card asks, none for a broken doc.
func (c *DocCard) Decisions() []docmd.Decision {
	if c.Broken != nil {
		return nil
	}
	return c.Doc.Decisions
}

// Open counts the decisions the last send left blank.
func (c *DocCard) Open() int {
	n := 0
	for _, d := range c.Decisions() {
		if c.Picks[d.Num] == 0 {
			n++
		}
	}
	return n
}

// Picked reports whether the last send picked option i (from 0) of decision num.
func (c *DocCard) Picked(num, i int) bool { return c.Picks[num] == i+1 }

// Lead is the Problem's first sentence, which the card leads with, and
// LeadRest the rest of that paragraph. LeadBlock is the Problem's first
// block when it isn't a paragraph, which the card then leads with whole.
func (c *DocCard) Lead() docmd.Spans {
	head, _, _ := c.cut(docmd.SecProblem)
	return head
}

func (c *DocCard) LeadBlock() *docmd.Block {
	_, whole, _ := c.cut(docmd.SecProblem)
	return whole
}

func (c *DocCard) LeadRest() docmd.Spans {
	_, _, rest := c.cut(docmd.SecProblem)
	return rest
}

// Rec is the Recommendation's first sentence, which the card shows open,
// and RecBlock its first block when that isn't a paragraph.
func (c *DocCard) Rec() docmd.Spans {
	head, _, _ := c.cut(docmd.SecRecommendation)
	return head
}

func (c *DocCard) RecBlock() *docmd.Block {
	_, whole, _ := c.cut(docmd.SecRecommendation)
	return whole
}

// RecRest is the rest of the Recommendation, which the card folds.
func (c *DocCard) RecRest() []docmd.Block {
	_, _, rest := c.cut(docmd.SecRecommendation)
	var out []docmd.Block
	if len(rest) > 0 {
		out = append(out, docmd.Block{Kind: docmd.Para, Spans: rest})
	}
	if s := c.Doc.Section(docmd.SecRecommendation); s != nil && len(s.Blocks) > 1 {
		out = append(out, s.Blocks[1:]...)
	}
	return out
}

// cut splits section name's first block after its first sentence: the
// sentence's spans and the rest of that paragraph. A first block that isn't
// a paragraph has no sentence to cut, so it comes back whole.
func (c *DocCard) cut(name string) (head docmd.Spans, whole *docmd.Block, rest docmd.Spans) {
	s := c.Doc.Section(name)
	if s == nil || len(s.Blocks) == 0 {
		return nil, nil, nil
	}
	b := s.Blocks[0]
	if b.Kind != docmd.Para {
		return nil, &b, nil
	}
	head, rest = firstSentence(b.Spans)
	return head, nil, rest
}

// sentenceEnd is a full stop, question or exclamation mark and the space
// after it.
var sentenceEnd = regexp.MustCompile(`[.?!]\s+`)

// firstSentence splits s after its first sentence, outside code. With no
// sentence end inside s, it's all head.
func firstSentence(s docmd.Spans) (head, rest docmd.Spans) {
	for i, sp := range s {
		if sp.Code {
			continue
		}
		loc := sentenceEnd.FindStringIndex(sp.Text)
		if loc == nil {
			continue
		}
		head = append(append(head, s[:i]...), sp)
		head[i].Text = sp.Text[:loc[0]+1]
		if tail := sp.Text[loc[1]:]; tail != "" {
			after := sp
			after.Text = tail
			rest = append(rest, after)
		}
		rest = append(rest, s[i+1:]...)
		return head, rest
	}
	return s, nil
}

// Warning is the line a broken doc shows above its text.
func (c *DocCard) Warning() string {
	if c.Broken == nil {
		return ""
	}
	return fmt.Sprintf("This doc doesn't follow the shape: %s. It shows as written.", c.Broken)
}

// Href is the doc's page.
func (c *DocCard) Href() string { return "/docs/" + strconv.FormatInt(c.ID, 10) }

// docDecisions are the open docs' cards. A doc with a decision the user
// hasn't picked needs them, and one with none left, or none at all, is
// ready for them. A broken doc needs them until they send a note. A doc has no lane, so its card stands alone.
func docDecisions(q store.Q) ([]Decision, error) {
	docs, err := store.OpenDocs(q)
	if err != nil {
		return nil, err
	}
	out := make([]Decision, 0, len(docs))
	for _, d := range docs {
		c := docCard(d)
		g := GroupReady
		// A broken doc still asks something, in words, until the user answers.
		if c.Open() > 0 || c.Broken != nil && c.AnsweredAt == 0 {
			g = GroupBlocking
		}
		out = append(out, Decision{Key: fmt.Sprintf("doc:%d:%d", d.ID, d.Revision), Kind: KindDoc, Group: g,
			Since: d.CreatedAt, Rec: -1, Doc: c})
	}
	return out, nil
}

// blockKinds name docmd's block kinds for the dblock template.
var blockKinds = map[docmd.BlockKind]string{docmd.Para: "para", docmd.Heading: "heading", docmd.List: "list",
	docmd.Code: "code", docmd.Quote: "quote", docmd.TableB: "table", docmd.Rule: "rule", docmd.HTML: "html"}

// blockKind names b's kind. A kind docmd adds later renders as a paragraph,
// so its text still shows.
func blockKind(b docmd.Block) string {
	if k, ok := blockKinds[b.Kind]; ok {
		return k
	}
	return "para"
}

// DocPage is what /docs/<id> renders: the shell, the whole doc and its
// appendix.
type DocPage struct {
	View
	Doc *DocCard
	// App is the appendix parsed as prose. Its shape doesn't matter, only
	// that its text all made it into the parse.
	App *docmd.Doc
}

// AppWarning is the line a raw appendix shows above its text, "" when it
// renders. The appendix is prose, so only a parse that can't show it all
// (not UTF-8, too big, or text missing from the tree) sends it raw.
func (p DocPage) AppWarning() string {
	if p.App == nil || !p.App.Broken() {
		return ""
	}
	return fmt.Sprintf("The appendix can't show as parsed: %s. It shows as written.", p.App.Problems[0])
}

// docPage serves GET /docs/<id>, read-only. A closed doc still shows, so
// an old link keeps working.
func (s *Server) docPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/docs/"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	ro, _ := s.reader()
	if ro == nil {
		http.Error(w, "ak dash hasn't opened ak.db yet", http.StatusServiceUnavailable)
		return
	}
	d, err := store.GetDoc(ro.DB, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
		return
	case err != nil:
		http.Error(w, "ak dash couldn't read the doc", http.StatusServiceUnavailable)
		return
	}
	p := DocPage{View: s.view(&Tab{Name: "Doc", Path: "/", Page: "doc"}, r), Doc: docCard(d)}
	p.Title = p.Doc.Title()
	if d.Appendix != "" {
		app := docmd.ParseProse([]byte(d.Appendix))
		p.App = &app
	}
	s.render(w, "doc", p)
}
