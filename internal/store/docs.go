package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Doc statuses.
const (
	DocOpen     = "open"
	DocAnswered = "answered"
	DocClosed   = "closed"
)

// Doc is a decision doc the captain registered for the user to answer: its
// text as it was at register time, and the user's latest answers.
type Doc struct {
	ID          int64
	WorkspaceID int64 // NoWorkspace for none
	Name        string
	Path        string
	LaneID      string
	Body        string
	Appendix    string
	// AppendixProblem says why the Appendix line's file wasn't copied in,
	// such as missing or too big. A reader shows the doc raw with it.
	AppendixProblem string
	Sha256          string
	Revision        int
	Status          string
	Answers         string // DocAnswers as JSON, "" before the first send
	AnsweredAt      int64
	ReadAt          int64
	CreatedAt       int64
	UpdatedAt       int64
}

// Unread reports whether the doc has answers the captain hasn't read.
func (d *Doc) Unread() bool { return d.AnsweredAt > d.ReadAt && d.Status != DocClosed }

// DocAnswers is what the user sent for a doc. Picks maps a decision's number
// to the place of the picked option, both from 1. A decision left blank has
// no entry. Sha is the revision the user answered.
type DocAnswers struct {
	Sha   string      `json:"sha"`
	Picks map[int]int `json:"picks,omitempty"`
	Note  string      `json:"note,omitempty"`
}

// ParseAnswers reads the doc's answers, zero before the first send.
func (d *Doc) ParseAnswers() (DocAnswers, error) {
	var a DocAnswers
	if d.Answers == "" {
		return a, nil
	}
	err := json.Unmarshal([]byte(d.Answers), &a)
	return a, err
}

// DocSha is the revision guard over a doc's body and appendix.
func DocSha(body, appendix string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s", body, appendix)
	return fmt.Sprintf("%x", h.Sum(nil))
}

var (
	// ErrDocChanged refuses answers sent for an older revision.
	ErrDocChanged = errors.New("this doc changed since you looked")
	// ErrDocClosed refuses answers to a closed doc.
	ErrDocClosed = errors.New("the doc is closed")
)

// AddDoc stores d as a new doc and returns it with its id, revision, sha and
// times set. An open doc of the same name in the same workspace is closed,
// and d takes the next revision of that name. Its answers stay readable.
func AddDoc(q Q, d Doc, now int64) (Doc, error) {
	var last int
	if err := q.QueryRow(`SELECT COALESCE(MAX(revision), 0) FROM docs WHERE name = ? AND COALESCE(workspace_id, -1) = ?`,
		d.Name, d.WorkspaceID).Scan(&last); err != nil {
		return d, err
	}
	if _, err := q.Exec(`UPDATE docs SET status = ?, updated_at = ? WHERE name = ? AND COALESCE(workspace_id, -1) = ? AND status != ?`,
		DocClosed, now, d.Name, d.WorkspaceID, DocClosed); err != nil {
		return d, err
	}
	d.Revision, d.Sha256, d.Status, d.CreatedAt, d.UpdatedAt = last+1, DocSha(d.Body, d.Appendix), DocOpen, now, now
	d.Answers, d.AnsweredAt, d.ReadAt = "", 0, 0
	r, err := q.Exec(`INSERT INTO docs (workspace_id, name, path, lane_id, body, appendix, appendix_problem, sha256,
		revision, status, created_at, updated_at) VALUES (NULLIF(?, -1), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.WorkspaceID, d.Name, d.Path, d.LaneID, d.Body, d.Appendix, d.AppendixProblem, d.Sha256, d.Revision, d.Status,
		now, now)
	if err != nil {
		return d, err
	}
	d.ID, err = r.LastInsertId()
	return d, err
}

const docCols = `id, COALESCE(workspace_id, -1), name, path, lane_id, body, appendix, appendix_problem, sha256, revision,
	status, answers, answered_at, read_at, created_at, updated_at`

func scanDoc(row interface{ Scan(...any) error }) (Doc, error) {
	var d Doc
	err := row.Scan(&d.ID, &d.WorkspaceID, &d.Name, &d.Path, &d.LaneID, &d.Body, &d.Appendix, &d.AppendixProblem,
		&d.Sha256, &d.Revision, &d.Status, &d.Answers, &d.AnsweredAt, &d.ReadAt, &d.CreatedAt, &d.UpdatedAt)
	return d, err
}

// GetDoc reads doc id, or ErrNotFound.
func GetDoc(q Q, id int64) (Doc, error) {
	d, err := scanDoc(q.QueryRow(`SELECT `+docCols+` FROM docs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return d, fmt.Errorf("doc %d: %w", id, ErrNotFound)
	}
	return d, err
}

// OpenDocs are the docs not closed, oldest first.
func OpenDocs(q Q) ([]Doc, error) {
	rows, err := q.Query(`SELECT `+docCols+` FROM docs WHERE status != ? ORDER BY id`, DocClosed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Doc
	for rows.Next() {
		d, err := scanDoc(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// AnswerDoc records a's picks and note as doc id's answers, replacing any
// earlier send. It refuses a closed doc and answers for another revision.
// answered_at always moves forward, so a send right after a read is news.
func AnswerDoc(q Q, id int64, a DocAnswers, now int64) error {
	d, err := GetDoc(q, id)
	switch {
	case err != nil:
		return err
	case d.Status == DocClosed:
		return fmt.Errorf("doc %d: %w", id, ErrDocClosed)
	case a.Sha != d.Sha256:
		return fmt.Errorf("doc %d: %w", id, ErrDocChanged)
	}
	js, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = q.Exec(`UPDATE docs SET answers = ?, status = ?, answered_at = MAX(?, answered_at + 1), updated_at = ?
		WHERE id = ?`, string(js), DocAnswered, now, now, id)
	return err
}

// MarkDocRead records that the captain read doc id's answers as of at, the
// answered_at it read, which closes its doc_answer item.
func MarkDocRead(q Q, id, at int64) error {
	_, err := q.Exec(`UPDATE docs SET read_at = MAX(read_at, ?) WHERE id = ?`, at, id)
	return err
}

// CloseDoc closes doc id. Closing a closed doc is a no-op.
func CloseDoc(q Q, id, now int64) error {
	if _, err := GetDoc(q, id); err != nil {
		return err
	}
	_, err := q.Exec(`UPDATE docs SET status = ?, updated_at = ? WHERE id = ? AND status != ?`, DocClosed, now, id, DocClosed)
	return err
}
