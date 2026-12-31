package store

import (
	"database/sql"
	"errors"
	"strings"
)

// Memory is one note in the memory table; see package memory for the rules.
type Memory struct {
	ID            int64
	Scope         string
	Repo          string
	Text          string
	Norm          string
	Tier          string
	Until         string
	Status        string
	Source        string
	LaneID        string
	Corrects      int64
	CreatedAt     int64
	ReinforcedAt  int64
	Reinforced    int
	ArchivedAt    int64
	ArchiveReason string
	ReplacedBy    int64
	// WorkspaceID is a workspace note's workspace, and 0 for user and repo
	// notes.
	WorkspaceID int64
	// ConfirmedAt is when the user last confirmed a worker's note: with
	// confirm_memory, or by saving its text themselves. 0 if never. A
	// revise is not a confirmation: it archives the note and saves a new
	// one, so it never sets this.
	ConfirmedAt int64
	// CaptainSession is the captain_sessions row a stow note came from, 0
	// for any other note.
	CaptainSession int64
	// Category is what a worker said its note is about: "" or "test", a
	// test flake or a test gotcha. Confirming a test note on a repo queues
	// it for that repo's docs instead of its briefs.
	Category string
	// MoveLane is the docs lane that moves a note pending a docs move into
	// the repo's docs, "" while no lane has taken it.
	MoveLane string
}

const memoryCols = `id, scope, repo, text, norm, tier, until_cond, status, source, lane_id, corrects, created_at,
	reinforced_at, reinforced, archived_at, archive_reason, replaced_by, workspace_id, confirmed_at,
	captain_session, category, move_lane`

func scanMemory(sc interface{ Scan(...any) error }) (*Memory, error) {
	var m Memory
	err := sc.Scan(&m.ID, &m.Scope, &m.Repo, &m.Text, &m.Norm, &m.Tier, &m.Until, &m.Status, &m.Source, &m.LaneID,
		&m.Corrects, &m.CreatedAt, &m.ReinforcedAt, &m.Reinforced, &m.ArchivedAt, &m.ArchiveReason, &m.ReplacedBy, &m.WorkspaceID, &m.ConfirmedAt,
		&m.CaptainSession, &m.Category, &m.MoveLane)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &m, err
}

// InsertMemory stores m and sets its ID.
func InsertMemory(q Q, m *Memory) error {
	// SQLite must not reuse a deduplicated id that an old brief still names.
	return q.QueryRow(`INSERT INTO memory (id, scope, repo, text, norm, tier, until_cond, status, source, lane_id, corrects,
		created_at, reinforced_at, reinforced, archived_at, archive_reason, replaced_by, workspace_id, confirmed_at, captain_session, category)
		VALUES (MAX(COALESCE((SELECT MAX(id) FROM memory), 0),
			COALESCE((SELECT MAX(old_id) FROM memory_note_aliases), 0)) + 1,
			?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) RETURNING id`,
		m.Scope, m.Repo, m.Text, m.Norm, m.Tier, m.Until, m.Status, m.Source, m.LaneID, m.Corrects, m.CreatedAt,
		m.ReinforcedAt, m.Reinforced, m.ArchivedAt, m.ArchiveReason, m.ReplacedBy, m.WorkspaceID, m.ConfirmedAt, m.CaptainSession, m.Category).Scan(&m.ID)
}

// SaveMemory writes every mutable column. A note's text never changes, beyond
// CleanMemory's cleaning: a correction is a new note that replaces it.
func SaveMemory(q Q, m *Memory) error {
	_, err := q.Exec(`UPDATE memory SET tier = ?, until_cond = ?, status = ?, corrects = ?, reinforced_at = ?,
		reinforced = ?, archived_at = ?, archive_reason = ?, replaced_by = ?, confirmed_at = ?, move_lane = ? WHERE id = ?`,
		m.Tier, m.Until, m.Status, m.Corrects, m.ReinforcedAt, m.Reinforced, m.ArchivedAt, m.ArchiveReason,
		m.ReplacedBy, m.ConfirmedAt, m.MoveLane, m.ID)
	return err
}

// CleanMemory rewrites a note's text, norm and until with what a check added
// since it was saved leaves of them. It changes no meaning.
func CleanMemory(q Q, m *Memory) error {
	_, err := q.Exec(`UPDATE memory SET text = ?, norm = ?, until_cond = ? WHERE id = ?`, m.Text, m.Norm, m.Until, m.ID)
	return err
}

func GetMemory(q Q, id int64) (*Memory, error) {
	id, err := MemoryID(q, id)
	if err != nil {
		return nil, err
	}
	return scanMemory(q.QueryRow(`SELECT `+memoryCols+` FROM memory WHERE id = ?`, id))
}

// MemoryID resolves an id superseded by deduplication during a repo rename.
func MemoryID(q Q, id int64) (int64, error) {
	var target int64
	err := q.QueryRow(`SELECT note_id FROM memory_note_aliases WHERE old_id = ?`, id).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return id, nil
	}
	return target, err
}

// MemoryRepo resolves a key saved before a verified rename. Alias targets
// are flattened by the rename transaction.
func MemoryRepo(q Q, key string) (string, error) {
	var target string
	err := q.QueryRow(`SELECT repo FROM memory_repo_aliases WHERE old_key = ?`, key).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return key, nil
	}
	return target, err
}

// MemoryFilter selects notes; empty fields match everything. Scope "user"
// ignores Repo.
type MemoryFilter struct {
	Scope  string
	Repo   string
	LaneID string
	// WorkspaceID, when not 0, selects that workspace's notes.
	WorkspaceID int64
	Statuses    []string
}

// ListMemory returns the notes f selects, oldest first.
func ListMemory(q Q, f MemoryFilter) ([]Memory, error) {
	where, args := []string{"1 = 1"}, []any{}
	if f.Scope != "" {
		where, args = append(where, "scope = ?"), append(args, f.Scope)
	}
	if f.Repo != "" {
		var err error
		f.Repo, err = MemoryRepo(q, f.Repo)
		if err != nil {
			return nil, err
		}
		where, args = append(where, "repo = ?"), append(args, f.Repo)
	}
	if f.LaneID != "" {
		where, args = append(where, "lane_id = ?"), append(args, f.LaneID)
	}
	if f.WorkspaceID != 0 {
		where, args = append(where, "workspace_id = ?"), append(args, f.WorkspaceID)
	}
	if len(f.Statuses) > 0 {
		where = append(where, "status IN (?"+strings.Repeat(",?", len(f.Statuses)-1)+")")
		for _, s := range f.Statuses {
			args = append(args, s)
		}
	}
	rows, err := q.Query(`SELECT `+memoryCols+` FROM memory WHERE `+strings.Join(where, " AND ")+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// RecentArchivedMemory returns the n most recently archived notes, newest
// first, and how many notes are archived in all.
func RecentArchivedMemory(q Q, n int) ([]Memory, int, error) {
	var total int
	if err := q.QueryRow(`SELECT count(*) FROM memory WHERE status = 'archived'`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := q.Query(`SELECT `+memoryCols+` FROM memory WHERE status = 'archived' ORDER BY archived_at DESC, id DESC LIMIT ?`, n)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *m)
	}
	return out, total, rows.Err()
}

// MemoryRepos lists the repo keys that have notes, in order.
func MemoryRepos(q Q) ([]string, error) {
	rows, err := q.Query(`SELECT DISTINCT repo FROM memory WHERE scope = 'repo' ORDER BY repo`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
