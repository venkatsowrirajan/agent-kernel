package captain

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/docmd"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Register-time caps. A doc over docmd.MaxSize still registers and shows
// raw, but one over MaxDocFile is refused, so a wrong path can't fill the
// store. An appendix over MaxAppendix isn't copied, and the doc shows raw.
const (
	MaxDocFile  = 1 << 20
	MaxAppendix = 256 << 10
)

// RegisterDoc copies the decision doc at path, and its Appendix file if it
// names one, into the store for the user to answer on the dashboard. It
// returns the id, the revision and every place the doc leaves the shape. A
// doc that breaks the shape registers all the same. lane is the report lane
// that wrote it, if any.
func (c *Service) RegisterDoc(path, lane string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("path is the doc's markdown file")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	body, err := readCapped(abs, MaxDocFile)
	if err != nil {
		return "", err
	}
	parsed := docmd.Parse(body)
	d := store.Doc{WorkspaceID: store.NoWorkspace, Name: filepath.Base(abs), Path: abs, LaneID: strings.TrimSpace(lane),
		Body: string(body)}
	if w := c.Bound().Workspace; w != nil {
		d.WorkspaceID = w.ID
	}
	problems := parsed.Problems
	if parsed.Appendix != "" {
		app := parsed.Appendix
		if !filepath.IsAbs(app) {
			app = filepath.Join(filepath.Dir(abs), app)
		}
		text, err := readCapped(app, MaxAppendix)
		if err != nil {
			d.AppendixProblem = err.Error()
			problems = append(problems, docmd.Problem{Line: parsed.AppendixLine, Rule: d.AppendixProblem, Hard: true})
		}
		d.Appendix = string(text)
	}
	// A new revision closes the open row, and a closed row raises no
	// doc_answer item, so answers the captain hasn't read are named below.
	var unread []store.Doc
	err = c.S.Tx(func(tx *sql.Tx) error {
		open, err := store.OpenDocs(tx)
		if err != nil {
			return err
		}
		for _, o := range open {
			if o.Name == d.Name && o.WorkspaceID == d.WorkspaceID && o.Unread() {
				unread = append(unread, o)
			}
		}
		d, err = store.AddDoc(tx, d, c.now())
		return err
	})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "registered doc %d (%s, revision %d)", d.ID, d.Name, d.Revision)
	if d.Revision > 1 {
		b.WriteString("; it replaces the earlier revision, whose answers stay readable")
	}
	b.WriteString(".\n")
	for _, o := range unread {
		fmt.Fprintf(&b, "doc %d (revision %d) has answers you haven't read; read them with doc_answers %d.\n", o.ID,
			o.Revision, o.ID)
	}
	if parsed.Broken() || d.AppendixProblem != "" {
		b.WriteString("It breaks the shape, so the dashboard shows it as written, with a note box. Fix the file and register it again to show it as a form.\n")
	}
	for _, p := range problems {
		kind := "warning"
		if p.Hard {
			kind = "error"
		}
		fmt.Fprintf(&b, "  %s: %s\n", kind, p)
	}
	fmt.Fprintf(&b, "next: a doc_answer item comes when the user sends answers; read them with doc_answers %d.", d.ID)
	return b.String(), nil
}

// readCapped reads a file of at most limit bytes.
func readCapped(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("can't read %s: %w", path, errors.Unwrap(err))
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return nil, err
	} else if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s isn't a file", path)
	} else if st.Size() > limit {
		return nil, fmt.Errorf("%s is %d bytes, over the %d KiB cap", path, st.Size(), limit>>10)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s is over the %d KiB cap", path, limit>>10)
	}
	return b, err
}

// DocAnswers reads the user's latest answers to doc id: each decision's
// question and picked option by its full text, quoted, the note, and marks
// them read, which closes the doc_answer item. With peek it marks nothing.
func (c *Service) DocAnswers(id int64, peek bool) (string, error) {
	d, err := store.GetDoc(c.S.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		return "", fmt.Errorf("there is no doc %d", id)
	}
	if err != nil {
		return "", err
	}
	a, err := d.ParseAnswers()
	if err != nil {
		return "", fmt.Errorf("doc %d's answers: %w", id, err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "doc %d (%s, revision %d), %s.\n", d.ID, d.Name, d.Revision, d.Status)
	if d.AnsweredAt == 0 {
		b.WriteString("The user hasn't sent answers yet.\n")
		return b.String(), nil
	}
	b.WriteString("The user's answers, in their own words where quoted:\n")
	parsed := docmd.Parse([]byte(d.Body))
	for _, q := range parsed.Decisions {
		fmt.Fprintf(&b, "%d. %q\n", q.Num, asWritten(q.Question))
		pick, ok := a.Picks[q.Num]
		switch {
		case !ok:
			b.WriteString("   left blank\n")
		case pick < 1 || pick > len(q.Options):
			fmt.Fprintf(&b, "   option %d, which the doc doesn't have\n", pick)
		case pick-1 == q.Rec():
			fmt.Fprintf(&b, "   picked %q, the recommended option\n", asWritten(q.Options[pick-1].Label))
		default:
			fmt.Fprintf(&b, "   picked %q, not the recommended option\n", asWritten(q.Options[pick-1].Label))
		}
	}
	if a.Note != "" {
		fmt.Fprintf(&b, "Note: %q\n", a.Note)
	}
	if !peek && d.Unread() {
		if err := store.MarkDocRead(c.S.DB, d.ID, d.AnsweredAt); err != nil {
			return "", err
		}
	}
	if d.Status != store.DocClosed {
		fmt.Fprintf(&b, "next: act on the answers, then close_doc %d when nothing more is asked.", d.ID)
	}
	return b.String(), nil
}

// asWritten is inline doc text with its code spans back in backticks, as
// the user read them.
func asWritten(s docmd.Spans) string {
	var b strings.Builder
	for _, sp := range s {
		if sp.Code {
			b.WriteString("`" + sp.Text + "`")
		} else {
			b.WriteString(sp.Text)
		}
	}
	return b.String()
}

// CloseDoc closes doc id: its card leaves the dashboard and any unread
// answers stop raising an item.
func (c *Service) CloseDoc(id int64) (string, error) {
	err := store.CloseDoc(c.S.DB, id, c.now())
	if errors.Is(err, store.ErrNotFound) {
		return "", fmt.Errorf("there is no doc %d", id)
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("closed doc %d; its card leaves the dashboard.", id), nil
}

// ListDocs lists the open docs, one line each.
func (c *Service) ListDocs() (string, error) {
	docs, err := store.OpenDocs(c.S.DB)
	if err != nil || len(docs) == 0 {
		return "no open docs.", err
	}
	var b strings.Builder
	for _, d := range docs {
		fmt.Fprintf(&b, "%d  %s  revision %d  %s", d.ID, d.Name, d.Revision, d.Status)
		if d.Unread() {
			b.WriteString(", unread answers")
		}
		fmt.Fprintf(&b, "  %s\n", d.Path)
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}
